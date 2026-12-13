package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

func TestBrowserMCPFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changed []string
		wantErr string
	}{
		{"browser only", []string{"browser"}, ""},
		{"db path allowed", []string{"browser", "db-path"}, ""},
		// The workbench comes from the terminal session (fix round 2, item 1).
		{"workbench refused", []string{"browser", "workbench"}, "drop --workbench"},
		{"with chat", []string{"browser", "chat"}, "drop --chat"},
		{"with agent and surface", []string{"browser", "agent", "surface"}, "drop --agent, --surface"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkMCPBrowserFlags(tc.changed)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// browserServerFixture is a workbench with one terminal session named by
// the environment, and TMPDIR inside the test.
func browserServerFixture(t *testing.T) (database *db.DB, wb, session int64, getenv func(string) string, folder string) {
	t.Helper()
	database = openMCPTestDB(t)
	t.Setenv("TMPDIR", t.TempDir())
	folder = t.TempDir()
	wb, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id) VALUES (?, 'claude', 't', '/tmp/acme', 'uuid')`, wb)
	require.NoError(t, err)
	session, err = res.LastInsertId()
	require.NoError(t, err)
	env := map[string]string{terminalSessionEnv: strconv.FormatInt(session, 10)}
	return database, wb, session, func(k string) string { return env[k] }, folder
}

func TestBrowserMCPServeListsToolsAuditsAndCleansUp(t *testing.T) {
	database, _, session, getenv, cwd := browserServerFixture(t)
	var stderr bytes.Buffer
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, getenv, cwd, st, &stderr) }()

	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	list, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	var want []string
	for _, tool := range agentbrowser.ServerTools() {
		want = append(want, tool.Name)
	}
	assert.ElementsMatch(t, want, names)

	dirs, err := filepath.Glob(filepath.Join(os.TempDir(), fsutil.BrowserOutDirPrefix+"*"))
	require.NoError(t, err)
	require.Len(t, dirs, 1, "the server's output dir lives in TMPDIR while it serves")

	// No grant: browser_close answers without a browser and is audited
	// under the environment's terminal session.
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "browser_close", Arguments: map[string]any{}})
	require.NoError(t, err)
	require.NotNil(t, res)
	rows, err := database.BrowserAudit(context.Background(), session)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "browser_close", rows[0].Tool)

	require.NoError(t, cs.Close())
	require.NoError(t, <-done)

	_, err = os.Stat(dirs[0])
	assert.True(t, os.IsNotExist(err), "the output dir goes with the server")
	// The host closes the database only after the server exited: it is
	// still usable here.
	_, err = database.BrowserAudit(context.Background(), session)
	assert.NoError(t, err)
	assert.Empty(t, stderr.String())
}

// The server takes its workbench from the terminal session the environment
// names; a session with no workbench, a gone session or garbage is none
// (fix round 2, item 1).
func TestBrowserSessionDerivesTheWorkbench(t *testing.T) {
	database, wb, session, getenv, cwd := browserServerFixture(t)
	ctx := context.Background()
	gotSession, gotWB, err := browserSession(ctx, database, getenv, cwd)
	require.NoError(t, err)
	assert.Equal(t, session, gotSession)
	assert.Equal(t, wb, gotWB)

	res, err := database.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, claude_session_id) VALUES ('claude', 't', '/tmp/acme', 'uuid2')`)
	require.NoError(t, err)
	loose, err := res.LastInsertId()
	require.NoError(t, err)
	for _, v := range []string{"", "x", "-1", "999999", strconv.FormatInt(loose, 10)} {
		gotSession, gotWB, err := browserSession(ctx, database, func(string) string { return v }, cwd)
		require.NoError(t, err, v)
		assert.Zero(t, gotSession, v)
		assert.Zero(t, gotWB, v)
	}
}

// The session id is trusted only where the server runs inside one of its
// workbench's live folders or at their place (a linked worktree's main
// checkout): a nested claude in another workbench's checkout, a workspace
// switched after registration (the id names a row of a workbench elsewhere)
// or an unreadable cwd is no session (fix round 3, item 1).
func TestBrowserSessionBoundToTheServersFolder(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	database, wb, session, getenv, folder := browserServerFixture(t)
	ctx := context.Background()
	repo := gitBranchRepo(t)
	linked := gitWorktree(t, repo, "feature-a") // outside repo: only the place matches
	_, err := database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'repo')`, wb, repo)
	require.NoError(t, err)
	removed := t.TempDir()
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name, removed_at)
		VALUES (?, ?, 2, 'owner', 'gone', '2026-12-01T00:00:00Z')`, wb, removed)
	require.NoError(t, err)
	other := t.TempDir()
	_, err = database.CreateWorkbench("other", other)
	require.NoError(t, err)
	sub := filepath.Join(folder, "pkg")
	require.NoError(t, os.Mkdir(sub, 0o755))

	for _, tc := range []struct {
		name, cwd string
		trusted   bool
	}{
		{"the folder", folder, true},
		{"under the folder", sub, true},
		{"a second live folder", repo, true},
		{"a linked worktree of that folder", linked, true},
		{"a removed folder", removed, false},
		{"another workbench's checkout", other, false},
		{"anywhere else", t.TempDir(), false},
		{"unreadable cwd", "", false},
	} {
		gotSession, gotWB, err := browserSession(ctx, database, getenv, tc.cwd)
		require.NoError(t, err, tc.name)
		if tc.trusted {
			assert.Equal(t, session, gotSession, tc.name)
			assert.Equal(t, wb, gotWB, tc.name)
		} else {
			assert.Zero(t, gotSession, tc.name)
			assert.Zero(t, gotWB, tc.name)
		}
	}
}

// A session whose workbench is gone: the server still serves, every tool
// stays listed and refuses with the session text, browser_close included
// (fix round 2, item 1; fix round 3, item 4). The workbench row goes on one
// dedicated connection with foreign keys off: the pragma is per connection
// (fix round 3, item 6).
func TestBrowserMCPServeSessionOfAGoneWorkbenchRefuses(t *testing.T) {
	database, wb, _, getenv, cwd := browserServerFixture(t)
	ctx := context.Background()
	conn, err := database.Conn(ctx)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, wb)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	probes := 0
	prev := browserRequirements
	browserRequirements = func(context.Context) error { probes++; return nil }
	t.Cleanup(func() { browserRequirements = prev })
	var stderr bytes.Buffer
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(ctx, database, getenv, cwd, st, &stderr) }()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	list, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, list.Tools, len(agentbrowser.ServerTools()), "the tools stay listed")
	for _, tool := range list.Tools {
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: tool.Name,
			Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}})
		require.NoError(t, err, tool.Name)
		assert.True(t, res.IsError, tool.Name)
		assert.Contains(t, textOf(res), "no terminal session", tool.Name)
	}
	assert.Zero(t, probes, "no requirement probe without a session")
	require.NoError(t, cs.Close())
	require.NoError(t, <-done)
	assert.Contains(t, stderr.String(), "the browser will not open")
}

// Without a session the server still serves; browser_open refuses with the
// session text before any requirement probe, and stderr says why (fix
// round 1, item 2; fix round 3, item 4).
func TestBrowserMCPServeWithoutASessionStillServes(t *testing.T) {
	database, _, _, _, cwd := browserServerFixture(t)
	checks := 0
	prev := browserRequirements
	browserRequirements = func(context.Context) error { checks++; return nil }
	t.Cleanup(func() { browserRequirements = prev })
	var stderr bytes.Buffer
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	noEnv := func(string) string { return "" }
	go func() { done <- serveMCPBrowser(context.Background(), database, noEnv, cwd, st, &stderr) }()

	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "browser_open",
		Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}})
	require.NoError(t, err)
	assert.True(t, res.IsError, "browser_open refuses outside a terminal session")
	assert.Contains(t, textOf(res), "no terminal session")
	assert.Zero(t, checks, "no requirement probe without a session")
	require.NoError(t, cs.Close())
	require.NoError(t, <-done)
	assert.Contains(t, stderr.String(), "no live workbench session for this folder in "+terminalSessionEnv)
	assert.Contains(t, stderr.String(), "the browser will not open")
}

// A refused flag set is refused before the schema hook: no database is
// opened or created (item 3). The root's --workspace and --config are not
// mcp flags and pass.
func TestBrowserMCPFlagsRefusedBeforeTheDatabase(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "never.db")
	// A config with an old schema format: the schema hook would rewrite it
	// (and upgrade the database); a refusal before the hook leaves it.
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	const configText = "active_workspace: test\n"
	require.NoError(t, os.WriteFile(configPath, []byte(configText), 0o600))
	prevConfig := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = prevConfig })
	for _, extra := range [][]string{{"--chat"}, {"--surface", "main"}, {"--agent", "codex"}, {"--workbench", "1"}} {
		args := append([]string{"mcp", "--browser", "--db-path", dbPath}, extra...)
		_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, args...)
		require.ErrorContains(t, err, "drop "+extra[0], extra)
		_, statErr := os.Stat(dbPath)
		assert.ErrorIs(t, statErr, os.ErrNotExist, "no database is opened")
		got, err := os.ReadFile(configPath)
		require.NoError(t, err)
		assert.Equal(t, configText, string(got), "the schema hook did not run")
	}
	_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--browser", "--workspace", "acme", "--db-path", dbPath)
	if err != nil {
		assert.NotContains(t, err.Error(), "drop", "the persistent workspace flag goes with --browser")
	}
}

// SIGINT/SIGTERM end the serve context (mcpBrowserShutdown), and the server
// is closed on the way out: its output dir goes (item 7). The fake hook
// stands in for the signal.
func TestBrowserMCPServeEndsOnShutdown(t *testing.T) {
	database, _, _, getenv, cwd := browserServerFixture(t)
	var mu sync.Mutex
	var signal context.CancelFunc
	prev := mcpBrowserShutdown
	mcpBrowserShutdown = func(ctx context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(ctx)
		mu.Lock()
		signal = cancel
		mu.Unlock()
		return ctx, cancel
	}
	t.Cleanup(func() { mcpBrowserShutdown = prev })
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, getenv, cwd, st, &bytes.Buffer{}) }()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	_, err = cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	dirs, err := filepath.Glob(filepath.Join(os.TempDir(), fsutil.BrowserOutDirPrefix+"*"))
	require.NoError(t, err)
	require.Len(t, dirs, 1)

	mu.Lock()
	stop := signal
	mu.Unlock()
	if !assert.NotNil(t, stop, "the serve context goes through the shutdown hook") {
		_ = cs.Close()
		<-done
		return
	}
	stop()
	<-done
	_, err = os.Stat(dirs[0])
	assert.True(t, os.IsNotExist(err), "the server closed and its output dir went")
}

// A shutdown while a call is blocked in the browser still ends the serve:
// the SDK's Run waits for in-flight handlers whose ctx it detached, so each
// handler's ctx ends with the serve ctx, and the server closes (fix round 2,
// item 5). The requirements fake blocks until its ctx ends.
func TestBrowserMCPServeShutdownWithABlockedCall(t *testing.T) {
	database, _, _, getenv, cwd := browserServerFixture(t)
	entered := make(chan struct{})
	prevReq := browserRequirements
	browserRequirements = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { browserRequirements = prevReq })
	var signal context.CancelFunc
	signalSet := make(chan struct{})
	prev := mcpBrowserShutdown
	mcpBrowserShutdown = func(ctx context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(ctx)
		signal = cancel
		close(signalSet)
		return ctx, cancel
	}
	t.Cleanup(func() { mcpBrowserShutdown = prev })
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, getenv, cwd, st, &bytes.Buffer{}) }()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	go func() {
		_, _ = cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "browser_open",
			Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}})
	}()
	<-entered
	dirs, err := filepath.Glob(filepath.Join(os.TempDir(), fsutil.BrowserOutDirPrefix+"*"))
	require.NoError(t, err)
	require.Len(t, dirs, 1)

	<-signalSet
	signal()
	<-done
	_, err = os.Stat(dirs[0])
	assert.True(t, os.IsNotExist(err), "the server closed and its output dir went")
}

// The client leaving while a call is blocked in the browser ends the
// serve too: the transport's read error ends the calls' ctx, the blocked
// handler returns, Run returns and the server closes (fix round 3, item 5).
func TestBrowserMCPServeClientGoneWithABlockedCall(t *testing.T) {
	database, _, _, getenv, cwd := browserServerFixture(t)
	entered := make(chan struct{})
	prevReq := browserRequirements
	browserRequirements = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { browserRequirements = prevReq })
	// Pipes, as stdio: the client's end closing is the server's EOF.
	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	st := &mcpsdk.IOTransport{Reader: toServer, Writer: fromServer}
	ct := &mcpsdk.IOTransport{Reader: toClient, Writer: fromClient}
	t.Cleanup(func() { _ = toClient.Close(); _ = fromServer.Close() })
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, getenv, cwd, st, &bytes.Buffer{}) }()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	callCtx, cancelCall := context.WithCancel(context.Background())
	t.Cleanup(cancelCall)
	go func() {
		_, _ = cs.CallTool(callCtx, &mcpsdk.CallToolParams{Name: "browser_open",
			Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}})
	}()
	<-entered
	dirs, err := filepath.Glob(filepath.Join(os.TempDir(), fsutil.BrowserOutDirPrefix+"*"))
	require.NoError(t, err)
	require.Len(t, dirs, 1)

	require.NoError(t, fromClient.Close()) // the client is gone: EOF
	<-done
	_, err = os.Stat(dirs[0])
	assert.True(t, os.IsNotExist(err), "the server closed and its output dir went")
}

func TestBrowserMCPServeNonObjectArgumentsAreAnError(t *testing.T) {
	database, _, _, getenv, cwd := browserServerFixture(t)
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, getenv, cwd, st, &bytes.Buffer{}) }()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "browser_close", Arguments: []string{"x"}})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.True(t, strings.Contains(textOf(res), "object"), textOf(res))
	require.NoError(t, cs.Close())
	require.NoError(t, <-done)
}

func textOf(res *mcpsdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
