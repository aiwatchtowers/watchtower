package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	mu      sync.Mutex
	servers map[string]map[string][]string
	runs    int
}

func (f *browserClaude) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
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
		if add, ok := in[args[2]]; ok {
			command, rest := "", ""
			if len(add) > 6 { // mcp add --scope local <name> -- <command> <args>
				command, rest = add[6], strings.Join(add[7:], " ")
			}
			return []byte(args[2] + ":\n  Scope: Local config (private to you in this project)\n  Type: stdio\n  Command: " +
				command + "\n  Args: " + rest + "\n"), nil
		}
		return []byte(`No MCP server named "` + args[2] + `".`), devpack.ErrCommandExit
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

// browserCLIFixture is a workbench with one folder and the claude fake.
func browserCLIFixture(t *testing.T) (database *db.DB, wb int64, folder string, f *browserClaude) {
	t.Helper()
	database = writeActionsConfig(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err = database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	f = &browserClaude{servers: map[string]map[string][]string{}}
	prevRun, prevExe := workbenchCommandRunner, workbenchExecutable
	workbenchCommandRunner = f.run
	workbenchExecutable = func() (string, error) { return "/tmp/acme bin/watchtower", nil }
	t.Cleanup(func() { workbenchCommandRunner, workbenchExecutable = prevRun, prevExe })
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

// browserSaved is the `mcp add` command line an install with the first
// engine used (up to v0.34).
func browserSaved() []string {
	return []string{"mcp", "add", "--scope", "local", devpack.BrowserMCPServerName, "--",
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--config", flagConfig}
}

// enable and disable write the workbench's switch and nothing else: no
// claude run, whatever its folder holds.
func TestBrowserEnableAndDisableOnlyWriteTheSwitch(t *testing.T) {
	database, wb, folder, f := browserCLIFixture(t)
	f.servers[folder] = map[string][]string{devpack.BrowserMCPServerName: browserSaved()}
	id := strconv.FormatInt(wb, 10)
	for _, tc := range []struct {
		verb, line string
		on         bool
	}{{"enable", "on", true}, {"enable", "on", true}, {"disable", "off", false}, {"disable", "off", false}} {
		out, err := runBrowserCmd(t, tc.verb, "--workbench", id)
		require.NoError(t, err, out)
		assert.Equal(t, "agent browser "+tc.line+" in workbench "+id+"\n", out)
		on, err := database.AgentBrowserEnabled(context.Background(), wb)
		require.NoError(t, err)
		assert.Equal(t, tc.on, on)

		out, err = runBrowserCmd(t, tc.verb, "--workbench", id, "--json")
		require.NoError(t, err, out)
		assert.JSONEq(t, fmt.Sprintf(`{"workbench_id": %d, "enabled": %t}`, wb, tc.on), out)
	}
	assert.Zero(t, f.runs)
}

func TestBrowserUnknownWorkbenchIsRefused(t *testing.T) {
	browserCLIFixture(t)
	_, err := runBrowserCmd(t, "enable", "--workbench", "999")
	assert.ErrorContains(t, err, "workbench 999")
	_, err = runBrowserCmd(t, "status", "--workbench", "999")
	assert.ErrorContains(t, err, "workbench 999")
	_, err = runBrowserCmd(t, "enable")
	assert.ErrorContains(t, err, "--workbench")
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

	// A connect run's row is in no session's log, only in --connect's.
	require.NoError(t, database.InsertBrowserAudit(ctx, db.BrowserAuditRow{ConnectRun: 42, Tool: "open", Host: "connect.example.com", OK: new(true), CreatedAt: at}))
	out, err = runBrowserCmd(t, "log", "--session", "42")
	require.NoError(t, err, out)
	assert.NotContains(t, out, "connect.example.com")
	out, err = runBrowserCmd(t, "log", "--connect")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"2026-12-12", "10:00:00", "open", "connect.example.com", "0", "ok"}, strings.Fields(out))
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
	database, wb, _, _ := browserCLIFixture(t)
	require.NoError(t, database.SetAgentBrowser(context.Background(), wb, false))
	t.Setenv("CLAUDECODE", "1")
	_, err := runBrowserCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	assert.ErrorContains(t, err, "refusing to enable the agent browser under an AI agent")
	assert.ErrorContains(t, err, "from a plain Terminal")
	assert.ErrorContains(t, err, "with the same flags")
	assert.NotContains(t, err.Error(), "Watchtower Desktop", "the Desktop has no browser switch")
	on, err := database.AgentBrowserEnabled(context.Background(), wb)
	require.NoError(t, err)
	assert.False(t, on, "the switch is unchanged")
}

// L4 (task 11, fix round 1): disable is the owner's too. The allow line
// covers every `watchtower browser` subcommand, so a session must not switch
// off another workbench's browser or the chats' switch.
func TestBrowserDisableRefusedUnderAnAgent(t *testing.T) {
	database, wb, _, _ := browserCLIFixture(t)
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
		assert.ErrorContains(t, err, "with the same flags", args)
	}
	on, err := database.AgentBrowserEnabled(ctx, wb)
	require.NoError(t, err)
	assert.True(t, on, "the workbench switch is unchanged")
	inChats, err := database.AgentBrowserInChats(ctx)
	require.NoError(t, err)
	assert.True(t, inChats, "the chats' switch is unchanged")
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

	for _, folder := range []string{repo, linked} {
		assertNoBrowserError(t, removeWorkbenchInstall(ctx, cfg, &db.Workbench{ID: wb, FolderPath: folder}))
	}
	for _, folder := range []string{repo, linked} {
		skill, allow := browserEntry(t, folder)
		assert.False(t, skill || allow, "%s must hold no browser entry", folder)
	}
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

// A folder's removal takes the old engine's MCP entry too: an install that
// never resynced after the upgrade must not keep it (PROJ-02). A foreign
// server of the same name stays, and a failure is reported.
func TestWorkbenchRemoveTakesTheOldBrowserMCPEntry(t *testing.T) {
	_, wb, folder, f := browserCLIFixture(t)
	ctx := context.Background()
	p := &db.Workbench{ID: wb, FolderPath: folder}
	f.servers[folder] = map[string][]string{devpack.BrowserMCPServerName: browserSaved()}
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, nil, p))
	assert.NotContains(t, f.servers[folder], devpack.BrowserMCPServerName)

	foreign := []string{"mcp", "add", "--scope", "local", devpack.BrowserMCPServerName, "--", "/opt/acme/browser", "serve"}
	f.servers[folder] = map[string][]string{devpack.BrowserMCPServerName: foreign}
	assertNoBrowserError(t, removeWorkbenchInstall(ctx, nil, p))
	assert.Equal(t, foreign, f.servers[folder][devpack.BrowserMCPServerName])

	prev := unregisterOldBrowser
	t.Cleanup(func() { unregisterOldBrowser = prev })
	unregisterOldBrowser = func(context.Context, devpack.WorkbenchInstallOptions) (string, bool, error) {
		return "", false, errors.New("config file is not valid JSON")
	}
	assert.ErrorContains(t, removeWorkbenchInstall(ctx, nil, p), "the old agent browser registration: config file is not valid JSON")
	unregisterOldBrowser = func(context.Context, devpack.WorkbenchInstallOptions) (string, bool, error) {
		return "", false, devpack.ErrCLINotFound
	}
	_, err := removeOldBrowserEntry(ctx, p)
	assert.NoError(t, err)
	gone := &db.Workbench{ID: wb, FolderPath: filepath.Join(folder, "gone")}
	unregisterOldBrowser = prev
	runs := f.runs
	_, err = removeOldBrowserEntry(ctx, gone)
	assert.NoError(t, err)
	assert.Equal(t, runs, f.runs, "a folder gone from disk runs nothing")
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
	prev := unregisterOldBrowser
	unregisterOldBrowser = func(ctx context.Context, o devpack.WorkbenchInstallOptions) (string, bool, error) {
		mu.Lock()
		probes[o.Folder]++
		mu.Unlock()
		return prev(ctx, o)
	}
	t.Cleanup(func() { unregisterOldBrowser = prev })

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
// not stop the resync: the skill and the allow line are in, the report and the
// JSON the Desktop reads name the failure, and the resync still succeeds.
func TestResync_OldBrowserMCPEntryFailureStillInstalls(t *testing.T) {
	database, _, _, _ := browserCLIFixture(t)
	home := resyncFolder(t)
	wb, err := database.CreateWorkbench("acme resync", home)
	require.NoError(t, err)
	prev := unregisterOldBrowser
	var calls []string
	unregisterOldBrowser = func(_ context.Context, o devpack.WorkbenchInstallOptions) (string, bool, error) {
		calls = append(calls, o.Folder)
		return o.Folder, false, errors.New("claude mcp get: config file is not valid JSON")
	}
	t.Cleanup(func() { unregisterOldBrowser = prev })

	out, errOut, err := runResync(t, strconv.FormatInt(wb, 10))
	require.NoError(t, err, out+errOut)
	assert.Equal(t, []string{home}, calls)
	skill, allow := browserEntry(t, home)
	assert.True(t, skill && allow, "the install still ran")
	assert.Contains(t, out, "Old agent browser: not removed — "+home+": the old agent browser registration: claude mcp get")

	out, errOut, err = runResync(t, strconv.FormatInt(wb, 10), "--json")
	require.NoError(t, err, out+errOut)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.Equal(t, false, res["old_browser_removed"])
	assert.Contains(t, res["old_browser_error"], "config file is not valid JSON")
	assert.Equal(t, true, res["integration_ok"])
}

// One folder's failure does not hide that the entry went from another.
func TestResync_OldBrowserMCPEntryInTheJSON(t *testing.T) {
	database, _, _, f := browserCLIFixture(t)
	home, second := resyncFolder(t), resyncFolder(t)
	wb, err := database.CreateWorkbench("acme resync", home)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'second')`, wb, second)
	require.NoError(t, err)
	f.servers[home] = map[string][]string{devpack.BrowserMCPServerName: browserSaved()}
	prev := unregisterOldBrowser
	t.Cleanup(func() { unregisterOldBrowser = prev })
	fails := true
	unregisterOldBrowser = func(ctx context.Context, o devpack.WorkbenchInstallOptions) (string, bool, error) {
		if fails && o.Folder == second {
			return o.Folder, false, errors.New("locked")
		}
		return prev(ctx, o)
	}
	run := func() (res struct {
		Removed bool   `json:"old_browser_removed"`
		Error   string `json:"old_browser_error"`
	}) {
		t.Helper()
		out, errOut, err := runResync(t, strconv.FormatInt(wb, 10), "--json")
		require.NoError(t, err, out+errOut)
		require.NoError(t, json.Unmarshal([]byte(out), &res), out)
		return res
	}
	res := run()
	assert.True(t, res.Removed)
	assert.Equal(t, second+": the old agent browser registration: locked", res.Error)
	fails = false
	res = run()
	assert.False(t, res.Removed, "there is none any more")
	assert.Empty(t, res.Error)
}
