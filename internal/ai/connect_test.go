package ai

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/connectwire"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files")

// connectClient is a connect run's client: the watchtower server in
// connect mode with the run's socket and token passed through, and no
// built-in tool.
func connectClient() *Client {
	c := NewClient("sonnet", "/tmp/wt.db", "")
	c.SetMCPArgs([]string{"--connect", "slack"})
	c.SetMCPEnvVars([]string{connectwire.SocketEnv, connectwire.TokenEnv})
	c.SetNoBuiltinTools(true)
	return c
}

// TestClaudeArgs_NoBuiltinTools: a connect run sees the watchtower server's
// tools only. The argv is pinned in testdata/connect_argv.golden (-update
// rewrites it); a default client keeps today's built-in.
func TestClaudeArgs_NoBuiltinTools(t *testing.T) {
	t.Setenv(connectwire.SocketEnv, "/tmp/connect.sock")
	t.Setenv(connectwire.TokenEnv, "tok-sample")

	args, _, _ := connectClient().buildArgs("sys", "hi", "stream-json")
	assert.Empty(t, flagValue(t, args, "--tools"), "no built-in, ToolSearch included")
	assert.Equal(t, "mcp__watchtower", flagValue(t, args, "--allowedTools"))
	assert.Contains(t, args, "--strict-mcp-config")
	assert.True(t, slices.Contains(strings.Split(flagValue(t, args, "--disallowedTools"), ","), "Bash"))

	golden := strings.Join(args, "\n") + "\n"
	path := filepath.Join("testdata", "connect_argv.golden")
	if *updateGolden {
		require.NoError(t, os.WriteFile(path, []byte(golden), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run with -update")
	assert.Equal(t, string(want), golden)

	def, _, _ := NewClient("sonnet", "/tmp/wt.db", "").buildArgs("sys", "hi", "stream-json")
	assert.Equal(t, legacyChatBuiltinTools, flagValue(t, def, "--tools"))
}

// TestChatMCPConfig_EnvVarsCopied: the named variables reach the
// watchtower server's env; an unset or empty one is left out, and none at
// all leaves the entry without env.
func TestChatMCPConfig_EnvVarsCopied(t *testing.T) {
	t.Setenv(connectwire.SocketEnv, "/tmp/connect.sock")
	t.Setenv(connectwire.TokenEnv, "")
	t.Setenv("WATCHTOWER_TEST_ABSENT", "x")
	require.NoError(t, os.Unsetenv("WATCHTOWER_TEST_ABSENT"))

	c := NewClient("m", "/tmp/wt.db", "")
	c.SetMCPArgs([]string{"--connect", "slack"})
	c.SetMCPEnvVars([]string{connectwire.SocketEnv, connectwire.TokenEnv, "WATCHTOWER_TEST_ABSENT"})
	var cfg struct {
		MCPServers map[string]struct {
			Args []string          `json:"args"`
			Env  map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(c.buildMCPConfig()), &cfg))
	assert.Equal(t, map[string]string{connectwire.SocketEnv: "/tmp/connect.sock"}, cfg.MCPServers["watchtower"].Env)
	assert.Equal(t, []string{"mcp", "--db-path", "/tmp/wt.db", "--connect", "slack"}, cfg.MCPServers["watchtower"].Args)

	assert.NotContains(t, ChatMCPConfig("/tmp/wt.db", nil, nil), `"env"`)
}

// TestBuildArgs_ConnectTokenNeverInArgv: the run token is copied into the
// config, and the config then travels over the /dev/fd pipe, never argv.
func TestBuildArgs_ConnectTokenNeverInArgv(t *testing.T) {
	t.Setenv(connectwire.SocketEnv, "/tmp/connect.sock")
	t.Setenv(connectwire.TokenEnv, "tok-sample")
	args, _, payloads := connectClient().buildArgs("sys", "hi", "stream-json")
	for _, a := range args {
		assert.NotContains(t, a, "tok-sample")
	}
	assert.True(t, strings.HasPrefix(flagValue(t, args, "--mcp-config"), "/dev/fd/"))
	var cfg struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(payloadFor(t, args, payloads, "--mcp-config")), &cfg))
	assert.Equal(t, "tok-sample", cfg.MCPServers["watchtower"].Env[connectwire.TokenEnv])
}
