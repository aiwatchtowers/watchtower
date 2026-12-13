package db

import (
	"context"
	"database/sql"
	"path/filepath"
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

func insertTestGrant(t *testing.T, d *DB, g BrowserGrant) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.InsertBrowserGrantTx(tx, g) }))
}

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
	insertTestGrant(t, d, BrowserGrant{AskID: ask, SessionID: session, ServerInstance: "inst-a", Domains: []string{"Example.ORG."}, CreatedAt: t0})
	g, ok, err := d.PendingBrowserGrant(ctx, "inst-a")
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
		return d.InsertBrowserGrantTx(tx, BrowserGrant{AskID: ask, SessionID: session, ServerInstance: "inst-a", Domains: []string{"example.com", bad}, CreatedAt: now})
	}), "a grant with an invalid domain is refused")
	insertTestGrant(t, d, BrowserGrant{AskID: ask, SessionID: session, ServerInstance: "inst-a", Domains: []string{"\u0130.example"}, CreatedAt: now})
	g, ok, err := d.PendingBrowserGrant(ctx, "inst-a")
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
	insertTestGrant(t, d, BrowserGrant{AskID: mine, SessionID: session, ServerInstance: "inst-a", Domains: []string{"example.com", "example.org"}, CreatedAt: at})
	insertTestGrant(t, d, BrowserGrant{AskID: theirs, SessionID: session, ServerInstance: "inst-b", Domains: []string{"example.net"}, CreatedAt: at})

	g, ok, err := d.PendingBrowserGrant(ctx, "inst-a")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, mine, g.AskID)
	assert.Equal(t, session, g.SessionID)
	assert.Equal(t, []string{"example.com", "example.org"}, g.Domains)
	assert.True(t, g.CreatedAt.Equal(at))
	assert.True(t, g.EndedAt.IsZero())

	_, ok, err = d.PendingBrowserGrant(ctx, "inst-c")
	require.NoError(t, err)
	assert.False(t, ok, "no grant of another instance")

	require.NoError(t, d.EndBrowserGrant(ctx, mine, at.Add(time.Hour)))
	_, ok, err = d.PendingBrowserGrant(ctx, "inst-a")
	require.NoError(t, err)
	assert.False(t, ok, "an ended grant is not pending")
	g, ok, err = d.PendingBrowserGrant(ctx, "inst-b")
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
		insertTestGrant(t, d, BrowserGrant{AskID: id, SessionID: session, ServerInstance: "inst-a", Domains: []string{"example.com"}, CreatedAt: at})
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
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, AskID: ask, Tool: "browser_open", Host: "example.com", BytesOut: 120, OK: true, CreatedAt: at}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, Tool: "browser_read", OK: false, CreatedAt: at.Add(time.Second)}))
	require.NoError(t, d.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session + 1, Tool: "browser_open", OK: true, CreatedAt: at}))

	rows, err := d.BrowserAudit(ctx, session)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "browser_open", rows[0].Tool)
	assert.Equal(t, ask, rows[0].AskID)
	assert.Equal(t, "example.com", rows[0].Host)
	assert.Equal(t, int64(120), rows[0].BytesOut)
	assert.True(t, rows[0].OK)
	assert.True(t, rows[0].CreatedAt.Equal(at))
	assert.Equal(t, "browser_read", rows[1].Tool)
	assert.Zero(t, rows[1].AskID)
	assert.False(t, rows[1].OK)
}

// An ask is a grant ask only with a browser_grants row; deleting the ask
// takes its grant row with it.
func TestIsBrowserGrantAsk(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb, session, grant := newBrowserAsk(t, d)
	plain := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(session), Kind: asks.KindQuestion, Title: "Plain"})
	insertTestGrant(t, d, BrowserGrant{AskID: grant, SessionID: session, ServerInstance: "inst-a", Domains: []string{"example.com"}, CreatedAt: time.Now()})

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
				return writer.InsertBrowserGrantTx(tx, BrowserGrant{AskID: ask, SessionID: session, ServerInstance: "i", Domains: []string{"example.com"}, CreatedAt: now})
			})
		},
		"end grant": func() error { return writer.EndBrowserGrant(ctx, ask, now) },
		"insert audit": func() error {
			return writer.InsertBrowserAudit(ctx, BrowserAuditRow{SessionID: session, Tool: "browser_open", OK: true, CreatedAt: now})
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
