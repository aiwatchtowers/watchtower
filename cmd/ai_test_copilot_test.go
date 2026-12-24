package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/policy/policytest"
)

// acpCLI is a fake `copilot --acp` that logs its COPILOT_HOME, then answers
// one turn. It ends with its stdin.
func acpCLI(t *testing.T, dir, name string) (bin, log string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	bin, log = filepath.Join(dir, name), filepath.Join(dir, "launches")
	script := `#!/bin/sh
echo "$COPILOT_HOME" >> '` + log + `'
echo prompt > "$COPILOT_HOME/session-store.db"
while IFS= read -r line; do
id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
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
// or on PATH.
func TestAITestCLIPathOfAModuleProvider(t *testing.T) {
	for name, workspace := range map[string]string{"workspace": "active_workspace: acme\n"} {
		t.Run(name, func(t *testing.T) {
			policytest.Set(t, nil)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("COPILOT_HOME", "")
			// The lookup finds this one before any CLI installed on the machine,
			// so a broken override never starts a real one.
			saved, savedLog := acpCLI(t, filepath.Join(home, ".local", "bin"), "copilot")
			bin, log := acpCLI(t, t.TempDir(), "other-copilot")
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(cfg, []byte(workspace+"agents: {copilot: {path: "+saved+"}}\nai: {provider: claude}\n"), 0o600))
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
		})
	}
}
