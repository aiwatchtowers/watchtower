package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/policy"
	"watchtower/internal/sessionstart"
)

const launchHostSession = "00000000-0000-4000-8000-000000000051"

// setupPerSessionLaunch is setupLaunchArgs with a Copilot home and binary of
// the test's own (never the machine's); bin "" is a missing binary.
func setupPerSessionLaunch(t *testing.T, bin string) (home string) {
	t.Helper()
	setupLaunchArgs(t, "", noFind(t))
	home = filepath.Join(t.TempDir(), "agent-home")
	launchArgsOverrides["copilot"] = harness.Override{
		Home:   func() string { return home },
		Binary: func() (string, error) { return bin, nil },
	}
	return home
}

// launchArgsRowDB makes the workspace's database with row 41 of workbench 7
// running launchHostSession: the row the Desktop wrote before its call.
func launchArgsRowDB(t *testing.T) *db.DB {
	t.Helper()
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	d, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	_, err = d.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (7, 'acme', '/tmp/acme')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id)
		VALUES (41, 7, 'copilot', 's', '/tmp/acme', ?)`, launchHostSession)
	require.NoError(t, err)
	return d
}

func launchFilesIn(t *testing.T) []string {
	t.Helper()
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	entries, err := os.ReadDir(harness.LaunchFilesDir(cfg.DBPath()))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(harness.LaunchFilesDir(cfg.DBPath()), e.Name()))
	}
	return out
}

// The Desktop's call for a per-session agent: the session's MCP file (with
// its row), the hooks, and the flags naming the file.
func TestLaunchArgs_PerSessionAgentWritesItsFiles(t *testing.T) {
	bin := writeFakeCodex(t) // any executable
	home := setupPerSessionLaunch(t, bin)
	launchArgsRowDB(t)
	args := []string{"--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--row", "41", "--json"}
	out, code := runLaunchArgs(t, args...)
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "hooks are not installed")
	assert.NoDirExists(t, home, "a named home is not ours to make")
	files := launchFilesIn(t)
	require.Len(t, files, 1)
	la := decodeLaunchArgs(t, out)
	assert.Equal(t, bin, la.Binary)
	assert.Contains(t, la.Args, "@"+files[0])
	raw, err := os.ReadFile(files[0])
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"WATCHTOWER_TERMINAL_SESSION_ID":"41"`)
	// The server runs this binary on this process's config, which is not the
	// default one here.
	assert.Contains(t, string(raw), `"command":"`+launchArgsTestBin+`"`)
	assert.Contains(t, string(raw), `"--config","`+flagConfig+`"`)
	assert.NotContains(t, string(raw), "--workspace")
	assert.NotContains(t, string(raw), "WATCHTOWER_AI_ORIGIN")
	assert.Equal(t, []string{"COPILOT_MCP_TOOL_CACHE=false", "COPILOT_HOME=" + home}, la.Env)
	assert.True(t, la.NeverRan, "a named home that is not there holds no session")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "session-state"), 0o700))
	again, code := runLaunchArgs(t, args...)
	require.Equal(t, 0, code, again)
	assert.NotContains(t, again, "notice")
	assert.True(t, decodeLaunchArgs(t, again).NeverRan, "a call alone is no run")
	hooks, err := os.ReadFile(filepath.Join(home, "hooks", "watchtower.json"))
	require.NoError(t, err)
	assert.Contains(t, string(hooks), launchArgsTestBin)
}

// never_ran is the row's word first, asked at each call: with the session's
// home gone, only a row that knows no run starts anew, and the notice says
// that nothing could be checked, not at the first launch. Start fresh (the
// Desktop's columns) starts anew, its undo resumes. A row that cannot be
// asked is not "never ran".
func TestLaunchArgs_NeverRanAsksTheRow(t *testing.T) {
	const fresh, doubt = "00000000-0000-4000-8000-000000000052", "could not check for an earlier"
	home := setupPerSessionLaunch(t, writeFakeCodex(t))
	call := func(session string) (never bool, notice string) {
		t.Helper()
		out, code := runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", session, "--row", "41", "--json")
		require.Equal(t, 0, code, out)
		var got struct {
			NeverRan bool   `json:"never_ran"`
			Notice   string `json:"notice"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		return got.NeverRan, got.Notice
	}
	twice := func(session string, wantNever, wantDoubt bool, why string) {
		t.Helper()
		for range 2 {
			never, notice := call(session)
			assert.Equal(t, wantNever, never, why)
			assert.Equal(t, wantDoubt, strings.Contains(notice, doubt), "%s: %s", why, notice)
			if wantDoubt {
				assert.Contains(t, notice, home, why)
				assert.Contains(t, notice, "A new conversation starts.", why)
			}
		}
	}
	twice(launchHostSession, false, false, "no database")
	for _, f := range launchFilesIn(t) {
		require.NoError(t, os.Remove(f))
	}

	d := launchArgsRowDB(t)
	never, notice := call(launchHostSession)
	assert.True(t, never)
	assert.NotContains(t, notice, doubt, "a first launch")
	twice(launchHostSession, true, true, "started before, no run")

	ok, err := d.MarkTerminalAgentRun(41, 7, launchHostSession, time.Now(), "/tmp/acme")
	require.NoError(t, err)
	require.True(t, ok)
	twice(launchHostSession, false, false, "the run's mark")

	var turns string
	require.NoError(t, d.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = 41`).Scan(&turns))
	set := func(session string, turns, path any) {
		t.Helper()
		_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ?, agent_turns = ?, agent_transcript_path = ? WHERE id = 41`,
			session, turns, path)
		require.NoError(t, err)
	}
	set(fresh, nil, nil)
	never, notice = call(fresh)
	assert.True(t, never, "Start fresh")
	assert.NotContains(t, notice, doubt)
	twice(launchHostSession, false, false, "the row holds another conversation")
	set(launchHostSession, turns, nil)
	twice(launchHostSession, false, false, "Start fresh undone")

	set(launchHostSession, nil, "/opt/acme/events.jsonl")
	twice(launchHostSession, false, false, "a stored path")
	set(launchHostSession, `{"since":`, nil)
	twice(launchHostSession, true, true, "broken turns are no mark")

	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = 41`)
	require.NoError(t, err)
	twice(launchHostSession, false, false, "no row")
}

// SIGTERM ends a call that waits for a hung login shell, for an agent whose
// lookup takes no context as for one whose lookup does; the latter takes its
// shell along.
func TestLaunchArgs_SIGTERMEndsAHungLookup(t *testing.T) {
	for agent, args := range map[string][]string{
		"codex":   {"--agent", "codex"},
		"copilot": {"--agent", "copilot", "--session", launchHostSession, "--row", "41"},
	} {
		t.Run(agent, func(t *testing.T) {
			setupLaunchArgs(t, "", noFind(t))
			t.Setenv("COPILOT_HOME", "")
			hung := harnesstest.SetHungLoginShell(t)
			p := startCLI(t, append([]string{"--config", flagConfig, "workbench", "launch-args", "--workbench", "7", "--json"}, args...)...)
			require.NoError(t, hung.Started())
			start := time.Now()
			require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
			done := make(chan struct{})
			go func() { defer close(done); _ = p.wait() }()
			require.NoError(t, hung.Join(done))
			assert.Less(t, time.Since(start), harness.LoginShellTimeout/2)
			if agent == "copilot" {
				require.NoError(t, hung.Gone())
			}
		})
	}
}

// The MCP entry names the binary that launches, the hook file the stable
// copy; the global flags follow only when they are not the defaults.
func TestSessionLaunchHostMCPEntry(t *testing.T) {
	t.Setenv(configPathEnv, "") // an exported one adds a --config of its own
	setupPerSessionLaunch(t, "")
	support, err := config.AppSupportDir()
	require.NoError(t, err)
	stable := filepath.Join(support, "bin", "watchtower")
	require.NoError(t, os.MkdirAll(filepath.Dir(stable), 0o755))
	require.NoError(t, os.WriteFile(stable, nil, 0o755))
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	origWorkspace := flagWorkspace
	t.Cleanup(func() { flagWorkspace = origWorkspace }) // setupLaunchArgs restores flagConfig
	custom := flagConfig
	linked := filepath.Dir(custom) + "/link/../config.yaml"
	cwd, err := os.Getwd()
	require.NoError(t, err)
	for _, c := range []struct {
		config, workspace string
		want              []string
	}{
		{builtinConfigPath(), "", nil},
		{custom, "", []string{"--config", custom}},
		{linked, "", []string{"--config", linked}}, // as given: "link/.." is not the folder link is in
		{"rel/config.yaml", "", []string{"--config", filepath.Join(cwd, "rel", "config.yaml")}},
		{builtinConfigPath(), "acme", []string{"--workspace", "acme"}},
	} {
		flagConfig, flagWorkspace = c.config, c.workspace
		host, err := sessionLaunchHost(cfg)
		require.NoError(t, err)
		assert.Equal(t, stable, host.CLI)
		assert.Equal(t, launchArgsTestBin, host.MCPCLI)
		assert.Equal(t, c.want, host.MCPArgs)
	}
}

// The automation run and the origin reach the agent's MCP server as a start
// in Go gives them (BGAI-01): the run's record decides, an unread run is
// never admitted.
func TestLaunchArgs_OriginInTheMCPFile(t *testing.T) {
	setupPerSessionLaunch(t, writeFakeCodex(t))
	const background = `"WATCHTOWER_AI_ORIGIN":"background"`
	args := []string{"--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--row", "41", "--json"}
	fileFor := func(t *testing.T, extra ...string) string {
		out, code := runLaunchArgs(t, append(slices.Clone(args), extra...)...)
		require.Equal(t, 0, code, out)
		files := launchFilesIn(t)
		require.Len(t, files, 1)
		raw, err := os.ReadFile(files[0])
		require.NoError(t, err)
		return string(raw)
	}
	raw := fileFor(t, "--origin", "owner")
	assert.NotContains(t, raw, "WATCHTOWER_AI_ORIGIN")
	assert.NotContains(t, raw, sessionstart.AutomationRunEnv)
	raw = fileFor(t, "--origin", "background")
	assert.Contains(t, raw, background)
	assert.NotContains(t, raw, "WATCHTOWER_AI_ADMITTED")

	// No database: the marker is there, and the flag decides.
	raw = fileFor(t, "--automation-run", "9", "--origin", "background")
	assert.Contains(t, raw, `"`+sessionstart.AutomationRunEnv+`":"9"`)
	assert.Contains(t, raw, background)
	assert.NotContains(t, raw, "WATCHTOWER_AI_ADMITTED")

	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	assert.NoFileExists(t, cfg.DBPath(), "reading a run creates no database")
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	d, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	_, err = d.Exec(`INSERT INTO automations (id, slug, scope, path) VALUES (1, 'a', 'personal', '/p/a.md')`)
	require.NoError(t, err)
	for id, c := range []struct{ trigger, status, started string }{
		{"schedule", "running", "2026-11-18T09:00:00Z"}, {"schedule", "queued", ""}, {"manual", "running", "2026-11-18T09:00:00Z"}} {
		_, err = d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status, started_at) VALUES (?, 1, ?, ?, NULLIF(?, ''))`,
			id+1, c.trigger, c.status, c.started)
		require.NoError(t, err)
	}
	raw = fileFor(t, "--automation-run", "1")
	assert.Contains(t, raw, background)
	assert.Contains(t, raw, `"WATCHTOWER_AI_ADMITTED":"run:1"`)
	raw = fileFor(t, "--automation-run", "2", "--origin", "background")
	assert.Contains(t, raw, background)
	assert.NotContains(t, raw, "WATCHTOWER_AI_ADMITTED")
	raw = fileFor(t, "--automation-run", "3")
	assert.Contains(t, raw, `"`+sessionstart.AutomationRunEnv+`":"3"`)
	assert.NotContains(t, raw, "WATCHTOWER_AI_ORIGIN")

	// A run that cannot be read is background whatever the flag says, and
	// never admitted.
	raw = fileFor(t, "--automation-run", "999", "--origin", "owner")
	assert.Contains(t, raw, `"`+sessionstart.AutomationRunEnv+`":"999"`)
	assert.Contains(t, raw, background)
	assert.NotContains(t, raw, "WATCHTOWER_AI_ADMITTED")
}

func TestLaunchArgs_PerSessionAgentFailures(t *testing.T) {
	home := setupPerSessionLaunch(t, "")
	for _, args := range [][]string{{}, {"--session", "not-a-uuid"}, {"--session", launchHostSession, "--row", "-1"},
		{"--session", launchHostSession}, {"--session", launchHostSession, "--row", "0"},
		{"--session", launchHostSession, "--row", "41", "--automation-run", "-1"},
		{"--session", launchHostSession, "--row", "41", "--origin", "agent"}, {"--session", launchHostSession, "--row", "41", "--origin", ""}} {
		_, code := runLaunchArgs(t, append([]string{"--agent", "copilot", "--workbench", "7", "--json"}, args...)...)
		assert.Equal(t, 2, code, "%v", args)
	}
	out, code := runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--row", "41", "--json")
	assert.Equal(t, 3, code)
	assert.JSONEq(t, `{"error":"copilot_not_found"}`, out)
	assert.Empty(t, launchFilesIn(t), "no binary, no file")
	assert.NoDirExists(t, home)

	// Another tool's file under our name: kept, and the owner is told.
	home = setupPerSessionLaunch(t, writeFakeCodex(t))
	foreign := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(foreign), 0o700))
	require.NoError(t, os.WriteFile(foreign, []byte("{}"), 0o600))
	out, code = runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--row", "41", "--json")
	require.Equal(t, 0, code, out)
	var res launchArgsOutput
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Contains(t, res.Notice, "hooks are not installed")
	raw, err := os.ReadFile(foreign)
	require.NoError(t, err)
	assert.Equal(t, "{}", string(raw))
}

// The Desktop's installed copy wins over the running binary; a folder or a
// file that cannot run in its place does not.
func TestStableCLIPath(t *testing.T) {
	setupLaunchArgs(t, "", noFind(t))
	got, err := stableCLIPath()
	require.NoError(t, err)
	assert.Equal(t, launchArgsTestBin, got)

	support, err := config.AppSupportDir()
	require.NoError(t, err)
	dir := filepath.Join(support, "bin")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	p := filepath.Join(dir, "watchtower")
	require.NoError(t, os.WriteFile(p, nil, 0o600))
	got, err = stableCLIPath()
	require.NoError(t, err)
	assert.Equal(t, launchArgsTestBin, got, "a copy that cannot run (half installed)")
	require.NoError(t, os.Chmod(p, 0o755))
	got, err = stableCLIPath()
	require.NoError(t, err)
	assert.Equal(t, p, got)
}

func runUserSetup(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs(append([]string{"integrate", "user-setup"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	userSetupAgent, userSetupRemove = "", false
	return out.String(), err
}

// The verb writes and removes Watchtower's file alone; `integrate remove`
// removes it too, and leaves one Watchtower did not write.
func TestIntegrateUserSetup(t *testing.T) {
	home := setupPerSessionLaunch(t, "")
	ours := filepath.Join(home, "hooks", "watchtower.json")
	other := filepath.Join(home, "hooks", "mine.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o700))
	require.NoError(t, os.WriteFile(other, []byte("{}"), 0o600))

	_, err := runUserSetup(t, "--agent", "copilot")
	require.NoError(t, err)
	assert.FileExists(t, ours)
	_, err = runUserSetup(t, "--agent", "copilot", "--remove")
	require.NoError(t, err)
	assert.NoFileExists(t, ours)
	_, err = runUserSetup(t, "--agent", "copilot", "--remove")
	require.NoError(t, err, "a second removal finds nothing")

	_, err = runUserSetup(t, "--agent", "copilot")
	require.NoError(t, err)
	var out bytes.Buffer
	removeUserSetups(&out)
	assert.Empty(t, out.String())
	assert.NoFileExists(t, ours)

	require.NoError(t, os.WriteFile(ours, []byte("{}"), 0o600))
	removeUserSetups(&out)
	assert.Contains(t, out.String(), "not written by Watchtower")
	assert.FileExists(t, ours)
	_, err = runUserSetup(t, "--agent", "copilot")
	require.Error(t, err)
	assert.FileExists(t, other)

	origWorkspace := flagWorkspace
	t.Cleanup(func() { flagWorkspace = origWorkspace })
	flagWorkspace = "../acme"
	for _, args := range [][]string{{"--agent", "copilot"}, {"--agent", "copilot", "--remove"}} {
		_, err = runUserSetup(t, args...)
		require.ErrorContains(t, err, "invalid workspace name")
	}
	flagWorkspace = origWorkspace

	_, err = runUserSetup(t, "--agent", "gemini")
	require.ErrorContains(t, err, "unknown --agent")
}

// The removal reaches the homes that the launch files of the workspace name.
func TestIntegrateUserSetup_RemoveFromRecordedHomes(t *testing.T) {
	home := setupPerSessionLaunch(t, writeFakeCodex(t))
	require.NoError(t, os.MkdirAll(home, 0o700))
	ours := filepath.Join(home, "hooks", "watchtower.json")
	for name, remove := range map[string]func(){
		"user-setup --remove": func() {
			_, err := runUserSetup(t, "--agent", "copilot", "--remove")
			require.NoError(t, err)
		},
		"integrate remove": func() { removeUserSetups(io.Discard) },
	} {
		launchArgsOverrides["copilot"] = harness.Override{Home: func() string { return home },
			Binary: launchArgsOverrides["copilot"].Binary}
		out, code := runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--row", "41", "--json")
		require.Equal(t, 0, code, out)
		require.FileExists(t, ours)
		now := t.TempDir()
		launchArgsOverrides["copilot"] = harness.Override{Home: func() string { return now },
			Binary: launchArgsOverrides["copilot"].Binary}
		remove()
		assert.NoFileExists(t, ours, name)
	}
}

// Managed policy refuses the setup of a forbidden agent and writes nothing;
// taking the file out works all the same.
func TestIntegrateUserSetup_ManagedPolicy(t *testing.T) {
	home := setupPerSessionLaunch(t, "")
	ours := filepath.Join(home, "hooks", "watchtower.json")
	_, err := runUserSetup(t, "--agent", "copilot")
	require.NoError(t, err)
	claudeOnly(t)
	before, err := os.Stat(ours)
	require.NoError(t, err)
	_, err = runUserSetup(t, "--agent", "copilot")
	require.ErrorIs(t, err, policy.ErrNotAllowed)
	after, err := os.Stat(ours)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after))
	_, err = runUserSetup(t, "--agent", "copilot", "--remove")
	require.NoError(t, err)
	assert.NoFileExists(t, ours)
}

// The ask guard records a question only of a session whose board hooks are
// in place: for an agent with a user-level hook file, Watchtower's whole one.
func TestAskGuardStateHooks_UserHookFile(t *testing.T) {
	home := setupPerSessionLaunch(t, "")
	workbenchExecutable = func() (string, error) { return writeFakeCodex(t), nil } // restored by setupLaunchArgs
	path := filepath.Join(home, "hooks", "watchtower.json")
	g := &askGuardSession{kind: "copilot"}
	hooked := func() bool {
		ok, err := g.hasStateHooks()
		require.NoError(t, err)
		return ok
	}
	assert.False(t, hooked(), "no file")
	_, err := runUserSetup(t, "--agent", "copilot")
	require.NoError(t, err)
	assert.True(t, hooked())
	require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	assert.False(t, hooked(), "another tool's file")
	g.kind = "codex"
	assert.True(t, hooked(), "hooks in the launch flags")
}

// A cleanup compares the files with the database it opened, whatever the
// config names by then.
func TestCleanupLaunchFiles_FollowsTheOpenedDatabase(t *testing.T) {
	f := newCleanupFixture(t)
	live, ended := f.launchFiles(t)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	dbPath := cfg.DBPath()
	other := filepath.Join(filepath.Dir(filepath.Dir(dbPath)), "other", "harness", "launch", filepath.Base(ended))
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o700))
	require.NoError(t, os.WriteFile(other, []byte("{}"), 0o600))
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: other\n"), 0o600))
	removed := launchFilesStep(io.Discard, cleanupFlags{apply: true}, 0, dbPath, f.database)
	assert.Equal(t, []string{ended}, removed)
	assert.FileExists(t, live)
	assert.FileExists(t, other)
}

// launchFiles writes the launch files of the fixture's session and of one
// no row names, in the workspace's folder.
func (f *cleanupFixture) launchFiles(t *testing.T) (live, ended string) {
	t.Helper()
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	_, err = f.database.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, launchHostSession, f.session)
	require.NoError(t, err)
	dir := harness.LaunchFilesDir(cfg.DBPath())
	require.NoError(t, os.MkdirAll(dir, 0o700))
	live = filepath.Join(dir, "copilot-mcp-"+launchHostSession+".json")
	ended = filepath.Join(dir, "copilot-mcp-00000000-0000-4000-8000-000000000052.json")
	for _, p := range []string{live, ended} {
		require.NoError(t, os.WriteFile(p, []byte("{}"), 0o600))
	}
	return live, ended
}

// A whole --apply removes the launch files no row names; a plan and an
// agent's own cleanup leave them.
func TestCleanupCmd_LaunchFiles(t *testing.T) {
	f := newCleanupFixture(t)
	live, ended := f.launchFiles(t)

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--json")
	require.NoError(t, err, out)
	assert.NotContains(t, out, "launch_files_removed")
	assert.FileExists(t, ended)

	t.Setenv(terminalSessionEnv, f.sessionArg())
	out, err = runCleanupCmd(t, "--apply", "--json")
	require.NoError(t, err, out)
	assert.FileExists(t, ended)
	unsetTerminalSessionEnv(t)

	out, err = runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--json")
	require.NoError(t, err, out)
	var res cleanupJSON
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.Equal(t, []string{ended}, res.LaunchFiles)
	assert.NoFileExists(t, ended)
	assert.FileExists(t, live)
}

// The daemon's pass: counts only in the log; rows that cannot be read keep
// every file.
func TestLaunchFilesPass(t *testing.T) {
	f := newCleanupFixture(t)
	live, ended := f.launchFiles(t)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	var logged bytes.Buffer
	logger := log.New(&logged, "", 0)

	launchFilesPass(cfg.DBPath(), f.database, logger)
	assert.Equal(t, "session cleanup: 1 launch file(s) of ended sessions removed\n", logged.String())
	assert.NoFileExists(t, ended)
	assert.FileExists(t, live)

	require.NoError(t, f.database.Close())
	logged.Reset()
	launchFilesPass(cfg.DBPath(), f.database, logger)
	assert.Contains(t, logged.String(), "removing launch files failed")
	assert.NotContains(t, logged.String(), cfg.WorkspaceDir())
	assert.FileExists(t, live)
}

// Codex's answer is its own module's launch, nothing added but the config
// this process reads: no session, no file, no notice key.
func TestLaunchArgs_CodexOutputUnchanged(t *testing.T) {
	bin := writeFakeCodex(t)
	setupLaunchArgs(t, bin, noFind(t))
	out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	want, err := codex.CodexLaunchArgs(cfg, launchArgsTestBin, 7, noFind(t), configScopeArgs()...)
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, writeJSON(&buf, want))
	assert.Equal(t, buf.String(), out)
	assert.Empty(t, launchFilesIn(t))
}

// A worktree for another agent with launch hooks gets no codex step.
func TestInstallIntegrationParts_CodexStepIsCodexs(t *testing.T) {
	f := newWorktreeFixture(t)
	for agent, want := range map[agentkind.Kind]bool{"copilot": false, "claude": false, "codex": true, "": true} {
		t.Run("agent "+string(agent), func(t *testing.T) {
			codexFake := useFakeCmdCodex(t)
			claudeErr, codexErr := installIntegrationParts(context.Background(), f.id, f.folder, agent, false)
			require.NoError(t, claudeErr)
			require.NoError(t, codexErr)
			assert.Equal(t, want, codexFake.ctx != nil)
		})
	}
}

// A --workspace that is no name is refused before it becomes a path: the
// file stays as it is, and a removal cleans the home in use alone.
func TestIntegrateUserSetup_BadWorkspaceName(t *testing.T) {
	home := setupPerSessionLaunch(t, "")
	ours := filepath.Join(home, "hooks", "watchtower.json")
	prev := flagWorkspace
	t.Cleanup(func() { flagWorkspace = prev })
	for range 2 {
		_, err := runUserSetup(t, "--agent", "copilot", "--workspace", "../other")
		require.ErrorContains(t, err, "workspace")
		assert.NoFileExists(t, ours)
	}
	flagWorkspace = prev
	_, err := runUserSetup(t, "--agent", "copilot")
	require.NoError(t, err)
	_, err = runUserSetup(t, "--agent", "copilot", "--remove", "--workspace", "../other")
	require.ErrorContains(t, err, "workspace")
	assert.FileExists(t, ours)
	var out bytes.Buffer
	removeUserSetups(&out)
	assert.Contains(t, out.String(), "current folders only")
	assert.NoFileExists(t, ours)
}
