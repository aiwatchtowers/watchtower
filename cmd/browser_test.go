package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

// browserClaude is a claude CLI fake keeping local-scope servers per folder
// (a linked worktree's under its main checkout, like the real CLI).
type browserClaude struct {
	mu        sync.Mutex
	servers   map[string]map[string][]string
	missing   bool
	getBroken bool   // `mcp get` of an absent server fails with other text
	failAdd   string // a folder whose add fails
	runs      int
}

func (f *browserClaude) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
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
		if f.getBroken {
			return []byte("Error: config file is not valid JSON"), devpack.ErrCommandExit
		}
		return []byte(`No MCP server named "` + args[2] + `".`), devpack.ErrCommandExit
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
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	f = &browserClaude{servers: map[string]map[string][]string{}}
	prevRun, prevExe, prevReq := workbenchCommandRunner, workbenchExecutable, browserRequirements
	workbenchCommandRunner = f.run
	workbenchExecutable = func() (string, error) { return "/tmp/acme bin/watchtower", nil }
	browserRequirements = func(context.Context) error { return nil }
	t.Cleanup(func() { workbenchCommandRunner, workbenchExecutable, browserRequirements = prevRun, prevExe, prevReq })
	return database, wb, folder, f
}

// resetBrowserFlags puts the flags browser commands share back to their
// defaults (each command registers its own copy of the same variable).
func resetBrowserFlags() {
	flagBrowserWorkbench, flagBrowserSession, flagBrowserChat = 0, 0, 0
	flagBrowserChats, flagBrowserJSON = false, false
	flagBrowserMode, flagBrowserFind, flagBrowserOffset, flagBrowserMaxChars = agentbrowser.ReadModes[0], "", 0, agentbrowser.DefaultMaxChars
}

func runBrowserCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Cleanup(func() {
		resetBrowserFlags()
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
	resetBrowserFlags()
	return out.String(), err
}

// browserSaved is the command line a browser registration saves in the
// fixture: no workbench (the session names it), no workspace (the fixture's
// is the config file's active one) and the config file, which is not the
// built-in default (fix round 2, items 1 and 4).
func browserSaved() []string {
	return []string{"mcp", "add", "--scope", "local", devpack.BrowserMCPServerName, "--",
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--config", flagConfig}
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
	assert.Equal(t, browserSaved(), f.servers[folder][devpack.BrowserMCPServerName])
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

// A failed `mcp get` that is not the CLI's not-found answer is no
// "not registered": status says unknown with the error and fails, disable
// and the uninstall path fail (fix round 3, item 3).
func TestBrowserUnreadableRegistrationIsAnError(t *testing.T) {
	database, wb, folder, f := browserCLIFixture(t)
	f.getBroken = true
	id := strconv.FormatInt(wb, 10)
	out, err := runBrowserCmd(t, "status", "--workbench", id)
	require.Error(t, err)
	assert.Contains(t, out, folder+": unknown")
	assert.NotContains(t, out, "not registered")
	_, err = runBrowserCmd(t, "disable", "--workbench", id)
	require.ErrorContains(t, err, "not valid JSON")
	w, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	require.ErrorContains(t, removeWorkbenchBrowser(context.Background(), cfg, w, false), "not valid JSON")
}

func TestBrowserLogPrintsAuditRowsOnly(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 42, AskID: 7001, Tool: "browser_read",
		Host: "docs.example.com", BytesOut: 1234, OK: new(true), CreatedAt: at}))
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 42, AskID: 7001, Tool: "browser_navigate",
		Host: "example.com", BytesOut: 0, OK: new(false), CreatedAt: at.Add(time.Second)}))
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 43, Tool: "browser_open", Host: "acme.example.com", OK: new(true), CreatedAt: at}))
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{SessionID: 42, AskID: 7001, Tool: "read", CreatedAt: at.Add(2 * time.Second)}))

	out, err := runBrowserCmd(t, "log", "--session", "42")
	require.NoError(t, err, out)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 3, out)
	assert.Equal(t, []string{"2026-12-12", "10:00:00", "browser_read", "docs.example.com", "1234", "ok"}, strings.Fields(lines[0]))
	assert.Equal(t, []string{"2026-12-12", "10:00:01", "browser_navigate", "example.com", "0", "failed"}, strings.Fields(lines[1]))
	assert.Equal(t, []string{"2026-12-12", "10:00:02", "read", "-", "0", "unfinished"}, strings.Fields(lines[2]))
	assert.NotContains(t, out, "7001", "the ask id is not printed")
	assert.NotContains(t, out, "acme.example.com", "another session's rows are not printed")
}

// A call whose CLI died before it finished (ok NULL) prints as unfinished,
// not as failed.
func TestBrowserLogPrintsUnfinished(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	require.NoError(t, database.InsertBrowserAudit(context.Background(), db.BrowserAuditRow{SessionID: 42, Tool: "open",
		Host: "example.com", CreatedAt: at}))
	out, err := runBrowserCmd(t, "log", "--session", "42")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"2026-12-18", "10:00:00", "open", "example.com", "0", "unfinished"}, strings.Fields(out))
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

// The registration names no workbench: a second workbench in another
// worktree of the same repo re-registers the one entry (the last enable
// wins) and its disable turns the browser off for both (fix round 2,
// items 1-2).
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
	require.NoError(t, err, out)
	assert.Equal(t, browserSaved(), f.servers[folder][devpack.BrowserMCPServerName])
	assert.Len(t, f.servers[folder], 1)

	out, err = runBrowserCmd(t, "status", "--workbench", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, folder+": registered")

	out, err = runBrowserCmd(t, "disable", "--workbench", otherID)
	require.NoError(t, err, out)
	assert.Contains(t, out, "removed "+devpack.BrowserMCPServerName+" from "+folder)
	assert.NotContains(t, f.servers[folder], devpack.BrowserMCPServerName, "disable turns it off for the checkout")
}

// The saved command carries the workspace only when it is not the config
// file's active one, and the config file whenever it is not the built-in
// default — a WATCHTOWER_CONFIG_PATH override included (fix round 2,
// item 4).
func TestBrowserSavedWorkspaceAndConfig(t *testing.T) {
	writeActionsConfig(t) // active_workspace: test; HOME is a temp dir
	prevWS := flagWorkspace
	t.Cleanup(func() { flagWorkspace = prevWS })

	for ws, want := range map[string]string{"": "", "test": "", "acme-two": "acme-two"} {
		flagWorkspace = ws
		got, err := browserWorkspaceArg()
		require.NoError(t, err, ws)
		assert.Equal(t, want, got, ws)
	}

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	builtin := filepath.Join(home, ".config", "watchtower", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(builtin), 0o700))
	require.NoError(t, os.WriteFile(builtin, []byte("active_workspace: test\n"), 0o600))
	prevConfig := flagConfig
	t.Cleanup(func() { flagConfig = prevConfig })
	flagConfig = builtin
	assert.Empty(t, browserConfigArg(), "the built-in default is left out")
	override := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("WATCHTOWER_CONFIG_PATH", override)
	flagConfig = override
	assert.Equal(t, override, browserConfigArg(), "an env override is saved: the agent's environment need not carry it")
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

// The uninstall path (folder remove, workbench delete, merge) removes the
// browser entry at a folder's place only when no other live folder of any
// workbench maps to that place: the entry names no workbench and serves
// every one there (fix round 2, item 3; PROJ-02).
func TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive(t *testing.T) {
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
	out, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	require.NoError(t, err, out)
	removed := func(path string) {
		_, err := database.Exec(`UPDATE workbench_folders SET removed_at = CURRENT_TIMESTAMP WHERE folder_path = ?`, path)
		require.NoError(t, err)
	}

	// A folder removed while another folder of the workbench maps there.
	removed(linked)
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: linked}))
	assert.Equal(t, browserSaved(), f.servers[repo][devpack.BrowserMCPServerName], "the main folder still maps there")

	// The workbench's last folder: another workbench's live folder keeps it.
	removed(repo)
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: repo}))
	assert.Equal(t, browserSaved(), f.servers[repo][devpack.BrowserMCPServerName], "another workbench's folder still maps there")

	// The last live folder at the place takes it.
	removed(other)
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: otherWB, FolderPath: other}))
	assert.NotContains(t, f.servers[repo], devpack.BrowserMCPServerName)
}

// A workbench delete runs while its rows are still live: the per-folder
// pass keeps the entry its other folder maps to, and the whole-workbench
// pass removes it once no other workbench's folder maps there (fix round
// 2, item 3).
func TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	ctx := context.Background()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	repo := gitBranchRepo(t)
	linked := gitWorktree(t, repo, "feature-e")
	wb, err := database.CreateWorkbench("acme main", repo)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'linked')`, wb, linked)
	require.NoError(t, err)
	out, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	require.NoError(t, err, out)
	p := &db.Workbench{ID: wb, FolderPath: repo}

	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, p))
	assert.Contains(t, f.servers[repo], devpack.BrowserMCPServerName, "its linked folder is still a live row")
	var stderr bytes.Buffer
	require.NoError(t, removeDeletedWorkbenchBrowser(ctx, &stderr, cfg, []string{repo, linked}, p))
	assert.NotContains(t, f.servers[repo], devpack.BrowserMCPServerName)
	assert.Empty(t, stderr.String())
}

// A merge moves the folder rows to the surviving workbench before its
// reinstall: the entry stays and serves the surviving workbench's sessions
// (fix round 2, item 6).
func TestBrowserMergeKeepsTheEntry(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	ctx := context.Background()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	repo := gitBranchRepo(t)
	from, err := database.CreateWorkbench("acme from", repo)
	require.NoError(t, err)
	into, err := database.CreateWorkbench("acme into", t.TempDir())
	require.NoError(t, err)
	out, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(from, 10))
	require.NoError(t, err, out)
	_, err = database.Exec(`UPDATE workbench_folders SET workbench_id = ? WHERE folder_path = ?`, into, repo)
	require.NoError(t, err)

	assertNoBrowserError(t, removeWorkbenchBrowser(ctx, cfg, &db.Workbench{ID: from, FolderPath: repo}, false))
	assert.Equal(t, browserSaved(), f.servers[repo][devpack.BrowserMCPServerName])
}

// assertNoBrowserError: the fake has no workbench MCP entry, so the
// workbench part may report its removal; the browser part says nothing.
func assertNoBrowserError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		assert.NotContains(t, err.Error(), "browser", err.Error())
	}
}
