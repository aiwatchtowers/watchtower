package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// browserClaude is a claude CLI fake keeping local-scope servers per folder
// (a linked worktree's under its main checkout, like the real CLI) and
// writing them to $CLAUDE_CONFIG_DIR/.claude.json, as the real CLI does.
type browserClaude struct {
	mu      sync.Mutex
	servers map[string]map[string][]string
	missing bool
	config  string
	failAdd string // a folder whose add fails
}

// save writes projects[folder].mcpServers[name] = {command, args}.
func (f *browserClaude) save() error {
	projects := map[string]any{}
	for dir, in := range f.servers {
		servers := map[string]any{}
		for name, add := range in {
			entry := map[string]any{"type": "stdio"}
			if sep := slices.Index(add, "--"); sep >= 0 && sep+1 < len(add) {
				entry["command"], entry["args"] = add[sep+1], add[sep+2:]
			}
			servers[name] = entry
		}
		projects[dir] = map[string]any{"mcpServers": servers}
	}
	b, err := json.Marshal(map[string]any{"projects": projects})
	if err != nil {
		return err
	}
	return os.WriteFile(f.config, b, 0o600)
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
	if main, linked := devpack.MainCheckout(dir); linked && filepath.IsAbs(os.Getenv("CLAUDE_CONFIG_DIR")) {
		dir = main
	}
	in := f.servers[dir]
	switch args[1] {
	case "get":
		if _, ok := in[args[2]]; ok {
			return nil, nil
		}
		return nil, devpack.ErrCommandExit
	case "add":
		if dir == f.failAdd {
			return []byte("disk full"), devpack.ErrCommandExit
		}
		if in == nil {
			in = map[string][]string{}
			f.servers[dir] = in
		}
		if _, ok := in[args[4]]; ok {
			return []byte("already exists"), devpack.ErrCommandExit
		}
		in[args[4]] = args
		return nil, f.save()
	case "remove":
		server := args[len(args)-1]
		if _, ok := in[server]; !ok {
			return nil, devpack.ErrCommandExit
		}
		delete(in, server)
		return nil, f.save()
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
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	f = &browserClaude{servers: map[string]map[string][]string{}, config: filepath.Join(claudeDir, ".claude.json")}
	require.NoError(t, f.save())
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
	cfgPath := flagConfig
	err := rootCmd.Execute()
	resetSetFlags(append(browserCmd.Commands(), rootCmd)...)
	flagConfig = cfgPath
	flagBrowserWorkbench, flagBrowserSession = 0, 0
	return out.String(), err
}

// browserSaved is the command line a browser registration saved for
// workbench id in the fixture's config and workspace "test".
func browserSaved(id string) []string {
	return []string{"mcp", "add", "--scope", "local", devpack.BrowserMCPServerName, "--",
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--workbench", id, "--workspace", "test", "--config", flagConfig}
}

func TestBrowserEnableRegistersOnceAndDisableRemovesOnlyIt(t *testing.T) {
	_, wb, folder, f := browserCLIFixture(t)
	f.servers[folder] = map[string][]string{devpack.WorkbenchMCPServerName: {"mcp"}}
	require.NoError(t, f.save())
	id := strconv.FormatInt(wb, 10)

	out, err := runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, folder)
	out, err = runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Equal(t, browserSaved(id), f.servers[folder][devpack.BrowserMCPServerName])
	assert.Len(t, f.servers[folder], 2, "enable twice keeps one browser entry beside the workbench one")

	out, err = runBrowserCmd(t, "status", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, folder+": registered")

	out, err = runBrowserCmd(t, "disable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, "removed "+devpack.BrowserMCPServerName+" from "+folder)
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
	assert.ErrorContains(t, err, "from a plain Terminal")
	assert.NotContains(t, err.Error(), "Watchtower Desktop", "the Desktop has no browser switch")
	assert.Empty(t, f.servers[folder], "nothing registered")
}

// One main checkout holds one browser registration: a second workbench in
// another worktree of the same repo is refused, naming the bound one; its disable leaves the
// entry and its status names the other workbench (fix round 1, item 5).
func TestBrowserSecondWorkbenchOnTheSameMainCheckout(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	folder := gitBranchRepo(t)
	wb, err := database.CreateWorkbench("acme main", folder)
	require.NoError(t, err)
	other, err := database.CreateWorkbench("acme feature", gitWorktree(t, folder, "feature-b"))
	require.NoError(t, err)
	id, otherID := strconv.FormatInt(wb, 10), strconv.FormatInt(other, 10)
	out, err := runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)

	out, err = runBrowserCmd(t, "enable", "--workbench", otherID)
	require.Error(t, err, out)
	assert.ErrorContains(t, err, "serves workbench "+id)
	assert.ErrorContains(t, err, "watchtower browser disable --workbench "+id)
	assert.Equal(t, browserSaved(id), f.servers[folder][devpack.BrowserMCPServerName], "the first binding stays")

	out, err = runBrowserCmd(t, "status", "--workbench", otherID)
	require.NoError(t, err, out)
	assert.Contains(t, out, folder+": registered for workbench "+id)
	assert.Contains(t, out, "not this one")

	out, err = runBrowserCmd(t, "disable", "--workbench", otherID)
	require.NoError(t, err, out)
	assert.Contains(t, out, "serves workbench "+id+", left alone")
	assert.Equal(t, browserSaved(id), f.servers[folder][devpack.BrowserMCPServerName], "another workbench's disable removes nothing")
}

// A folder that fails does not stop the others; the error names it, and the
// "all set" lines are not printed (item 8).
func TestBrowserEnablePartialFailure(t *testing.T) {
	database, wb, folder, f := browserCLIFixture(t)
	second, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'second')`, wb, second)
	require.NoError(t, err)
	f.failAdd = folder
	browserRequirements = func(context.Context) error { return errors.New("need Google Chrome: not installed") }

	out, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	require.Error(t, err)
	assert.ErrorContains(t, err, folder+":")
	assert.NotContains(t, err.Error(), second)
	assert.Contains(t, out, "registered "+devpack.BrowserMCPServerName+" in "+second)
	assert.Contains(t, f.servers[second], devpack.BrowserMCPServerName)
	assert.NotContains(t, out, "New agent sessions")
	assert.NotContains(t, out, "need Google Chrome", "no requirements lines after a failure")
}

// Two worktrees of one repo share one registration at the main checkout;
// disable says where it removed it (items 9, 12). With a relative
// CLAUDE_CONFIG_DIR the CLI keys each folder by itself, so both are
// registered (devpack's place resolver, not a bare main-checkout lookup).
func TestBrowserWorktreesShareTheMainCheckoutPlace(t *testing.T) {
	database, wb, _, f := browserCLIFixture(t)
	repo := gitBranchRepo(t)
	linked := gitWorktree(t, repo, "feature-a")
	_, err := database.Exec(`UPDATE workbench_folders SET folder_path = ? WHERE workbench_id = ?`, linked, wb)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'main')`, wb, repo)
	require.NoError(t, err)
	id := strconv.FormatInt(wb, 10)

	out, err := runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Equal(t, 1, strings.Count(out, "registered "), out)
	assert.Contains(t, f.servers[repo], devpack.BrowserMCPServerName)
	assert.NotContains(t, f.servers, linked)

	out, err = runBrowserCmd(t, "disable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Equal(t, "removed "+devpack.BrowserMCPServerName+" from "+repo+"\n", out)

	t.Setenv("CLAUDE_CONFIG_DIR", "relative-claude")
	out, err = runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, f.servers[repo], devpack.BrowserMCPServerName)
	assert.Contains(t, f.servers[linked], devpack.BrowserMCPServerName, "a relative config dir keeps each folder its own place")
}

// The uninstall path (folder remove, workbench delete) takes the folder's
// browser registration with it: only this workbench's, and a shared entry
// another live folder of the workbench still needs stays (fix round 1,
// item 6; PROJ-02).
func TestPROJ02_UninstallRemovesOnlyItsOwnBrowserEntry(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	ctx := context.Background()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	repo := gitBranchRepo(t)
	linked := gitWorktree(t, repo, "feature-c")
	other := gitWorktree(t, repo, "feature-d")
	wb, err := database.CreateWorkbench("acme main", repo)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'linked')`, wb, linked)
	require.NoError(t, err)
	otherWB, err := database.CreateWorkbench("acme other", other)
	require.NoError(t, err)
	id := strconv.FormatInt(wb, 10)
	out, err := runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	hook := "/tmp/acme bin/watchtower workbench brief --workbench " + id
	for _, dir := range []string{repo, linked} {
		_, err = devpack.InstallSessionStartHook(dir, hook, wb)
		require.NoError(t, err)
	}

	// Another workbench's uninstall in the same main checkout leaves ours.
	require.NoError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: otherWB, FolderPath: other}))
	assert.Equal(t, browserSaved(id), f.servers[repo][devpack.BrowserMCPServerName])

	// Removing one folder while the other still has the workbench keeps it.
	_, err = database.Exec(`UPDATE workbench_folders SET removed_at = CURRENT_TIMESTAMP WHERE folder_path = ?`, linked)
	require.NoError(t, err)
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: linked}))
	assert.Equal(t, browserSaved(id), f.servers[repo][devpack.BrowserMCPServerName], "the main folder still needs it")

	// The last folder takes it.
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: repo}))
	assert.NotContains(t, f.servers[repo], devpack.BrowserMCPServerName)
}

// assertNoBrowserError: the fake has no workbench MCP entry, so the
// workbench part may report its removal; the browser part says nothing.
func assertNoBrowserError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		assert.NotContains(t, err.Error(), "browser", err.Error())
	}
}
