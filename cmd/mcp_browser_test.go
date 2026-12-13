package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
// browserStdio is the server's stdin and stdout as pipes, and the client's
// ends of them: closing the client is the server's EOF.
type browserStdio struct {
	in        *io.PipeReader // the server's stdin
	clientOut *io.PipeWriter // the client writes it
	clientIn  *io.PipeReader // the client reads the server's stdout
	out       *io.PipeWriter // the server's stdout
}

func newBrowserStdio(t *testing.T) *browserStdio {
	t.Helper()
	p := &browserStdio{}
	p.in, p.clientOut = io.Pipe()
	p.clientIn, p.out = io.Pipe()
	t.Cleanup(func() { _ = p.clientOut.Close(); _ = p.clientIn.Close() })
	return p
}

func (p *browserStdio) client() mcpsdk.Transport {
	return &mcpsdk.IOTransport{Reader: p.clientIn, Writer: p.clientOut}
}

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
	p := newBrowserStdio(t)
	ct := p.client()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, getenv, cwd, p.in, p.out, &stderr) }()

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

// The home folder stands in only for a workbench with no folder rows at
// all; folder rows that are all removed leave no session (fix round 4,
// item 4). Paths compare exactly once symlinks are resolved: another case
// than the folder row is no session, even where the volume would find the
// folder (fix round 4, item 5).
func TestBrowserSessionFolderRowsAndCase(t *testing.T) {
	database, wb, session, getenv, folder := browserServerFixture(t)
	ctx := context.Background()
	trusted := func(cwd string) bool {
		t.Helper()
		got, _, err := browserSession(ctx, database, getenv, cwd)
		require.NoError(t, err)
		return got == session
	}

	_, err := database.Exec(`UPDATE workbench_folders SET removed_at = '2026-12-01T00:00:00Z' WHERE workbench_id = ?`, wb)
	require.NoError(t, err)
	assert.False(t, trusted(folder), "every folder row removed: the home folder is no fallback")

	_, err = database.Exec(`DELETE FROM workbench_folders WHERE workbench_id = ?`, wb)
	require.NoError(t, err)
	assert.True(t, trusted(folder), "no folder rows at all: the home folder stands in")

	repo := filepath.Join(t.TempDir(), "AcmeRepo")
	require.NoError(t, os.Mkdir(repo, 0o755))
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 0, 'owner', 'repo')`, wb, repo)
	require.NoError(t, err)
	assert.True(t, trusted(repo))
	assert.False(t, trusted(filepath.Join(filepath.Dir(repo), "acmerepo")), "another case is no match")
	assert.False(t, trusted(filepath.Join(filepath.Dir(repo), "ACMEREPO", "pkg")), "another case is no match")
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
	// Back on before the connection returns to the pool, on a failure too
	// (Cleanup); the body does it at once, the pool may have one connection.
	t.Cleanup(func() {
		_, _ = conn.ExecContext(context.Background(), `PRAGMA foreign_keys = ON`)
		_ = conn.Close()
	})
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
	p := newBrowserStdio(t)
	ct := p.client()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(ctx, database, getenv, cwd, p.in, p.out, &stderr) }()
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
	p := newBrowserStdio(t)
	ct := p.client()
	done := make(chan error, 1)
	noEnv := func(string) string { return "" }
	go func() { done <- serveMCPBrowser(context.Background(), database, noEnv, cwd, p.in, p.out, &stderr) }()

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
	p := newBrowserStdio(t)
	ct := p.client()
	done := make(chan error, 1)
	go func() {
		done <- serveMCPBrowser(context.Background(), database, getenv, cwd, p.in, p.out, &bytes.Buffer{})
	}()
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
	p := newBrowserStdio(t)
	ct := p.client()
	done := make(chan error, 1)
	go func() {
		done <- serveMCPBrowser(context.Background(), database, getenv, cwd, p.in, p.out, &bytes.Buffer{})
	}()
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
// serve too: stdin's EOF (seen by the reader under the SDK's connection)
// ends the calls' ctx, the blocked handler returns, Run returns and the
// server closes (fix round 3, item 5; fix round 4, item 2).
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
	p := newBrowserStdio(t)
	done := make(chan error, 1)
	go func() {
		done <- serveMCPBrowser(context.Background(), database, getenv, cwd, p.in, p.out, &bytes.Buffer{})
	}()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), p.client(), nil)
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

	require.NoError(t, p.clientOut.Close()) // the client is gone: EOF
	<-done
	_, err = os.Stat(dirs[0])
	assert.True(t, os.IsNotExist(err), "the server closed and its output dir went")
}

// Bad input on stdin with a call blocked: the SDK's read loop stops on it,
// and the blocked call ends too, so the server closes (fix round 5, item
// 1). Without that the SDK waits for the call for ever.
func TestBrowserMCPServeBadInputWithABlockedCall(t *testing.T) {
	for name, garbage := range map[string]string{
		"not JSON":      "this is not json\n",
		"not a message": "{\"x\":1}\n",
		"a batch":       "[{\"jsonrpc\":\"2.0\",\"method\":\"ping\",\"id\":99}]\n",
	} {
		t.Run(name, func(t *testing.T) {
			database, _, _, getenv, cwd := browserServerFixture(t)
			entered := make(chan struct{})
			prevReq := browserRequirements
			browserRequirements = func(ctx context.Context) error {
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			}
			t.Cleanup(func() { browserRequirements = prevReq })
			p := newBrowserStdio(t)
			done := make(chan error, 1)
			go func() {
				done <- serveMCPBrowser(context.Background(), database, getenv, cwd, p.in, p.out, &bytes.Buffer{})
			}()
			cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), p.client(), nil)
			require.NoError(t, err)
			callCtx, cancelCall := context.WithCancel(context.Background())
			t.Cleanup(cancelCall)
			go func() {
				_, _ = cs.CallTool(callCtx, &mcpsdk.CallToolParams{Name: "browser_open",
					Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}})
			}()
			<-entered
			_, err = p.clientOut.Write([]byte(garbage))
			require.NoError(t, err)
			<-done
		})
	}
}

// The reader hands the SDK each valid message on its own line, so two
// messages run together still read as two; bad input ends the calls once
// and every later read repeats the error.
func TestReadEndReaderFrames(t *testing.T) {
	ended := 0
	in := io.NopCloser(strings.NewReader(
		`{"jsonrpc":"2.0","method":"ping","id":1}{"jsonrpc":"2.0","method":"ping","id":2}` + " oops"))
	r := newReadEndReader(in, func() { ended++ })
	var got bytes.Buffer
	_, err := io.Copy(&got, r)
	require.Error(t, err)
	assert.Equal(t, `{"jsonrpc":"2.0","method":"ping","id":1}`+"\n"+`{"jsonrpc":"2.0","method":"ping","id":2}`+"\n", got.String())
	assert.Equal(t, 1, ended)
	_, err2 := r.Read(make([]byte, 8))
	assert.Equal(t, err, err2)
	assert.Equal(t, 1, ended)

	r = newReadEndReader(io.NopCloser(strings.NewReader("")), func() { ended++ })
	_, err = r.Read(make([]byte, 8))
	assert.ErrorIs(t, err, io.EOF)
	assert.Equal(t, 2, ended)
}

// blockingChild is a fake browser child: every call blocks until its ctx
// ends; Stop is recorded.
type blockingChild struct {
	entered chan struct{}
	once    sync.Once
	stopped atomic.Bool
}

func (c *blockingChild) Call(ctx context.Context, _ string, _ map[string]any) (*mcpsdk.CallToolResult, error) {
	c.once.Do(func() { close(c.entered) })
	<-ctx.Done()
	return nil, ctx.Err()
}
func (c *blockingChild) ExportState(context.Context) ([]byte, error) { return []byte(`{}`), nil }
func (c *blockingChild) Stop()                                       { c.stopped.Store(true) }

// The client gone in both directions (stdout's reader closed, then stdin
// at EOF) while a call is blocked in a running browser: the server ignores
// SIGPIPE, so a write to the closed stdout is an error rather than the
// process's death, and it still closes: the grant ends and the child is
// stopped (fix round 4, item 3).
func TestBrowserMCPServeClientGoneBothWaysEndsTheGrant(t *testing.T) {
	database, _, _, getenv, cwd := browserServerFixture(t)
	ctx := context.Background()
	ignored := 0
	prevSig := mcpBrowserIgnoreSIGPIPE
	mcpBrowserIgnoreSIGPIPE = func() { ignored++ }
	prevReq, prevLaunch := browserRequirements, browserLaunch
	child := &blockingChild{entered: make(chan struct{})}
	browserRequirements = func(context.Context) error { return nil }
	browserLaunch = func(context.Context, agentbrowser.Options) (agentbrowser.Child, error) { return child, nil }
	t.Cleanup(func() { mcpBrowserIgnoreSIGPIPE, browserRequirements, browserLaunch = prevSig, prevReq, prevLaunch })

	p := newBrowserStdio(t)
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(ctx, database, getenv, cwd, p.in, p.out, &bytes.Buffer{}) }()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, p.client(), nil)
	require.NoError(t, err)
	open := &mcpsdk.CallToolParams{Name: "browser_open", Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}}
	res, err := cs.CallTool(ctx, open)
	require.NoError(t, err)
	require.False(t, res.IsError, textOf(res))
	var ask int64
	require.NoError(t, database.QueryRow(`SELECT MAX(id) FROM owner_asks`).Scan(&ask))
	_, err = database.Exec(`UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = ? WHERE id = ?`,
		`{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":""}]}`, "2026-12-12T00:00:00Z", ask)
	require.NoError(t, err)
	res, err = cs.CallTool(ctx, open)
	require.NoError(t, err)
	require.Contains(t, textOf(res), "browser open on", textOf(res))

	callCtx, cancelCall := context.WithCancel(ctx)
	t.Cleanup(cancelCall)
	go func() {
		_, _ = cs.CallTool(callCtx, &mcpsdk.CallToolParams{Name: "browser_read", Arguments: map[string]any{}})
	}()
	<-child.entered

	require.NoError(t, p.clientIn.Close())  // the server's stdout has no reader
	require.NoError(t, p.clientOut.Close()) // and its stdin is at EOF
	<-done
	assert.Equal(t, 1, ignored, "the server ignores SIGPIPE before it serves")
	assert.True(t, child.stopped.Load(), "the child was stopped")
	var ended sql.NullString
	require.NoError(t, database.QueryRow(`SELECT ended_at FROM browser_grants WHERE ask_id = ?`, ask).Scan(&ended))
	assert.True(t, ended.Valid, "the grant ended")
}

func TestBrowserMCPServeNonObjectArgumentsAreAnError(t *testing.T) {
	database, _, _, getenv, cwd := browserServerFixture(t)
	p := newBrowserStdio(t)
	ct := p.client()
	done := make(chan error, 1)
	go func() {
		done <- serveMCPBrowser(context.Background(), database, getenv, cwd, p.in, p.out, &bytes.Buffer{})
	}()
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
