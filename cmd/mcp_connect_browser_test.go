package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
)

const connectNoBrowserLine = "the browser is not available in this run; guide in words"

var connectBrowserTools = []string{"browser_open", "browser_read", "browser_act", "browser_login", "browser_give_up"}

// fakeConnectRun is the Desktop's side of a connect run's socket. It admits
// one hello after another, each with the run's token, and answers {} unless
// answer says otherwise.
type fakeConnectRun struct {
	// answer is a request's response; nil is no answer at all.
	answer func(connectwire.Request) *connectwire.Response
	got    chan string // the tool of each request

	mu    sync.Mutex
	tools []string
}

func newFakeConnectRun(t *testing.T) *fakeConnectRun {
	t.Helper()
	// Not t.TempDir: its long name can pass macOS's 104-byte sun_path.
	dir, err := os.MkdirTemp("", "cr")
	require.NoError(t, err)
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	require.NoError(t, err)
	f := &fakeConnectRun{got: make(chan string, 64), answer: func(connectwire.Request) *connectwire.Response {
		return &connectwire.Response{Result: json.RawMessage(`{}`)}
	}}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { f.serve(t, conn) })
		}
	})
	t.Cleanup(func() { // after the server's own cleanup, which ends its connection
		_ = ln.Close()
		wg.Wait()
		_ = os.RemoveAll(dir)
	})
	t.Setenv(connectwire.SocketEnv, filepath.Join(dir, "s"))
	return f
}

func (f *fakeConnectRun) serve(t *testing.T, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	sc, enc := bufio.NewScanner(conn), json.NewEncoder(conn)
	var h connectwire.Hello
	if !sc.Scan() || json.Unmarshal(sc.Bytes(), &h) != nil || h.Token != connectTestToken {
		t.Errorf("bad hello %s", sc.Bytes())
		return
	}
	_ = enc.Encode(connectwire.HelloReply{OK: true})
	for sc.Scan() {
		var r connectwire.Request
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Errorf("request %s: %v", sc.Bytes(), err)
			return
		}
		f.mu.Lock()
		f.tools = append(f.tools, r.Tool)
		f.mu.Unlock()
		if resp := f.answer(r); resp != nil {
			resp.ID = r.ID
			_ = enc.Encode(resp)
		}
		f.got <- r.Tool
	}
}

func (f *fakeConnectRun) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tools)
}

// serveConnectMCP runs `watchtower mcp --connect slack args…` for one client
// in memory. stop ends the client and waits for the command, which must have
// ended well.
func serveConnectMCP(t *testing.T, args ...string) (cs *mcpsdk.ClientSession, stop func()) {
	t.Helper()
	st, ct := mcpsdk.NewInMemoryTransports()
	prev := mcpConnectTransport
	mcpConnectTransport = func() mcpsdk.Transport { return st }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, append([]string{"mcp", "--connect", "slack"}, args...)...)
		done <- err
		cancel()
	}()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	stop = sync.OnceFunc(func() {
		if err == nil {
			_ = cs.Close()
		}
		assert.NoError(t, <-done, "the server starts and ends well")
		mcpConnectTransport = prev
	})
	if err != nil {
		stop()
		t.Fatalf("no MCP server: %v", err)
	}
	t.Cleanup(stop)
	return cs, stop
}

func connectToolNames(t *testing.T, cs *mcpsdk.ClientSession) (names []string) {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	return names
}

func callConnectTool(t *testing.T, cs *mcpsdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.Len(t, res.Content, 1)
	return res.Content[0].(*mcpsdk.TextContent).Text, res.IsError
}

func slackConnectTools(t *testing.T) []string {
	t.Helper()
	pb, err := connectplay.Load("slack")
	require.NoError(t, err)
	return pb.Tools
}

// wordsOnly checks that the server came up without the browser and says so.
func wordsOnly(t *testing.T, cs *mcpsdk.ClientSession) {
	t.Helper()
	assert.ElementsMatch(t, slackConnectTools(t), connectToolNames(t, cs))
	said := cs.InitializeResult().Instructions
	assert.Contains(t, said, connectNoBrowserLine)
	assert.NotContains(t, said, connectTestToken)
}

func workspaceDBPath(t *testing.T) string {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	return cfg.DBPath()
}

// schemaAhead makes database one a newer Watchtower migrated.
func schemaAhead(t *testing.T, database *db.DB) {
	t.Helper()
	_, err := database.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (999999, 1)`)
	require.NoError(t, err)
}

func notADatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "watchtower.db")
	require.NoError(t, os.WriteFile(path, []byte("not a database"), 0o600))
	return path
}

func TestMCPConnect_BrowserFlagIsTheOnlyNewOne(t *testing.T) {
	t.Setenv(connectwire.SocketEnv, "")
	t.Setenv(connectwire.TokenEnv, "")
	dbPath := filepath.Join(t.TempDir(), "never.db")
	run := func(args ...string) error {
		_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, append([]string{"mcp"}, args...)...)
		return err
	}
	values := map[string]string{"bool": "true", "int64": "7", "string": "x", "stringSlice": "x"}
	tried := 0
	mcpCmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		want := "--connect runs alone: drop --" + f.Name
		switch f.Name {
		case "connect", "db-path", "connect-browser", "help":
			return
		case "project":
			want = "Repair install" // the pre-rename registration's own line
		case "read-folder", "folder-only":
			want = "--read-folder" // the folder mode refuses --connect
		}
		value, ok := values[f.Value.Type()]
		require.True(t, ok, "a value for --%s (%s)", f.Name, f.Value.Type())
		for _, with := range [][]string{nil, {"--connect-browser"}} {
			args := append([]string{"--connect", "slack", "--db-path", dbPath, "--" + f.Name + "=" + value}, with...)
			assert.ErrorContains(t, run(args...), want, args)
		}
		tried++
	})
	assert.Greater(t, tried, 10)

	// Beside --connect and --db-path it passes: the next refusal is the
	// missing socket.
	err := run("--connect", "slack", "--db-path", dbPath, "--connect-browser")
	require.ErrorContains(t, err, connectwire.SocketEnv)

	// And nowhere else.
	for _, mode := range [][]string{
		{}, {"--chat"}, {"--chat", "--chat-browser"}, {"--workbench", "7"}, {"--targets"}, {"--surface", "main"},
	} {
		args := append(slices.Clone(mode), "--connect-browser", "--db-path", dbPath)
		assert.ErrorContains(t, run(args...), "--connect-browser requires --connect", args)
	}
	assert.ErrorContains(t, run("--read-folder", t.TempDir(), "--folder-only", "--connect-browser"), "drop --connect-browser")
	assert.NoFileExists(t, dbPath)
}

func TestMCPConnect_NoDatabaseMountsNoBrowserTools(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, *db.DB) string{
		"cannot be opened": func(t *testing.T, _ *db.DB) string { return notADatabase(t) },
		"missing":          func(t *testing.T, _ *db.DB) string { return filepath.Join(t.TempDir(), "never.db") },
		"schema ahead": func(t *testing.T, database *db.DB) string {
			schemaAhead(t, database)
			return workspaceDBPath(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			database, desk := connectGrantFixture(t)
			newFakeConnectRun(t)
			path := setup(t, database)
			before, _ := os.ReadFile(path)
			cs, stop := serveConnectMCP(t, "--connect-browser", "--db-path", path)
			wordsOnly(t, cs)
			stop()
			assert.Zero(t, desk.Dials())
			if name == "schema ahead" {
				return // the open handle of the fixture may write the file
			}
			after, _ := os.ReadFile(path)
			assert.Equal(t, before, after, "the file is left as it was")
		})
	}
}

// The schema check of the workspace the config names fails as an unopenable
// database does: no browser, and the server still starts.
func TestMCPConnect_FailedSchemaCheckMountsNoBrowserTools(t *testing.T) {
	database, _ := connectGrantFixture(t)
	path := workspaceDBPath(t)
	require.NoError(t, database.Close())
	require.NoError(t, os.WriteFile(path, []byte("not a database"), 0o600))
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: test\ndb:\n  schema_format: 1\n"), 0o600))
	run := newFakeConnectRun(t)
	cs, _ := serveConnectMCP(t, "--connect-browser", "--db-path", path)
	wordsOnly(t, cs)
	assert.Equal(t, connectwire.ToolBrowserUnavailable, <-run.got)
}

func TestMCPConnect_WithoutTheFlagOpensNoDatabase(t *testing.T) {
	_, desk := connectGrantFixture(t)
	run := newFakeConnectRun(t)
	config, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	dir := t.TempDir()
	for _, args := range [][]string{{"--db-path", filepath.Join(dir, "never.db")}, nil} {
		cs, stop := serveConnectMCP(t, args...)
		assert.ElementsMatch(t, slackConnectTools(t), connectToolNames(t, cs))
		assert.Empty(t, cs.InitializeResult().Instructions)
		stop()
	}
	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, left)
	after, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	assert.Equal(t, string(config), string(after))
	assert.Zero(t, desk.Dials())
	assert.Empty(t, run.requests())
}

func TestMCPConnect_BrowserFlagWithoutRunEnv(t *testing.T) {
	for name, value := range map[string]string{"absent": "-", "empty": "", "zero": "0", "negative": "-3", "not a number": "seven"} {
		t.Run(name, func(t *testing.T) {
			_, desk := connectGrantFixture(t)
			if value = strings.TrimSuffix(value, "-"); name == "absent" {
				require.NoError(t, os.Unsetenv(connectBrowserEnv)) // the fixture's t.Setenv restores it
			} else {
				t.Setenv(connectBrowserEnv, value)
			}
			newFakeConnectRun(t)
			config, err := os.ReadFile(flagConfig)
			require.NoError(t, err)
			dir := t.TempDir()
			cs, stop := serveConnectMCP(t, "--connect-browser", "--db-path", filepath.Join(dir, "never.db"))
			wordsOnly(t, cs)
			stop()
			left, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.Empty(t, left, "no database is opened")
			after, err := os.ReadFile(flagConfig)
			require.NoError(t, err)
			assert.Equal(t, string(config), string(after), "nor is the schema check run")
			assert.Zero(t, desk.Dials())
		})
	}
}

func TestMCPConnect_UnmountedBrowserTellsTheController(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, *db.DB) string{
		"no run env": func(t *testing.T, _ *db.DB) string {
			t.Setenv(connectBrowserEnv, "")
			return workspaceDBPath(t)
		},
		"cannot be opened": func(t *testing.T, _ *db.DB) string { return notADatabase(t) },
		"schema ahead": func(t *testing.T, database *db.DB) string {
			schemaAhead(t, database)
			return workspaceDBPath(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			database, _ := connectGrantFixture(t)
			run := newFakeConnectRun(t)
			cs, stop := serveConnectMCP(t, "--connect-browser", "--db-path", setup(t, database))
			assert.Equal(t, connectwire.ToolBrowserUnavailable, <-run.got)
			wordsOnly(t, cs)
			stop()
			assert.Equal(t, []string{connectwire.ToolBrowserUnavailable}, run.requests(), "exactly once")
		})
	}
	for name, args := range map[string][]string{"mounted": {"--connect-browser"}, "without the flag": nil} {
		t.Run(name, func(t *testing.T) {
			connectGrantFixture(t)
			run := newFakeConnectRun(t)
			cs, stop := serveConnectMCP(t, append([]string{"--db-path", workspaceDBPath(t)}, args...)...)
			want := slackConnectTools(t)
			if args != nil {
				want = append(slices.Clone(want), connectBrowserTools...)
			}
			assert.ElementsMatch(t, want, connectToolNames(t, cs))
			assert.Empty(t, cs.InitializeResult().Instructions)
			stop()
			assert.Empty(t, run.requests())
		})
	}
}

func TestMCPConnect_UnavailableCallFailureDoesNotStopTheServer(t *testing.T) {
	for name, answer := range map[string]*connectwire.Response{
		"an app that does not know the call": {Error: &connectwire.Error{Code: connectwire.CodeUnknownTool, Message: "no such tool"}},
		"no answer":                          nil,
	} {
		t.Run(name, func(t *testing.T) {
			connectGrantFixture(t)
			t.Setenv(connectBrowserEnv, "")
			run := newFakeConnectRun(t)
			ok := run.answer
			run.answer = func(r connectwire.Request) *connectwire.Response {
				if r.Tool == connectwire.ToolBrowserUnavailable {
					return answer
				}
				return ok(r)
			}
			cs, stop := serveConnectMCP(t, "--connect-browser")
			require.Equal(t, connectwire.ToolBrowserUnavailable, <-run.got)
			wordsOnly(t, cs)
			text, isErr := callConnectTool(t, cs, "connect_status", map[string]any{})
			assert.False(t, isErr, text)
			stop() // must not wait for an answer that never comes
			assert.Equal(t, []string{connectwire.ToolBrowserUnavailable, "connect_status"}, run.requests())
		})
	}
}

// The news goes out also when the client leaves at once, and a send that
// failed is noted then too.
func TestMCPConnect_UnavailableIsSentWhenTheClientLeavesAtOnce(t *testing.T) {
	leave := func(t *testing.T, before func(*connectwire.Client)) (*connectwire.Client, string) {
		resetMCPFlags(t)
		t.Setenv(connectBrowserEnv, "")
		mcpFlagConnectBrowser = true
		c, err := connectwire.Dial(context.Background(), os.Getenv(connectwire.SocketEnv), connectTestToken, "slack")
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		before(c)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var stderr bytes.Buffer
		_, done := connectServer(ctx, c, nil, os.Getenv, &stderr)
		done()
		assert.NotContains(t, stderr.String(), connectTestToken)
		return c, stderr.String()
	}
	t.Run("sent", func(t *testing.T) {
		connectGrantFixture(t)
		run := newFakeConnectRun(t)
		c, stderr := leave(t, func(*connectwire.Client) {})
		assert.NotContains(t, stderr, "telling the app")
		// The app reads its lines in order: this answer comes after the news.
		_, err := c.Call(context.Background(), "connect_status", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{connectwire.ToolBrowserUnavailable, "connect_status"}, run.requests())
	})
	t.Run("the connection is gone", func(t *testing.T) {
		connectGrantFixture(t)
		run := newFakeConnectRun(t)
		_, stderr := leave(t, func(c *connectwire.Client) { _ = c.Close() })
		assert.Contains(t, stderr, "telling the app that the browser is not available: closed: ")
		assert.Empty(t, run.requests())
	})
}

// A workspace without its database gets none from here: no browser, no file.
func TestMCPConnect_MissingWorkspaceDatabaseIsNotCreated(t *testing.T) {
	_, desk := connectGrantFixture(t)
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: other\n"), 0o600))
	path := workspaceDBPath(t)
	require.NoFileExists(t, path)
	run := newFakeConnectRun(t)
	cs, stop := serveConnectMCP(t, "--connect-browser")
	wordsOnly(t, cs)
	stop()
	require.NoFileExists(t, path)
	assert.NoDirExists(t, filepath.Dir(path))
	assert.Zero(t, desk.Dials())
	assert.Equal(t, connectwire.ToolBrowserUnavailable, <-run.got)
}

type failingCaller struct{ calls int }

func (f *failingCaller) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("not this one")
}

func (f *failingCaller) CallSent(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	f.calls++
	return nil, errors.New("connection reset")
}

// Why the browser is missing, and a call that failed, go to stderr, never
// with the run's token.
func TestMCPConnect_UnavailableIsNotedOnStderr(t *testing.T) {
	connectGrantFixture(t)
	resetMCPFlags(t)
	prev := mcpFlagDBPath
	t.Cleanup(func() { mcpFlagDBPath = prev })
	mcpFlagConnectBrowser, mcpFlagDBPath = true, notADatabase(t)
	c := &failingCaller{}
	var stderr bytes.Buffer
	_, done := connectServer(context.Background(), c, nil, os.Getenv, &stderr)
	done()
	assert.Equal(t, 1, c.calls)
	assert.Contains(t, stderr.String(), "the browser is not available: opening database ")
	assert.Contains(t, stderr.String(), "telling the app that the browser is not available: connection reset")
	assert.NotContains(t, stderr.String(), connectTestToken)
}

// The mounted tools work on the run's own browser, from the grant Start gave
// it: across a restart of the server, a page that crashed under a call and a
// closed Watchtower. No answer carries the run's token.
func TestMCPConnect_BrowserToolsReachTheRunsBrowser(t *testing.T) {
	database, desk := connectGrantFixture(t)
	path := workspaceDBPath(t)
	host := playbookHosts(t)["slack"][0]
	host = strings.TrimPrefix(host, "*.")
	url := "https://" + host + "/apps"
	out, err := runBrowserCmd(t, "connect-grant", "--service", "slack", "--db-path", path)
	require.NoError(t, err, out)
	desk.Answer(browserwire.CmdOpen, map[string]string{"url": url, "title": "Your apps"})
	desk.Answer(browserwire.CmdRead, map[string]any{"text": "o1 button Create", "total_chars": 16})

	run := newFakeConnectRun(t)
	args := []string{"--connect-browser", "--db-path", path}
	var texts []string
	tool := func(cs *mcpsdk.ClientSession, name string, args map[string]any) (string, bool) {
		text, isErr := callConnectTool(t, cs, name, args)
		texts = append(texts, text)
		return text, isErr
	}

	cs, stop := serveConnectMCP(t, args...)
	text, isErr := tool(cs, "browser_open", map[string]any{"url": url})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Your apps")
	text, isErr = tool(cs, "browser_open", map[string]any{"url": "https://example.com/"})
	assert.True(t, isErr)
	assert.True(t, strings.HasPrefix(text, "outside_grant: "), text)
	stop()

	cs, stop = serveConnectMCP(t, args...)
	text, isErr = tool(cs, "browser_read", map[string]any{})
	require.False(t, isErr, text)
	assert.Contains(t, text, "o1 button Create")
	var read struct {
		MaxChars int `json:"max_chars"`
	}
	desk.Args(browserwire.CmdRead, &read)
	assert.Equal(t, 8000, read.MaxChars)

	desk.On(browserwire.CmdRead, func(json.RawMessage) (any, *browserwire.Error) { return nil, wiretest.Drop })
	text, isErr = tool(cs, "browser_read", map[string]any{})
	assert.True(t, isErr)
	assert.True(t, strings.HasPrefix(text, "closed: "), text)

	desk.RefuseHello(&browserwire.Error{Code: browserwire.CodeUnknownKey, Message: "no such run"})
	text, isErr = tool(cs, "browser_read", map[string]any{})
	assert.True(t, isErr)
	assert.True(t, strings.HasPrefix(text, "unknown_key: "), text)
	stop() // the app admits one server of a run at a time

	browserDial = func(context.Context, string, browserwire.Hello) (*browserwire.Client, error) {
		return nil, &browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop}
	}
	cs, _ = serveConnectMCP(t, args...)
	text, isErr = tool(cs, "browser_read", map[string]any{})
	assert.True(t, isErr)
	assert.Equal(t, "no_desktop: "+browserwire.MsgNoDesktop, text)

	text, isErr = tool(cs, "browser_give_up", map[string]any{"host": host, "reason": "not a supported browser"})
	assert.False(t, isErr, text)
	assert.Equal(t, []string{connectwire.ToolBrowserGiveUp}, run.requests())

	for _, text := range texts {
		assert.NotContains(t, text, connectTestToken)
	}
	rows, err := database.ListBrowserAuditForConnect(context.Background(), 100)
	require.NoError(t, err)
	assert.Len(t, rows, 4, "open, the refused open, two reads; a call no Desktop accepted writes none")
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), connectTestToken)
}
