package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A connect run's call keeps its run through start, finish and the readers;
// the connect list holds connect rows only, newest first, up to the limit.
func TestBrowserAudit_ConnectRunRoundTrip(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	const run = int64(1)<<53 - 1
	first, err := d.StartBrowserAudit(ctx, BrowserAuditRow{ConnectRun: run, Tool: "open", Host: "example.com", CreatedAt: at})
	require.NoError(t, err)
	require.NoError(t, d.FinishBrowserAudit(ctx, first, true, 42))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: 3, Tool: "read", CreatedAt: at}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConversationID: 5, Tool: "act", CreatedAt: at}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConnectRun: 7, Tool: "read", CreatedAt: at}))

	rows, err := d.ListBrowserAuditForConnect(ctx, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, int64(7), rows[0].ConnectRun)
	assert.Nil(t, rows[0].OK, "never finished")
	assert.Equal(t, BrowserAuditRow{ID: first, ConnectRun: run, Tool: "open", Host: "example.com", BytesOut: 42, OK: new(true), CreatedAt: at}, rows[1])

	rows, err = d.ListBrowserAuditForConnect(ctx, 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, int64(7), rows[0].ConnectRun, "the limit keeps the newest")

	rows, err = d.BrowserAudit(ctx, 3)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Zero(t, rows[0].ConnectRun, "a session's call has no run")
	assert.Zero(t, mfCount(t, d.DB, `SELECT COUNT(connect_run) FROM browser_audit WHERE session_id = 3 OR conversation_id = 5`), "NULL, not 0")
}

// "Find the instance's open row, else insert" in one transaction files one
// grant however often it runs; an ended row is not found, and another
// instance has its own.
func TestInsertConnectBrowserGrant_OneOpenRowPerInstance(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	fileOnce := func(key, instance string) (id int64) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			g, ok, err := d.OpenBrowserGrantOfInstance(ctx, tx, instance)
			if err != nil {
				return err
			}
			if ok {
				id = g.ID
				return nil
			}
			id, err = d.InsertConnectBrowserGrant(ctx, tx, key, instance, []string{"Console.Example.com", "example.org"}, "chrome", at)
			return err
		}))
		return id
	}
	first := fileOnce("connect:7", "inst-a")
	assert.Equal(t, first, fileOnce("connect:7", "inst-a"))
	wantRowCount(t, d, "browser_grants", 1)

	g, ok, err := d.PendingBrowserGrant(ctx, "connect:7", "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	hosts := []string{"console.example.com", "example.org"}
	assert.Equal(t, BrowserGrant{ID: first, InstanceKey: "connect:7", InstanceID: "inst-a", Domains: hosts, GrantedDomains: hosts,
		CookieSource: "chrome", CreatedAt: BrowserStamp(at), GrantedAt: BrowserStamp(at)}, g)

	assert.NotEqual(t, first, fileOnce("connect:8", "inst-b"), "another run's browser has its own grant")
	require.NoError(t, d.EndBrowserGrant(ctx, first, at))
	assert.NotEqual(t, first, fileOnce("connect:7", "inst-a"), "an ended row is not open")
	wantRowCount(t, d, "browser_grants", 3)
}

// Only a connect key gets a grant with no ask and no card, and only a
// decided one: a known cookie source and valid domains, at least one.
func TestInsertConnectBrowserGrant_Refusals(t *testing.T) {
	d := openTestDB(t)
	insert := func(key string, domains []string, source string) error {
		return d.WithTx(func(tx *sql.Tx) error {
			_, err := d.InsertConnectBrowserGrant(context.Background(), tx, key, "inst-a", domains, source, time.Unix(0, 0))
			return err
		})
	}
	ok := []string{"example.com"}
	require.Error(t, insert("session:3", ok, "chrome"), "a session needs its ask")
	require.Error(t, insert("chat:5", ok, "chrome"), "a chat needs its card")
	require.Error(t, insert("connect:7", ok, ""), "an undecided cookie source")
	require.Error(t, insert("connect:7", ok, "safari"))
	require.Error(t, insert("connect:7", []string{"not a domain"}, "chrome"))
	require.Error(t, insert("connect:7", nil, "chrome"), "no domains")
	wantRowCount(t, d, "browser_grants", 0)
}

// The table refuses an undecided connect grant, so InsertBrowserGrantTx,
// which writes undecided rows only, cannot file one.
func TestInsertBrowserGrantTx_RefusesAConnectKey(t *testing.T) {
	d := openTestDB(t)
	err := d.WithTx(func(tx *sql.Tx) error {
		_, err := d.InsertBrowserGrantTx(tx, BrowserGrant{InstanceKey: "connect:7", InstanceID: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: BrowserStamp(time.Unix(0, 0))})
		return err
	})
	require.ErrorContains(t, err, "CHECK constraint failed")
	wantRowCount(t, d, "browser_grants", 0)
}

// A connect key is "connect:" and a plain number from 1 to 2^53-1.
func TestInsertConnectBrowserGrant_Key(t *testing.T) {
	d := openTestDB(t)
	insert := func(key string) error {
		return d.WithTx(func(tx *sql.Tx) error {
			_, err := d.InsertConnectBrowserGrant(context.Background(), tx, key, "inst-a", []string{"example.com"}, "chrome", time.Unix(0, 0))
			return err
		})
	}
	for _, key := range []string{"connect:0", "connect:-1", "connect:+7", "connect:7junk", "connect:07", "connect:", "connect:9007199254740992"} {
		err := insert(key)
		require.ErrorContains(t, err, `"`+key+`"`)
		require.NotContains(t, err.Error(), "CHECK constraint", "refused before the insert")
	}
	wantRowCount(t, d, "browser_grants", 0)
	require.NoError(t, insert("connect:9007199254740991"))
	wantRowCount(t, d, "browser_grants", 1)
}

// A chat's and a connect run's rows both have session 0; neither reader
// returns the other's.
func TestBrowserAudit_SessionZeroHasNoConnectRows(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConversationID: 5, Tool: "act", CreatedAt: at}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConnectRun: 7, Tool: "read", CreatedAt: at}))

	rows, err := d.BrowserAudit(ctx, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, int64(5), rows[0].ConversationID)

	rows, err = d.ListBrowserAuditForConnect(ctx, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, int64(7), rows[0].ConnectRun)
}

// SQLite reads a negative LIMIT as no limit; the reader does not.
func TestListBrowserAuditForConnect_NoLimitNoRows(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConnectRun: 7, Tool: "read", CreatedAt: time.Unix(0, 0)}))
	for _, limit := range []int{0, -1} {
		rows, err := d.ListBrowserAuditForConnect(ctx, limit)
		require.NoError(t, err)
		assert.Empty(t, rows, "limit %d", limit)
	}
}

// The connect list reads its rows through their index, not the whole log.
func TestListBrowserAuditForConnect_UsesItsIndex(t *testing.T) {
	d := openTestDB(t)
	plan := queryPlan(t, d, `SELECT * FROM browser_audit WHERE `+connectAuditRows)
	require.NotEmpty(t, plan)
	assert.Contains(t, plan[0], "USING INDEX idx_browser_audit_connect")
}
