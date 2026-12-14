package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// configSetFile runs `config set key value` against a fresh config.yaml and
// returns the file's keys plus the command's stderr.
func configSetFile(t *testing.T, key, value string) (*viper.Viper, string) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\n"), 0o600))
	old := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = old })

	var out, errOut bytes.Buffer
	configSetCmd.SetOut(&out)
	configSetCmd.SetErr(&errOut)
	t.Cleanup(func() { configSetCmd.SetOut(nil); configSetCmd.SetErr(nil) })
	require.NoError(t, configSetCmd.RunE(configSetCmd, []string{key, value}))

	v := viper.New()
	v.SetConfigFile(configPath)
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadInConfig())
	return v, errOut.String()
}

// Until Task 10 moves the Desktop to agents.<id>.path, `config set` writes
// exactly the key it is given: the legacy spelling never creates the new key
// (which would then win over the Desktop's later edits), and the new
// spelling never touches the legacy key.
func TestConfigSet_AgentPathWritesOnlyItsKey(t *testing.T) {
	v, stderr := configSetFile(t, "claude_path", "/opt/claude")
	assert.Equal(t, "/opt/claude", v.GetString("claude_path"))
	assert.False(t, v.InConfig("agents"), "config set claude_path wrote agents.*")
	assert.Empty(t, stderr)

	v, _ = configSetFile(t, "codex_path", "/opt/codex")
	assert.Equal(t, "/opt/codex", v.GetString("codex_path"))
	assert.False(t, v.InConfig("agents"), "config set codex_path wrote agents.*")

	v, stderr = configSetFile(t, "agents.claude.path", "/opt/pinned")
	assert.Equal(t, "/opt/pinned", v.GetString("agents.claude.path"))
	assert.False(t, v.InConfig("claude_path"), "config set agents.claude.path wrote claude_path")
	assert.Empty(t, stderr, "agents.<id>.path is a recognized key")

	_, stderr = configSetFile(t, "agents.claude.pth", "/opt/typo")
	assert.Contains(t, stderr, "is not a recognized config key")

	_, stderr = configSetFile(t, "ai.fallback.peers", "claude,codex")
	assert.Empty(t, stderr, "ai.fallback.peers is a recognized key")
}
