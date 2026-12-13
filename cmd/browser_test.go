package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

// browserClaude is a claude CLI fake keeping local-scope servers per folder.
type browserClaude struct {
	mu      sync.Mutex
	servers map[string]map[string][]string
	missing bool
}

func (f *browserClaude) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return nil, fmt.Errorf("exec: %q: %w", name, exec.ErrNotFound)
	}
	if len(args) >= 2 && args[0] == "--setting-sources" {
		args = args[2:]
	}
	if name != "claude" || len(args) < 3 || args[0] != "mcp" {
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
	in := f.servers[dir]
	switch args[1] {
	case "get":
		if _, ok := in[args[2]]; ok {
			return nil, nil
		}
		return nil, devpack.ErrCommandExit
	case "add":
		if in == nil {
			in = map[string][]string{}
			f.servers[dir] = in
		}
		if _, ok := in[args[4]]; ok {
			return []byte("already exists"), devpack.ErrCommandExit
		}
		in[args[4]] = args
		return nil, nil
	case "remove":
		server := args[len(args)-1]
		if _, ok := in[server]; !ok {
			return nil, devpack.ErrCommandExit
		}
		delete(in, server)
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected %v", args)
}

// browserCLIFixture is a workbench with one folder, the claude fake and
// fixed requirements.
func browserCLIFixture(t *testing.T) (database *db.DB, wb int64, folder string, f *browserClaude) {
	t.Helper()
	database = writeActionsConfig(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err = database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	f = &browserClaude{servers: map[string]map[string][]string{}}
	prevRun, prevExe, prevReq := workbenchCommandRunner, workbenchExecutable, browserRequirements
	workbenchCommandRunner = f.run
	workbenchExecutable = func() (string, error) { return "/tmp/acme bin/watchtower", nil }
	browserRequirements = func(context.Context) error { return nil }
	t.Cleanup(func() { workbenchCommandRunner, workbenchExecutable, browserRequirements = prevRun, prevExe, prevReq })
	return database, wb, folder, f
}

func runBrowserCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Cleanup(func() {
		flagBrowserWorkbench, flagBrowserSession = 0, 0
		rootCmd.SetArgs(nil)
	})
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(append([]string{"browser"}, args...))
	err := rootCmd.Execute()
	flagBrowserWorkbench, flagBrowserSession = 0, 0
	return out.String(), err
}

func TestBrowserEnableRegistersOnceAndDisableRemovesOnlyIt(t *testing.T) {
	_, wb, folder, f := browserCLIFixture(t)
	f.servers[folder] = map[string][]string{devpack.WorkbenchMCPServerName: {"mcp"}}
	id := strconv.FormatInt(wb, 10)

	out, err := runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, folder)
	out, err = runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Equal(t, []string{"mcp", "add", "--scope", "local", devpack.BrowserMCPServerName, "--",
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--workbench", id}, f.servers[folder][devpack.BrowserMCPServerName])
	assert.Len(t, f.servers[folder], 2, "enable twice keeps one browser entry beside the workbench one")

	out, err = runBrowserCmd(t, "status", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, folder+": registered")

	out, err = runBrowserCmd(t, "disable", "--workbench", id)
	require.NoError(t, err, out)
	assert.NotContains(t, f.servers[folder], devpack.BrowserMCPServerName)
	assert.Contains(t, f.servers[folder], devpack.WorkbenchMCPServerName)

	out, err = runBrowserCmd(t, "disable", "--workbench", id)
	require.NoError(t, err, "disable when absent is no error")
	assert.Contains(t, out, "not registered")
}

func TestBrowserEnableEveryLiveFolderOnce(t *testing.T) {
	database, wb, folder, f := browserCLIFixture(t)
	second, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'second')`, wb, second)
	require.NoError(t, err)

	out, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	require.NoError(t, err, out)
	assert.Contains(t, f.servers[folder], devpack.BrowserMCPServerName)
	assert.Contains(t, f.servers[second], devpack.BrowserMCPServerName)
	assert.Equal(t, 1, strings.Count(out, folder+"\n"), out)
}

func TestBrowserEnableClaudeMissingFails(t *testing.T) {
	_, wb, _, f := browserCLIFixture(t)
	f.missing = true
	out, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	require.Error(t, err)
	assert.ErrorIs(t, err, devpack.ErrClaudeNotFound)
	assert.Contains(t, err.Error()+out, "claude mcp add")
}

func TestBrowserUnknownWorkbenchIsRefused(t *testing.T) {
	browserCLIFixture(t)
	_, err := runBrowserCmd(t, "enable", "--workbench", "999")
	assert.ErrorContains(t, err, "workbench 999")
	_, err = runBrowserCmd(t, "enable")
	assert.ErrorContains(t, err, "--workbench")
}

func TestBrowserStatusNamesMissingRequirements(t *testing.T) {
	_, wb, folder, _ := browserCLIFixture(t)
	browserRequirements = func(context.Context) error {
		return errors.Join(errors.New("need Node.js 20 or newer: node not found on PATH"),
			errors.New("need Google Chrome: not installed"))
	}
	out, err := runBrowserCmd(t, "status", "--workbench", strconv.FormatInt(wb, 10))
	require.NoError(t, err, "status reports, it does not fail")
	assert.Contains(t, out, folder+": not registered")
	assert.Contains(t, out, "need Node.js 20 or newer")
	assert.Contains(t, out, "need Google Chrome")
}

func TestBrowserLogPrintsAuditRowsOnly(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 42, AskID: 7001, Tool: "browser_read",
		Host: "docs.example.com", BytesOut: 1234, OK: true, CreatedAt: at}))
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 42, AskID: 7001, Tool: "browser_navigate",
		Host: "example.com", BytesOut: 0, OK: false, CreatedAt: at.Add(time.Second)}))
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 43, Tool: "browser_open", Host: "acme.example.com", OK: true, CreatedAt: at}))

	out, err := runBrowserCmd(t, "log", "--session", "42")
	require.NoError(t, err, out)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 2, out)
	assert.Equal(t, []string{"2026-12-12", "10:00:00", "browser_read", "docs.example.com", "1234", "ok"}, strings.Fields(lines[0]))
	assert.Equal(t, []string{"2026-12-12", "10:00:01", "browser_navigate", "example.com", "0", "failed"}, strings.Fields(lines[1]))
	assert.NotContains(t, out, "7001", "the ask id is not printed")
	assert.NotContains(t, out, "acme.example.com", "another session's rows are not printed")
}

func TestBrowserLogUnknownSession(t *testing.T) {
	browserCLIFixture(t)
	out, err := runBrowserCmd(t, "log", "--session", "77")
	require.NoError(t, err)
	assert.Equal(t, "no browser calls recorded for session 77\n", out)
	_, err = runBrowserCmd(t, "log")
	assert.ErrorContains(t, err, "--session")
}

func TestBrowserEnableRefusedUnderAnAgent(t *testing.T) {
	_, wb, folder, f := browserCLIFixture(t)
	t.Setenv("CLAUDECODE", "1")
	_, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	assert.ErrorContains(t, err, "refusing to enable the agent browser under an AI agent")
	assert.Empty(t, f.servers[folder], "nothing registered")
}
