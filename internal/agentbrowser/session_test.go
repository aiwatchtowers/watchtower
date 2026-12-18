package agentbrowser

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/logcanary"
)

// testServer is a Server on the stub child and a fresh database, with no
// real requirements check, Keychain or browser profile.
type testServer struct {
	*Server
	d       *db.DB
	dbPath  string
	st      *stub
	wb, ts  int64
	sink    *logcanary.Sink
	imports int // import seam calls
}

func newTestServer(t *testing.T, knobs map[string]string) *testServer {
	t.Helper()
	st := newStub(t, knobs)
	path := filepath.Join(t.TempDir(), "wt.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	folder := t.TempDir()
	wb, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	ts, err := d.CreateTerminalSession(context.Background(), db.NewTerminalSession{WorkbenchID: wb, Kind: "claude",
		Title: "acme", FolderPath: folder, ClaudeSessionID: "c-1"})
	require.NoError(t, err)
	out := &testServer{d: d, dbPath: path, st: st, wb: wb, ts: ts, sink: &logcanary.Sink{}}
	out.Server = out.newServer(t, d)
	return out
}

// newServer is one more server instance on the same session and stub.
func (ts *testServer) newServer(t *testing.T, d *db.DB) *Server {
	t.Helper()
	s, err := NewServer(Config{DB: d, WorkbenchID: ts.wb, SessionID: ts.ts, OutputDir: ts.st.opts.OutputDir,
		Home: t.TempDir(), Logger: ts.sink.Logger()})
	require.NoError(t, err)
	s.requirements = func(context.Context) error { return nil }
	s.keychain = &fakeKeychain{err: ErrKeychainRefused}
	s.importChrome = func(context.Context, Keychain, []string) (StorageState, error) {
		ts.imports++
		return emptyState(), errors.New("no Chrome in tests")
	}
	s.importFirefox = func(context.Context, []string) (StorageState, error) {
		ts.imports++
		return emptyState(), errors.New("no Firefox in tests")
	}
	s.base = Options{command: ts.st.opts.command, env: ts.st.opts.env}
	t.Cleanup(s.Close)
	return s
}

func (ts *testServer) call(t *testing.T, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res := ts.Call(testCtx(t), name, args)
	require.NotNil(t, res)
	return res
}

func (ts *testServer) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, ts.d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// answer stores raw as the owner's answer to ask id.
func (ts *testServer) answer(t *testing.T, id int64, raw string) {
	t.Helper()
	_, err := ts.d.Exec(`UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = ? WHERE id = ?`,
		raw, "2026-12-12T00:00:00Z", id)
	require.NoError(t, err)
}

func (ts *testServer) ended(t *testing.T, id int64) bool {
	t.Helper()
	var at sql.NullString
	require.NoError(t, ts.d.QueryRow(`SELECT ended_at FROM browser_grants WHERE ask_id = ?`, id).Scan(&at))
	return at.Valid
}

// lastAsk is the newest ask's id.
func (ts *testServer) lastAsk(t *testing.T) int64 {
	t.Helper()
	var id int64
	require.NoError(t, ts.d.QueryRow(`SELECT MAX(id) FROM owner_asks`).Scan(&id))
	return id
}

func grantAnswer(label, other string) string {
	labels := []string{}
	if label != "" {
		labels = append(labels, label)
	}
	raw, _ := json.Marshal(map[string]any{"answers": []map[string]any{{"id": grantQuestionID, "labels": labels, "other": other}}})
	return string(raw)
}

func openArgs(domains ...string) map[string]any {
	list := make([]any, 0, len(domains))
	for _, d := range domains {
		list = append(list, d)
	}
	return map[string]any{"domains": list, "reason": "read the acme docs"}
}

// grant files the grant ask, answers it with label and opens the browser.
func (ts *testServer) grant(t *testing.T, label string, domains ...string) int64 {
	t.Helper()
	res := ts.call(t, toolOpen, openArgs(domains...))
	require.False(t, res.IsError, resultText(res))
	id := ts.lastAsk(t)
	ts.answer(t, id, grantAnswer(label, ""))
	res = ts.call(t, toolOpen, openArgs(domains...))
	require.False(t, res.IsError, resultText(res))
	require.Contains(t, resultText(res), "browser open on")
	return id
}

// startState is the storage state the n-th (0-based) start of the stub got.
func (ts *testServer) startState(t *testing.T, n int) StorageState {
	t.Helper()
	starts := ts.st.starts(t)
	require.Greater(t, len(starts), n)
	var st StorageState
	require.NoError(t, json.Unmarshal([]byte(starts[n].State), &st))
	return st
}

func cookieValues(st StorageState) map[string]string {
	out := map[string]string{}
	for _, c := range st.Cookies {
		out[c.Name+"@"+c.Domain] = c.Value
	}
	return out
}

func saveLoginRow(t *testing.T, d *db.DB, domain string, st StorageState) {
	t.Helper()
	raw, err := json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, d.UpsertBrowserLogin(context.Background(), db.BrowserLogin{Domain: domain, StorageState: string(raw),
		Source: "session", UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}))
}

// Without the requirements browser_open says why and files nothing.
func TestOpenRequirementsMissingFilesNoAsk(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.requirements = func(context.Context) error { return errors.New("Node.js 18 or newer is not installed") }
	res := ts.call(t, toolOpen, openArgs("example.com"))
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "Node.js")
	assert.Zero(t, ts.count(t, "owner_asks"))
	assert.Zero(t, ts.count(t, "browser_grants"))
	assert.Empty(t, ts.st.starts(t))
}

// Carry 1: the ask is bound to the configured terminal session; a server
// without one refuses.
func TestOpenFilesOneAskBoundToTheSession(t *testing.T) {
	ts := newTestServer(t, nil)
	res := ts.call(t, toolOpen, openArgs("example.com", "https://Docs.Example.org/path?q=1"))
	require.False(t, res.IsError, resultText(res))
	id := ts.lastAsk(t)
	assert.Contains(t, resultText(res), "waits for the owner")

	var wb, session int64
	var kind, origin string
	require.NoError(t, ts.d.QueryRow(`SELECT project_id, session_id, kind, origin FROM owner_asks WHERE id = ?`, id).
		Scan(&wb, &session, &kind, &origin))
	assert.Equal(t, ts.wb, wb)
	assert.Equal(t, ts.ts, session)
	assert.Equal(t, "question", kind)
	assert.Equal(t, "agent", origin)
	g, ok, err := ts.d.PendingBrowserGrant(context.Background(), ts.instanceKey(), ts.instance)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, id, g.AskID)
	assert.Equal(t, []string{"example.com", "docs.example.org"}, g.Domains)

	// Before the answer: nothing new, nothing starts.
	res = ts.call(t, toolOpen, openArgs("example.com"))
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "still waits")
	assert.Equal(t, 1, ts.count(t, "owner_asks"))
	assert.Equal(t, 1, ts.count(t, "browser_grants"))
	assert.Empty(t, ts.st.starts(t))

	// No session: refused, nothing filed.
	other := newTestServer(t, nil)
	other.cfg.SessionID = 0
	res = other.call(t, toolOpen, openArgs("example.com"))
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "no terminal session")
	assert.Zero(t, other.count(t, "owner_asks"))
}

// Without a trusted session every tool refuses, browser_close included:
// no requirement probe, no ask, no browser (fix round 3, item 4).
func TestEveryToolRefusesWithoutASession(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.cfg.SessionID = 0
	probes := 0
	ts.requirements = func(context.Context) error { probes++; return nil }
	for _, tool := range ServerTools() {
		res := ts.call(t, tool.Name, openArgs("example.com"))
		require.True(t, res.IsError, tool.Name)
		assert.Contains(t, resultText(res), "no terminal session", tool.Name)
	}
	assert.Zero(t, probes)
	assert.Zero(t, ts.count(t, "owner_asks"))
	assert.Empty(t, ts.st.starts(t))
}

func TestOpenRefusesBadDomains(t *testing.T) {
	ts := newTestServer(t, nil)
	for _, domains := range [][]string{{}, {"com"}, {"co.uk"}, {"localhost"}, {"2.3.4"}, {"1.2.3.4"}, {"example.com", "10.0.0.1"}} {
		res := ts.call(t, toolOpen, openArgs(domains...))
		assert.True(t, res.IsError, "%v", domains)
	}
	res := ts.call(t, toolOpen, map[string]any{"domains": []any{"example.com"}})
	assert.True(t, res.IsError, "no reason")
	assert.Zero(t, ts.count(t, "owner_asks"))
}

func TestParseGrantAnswer(t *testing.T) {
	req := []string{"example.com"}
	cases := []struct {
		name    string
		raw     string
		refused bool
		domains []string
		cookies cookieSource
	}{
		{"saved", grantAnswer(optSaved, ""), false, req, cookiesSaved},
		{"chrome", grantAnswer(optChrome, ""), false, req, cookiesChrome},
		{"firefox", grantAnswer(optFirefox, ""), false, req, cookiesFirefox},
		{"none", grantAnswer(optNone, ""), false, req, cookiesNone},
		{"other replaces the domains", grantAnswer(optSaved, "docs.example.com\nexample.org, acme.example.net"), false,
			[]string{"docs.example.com", "example.org", "acme.example.net"}, cookiesSaved},
		{"other alone: no cookies", grantAnswer("", "example.org"), false, []string{"example.org"}, cookiesNone},
		{"dismissed", `{"answers":[],"dismissed":true}`, true, nil, 0},
		{"no option", grantAnswer("", ""), true, nil, 0},
		{"unknown option", grantAnswer("Allow everything", ""), true, nil, 0},
		{"other not a domain", grantAnswer(optSaved, "please do not"), true, nil, 0},
		{"other a public suffix", grantAnswer(optSaved, "co.uk"), true, nil, 0},
		{"two options", `{"answers":[{"id":"access","labels":["` + optSaved + `","` + optNone + `"]}]}`, true, nil, 0},
		{"garbage", `not json`, true, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, _ := parseGrantAnswer(c.raw, req)
			assert.Equal(t, c.refused, d.refused)
			if !c.refused {
				assert.Equal(t, c.domains, d.domains)
				assert.Equal(t, c.cookies, d.cookies)
			}
		})
	}
}

// An answer that refuses ends the grant and starts nothing.
func TestOpenRefusedAnswerEndsTheGrant(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.call(t, toolOpen, openArgs("example.com"))
	id := ts.lastAsk(t)
	ts.answer(t, id, `{"answers":[],"dismissed":true}`)
	res := ts.call(t, toolOpen, openArgs("example.com"))
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "refused")
	assert.True(t, ts.ended(t, id))
	assert.Empty(t, ts.st.starts(t))
}

// Saved logins and Chrome's cookies are merged (Chrome wins a clash),
// cut to the granted domains, and reach the child's storage state.
func TestOpenMergesSavedLoginsWithChromeImport(t *testing.T) {
	ts := newTestServer(t, nil)
	saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{
		{Name: "sid", Value: "saved", Domain: ".example.com", Path: "/"},
		{Name: "keep", Value: "saved-only", Domain: "app.example.com", Path: "/"},
		{Name: "leak", Value: "x", Domain: ".notexample.com", Path: "/"},
	}, Origins: []Origin{{Origin: "https://app.example.com"}, {Origin: "https://notexample.com"}}})
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".example.com", "from-chrome", true),
			path: "/", sameSite: 1},
		chromeRow{host: ".notexample.com", name: "other", value: "x", path: "/", sameSite: 1})
	kc := &fakeKeychain{password: testChromePassword}
	ts.keychain = kc
	ts.importChrome = func(ctx context.Context, k Keychain, d []string) (StorageState, error) {
		return ImportChrome(ctx, root, k, d)
	}
	ts.grant(t, optChrome, "example.com")
	got := ts.startState(t, 0)
	assert.Equal(t, map[string]string{"sid@.example.com": "from-chrome", "keep@app.example.com": "saved-only"}, cookieValues(got))
	require.Len(t, got.Origins, 1)
	assert.Equal(t, "https://app.example.com", got.Origins[0].Origin)
	assert.Equal(t, 1, kc.calls)
}

// "Allow, no cookies" starts clean: no saved login, no import.
func TestOpenNoCookiesStartsClean(t *testing.T) {
	ts := newTestServer(t, nil)
	saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "saved", Domain: ".example.com"}}})
	ts.grant(t, optNone, "example.com")
	assert.Empty(t, ts.startState(t, 0).Cookies)
	assert.Zero(t, ts.imports)
}

// A failed import starts the browser with the saved logins only and says
// why; a Keychain that does not answer by the deadline is the same path
// (carry 5).
func TestOpenFailedImportStartsWithoutImportedCookies(t *testing.T) {
	for _, c := range []struct {
		name, label, want string
		setup             func(t *testing.T, ts *testServer)
	}{
		{"keychain refused", optChrome, "the Keychain refused", func(t *testing.T, ts *testServer) {
			root, _ := chromeFixture(t, "24", chromeRow{host: ".example.com", name: "sid",
				enc: encryptChrome(t, testChromePassword, ".example.com", "from-chrome", true), path: "/"})
			ts.keychain = &fakeKeychain{err: ErrKeychainRefused}
			ts.importChrome = func(ctx context.Context, k Keychain, d []string) (StorageState, error) {
				return ImportChrome(ctx, root, k, d)
			}
		}},
		{"keychain past the deadline", optChrome, "did not answer in time", func(t *testing.T, ts *testServer) {
			root, _ := chromeFixture(t, "24", chromeRow{host: ".example.com", name: "sid",
				enc: encryptChrome(t, testChromePassword, ".example.com", "from-chrome", true), path: "/"})
			// The server's clock runs a deadline behind: the import's
			// deadline has passed already, no wall-clock wait.
			ts.now = func() time.Time { return time.Now().Add(-2 * keychainDeadline) }
			ts.keychain = blockingKeychain{}
			ts.importChrome = func(ctx context.Context, k Keychain, d []string) (StorageState, error) {
				return ImportChrome(ctx, root, k, d)
			}
		}},
		{"unknown cookie version", optChrome, "format this version does not read", func(t *testing.T, ts *testServer) {
			root, _ := chromeFixture(t, "24", chromeRow{host: ".example.com", name: "sid", enc: []byte("v99garbage"), path: "/"})
			ts.keychain = &fakeKeychain{password: testChromePassword}
			ts.importChrome = func(ctx context.Context, k Keychain, d []string) (StorageState, error) {
				return ImportChrome(ctx, root, k, d)
			}
		}},
		{"no Firefox profile", optFirefox, "profile could not be read", func(t *testing.T, ts *testServer) {
			root := t.TempDir()
			ts.importFirefox = func(ctx context.Context, d []string) (StorageState, error) { return ImportFirefox(ctx, root, d) }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := newTestServer(t, nil)
			saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: "keep", Value: "saved", Domain: ".example.com", Path: "/"}}})
			c.setup(t, ts)
			ts.call(t, toolOpen, openArgs("example.com"))
			ts.answer(t, ts.lastAsk(t), grantAnswer(c.label, ""))
			res := ts.call(t, toolOpen, openArgs("example.com"))
			require.False(t, res.IsError, resultText(res))
			assert.Contains(t, resultText(res), "were not imported")
			assert.Contains(t, resultText(res), c.want)
			assert.Equal(t, map[string]string{"keep@.example.com": "saved"}, cookieValues(ts.startState(t, 0)))
		})
	}
}

// blockingKeychain answers only when its context ends.
type blockingKeychain struct{}

func (blockingKeychain) ChromePassword(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// BROWSER-01: a grant lasts one browser. Closing ends it and the next
// open asks again; another server instance never honours it; the server's
// exit leaves nothing usable.
func TestBROWSER01_GrantEndsWithTheBrowser(t *testing.T) {
	t.Run("browser_close", func(t *testing.T) {
		ts := newTestServer(t, nil)
		id := ts.grant(t, optNone, "example.com")
		res := ts.call(t, toolClose, map[string]any{"save_logins": false})
		require.False(t, res.IsError, resultText(res))
		assert.True(t, ts.ended(t, id))
		ts.st.waitAllGone(t)

		res = ts.call(t, toolOpen, openArgs("example.com"))
		require.False(t, res.IsError, resultText(res))
		assert.Contains(t, resultText(res), "waits for the owner")
		assert.Equal(t, 2, ts.count(t, "owner_asks"), "a new ask")
		assert.Len(t, ts.st.starts(t), 1, "the answered ask did not start a second browser")
	})
	t.Run("another server instance", func(t *testing.T) {
		ts := newTestServer(t, nil)
		ts.call(t, toolOpen, openArgs("example.com"))
		id := ts.lastAsk(t)
		ts.answer(t, id, grantAnswer(optNone, ""))

		next := ts.newServer(t, ts.d)
		res := next.Call(testCtx(t), toolOpen, openArgs("example.com"))
		require.False(t, res.IsError, resultText(res))
		assert.Contains(t, resultText(res), "waits for the owner", "the earlier instance's answered grant is not honoured")
		assert.NotEqual(t, id, ts.lastAsk(t))
		assert.Empty(t, ts.st.starts(t))
	})
	t.Run("server exit", func(t *testing.T) {
		ts := newTestServer(t, nil)
		running := ts.grant(t, optNone, "example.com")
		// A result file of the running browser: Close removes it.
		require.NoError(t, os.WriteFile(filepath.Join(ts.grantDir(running), outputFilePrefix+"page.md"), []byte("x"), 0o600))
		ts.Close()
		ts.st.waitAllGone(t)
		assert.True(t, ts.ended(t, running))
		_, ok, err := ts.d.PendingBrowserGrant(context.Background(), ts.instanceKey(), ts.instance)
		require.NoError(t, err)
		assert.False(t, ok)
		assertNoOutputFiles(t, ts.cfg.OutputDir)
		res := ts.call(t, toolOpen, openArgs("example.com"))
		require.True(t, res.IsError)
		assert.Equal(t, 1, ts.count(t, "owner_asks"), "a closed server files nothing")
	})
	t.Run("server exit with an answered grant not started", func(t *testing.T) {
		ts := newTestServer(t, nil)
		ts.call(t, toolOpen, openArgs("example.com"))
		id := ts.lastAsk(t)
		ts.answer(t, id, grantAnswer(optNone, ""))
		ts.Close()
		assert.True(t, ts.ended(t, id))
		assert.Empty(t, ts.st.starts(t))
		var answer string
		require.NoError(t, ts.d.QueryRow(`SELECT answer FROM owner_asks WHERE id = ?`, id).Scan(&answer))
		assert.Equal(t, "answered", ts.askStatus(t, id), "the owner's answer stays")
		assert.Equal(t, grantAnswer(optNone, ""), answer)
	})
	t.Run("server exit with the grant ask unanswered", func(t *testing.T) {
		ts := newTestServer(t, nil)
		ts.call(t, toolOpen, openArgs("example.com"))
		id := ts.lastAsk(t)
		ts.Close()
		assert.True(t, ts.ended(t, id))
		assert.Equal(t, "withdrawn", ts.askStatus(t, id), "the owner is not left an ask that waits for nothing")
		assert.Empty(t, ts.st.starts(t))
	})
	t.Run("server exit when withdrawing the ask fails", func(t *testing.T) {
		ts := newTestServer(t, nil)
		ts.call(t, toolOpen, openArgs("example.com"))
		id := ts.lastAsk(t)
		_, err := ts.d.Exec(`CREATE TRIGGER fail_withdraw BEFORE UPDATE OF status ON owner_asks
			BEGIN SELECT RAISE(ABORT, 'withdraw refused'); END`)
		require.NoError(t, err)
		ts.Close()
		assert.False(t, ts.ended(t, id), "one transaction: the grant row is not ended without the withdraw")
		assert.Equal(t, "open", ts.askStatus(t, id))
		assert.Empty(t, ts.st.starts(t))
	})
}

// assertNoOutputFiles fails when dir still holds a result file.
// A grant's dir is gone with all it held (downloads included).
func assertNoOutputFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), outputFilePrefix), e.Name())
		assert.False(t, strings.HasPrefix(e.Name(), grantDirPrefix), e.Name())
	}
}

func TestBROWSER02_DomainAllowed(t *testing.T) {
	granted := []string{"example.com", "docs.example.org"}
	for host, want := range map[string]bool{
		"example.com": true, "EXAMPLE.com.": true, "app.example.com": true, "a.b.example.com:8443": true,
		"notexample.com": false, "example.com.evil.net": false, "example.org": false, "docs.example.org": true,
		"x.docs.example.org": true, "": false, "com": false,
	} {
		assert.Equal(t, want, DomainAllowed(host, granted), host)
	}
	for raw, want := range map[string]bool{
		"about:blank": true, "https://app.example.com/x?q=1": true, "http://example.com": true,
		"https://notexample.com/": false, "file:///etc/hosts": false, "javascript:alert(1)": false,
		"data:text/html,x": false, "about:blank#x": false, "": false,
	} {
		assert.Equal(t, want, urlAllowed(raw, granted), raw)
	}
}

// A suffix from the list's private section (a hosting service's shared
// suffix) is refused with a hint to grant the site's own subdomain; an
// ICANN suffix keeps the plain refusal.
func TestGrantDomainSharedHostingSuffix(t *testing.T) {
	_, err := grantDomain("https://github.io/")
	require.Error(t, err)
	assert.Equal(t, "github.io is a shared-hosting suffix: grant the site's own subdomain", err.Error())
	got, err := grantDomain("acme.github.io")
	require.NoError(t, err)
	assert.Equal(t, "acme.github.io", got)
	_, err = grantDomain("co.uk")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a public suffix, not a site")
}

// BROWSER-02: a navigation outside the grant never reaches the child.
func TestBROWSER02_NavigateOutsideIsRefused(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, NavigateTool, map[string]any{"url": "https://notexample.com/login?token=zqsecret"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "notexample.com")
	assert.NotContains(t, resultText(res), "zqsecret")
	for _, c := range ts.st.calls(t) {
		if c.Tool == NavigateTool {
			assert.NotContains(t, c.Input["url"], "notexample", "reached the child")
		}
	}
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, NavigateTool, last.Tool)
	assert.Equal(t, "notexample.com", last.Host)
	assert.Equal(t, new(false), last.OK)
}

// BROWSER-02 / carry 3: a redirect off the grant sends the tab to
// about:blank and says which host, never the query.
func TestBROWSER02_RedirectOutsideIsBlanked(t *testing.T) {
	ts := newTestServer(t, map[string]string{stubRedirectEnv: "https://example.com/go https://evil.example.net/landing?q=zqsecret"})
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, NavigateTool, map[string]any{"url": "https://example.com/go"})
	require.True(t, res.IsError, resultText(res))
	assert.Contains(t, resultText(res), "evil.example.net")
	assert.NotContains(t, resultText(res), "zqsecret")
	var blanked bool
	for _, c := range ts.st.calls(t) {
		if c.Tool == NavigateTool && c.Input["url"] == blankPage {
			blanked = true
		}
	}
	assert.True(t, blanked, "the tab went to about:blank")
	assert.Equal(t, blankPage, ts.current().l.PageURL())

	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, new(false), last.OK)
	for _, r := range rows {
		assert.NotContains(t, r.Host, "zqsecret")
	}
	// The browser stays usable on the grant.
	res = ts.call(t, NavigateTool, map[string]any{"url": "https://example.com/docs"})
	require.False(t, res.IsError, resultText(res))
}

// BROWSER-03 and FILES-01: one audit row per tool call, carrying hosts and
// sizes only; neither rows nor logs carry page text, the reason or a
// query string.
func TestBROWSER03_OneAuditRowPerCallNoContent(t *testing.T) {
	c := logcanary.Text
	ts := newTestServer(t, nil)
	calls := []struct {
		tool string
		args map[string]any
	}{
		{toolOpen, map[string]any{"domains": []any{"example.com"}, "reason": c("open.reason")}},
		{toolOpen, map[string]any{"domains": []any{"example.com"}, "reason": c("open.reason")}},
		{NavigateTool, map[string]any{"url": "https://example.com/p?q=" + c("url.query")}},
		{"browser_read", nil},
		{NavigateTool, map[string]any{"url": "https://notexample.com/?q=" + c("url.query")}},
		{toolClose, map[string]any{"save_logins": false}},
	}
	for i, call := range calls {
		res := ts.call(t, call.tool, call.args)
		if i == 0 {
			ts.answer(t, ts.lastAsk(t), grantAnswer(optNone, ""))
		}
		if call.tool == "browser_read" {
			require.False(t, res.IsError, resultText(res))
			require.Contains(t, resultText(res), c("page.text"), "the page text reached the agent, so the log checks below test it")
		}
	}
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	require.Len(t, rows, len(calls))
	for i, r := range rows {
		assert.Equal(t, calls[i].tool, r.Tool)
		assert.NotContains(t, r.Host, "?")
		assert.NotContains(t, r.Host, logcanary.Marker)
		assert.Equal(t, ts.ts, r.SessionID)
	}
	assert.Equal(t, "example.com", rows[2].Host)
	assert.Equal(t, new(true), rows[3].OK)
	assert.Positive(t, rows[3].BytesOut)
	assert.Equal(t, new(false), rows[4].OK)
	var text int
	require.NoError(t, ts.d.QueryRow(`SELECT COUNT(*) FROM browser_audit WHERE tool LIKE '%' || ? || '%' OR host LIKE '%' || ? || '%'`,
		logcanary.Marker, logcanary.Marker).Scan(&text))
	assert.Zero(t, text)
	require.Contains(t, ts.sink.String(), "agentbrowser: ")
	ts.sink.AssertClean(t)
}

// FILES-01 over the failure paths: a refused import, a busy close, a
// Watchman answer and a sign-in log ids and sizes only.
func TestFILES01_AgentBrowser(t *testing.T) {
	c := logcanary.Text
	sink := logcanary.Capture(t)
	ts := newTestServer(t, nil)
	ts.sink = sink
	ts.Server = ts.newServer(t, ts.d)
	saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: c("cookie.name"), Value: c("cookie.value"), Domain: ".example.com"}}})
	ts.call(t, toolOpen, map[string]any{"domains": []any{"example.com"}, "reason": c("open.reason")})
	ts.answer(t, ts.lastAsk(t), grantAnswer(optChrome, ""))
	res := ts.call(t, toolOpen, openArgs("example.com"))
	require.False(t, res.IsError, resultText(res))
	ts.call(t, NavigateTool, map[string]any{"url": "https://example.com/" + c("url.path") + "?q=" + c("url.query")})
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	ts.answer(t, ts.lastAsk(t), `{"answers":[{"id":"signin","labels":["Done"]}]}`)
	ts.call(t, "browser_read", nil)
	ts.call(t, toolClose, nil)
	// A Watchman-answered grant.
	ts.call(t, toolOpen, map[string]any{"domains": []any{"example.com"}, "reason": c("open.reason")})
	id := ts.lastAsk(t)
	ts.answer(t, id, `{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":"`+c("answer.other")+`"}]}`)
	require.NoError(t, ts.d.WithTx(func(tx *sql.Tx) error { return db.RecordOrchestratorAnswerTx(tx, id, 1, "2026-12-12T00:00:00Z") }))
	ts.call(t, toolOpen, openArgs("example.com"))
	log := sink.String()
	require.Contains(t, log, "agentbrowser: ")
	sink.AssertClean(t)
	assert.NotContains(t, log, "example.com", "the log carries ids, not domains")
}

// BROWSER-04, third layer: a grant answered by Watchman (its chat's stored
// answer, or the twin's claim) is refused, its row ended, and no browser
// starts; the same holds for a sign-in answer.
func TestBROWSER04_ReaderRejectsWatchmanAnswer(t *testing.T) {
	watchman := map[string]func(t *testing.T, ts *testServer, id int64){
		"orchestrator answer": func(t *testing.T, ts *testServer, id int64) {
			require.NoError(t, ts.d.WithTx(func(tx *sql.Tx) error { return db.RecordOrchestratorAnswerTx(tx, id, 1, "2026-12-12T00:00:00Z") }))
		},
		"twin claim": func(t *testing.T, ts *testServer, id int64) {
			_, err := ts.d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
				VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', '2026-12-12T00:00:00Z')`, ts.wb, ts.ts, id)
			require.NoError(t, err)
		},
	}
	for name, mark := range watchman {
		t.Run("grant/"+name, func(t *testing.T) {
			ts := newTestServer(t, nil)
			ts.call(t, toolOpen, openArgs("example.com"))
			id := ts.lastAsk(t)
			ts.answer(t, id, grantAnswer(optSaved, ""))
			mark(t, ts, id)
			res := ts.call(t, toolOpen, openArgs("example.com"))
			require.True(t, res.IsError)
			assert.Contains(t, resultText(res), "Watchman")
			assert.True(t, ts.ended(t, id))
			assert.Empty(t, ts.st.starts(t))
			assert.Nil(t, ts.current())
		})
		t.Run("signin/"+name, func(t *testing.T) {
			ts := newTestServer(t, nil)
			ts.grant(t, optNone, "example.com")
			res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
			require.False(t, res.IsError, resultText(res))
			id := ts.lastAsk(t)
			ts.answer(t, id, `{"answers":[{"id":"signin","labels":["Done"]}]}`)
			mark(t, ts, id)
			res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
			assert.Contains(t, resultText(res), "not answered by the owner")
			assert.Zero(t, ts.count(t, "browser_logins"))
			assert.Len(t, ts.st.starts(t), 2, "no headless restart")
		})
	}
}

// browser_close saves one login row per granted domain from the export,
// for a grant that loaded its saved logins; a domain the browser holds
// nothing for keeps its row (here: none).
func TestCloseSavesOneLoginPerGrantedDomain(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optSaved, "example.com", "example.org")
	res := ts.call(t, toolClose, nil)
	require.False(t, res.IsError, resultText(res))
	assert.Contains(t, resultText(res), "logins of 1 domain(s) saved")
	assert.Contains(t, resultText(res), "1 domain(s) left as saved before: the browser holds no login for them")
	logins, err := ts.d.BrowserLoginsFor(context.Background(), []string{"example.com", "example.org"})
	require.NoError(t, err)
	require.Len(t, logins, 1)
	assert.Equal(t, "example.com", logins[0].Domain)
	assert.Equal(t, "session", logins[0].Source)
	var st StorageState
	require.NoError(t, json.Unmarshal([]byte(logins[0].StorageState), &st))
	assert.Equal(t, map[string]string{"sid@.example.com": "exported"}, cookieValues(st))
	ts.st.waitAllGone(t)
}

// A grant that started without cookies never loaded the saved logins:
// browser_close leaves a saved login exactly as it was, even though the
// browser holds a cookie for the domain.
func TestCloseNoCookiesGrantKeepsSavedLogin(t *testing.T) {
	for _, answer := range []string{grantAnswer(optNone, ""), grantAnswer("", "example.com")} {
		ts := newTestServer(t, nil)
		saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "saved", Domain: ".example.com"}}})
		before, err := ts.d.BrowserLoginsFor(context.Background(), []string{"example.com"})
		require.NoError(t, err)
		require.Len(t, before, 1)

		ts.call(t, toolOpen, openArgs("example.com"))
		ts.answer(t, ts.lastAsk(t), answer)
		res := ts.call(t, toolOpen, openArgs("example.com"))
		require.False(t, res.IsError, resultText(res))
		res = ts.call(t, toolClose, nil)
		require.False(t, res.IsError, resultText(res))
		assert.Contains(t, resultText(res), "logins of 0 domain(s) saved")
		assert.Contains(t, resultText(res), "this grant started without their saved logins")

		after, err := ts.d.BrowserLoginsFor(context.Background(), []string{"example.com"})
		require.NoError(t, err)
		assert.Equal(t, before, after, "the saved row is unchanged")
		for _, c := range ts.st.calls(t) {
			assert.NotEqual(t, storageStateTool, c.Tool, "nothing exported")
		}
		ts.st.waitAllGone(t)
	}
}

// A busy database at close: the error is returned, the browser still
// stops, and the grant still ends (in memory when its row could not be
// written: the server never honours it again).
func TestCloseOnBusyDatabase(t *testing.T) {
	ts := newTestServer(t, nil)
	rw, err := db.OpenExistingRW(ts.dbPath, time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rw.Close() })
	ts.Server = ts.newServer(t, rw)
	id := ts.grant(t, optSaved, "example.com")

	holder, err := db.Open(ts.dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Close() })
	tx, err := holder.Begin()
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE projects SET name = name`)
	require.NoError(t, err)

	res := ts.Call(testCtx(t), toolClose, nil)
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "not saved")
	assert.Contains(t, resultText(res), "grant ended")
	ts.st.waitAllGone(t)
	assert.Nil(t, ts.current())
	require.NoError(t, tx.Rollback())

	assert.False(t, ts.ended(t, id), "the end did not reach the database")
	assert.Zero(t, ts.count(t, "browser_logins"))
	res = ts.Call(testCtx(t), toolOpen, openArgs("example.com"))
	require.False(t, res.IsError, resultText(res))
	assert.Contains(t, resultText(res), "waits for the owner", "the unended row is not honoured")
	assert.True(t, ts.ended(t, id), "ended once more when found")
	assert.Len(t, ts.st.starts(t), 1)
}

// browser_close with a grant still waiting withdraws its ask and ends it.
func TestCloseWithdrawsAPendingGrant(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.call(t, toolOpen, openArgs("example.com"))
	id := ts.lastAsk(t)
	res := ts.call(t, toolClose, nil)
	require.False(t, res.IsError, resultText(res))
	assert.Contains(t, resultText(res), "withdrawn")
	assert.True(t, ts.ended(t, id))
	var status string
	require.NoError(t, ts.d.QueryRow(`SELECT status FROM owner_asks WHERE id = ?`, id).Scan(&status))
	assert.Equal(t, "withdrawn", status)
}

// Carry 4: result files go at browser_close, and so does everything else
// the child wrote in the grant's dir: a download (named by the page) and
// the sign-in window's files. Files outside the grant dirs stay.
func TestCloseClearsResultFiles(t *testing.T) {
	ts := newTestServer(t, nil)
	id := ts.grant(t, optNone, "example.com")
	res := ts.call(t, NavigateTool, map[string]any{"url": "https://example.com/docs"})
	require.False(t, res.IsError, resultText(res))
	res = ts.call(t, "browser_read", nil)
	require.False(t, res.IsError, resultText(res))
	dir := ts.grantDir(id)
	require.NoError(t, os.WriteFile(filepath.Join(dir, outputFilePrefix+"x.md"), []byte("page"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "invoice-2026-12.pdf"), []byte("%PDF"), 0o600))
	require.NoError(t, os.MkdirAll(signinDir(dir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(signinDir(dir), "download-1.bin"), []byte("x"), 0o600))
	hold := filepath.Join(ts.cfg.OutputDir, ".wt-hold")
	require.NoError(t, os.WriteFile(hold, nil, 0o600))
	ts.call(t, toolClose, map[string]any{"save_logins": false})
	ts.st.waitAllGone(t)
	assertNoOutputFiles(t, ts.cfg.OutputDir)
	_, err := os.Stat(dir)
	assert.ErrorIs(t, err, fs.ErrNotExist, "the grant's dir is gone with its download")
	assert.FileExists(t, hold, "the host's own file stays")
}

// Sign-in: Done exports the window's state, writes the signin row, closes
// the window and restarts the headless browser with the login.
func TestSigninDoneSavesAndReloads(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, toolLogin, map[string]any{"domain": "app.example.com"})
	require.False(t, res.IsError, resultText(res))
	starts := ts.st.starts(t)
	require.Len(t, starts, 2)
	assert.NotContains(t, starts[1].Args, "--headless", "the sign-in window is visible")
	assert.Contains(t, starts[0].Args, "--headless")
	assert.Equal(t, 2, ts.count(t, "owner_asks"))
	var askKind string
	require.NoError(t, ts.d.QueryRow(`SELECT kind FROM owner_asks WHERE id = ?`, ts.lastAsk(t)).Scan(&askKind))
	assert.Equal(t, "question", askKind)
	assert.Equal(t, 1, ts.count(t, "browser_grants"), "a sign-in ask is no grant")
	ownerOnly, err := ts.d.IsBrowserGrantAsk(context.Background(), ts.lastAsk(t))
	require.NoError(t, err)
	assert.True(t, ownerOnly, "BROWSER-04: the sign-in ask is owner-only like a grant ask")

	// Still waiting: a second window is refused.
	res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "still waits")

	ts.answer(t, ts.lastAsk(t), `{"answers":[{"id":"signin","labels":["Done"]}]}`)
	res = ts.call(t, toolLogin, map[string]any{"domain": "app.example.com"})
	require.False(t, res.IsError, resultText(res))
	assert.Contains(t, resultText(res), "login saved")
	assert.Contains(t, resultText(res), "no new sign-in window was opened", "the agent knows its request did not start")
	logins, err := ts.d.BrowserLoginsFor(context.Background(), []string{"app.example.com"})
	require.NoError(t, err)
	require.Len(t, logins, 1)
	assert.Equal(t, "signin", logins[0].Source)
	starts = ts.st.starts(t)
	require.Len(t, starts, 3, "the headless browser restarted")
	assert.Contains(t, starts[2].Args, "--headless")
	assert.Equal(t, "exported", cookieValues(ts.startState(t, 2))["sid@.example.com"])
	res = ts.call(t, NavigateTool, map[string]any{"url": "https://example.com/"})
	require.False(t, res.IsError, resultText(res))
}

// BROWSER-02 / final review F3: every child of a grant (the headless
// browser, the sign-in window, the reload after Done) resolves exactly the
// grant's domains, and the grant cannot widen while a child runs: a second
// browser_open is refused without a launch.
func TestBROWSER02_GrantChildrenResolveOnlyItsDomains(t *testing.T) {
	ts := newTestServer(t, nil)
	fakeLaunches(t, ts)
	launch := ts.launch
	var domains [][]string
	ts.launch = func(ctx context.Context, opts Options) (browser, *Layer, error) {
		domains = append(domains, slices.Clone(opts.Domains))
		return launch(ctx, opts)
	}
	ts.grant(t, optNone, "example.com", "example.org")
	res := ts.call(t, toolOpen, map[string]any{"domains": []any{"evil.example.net"}, "reason": "more"})
	assert.Contains(t, resultText(res), "already open")
	res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	ts.answer(t, ts.lastAsk(t), signinDone)
	res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	grant := []string{"example.com", "example.org"}
	assert.Equal(t, [][]string{grant, grant, grant}, domains, "open, sign-in window, reload")
}

// BROWSER-02 / final review F3: an IP literal skips the host resolver
// rules, so the layer refuses it: no grant is ever an IP, and no URL on
// an IP literal (dotted, IPv6, a bare integer) passes the grant check,
// whatever the grant; a navigate there never reaches the child.
func TestBROWSER02_IPLiteralsRefused(t *testing.T) {
	for _, d := range []string{"192.0.2.1", "[2001:db8::1]", "http://192.0.2.1/", "2001:db8::1"} {
		_, err := grantDomains([]string{d})
		assert.Error(t, err, d)
	}
	for _, raw := range []string{"http://192.0.2.1/", "https://[2001:db8::1]/", "http://3221225985/", "http://0xc0000201/"} {
		assert.False(t, urlAllowed(raw, []string{"example.com"}), raw)
	}

	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, NavigateTool, map[string]any{"url": "http://192.0.2.1/"})
	require.True(t, res.IsError, resultText(res))
	for _, c := range (*launches)[0].callList() {
		if c.Tool == NavigateTool {
			assert.NotEqual(t, "http://192.0.2.1/", c.Args["url"])
		}
	}
}

// Sign-in: the owner closed the window before Done: nothing is saved.
func TestSigninWindowClosedBeforeDone(t *testing.T) {
	ts := newTestServer(t, map[string]string{stubModeEnv: "closed", stubModeFromEnv: "2"})
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	ts.answer(t, ts.lastAsk(t), `{"answers":[{"id":"signin","labels":["Done"]}]}`)
	res = ts.call(t, "browser_read", nil)
	assert.Contains(t, resultText(res), "window closed, nothing saved")
	assert.Zero(t, ts.count(t, "browser_logins"))
	assert.Len(t, ts.st.starts(t), 2)
	assert.NotNil(t, ts.current(), "the headless browser keeps running")
}

// Sign-in: browser_close while the window waits closes it and withdraws
// its ask; Cancel saves nothing.
func TestSigninClosedOrCancelled(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optNone, "example.com")
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	id := ts.lastAsk(t)
	res := ts.call(t, toolClose, map[string]any{"save_logins": false})
	assert.Contains(t, resultText(res), "was not answered")
	var status string
	require.NoError(t, ts.d.QueryRow(`SELECT status FROM owner_asks WHERE id = ?`, id).Scan(&status))
	assert.Equal(t, "withdrawn", status)
	ts.st.waitAllGone(t)

	ts2 := newTestServer(t, nil)
	ts2.grant(t, optNone, "example.com")
	ts2.call(t, toolLogin, map[string]any{"domain": "example.com"})
	ts2.answer(t, ts2.lastAsk(t), `{"answers":[{"id":"signin","labels":["Cancel"]}]}`)
	res = ts2.call(t, "browser_read", nil)
	assert.Contains(t, resultText(res), "cancelled")
	assert.Zero(t, ts2.count(t, "browser_logins"))
}

func TestSigninOutsideTheGrantIsRefused(t *testing.T) {
	ts := newTestServer(t, nil)
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError, "no browser open")
	ts.grant(t, optNone, "example.com")
	res = ts.call(t, toolLogin, map[string]any{"domain": "notexample.com"})
	require.True(t, res.IsError)
	assert.Len(t, ts.st.starts(t), 1)
}

// fakeBrowser is a fakeChild as a running browser (the launch seam).
type fakeBrowser struct {
	*fakeChild
	stopped atomic.Bool // Close and a failing call may both stop it
	export  string      // the storage-state export; exportedState when ""
}

func (f *fakeBrowser) ExportState(context.Context) ([]byte, error) {
	if f.export != "" {
		return []byte(f.export), nil
	}
	return []byte(exportedState), nil
}
func (f *fakeBrowser) Stop() { f.stopped.Store(true) }

// A session error (here the browser closed under the call) stops the
// browser and ends the grant: the agent must ask again.
func TestSessionFailureEndsTheGrant(t *testing.T) {
	ts := newTestServer(t, nil)
	fc := &fakeChild{t: t, url: "https://example.com/docs", html: "<html><body>x</body></html>"}
	fb := &fakeBrowser{fakeChild: fc}
	ts.launch = func(_ context.Context, opts Options) (browser, *Layer, error) {
		fc.dir = opts.OutputDir
		return fb, newLayer(fc, opts.OutputDir, nil), nil
	}
	id := ts.grant(t, optNone, "example.com")
	fc.callErr = ErrClosed
	res := ts.call(t, "browser_read", nil)
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "browser_open")
	assert.True(t, fb.stopped.Load())
	assert.True(t, ts.ended(t, id))
	assert.Nil(t, ts.current())
}

func TestMergeAndCutState(t *testing.T) {
	a := StorageState{Cookies: []Cookie{{Name: "sid", Value: "a", Domain: ".example.com", Path: "/"}}}
	b := StorageState{Cookies: []Cookie{{Name: "sid", Value: "b", Domain: ".example.com", Path: "/"},
		{Name: "sid", Value: "c", Domain: ".example.com", Path: "/x"}}}
	got := mergeState(a, b)
	assert.Equal(t, []string{"b", "c"}, []string{got.Cookies[0].Value, got.Cookies[1].Value})

	st := StorageState{Cookies: []Cookie{
		{Name: "parent", Domain: ".example.com"}, {Name: "sub", Domain: "x.app.example.com"},
		{Name: "suffix", Domain: ".com"}, {Name: "other", Domain: ".notexample.com"}, {Name: "bad", Domain: "exa mple.com"},
	}}
	var names []string
	for _, c := range stateFor(st, []string{"app.example.com"}).Cookies {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	assert.Equal(t, []string{"parent", "sub"}, names)

	// A host-only cookie (no leading dot) goes to its host alone: the
	// parent's is not copied into a subdomain's state.
	st = StorageState{Cookies: []Cookie{
		{Name: "hostonly", Domain: "example.com"}, {Name: "domain", Domain: ".example.com"},
		{Name: "own", Domain: "app.example.com"},
	}}
	names = nil
	for _, c := range stateFor(st, []string{"app.example.com"}).Cookies {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	assert.Equal(t, []string{"domain", "own"}, names)
	assert.Len(t, stateFor(st, []string{"example.com"}).Cookies, 3)
}

// A crash the session recovered from (ErrRestarted): the fresh browser
// went back to the last page, which the server checks against the grant
// before answering; the grant stays.
func TestRestartChecksTheGrantAgain(t *testing.T) {
	ts := newTestServer(t, nil)
	fc := &fakeChild{t: t, live: true, html: "<html><body>x</body></html>",
		tabs: []fakeTab{{title: "Docs", url: "https://example.com/docs", current: true}}}
	fb := &fakeBrowser{fakeChild: fc}
	ts.launch = func(_ context.Context, opts Options) (browser, *Layer, error) {
		fc.dir = opts.OutputDir
		return fb, newLayer(fc, opts.OutputDir, nil), nil
	}
	id := ts.grant(t, optNone, "example.com")
	for _, landing := range []string{"https://evil.example.net/after?q=zqsecret", "https://example.com/docs"} {
		armed := true
		fc.onCall = func(string) {
			if armed { // this call crashes; the restart lands on landing
				armed = false
				fc.callErr = ErrRestarted
				fc.mu.Lock()
				fc.tabs[0].url = landing
				fc.mu.Unlock()
				return
			}
			fc.callErr = nil
		}
		res := ts.call(t, "browser_read", nil)
		require.True(t, res.IsError)
		if strings.Contains(landing, "evil") {
			assert.Contains(t, resultText(res), "evil.example.net")
			assert.NotContains(t, resultText(res), "zqsecret")
			assert.Equal(t, blankPage, fc.tabs[0].url)
		} else {
			assert.Contains(t, resultText(res), "restarted")
		}
		assert.False(t, fb.stopped.Load())
		assert.False(t, ts.ended(t, id))
		assert.NotNil(t, ts.current())
	}
}

// fakeLaunches makes every launch a fakeBrowser over a fresh fakeChild on
// example.com (setup, when given, adjusts the n-th, 0-based); the list
// holds them in start order.
func fakeLaunches(t *testing.T, ts *testServer, setup ...func(n int, fb *fakeBrowser)) *[]*fakeBrowser {
	t.Helper()
	var out []*fakeBrowser
	ts.launch = func(_ context.Context, opts Options) (browser, *Layer, error) {
		fc := &fakeChild{t: t, dir: opts.OutputDir, url: "https://example.com/docs", html: "<html><body>x</body></html>"}
		fb := &fakeBrowser{fakeChild: fc}
		for _, f := range setup {
			f(len(out), fb)
		}
		out = append(out, fb)
		return fb, newLayer(fc, opts.OutputDir, nil), nil
	}
	return &out
}

func (ts *testServer) askStatus(t *testing.T, id int64) string {
	t.Helper()
	var status string
	require.NoError(t, ts.d.QueryRow(`SELECT status FROM owner_asks WHERE id = ?`, id).Scan(&status))
	return status
}

const signinDone = `{"answers":[{"id":"signin","labels":["Done"]}]}`

// Item 3: the sign-in window ends with its grant. A session failure that
// ends the grant stops the window and withdraws its ask.
func TestSigninWindowEndsWithItsGrant(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	id := ts.grant(t, optNone, "example.com")
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	signinAsk := ts.lastAsk(t)
	require.Len(t, *launches, 2)
	headless, window := (*launches)[0], (*launches)[1]

	headless.callErr = ErrClosed
	res = ts.call(t, "browser_read", nil)
	require.True(t, res.IsError)
	assert.True(t, ts.ended(t, id))
	assert.True(t, window.stopped.Load(), "the window went with its grant")
	assert.Equal(t, "withdrawn", ts.askStatus(t, signinAsk))
	assert.Nil(t, ts.signin)

	// A Done that lands later saves nothing: there is no window left.
	ts.answer(t, signinAsk, signinDone)
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	assert.Zero(t, ts.count(t, "browser_logins"))
}

// Item 3: an answer read after the window's grant was replaced saves
// nothing (settleSignin's own grant check).
func TestSigninSavesOnlyUnderItsGrant(t *testing.T) {
	ts := newTestServer(t, nil)
	fakeLaunches(t, ts)
	ts.grant(t, optNone, "example.com")
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	signinAsk := ts.lastAsk(t)
	ts.answer(t, signinAsk, signinDone)
	w := ts.signin
	w.grant++ // as if the window outlived its grant
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "nothing saved")
	assert.Zero(t, ts.count(t, "browser_logins"))
	assert.True(t, w.b.(*fakeBrowser).stopped.Load())
}

// Item 6: Done after the owner closed the window (the child still runs,
// the tabs are gone) keeps the saved login: the export would be empty.
func TestSigninDoneAfterTheWindowClosedKeepsTheSavedLogin(t *testing.T) {
	ts := newTestServer(t, nil)
	saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "old", Domain: ".example.com"}}})
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	_, err := ts.signin.b.Call(testCtx(t), "close_window", nil)
	require.NoError(t, err)
	ts.answer(t, ts.lastAsk(t), signinDone)
	res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "window closed, nothing saved")
	logins, err := ts.d.BrowserLoginsFor(context.Background(), []string{"example.com"})
	require.NoError(t, err)
	require.Len(t, logins, 1)
	assert.Contains(t, logins[0].StorageState, `"old"`)
	assert.Len(t, ts.st.starts(t), 2, "no reload")
}

// Item 7: a sign-in page that fails to open, or lands outside the grant,
// closes the window and files no ask.
func TestSigninFirstPageMustOpenInsideTheGrant(t *testing.T) {
	for name, knobs := range map[string]map[string]string{
		"navigation fails":   {stubModeEnv: "navfail", stubModeFromEnv: "2"},
		"redirected outside": {stubRedirectEnv: "https://example.com/ https://evil.example.net/x"},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t, knobs)
			ts.grant(t, optNone, "example.com")
			res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
			require.True(t, res.IsError)
			assert.Contains(t, resultText(res), "no ask was filed")
			assert.Equal(t, 1, ts.count(t, "owner_asks"), "only the grant's ask")
			assert.Nil(t, ts.signin)
			if name == "redirected outside" {
				assert.Contains(t, resultText(res), "evil.example.net")
				assert.NotContains(t, resultText(res), "/x")
			}
		})
	}
}

// Item 8: the window may go anywhere in the grant (SSO), but only the
// requested domain's state is saved.
func TestSigninWindowGetsTheWholeGrant(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optNone, "example.com", "example.org")
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	args := ts.st.starts(t)[1].Args
	i := slices.Index(args, "--allowed-origins")
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, args[i+1], "https://example.org")
	assert.Contains(t, args[i+1], "https://example.com")
	ts.answer(t, ts.lastAsk(t), signinDone)
	res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	assert.Equal(t, 1, ts.count(t, "browser_logins"))
	logins, err := ts.d.BrowserLoginsFor(context.Background(), []string{"example.org"})
	require.NoError(t, err)
	assert.Empty(t, logins)
}

// Item 9: a sign-in whose login could not be saved is an error result
// and a failed audit row.
func TestSigninFailedSaveIsAnError(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optNone, "example.com")
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	ts.answer(t, ts.lastAsk(t), signinDone)
	_, err := ts.d.Exec(`CREATE TRIGGER no_logins BEFORE INSERT ON browser_logins BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "not saved")
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, toolLogin, last.Tool)
	assert.Equal(t, new(false), last.OK)
}

// Item 12: overlapping saved rows merge by age, the newest last, whatever
// order the database reads them in.
func TestSavedLoginsMergeNewestWins(t *testing.T) {
	ts := newTestServer(t, nil)
	row := func(domain, value string, at time.Time) {
		raw, err := json.Marshal(StorageState{Cookies: []Cookie{{Name: "sid", Value: value, Domain: ".example.com", Path: "/"}}})
		require.NoError(t, err)
		require.NoError(t, ts.d.UpsertBrowserLogin(context.Background(), db.BrowserLogin{Domain: domain,
			StorageState: string(raw), Source: "session", UpdatedAt: at}))
	}
	row("app.example.com", "new", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) // read first (by name)
	row("example.com", "old", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	ts.grant(t, optSaved, "example.com")
	assert.Equal(t, "new", cookieValues(ts.startState(t, 0))["sid@.example.com"])
}

// Item 13: browser_close saves every granted domain or none.
func TestCloseSavesAllLoginsOrNone(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.grant(t, optSaved, "example.com", "app.example.com")
	_, err := ts.d.Exec(`CREATE TRIGGER no_org BEFORE INSERT ON browser_logins WHEN NEW.domain = 'app.example.com'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	res := ts.call(t, toolClose, nil)
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "none of them")
	assert.Zero(t, ts.count(t, "browser_logins"))
	assert.Nil(t, ts.current())
}

// Item 14: a pending grant that cannot be read at browser_close is a
// retryable error, not "nothing was open".
func TestCloseUnreadablePendingGrantIsAnError(t *testing.T) {
	ts := newTestServer(t, nil)
	rw, err := db.OpenExistingRW(ts.dbPath, time.Millisecond)
	require.NoError(t, err)
	ts.Server = ts.newServer(t, rw)
	ts.call(t, toolOpen, openArgs("example.com"))
	require.NoError(t, rw.Close())
	res := ts.call(t, toolClose, nil)
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "call browser_close again")
}

// Item 15: Close cancels a call in flight and waits for it: its audit row
// is written, and no result file outlives Close.
func TestCloseWaitsForTheCallInFlight(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	id := ts.grant(t, optNone, "example.com")
	fc := (*launches)[0].fakeChild
	fc.entered = make(chan struct{})
	fc.blockOn = "browser_evaluate"
	done := make(chan *mcp.CallToolResult, 1)
	go func() { done <- ts.Call(context.Background(), "browser_read", nil) }()
	<-fc.entered
	ts.Close()
	// Right after Close: the call's audit row and the cleanup are there
	// (Close waited for it).
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, "browser_read", last.Tool)
	assert.Equal(t, new(false), last.OK)
	assertNoOutputFiles(t, ts.cfg.OutputDir)
	assert.True(t, ts.ended(t, id))
	assert.True(t, (<-done).IsError) // finished already, by contract
}

// Item 16: a call after Close is audited (failed); an unknown tool is
// stored and logged as "unknown", never the agent's string.
func TestAuditAfterCloseAndUnknownTool(t *testing.T) {
	ts := newTestServer(t, nil)
	res := ts.call(t, logcanary.Text("tool.name"), nil)
	require.True(t, res.IsError)
	ts.Close()
	res = ts.call(t, "browser_read", nil)
	require.True(t, res.IsError)
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "unknown", rows[0].Tool)
	assert.Equal(t, "browser_read", rows[1].Tool)
	assert.Equal(t, new(false), rows[1].OK)
	ts.sink.AssertClean(t)
}

// Round 2, item 1: Done saves only from a window that still shows a page
// of the grant AND holds a login for the domain; a window on about:blank
// (the replacement tab of a closed window) saves nothing, whatever its
// export holds.
func TestSigninBlankWindowSavesNothing(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "old", Domain: ".example.com"}}})
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.False(t, res.IsError, resultText(res))
	(*launches)[1].url = blankPage // the owner closed it: a fresh about:blank tab
	ts.answer(t, ts.lastAsk(t), signinDone)
	res = ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "nothing saved")
	assertLogin(t, ts, "example.com", "old")
}

// Round 2, item 1: a window still on the grant whose export holds nothing
// for the domain (a fresh context) saves nothing either.
func TestSigninEmptyExportSavesNothing(t *testing.T) {
	ts := newTestServer(t, nil)
	fakeLaunches(t, ts, func(n int, fb *fakeBrowser) {
		if n == 1 {
			fb.export = `{"cookies":[{"name":"x","value":"y","domain":".example.org"}],"origins":[]}`
		}
	})
	saveLoginRow(t, ts.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "old", Domain: ".example.com"}}})
	ts.grant(t, optNone, "example.com")
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	ts.answer(t, ts.lastAsk(t), signinDone)
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "nothing saved")
	assertLogin(t, ts, "example.com", "old")
}

func assertLogin(t *testing.T, ts *testServer, domain, value string) {
	t.Helper()
	logins, err := ts.d.BrowserLoginsFor(context.Background(), []string{domain})
	require.NoError(t, err)
	require.Len(t, logins, 1)
	assert.Contains(t, logins[0].StorageState, `"`+value+`"`)
}

// Round 2, item 2: a window that loaded nothing (about:blank after a
// download or a navigation that never committed) gets no ask.
func TestSigninAskOnlyForALoadedPage(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts, func(n int, fb *fakeBrowser) {
		if n == 1 {
			fb.url = blankPage // navigate answers, the tab stays blank
		}
	})
	ts.grant(t, optNone, "example.com")
	res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "no ask was filed")
	assert.Contains(t, resultText(res), "shows no page inside the granted domains")
	assert.Equal(t, 1, ts.count(t, "owner_asks"))
	assert.True(t, (*launches)[1].stopped.Load())
	assert.Nil(t, ts.signin)
}

// Round 2, item 3: a sign-in whose save failed fails the next call of any
// tool, before its action, once.
func TestSigninFailureFailsTheNextCall(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	ts.grant(t, optNone, "example.com")
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	ts.answer(t, ts.lastAsk(t), signinDone)
	_, err := ts.d.Exec(`CREATE TRIGGER no_logins BEFORE INSERT ON browser_logins BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	res := ts.call(t, "browser_read", nil)
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "not saved")
	assert.Contains(t, resultText(res), "not run")
	for _, fb := range *launches {
		for _, c := range fb.callList() {
			assert.NotEqual(t, "browser_evaluate", c.Tool, "the read's action ran")
		}
	}
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, "browser_read", last.Tool)
	assert.Equal(t, new(false), last.OK)

	res = ts.call(t, "browser_read", nil)
	require.False(t, res.IsError, "reported once: %s", resultText(res))
}

// Round 2, item 7: a call waiting on callMu when Close runs returns
// "shutting down" (audited) without its action.
func TestCallQueuedAtCloseIsRefused(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	ts.grant(t, optNone, "example.com")
	fc := (*launches)[0].fakeChild
	fc.entered = make(chan struct{})
	fc.blockOn = "browser_evaluate"
	first := make(chan *mcp.CallToolResult, 1)
	go func() { first <- ts.Call(context.Background(), "browser_read", nil) }()
	<-fc.entered
	admitted := make(chan struct{})
	ts.admitted = func() { close(admitted) }
	second := make(chan *mcp.CallToolResult, 1)
	go func() { second <- ts.Call(context.Background(), "browser_click", map[string]any{"target": "e1"}) }()
	<-admitted // past the closed check, waiting for callMu
	ts.Close()
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, "browser_click", last.Tool)
	assert.Equal(t, new(false), last.OK)
	assert.Contains(t, resultText(<-second), "shutting down")
	<-first
	for _, c := range fc.callList() {
		assert.NotEqual(t, "browser_click", c.Tool)
	}
}

// Round 2, item 7: Close while browser_login opens its window: no ask is
// filed; Close during the filing: the ask is withdrawn before Close ends.
func TestLoginAtCloseLeavesNoOpenAsk(t *testing.T) {
	t.Run("before the ask", func(t *testing.T) {
		ts := newTestServer(t, nil)
		closed := make(chan struct{})
		launches := fakeLaunches(t, ts, func(n int, fb *fakeBrowser) {
			if n == 1 {
				fb.onCall = func(tool string) {
					if tool == "browser_tabs" { // the landing check: Close runs now
						go func() { ts.Close(); close(closed) }()
						<-ts.life.Done()
					}
				}
			}
		})
		ts.grant(t, optNone, "example.com")
		res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
		<-closed
		require.True(t, res.IsError)
		assert.Equal(t, 1, ts.count(t, "owner_asks"), "no sign-in ask filed")
		assert.True(t, (*launches)[1].stopped.Load())
	})
	t.Run("lifetime ended, call context still alive", func(t *testing.T) {
		// The call's own ctx follows the lifetime only through an
		// asynchronous AfterFunc: login reads the lifetime itself, so no
		// ask can be filed in that gap.
		ts := newTestServer(t, nil)
		launches := fakeLaunches(t, ts, func(n int, fb *fakeBrowser) {
			if n == 1 {
				fb.onCall = func(tool string) {
					if tool == "browser_tabs" {
						ts.stopLife()
					}
				}
			}
		})
		ts.grant(t, optNone, "example.com")
		res, _ := ts.login(context.Background(), map[string]any{"domain": "example.com"})
		require.True(t, res.IsError)
		assert.Contains(t, resultText(res), "shutting down")
		assert.Equal(t, 1, ts.count(t, "owner_asks"), "no sign-in ask filed")
		assert.True(t, (*launches)[1].stopped.Load())
	})
	t.Run("during the ask", func(t *testing.T) {
		ts := newTestServer(t, nil)
		launches := fakeLaunches(t, ts)
		ts.grant(t, optNone, "example.com")
		closed := make(chan struct{})
		ts.afterSigninAsk = func() {
			go func() { ts.Close(); close(closed) }()
			<-ts.life.Done()
		}
		res := ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
		<-closed
		require.True(t, res.IsError)
		assert.Equal(t, "withdrawn", ts.askStatus(t, ts.lastAsk(t)))
		assert.True(t, (*launches)[1].stopped.Load())
		assert.Nil(t, ts.signin)
	})
}

// Round 3, item 1: browser_close after a failed sign-in is not refused:
// the teardown runs and its result carries the failure, once.
func TestCloseAfterSigninFailureStillCloses(t *testing.T) {
	ts := newTestServer(t, nil)
	launches := fakeLaunches(t, ts)
	id := ts.grant(t, optNone, "example.com")
	ts.call(t, toolLogin, map[string]any{"domain": "example.com"})
	ts.answer(t, ts.lastAsk(t), signinDone)
	_, err := ts.d.Exec(`CREATE TRIGGER no_logins BEFORE INSERT ON browser_logins BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	res := ts.call(t, toolClose, map[string]any{"save_logins": false})
	require.True(t, res.IsError)
	assert.Contains(t, resultText(res), "not saved")
	assert.NotContains(t, resultText(res), "not run")
	assert.True(t, ts.ended(t, id), "the grant was not ended")
	assert.Nil(t, ts.current())
	for _, fb := range *launches {
		assert.True(t, fb.stopped.Load())
	}
	rows, err := ts.d.BrowserAudit(context.Background(), ts.ts)
	require.NoError(t, err)
	last := rows[len(rows)-1]
	assert.Equal(t, toolClose, last.Tool)
	assert.Equal(t, new(false), last.OK)

	res = ts.call(t, toolClose, nil)
	assert.NotContains(t, resultText(res), "not saved", "reported once")
}

// A *Session from the launch seam gets NewLayer, so its scratch hold
// reaches the session (the stop sweep spares the file a read is in); a
// fake child gets a plain layer (fix round 5, item 2).
func TestLayerForKeepsTheScratchHold(t *testing.T) {
	opts := Options{OutputDir: t.TempDir()}
	s := &Session{opts: opts}
	l := layerFor(s, opts)
	l.holdScratch("held.html")
	s.mu.Lock()
	got := s.scratch
	s.mu.Unlock()
	assert.Equal(t, "held.html", got)

	f := &fakeBrowser{fakeChild: &fakeChild{}}
	fl := layerFor(f, opts)
	require.NotNil(t, fl.holdScratch)
	fl.holdScratch("x") // no session to tell: a no-op
}
