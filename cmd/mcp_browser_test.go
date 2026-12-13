package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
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

func TestBrowserMCPServeWithoutASessionStillServes(t *testing.T) {
	database, wb, _, _ := browserServerFixture(t)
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
	require.NoError(t, cs.Close())
	require.NoError(t, <-done)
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
