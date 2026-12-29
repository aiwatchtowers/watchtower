package cmd

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// personalTargetTools are the three writes `mcp --targets` adds to the plain
// read tools (spec 2026-12-20-personal-target-hierarchy).
var personalTargetTools = []string{"create_personal_targets", "update_personal_target", "delete_personal_target"}

// `watchtower mcp --targets` mounts exactly what plain `watchtower mcp`
// mounts, plus the three personal target writes and get_action — no other
// write tool, no chat-only read, no workbench tool.
func TestAgent08_TargetsModeMountsExactSet(t *testing.T) {
	resetMCPFlags(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}

	plainDB := openMCPTestDB(t)
	plainOpts, err := mcpModeOptions(cfg, plainDB, "", nil)
	require.NoError(t, err)
	plain, _ := localToolNames(t, plainDB, plainOpts)
	require.True(t, plain["list_targets"], "the plain surface has its read tools")

	mcpFlagTargets = true
	database := openMCPTestDB(t)
	opts, err := mcpModeOptions(cfg, database, "", nil)
	require.NoError(t, err)
	got, _ := localToolNames(t, database, opts)

	want := maps.Clone(plain)
	for _, n := range append(slices.Clone(personalTargetTools), "get_action") {
		want[n] = true
	}
	assert.ElementsMatch(t, slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(got)))
}

// --targets runs alone: never next to the chat, workbench or automation
// flags (checked before the database is touched), nor --connect.
func TestAgent08_TargetsFlagRefusedWith(t *testing.T) {
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	for name, set := range map[string]func(){
		"--chat":                  func() { mcpFlagChat = true },
		"--workbench":             func() { mcpFlagWorkbench = 7 },
		"--surface":               func() { mcpFlagSurface = "target" },
		"--conversation":          func() { mcpFlagConversation = 3 },
		"--turn":                  func() { mcpFlagTurn = "t1" },
		"--turn-file":             func() { mcpFlagTurnFile = "/nonexistent/turn" },
		"--context-type":          func() { mcpFlagContextType = "target" },
		"--context-id":            func() { mcpFlagContextID = "1" },
		"--chat-project":          func() { mcpFlagChatProject = 2 },
		"--chat-workbench":        func() { mcpFlagChatWorkbench = 2 },
		"--chat-browser":          func() { mcpFlagChatBrowser = true },
		"--connect-browser":       func() { mcpFlagConnectBrowser = true },
		"--agent":                 func() { mcpFlagAgent = "codex" },
		"--automation-run":        func() { mcpFlagAutomationRun = 3 },
		"--automation-tools":      func() { mcpFlagAutomationTools = []string{"a"} },
		"--automation-ready-file": func() { mcpFlagAutomationReadyFile = "/nonexistent/ready" },
	} {
		t.Run(name, func(t *testing.T) {
			resetMCPFlags(t)
			database := openMCPTestDB(t)
			mcpFlagTargets = true
			set()
			_, err := mcpModeOptions(cfg, database, "", nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "--targets runs alone")
			assert.Contains(t, err.Error(), name)
			_, err = database.Exec(`INSERT INTO projects (name, folder_path) VALUES ('x', '/tmp/x')`)
			assert.NoError(t, err, "refused before any connection setting: the test database is still writable")
		})
	}

	t.Setenv(connectwire.SocketEnv, "")
	t.Setenv(connectwire.TokenEnv, "")
	_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--connect", "slack", "--targets")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--connect runs alone")
	assert.Contains(t, err.Error(), "--targets")
}

// Every `mcp --targets` process is its own Approve all group: two servers
// bind their proposals to two different random connection ids, on the
// targets surface with context mcp_targets, no conversation; the client's
// name from `initialize` is stored for the card.
func TestAgent08_TargetsModeBindsOneConnectionPerServer(t *testing.T) {
	resetMCPFlags(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	database := openMCPTestDB(t)
	mcpFlagTargets = true

	for _, text := range []string{"First", "Second"} {
		opts, err := mcpModeOptions(cfg, database, "", nil)
		require.NoError(t, err)
		_, ls := localToolNames(t, database, opts)
		out, isErr, err := ls.Call(context.Background(), "create_personal_targets", map[string]any{
			"items": []any{map[string]any{"text": text}}, "reason": "grouping",
		})
		require.NoError(t, err)
		require.False(t, isErr, out)
	}

	rows, err := database.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		assert.Equal(t, tools.TargetsSurface, row.Surface)
		assert.Equal(t, "mcp_targets", row.ContextType)
		assert.Zero(t, row.ConversationID)
		assert.Equal(t, "pending", row.Status, "a personal target change waits for the owner's Approve")
		assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, row.ContextID)
		var args struct {
			Client string `json:"client"`
		}
		require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &args))
		assert.Equal(t, "watchtower-cli", args.Client, "the initialize clientInfo.name of the connection")
	}
	assert.NotEqual(t, rows[0].ContextID, rows[1].ContextID, "two servers, two connection ids")
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM targets`).Scan(&n))
	assert.Zero(t, n, "proposing writes no target")
}

// `integrate claude-code` registers the --targets server beside the plain
// one, and `integrate remove` takes both out.
func TestAgent08_IntegrateRegistersAndRemovesTargetsServer(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	fake := filepath.Join(dir, "claude-resolved")
	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\necho \"$*\" >> '"+argsFile+"'\n"), 0o755))
	prev := claudeFindBinary
	t.Cleanup(func() { claudeFindBinary = prev })
	claudeFindBinary = func() string { return fake }
	t.Setenv("PATH", t.TempDir())
	bin, err := os.Executable()
	require.NoError(t, err)

	captureStdout(t, func() { require.NoError(t, registerMCPWithClaudeCode()) })
	got, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"mcp add watchtower -- " + bin + " mcp",
		"mcp add watchtower-targets -- " + bin + " mcp --targets",
	}, strings.Split(strings.TrimSpace(string(got)), "\n"))

	require.NoError(t, os.Remove(argsFile))
	captureStdout(t, func() { require.NoError(t, unregisterUserMCP()) })
	got, err = os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.Equal(t, []string{"mcp remove watchtower", "mcp remove watchtower-targets"},
		strings.Split(strings.TrimSpace(string(got)), "\n"))
}

// `integrate remove` on an install from before watchtower-targets existed:
// claude answers "no such server" for it, which reads as already removed —
// never as a failed unregistration — while a real failure is still reported.
func TestAgent08_IntegrateRemoveTreatsAMissingTargetsServerAsRemoved(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "claude-resolved")
	script := "#!/bin/sh\n" +
		"if [ \"$3\" = watchtower-targets ]; then echo 'No MCP server named \"watchtower-targets\". Configured servers: watchtower'; exit 1; fi\n" +
		"if [ \"$3\" = watchtower ]; then echo 'permission denied'; exit 1; fi\n"
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o755))
	prev := claudeFindBinary
	t.Cleanup(func() { claudeFindBinary = prev })
	claudeFindBinary = func() string { return fake }
	t.Setenv("PATH", t.TempDir())

	out := captureStdout(t, func() { require.NoError(t, unregisterUserMCP()) })
	assert.Contains(t, out, "MCP server watchtower-targets was not registered.")
	assert.NotContains(t, out, "Could not unregister the MCP server watchtower-targets")
	assert.Contains(t, out, "Could not unregister the MCP server watchtower ", "a real failure is still reported")

	older := strings.Replace(script, "No MCP server named \"watchtower-targets\"", "No MCP server found with name: watchtower-targets", 1)
	require.NotEqual(t, script, older)
	require.NoError(t, os.WriteFile(fake, []byte(older), 0o755))
	out = captureStdout(t, func() { require.NoError(t, unregisterUserMCP()) })
	assert.Contains(t, out, "MCP server watchtower-targets was not registered.", "the older CLI's wording")
	assert.Contains(t, out, "Could not unregister the MCP server watchtower ", "permission denied is a failure")
}
