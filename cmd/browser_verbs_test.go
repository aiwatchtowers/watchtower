package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/db"
	"watchtower/internal/dbkey"
)

// browserVerbFixture is browserCLIFixture inside one terminal session of the
// workbench, in its folder, with a fake Desktop.
func browserVerbFixture(t *testing.T) (database *db.DB, wb, session int64, desk *wiretest.Desktop) {
	t.Helper()
	database, wb, folder, _ := browserCLIFixture(t)
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id) VALUES (?, 'claude', 't', ?, 'uuid')`, wb, folder)
	require.NoError(t, err)
	session, err = res.LastInsertId()
	require.NoError(t, err)
	t.Setenv(agentbrowser.SessionEnv, strconv.FormatInt(session, 10))
	t.Setenv(agentbrowser.ChatEnv, "")
	t.Chdir(folder)
	desk = wiretest.New(t, "inst-a")
	prev := browserDial
	browserDial = desk.Dial
	t.Cleanup(func() { browserDial = prev })
	return database, wb, session, desk
}

// grantBrowser is a granted, installed grant of the session.
func grantBrowser(t *testing.T, database *db.DB, session int64, domain string) int64 {
	t.Helper()
	ctx := context.Background()
	res, err := database.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, payload, status, answer, level, origin)
		SELECT project_id, id, 'question', 't', '{}', 'answered', '{}', 'full', 'agent' FROM terminal_sessions WHERE id = ?`, session)
	require.NoError(t, err)
	ask, err := res.LastInsertId()
	require.NoError(t, err)
	var id int64
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		var err error
		id, err = database.InsertBrowserGrantTx(tx, db.BrowserGrant{AskID: ask, InstanceKey: "session:" + strconv.FormatInt(session, 10),
			InstanceID: "inst-a", Domains: []string{domain}, CreatedAt: db.BrowserStamp(time.Now())})
		return err
	}))
	won, err := database.SetBrowserGrantDecision(ctx, id, []string{domain}, "none", time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.True(t, won)
	return id
}

// Each verb passes its arguments on and prints the answer.
func TestBrowserVerbsRun(t *testing.T) {
	database, _, session, desk := browserVerbFixture(t)
	grantBrowser(t, database, session, "example.com")
	page := map[string]any{"url": "https://example.com/", "title": "Example Domain", "changed": true}
	desk.Answer(browserwire.CmdOpen, page)
	desk.Answer(browserwire.CmdAct, page)
	desk.Answer(browserwire.CmdRead, map[string]any{"text": "o1 link More", "total_chars": 12})
	desk.Answer(browserwire.CmdEval, map[string]string{"json": "42"})

	out, err := runBrowserCmd(t, "open", "example.com")
	require.NoError(t, err, out)
	assert.Contains(t, out, "Example Domain")
	out, err = runBrowserCmd(t, "read", "--mode", "aria", "--find", "More", "--offset", "5", "--max-chars", "100")
	require.NoError(t, err, out)
	assert.Contains(t, out, "o1 link More")
	var in map[string]any
	desk.Args(browserwire.CmdRead, &in)
	assert.Equal(t, map[string]any{"mode": "aria", "find": "More", "offset": 5.0, "max_chars": 100.0}, in)
	out, err = runBrowserCmd(t, "act", "o1", "type", "hello there")
	require.NoError(t, err, out)
	assert.Contains(t, out, "page changed")
	in = nil
	desk.Args(browserwire.CmdAct, &in)
	assert.Equal(t, map[string]any{"ref": "o1", "action": "type", "text": "hello there"}, in)
	out, err = runBrowserCmd(t, "eval", "6*7")
	require.NoError(t, err, out)
	assert.Contains(t, out, "42")

	out, err = runBrowserCmd(t, "act", "o1", "click", "--json")
	require.NoError(t, err, out)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.Equal(t, true, got["ok"])
	assert.Equal(t, "act", got["verb"])
	assert.Equal(t, true, got["changed"])
	assert.Contains(t, got["text"], "Example Domain")

	h := desk.Hellos()[0]
	assert.Equal(t, "session:"+strconv.FormatInt(session, 10), h.Key)
	assert.Equal(t, os.Getpid(), h.PID)
	assert.NotEmpty(t, h.Cwd)
}

// --json says what the page's dialogs said too: in the text of an answer and
// in the message of a failure.
func TestBrowserVerbs_JSONCarriesTheDialogs(t *testing.T) {
	database, _, session, desk := browserVerbFixture(t)
	grantBrowser(t, database, session, "example.com")
	dialogs := []map[string]string{{"kind": "alert", "text": "Saved"}}
	desk.Answer(browserwire.CmdRead, map[string]any{"text": "o1 link More", "total_chars": 12, "dialogs": dialogs})
	out, err := runBrowserCmd(t, "read", "--json")
	require.NoError(t, err, out)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.Contains(t, got["text"], "page dialog: alert \"Saved\"")

	desk.Answer(browserwire.CmdRead, map[string]any{"path": "/elsewhere/x", "dialogs": dialogs})
	out, err = runBrowserCmd(t, "read", "--json")
	require.Error(t, err)
	got = nil
	require.NoError(t, json.NewDecoder(strings.NewReader(out)).Decode(&got), out)
	assert.Equal(t, browserwire.CodeFailed, got["code"])
	assert.Contains(t, got["message"], "page dialog: alert \"Saved\"")
}

// The exit code tells an agent what to do: 2 a refusal it can fix, 3 no
// Watchtower, 1 the rest; --json carries the code and the message too.
func TestBrowserVerbs_ExitCodes(t *testing.T) {
	database, wb, session, desk := browserVerbFixture(t)
	_, err := runBrowserCmd(t, "read")
	assert.Equal(t, 2, exitCodeOf(err))
	assert.Contains(t, err.Error(), "browser_request")

	grantBrowser(t, database, session, "example.com")
	out, err := runBrowserCmd(t, "open", "https://example.net/", "--json")
	assert.Equal(t, 2, exitCodeOf(err))
	var got map[string]any
	require.NoError(t, json.NewDecoder(strings.NewReader(out)).Decode(&got), out)
	assert.Equal(t, false, got["ok"])
	assert.Equal(t, browserwire.CodeOutsideGrant, got["code"])
	assert.Contains(t, got["message"], "example.net")
	assert.NotContains(t, got, "text")

	require.NoError(t, database.SetAgentBrowser(context.Background(), wb, false))
	dials := desk.Dials()
	_, err = runBrowserCmd(t, "read")
	assert.Equal(t, 1, exitCodeOf(err))
	assert.Contains(t, err.Error(), browserwire.CodeOff)
	assert.Equal(t, dials, desk.Dials())
	require.NoError(t, database.SetAgentBrowser(context.Background(), wb, true))

	browserDial = browserwire.Dial // nothing serves the fixture's folder
	_, err = runBrowserCmd(t, "read")
	assert.Equal(t, 3, exitCodeOf(err))
	assert.Contains(t, err.Error(), browserwire.MsgNoDesktop)
}

func TestBrowserVerbs_BadArgs(t *testing.T) {
	browserVerbFixture(t)
	for _, args := range [][]string{{"read", "--mode", "html"}, {"act", "o1", "hover"}, {"act", "o1", "type"}} {
		_, err := runBrowserCmd(t, args...)
		assert.Equal(t, 1, exitCodeOf(err), args)
		assert.Contains(t, err.Error(), browserwire.CodeBadArgs, args)
	}
	_, err := runBrowserCmd(t, "open")
	require.Error(t, err)
}

// Outside a Watchtower session or chat no verb runs.
func TestBrowserVerbs_NoIdentity(t *testing.T) {
	_, _, _, desk := browserVerbFixture(t)
	t.Chdir(t.TempDir())
	_, err := runBrowserCmd(t, "read")
	assert.Equal(t, 1, exitCodeOf(err))
	assert.Contains(t, err.Error(), agentbrowser.MsgNoIdentity)
	assert.Zero(t, desk.Dials())
}

// F12: a sandbox that blocks the socket may block the database first; the
// answer still names the sandbox, not the database.
func TestBrowserVerbs_SandboxBlocksTheDatabase(t *testing.T) {
	browserVerbFixture(t)
	_, err := runBrowserCmd(t, "status") // the config's one-time schema_format bump
	require.NoError(t, err)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(cfg.DBPath() + suffix)
	}
	require.NoError(t, os.Remove(cfg.DBPath()))
	require.NoError(t, os.Mkdir(cfg.DBPath(), 0o700)) // cannot be opened as a database
	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
		return nil, &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgSandboxBlocked}
	}
	_, err = runBrowserCmd(t, "read")
	assert.Equal(t, 3, exitCodeOf(err))
	assert.Contains(t, err.Error(), browserwire.MsgSandboxBlocked)

	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
		return nil, &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop}
	}
	_, err = runBrowserCmd(t, "read")
	assert.Equal(t, 1, exitCodeOf(err))
	assert.Contains(t, err.Error(), "opening database")
}

// TestBrowserVerbs_KeyErrorShowsTheSentence: a verb that cannot have the
// database's key says the same sentence as every other command, with --json
// too, and nothing of the opener's text (it names the file). The browser is
// not asked.
func TestBrowserVerbs_KeyErrorShowsTheSentence(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(t *testing.T, w keyWorkspace)
	}{
		{"locked", keySentenceLocked, func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"dev key file missing", keySentenceKeyFileMissing, func(t *testing.T, w keyWorkspace) {
			w.writeEncrypted(t, devKeyStore(), "watchtower.db")
			require.NoError(t, os.Remove(filepath.Join(w.dir, dbkey.DevKeyFile)))
			withTestKeyStore(t, devKeyStore())
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			c.setup(t, w)
			t.Cleanup(resetBrowserFlags)
			prev := browserDial
			browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
				return nil, &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop}
			}
			t.Cleanup(func() { browserDial = prev })

			code, stdout, stderr := execKeyCLI(t, browserCmd.Commands(), "", "browser", "read")
			assert.Equal(t, 1, code)
			assert.Equal(t, c.want+"\n", stderr)
			assert.Empty(t, stdout)

			code, stdout, stderr = execKeyCLI(t, browserCmd.Commands(), "", "browser", "read", "--json")
			assert.Equal(t, 1, code)
			assert.Equal(t, c.want+"\n", stderr)
			var refused struct {
				Verb, Code, Message string
				OK                  bool
			}
			require.NoError(t, json.Unmarshal([]byte(stdout), &refused), stdout)
			assert.Equal(t, "read", refused.Verb)
			assert.Equal(t, browserwire.CodeFailed, refused.Code)
			assert.Equal(t, c.want, refused.Message)
			assert.False(t, refused.OK)
		})
	}
}

// holdDatabaseFile holds the file as the one-time encryption does at the app's
// launch (dbencrypt's openSource), until the test ends.
func holdDatabaseFile(t *testing.T, path string) {
	t.Helper()
	d, err := db.OpenExistingRW(path, time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	conn, err := d.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	for _, pragma := range []string{"journal_mode = DELETE", "locking_mode = EXCLUSIVE"} {
		var mode string
		require.NoError(t, conn.QueryRowContext(context.Background(), "PRAGMA "+pragma).Scan(&mode))
		require.Contains(t, strings.ToLower(pragma), mode)
	}
	tx, err := conn.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}

// TestBrowserVerbs_LockedDatabase: while the app encrypts the database at its
// launch the file is locked and the socket not there yet: the verb answers as
// for a Watchtower that is not running. With the app there, it is to be tried
// again. Neither names the file.
func TestBrowserVerbs_LockedDatabase(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	holdDatabaseFile(t, w.dbPath)
	t.Cleanup(resetBrowserFlags)
	prev := browserDial
	t.Cleanup(func() { browserDial = prev })
	noDesktop := &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop}
	cases := []struct {
		name       string
		dial       func(context.Context, string, browserwire.Hello) (*browserwire.Client, error)
		exit       int
		code, want string
	}{
		{"no Desktop", func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) { return nil, noDesktop },
			3, browserwire.CodeNoDesktop, browserwire.MsgNoDesktop},
		{"Desktop running", wiretest.New(t, "inst-a").Dial, 1, browserwire.CodeFailed, msgBrowserDatabaseBusy},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			browserDial = c.dial
			code, stdout, stderr := execKeyCLI(t, browserCmd.Commands(), "", "browser", "read", "--json")
			assert.Equal(t, c.exit, code)
			assert.Contains(t, stderr, c.want)
			assert.NotContains(t, stderr+stdout, "watchtower.db")
			var refused struct{ Code, Message string }
			require.NoError(t, json.Unmarshal([]byte(stdout), &refused), stdout)
			assert.Equal(t, c.code, refused.Code)
			assert.Equal(t, c.want, refused.Message)
		})
	}
}

// TestBrowserVerbs_OldSchemaFormat: with an old db.schema_format the root's
// pre-run opens the database before the verb does. A failure there is the
// same answer, in JSON too.
func TestBrowserVerbs_OldSchemaFormat(t *testing.T) {
	noDesktop := &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop}
	prev := browserDial
	t.Cleanup(func() { browserDial = prev })
	t.Cleanup(resetBrowserFlags)
	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) { return nil, noDesktop }
	cases := []struct {
		name  string
		setup func(t *testing.T, w keyWorkspace)
		exit  int
		code  string
		want  string
	}{
		{"locked file", func(t *testing.T, w keyWorkspace) {
			w.writePlaintext(t)
			holdDatabaseFile(t, w.dbPath)
		}, 3, browserwire.CodeNoDesktop, browserwire.MsgNoDesktop},
		{"missing key", func(t *testing.T, w keyWorkspace) {
			w.writeEncrypted(t, devKeyStore(), "watchtower.db")
			require.NoError(t, os.Remove(filepath.Join(w.dir, dbkey.DevKeyFile)))
			withTestKeyStore(t, devKeyStore())
		}, 1, browserwire.CodeFailed, keySentenceKeyFileMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			c.setup(t, w)
			require.NoError(t, os.WriteFile(w.cfgPath, []byte("active_workspace: "+keyWorkspaceName+"\n"), 0o600))
			code, stdout, stderr := execKeyCLI(t, browserCmd.Commands(), "", "browser", "read", "--json")
			assert.Equal(t, c.exit, code)
			assert.Contains(t, stderr, c.want)
			assert.NotContains(t, stderr+stdout, "watchtower.db")
			var refused struct{ Code, Message string }
			require.NoError(t, json.Unmarshal([]byte(stdout), &refused), stdout)
			assert.Equal(t, c.code, refused.Code)
			assert.Equal(t, c.want, refused.Message)
		})
	}
}

// TestBrowserVerbs_EncryptedDatabase: the verbs open an encrypted workspace
// with the key of the command line's own source.
func TestBrowserVerbs_EncryptedDatabase(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())
	t.Cleanup(resetBrowserFlags)
	t.Chdir(w.home)
	code, _, stderr := execKeyCLI(t, browserCmd.Commands(), "", "browser", "read")
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, agentbrowser.MsgNoIdentity, "past the open")
}

// The two switches: --workbench flips the workbench's, --chats the
// setting of chats on no workbench; turning on is the owner's alone.
func TestBrowserSwitches(t *testing.T) {
	database, wb, folder, f := browserCLIFixture(t)
	ctx := context.Background()
	id := strconv.FormatInt(wb, 10)
	chats := func() bool {
		on, err := database.AgentBrowserInChats(ctx)
		require.NoError(t, err)
		return on
	}
	bench := func() bool {
		on, err := database.AgentBrowserEnabled(ctx, wb)
		require.NoError(t, err)
		return on
	}
	out, err := runBrowserCmd(t, "disable", "--workbench", id, "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, `{"workbench_id":`+id+`,"enabled":false}`, out)
	assert.False(t, bench())
	assert.True(t, chats())
	out, err = runBrowserCmd(t, "disable", "--chats", "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, `{"chats":true,"enabled":false}`, out)
	assert.False(t, chats())
	assert.Empty(t, f.servers[folder], "the chats switch registers nothing")

	t.Setenv("CLAUDECODE", "1")
	for _, args := range [][]string{{"enable", "--chats"}, {"enable", "--workbench", id}} {
		_, err = runBrowserCmd(t, args...)
		assert.ErrorContains(t, err, "refusing to enable the agent browser under an AI agent")
	}
	assert.False(t, chats())
	assert.False(t, bench())
	t.Setenv("CLAUDECODE", "")

	out, err = runBrowserCmd(t, "enable", "--chats")
	require.NoError(t, err, out)
	assert.Contains(t, out, "on in chats")
	assert.True(t, chats())
	out, err = runBrowserCmd(t, "enable", "--workbench", id, "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, `{"workbench_id":`+id+`,"enabled":true}`, out)
	assert.True(t, bench())

	_, err = runBrowserCmd(t, "enable", "--chats", "--workbench", id)
	assert.ErrorContains(t, err, "not both")
	_, err = runBrowserCmd(t, "disable")
	assert.ErrorContains(t, err, "--workbench")
}

func TestBrowserStatus(t *testing.T) {
	database, wb, session, desk := browserVerbFixture(t)
	grantBrowser(t, database, session, "example.com")
	desk.RefuseHello(&browserwire.Error{Code: browserwire.CodeUnknownKey, Message: "no caller"})
	id := strconv.FormatInt(wb, 10)
	out, err := runBrowserCmd(t, "status", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, "agent browser in workbench "+id+": on")
	assert.Contains(t, out, "Watchtower: running")
	assert.Contains(t, out, "example.com")
	assert.NotContains(t, out, "Node")
	out, err = runBrowserCmd(t, "status", "--json")
	require.NoError(t, err, out)
	var got struct {
		Chats   bool `json:"chats"`
		Running bool `json:"desktop_running"`
		Grants  []struct {
			Key     string   `json:"key"`
			Domains []string `json:"domains"`
			Granted bool     `json:"granted"`
		} `json:"grants"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.True(t, got.Chats)
	assert.True(t, got.Running)
	require.Len(t, got.Grants, 1)
	assert.Equal(t, "session:"+strconv.FormatInt(session, 10), got.Grants[0].Key)
	assert.Equal(t, []string{"example.com"}, got.Grants[0].Domains)
	assert.True(t, got.Grants[0].Granted)

	// Not running: a row its sweep has not ended yet is no live grant.
	browserDial = browserwire.Dial
	out, err = runBrowserCmd(t, "status")
	require.NoError(t, err, out)
	assert.Contains(t, out, "agent browser in chats: on")
	assert.Contains(t, out, "Watchtower: not running")
	assert.NotContains(t, out, "example.com")

	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
		return nil, errors.New("boom")
	}
	_, err = runBrowserCmd(t, "status")
	assert.ErrorContains(t, err, "boom")
}

func TestBrowserLogOfAChat(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	require.NoError(t, database.InsertBrowserAudit(context.Background(), db.BrowserAuditRow{ConversationID: 9, Tool: "read", BytesOut: 5, OK: new(true), CreatedAt: at}))
	require.NoError(t, database.InsertBrowserAudit(context.Background(), db.BrowserAuditRow{SessionID: 9, Tool: "eval", OK: new(true), CreatedAt: at}))
	out, err := runBrowserCmd(t, "log", "--chat", "9")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"2026-12-18", "10:00:00", "read", "-", "5", "ok"}, strings.Fields(out))
	out, err = runBrowserCmd(t, "log", "--chat", "10")
	require.NoError(t, err)
	assert.Equal(t, "no browser calls recorded for chat 10\n", out)
	_, err = runBrowserCmd(t, "log", "--chat", "9", "--session", "9")
	assert.ErrorContains(t, err, "not both")
}

// The socket and the grant folders live beside the database the CLI opened.
func TestBrowserVerbs_SocketBesideTheDatabase(t *testing.T) {
	database, _, session, desk := browserVerbFixture(t)
	grantBrowser(t, database, session, "example.com")
	desk.Answer(browserwire.CmdRead, map[string]any{"text": "x", "total_chars": 1})
	var sock string
	browserDial = func(ctx context.Context, s string, h browserwire.Hello) (*browserwire.Client, error) {
		sock = s
		return desk.Dial(ctx, s, h)
	}
	_, err := runBrowserCmd(t, "read")
	require.NoError(t, err)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(filepath.Dir(cfg.DBPath()))
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(filepath.Dir(sock))
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, "browser.sock", filepath.Base(sock))
}
