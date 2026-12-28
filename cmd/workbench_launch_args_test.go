package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
)

const launchArgsTestBin = "/Users/example/Library/Application Support/Watchtower/bin/watchtower"

// setupLaunchArgs points flagConfig at a temp config (codexPath as its
// codex_path when set), fixes the watchtower binary path and makes the codex
// lookup answer find.
func setupLaunchArgs(t *testing.T, codexPath string, find func() (string, error)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	body := "active_workspace: test\n"
	if codexPath != "" {
		body += "codex_path: " + codexPath + "\n"
	}
	require.NoError(t, os.WriteFile(cfgFile, []byte(body), 0o600))
	origCfg, origExe, origOverrides, origDial := flagConfig, workbenchExecutable, launchArgsOverrides, dialSessionHost
	// Never this Mac's own session host.
	dialSessionHost = func(context.Context, string) (*sessionhost.Client, error) { return nil, errors.New("no session host") }
	flagConfig = cfgFile
	workbenchExecutable = func() (string, error) { return launchArgsTestBin, nil }
	launchArgsOverrides = map[harness.ID]harness.Override{"codex": {Binary: find}}
	t.Cleanup(func() {
		flagConfig, workbenchExecutable, launchArgsOverrides, dialSessionHost = origCfg, origExe, origOverrides, origDial
	})
}

func runLaunchArgs(t *testing.T, args ...string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs(append([]string{"workbench", "launch-args"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	launchArgsFlagAgent, launchArgsFlagWorkbench, launchArgsFlagJSON = "", 0, false
	launchArgsFlagSession, launchArgsFlagRow = "", 0
	launchArgsFlagRun, launchArgsFlagOrigin = 0, "owner"
	code := 0
	if err != nil {
		code = 1
		var ec *exitCodeError
		if errors.As(err, &ec) {
			code = ec.code
		}
	}
	return out.String(), code
}

func writeFakeCodex(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "nvm bin", "codex")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte("#!/usr/bin/env node\n"), 0o755))
	return p
}

func decodeLaunchArgs(t *testing.T, out string) devpack.LaunchArgs {
	t.Helper()
	var la devpack.LaunchArgs
	require.NoError(t, json.Unmarshal([]byte(out), &la), out)
	return la
}

func noFind(t *testing.T) func() (string, error) {
	return func() (string, error) { t.Fatal("the codex lookup must not run"); return "", nil }
}

func TestLaunchArgs_CodexPathConfigWins(t *testing.T) {
	configured := writeFakeCodex(t)
	setupLaunchArgs(t, configured, noFind(t))
	out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	la := decodeLaunchArgs(t, out)
	assert.Equal(t, launchArgsTestBin, la.Binary)
	assert.Equal(t, []string{"workbench", "codex-run", "--", configured, "-c", "check_for_update_on_startup=false"}, la.Args[:6],
		"the update notice would take a typed Enter as consent to npm install")
	assert.Contains(t, la.Args, `mcp_servers.watchtower-workbench.args=["mcp","--workbench","7","--agent","codex","--config","`+flagConfig+`"]`,
		"the server reads the config file this command was given")
	assert.Contains(t, la.Args, `mcp_servers.watchtower-workbench.command="`+launchArgsTestBin+`"`)
}

func TestLaunchArgs_FallsBackToFindBinary(t *testing.T) {
	found := writeFakeCodex(t)
	setupLaunchArgs(t, "", func() (string, error) { return found, nil })
	out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	assert.Equal(t, found, decodeLaunchArgs(t, out).Args[3])

	// A codex_path that names nothing falls back too.
	setupLaunchArgs(t, "/nonexistent/codex", func() (string, error) { return found, nil })
	out, code = runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	assert.Equal(t, found, decodeLaunchArgs(t, out).Args[3])
}

func TestLaunchArgs_MissingCodexExits3WithJSON(t *testing.T) {
	// codex.FindBinary answers a bare "codex" on a miss.
	for name, find := range map[string]func() (string, error){
		"bare codex": func() (string, error) { return "codex", nil },
		"stale path": func() (string, error) { return "/nonexistent/codex", nil },
	} {
		setupLaunchArgs(t, "", find)
		out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
		assert.Equal(t, 3, code, name)
		assert.JSONEq(t, `{"error":"codex_not_found"}`, out, name)
	}
}

func TestLaunchArgs_PathPrependIsBinaryDir(t *testing.T) {
	found := writeFakeCodex(t)
	setupLaunchArgs(t, "", func() (string, error) { return found, nil })
	out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	assert.Equal(t, filepath.Dir(found), decodeLaunchArgs(t, out).PathPrepend)
}

func TestLaunchArgs_UnknownAgentIsUsageError(t *testing.T) {
	setupLaunchArgs(t, "", noFind(t))
	for _, args := range [][]string{
		{"--agent", "gemini", "--workbench", "7", "--json"},
		{"--agent", "", "--workbench", "7", "--json"},
		{"--agent", "shell", "--workbench", "7", "--json"},
		{"--agent", "Codex", "--workbench", "7", "--json"},
		{"--agent", "codex", "--json"},
		{"--agent", "codex", "--workbench", "-1", "--json"},
		{"--agent", "codex", "--workbench", "7"},
	} {
		out, code := runLaunchArgs(t, args...)
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out, args)
	}
}

func TestLaunchArgs_ClaudeAgentNotSupported(t *testing.T) {
	setupLaunchArgs(t, "", noFind(t))
	out, code := runLaunchArgs(t, "--agent", "claude", "--workbench", "7", "--json")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
}

// TestLaunchArgs_codex: the generic command answers for the one module with
// caps.launch_via_cli through its CLILauncher, with today's not-found JSON.
func TestLaunchArgs_codex(t *testing.T) {
	found := writeFakeCodex(t)
	setupLaunchArgs(t, "", func() (string, error) { return found, nil })
	out, code := runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	require.Equal(t, 0, code, out)
	la := decodeLaunchArgs(t, out)
	// Codex starts through this binary's relay, which runs the found CLI.
	require.Greater(t, len(la.Args), 4)
	assert.NotEqual(t, found, la.Binary)
	assert.Equal(t, []string{"workbench", "codex-run", "--", found}, la.Args[:4])
	assert.Equal(t, filepath.Dir(found), la.PathPrepend)

	setupLaunchArgs(t, "", func() (string, error) { return "codex", nil })
	out, code = runLaunchArgs(t, "--agent", "codex", "--workbench", "7", "--json")
	assert.Equal(t, 3, code)
	assert.JSONEq(t, `{"error":"codex_not_found"}`, out, "the reason the phone and the Kit read stays the module's own")
}

// Every module with caps.launch_via_cli answers launch-args, and no other
// module does: the Desktop calls the CLI exactly for those.
func TestLaunchArgs_EveryLaunchViaCLIModuleHasLauncher(t *testing.T) {
	for _, h := range harness.All() {
		_, ok := harness.As[harness.CLILauncher](h)
		assert.Equal(t, h.Caps().LaunchViaCLI, ok, h.ID())
	}
}

// preparedLaunchRow is a workspace database with a session of an agent that
// needs files of its own (harness.SessionPreparer), whose binary exists, and
// the arguments that launch it. HOME and the owner's config are temp folders.
func preparedLaunchRow(t *testing.T, kind string) (database *db.DB, workspace string, row int64, args []string) {
	t.Helper()
	setupLaunchArgs(t, "", noFind(t))
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	bin := writeFakeCodex(t)
	launchArgsOverrides[opencode.ID] = harness.Override{Binary: func() (string, error) { return bin, nil }}
	var path string
	database = openAgentsTestMain(t, &path)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, ?, 'acme', ?, ?)`, wb, kind, t.TempDir(), openCodeSession)
	require.NoError(t, err)
	row, err = res.LastInsertId()
	require.NoError(t, err)
	return database, filepath.Dir(path), row, []string{"--agent", string(opencode.ID), "--workbench", strconv.FormatInt(wb, 10), "--json"}
}

const openCodeSession = "ses_0123456789ABCDEFGHIJKLMNOP"

// --row writes the session's files for the id the row holds and answers its
// environment, which marks the run once the session host starts it. The row is
// only read: the state of a run that is live, or wins the race, stays. A
// second launch answers the same.
func TestLaunchArgs_PrepareEnvForRow(t *testing.T) {
	database, ws, row, args := preparedLaunchRow(t, string(opencode.ID))
	before, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	args = append(args, "--row", strconv.FormatInt(row, 10))
	dir := filepath.Join(ws, "sessions", strconv.FormatInt(row, 10), string(opencode.ID))
	// The owner's config folder named in the login profile only is read;
	// the folder's Watchtower skills are named.
	owner := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(owner, "opencode.json"), []byte(`{"model":"acme/m1"}`), 0o600))
	orig := loginShellEnv
	loginShellEnv = func() map[string]string { return map[string]string{"OPENCODE_CONFIG_DIR": owner} }
	t.Cleanup(func() { loginShellEnv = orig })
	skills := filepath.Join(before.FolderPath, ".agents", "skills")
	require.NoError(t, os.MkdirAll(skills, 0o755))
	for range 2 {
		require.NoError(t, database.RecordHookPluginHeartbeat(row, before.WorkbenchID.Int64, openCodeSession, time.Now(), ""))
		require.False(t, silentPlugin(t, database, row))
		out, code := runLaunchArgs(t, args...)
		require.Equal(t, 0, code, out)
		assert.False(t, silentPlugin(t, database, row), "a launch that may be refused writes nothing")
		la := decodeLaunchArgs(t, out)
		assert.Equal(t, []string{harness.LaunchExportsEnv + "=export OPENCODE_CONFIG_DIR='" + dir +
			"' WATCHTOWER_SESSION_ID='" + openCodeSession + "'; " + sessionagent.ShellQuote(launchArgsTestBin) +
			" workbench run-started --row " + strconv.FormatInt(row, 10) + " --session '" + openCodeSession + "' --db " +
			sessionagent.ShellQuote(filepath.Join(ws, "watchtower.db")) + " || exit 119"}, la.Env)
		assert.Equal(t, "-s", la.SessionFlag)
		assert.Equal(t, "-p", la.PromptFlag)
	}
	data, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	require.NoError(t, err)
	assert.Contains(t, string(data), launchArgsTestBin, "the workbench server runs the watchtower binary")
	var cfg struct {
		Model  string   `json:"model"`
		Skills []string `json:"skills"`
	}
	require.NoError(t, json.Unmarshal(data, &cfg))
	assert.Equal(t, "acme/m1", cfg.Model)
	assert.Equal(t, []string{skills}, cfg.Skills)
	after, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// Files that cannot be written, a row that is not there and a row of another
// agent or workbench are exit 1 with the reason the Desktop reads, and write
// nothing.
func TestLaunchArgs_PrepareFailureExits1(t *testing.T) {
	refused := func(t *testing.T, args ...string) {
		t.Helper()
		out, code := runLaunchArgs(t, args...)
		assert.Equal(t, 1, code, args)
		assert.JSONEq(t, `{"error":"prepare_failed"}`, out, args)
	}
	t.Run("the folder cannot be made", func(t *testing.T) {
		_, ws, row, args := preparedLaunchRow(t, string(opencode.ID))
		require.NoError(t, os.WriteFile(filepath.Join(ws, "sessions"), nil, 0o600))
		refused(t, append(args, "--row", strconv.FormatInt(row, 10))...)
	})
	t.Run("another row", func(t *testing.T) {
		_, ws, row, args := preparedLaunchRow(t, "claude")
		refused(t, append(args, "--row", strconv.FormatInt(row, 10))...)
		refused(t, append(args, "--row", "999")...)
		assert.NoDirExists(t, filepath.Join(ws, "sessions"))
	})
	t.Run("another workbench", func(t *testing.T) {
		_, ws, row, _ := preparedLaunchRow(t, string(opencode.ID))
		refused(t, "--agent", string(opencode.ID), "--workbench", "77", "--json", "--row", strconv.FormatInt(row, 10))
		assert.NoDirExists(t, filepath.Join(ws, "sessions"))
	})
}

// An agent with session files of its own is not launched without its row: it
// would run without the workbench's tools and plugin.
func TestLaunchArgs_PreparedAgentNeedsRow(t *testing.T) {
	_, ws, _, args := preparedLaunchRow(t, string(opencode.ID))
	out, code := runLaunchArgs(t, args...)
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.NoDirExists(t, filepath.Join(ws, "sessions"))
}

// hold_prompt is there only for a row an arming covers or one that still
// holds a prompt.
func TestLaunchArgs_HoldPrompt(t *testing.T) {
	database, _, row, args := preparedLaunchRow(t, string(opencode.ID))
	args = append(args, "--row", strconv.FormatInt(row, 10))
	hold := func(want bool) {
		t.Helper()
		out, code := runLaunchArgs(t, args...)
		require.Equal(t, 0, code, out)
		assert.Equal(t, want, strings.Contains(strings.ReplaceAll(out, " ", ""), `"hold_prompt":true`), out)
	}
	hold(false)
	_, err := database.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: row, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(t, err)
	hold(true)
	_, err = database.DeleteWatchmanArming("session", row)
	require.NoError(t, err)
	hold(false)
	_, err = database.HoldPrompt(t.Context(), row, "", "Fix the login")
	require.NoError(t, err)
	hold(true)
}
