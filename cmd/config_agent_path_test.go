package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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

// config set ai.fallback.peers refuses an entry no provider knows and
// writes nothing; a list of known providers is written.
func TestConfigSetFallbackPeersRefusesUnknown(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	const before = "active_workspace: test\n"
	require.NoError(t, os.WriteFile(configPath, []byte(before), 0o600))
	old := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = old })
	var out, errOut bytes.Buffer
	configSetCmd.SetOut(&out)
	configSetCmd.SetErr(&errOut)
	t.Cleanup(func() { configSetCmd.SetOut(nil); configSetCmd.SetErr(nil) })

	err := configSetCmd.RunE(configSetCmd, []string{"ai.fallback.peers", "claude, nosuch ,codex"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown AI provider "nosuch"`)
	assert.Contains(t, err.Error(), "nothing was written")
	got, rerr := os.ReadFile(configPath)
	require.NoError(t, rerr)
	assert.Equal(t, before, string(got))

	v, _ := configSetFile(t, "ai.fallback.peers", "claude,codex,ollama")
	assert.Equal(t, []string{"claude", "codex", "ollama"}, v.GetStringSlice("ai.fallback.peers"))
}

// config set ai.fallback.peers refuses a list that would break the enabled
// fallback pair, naming the way out; with fallback off it writes.
func TestConfigSetFallbackPeersKeepsEnabledPair(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	const before = "active_workspace: test\nai:\n  provider: claude\n  fallback:\n    enabled: true\n    provider: codex\n"
	require.NoError(t, os.WriteFile(configPath, []byte(before), 0o600))
	old := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = old })
	var out, errOut bytes.Buffer
	configSetCmd.SetOut(&out)
	configSetCmd.SetErr(&errOut)
	t.Cleanup(func() { configSetCmd.SetOut(nil); configSetCmd.SetErr(nil) })

	err := configSetCmd.RunE(configSetCmd, []string{"ai.fallback.peers", "claude"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disable fallback")
	assert.Contains(t, err.Error(), "change the reserve")
	assert.Contains(t, err.Error(), "nothing was written")
	got, rerr := os.ReadFile(configPath)
	require.NoError(t, rerr)
	assert.Equal(t, before, string(got))

	require.NoError(t, configSetCmd.RunE(configSetCmd, []string{"ai.fallback.peers", "claude,codex,ollama"}), "a list that keeps the pair")
	require.NoError(t, configSetCmd.RunE(configSetCmd, []string{"ai.fallback.enabled", "false"}))
	require.NoError(t, configSetCmd.RunE(configSetCmd, []string{"ai.fallback.peers", "claude"}), "fallback off: any known list")
}

// The pair check reads the staged file under the write lock: an env
// override that turns fallback off at Load does not hide it, it covers the
// other keys of the pair, and an unrelated key still saves on a broken file.
func TestConfigSetFallbackPairJudgedOnStagedFile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	const before = "active_workspace: test\nai:\n  provider: claude\n  fallback:\n    enabled: true\n    provider: ollama\n    peers: [claude, ollama]\n"
	require.NoError(t, os.WriteFile(configPath, []byte(before), 0o600))
	t.Setenv("WATCHTOWER_AI_FALLBACK_ENABLED", "false")
	old := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = old })
	var out, errOut bytes.Buffer
	configSetCmd.SetOut(&out)
	configSetCmd.SetErr(&errOut)
	t.Cleanup(func() { configSetCmd.SetOut(nil); configSetCmd.SetErr(nil) })

	for _, kv := range [][2]string{{"ai.fallback.peers", "claude"}, {"ai.fallback.provider", "codex"}} {
		err := configSetCmd.RunE(configSetCmd, kv[:])
		require.Error(t, err, "%s despite the env override", kv[0])
		assert.Contains(t, err.Error(), "disable fallback")
		assert.Contains(t, err.Error(), "nothing was written")
		got, rerr := os.ReadFile(configPath)
		require.NoError(t, rerr)
		assert.Equal(t, before, string(got))
	}

	// A file already broken (written by hand) still takes unrelated keys.
	broken := strings.Replace(before, "provider: ollama", "provider: codex", 1)
	require.NoError(t, os.WriteFile(configPath, []byte(broken), 0o600))
	require.NoError(t, configSetCmd.RunE(configSetCmd, []string{"ai.models.light", "light-model"}))
}
