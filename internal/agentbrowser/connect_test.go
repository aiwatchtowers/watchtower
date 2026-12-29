package agentbrowser

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/db"
)

const (
	testRun   = 7
	testToken = "tok-ZZ"
)

// connectRun is the verbs of one connect run against a fake Desktop that
// refuses a connect hello without the run's token, as the real one does, on
// a fake clock that only a wait moves. The database has a terminal session,
// but none with the run's number.
type connectRun struct {
	*cli
	now   time.Time
	waits int
	logs  []string
}

func newConnectRun(t *testing.T) *connectRun {
	t.Helper()
	f := &connectRun{cli: newCLI(t), now: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)}
	dial := f.deps.Dial
	f.deps.Dial = func(ctx context.Context, sock string, h browserwire.Hello) (*browserwire.Client, error) {
		if strings.HasPrefix(h.Key, "connect:") && h.Token != testToken {
			return nil, &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: "no such run"}
		}
		return dial(ctx, sock, h)
	}
	f.deps.ConnectToken, f.deps.InlineOnly = testToken, true
	f.deps.Now = func() time.Time { return f.now }
	f.deps.hasChrome = func() bool { return false }
	f.deps.wait = func(ctx context.Context, d time.Duration) error {
		assert.Positive(t, d)
		f.waits++
		f.now = f.now.Add(d)
		return ctx.Err()
	}
	logf := f.deps.Logf
	f.deps.Logf = func(format string, args ...any) {
		f.logs = append(f.logs, fmt.Sprintf(format, args...))
		logf(format, args...)
	}
	return f
}

func (f *connectRun) run(verb string, args VerbArgs) (Result, error) {
	return Run(context.Background(), f.deps, ConnectKey(testRun), verb, args)
}

func (f *connectRun) grant(domains ...string) (InstallOutcome, error) {
	return GrantConnect(context.Background(), f.deps, testRun, domains)
}

// ready is a run whose browser has the grant of example.com.
func (f *connectRun) ready(t *testing.T) *connectRun {
	t.Helper()
	_, err := f.grant("example.com")
	require.NoError(t, err)
	return f
}

func (f *connectRun) count(t *testing.T, table string) (n int) {
	t.Helper()
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// connectAudit are the connect runs' rows, newest first, after a check that
// no other kind of row was written.
func (f *connectRun) connectAudit(t *testing.T) []db.BrowserAuditRow {
	t.Helper()
	rows, err := f.d.ListBrowserAuditForConnect(context.Background(), 100)
	require.NoError(t, err)
	require.Len(t, rows, f.count(t, "browser_audit"), "every row is a connect row")
	return rows
}

func (f *connectRun) latest(t *testing.T) db.BrowserGrant {
	t.Helper()
	g, ok, err := f.d.LatestBrowserGrant(context.Background(), ConnectKey(testRun))
	require.NoError(t, err)
	require.True(t, ok)
	return g
}

// noQuestion checks that nothing was put to the owner.
func (f *connectRun) noQuestion(t *testing.T) {
	t.Helper()
	for _, table := range []string{"owner_asks", "agent_actions"} {
		assert.Zero(t, f.count(t, table), table)
	}
}

func (f *connectRun) endGrants() error {
	_, err := f.d.Exec(`UPDATE browser_grants SET ended_at = ? WHERE ended_at IS NULL`, db.BrowserStamp(f.now))
	return err
}

// wireText is the message of a refusal, without its code.
func wireText(t *testing.T, err error) string {
	t.Helper()
	var we *browserwire.Error
	require.ErrorAs(t, err, &we)
	return we.Message
}

// assertConnectText checks an answer for the words of the other callers.
func assertConnectText(t *testing.T, text string) {
	t.Helper()
	for _, word := range []string{"browser_request", "End your turn", "run login", "ask #", "card #", "--offset", "--max-chars"} {
		assert.NotContains(t, text, word)
	}
}

func TestParseKey_Connect(t *testing.T) {
	session, chat, run, err := parseKey("connect:12")
	require.NoError(t, err)
	assert.Equal(t, [3]int64{0, 0, 12}, [3]int64{session, chat, run})
	assert.Equal(t, "connect:12", ConnectKey(12))
	_, _, run, err = parseKey("connect:9007199254740991")
	require.NoError(t, err)
	assert.Equal(t, int64(1<<53-1), run)
	for _, key := range []string{"connect:0", "connect:-1", "connect:x", "connect:", "connect:9007199254740993",
		"connect:9007199254740992", "connect:012", "connect:+12", "connect: 12", "Connect:12"} {
		_, _, _, err := parseKey(key)
		requireWireCode(t, err, browserwire.CodeUnknownKey, key)
	}
	session, chat, run, err = parseKey("session:12")
	require.NoError(t, err)
	assert.Equal(t, [3]int64{12, 0, 0}, [3]int64{session, chat, run})
	session, chat, run, err = parseKey("chat:12")
	require.NoError(t, err)
	assert.Equal(t, [3]int64{0, 12, 0}, [3]int64{session, chat, run})
}

// The key of a run comes only from the code that was handed the run: no
// environment makes the ordinary verbs take it.
func TestResolveKey_NeverReturnsAConnectKey(t *testing.T) {
	d, _, _, _, folder := identityFixture(t)
	for _, env := range []map[string]string{
		{"WATCHTOWER_CONNECT_BROWSER": "7", "WATCHTOWER_CONNECT_TOKEN": testToken},
		{SessionEnv: "connect:7"},
		{ChatEnv: "connect:7"},
	} {
		key, _, err := ResolveKey(context.Background(), d, envOf(env), folder)
		requireWireCode(t, err, browserwire.CodeUnknownKey)
		assert.Empty(t, key)
	}
}

// The verbs that ask the owner have no connect caller.
func TestConnectBrowser_AsksNothing(t *testing.T) {
	f := newConnectRun(t).ready(t)
	dials := f.desk.Dials()
	_, err := Request(context.Background(), RequestDeps{Deps: f.deps}, ConnectKey(testRun), []string{"example.net"}, "read")
	requireWireCode(t, err, browserwire.CodeUnknownKey)
	_, _, err = ChatSigninCard(f.d)(context.Background(), ConnectKey(testRun), "example.com")
	requireWireCode(t, err, browserwire.CodeUnknownKey)
	assert.Equal(t, dials, f.desk.Dials())
	f.noQuestion(t)
}

func TestBROWSER04_ConnectKeyWithoutTokenRefused(t *testing.T) {
	f := newConnectRun(t)
	f.deps.ConnectToken = ""
	_, err := f.run(VerbOpen, VerbArgs{URL: "https://example.com/"})
	requireWireCode(t, err, browserwire.CodeUnknownKey)
	_, err = f.grant("example.com")
	requireWireCode(t, err, browserwire.CodeUnknownKey)
	assert.Zero(t, f.count(t, "browser_grants"))
	assert.Zero(t, f.count(t, "browser_audit"))
	assert.Empty(t, f.desk.Cmds())
}

func TestConnectHello_CarriesTheToken(t *testing.T) {
	f := newConnectRun(t).ready(t)
	f.desk.Answer(browserwire.CmdOpen, map[string]string{"url": "https://example.com/", "title": "Example"})
	_, err := f.run(VerbOpen, VerbArgs{URL: "https://example.com/"})
	require.NoError(t, err)
	want := browserwire.Hello{V: browserwire.Version, Key: "connect:7", Cwd: "/w/app", PID: 4242, Token: testToken}
	assert.Equal(t, []browserwire.Hello{want, want}, f.desk.Hellos(), "the grant's and the call's")
}

// A token in Deps of another caller goes nowhere, and its hello is the one
// of before connect runs.
func TestSessionHello_HasNoTokenField(t *testing.T) {
	f := newCLI(t)
	f.deps.ConnectToken = testToken
	_, err := f.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	_, _, err = DesktopRunning(context.Background(), f.deps)
	require.NoError(t, err)
	hellos := f.desk.Hellos()
	require.Len(t, hellos, 2)
	raw, err := json.Marshal(hellos[0])
	require.NoError(t, err)
	assert.Equal(t, `{"cwd":"/w/app","key":"`+f.key()+`","pid":4242,"v":2}`, string(raw))
	raw, err = json.Marshal(hellos[1])
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "token")
}

func TestBROWSER03_ConnectCallWritesOneRow(t *testing.T) {
	f := newConnectRun(t).ready(t)
	assert.Empty(t, f.connectAudit(t), "the grant is no call")
	f.desk.On(browserwire.CmdOpen, func(json.RawMessage) (any, *browserwire.Error) {
		var ok sql.NullBool
		assert.NoError(t, f.d.QueryRow(`SELECT ok FROM browser_audit`).Scan(&ok), "the row is there before the work")
		assert.False(t, ok.Valid)
		return map[string]string{"url": "https://example.com/secret-path", "title": "secret title"}, nil
	})
	res, err := f.run(VerbOpen, VerbArgs{URL: "https://example.com/secret-path?q=secret"})
	require.NoError(t, err)
	assertConnectText(t, res.Text)
	rows := f.connectAudit(t)
	require.Len(t, rows, 1)
	row := rows[0]
	assert.Equal(t, int64(testRun), row.ConnectRun)
	assert.Zero(t, row.SessionID)
	assert.Zero(t, row.ConversationID)
	assert.Zero(t, row.AskID)
	assert.Equal(t, "open", row.Tool)
	assert.Equal(t, "example.com", row.Host)
	assert.Equal(t, int64(len(res.Text)), row.BytesOut)
	require.NotNil(t, row.OK)
	assert.True(t, *row.OK)
	assert.NotContains(t, dumpTable(t, f.d, "browser_audit"), "secret")
}

func TestBROWSER01_ConnectGrantNotHonouredForAnotherRun(t *testing.T) {
	f := newConnectRun(t).ready(t)
	refused := func(key string) {
		t.Helper()
		before := len(f.connectAudit(t))
		_, err := Run(context.Background(), f.deps, key, VerbOpen, VerbArgs{URL: "https://example.com/"})
		requireWireCode(t, err, browserwire.CodeNoGrant)
		assert.Equal(t, msgOwnSites, wireText(t, err))
		rows := f.connectAudit(t)
		require.Len(t, rows, before+1)
		require.NotNil(t, rows[0].OK)
		assert.False(t, *rows[0].OK)
	}
	refused(ConnectKey(testRun + 1)) // another run that names the same browser
	f.desk.Restart("inst-b")
	refused(ConnectKey(testRun)) // the same run in another browser
	assert.NotContains(t, f.desk.Cmds(), browserwire.CmdOpen)
	assert.Equal(t, 1, f.count(t, "browser_grants"))
}

// An agent's call never installs a grant: only the owner's Start does, so
// no Keychain question comes from the agent's process.
func TestConnectBrowser_OnlyTheGrantVerbInstalls(t *testing.T) {
	f := newConnectRun(t).ready(t)
	f.desk.Restart(testInstance) // the Desktop holds no grant for the row
	_, err := f.run(VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Equal(t, msgSettingUp, wireText(t, err))
	f.now = f.now.Add(installWindow)
	_, err = f.run(VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Equal(t, msgOwnSites, wireText(t, err))
	assert.Equal(t, 1, f.sent(browserwire.CmdInstallGrant))
}

// sent is how often the Desktop got cmd.
func (f *connectRun) sent(cmd string) (n int) {
	for _, c := range f.desk.Cmds() {
		if c == cmd {
			n++
		}
	}
	return n
}

func TestConnectBrowser_SwitchIsNotConsulted(t *testing.T) {
	f := newConnectRun(t).ready(t)
	_, err := f.d.GetTerminalSession(testRun)
	require.Error(t, err, "the database has no session of the run's number")
	f.desk.Answer(browserwire.CmdRead, map[string]any{"text": "hello", "total_chars": 5})
	res, err := f.run(VerbRead, VerbArgs{})
	require.NoError(t, err)
	assert.Contains(t, res.Text, "hello")
}

func TestConnectBrowser_Refusals(t *testing.T) {
	f := newConnectRun(t).ready(t)
	_, err := f.run(VerbOpen, VerbArgs{URL: "https://example.net/"})
	requireWireCode(t, err, browserwire.CodeOutsideGrant)
	assert.Contains(t, err.Error(), "example.net")
	assert.Contains(t, err.Error(), msgOwnSites)
	assertConnectText(t, err.Error())
	_, err = f.run(VerbLogin, VerbArgs{Host: "example.net"})
	requireWireCode(t, err, browserwire.CodeOutsideGrant)
	assertConnectText(t, err.Error())
	// The Desktop's own refusals name the tool of the other callers.
	for _, tc := range []struct{ code, says, want string }{
		{browserwire.CodeOutsideGrant, "example.net is outside what the owner granted; ask for it with browser_request",
			"example.net is outside what the owner granted; " + msgOwnSites},
		{browserwire.CodeNoGrant, "the browser is not open; call browser_request first", msgSettingUp},
		{browserwire.CodeCrashed, "the page crashed twice in a minute and the browser was closed; call browser_request again",
			"the page crashed twice in a minute and the browser was closed"},
		{browserwire.CodeOwnerWheel, "the owner has the wheel; try again", "the owner has the wheel; try again"},
	} {
		f.desk.On(browserwire.CmdRead, func(json.RawMessage) (any, *browserwire.Error) {
			return nil, &browserwire.Error{Code: tc.code, Message: tc.says}
		})
		_, err = f.run(VerbRead, VerbArgs{})
		requireWireCode(t, err, tc.code)
		assert.Equal(t, tc.want, wireText(t, err))
	}
	for _, args := range []VerbArgs{{Offset: -1}, {MaxChars: -1}} {
		_, err = f.run(VerbRead, args)
		requireWireCode(t, err, browserwire.CodeBadArgs)
		assertConnectText(t, err.Error())
	}
	require.NoError(t, f.endGrants())
	_, err = f.run(VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Equal(t, msgOwnSites, wireText(t, err))
}

// loginOpens are the refs of the login_opens so far.
func (f *connectRun) loginOpens() (refs []string) {
	for _, call := range f.desk.Calls() {
		if call.Cmd == browserwire.CmdLoginOpen {
			var in struct{ Ref string }
			_ = json.Unmarshal(call.Args, &in)
			refs = append(refs, in.Ref)
		}
	}
	return refs
}

func TestConnectBrowser_LoginWaitsInsideOneCall(t *testing.T) {
	login := VerbArgs{Host: "example.com"}
	start := func(t *testing.T) (*connectRun, *panel) {
		f := newConnectRun(t).ready(t)
		f.deps.LoginWait = 45 * time.Second
		f.desk.Answer(browserwire.CmdCookies, []Cookie{{Name: "sid", Value: "v", Domain: ".example.com", Path: "/"}})
		return f, f.signinPanel(t)
	}
	// at sets the panel's state once the clock reaches after from now.
	at := func(f *connectRun, p *panel, after time.Duration, state string) {
		due, wait, set := f.now.Add(after), f.deps.wait, false
		f.deps.wait = func(ctx context.Context, d time.Duration) error {
			err := wait(ctx, d)
			if !set && !f.now.Before(due) {
				p.set(state)
				set = true
			}
			return err
		}
	}
	t.Run("done while it waits", func(t *testing.T) {
		f, p := start(t)
		from := f.now
		at(f, p, 30*time.Second, "done")
		res, err := f.run(VerbLogin, login)
		require.NoError(t, err)
		assert.Equal(t, LoginDone, res.State)
		assert.Equal(t, 30*time.Second, f.now.Sub(from))
		assert.Equal(t, 1, f.logins(t))
		rows := f.connectAudit(t)
		require.Len(t, rows, 1)
		require.NotNil(t, rows[0].OK)
		assert.True(t, *rows[0].OK)
		assert.Equal(t, []string{"connect:7"}, f.loginOpens())
		state, _, _ := p.get()
		assert.Equal(t, "none", state)
		f.noQuestion(t)
	})
	t.Run("undecided, then taken up again", func(t *testing.T) {
		f, p := start(t)
		from := f.now
		res, err := f.run(VerbLogin, login)
		require.NoError(t, err)
		assert.Equal(t, LoginWaiting, res.State)
		assert.Equal(t, "the owner is signing in in the browser; call browser_login again", res.Text) //nolint:dupword // "sign in" + "in the browser"
		assert.Empty(t, res.Ref)
		assert.Equal(t, 45*time.Second, f.now.Sub(from))
		require.Len(t, f.connectAudit(t), 1)
		at(f, p, 10*time.Second, "done")
		res, err = f.run(VerbLogin, login)
		require.NoError(t, err)
		assert.Equal(t, LoginDone, res.State)
		assert.Equal(t, []string{"connect:7"}, f.loginOpens(), "the second call opens nothing")
		require.Len(t, f.connectAudit(t), 2)
		f.noQuestion(t)
	})
	for name, set := range map[string]string{"cancelled": "cancelled", "closed under the wait": "none"} {
		t.Run(name, func(t *testing.T) {
			f, p := start(t)
			at(f, p, 5*time.Second, set)
			res, err := f.run(VerbLogin, login)
			require.NoError(t, err)
			assert.Equal(t, LoginCancelled, res.State)
			assert.Zero(t, f.logins(t))
			assert.Len(t, f.loginOpens(), 1, "a sign-in the owner closed is not opened again")
		})
	}
	t.Run("another host", func(t *testing.T) {
		f, p := start(t)
		_, err := f.d.Exec(`UPDATE browser_grants SET granted_domains = '["example.com","example.net"]'`)
		require.NoError(t, err)
		_, err = f.run(VerbLogin, VerbArgs{Host: "example.net"})
		require.NoError(t, err)
		_, err = f.run(VerbLogin, login)
		requireWireCode(t, err, browserwire.CodeFailed)
		assert.Contains(t, err.Error(), "example.net")
		assertConnectText(t, err.Error())
		p.set("done")
		_, err = f.run(VerbLogin, login)
		requireWireCode(t, err, browserwire.CodeFailed)
		assert.Contains(t, err.Error(), "call browser_login for example.net first")
		assertConnectText(t, err.Error())
		p.set("cancelled")
		res, err := f.run(VerbLogin, login)
		require.NoError(t, err)
		assert.Equal(t, LoginWaiting, res.State, "a cancelled one makes room")
		assert.Len(t, f.loginOpens(), 2)
	})
	t.Run("a cancelled one that is never forgotten", func(t *testing.T) {
		f, _ := start(t)
		f.desk.Answer(browserwire.CmdLoginState, map[string]string{"state": "cancelled", "host": "example.net", "ref": "connect:7"})
		_, err := f.run(VerbLogin, login)
		requireWireCode(t, err, browserwire.CodeFailed)
		assert.Zero(t, f.waits)
	})
	t.Run("no wait set", func(t *testing.T) {
		f, _ := start(t)
		f.deps.LoginWait = 0
		res, err := f.run(VerbLogin, login)
		require.NoError(t, err)
		assert.Equal(t, LoginWaiting, res.State)
		assert.Zero(t, f.waits)
		f.noQuestion(t)
	})
	t.Run("the grant ends under the wait", func(t *testing.T) {
		f, _ := start(t)
		wait := f.deps.wait
		f.deps.wait = func(ctx context.Context, d time.Duration) error {
			assert.NoError(t, f.endGrants())
			f.desk.Stop()
			return wait(ctx, d)
		}
		_, err := f.run(VerbLogin, login)
		requireWireCode(t, err, browserwire.CodeNoGrant)
		assert.Equal(t, msgOwnSites, wireText(t, err))
		require.Len(t, f.connectAudit(t), 1)
	})
	t.Run("the call is stopped", func(t *testing.T) {
		f, _ := start(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.deps.wait = func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		}
		_, err := Run(ctx, f.deps, ConnectKey(testRun), VerbLogin, login)
		require.ErrorIs(t, err, context.Canceled)
		rows := f.connectAudit(t)
		require.Len(t, rows, 1)
		assert.Nil(t, rows[0].OK)
	})
	t.Run("nothing to save", func(t *testing.T) {
		f, p := start(t)
		f.desk.Answer(browserwire.CmdCookies, []Cookie{})
		at(f, p, time.Second, "done")
		_, err := f.run(VerbLogin, login)
		requireWireCode(t, err, browserwire.CodeFailed)
		assert.Contains(t, err.Error(), "nothing saved")
		assertConnectText(t, err.Error())
	})
}

func TestConnectBrowser_ReadIsAlwaysInline(t *testing.T) {
	f := newConnectRun(t).ready(t)
	folder := browserwire.GrantDir(f.dbPath, f.latest(t).ID)
	require.NoError(t, os.MkdirAll(folder, 0o700))
	for verb, cmd := range map[string]string{VerbRead: browserwire.CmdRead, VerbEval: browserwire.CmdEval, VerbScreenshot: browserwire.CmdScreenshot} {
		path := filepath.Join(folder, verb+"-1.txt")
		require.NoError(t, os.WriteFile(path, []byte("secret page"), 0o600))
		f.desk.Answer(cmd, map[string]any{"path": path, "total_chars": 2 << 20})
		res, err := f.run(verb, VerbArgs{JS: "1"})
		requireWireCode(t, err, browserwire.CodeFailed, verb)
		assert.Equal(t, "too large, read less", wireText(t, err), verb)
		assert.Equal(t, Result{}, res)
		assertEmptyDir(t, folder)
	}
	f.desk.Answer(browserwire.CmdEval, map[string]string{"json": strings.Repeat("x", inlineLimit+1)})
	_, err := f.run(VerbEval, VerbArgs{JS: "1"})
	requireWireCode(t, err, browserwire.CodeFailed)
	assert.Equal(t, "too large, read less", wireText(t, err))
	assertEmptyDir(t, folder)
	// A file elsewhere is not this grant's to remove.
	other := filepath.Join(t.TempDir(), "other.txt")
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o600))
	f.desk.Answer(browserwire.CmdRead, map[string]any{"path": other, "total_chars": 1})
	_, err = f.run(VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeFailed)
	assert.FileExists(t, other)
	// What fits stays inline, over the size the other callers get a head of.
	f.desk.Answer(browserwire.CmdRead, map[string]any{"text": strings.Repeat("я", 8000), "total_chars": 9000, "next_offset": 8000})
	res, err := f.run(VerbRead, VerbArgs{MaxChars: 8000})
	require.NoError(t, err)
	assert.Equal(t, 8000, strings.Count(res.Text, "я"))
	assert.True(t, strings.HasSuffix(res.Text, "9000 chars in all; the rest starts at offset 8000"), "the tool's own argument name")
}

func TestConnectBrowser_ClosedUnderTheCall(t *testing.T) {
	f := newConnectRun(t).ready(t)
	f.desk.On(browserwire.CmdRead, func(json.RawMessage) (any, *browserwire.Error) { return nil, wiretest.Drop })
	_, err := f.run(VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeClosed)
	rows := f.connectAudit(t)
	require.Len(t, rows, 1)
	assert.Nil(t, rows[0].OK)
}

func TestConnectBrowser_UnknownKeyAfterTheEnd(t *testing.T) {
	f := newConnectRun(t).ready(t)
	f.desk.RefuseHello(&browserwire.Error{Code: browserwire.CodeUnknownKey, Message: "the run has ended"})
	_, err := f.run(VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeUnknownKey)
	assert.Empty(t, f.connectAudit(t))
}

func TestGrantConnect_FindsTheOpenRow(t *testing.T) {
	f := newConnectRun(t).ready(t)
	first := f.latest(t)
	assert.Equal(t, []string{"example.com"}, first.Domains)
	assert.Equal(t, []string{"example.com"}, first.GrantedDomains)
	assert.Equal(t, testInstance, first.InstanceID)
	assert.NotEmpty(t, first.GrantedAt)
	assert.Zero(t, first.AskID)
	assert.Zero(t, first.ActionID)
	_, err := f.grant("example.com")
	require.NoError(t, err)
	assert.Equal(t, 1, f.count(t, "browser_grants"))
	assert.Equal(t, first, f.latest(t))
	f.noQuestion(t)
	var in struct {
		GrantID int64 `json:"grant_id"`
	}
	f.desk.Args(browserwire.CmdInstallGrant, &in)
	assert.Equal(t, first.ID, in.GrantID)
}

func TestGrantConnect_BadArguments(t *testing.T) {
	f := newConnectRun(t)
	_, err := GrantConnect(context.Background(), f.deps, 0, []string{"example.com"})
	requireWireCode(t, err, browserwire.CodeUnknownKey)
	_, err = f.grant()
	requireWireCode(t, err, browserwire.CodeBadArgs)
	assert.Zero(t, f.desk.Dials())
	_, err = f.grant("not a host")
	require.Error(t, err)
	assert.Zero(t, f.count(t, "browser_grants"))
	assert.Zero(t, f.sent(browserwire.CmdInstallGrant))
}

// The open row of the browser is another caller's: it is not taken over.
func TestGrantConnect_AnotherKeysRow(t *testing.T) {
	f := newConnectRun(t)
	f.fileFor(t, testInstance, "example.com")
	_, err := f.grant("example.com")
	require.Error(t, err)
	assert.Equal(t, 1, f.count(t, "browser_grants"))
	assert.Zero(t, f.sent(browserwire.CmdInstallGrant))
}

func TestGrantConnect_NoChromeUsesSavedLogins(t *testing.T) {
	f := newConnectRun(t)
	saveLoginRow(t, f.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "v", Domain: ".example.com", Path: "/"}}})
	f.deps.importChrome = func(context.Context, Keychain, []string) (StorageState, error) {
		t.Error("Chrome read without a profile folder")
		return emptyState(), nil
	}
	out, err := f.grant("example.com")
	require.NoError(t, err)
	assert.Empty(t, out.Notes)
	assert.False(t, out.ChromeFailed)
	assert.Zero(t, out.CookiesDropped)
	assert.Equal(t, "logins", f.latest(t).CookieSource)
	assert.Len(t, f.installed(t).Cookies, 1)
}

func TestGrantConnect_ChromeFailureStillGrants(t *testing.T) {
	f := newConnectRun(t)
	saveLoginRow(t, f.d, "example.com", StorageState{Cookies: []Cookie{{Name: "sid", Value: "v", Domain: ".example.com", Path: "/"}}})
	f.deps.hasChrome = func() bool { return true }
	f.deps.importChrome = func(ctx context.Context, k Keychain, _ []string) (StorageState, error) {
		_, err := k.ChromePassword(ctx) // refused
		return emptyState(), err
	}
	out, err := f.grant("example.com")
	require.NoError(t, err)
	assert.True(t, out.ChromeFailed)
	require.Len(t, out.Notes, 1)
	assert.Contains(t, out.Notes[0], "Keychain")
	assert.Equal(t, "chrome", f.latest(t).CookieSource)
	assert.Len(t, f.installed(t).Cookies, 1, "the saved login")

	// The verb runs again: the same row, and Chrome is read this time.
	f.deps.importChrome = func(context.Context, Keychain, []string) (StorageState, error) {
		return StorageState{Cookies: []Cookie{{Name: "chrome", Value: "v", Domain: ".example.com", Path: "/"}}}, nil
	}
	out, err = f.grant("example.com")
	require.NoError(t, err)
	assert.False(t, out.ChromeFailed)
	assert.Empty(t, out.Notes)
	assert.Len(t, f.installed(t).Cookies, 2)
	assert.Equal(t, 1, f.count(t, "browser_grants"))
}

func TestGrantConnect_CookiesDropped(t *testing.T) {
	f := newConnectRun(t)
	saveLoginRow(t, f.d, "example.com", StorageState{Cookies: []Cookie{
		{Name: "a", Value: strings.Repeat("x", browserwire.MaxLine), Domain: ".example.com", Path: "/"},
		{Name: "b", Value: "v", Domain: ".example.com", Path: "/"}}})
	out, err := f.grant("example.com")
	require.NoError(t, err)
	assert.Equal(t, 2, out.CookiesDropped)
	assert.False(t, out.ChromeFailed)
	assert.Len(t, out.Notes, 1)
	assert.Empty(t, f.installed(t).Cookies)
}

func TestGrantConnect_RowEndedDuringInstallFails(t *testing.T) {
	f := newConnectRun(t)
	installed := false
	f.desk.On(browserwire.CmdInstallGrant, func(raw json.RawMessage) (any, *browserwire.Error) {
		// Stop came between the insert and the install: the Desktop ends the
		// row, then finds no live one to install.
		assert.NoError(t, f.endGrants())
		var in struct {
			GrantID int64 `json:"grant_id"`
		}
		assert.NoError(t, json.Unmarshal(raw, &in))
		var live int
		assert.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM browser_grants WHERE id = ? AND ended_at IS NULL`, in.GrantID).Scan(&live))
		if live == 0 {
			return nil, &browserwire.Error{Code: browserwire.CodeNoGrant, Message: "not a live, answered grant of this browser"}
		}
		installed = true
		return struct{}{}, nil
	})
	_, err := f.grant("example.com")
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.False(t, installed)
	assert.Equal(t, 1, f.count(t, "browser_grants"))
	assert.NotNil(t, f.latest(t).EndedAt, "the end wins")
	assert.Equal(t, 1, f.sent(browserwire.CmdInstallGrant), "not tried again")
}

func TestGrantConnect_DesktopClosed(t *testing.T) {
	f := newConnectRun(t)
	f.desk.On(browserwire.CmdInstallGrant, func(json.RawMessage) (any, *browserwire.Error) { return nil, wiretest.Drop })
	_, err := f.grant("example.com")
	requireWireCode(t, err, browserwire.CodeClosed)
	assert.Equal(t, 1, f.count(t, "browser_grants"), "the row waits for the Desktop's sweep")
}

func TestChromePresent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	assert.False(t, chromePresent())
	require.NoError(t, os.MkdirAll(ChromeDir(home), 0o700))
	assert.True(t, chromePresent())
}

// dumpTable is every cell of table as text.
func dumpTable(t *testing.T, d *db.DB, table string) string {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM ` + strconv.Quote(table))
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	require.NoError(t, err)
	var out strings.Builder
	for rows.Next() {
		cells := make([]any, len(cols))
		into := make([]any, len(cols))
		for i := range cells {
			into[i] = &cells[i]
		}
		require.NoError(t, rows.Scan(into...))
		for _, cell := range cells {
			if b, ok := cell.([]byte); ok {
				cell = string(b)
			}
			fmt.Fprintf(&out, "%v\n", cell)
		}
	}
	require.NoError(t, rows.Err())
	return out.String()
}

func TestConnectToken_NeverInDatabaseOrLog(t *testing.T) {
	f := newConnectRun(t)
	f.deps.hasChrome = func() bool { return true }
	f.ready(t)
	f.signinPanel(t)
	f.desk.Answer(browserwire.CmdOpen, map[string]string{"url": "https://example.com/", "title": "Example"})
	f.desk.On(browserwire.CmdRead, func(json.RawMessage) (any, *browserwire.Error) {
		return nil, &browserwire.Error{Code: browserwire.CodeFailed, Message: "the page is gone"}
	})
	_, err := f.run(VerbOpen, VerbArgs{URL: "https://example.com/"})
	require.NoError(t, err)
	_, err = f.run(VerbRead, VerbArgs{})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testToken)
	_, err = f.run(VerbLogin, VerbArgs{Host: "example.com"})
	require.NoError(t, err)
	f.desk.RefuseHello(&browserwire.Error{Code: browserwire.CodeUnknownKey, Message: "the run has ended"})
	_, err = f.grant("example.com")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testToken)

	rows, err := f.d.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, rows.Err())
	require.Contains(t, tables, "browser_audit")
	for _, table := range tables {
		assert.NotContains(t, dumpTable(t, f.d, table), testToken, table)
	}
	require.NotEmpty(t, f.logs)
	assert.NotContains(t, strings.Join(f.logs, "\n"), testToken)
}

// The connect part of TestFILES01_AgentBrowser: a grant whose Chrome import
// fails, a refused large result and a sign-in, in f's log. A run's results
// are never files, so no grant folder is made. page and script are canaries.
func files01Connect(t *testing.T, f *cli, page, script string) {
	t.Helper()
	ctx := context.Background()
	f.desk.Restart("inst-connect")
	deps := f.deps
	deps.ConnectToken, deps.InlineOnly = testToken, true
	deps.hasChrome = func() bool { return true }
	out, err := GrantConnect(ctx, deps, testRun, []string{"example.com"})
	require.NoError(t, err)
	require.True(t, out.ChromeFailed)
	f.desk.Answer(browserwire.CmdEval, map[string]string{"json": strings.Repeat(page, inlineLimit)})
	_, err = Run(ctx, deps, ConnectKey(testRun), VerbEval, VerbArgs{JS: script})
	require.Error(t, err)
	f.desk.Answer(browserwire.CmdLoginState, map[string]string{"state": "none"})
	f.desk.Answer(browserwire.CmdLoginOpen, map[string]string{"host": "example.com"})
	res, err := Run(ctx, deps, ConnectKey(testRun), VerbLogin, VerbArgs{Host: "example.com"})
	require.NoError(t, err)
	require.Equal(t, LoginWaiting, res.State)
	g, ok, err := f.d.LatestBrowserGrant(ctx, ConnectKey(testRun))
	require.NoError(t, err)
	require.True(t, ok)
	assert.NoDirExists(t, browserwire.GrantDir(f.dbPath, g.ID))
}
