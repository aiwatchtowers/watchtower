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

// L4 (task 11, fix round 1): disable is the owner's too. The allow line
// covers every `watchtower browser` subcommand, so a session must not switch
// off another workbench's browser or the chats' switch.
func TestBrowserDisableRefusedUnderAnAgent(t *testing.T) {
	database, wb, folder, f := browserCLIFixture(t)
	ctx := context.Background()
	id := strconv.FormatInt(wb, 10)
	out, err := runBrowserCmd(t, "enable", "--workbench", id)
	require.NoError(t, err, out)
	require.NoError(t, database.SetAgentBrowserInChats(ctx, true))
	t.Setenv("CLAUDECODE", "1")

	for _, args := range [][]string{{"disable", "--workbench", id}, {"disable", "--chats"}} {
		_, err := runBrowserCmd(t, args...)
		assert.ErrorContains(t, err, "refusing to disable the agent browser under an AI agent", args)
		assert.ErrorContains(t, err, "from a plain Terminal", args)
	}
	on, err := database.AgentBrowserEnabled(ctx, wb)
	require.NoError(t, err)
	assert.True(t, on, "the workbench switch is unchanged")
	inChats, err := database.AgentBrowserInChats(ctx)
	require.NoError(t, err)
	assert.True(t, inChats, "the chats' switch is unchanged")
	assert.Contains(t, f.servers[folder], devpack.BrowserMCPServerName, "the registration is untouched")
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

// browserEntry is the agent browser's entry in one folder (spec §16): the
// watchtower-browser skill and the allow line in .claude/settings.local.json.
// Both live in the folder itself, so a folder's removal takes only its own.
func browserEntry(t *testing.T, folder string) (skill, allow bool) {
	t.Helper()
	_, err := os.Stat(filepath.Join(folder, ".claude", "skills", devpack.BrowserSkillName, "SKILL.md"))
	allow, err2 := devpack.HasBrowserPermission(folder)
	require.NoError(t, err2)
	return err == nil, allow
}

// installBrowserEntry puts a folder's install in place the way a resync does.
func installBrowserEntry(t *testing.T, folder string, wb int64) {
	t.Helper()
	o, err := workbenchInstallOptions(&db.Workbench{ID: wb, FolderPath: folder})
	require.NoError(t, err)
	_, err = devpack.InstallWorkbench(context.Background(), o)
	require.NoError(t, err)
	skill, allow := browserEntry(t, folder)
	require.True(t, skill && allow, "the install must put the skill and the allow line in %s", folder)
}

// PROJ-02, the uninstall path: a folder's removal takes the browser entry of
// that folder (its skill and its allow line) and nothing in another folder,
// of the same workbench or another one; another live folder keeps its own
// entry. The entry is per folder now, so a removal no longer waits on a live
// place as the old shared MCP entry did (spec §16, owner-approved change).
// The name is the guard's and stays.
func TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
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
	installBrowserEntry(t, repo, wb)
	installBrowserEntry(t, linked, wb)
	installBrowserEntry(t, other, otherWB)
	gone := func(folder string) {
		skill, allow := browserEntry(t, folder)
		assert.False(t, skill || allow, "%s must hold no browser entry", folder)
	}
	kept := func(folder string) {
		skill, allow := browserEntry(t, folder)
		assert.True(t, skill && allow, "%s must keep its browser entry", folder)
	}

	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: linked}))
	gone(linked)
	kept(repo)
	kept(other)

	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: repo}))
	gone(repo)
	kept(other)

	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: otherWB, FolderPath: other}))
	gone(other)
	// Removing again finds nothing and says nothing.
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: otherWB, FolderPath: other}))
}

// The old MCP entry still exists until the next task removes the engine: it
// is kept while another live folder of any workbench maps to the same place
// (the entry names no workbench), and goes with the last one.
func TestOldBrowserMCPEntryKeptWhileAnotherLiveFolderMapsToThePlace(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	ctx := context.Background()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	repo := gitBranchRepo(t)
	linked := gitWorktree(t, repo, "feature-m")
	wb, err := database.CreateWorkbench("acme main", repo)
	require.NoError(t, err)
	other, err := database.CreateWorkbench("acme other", linked)
	require.NoError(t, err)
	f.servers[repo] = map[string][]string{devpack.BrowserMCPServerName: browserSaved()}

	assertNoBrowserError(t, removeWorkbenchBrowser(ctx, cfg, &db.Workbench{ID: wb, FolderPath: repo}, false))
	assert.Contains(t, f.servers[repo], devpack.BrowserMCPServerName, "another workbench's folder still maps there")

	_, err = database.Exec(`UPDATE workbench_folders SET removed_at = CURRENT_TIMESTAMP WHERE workbench_id = ?`, wb)
	require.NoError(t, err)
	assertNoBrowserError(t, removeWorkbenchBrowser(ctx, cfg, &db.Workbench{ID: other, FolderPath: linked}, false))
	assert.NotContains(t, f.servers[repo], devpack.BrowserMCPServerName, "the last live folder takes it")
}

// A workbench delete removes the entry of every folder of the workbench.
func TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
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
	installBrowserEntry(t, repo, wb)
	installBrowserEntry(t, linked, wb)

	var stderr bytes.Buffer
	for _, folder := range []string{repo, linked} {
		assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: folder}))
	}
	require.NoError(t, removeDeletedWorkbenchBrowser(ctx, &stderr, cfg, []string{repo, linked}, &db.Workbench{ID: wb, FolderPath: repo}))
	for _, folder := range []string{repo, linked} {
		skill, allow := browserEntry(t, folder)
		assert.False(t, skill || allow, "%s must hold no browser entry", folder)
	}
	assert.Empty(t, stderr.String())
}

// A merge removes the install of the folder for the workbench it leaves and
// installs it for the surviving one: the entry is there afterwards, once.
func TestBrowserMergeKeepsTheEntry(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	ctx := context.Background()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	repo := gitBranchRepo(t)
	from, err := database.CreateWorkbench("acme from", repo)
	require.NoError(t, err)
	into, err := database.CreateWorkbench("acme into", t.TempDir())
	require.NoError(t, err)
	installBrowserEntry(t, repo, from)
	_, err = database.Exec(`UPDATE workbench_folders SET workbench_id = ? WHERE folder_path = ?`, into, repo)
	require.NoError(t, err)

	assertNoBrowserError(t, workbenchRemoveInstall(ctx, cfg, folderBench(&db.Workbench{ID: from}, db.WorkbenchFolder{FolderPath: repo})))
	assertNoBrowserError(t, folderInstall(ctx, folderBench(&db.Workbench{ID: into}, db.WorkbenchFolder{FolderPath: repo})))
	skill, allow := browserEntry(t, repo)
	assert.True(t, skill && allow, "the merged folder keeps the browser entry")
	settings, err := os.ReadFile(filepath.Join(repo, ".claude", "settings.local.json"))
	require.NoError(t, err)
	rules := strings.Count(string(settings), " browser:*)")
	assert.Equal(t, 1, rules, "the allow line is there once")
}

// assertNoBrowserError: the fake has no workbench MCP entry, so the
// workbench part may report its removal; the browser part says nothing.
func assertNoBrowserError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		assert.NotContains(t, err.Error(), "browser", err.Error())
	}
}

// A resync removes the old browser MCP entry (the engine the skill replaces)
// once per folder: the home folder and each other live folder, and installs
// the skill and the allow line there. A second resync finds nothing to do.
func TestResync_RemovesOldBrowserMCPEntry(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	home := resyncFolder(t)
	second := resyncFolder(t)
	wb, err := database.CreateWorkbench("acme resync", home)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'second')`, wb, second)
	require.NoError(t, err)
	for _, dir := range []string{home, second} {
		f.servers[dir] = map[string][]string{devpack.BrowserMCPServerName: browserSaved()}
	}
	var mu sync.Mutex
	probes := map[string]int{}
	prev := resyncOldBrowserEntry
	resyncOldBrowserEntry = func(ctx context.Context, o devpack.BrowserOptions) (string, bool, error) {
		mu.Lock()
		probes[o.Folder]++
		mu.Unlock()
		return prev(ctx, o)
	}
	t.Cleanup(func() { resyncOldBrowserEntry = prev })

	out, errOut, err := runResync(t, strconv.FormatInt(wb, 10))
	require.NoError(t, err, out+errOut)
	for _, dir := range []string{home, second} {
		assert.NotContains(t, f.servers[dir], devpack.BrowserMCPServerName, "the old entry in %s", dir)
		assert.Equal(t, 1, probes[dir], "one removal attempt in %s", dir)
		skill, allow := browserEntry(t, dir)
		assert.True(t, skill && allow, "the skill and the allow line in %s", dir)
	}

	// Again: nothing left to remove, nothing fails, nothing is rewritten.
	before := map[string]string{}
	files := func(dir string) []string {
		return []string{
			filepath.Join(dir, ".claude", "settings.local.json"),
			filepath.Join(dir, ".claude", "skills", devpack.BrowserSkillName, "SKILL.md"),
		}
	}
	for _, dir := range []string{home, second} {
		for _, file := range files(dir) {
			b, err := os.ReadFile(file)
			require.NoError(t, err)
			before[file] = string(b)
		}
	}
	_, errOut, err = runResync(t, strconv.FormatInt(wb, 10))
	require.NoError(t, err, errOut)
	for file, want := range before {
		b, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Equal(t, want, string(b), "the second resync leaves %s as it was", file)
	}
}

// A failed removal of the old entry (an unreadable registration, say) does
// not stop the resync: the skill and the allow line are in, the failure is a
// warning on stderr, and the resync still succeeds.
func TestResync_OldBrowserMCPEntryFailureStillInstalls(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	home := resyncFolder(t)
	wb, err := database.CreateWorkbench("acme resync", home)
	require.NoError(t, err)
	prev := resyncOldBrowserEntry
	var calls []string
	resyncOldBrowserEntry = func(_ context.Context, o devpack.BrowserOptions) (string, bool, error) {
		calls = append(calls, o.Folder)
		return o.Folder, false, errors.New("claude mcp get: config file is not valid JSON")
	}
	t.Cleanup(func() { resyncOldBrowserEntry = prev })

	out, errOut, err := runResync(t, strconv.FormatInt(wb, 10))
	require.NoError(t, err, out+errOut)
	assert.Equal(t, []string{home}, calls)
	skill, allow := browserEntry(t, home)
	assert.True(t, skill && allow, "the install still ran")
}
