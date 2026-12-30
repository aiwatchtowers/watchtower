package cmd

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
)

const connectTestToken = "tok-sample"

// connectGrantFixture is a workspace of its own, the environment of connect
// run 7 and a fake Desktop. HOME is a temp folder with no Chrome profile.
func connectGrantFixture(t *testing.T) (database *db.DB, desk *wiretest.Desktop) {
	t.Helper()
	database = writeActionsConfig(t)
	t.Setenv(connectBrowserEnv, "7")
	t.Setenv(connectwire.TokenEnv, connectTestToken)
	desk = wiretest.New(t, "inst-a")
	prev := browserDial
	browserDial = desk.Dial
	t.Cleanup(func() { browserDial = prev })
	return database, desk
}

func makeChromeProfile(t *testing.T) {
	t.Helper()
	require.NoError(t, os.MkdirAll(agentbrowser.ChromeDir(os.Getenv("HOME")), 0o700))
}

func connectGrantRows(t *testing.T, database *db.DB) (n int) {
	t.Helper()
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM browser_grants`).Scan(&n))
	return n
}

// playbookHosts are the hosts of each service that has a playbook.
func playbookHosts(t *testing.T) map[string][]string {
	t.Helper()
	all, err := connectplay.All()
	require.NoError(t, err)
	out := map[string][]string{}
	for _, p := range all {
		if _, seen := out[p.Service]; seen {
			continue
		}
		pbs, err := connectplay.ForService(p.Service, "")
		require.NoError(t, err)
		out[p.Service] = connectplay.Hosts(pbs)
	}
	require.Contains(t, out, "company")
	require.Contains(t, out, "slack")
	return out
}

type connectHostsOut struct {
	Hosts  []string `json:"hosts"`
	Chrome bool     `json:"chrome"`
}

func runConnectHosts(t *testing.T, args ...string) connectHostsOut {
	t.Helper()
	out, err := runBrowserCmd(t, append([]string{"connect-hosts"}, args...)...)
	require.NoError(t, err, out)
	require.Equal(t, 1, strings.Count(out, "\n"), out)
	var got connectHostsOut
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	return got
}

// Every service's printed list is the one its grant row gets, and none of
// them is refused as bad arguments.
func TestConnectHosts_SameListAsTheGrant(t *testing.T) {
	for service := range playbookHosts(t) {
		t.Run(service, func(t *testing.T) {
			database, _ := connectGrantFixture(t)
			printed := runConnectHosts(t, "--service", service).Hosts
			out, err := runBrowserCmd(t, "connect-grant", "--service", service)
			require.NoError(t, err, out)
			g, ok, err := database.LatestBrowserGrant(context.Background(), agentbrowser.ConnectKey(7))
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, printed, g.GrantedDomains)
		})
	}
}

func TestConnectHosts_OpensNoDatabase(t *testing.T) {
	writeActionsConfig(t)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	// The workspace's file is no database: a command that opened it, the
	// root's pre-run included, would fail.
	require.NoError(t, os.WriteFile(cfg.DBPath(), []byte("not a database"), 0o600))
	missing := filepath.Join(t.TempDir(), "absent.db")
	prev := browserDial
	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
		t.Error("connect-hosts dialed the Desktop")
		return nil, fs.ErrPermission
	}
	t.Cleanup(func() { browserDial = prev })

	assert.NotEmpty(t, runConnectHosts(t, "--service", "slack", "--db-path", missing).Hosts)

	_, err = os.Stat(missing)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	left, err := os.ReadFile(cfg.DBPath())
	require.NoError(t, err)
	assert.Equal(t, "not a database", string(left))
}

func TestConnectHosts_UnknownService(t *testing.T) {
	connectGrantFixture(t)
	for _, args := range [][]string{{"--service", "acme"}, {}} {
		out, err := runBrowserCmd(t, append([]string{"connect-hosts"}, args...)...)
		assert.ErrorContains(t, err, "connect service", args)
		assert.Empty(t, out, args)
	}
}

func TestConnectHosts_ChromeFlag(t *testing.T) {
	connectGrantFixture(t)
	assert.False(t, runConnectHosts(t, "--service", "slack").Chrome)
	makeChromeProfile(t)
	assert.True(t, runConnectHosts(t, "--service", "slack").Chrome)
}

func TestBROWSER04_ConnectGrantRefusedUnderAnAgent(t *testing.T) {
	database, desk := connectGrantFixture(t)
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			out, err := runBrowserCmd(t, "connect-grant", "--service", "slack")
			require.ErrorContains(t, err, "under an AI agent")
			assert.ErrorContains(t, err, marker)
			assert.NotContains(t, out+err.Error(), connectTestToken)
			assert.Zero(t, connectGrantRows(t, database))
			assert.Zero(t, desk.Dials())
		})
	}
}

func TestBROWSER04_ConnectGrantNeedsALiveRun(t *testing.T) {
	database, desk := connectGrantFixture(t)
	desk.RefuseHello(&browserwire.Error{Code: browserwire.CodeUnknownKey, Message: "no such run"})
	out, err := runBrowserCmd(t, "connect-grant", "--service", "slack")
	var we *browserwire.Error
	require.ErrorAs(t, err, &we)
	assert.Equal(t, browserwire.CodeUnknownKey, we.Code)
	assert.ErrorContains(t, err, "connect run 7")
	var ec *exitCodeError
	require.ErrorAs(t, err, &ec)
	assert.NotZero(t, ec.code)
	assert.NotContains(t, out+err.Error(), connectTestToken)
	assert.Empty(t, out)
	assert.Zero(t, connectGrantRows(t, database))
}

func TestConnectGrant_DesktopClosed(t *testing.T) {
	database, _ := connectGrantFixture(t)
	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
		return nil, &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: "Watchtower is not running"}
	}
	out, err := runBrowserCmd(t, "connect-grant", "--service", "slack")
	require.ErrorContains(t, err, "not running")
	var ec *exitCodeError
	require.ErrorAs(t, err, &ec)
	assert.Equal(t, 3, ec.code)
	assert.Empty(t, out)
	assert.Zero(t, connectGrantRows(t, database))
}

func TestConnectGrant_NeedsTheRunEnv(t *testing.T) {
	database, desk := connectGrantFixture(t)
	for _, tc := range []struct{ name, run, token, want string }{
		{"no run", "", connectTestToken, connectBrowserEnv},
		{"zero", "0", connectTestToken, connectBrowserEnv},
		{"negative", "-3", connectTestToken, connectBrowserEnv},
		{"not a number", "seven", connectTestToken, connectBrowserEnv},
		{"leading zero", "07", connectTestToken, connectBrowserEnv},
		{"2^53", "9007199254740992", connectTestToken, connectBrowserEnv},
		{"no token", "7", "", connectwire.TokenEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(connectBrowserEnv, tc.run)
			t.Setenv(connectwire.TokenEnv, tc.token)
			out, err := runBrowserCmd(t, "connect-grant", "--service", "slack")
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, out+err.Error(), connectTestToken)
			assert.Zero(t, connectGrantRows(t, database))
			assert.Zero(t, desk.Dials())
		})
	}
}

func TestConnectBrowserRun(t *testing.T) {
	read := func(v string) (int64, error) {
		return connectBrowserRun(func(name string) string {
			assert.Equal(t, connectBrowserEnv, name)
			return v
		})
	}
	n, err := read("9007199254740991")
	require.NoError(t, err)
	assert.Equal(t, int64(9007199254740991), n)
	for _, v := range []string{"", "0", "-1", "x", "9007199254740992"} {
		_, err := read(v)
		assert.ErrorContains(t, err, connectBrowserEnv, v)
	}
}

// assertConnectGrant runs connect-grant for service and checks its row holds
// the playbooks' hosts, and the hello carried the token.
func assertConnectGrant(t *testing.T, service string) {
	t.Helper()
	database, desk := connectGrantFixture(t)
	want := playbookHosts(t)[service]
	out, err := runBrowserCmd(t, "connect-grant", "--service", service)
	require.NoError(t, err, out)
	assert.NotContains(t, out, connectTestToken)
	g, ok, err := database.LatestBrowserGrant(context.Background(), agentbrowser.ConnectKey(7))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, want, g.Domains)
	assert.Equal(t, want, g.GrantedDomains)
	assert.Equal(t, 1, connectGrantRows(t, database))
	require.NotEmpty(t, desk.Hellos())
	assert.Equal(t, connectTestToken, desk.Hellos()[0].Token)
}

func TestConnectGrant_DomainsAreThePlaybooks(t *testing.T) {
	assertConnectGrant(t, "slack")

	grant, _, err := browserCmd.Find([]string{"connect-grant"})
	require.NoError(t, err)
	require.True(t, grant.Hidden)
	hosts, _, err := browserCmd.Find([]string{"connect-hosts"})
	require.NoError(t, err)
	require.True(t, hosts.Hidden)
	names := func(set *pflag.FlagSet) (out []string) {
		set.VisitAll(func(f *pflag.Flag) {
			if f.Name != "help" {
				out = append(out, f.Name)
			}
		})
		return out
	}
	assert.Equal(t, []string{"db-path", "service"}, names(grant.LocalFlags()))
	assert.Subset(t, names(rootCmd.PersistentFlags()), names(grant.InheritedFlags()), "no flag carries a domain or the token")
}

func TestConnectGrant_Company(t *testing.T) {
	assertConnectGrant(t, "company")
}

func TestConnectGrant_PrintsTheOutcome(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chrome bool // a profile folder with no cookie file: the read fails before the Keychain
		out    string
		source string
	}{
		{"no Chrome", false, `{"granted":true,"chrome_failed":false}`, "logins"},
		{"Chrome cannot be read", true, `{"granted":true,"chrome_failed":true}`, "chrome"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, _ := connectGrantFixture(t)
			if tc.chrome {
				makeChromeProfile(t)
			}
			out, err := runBrowserCmd(t, "connect-grant", "--service", "slack")
			require.NoError(t, err, out)
			assert.Equal(t, tc.out+"\n", out)
			g, ok, err := database.LatestBrowserGrant(context.Background(), agentbrowser.ConnectKey(7))
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, tc.source, g.CookieSource)
		})
	}
}

// --db-path names the database the grant goes to.
func TestConnectGrant_DBPath(t *testing.T) {
	database, _ := connectGrantFixture(t)
	other := filepath.Join(t.TempDir(), "other.db")
	opened, err := db.Open(other)
	require.NoError(t, err)
	t.Cleanup(func() { _ = opened.Close() })
	out, err := runBrowserCmd(t, "connect-grant", "--service", "slack", "--db-path", other)
	require.NoError(t, err, out)
	assert.Zero(t, connectGrantRows(t, database))
	assert.Equal(t, 1, connectGrantRows(t, opened))
}

func TestConnectGrant_DBPathMissing(t *testing.T) {
	database, desk := connectGrantFixture(t)
	dir := t.TempDir()
	out, err := runBrowserCmd(t, "connect-grant", "--service", "slack", "--db-path", filepath.Join(dir, "absent.db"))
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.ErrorContains(t, err, "--db-path")
	var ec *exitCodeError
	assert.NotErrorAs(t, err, &ec, "exit 1")
	assert.NotContains(t, out, "granted")
	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, left)
	assert.Zero(t, connectGrantRows(t, database))
	assert.Zero(t, desk.Dials())
}

// Nor is the workspace's own database made when it is missing.
func TestConnectGrant_WorkspaceDatabaseMissing(t *testing.T) {
	_, desk := connectGrantFixture(t)
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: other\n"), 0o600))
	path := workspaceDBPath(t)
	out, err := runBrowserCmd(t, "connect-grant", "--service", "slack")
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.ErrorContains(t, err, "the workspace's database")
	assert.NotContains(t, out, "granted")
	assert.NoFileExists(t, path)
	assert.Zero(t, desk.Dials())
}

// A database that does not open answers as the dialing verbs do.
func TestConnectGrant_LockedDatabase(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	holdDatabaseFile(t, w.dbPath)
	for _, marker := range agentEnvMarkers {
		t.Setenv(marker, "")
	}
	t.Setenv(connectBrowserEnv, "7")
	t.Setenv(connectwire.TokenEnv, connectTestToken)
	t.Cleanup(resetBrowserFlags)
	prev := browserDial
	t.Cleanup(func() { browserDial = prev })
	noDesktop := &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop}
	for _, c := range []struct {
		name string
		dial func(context.Context, string, browserwire.Hello) (*browserwire.Client, error)
		exit int
		want string
	}{
		{"no Desktop", func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) { return nil, noDesktop },
			3, browserwire.MsgNoDesktop},
		{"Desktop running", wiretest.New(t, "inst-a").Dial, 1, msgBrowserDatabaseBusy},
	} {
		t.Run(c.name, func(t *testing.T) {
			browserDial = c.dial
			code, stdout, stderr := execKeyCLI(t, browserCmd.Commands(), "", "browser", "connect-grant", "--service", "slack")
			assert.Equal(t, c.exit, code)
			assert.Contains(t, stderr, c.want)
			assert.Empty(t, stdout)
			assert.NotContains(t, stderr, connectTestToken)
		})
	}
}

func TestConnectGrant_UnknownService(t *testing.T) {
	database, desk := connectGrantFixture(t)
	out, err := runBrowserCmd(t, "connect-grant", "--service", "acme")
	require.ErrorContains(t, err, "connect service")
	assert.Empty(t, out)
	assert.Zero(t, connectGrantRows(t, database))
	assert.Zero(t, desk.Dials())
}

func TestBrowserLog_Connect(t *testing.T) {
	database := writeActionsConfig(t)
	out, err := runBrowserCmd(t, "log", "--connect")
	require.NoError(t, err)
	assert.Equal(t, "no browser calls recorded for connect runs\n", out)

	ctx := context.Background()
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.Local)
	for _, row := range []db.BrowserAuditRow{
		{ConnectRun: 7, Tool: "open", Host: "docs.example.com", BytesOut: 12, OK: new(true), CreatedAt: at},
		{SessionID: 42, Tool: "read", Host: "acme.example.com", OK: new(true), CreatedAt: at},
		{ConversationID: 9, Tool: "eval", OK: new(true), CreatedAt: at},
		{ConnectRun: 8, Tool: "act", CreatedAt: at.Add(time.Second)},
	} {
		require.NoError(t, database.InsertBrowserAudit(ctx, row))
	}
	out, err = runBrowserCmd(t, "log", "--connect")
	require.NoError(t, err, out)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 2, out)
	// Six fields, oldest first: nothing of a page is among them.
	assert.Equal(t, []string{"2026-12-29", "10:00:00", "open", "docs.example.com", "12", "ok"}, strings.Fields(lines[0]))
	assert.Equal(t, []string{"2026-12-29", "10:00:01", "act", "-", "0", "unfinished"}, strings.Fields(lines[1]))

	for _, args := range [][]string{{"--session", "42"}, {"--chat", "9"}, {"--session", "0"}, {"--session", "-1"}, {"--chat", "0"}} {
		_, err := runBrowserCmd(t, append([]string{"log", "--connect"}, args...)...)
		assert.ErrorContains(t, err, "not both", args)
	}
}

func TestBrowserLog_ConnectSaysWhenRowsAreCut(t *testing.T) {
	database := writeActionsConfig(t)
	prev := connectLogRows
	connectLogRows = 2
	t.Cleanup(func() { connectLogRows = prev })
	add := func(tool string) {
		require.NoError(t, database.InsertBrowserAudit(context.Background(), db.BrowserAuditRow{ConnectRun: 7, Tool: tool, CreatedAt: time.Unix(0, 0)}))
	}
	logLines := func() []string {
		out, err := runBrowserCmd(t, "log", "--connect")
		require.NoError(t, err, out)
		return strings.Split(strings.TrimRight(out, "\n"), "\n")
	}
	add("open")
	add("read")
	assert.Len(t, logLines(), 2, "as many as the cap: nothing is cut")
	add("act")
	lines := logLines()
	require.Len(t, lines, 3)
	assert.Contains(t, lines[0], "read")
	assert.Contains(t, lines[1], "act")
	assert.Equal(t, "older calls are not shown: these are the newest 2", lines[2])
}
