package cmd

import (
	"bytes"
	"context"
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
		name      string
		changed   []string
		workbench int64
		wantErr   string
	}{
		{"workbench only", []string{"browser", "workbench"}, 3, ""},
		{"db path allowed", []string{"browser", "workbench", "db-path"}, 3, ""},
		{"no workbench", []string{"browser"}, 0, "--browser needs --workbench"},
		{"negative workbench", []string{"browser", "workbench"}, -1, "--browser needs --workbench"},
		{"with chat", []string{"browser", "workbench", "chat"}, 3, "drop --chat"},
		{"with agent and surface", []string{"browser", "workbench", "agent", "surface"}, 3, "drop --agent, --surface"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkMCPBrowserFlags(tc.changed, tc.workbench)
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
func browserServerFixture(t *testing.T) (database *db.DB, wb, session int64, getenv func(string) string) {
	t.Helper()
	database = openMCPTestDB(t)
	t.Setenv("TMPDIR", t.TempDir())
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id) VALUES (?, 'claude', 't', '/tmp/acme', 'uuid')`, wb)
	require.NoError(t, err)
	session, err = res.LastInsertId()
	require.NoError(t, err)
	env := map[string]string{terminalSessionEnv: strconv.FormatInt(session, 10)}
	return database, wb, session, func(k string) string { return env[k] }
}

func TestBrowserMCPServeListsToolsAuditsAndCleansUp(t *testing.T) {
	database, wb, session, getenv := browserServerFixture(t)
	var stderr bytes.Buffer
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, wb, getenv, st, &stderr) }()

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

func TestBrowserMCPServeRefusesAMissingWorkbench(t *testing.T) {
	database, _, _, getenv := browserServerFixture(t)
	st, _ := mcpsdk.NewInMemoryTransports()
	err := serveMCPBrowser(context.Background(), database, 999, getenv, st, &bytes.Buffer{})
	assert.ErrorContains(t, err, "workbench 999")
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), fsutil.BrowserOutDirPrefix+"*"))
	assert.Empty(t, dirs, "no output dir for a refused start")
}

// Without a session the server still serves; browser_open refuses with the
// session text, and stderr says why. The requirements are the host's fake:
// no login shell, node or Chrome probe runs (fix round 1, item 2).
func TestBrowserMCPServeWithoutASessionStillServes(t *testing.T) {
	database, wb, _, _ := browserServerFixture(t)
	checks := 0
	prev := browserRequirements
	browserRequirements = func(context.Context) error { checks++; return nil }
	t.Cleanup(func() { browserRequirements = prev })
	var stderr bytes.Buffer
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	noEnv := func(string) string { return "" }
	go func() { done <- serveMCPBrowser(context.Background(), database, wb, noEnv, st, &stderr) }()

	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "browser_open",
		Arguments: map[string]any{"domains": []string{"example.com"}, "reason": "docs"}})
	require.NoError(t, err)
	assert.True(t, res.IsError, "browser_open refuses outside a terminal session")
	assert.Contains(t, textOf(res), "no terminal session")
	assert.Equal(t, 1, checks, "the requirements go through the host's seam")
	require.NoError(t, cs.Close())
	require.NoError(t, <-done)
	assert.Contains(t, stderr.String(), "no terminal session of workbench "+strconv.FormatInt(wb, 10))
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
	for _, extra := range [][]string{{"--chat"}, {"--surface", "main"}, {"--agent", "codex"}} {
		args := append([]string{"mcp", "--browser", "--workbench", "1", "--db-path", dbPath}, extra...)
		_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, args...)
		require.ErrorContains(t, err, "drop "+extra[0], extra)
		_, statErr := os.Stat(dbPath)
		assert.ErrorIs(t, statErr, os.ErrNotExist, "no database is opened")
		got, err := os.ReadFile(configPath)
		require.NoError(t, err)
		assert.Equal(t, configText, string(got), "the schema hook did not run")
	}
	_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--browser", "--db-path", dbPath)
	require.ErrorContains(t, err, "--browser needs --workbench")

	_, _, err = runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--browser", "--workbench", "1", "--workspace", "acme", "--db-path", dbPath)
	if err != nil {
		assert.NotContains(t, err.Error(), "drop", "the persistent workspace flag goes with --browser")
	}
}

// SIGINT/SIGTERM end the serve context (mcpBrowserShutdown), and the server
// is closed on the way out: its output dir goes (item 7). The fake hook
// stands in for the signal.
func TestBrowserMCPServeEndsOnShutdown(t *testing.T) {
	database, wb, _, getenv := browserServerFixture(t)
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
	go func() { done <- serveMCPBrowser(context.Background(), database, wb, getenv, st, &bytes.Buffer{}) }()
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

func TestBrowserMCPServeNonObjectArgumentsAreAnError(t *testing.T) {
	database, wb, _, getenv := browserServerFixture(t)
	st, ct := mcpsdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveMCPBrowser(context.Background(), database, wb, getenv, st, &bytes.Buffer{}) }()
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
