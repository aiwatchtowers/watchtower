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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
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

func launchFilesIn(t *testing.T) []string {
	t.Helper()
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	entries, err := os.ReadDir(launchRuntimeDir(cfg))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(launchRuntimeDir(cfg), e.Name()))
	}
	return out
}

// The Desktop's call for a per-session agent: the session's MCP file (with
// its row), the hooks, and the flags naming the file.
func TestLaunchArgs_PerSessionAgentWritesItsFiles(t *testing.T) {
	bin := writeFakeCodex(t) // any executable
	home := setupPerSessionLaunch(t, bin)
	out, code := runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--row", "41", "--json")
	require.Equal(t, 0, code, out)
	assert.NotContains(t, out, "notice")
	files := launchFilesIn(t)
	require.Len(t, files, 1)
	la := decodeLaunchArgs(t, out)
	assert.Equal(t, bin, la.Binary)
	assert.Contains(t, la.Args, "@"+files[0])
	raw, err := os.ReadFile(files[0])
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"WATCHTOWER_TERMINAL_SESSION_ID":"41"`)
	assert.Contains(t, string(raw), launchArgsTestBin)
	hooks, err := os.ReadFile(filepath.Join(home, "hooks", "watchtower.json"))
	require.NoError(t, err)
	assert.Contains(t, string(hooks), launchArgsTestBin)
}

func TestLaunchArgs_PerSessionAgentFailures(t *testing.T) {
	home := setupPerSessionLaunch(t, "")
	for _, args := range [][]string{{}, {"--session", "not-a-uuid"}, {"--session", launchHostSession, "--row", "-1"}} {
		_, code := runLaunchArgs(t, append([]string{"--agent", "copilot", "--workbench", "7", "--json"}, args...)...)
		assert.Equal(t, 2, code, "%v", args)
	}
	out, code := runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--json")
	assert.Equal(t, 3, code)
	assert.JSONEq(t, `{"error":"copilot_not_found"}`, out)
	assert.Empty(t, launchFilesIn(t), "no binary, no file")
	assert.NoDirExists(t, home)

	// Another tool's file under our name: kept, and the owner is told.
	home = setupPerSessionLaunch(t, writeFakeCodex(t))
	foreign := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(foreign), 0o700))
	require.NoError(t, os.WriteFile(foreign, []byte("{}"), 0o600))
	out, code = runLaunchArgs(t, "--agent", "copilot", "--workbench", "7", "--session", launchHostSession, "--json")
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

	_, err = runUserSetup(t, "--agent", "gemini")
	require.ErrorContains(t, err, "unknown --agent")
}

// launchFiles writes the launch files of the fixture's session and of one
// no row names, in the workspace's folder.
func (f *cleanupFixture) launchFiles(t *testing.T) (live, ended string) {
	t.Helper()
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	_, err = f.database.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, launchHostSession, f.session)
	require.NoError(t, err)
	dir := launchRuntimeDir(cfg)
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

	launchFilesPass(cfg, f.database, logger)
	assert.Equal(t, "session cleanup: 1 launch file(s) of ended sessions removed\n", logged.String())
	assert.NoFileExists(t, ended)
	assert.FileExists(t, live)

	require.NoError(t, f.database.Close())
	logged.Reset()
	launchFilesPass(cfg, f.database, logger)
	assert.Contains(t, logged.String(), "removing launch files failed")
	assert.NotContains(t, logged.String(), cfg.WorkspaceDir())
	assert.FileExists(t, live)
}

// Codex's answer is its own module's launch, nothing added: no session, no
// file, no notice key.
func TestLaunchArgs_CodexOutputUnchanged(t *testing.T) {
	bin := writeFakeCodex(t)
	setupLaunchArgs(t, bin, noFind(t))
	out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	want, err := codex.CodexLaunchArgs(cfg, launchArgsTestBin, 7, noFind(t))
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
