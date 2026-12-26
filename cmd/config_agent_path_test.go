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

// configSetIn runs `config set key value` against configPath and returns
// the file's keys plus the command's stdout.
func configSetIn(t *testing.T, configPath, key, value string) (*viper.Viper, string) {
	t.Helper()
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
	return v, out.String()
}

// Task 10 (#2850): the legacy spelling writes agents.<id>.path, the key Go
// reads first, and says so; the legacy key itself is left as it was (P3).
// The new spelling writes exactly itself.
func TestConfigSet_AgentPathWritesTheNewKey(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\nclaude_path: /old/claude\n"), 0o600))
	v, out := configSetIn(t, configPath, "claude_path", "/opt/claude")
	assert.Equal(t, "/opt/claude", v.GetString("agents.claude.path"))
	assert.Equal(t, "/old/claude", v.GetString("claude_path"), "the legacy key is kept as it was")
	assert.Contains(t, out, "agents.claude.path")

	v, out = configSetIn(t, configPath, "CODEX_PATH", "/opt/codex")
	assert.Equal(t, "/opt/codex", v.GetString("agents.codex.path"))
	assert.False(t, v.InConfig("codex_path"), "config set codex_path wrote codex_path")
	assert.Contains(t, out, "agents.codex.path")

	// A path that looks like a number or a bool stays a string.
	v, _ = configSetIn(t, configPath, "codex_path", "123")
	assert.Equal(t, "123", v.Get("agents.codex.path"))

	v, stderr := configSetFile(t, "agents.claude.path", "/opt/pinned")
	assert.Equal(t, "/opt/pinned", v.GetString("agents.claude.path"))
	assert.False(t, v.InConfig("claude_path"), "config set agents.claude.path wrote claude_path")
	assert.Empty(t, stderr, "agents.<id>.path is a recognized key")

	_, stderr = configSetFile(t, "codex_path", "/opt/codex")
	assert.Empty(t, stderr, "codex_path is a recognized key")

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

// config set claude_path|codex_path (or agents.<id>.path) refuses, under the
// write lock, a file whose agents or agents.<id> is there and no mapping:
// writing would replace the owner's node. A null one is an absent mapping.
func TestConfigSet_AgentPathRefusesANonMappingParent(t *testing.T) {
	old := flagConfig
	t.Cleanup(func() { flagConfig = old })
	for _, body := range []string{"agents: oops\n", "agents:\n  claude: /opt/claude\n", "agents:\n  - claude\n"} {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		before := "active_workspace: test\n" + body
		require.NoError(t, os.WriteFile(configPath, []byte(before), 0o600))
		flagConfig = configPath
		for _, key := range []string{"claude_path", "agents.claude.path"} {
			err := configSetCmd.RunE(configSetCmd, []string{key, "/opt/new"})
			require.Error(t, err, "%s over %q", key, body)
			assert.Contains(t, err.Error(), "not a mapping")
			got, readErr := os.ReadFile(configPath)
			require.NoError(t, readErr)
			assert.Equal(t, before, string(got), "nothing was written")
		}
	}

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\nagents:\n  claude:\n"), 0o600))
	v, _ := configSetIn(t, configPath, "claude_path", "/opt/new")
	assert.Equal(t, "/opt/new", v.GetString("agents.claude.path"), "a null agents.claude is an absent mapping")
}
