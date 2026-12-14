package transport_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/config"
	"watchtower/internal/harness/claude"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/ollama"
	"watchtower/internal/providers/transport"
)

// TestLLMTRANSPORT01_ConstructorsCoverRegistry: the one factory builds
// every registered provider and no other, so For never panics on a
// registered id (docs/features/adding-a-harness.md).
func TestLLMTRANSPORT01_ConstructorsCoverRegistry(t *testing.T) {
	if err := transport.CheckConstructors(); err != nil {
		t.Error(err)
	}
}

// An unknown or empty id is the default provider's row, as providers.ByID.
func TestFor_UnknownIsDefault(t *testing.T) {
	assert.Equal(t, "claude", transport.For("").ID)
	assert.Equal(t, "claude", transport.For("no-such-provider").ID)
	assert.Equal(t, "codex", transport.For("codex").ID)
}

// Each constructor builds its own adapter's client.
func TestFor_BuildsTheAdapter(t *testing.T) {
	cfg := &config.Config{}
	o := transport.Options{Config: cfg, Model: "m"}
	assert.IsType(t, &claude.Generator{}, transport.For("claude").NewGenerator(o))
	assert.IsType(t, &codex.CodexGenerator{}, transport.For("codex").NewGenerator(o))
	assert.IsType(t, &ollama.Generator{}, transport.For("ollama").NewGenerator(o))
	assert.IsType(t, &claude.Client{}, transport.For("claude").NewQuerier(o))
	assert.IsType(t, &codex.Client{}, transport.For("codex").NewQuerier(o))
	assert.IsType(t, &ollama.Client{}, transport.For("ollama").NewQuerier(o))
}

// The querier options reach the child's argv: the model and the read folder.
func TestNewQuerier_AppliesOptions(t *testing.T) {
	folder := t.TempDir()
	o := transport.Options{Config: &config.Config{ClaudePath: "/usr/bin/false", CodexPath: "/usr/bin/false"},
		Model: "pinned", ReadFolder: folder}
	claudeArgs := transport.For("claude").NewQuerier(o).(*claude.Client).ArgsForTest("sys", "user")
	assert.Contains(t, claudeArgs, "pinned")
	assert.True(t, slices.ContainsFunc(claudeArgs, func(a string) bool { return strings.Contains(a, "Read") }), "%v", claudeArgs)
	codexArgs := transport.For("codex").NewQuerier(o).(*codex.Client).ArgsForTest("sys", "user")
	assert.Contains(t, codexArgs, "pinned")
	assert.Contains(t, codexArgs, folder)
}

// NoMCP mounts no server although the run names a database.
func TestNewQuerier_NoMCP(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	for _, noMCP := range []bool{false, true} {
		o := transport.Options{Config: &config.Config{ClaudePath: "/usr/bin/false", CodexPath: "/usr/bin/false"}, DBPath: "/data/acme.db", NoMCP: noMCP}
		for provider, args := range map[string][]string{
			"claude": transport.For("claude").NewQuerier(o).(*claude.Client).ArgsForTest("sys", "user"),
			"codex":  transport.For("codex").NewQuerier(o).(*codex.Client).ArgsForTest("sys", "user"),
		} {
			assert.Equal(t, !noMCP, strings.Contains(strings.Join(args, " "), "/data/acme.db"), "%s noMCP=%v: %v", provider, noMCP, args)
		}
	}
}
