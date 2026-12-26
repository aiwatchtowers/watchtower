package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
)

func newBrowserAsk(t *testing.T, d *DB) (wb, session, ask int64) {
	t.Helper()
	wb = newTestWorkbench(t, d)
	session = newTestSession(t, d, wb)
	ask = mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Open a browser?"})
	return wb, session, ask
}

func insertTestGrant(t *testing.T, d *DB, g BrowserGrant) int64 {
	t.Helper()
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, err = d.InsertBrowserGrantTx(tx, g)
		return err
	}))
	return id
}

// sessionKey is a workbench session's browser instance key.
func sessionKey(session int64) string { return fmt.Sprintf("session:%d", session) }

// The newer updated_at wins a domain's row; an older write changes nothing.
func TestBrowserLogins_LastWriteWins(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com", StorageState: `{"a":1}`, Source: "session", UpdatedAt: t0}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com", StorageState: `{"a":2}`, Source: "signin", UpdatedAt: t0.Add(time.Minute)}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com", StorageState: `{"a":0}`, Source: "chrome", UpdatedAt: t0.Add(-time.Minute)}))

	got, err := d.BrowserLoginsFor(ctx, []string{"example.com"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, `{"a":2}`, got[0].StorageState)
	assert.Equal(t, "signin", got[0].Source)
	assert.True(t, got[0].UpdatedAt.Equal(t0.Add(time.Minute)), "updated_at = %v", got[0].UpdatedAt)

	assert.Error(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com", StorageState: "{}", Source: "safari", UpdatedAt: t0.Add(time.Hour)}),
		"an unknown source is refused by the CHECK")
}

// Only the granted domains and their subdomains come back; a lookalike
// suffix and an unrelated domain do not.
func TestBrowserLogins_FilterByDomains(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now()
	for _, dom := range []string{"example.com", "app.example.com", "badexample.com", "example.org", "a.b.example.com"} {
		require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: dom, StorageState: "{}", Source: "session", UpdatedAt: now}))
	}
	got, err := d.BrowserLoginsFor(ctx, []string{"example.com"})
	require.NoError(t, err)
	var doms []string
	for _, l := range got {
		doms = append(doms, l.Domain)
	}
	assert.ElementsMatch(t, []string{"example.com", "app.example.com", "a.b.example.com"}, doms)

	got, err = d.BrowserLoginsFor(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, got)

	require.NoError(t, d.DeleteBrowserLogin(ctx, "app.example.com"))
	got, err = d.BrowserLoginsFor(ctx, []string{"app.example.com", "example.org"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "example.org", got[0].Domain)
}

// Domains are keys in lower case without a trailing dot: a mixed-case or
// dotted write, read and delete reach the same row, and a grant's domains
// are stored the same way.
func TestBrowserLogins_DomainCaseInsensitive(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "Example.COM.", StorageState: `{"a":1}`, Source: "session", UpdatedAt: t0}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com", StorageState: `{"a":2}`, Source: "signin", UpdatedAt: t0.Add(time.Minute)}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "App.Example.com", StorageState: "{}", Source: "session", UpdatedAt: t0}))

	got, err := d.BrowserLoginsFor(ctx, []string{"EXAMPLE.com."})
	require.NoError(t, err)
	require.Len(t, got, 2, "one row per domain whatever its case")
	assert.Equal(t, "app.example.com", got[0].Domain)
	assert.Equal(t, "example.com", got[1].Domain)
	assert.Equal(t, `{"a":2}`, got[1].StorageState)

	require.NoError(t, d.DeleteBrowserLogin(ctx, "APP.example.COM"))
	got, err = d.BrowserLoginsFor(ctx, []string{"example.com"})
	require.NoError(t, err)
	require.Len(t, got, 1)

	_, session, ask := newBrowserAsk(t, d)
	insertTestGrant(t, d, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"Example.ORG."}, CreatedAt: BrowserStamp(t0)})
	g, ok, err := d.PendingBrowserGrant(ctx, sessionKey(session), "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []string{"example.org"}, g.Domains)
}

// Domains go through IDNA (UTS #46 lookup) the way a browser keys them:
// "İ.example" is stored as its punycode, found by either spelling; an
// invalid domain is refused on write and matches nothing on read or delete.
func TestBrowserLogins_IDNADomains(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now()
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "\u0130.example.", StorageState: "{}", Source: "session", UpdatedAt: now}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "i.example", StorageState: "{}", Source: "session", UpdatedAt: now}))
	got, err := d.BrowserLoginsFor(ctx, []string{"xn--i-9bb.example"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "xn--i-9bb.example", got[0].Domain)
	got, err = d.BrowserLoginsFor(ctx, []string{"\u0130.EXAMPLE", "bad..example"})
	require.NoError(t, err)
	require.Len(t, got, 1, "the invalid domain matches nothing, the valid one still does")

	// Browsers accept hyphens in positions 3-4 and a full stop of another
	// script as the trailing dot.
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "_\u00e9.example", StorageState: "{}", Source: "session", UpdatedAt: now}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com.", StorageState: "{}", Source: "session", UpdatedAt: now}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "under_score.example", StorageState: "{}", Source: "session", UpdatedAt: now}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "r3---video.example.com", StorageState: "{}", Source: "session", UpdatedAt: now}))
	require.NoError(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com\u3002", StorageState: "{}", Source: "session", UpdatedAt: now}))
	got, err = d.BrowserLoginsFor(ctx, []string{"example.com"})
	require.NoError(t, err)
	var doms []string
	for _, l := range got {
		doms = append(doms, l.Domain)
	}
	assert.Equal(t, []string{"example.com", "r3---video.example.com"}, doms)

	bad := "xn--zz.example" // punycode that does not decode
	for _, dom := range []string{bad, "a\uFFFDb.example", "bad..example", "a..b", "", ".", "a b.example", "a%b.example", "a/b.example", "a:b.example", "a@b.example",
		"example.com.xn--", "xn--_\u00e9-.example", "XN--_\u00e9-.example"} {
		assert.Error(t, d.UpsertBrowserLogin(ctx, BrowserLogin{Domain: dom, StorageState: "{}", Source: "session", UpdatedAt: now}), "domain %q", dom)
	}
	got, err = d.BrowserLoginsFor(ctx, []string{bad})
	require.NoError(t, err)
	assert.Empty(t, got)
	require.NoError(t, d.DeleteBrowserLogin(ctx, bad), "deleting an invalid domain is a no-op")

	_, session, ask := newBrowserAsk(t, d)
	assert.Error(t, d.WithTx(func(tx *sql.Tx) error {
		_, err := d.InsertBrowserGrantTx(tx, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com", bad}, CreatedAt: BrowserStamp(now)})
		return err
	}), "a grant with an invalid domain is refused")
	insertTestGrant(t, d, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"\u0130.example"}, CreatedAt: BrowserStamp(now)})
	g, ok, err := d.PendingBrowserGrant(ctx, sessionKey(session), "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []string{"xn--i-9bb.example"}, g.Domains)
}

// A server instance sees only its own grant that has not ended.
func TestBrowserGrants_PendingIsThisInstancesOpenRow(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, session, mine := newBrowserAsk(t, d)
	theirs := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Another"})
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	mineID := insertTestGrant(t, d, BrowserGrant{AskID: mine, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com", "example.org"}, CreatedAt: BrowserStamp(at)})
	insertTestGrant(t, d, BrowserGrant{AskID: theirs, InstanceKey: sessionKey(session), InstanceID: "inst-b", Domains: []string{"example.net"}, CreatedAt: BrowserStamp(at)})

	g, ok, err := d.PendingBrowserGrant(ctx, sessionKey(session), "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, mine, g.AskID)
	assert.Equal(t, sessionKey(session), g.InstanceKey)
	assert.Equal(t, []string{"example.com", "example.org"}, g.Domains)
	assert.Equal(t, BrowserStamp(at), g.CreatedAt)
	assert.False(t, g.EndedAt.Valid)

	_, ok, err = d.PendingBrowserGrant(ctx, sessionKey(session), "inst-c")
	require.NoError(t, err)
	assert.False(t, ok, "no grant of another instance")

	require.NoError(t, d.EndBrowserGrant(ctx, mineID, at.Add(time.Hour)))
	_, ok, err = d.PendingBrowserGrant(ctx, sessionKey(session), "inst-a")
	require.NoError(t, err)
	assert.False(t, ok, "an ended grant is not pending")
	g, ok, err = d.PendingBrowserGrant(ctx, sessionKey(session), "inst-b")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, theirs, g.AskID)
}

// Ending a pending grant withdraws its ask in the same transaction while the
// ask is open; an answered ask keeps its answer; a failed withdraw leaves
// the grant row as it was.
func TestEndBrowserGrantWithdrawingAsk(t *testing.T) {
	d := openTestDB(t)
	wb, session, open := newBrowserAsk(t, d)
	answered := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Answered"})
	failing := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Failing"})
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, id := range []int64{open, answered, failing} {
		insertTestGrant(t, d, BrowserGrant{AskID: id, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	}
	_, err := d.Exec(`UPDATE owner_asks SET status = 'answered', answer = 'Allow, no cookies' WHERE id = ?`, answered)
	require.NoError(t, err)
	status := func(id int64) (st string, ended bool) {
		var e sql.NullString
		require.NoError(t, d.QueryRow(`SELECT a.status, g.ended_at FROM owner_asks a JOIN browser_grants g ON g.ask_id = a.id WHERE a.id = ?`, id).Scan(&st, &e))
		return st, e.Valid
	}

	require.NoError(t, d.EndBrowserGrantWithdrawingAsk(wb, open, at.Add(time.Hour)))
	st, ended := status(open)
	assert.Equal(t, "withdrawn", st)
	assert.True(t, ended)

	require.NoError(t, d.EndBrowserGrantWithdrawingAsk(wb, answered, at.Add(time.Hour)))
	st, ended = status(answered)
	assert.Equal(t, "answered", st, "the owner's answer stays")
	assert.True(t, ended)
	var answer string
	require.NoError(t, d.QueryRow(`SELECT answer FROM owner_asks WHERE id = ?`, answered).Scan(&answer))
	assert.Equal(t, "Allow, no cookies", answer)

	_, err = d.Exec(`CREATE TRIGGER fail_withdraw BEFORE UPDATE OF status ON owner_asks
		BEGIN SELECT RAISE(ABORT, 'withdraw refused'); END`)
	require.NoError(t, err)
	require.Error(t, d.EndBrowserGrantWithdrawingAsk(wb, failing, at.Add(time.Hour)))
	st, ended = status(failing)
	assert.Equal(t, "open", st)
	assert.False(t, ended, "a failed withdraw rolls the grant's end back")
}

// Audit rows come back per session, oldest first, with ids and sizes only.
func TestBrowserAudit_PerSession(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	_, session, ask := newBrowserAsk(t, d)
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, AskID: ask, Tool: "browser_open", Host: "example.com", BytesOut: 120, OK: new(true), CreatedAt: at}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, Tool: "browser_read", OK: new(false), CreatedAt: at.Add(time.Second)}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session + 1, Tool: "browser_open", OK: new(true), CreatedAt: at}))

	rows, err := d.BrowserAudit(ctx, session)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "browser_open", rows[0].Tool)
	assert.Equal(t, ask, rows[0].AskID)
	assert.Equal(t, "example.com", rows[0].Host)
	assert.Equal(t, int64(120), rows[0].BytesOut)
	assert.Equal(t, new(true), rows[0].OK)
	assert.True(t, rows[0].CreatedAt.Equal(at))
	assert.Equal(t, "browser_read", rows[1].Tool)
	assert.Zero(t, rows[1].AskID)
	assert.Equal(t, new(false), rows[1].OK)
}

// An ask is a grant ask only with a browser_grants row; deleting the ask
// takes its grant row with it.
func TestIsBrowserGrantAsk(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, session, grant := newBrowserAsk(t, d)
	plain := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Plain"})
	insertTestGrant(t, d, BrowserGrant{AskID: grant, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(time.Now())})

	signin := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Sign in"})
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.InsertBrowserSigninTx(tx, signin, time.Now()) }))

	for id, want := range map[int64]bool{grant: true, signin: true, plain: false, plain + 100: false} {
		got, err := d.IsBrowserGrantAsk(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, want, got, "ask %d", id)
	}

	_, err := d.Exec(`DELETE FROM owner_asks WHERE id IN (?, ?)`, grant, signin)
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM browser_grants`).Scan(&n))
	assert.Zero(t, n, "the grant row cascades with its ask")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM browser_sign_ins`).Scan(&n))
	assert.Zero(t, n, "the sign-in row cascades with its ask")
}

// Another connection holds the write lock past busy_timeout (1 ms): every
// write returns the busy error at once (no retry loop) and writes nothing.
func TestBrowserStore_BusyWriteReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	holder, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Close() })
	_, session, ask := newBrowserAsk(t, holder)
	held, err := holder.Begin() // BEGIN IMMEDIATE: holds the write lock
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Rollback() })

	writer, err := OpenExistingRW(path, time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = writer.Close() })
	ctx := context.Background()
	now := time.Now()
	writes := map[string]func() error{
		"upsert login": func() error {
			return writer.UpsertBrowserLogin(ctx, BrowserLogin{Domain: "example.com", StorageState: "{}", Source: "session", UpdatedAt: now})
		},
		"delete login": func() error { return writer.DeleteBrowserLogin(ctx, "example.com") },
		"insert grant": func() error {
			return writer.WithTx(func(tx *sql.Tx) error {
				_, err := writer.InsertBrowserGrantTx(tx, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "i", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(now)})
				return err
			})
		},
		"end grant": func() error { return writer.EndBrowserGrant(ctx, 1, now) },
		"insert audit": func() error {
			return writer.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, Tool: "browser_open", OK: new(true), CreatedAt: now})
		},
	}
	for name, write := range writes {
		err := write()
		require.Error(t, err, name)
		assert.True(t, IsBusy(err), "%s: want a busy error, got %v", name, err)
	}
	require.NoError(t, held.Rollback())
	for _, table := range []string{"browser_logins", "browser_grants", "browser_audit"} {
		wantRowCount(t, holder, table, 0)
	}
}

// A browser grant is the owner's to give (BROWSER-04): an answer the
// project's Watchman chat stored, or one the twin's item claims, is
// Watchman's; the owner's own answer is not.
func TestAskAnsweredByWatchman(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, session, owner := newBrowserAsk(t, d)
	markAskAnswered(t, d, owner)
	got, err := d.AskAnsweredByWatchman(ctx, owner)
	require.NoError(t, err)
	assert.False(t, got, "the owner's answer")

	chat := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "chat"})
	markAskAnswered(t, d, chat)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return RecordOrchestratorAnswerTx(tx, chat, 1, "2026-12-12T00:00:00Z") }))
	got, err = d.AskAnsweredByWatchman(ctx, chat)
	require.NoError(t, err)
	assert.True(t, got, "the Watchman chat's answer")

	twin := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "twin"})
	markAskAnswered(t, d, twin)
	_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
		VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', '2026-12-12T00:00:00Z')`, wb, session, twin)
	require.NoError(t, err)
	got, err = d.AskAnsweredByWatchman(ctx, twin)
	require.NoError(t, err)
	assert.True(t, got, "the twin's answer")

	_, err = d.AskAnsweredByWatchman(ctx, owner)
	require.NoError(t, err)
	require.NoError(t, d.Close())
	_, err = d.AskAnsweredByWatchman(ctx, owner)
	assert.Error(t, err, "a failed read is an error, for the caller to refuse on")
}

func TestBrowserDomainExported(t *testing.T) {
	got, err := BrowserDomain("App.EXAMPLE.com.")
	require.NoError(t, err)
	assert.Equal(t, "app.example.com", got)
	_, err = BrowserDomain("exa mple.com")
	assert.Error(t, err)
}

// UpsertBrowserLogins writes all rows or none: a row the table refuses
// (here a source outside its CHECK) rolls the earlier ones back.
func TestBrowserLogins_BatchAllOrNone(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	count := func() int {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM browser_logins`).Scan(&n))
		return n
	}
	assert.Error(t, d.UpsertBrowserLogins(ctx, []BrowserLogin{
		{Domain: "example.com", StorageState: "{}", Source: "session", UpdatedAt: t0},
		{Domain: "example.org", StorageState: "{}", Source: "safari", UpdatedAt: t0},
	}))
	assert.Zero(t, count(), "the first row was rolled back")
	assert.Error(t, d.UpsertBrowserLogins(ctx, []BrowserLogin{
		{Domain: "example.com", StorageState: "{}", Source: "session", UpdatedAt: t0},
		{Domain: "exa mple.org", StorageState: "{}", Source: "session", UpdatedAt: t0},
	}))
	assert.Zero(t, count())
	require.NoError(t, d.UpsertBrowserLogins(ctx, []BrowserLogin{
		{Domain: "example.com", StorageState: `{"a":1}`, Source: "session", UpdatedAt: t0},
		{Domain: "example.org", StorageState: "{}", Source: "session", UpdatedAt: t0},
	}))
	assert.Equal(t, 2, count())
	require.NoError(t, d.UpsertBrowserLogins(ctx, nil))
}

func newBrowserCard(t *testing.T, d *DB) int64 {
	t.Helper()
	id, err := d.InsertAgentAction(AgentAction{Tool: "browser_grant", ArgsJSON: `{}`, ConversationID: 5})
	require.NoError(t, err)
	return id
}

// A grant belongs to an ask or a card, exactly one (00246's CHECK).
func TestBrowserGrantsV2_ExactlyOneOfAskOrAction(t *testing.T) {
	d := openTestDB(t)
	_, session, ask := newBrowserAsk(t, d)
	card := newBrowserCard(t, d)
	now := BrowserStamp(time.Now())
	insert := func(g BrowserGrant) error {
		g.InstanceID, g.Domains, g.CreatedAt = "inst-a", []string{"example.com"}, now
		return d.WithTx(func(tx *sql.Tx) error { _, err := d.InsertBrowserGrantTx(tx, g); return err })
	}
	require.Error(t, insert(BrowserGrant{AskID: ask, ActionID: card, InstanceKey: sessionKey(session)}), "both")
	require.Error(t, insert(BrowserGrant{InstanceKey: sessionKey(session)}), "neither")
	require.Error(t, insert(BrowserGrant{AskID: ask, InstanceKey: "workbench:1"}), "an instance key of no known kind")
	require.NoError(t, insert(BrowserGrant{AskID: ask, InstanceKey: sessionKey(session)}))
	require.NoError(t, insert(BrowserGrant{ActionID: card, InstanceKey: "chat:5"}))
	wantRowCount(t, d, "browser_grants", 2)

	g, ok, err := d.PendingBrowserGrant(context.Background(), "chat:5", "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, card, g.ActionID)
	assert.Zero(t, g.AskID)
	assert.Empty(t, g.GrantedDomains)
	assert.Empty(t, g.CookieSource)
	assert.Empty(t, g.GrantedAt)

	_, err = d.Exec(`DELETE FROM agent_actions WHERE id = ?`, card)
	require.NoError(t, err)
	wantRowCount(t, d, "browser_grants", 1) // the card's grant cascades with it
}

// The upgrade keeps every old grant and audit row: a grant becomes its
// session's key with its server instance as the instance id, keeps its ask
// and is ended (no live instance survives); an ended one keeps its end.
func TestBrowserGrantsV2_UpgradeEndsOldRows(t *testing.T) {
	raw := openRawDBAtVersion(t, 245)
	_, err := raw.Exec(`PRAGMA foreign_keys = OFF`) // the seeded grants' asks are not seeded
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO browser_grants (ask_id, session_id, server_instance, domains, created_at, ended_at) VALUES
		(41, 7, 'x', '["example.com"]', '2026-12-12T10:00:00.000000000Z', NULL),
		(42, 8, 'y', '["example.org"]', '2026-12-12T10:00:00.000000000Z', '2026-12-12T11:00:00.000000000Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO browser_audit (id, session_id, ask_id, tool, host, bytes_out, ok, created_at)
		VALUES (3, 7, 41, 'browser_open', 'example.com', 10, 1, '2026-12-12T10:00:00.000000000Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`PRAGMA foreign_keys = ON`)
	require.NoError(t, err)

	applyNextMigration(t, raw)

	type row struct {
		ask              int64
		key, inst, ended string
		action           sql.NullInt64
	}
	read := func(ask int64) row {
		r := row{ask: ask}
		require.NoError(t, raw.QueryRow(`SELECT instance_key, instance_id, ended_at, action_id FROM browser_grants WHERE ask_id = ?`, ask).
			Scan(&r.key, &r.inst, &r.ended, &r.action))
		return r
	}
	a := read(41)
	assert.Equal(t, "session:7", a.key)
	assert.Equal(t, "x", a.inst)
	assert.NotEmpty(t, a.ended, "an open grant is ended by the upgrade")
	assert.Len(t, a.ended, len(browserTimeLayout), "the end is a browser stamp")
	assert.False(t, a.action.Valid)
	b := read(42)
	assert.Equal(t, "session:8", b.key)
	assert.Equal(t, "2026-12-12T11:00:00.000000000Z", b.ended, "an ended grant keeps its end")

	var ok sql.NullInt64
	var conv sql.NullInt64
	var host string
	require.NoError(t, raw.QueryRow(`SELECT ok, conversation_id, host FROM browser_audit WHERE id = 3`).Scan(&ok, &conv, &host))
	assert.Equal(t, sql.NullInt64{Int64: 1, Valid: true}, ok)
	assert.False(t, conv.Valid)
	assert.Equal(t, "example.com", host)
}

// Only the first reader of the answer writes the decision; an ended grant
// never becomes granted (spec §15: end wins).
func TestBrowserGrants_FirstReaderWins(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, session, ask := newBrowserAsk(t, d)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	id := insertTestGrant(t, d, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "inst-a",
		Domains: []string{"example.com", "example.org"}, CreatedAt: BrowserStamp(at)})

	_, err := d.SetBrowserGrantDecision(ctx, id, []string{"example.com"}, "cookies", at)
	require.Error(t, err, "an unknown cookie source")
	_, err = d.SetBrowserGrantDecision(ctx, id, []string{"bad..example"}, "none", at)
	require.Error(t, err, "an invalid granted domain")

	var wg sync.WaitGroup
	wins := make([]bool, 2)
	for i, src := range []string{"logins", "chrome"} {
		wg.Go(func() {
			won, err := d.SetBrowserGrantDecision(ctx, id, []string{"Example.COM"}, src, at.Add(time.Minute))
			assert.NoError(t, err)
			wins[i] = won
		})
	}
	wg.Wait()
	assert.NotEqual(t, wins[0], wins[1], "exactly one reader writes the decision")
	g, ok, err := d.PendingBrowserGrant(ctx, sessionKey(session), "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []string{"example.com"}, g.GrantedDomains)
	assert.Equal(t, map[bool]string{true: "logins", false: "chrome"}[wins[0]], g.CookieSource)
	assert.Equal(t, BrowserStamp(at.Add(time.Minute)), g.GrantedAt)

	other := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Again"})
	ended := insertTestGrant(t, d, BrowserGrant{AskID: other, InstanceKey: sessionKey(session), InstanceID: "inst-a",
		Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	require.NoError(t, d.EndBrowserGrant(ctx, ended, at.Add(time.Hour)))
	won, err := d.SetBrowserGrantDecision(ctx, ended, []string{"example.com"}, "none", at.Add(2*time.Hour))
	require.NoError(t, err)
	assert.False(t, won, "an ended grant never becomes granted")
	var grantedAt, endedAt string
	require.NoError(t, d.QueryRow(`SELECT granted_at, ended_at FROM browser_grants WHERE id = ?`, ended).Scan(&grantedAt, &endedAt))
	assert.Empty(t, grantedAt)
	assert.Equal(t, BrowserStamp(at.Add(time.Hour)), endedAt)

	require.NoError(t, d.EndBrowserGrant(ctx, ended, at.Add(3*time.Hour)))
	require.NoError(t, d.QueryRow(`SELECT ended_at FROM browser_grants WHERE id = ?`, ended).Scan(&endedAt))
	assert.Equal(t, BrowserStamp(at.Add(time.Hour)), endedAt, "an ended grant keeps its first end")
}

// Ending a chat's grant settles its card while it is pending, in one
// transaction; an answered card keeps its status.
func TestEndBrowserGrantWithdrawingAction(t *testing.T) {
	d := openTestDB(t)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	pending, answered := newBrowserCard(t, d), newBrowserCard(t, d)
	for _, card := range []int64{pending, answered} {
		insertTestGrant(t, d, BrowserGrant{ActionID: card, InstanceKey: "chat:5", InstanceID: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	}
	_, err := d.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = ?`, answered)
	require.NoError(t, err)
	ended := func(card int64) bool {
		var e sql.NullString
		require.NoError(t, d.QueryRow(`SELECT ended_at FROM browser_grants WHERE action_id = ?`, card).Scan(&e))
		return e.Valid
	}

	require.NoError(t, d.EndBrowserGrantWithdrawingAction(pending, at.Add(time.Hour)))
	a, err := d.GetAgentAction(pending)
	require.NoError(t, err)
	assert.Equal(t, "failed", a.Status)
	assert.Equal(t, BrowserGrantCardWithdrawn, a.Error)
	assert.NotEmpty(t, a.DismissedAt, "a withdrawn card waits on nobody")
	assert.True(t, ended(pending))

	require.NoError(t, d.EndBrowserGrantWithdrawingAction(answered, at.Add(time.Hour)))
	a, err = d.GetAgentAction(answered)
	require.NoError(t, err)
	assert.Equal(t, "approved", a.Status, "the owner's answer stays")
	assert.True(t, ended(answered))
}

// The workbench switch is on for a workbench made before 00247 too, and
// follows SetAgentBrowser.
func TestProjectsAgentBrowser_DefaultOnForExisting(t *testing.T) {
	raw := openRawDBAtVersion(t, 246)
	_, err := raw.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (9, 'acme', '/tmp/acme-wb')`)
	require.NoError(t, err)
	applyNextMigration(t, raw)
	var on int
	require.NoError(t, raw.QueryRow(`SELECT agent_browser FROM projects WHERE id = 9`).Scan(&on))
	assert.Equal(t, 1, on)
	_, err = raw.Exec(`UPDATE projects SET agent_browser = 2 WHERE id = 9`)
	assert.Error(t, err, "the switch is 0 or 1")

	d := openTestDB(t)
	ctx := context.Background()
	wb := newTestWorkbench(t, d)
	got, err := d.AgentBrowserEnabled(ctx, wb)
	require.NoError(t, err)
	assert.True(t, got)
	require.NoError(t, d.SetAgentBrowser(ctx, wb, false))
	got, err = d.AgentBrowserEnabled(ctx, wb)
	require.NoError(t, err)
	assert.False(t, got)
	require.NoError(t, d.SetAgentBrowser(ctx, wb, true))
	got, err = d.AgentBrowserEnabled(ctx, wb)
	require.NoError(t, err)
	assert.True(t, got)

	_, err = d.AgentBrowserEnabled(ctx, wb+100)
	require.ErrorIs(t, err, ErrWorkbenchNotFound)
	require.ErrorIs(t, d.SetAgentBrowser(ctx, wb+100, true), ErrWorkbenchNotFound)
}

// No row is on; the switch is one upserted row.
func TestAgentBrowserInChats_DefaultOnAndToggle(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	on, err := d.AgentBrowserInChats(ctx)
	require.NoError(t, err)
	assert.True(t, on)
	for range 2 {
		require.NoError(t, d.SetAgentBrowserInChats(ctx, false))
	}
	on, err = d.AgentBrowserInChats(ctx)
	require.NoError(t, err)
	assert.False(t, on)
	wantRowCount(t, d, "agent_browser_settings", 1)
	require.NoError(t, d.SetAgentBrowserInChats(ctx, true))
	on, err = d.AgentBrowserInChats(ctx)
	require.NoError(t, err)
	assert.True(t, on)
	_, err = d.Exec(`INSERT INTO agent_browser_settings (id, chats) VALUES (2, 1)`)
	assert.Error(t, err, "one row at most")
}

// A bound chat follows its workbench's switch only; an unbound chat follows
// the chat switch (S6: one switch decides, never two).
func TestChatSwitchFor_BoundFollowsWorkbenchOnly(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, _, ask := newBrowserAsk(t, d)
	chat := func(contextType, contextID any) int64 {
		res, err := d.Exec(`INSERT INTO chat_conversations (context_type, context_id, created_at, updated_at) VALUES (?, ?, 1, 1)`,
			contextType, contextID)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	bound := chat(chatContextAskExplain, fmt.Sprintf("%d:%d", wb, ask))
	unbound := chat(nil, nil)
	gone := chat(chatContextReviewer, fmt.Sprintf("%d:main", wb+100)) // its workbench was deleted
	for _, tc := range []struct{ workbench, chats bool }{{true, false}, {false, true}, {true, true}, {false, false}} {
		require.NoError(t, d.SetAgentBrowser(ctx, wb, tc.workbench))
		require.NoError(t, d.SetAgentBrowserInChats(ctx, tc.chats))
		for id, want := range map[int64]bool{bound: tc.workbench, unbound: tc.chats, gone: tc.chats} {
			on, err := d.ChatSwitchFor(ctx, id)
			require.NoError(t, err)
			assert.Equal(t, want, on, "chat %d with %+v", id, tc)
		}
	}
	on, err := d.ChatSwitchFor(ctx, unbound+100)
	require.Error(t, err, "a chat that does not exist")
	assert.False(t, on)
}

// A chat's audit row carries its conversation; a row inserted before the
// call ends reads as unfinished (OK nil).
func TestBrowserAudit_ConversationAndUnfinished(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConversationID: 5, Tool: "open", Host: "example.com", CreatedAt: at}))
	rows, err := d.BrowserAudit(ctx, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Nil(t, rows[0].OK)
	assert.Equal(t, int64(5), rows[0].ConversationID)
	assert.Zero(t, rows[0].AskID)
	assert.Equal(t, "example.com", rows[0].Host)
}

// The Down goes back to the 00230 shapes and keeps what fits them: a
// session's grant and audit row, an unfinished call as failed.
func TestBrowserGrantsV2_Down(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	_, session, ask := newBrowserAsk(t, d)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	insertTestGrant(t, d, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	insertTestGrant(t, d, BrowserGrant{ActionID: newBrowserCard(t, d), InstanceKey: "chat:5", InstanceID: "inst-b", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, Tool: "open", CreatedAt: at}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{ConversationID: 5, Tool: "open", CreatedAt: at}))

	require.NoError(t, gooseDownTo(d.DB, "migrations", 245))
	var gotAsk, gotSession, ok int64
	var instance string
	require.NoError(t, d.QueryRow(`SELECT ask_id, session_id, server_instance FROM browser_grants`).Scan(&gotAsk, &gotSession, &instance))
	assert.Equal(t, []any{ask, session, "inst-a"}, []any{gotAsk, gotSession, instance})
	require.NoError(t, d.QueryRow(`SELECT session_id, ok FROM browser_audit`).Scan(&gotSession, &ok))
	assert.Equal(t, []int64{session, 0}, []int64{gotSession, ok})
	wantRowCount(t, d, "browser_grants", 1)
	wantRowCount(t, d, "browser_audit", 1)
}

// The upgrade withdraws the open ask of a grant it ends, as
// EndBrowserGrantWithdrawingAsk does: an answer to it could open nothing.
// The open question of a sign-in goes with its browser. Every other ask stays as
// it was.
func TestBrowserGrantsV2_UpgradeWithdrawsOpenAsks(t *testing.T) {
	raw := openRawDBAtVersion(t, 245)
	_, err := raw.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'wb', '/tmp/wb')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO owner_asks (id, project_id, kind, title, status, answer, answered_at) VALUES
		(41, 1, 'question', 'open grant, open ask', 'open', '', ''),
		(42, 1, 'question', 'open grant, answered ask', 'answered', '{}', '2026-12-12T10:30:00Z'),
		(43, 1, 'question', 'open grant, delivered ask', 'delivered', '{}', '2026-12-12T10:30:00Z'),
		(44, 1, 'question', 'ended grant, open ask', 'open', '', ''),
		(45, 1, 'question', 'no grant', 'open', '', ''),
		(46, 1, 'question', 'open sign-in', 'open', '', ''),
		(47, 1, 'question', 'answered sign-in', 'answered', '{}', '2026-12-12T10:30:00Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO browser_grants (ask_id, session_id, server_instance, domains, created_at, ended_at) VALUES
		(41, 7, 'x', '["example.com"]', '2026-12-12T10:00:00.000000000Z', NULL),
		(42, 7, 'x', '["example.com"]', '2026-12-12T10:00:00.000000000Z', NULL),
		(43, 7, 'x', '["example.com"]', '2026-12-12T10:00:00.000000000Z', NULL),
		(44, 7, 'x', '["example.com"]', '2026-12-12T10:00:00.000000000Z', '2026-12-12T11:00:00.000000000Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO browser_sign_ins (ask_id, created_at) VALUES
		(46, '2026-12-12T10:10:00.000000000Z'), (47, '2026-12-12T10:10:00.000000000Z')`)
	require.NoError(t, err)

	applyNextMigration(t, raw)

	for id, want := range map[int64][2]string{
		41: {"withdrawn", WithdrawnByAgent}, 42: {"answered", ""}, 43: {"delivered", ""}, 44: {"open", ""}, 45: {"open", ""},
		46: {"withdrawn", WithdrawnByAgent}, 47: {"answered", ""},
	} {
		var status, reason, at string
		require.NoError(t, raw.QueryRow(`SELECT status, withdrawn_reason, withdrawn_at FROM owner_asks WHERE id = ?`, id).Scan(&status, &reason, &at))
		assert.Equal(t, want, [2]string{status, reason}, "ask %d", id)
		if want[0] != "withdrawn" {
			assert.Empty(t, at, "ask %d", id)
			continue
		}
		_, err := time.Parse(askCreatedAtLayout, at)
		assert.NoError(t, err, "ask %d: withdrawn_at %q", id, at)
	}
	var open int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM browser_grants WHERE ended_at IS NULL`).Scan(&open))
	assert.Zero(t, open, "every grant is ended")
	var ended string
	require.NoError(t, raw.QueryRow(`SELECT ended_at FROM browser_grants WHERE ask_id = 44`).Scan(&ended))
	assert.Equal(t, "2026-12-12T11:00:00.000000000Z", ended)
}

// A "New automation" chat names its workbench in its draft context id
// ("<draft>-wb<id>", written by the Desktop): it follows that workbench's
// switch only. An id that names no live workbench follows the chat switch.
func TestChatSwitchFor_AutomationDraftFollowsItsWorkbench(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb := newTestWorkbench(t, d)
	suffix := fmt.Sprintf("-wb%d", wb)
	bound := []string{"x" + suffix, "x-wb999" + suffix}
	unbound := []string{"x", "x-wb", "x-wb0", "x-wb+1", "x-wb 1", "x-wb1a", "x" + suffix + "-wb", "x-wb99999999999999999999",
		fmt.Sprintf("x-wb%d", wb+100)} // the last one's workbench was deleted
	chats := map[string]int64{}
	for _, contextID := range append(append([]string{}, bound...), unbound...) {
		res, err := d.Exec(`INSERT INTO chat_conversations (context_type, context_id, created_at, updated_at) VALUES (?, ?, 1, 1)`,
			chatContextAutomationDraft, contextID)
		require.NoError(t, err)
		chats[contextID], err = res.LastInsertId()
		require.NoError(t, err)
	}
	for _, tc := range []struct{ workbench, chats bool }{{false, true}, {true, false}} {
		require.NoError(t, d.SetAgentBrowser(ctx, wb, tc.workbench))
		require.NoError(t, d.SetAgentBrowserInChats(ctx, tc.chats))
		for _, contextID := range bound {
			on, err := d.ChatSwitchFor(ctx, chats[contextID])
			require.NoError(t, err)
			assert.Equal(t, tc.workbench, on, "%q with %+v", contextID, tc)
		}
		for _, contextID := range unbound {
			on, err := d.ChatSwitchFor(ctx, chats[contextID])
			require.NoError(t, err)
			assert.Equal(t, tc.chats, on, "%q with %+v", contextID, tc)
		}
	}
	// The resolver's other callers keep their rule: the turn's hint alone.
	got, err := d.ResolveChatWorkbench(chatContextAutomationDraft, "x"+suffix, 0)
	require.NoError(t, err)
	assert.Zero(t, got)
}

// A call's row is written before it runs (ok NULL) and finished after; the
// finish writes ok and the size only, once: a row already finished, or one
// that is gone, is an error and keeps its first outcome.
func TestBrowserAudit_StartThenFinish(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	first, err := d.StartBrowserAudit(ctx, BrowserAuditRow{SessionID: 3, AskID: 8, Tool: "open", Host: "example.com", CreatedAt: at})
	require.NoError(t, err)
	second, err := d.StartBrowserAudit(ctx, BrowserAuditRow{SessionID: 3, Tool: "read", CreatedAt: at})
	require.NoError(t, err)
	require.NotEqual(t, first, second)

	require.NoError(t, d.FinishBrowserAudit(ctx, first, true, 42))
	require.Error(t, d.FinishBrowserAudit(ctx, first, false, 7), "finished once")
	require.Error(t, d.FinishBrowserAudit(ctx, second+100, true, 1), "no such row")

	rows, err := d.BrowserAudit(ctx, 3)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, BrowserAuditRow{ID: first, SessionID: 3, AskID: 8, Tool: "open", Host: "example.com", BytesOut: 42, OK: new(true), CreatedAt: at}, rows[0])
	assert.Nil(t, rows[1].OK, "never finished")
}

// A chat's rows are read by its conversation; a session's rows and another
// chat's are not among them.
func TestBrowserChatAudit_OneConversation(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for _, r := range []BrowserAuditRow{
		{ConversationID: 5, Tool: "open", Host: "example.com", CreatedAt: at},
		{ConversationID: 6, Tool: "read", CreatedAt: at},
		{SessionID: 5, Tool: "act", CreatedAt: at},
		{ConversationID: 5, Tool: "eval", CreatedAt: at},
	} {
		require.NoError(t, d.InsertBrowserAudit(ctx, r))
	}
	rows, err := d.BrowserChatAudit(ctx, 5)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "open", rows[0].Tool)
	assert.Equal(t, "eval", rows[1].Tool)
	assert.Zero(t, rows[0].SessionID)
}

// The latest grant of a key is found whatever its instance and even once
// ended (the F10 answer reads it); the live list leaves ended rows out.
func TestBrowserGrants_LatestAndLive(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	_, session, ask := newBrowserAsk(t, d)
	_, ok, err := d.LatestBrowserGrant(ctx, sessionKey(session))
	require.NoError(t, err)
	require.False(t, ok)

	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	old := insertTestGrant(t, d, BrowserGrant{AskID: ask, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	chat := insertTestGrant(t, d, BrowserGrant{ActionID: newBrowserCard(t, d), InstanceKey: "chat:5", InstanceID: "inst-b", Domains: []string{"example.net"}, CreatedAt: BrowserStamp(at)})

	live, err := d.LiveBrowserGrants(ctx)
	require.NoError(t, err)
	require.Len(t, live, 2)

	require.NoError(t, d.EndBrowserGrant(ctx, old, at))
	g, ok, err := d.LatestBrowserGrant(ctx, sessionKey(session))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, old, g.ID)
	assert.True(t, g.EndedAt.Valid)
	assert.Equal(t, "inst-a", g.InstanceID)

	live, err = d.LiveBrowserGrants(ctx)
	require.NoError(t, err)
	require.Len(t, live, 1)
	assert.Equal(t, chat, live[0].ID)
}

// Only open sign-in asks of the session are listed: not a grant ask, not a
// plain one, not an answered or withdrawn one, not another session's.
func TestOpenBrowserSignins(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, session, grant := newBrowserAsk(t, d)
	insertTestGrant(t, d, BrowserGrant{AskID: grant, InstanceKey: sessionKey(session), InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(time.Now())})
	file := func(title string, signin bool) int64 {
		id := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: title})
		if signin {
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.InsertBrowserSigninTx(tx, id, time.Now()) }))
		}
		return id
	}
	file("plain", false)
	gone := file("withdrawn", true)
	require.NoError(t, d.WithdrawOwnerAsk(wb, gone, WithdrawnByAgent))
	open := file("open", true)

	got, err := d.OpenBrowserSignins(ctx, session)
	require.NoError(t, err)
	assert.Equal(t, []BrowserSignin{{AskID: open, Title: "open"}}, got)
	got, err = d.OpenBrowserSignins(ctx, session+1)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The workbench of a chat is its stored context's; a chat that is gone is
// ErrChatNotFound, never "no workbench".
func TestChatWorkbenchFor_MissingChatIsAnError(t *testing.T) {
	d := openTestDB(t)
	_, err := d.ChatWorkbenchFor(404)
	require.ErrorIs(t, err, ErrChatNotFound)
	on, err := d.ChatSwitchFor(context.Background(), 404)
	require.ErrorIs(t, err, ErrChatNotFound)
	assert.False(t, on)
}

// The reader's end of a dead answer touches only a grant that was never
// given and has not ended: the first end stays, and a granted row stays live.
func TestEndUngrantedBrowserGrant(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	insert := func(key string) int64 {
		return insertTestGrant(t, d, BrowserGrant{ActionID: newBrowserCard(t, d), InstanceKey: key, InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	}
	refused, granted := insert("chat:1"), insert("chat:2")
	won, err := d.SetBrowserGrantDecision(ctx, granted, []string{"example.com"}, "none", at)
	require.NoError(t, err)
	require.True(t, won)
	for _, when := range []time.Time{at, at.Add(time.Hour)} {
		require.NoError(t, d.EndUngrantedBrowserGrant(ctx, refused, when))
		require.NoError(t, d.EndUngrantedBrowserGrant(ctx, granted, when))
	}
	g, _, err := d.LatestBrowserGrant(ctx, "chat:1")
	require.NoError(t, err)
	assert.Equal(t, BrowserStamp(at), g.EndedAt.String)
	g, _, err = d.LatestBrowserGrant(ctx, "chat:2")
	require.NoError(t, err)
	assert.False(t, g.EndedAt.Valid)
}
