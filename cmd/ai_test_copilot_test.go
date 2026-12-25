package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/providers/transport"
)

// acpCLI is a fake `copilot --acp` that logs its COPILOT_HOME, then answers
// one turn; it only marks our MCP server as started. It ends with its stdin.
func acpCLI(t *testing.T, dir, name string) (bin, log string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	bin, log = filepath.Join(dir, name), filepath.Join(dir, "launches")
	script := `#!/bin/sh
echo "$COPILOT_HOME" >> '` + log + `'
echo prompt > "$COPILOT_HOME/session-store.db"
while IFS= read -r line; do
printf '%s\n' "$line" >> '` + log + `.requests'
id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
ready=$(printf '%s' "$line" | sed -n 's/.*"--ready-file","\([^"]*\)".*/\1/p')
if [ -n "$ready" ]; then : > "$ready"; fi
case "$line" in
*'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{}}}\n' "$id" ;;
*'"method":"session/new"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"s","configOptions":[{"type":"select","id":"allow_all","name":"Permissions","currentValue":"off","options":[{"value":"off","name":"Manual"}]}]}}\n' "$id" ;;
*'"method":"session/prompt"'*)
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ok"}}}}'
printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id" ;;
esac; done
`
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o700))
	return bin, log
}

// `ai test --cli-path` starts exactly that binary, not the one in the config
// or on PATH; before `workspace init` too, as onboarding does.
func TestAITestCLIPathOfAModuleProvider(t *testing.T) {
	const workspace = "active_workspace: acme\n"
	for name, tc := range map[string]struct {
		workspace string
		relative  bool
	}{
		"workspace": {workspace: workspace}, "before a workspace": {}, "a relative path": {workspace: workspace, relative: true},
	} {
		t.Run(name, func(t *testing.T) {
			policytest.Set(t, nil)
			home, temp := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("COPILOT_HOME", "")
			t.Setenv("TMPDIR", temp)
			// The lookup finds this one before any CLI installed on the machine,
			// so a broken override never starts a real one.
			saved, savedLog := acpCLI(t, filepath.Join(home, ".local", "bin"), "copilot")
			bin, log := acpCLI(t, t.TempDir(), "other-copilot")
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(cfg, []byte(tc.workspace+"agents: {copilot: {path: "+saved+"}}\nai: {provider: claude}\n"), 0o600))
			if tc.relative {
				wd, err := os.Getwd()
				require.NoError(t, err)
				bin, err = filepath.Rel(wd, bin)
				require.NoError(t, err)
			}
			p := startCLI(t, "--config", cfg, "--provider", "copilot", "ai", "test", "--cli-path", bin)
			var lines []string
			for line := range p.lines {
				lines = append(lines, line)
			}
			require.NoError(t, p.wait())
			var result map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.Join(lines, "\n")), &result))
			require.Equal(t, true, result["ok"], "%v", result)
			require.NoFileExists(t, savedLog)
			launches, err := os.ReadFile(log)
			require.NoError(t, err)
			used := strings.TrimSpace(string(launches))
			require.NotEmpty(t, used, "a home of its own")
			require.NoDirExists(t, used)
			left, err := os.ReadDir(temp)
			require.NoError(t, err)
			require.Empty(t, left, "nothing of the test stays")
		})
	}
}

// Copilot runs our tools without asking (its --allow-tool), so the owner's
// card must come from our own server, as with the other providers: the chat's
// server gets the same arguments, and a write tool only files a proposal.
func TestCopilotChatWriteToolsOnlyPropose(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COPILOT_HOME", "")
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	bin, log := acpCLI(t, t.TempDir(), "copilot")
	wasConfig := flagConfig
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: acme\n"), 0o600))
	aiFlagSurface, aiFlagConversation, aiFlagTurn = "main", 7, "t1"
	t.Cleanup(func() { flagConfig, aiFlagSurface, aiFlagConversation, aiFlagTurn = wasConfig, "main", 0, "" })
	cfg := &config.Config{ActiveWorkspace: "acme"}
	cfg.Agents = map[string]config.AgentConfig{"copilot": {Path: bin}}
	q := transport.For("copilot").NewQuerier(transport.Options{Config: cfg, DBPath: dbPath, MCPArgs: chatMCPArgs()})
	_, _, err = q.QuerySync(aiconsent.WithOwnerStarted(context.Background()), "", "hi", "")
	require.NoError(t, err)

	requests, err := os.ReadFile(log + ".requests")
	require.NoError(t, err)
	var opened struct {
		Method string
		Params struct{ McpServers []struct{ Args []string } }
	}
	for line := range strings.Lines(string(requests)) {
		if strings.Contains(line, `"session/new"`) {
			require.NoError(t, json.Unmarshal([]byte(line), &opened))
		}
	}
	require.Len(t, opened.Params.McpServers, 1)
	args := opened.Params.McpServers[0].Args
	last := len(args) - 1
	require.Equal(t, append(append([]string{"mcp", "--db-path", dbPath}, chatMCPArgs()...), "--ready-file"), args[:last])

	// The call's folder is gone with the call.
	ready := filepath.Join(t.TempDir(), "ready")
	args[last] = ready
	server := startCLI(t, args...)
	for _, line := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_target","arguments":{"text":"Call A","reason":"owner asked"}}}`,
	} {
		_, err := server.stdin.Write([]byte(line + "\n"))
		require.NoError(t, err)
	}
	reply := ""
	for line := range server.lines {
		if strings.Contains(line, `"id":2`) {
			reply = line
			break
		}
	}
	require.Contains(t, reply, `do not claim it is done`)
	require.FileExists(t, ready)
	actions, err := database.ListAgentActions(db.AgentActionFilter{ConversationID: 7})
	require.NoError(t, err)
	require.Len(t, actions, 1)
	require.Equal(t, "create_target", actions[0].Tool)
	require.Equal(t, "pending", actions[0].Status)
	var targets int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM targets`).Scan(&targets))
	require.Zero(t, targets)
}
