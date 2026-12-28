package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/externalmcp"
	"watchtower/internal/harness/codex"
	"watchtower/internal/providers"
	"watchtower/internal/providers/transport"
	"watchtower/internal/tools"
)

func TestCliGeneratorProviderSwitch(t *testing.T) {
	tests := []struct {
		provider string
		wantType string
	}{
		{"claude", "*digest.ClaudeGenerator"},
		{"codex", "*codex.CodexGenerator"},
		{"ollama", "*ollama.Generator"},
		{"", "*digest.ClaudeGenerator"},
		{"unknown", "cmd.refusedProvider"},
	}
	for _, tt := range tests {
		t.Run("gen/"+tt.provider, func(t *testing.T) {
			cfg := &config.Config{AI: config.AIConfig{Provider: tt.provider}}
			if got := guardedType(t, cliGenerator(cfg)); got != tt.wantType {
				t.Errorf("cliGenerator(%q) guards %s, want %s", tt.provider, got, tt.wantType)
			}
		})
	}
}

// guardedType is the type of the generator inside the ai.local_only guard
// (inside its sendingGenerator, if it has one), which must be the outermost one,
// also with the switch off.
func guardedType(t *testing.T, gen digest.Generator) string {
	t.Helper()
	if got := fmt.Sprintf("%T", gen); got != "localonly.guard" {
		t.Fatalf("generator = %s, want localonly.guard", got)
	}
	inner := reflect.ValueOf(gen).FieldByName("cloud").Elem()
	if inner.Type() == reflect.TypeFor[sendingGenerator]() { // the one-off commands' leaf
		inner = inner.FieldByName("inner").Elem()
	}
	return inner.Type().String()
}

// A time limit around the guard would turn a wait that comes back late into a
// plain timeout, and would cut a local call; both limits belong inside.
func TestCliGenerators_TimeLimitIsInsideTheGuard(t *testing.T) {
	cfg := &config.Config{AI: config.AIConfig{Provider: "claude"}}
	for name, gen := range map[string]digest.Generator{
		"bounded": cliBoundedGenerator(cfg), "authoring": automationsAuthoringGenerator(cfg),
	} {
		assert.Equal(t, "*digest.timeoutGenerator", guardedType(t, gen), name)
		limit, ok := digest.CallTimeout(gen)
		assert.True(t, ok, name)
		assert.Equal(t, digest.DaemonAICallTimeout, limit, name)
	}
}

func TestNewAIClientProviderSwitch(t *testing.T) {
	tests := []struct {
		provider string
		wantType string
	}{
		{"claude", "*ai.Client"},
		{"codex", "*codex.Client"},
		{"ollama", "*ollama.Client"},
		{"", "*ai.Client"},
		{"unknown", "cmd.refusedProvider"},
	}
	for _, tt := range tests {
		t.Run("client/"+tt.provider, func(t *testing.T) {
			cfg := &config.Config{AI: config.AIConfig{Provider: tt.provider}}
			if got := fmt.Sprintf("%T", newAIClient(cfg, "")); got != tt.wantType {
				t.Errorf("newAIClient(%q) = %s, want %s", tt.provider, got, tt.wantType)
			}
		})
	}
}

// An unknown provider is a configuration error, never permission to send
// the owner's request to Claude. Both factories must refuse before spawn.
func TestUnknownProviderFactoriesRefuseCalls(t *testing.T) {
	cfg := &config.Config{AI: config.AIConfig{Provider: "unknown"}}
	text, usage, sessionID, err := cliGenerator(cfg).Generate(context.Background(), "system", "request", "")
	require.EqualError(t, err, `unknown AI provider "unknown"`)
	assert.Empty(t, text)
	assert.Nil(t, usage)
	assert.Empty(t, sessionID)

	answer, clientUsage, err := newAIClient(cfg, "").QuerySync(context.Background(), "system", "request", "")
	require.EqualError(t, err, `unknown AI provider "unknown"`)
	assert.Empty(t, answer)
	assert.Nil(t, clientUsage)
}

// Runtime B: the ollama provider on a tool-bearing chat surface (--tools chat)
// is wired to the in-process agent loop; without it, the plain ollama client.
func TestNewQueryClientOllamaToolWiring(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "t.db")
	cfg := &config.Config{AI: config.AIConfig{Provider: "ollama"}}

	oldTools := aiFlagTools
	oldModel := aiFlagModel
	aiFlagModel = "llama"
	defer func() { aiFlagTools = oldTools; aiFlagModel = oldModel }()

	aiFlagTools = "chat"
	client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{})
	require.NoError(t, err)
	defer cleanup()
	assert.Equal(t, "*agentloop.Client", fmt.Sprintf("%T", client), "ollama + --tools chat gets the runtime-B loop")

	aiFlagTools = ""
	plain, cleanup2, err := newQueryClient(cfg, dbPath, transport.Options{})
	require.NoError(t, err)
	defer cleanup2()
	assert.Equal(t, "*ollama.Client", fmt.Sprintf("%T", plain), "ollama without tools stays the plain client")
}

// TestNewQueryClientWiresEnabledExternalConnections seeds one enabled
// external_connections row plus its secret file, runs the claude chat-mode
// wiring, and asserts the built ai.Client carries exactly that one
// ExternalMCPServer with decoded args + env.
func TestNewQueryClientWiresEnabledExternalConnections(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "claude"}}
	dbPath := cfg.DBPath()

	database, err := db.Open(dbPath)
	require.NoError(t, err)
	connID, err := database.InsertExternalConnection(db.ExternalConnection{
		Name:    "trello",
		Kind:    "stdio",
		Command: "npx",
		Args:    []string{"-y", "trello-mcp"},
		Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, database.SetExternalConnectionTools(connID,
		[]db.ExternalTool{{Name: "list_boards"}, {Name: "create_card"}}, time.Now().UTC().Format(time.RFC3339)))
	require.NoError(t, externalmcp.NewSecretStore(cfg.WorkspaceDir(), connID).Save(&externalmcp.Secret{
		Env: map[string]string{"TRELLO_TOKEN": "abc"},
	}))
	require.NoError(t, database.Close())

	oldTools, oldModel := aiFlagTools, aiFlagModel
	aiFlagTools = "chat"
	aiFlagModel = ""
	defer func() { aiFlagTools = oldTools; aiFlagModel = oldModel }()

	client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{})
	require.NoError(t, err)
	defer cleanup()

	c := claudeLeafClient(t, client) // a machine without the sandbox wraps it in the notice

	servers := c.ExternalServersForTest()
	require.Len(t, servers, 1)
	assert.Equal(t, "trello", servers[0].Name)
	assert.Equal(t, "stdio", servers[0].Kind)
	assert.Equal(t, "npx", servers[0].Command)
	assert.Equal(t, []string{"-y", "trello-mcp"}, servers[0].Args)
	assert.Equal(t, map[string]string{"TRELLO_TOKEN": "abc"}, servers[0].Env)
	assert.Equal(t, []string{"list_boards"}, servers[0].AllowTools, "only the read-only tool is allowed (QC-02)")
	assert.Equal(t, []string{"create_card"}, servers[0].DenyTools)
}

// Every chat surface mounts the owner's Quick Connections (D11 reversed, asks
// #2068 and #2078) but the narrow Watchman chat (ask #2332), the codex half limited to the allowed tools (QC-02).
func TestNewQueryClientMountsExternalConnectionsOnEveryChatSurface(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "claude"}}
	dbPath := cfg.DBPath()
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	connID, err := database.InsertExternalConnection(db.ExternalConnection{
		Name: "trello", Kind: "stdio", Command: "npx", Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, database.SetExternalConnectionTools(connID,
		[]db.ExternalTool{{Name: "list_boards"}, {Name: "create_card"}}, time.Now().UTC().Format(time.RFC3339)))
	require.NoError(t, database.Close())

	oldTools, oldModel, oldSurface := aiFlagTools, aiFlagModel, aiFlagSurface
	defer func() { aiFlagTools, aiFlagModel, aiFlagSurface = oldTools, oldModel, oldSurface }()
	aiFlagTools, aiFlagModel = "chat", ""
	servers := func(surface string) []ai.ExternalMCPServer {
		aiFlagSurface = surface
		client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{})
		require.NoError(t, err)
		defer cleanup()
		c := claudeLeafClient(t, client) // a machine without the sandbox wraps it in the notice
		return c.ExternalServersForTest()
	}

	for _, surface := range tools.AllChatSurfaces() {
		assert.Len(t, servers(surface), 1, "%s mounts the owner's connections", surface)
	}
	assert.Empty(t, servers(tools.SurfaceWatchman), "the Watchman chat has only its three tools (ask #2332)")

	// The codex client (board #594) follows the same rule, limited to the
	// allowed tools (QC-02).
	t.Setenv("CODEX_HOME", t.TempDir())
	cfg.AI.Provider = "codex"
	override := func(surface string) string {
		aiFlagSurface = surface
		client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{})
		require.NoError(t, err)
		defer cleanup()
		c, ok := client.(*codex.Client)
		require.True(t, ok, "codex provider must build *codex.Client, got %T", client)
		for _, a := range c.ArgsForTest("sys", "msg") {
			if strings.HasPrefix(a, "mcp_servers=") {
				return a
			}
		}
		return ""
	}
	for _, surface := range tools.AllChatSurfaces() {
		got := override(surface)
		assert.Contains(t, got, `"trello"={command="npx"`, surface)
		assert.Contains(t, got, `enabled_tools=["list_boards"]`, surface)
	}
	assert.NotContains(t, override(tools.SurfaceWatchman), "trello")
}

// TestNewQueryClientExternalConnectionsMissingTableDegradesGracefully makes
// sure a chat-mode client still builds cleanly (zero external servers, no
// error) when the DB has no external_connections rows at all — the common
// case for every install today.
func TestNewQueryClientExternalConnectionsMissingTableDegradesGracefully(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "claude"}}
	dbPath := cfg.DBPath()

	// Force the DB (and its migrated schema) to exist without seeding any
	// external_connections row.
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	require.NoError(t, database.Close())

	oldTools, oldModel := aiFlagTools, aiFlagModel
	aiFlagTools = "chat"
	aiFlagModel = ""
	defer func() { aiFlagTools = oldTools; aiFlagModel = oldModel }()

	client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{})
	require.NoError(t, err)
	defer cleanup()

	c := claudeLeafClient(t, client) // a machine without the sandbox wraps it in the notice
	assert.Empty(t, c.ExternalServersForTest())
}

// TestProviderOverrideDoesNotInheritConfiguredModels goes through the REAL
// override path: config.Load (which snapshots ConfiguredProvider) followed by
// applyProviderOverride mutating cfg.AI.Provider — the exact sequence every
// per-command --provider override (including Desktop chat's `ai query
// --provider codex` with Auto model) runs. The overridden provider must
// resolve to ITS registry defaults, not the yaml provider's configured
// models. This test fails when ResolveModelsFor compares against the mutated
// cfg.AI.Provider instead of the Load-time snapshot.
func TestProviderOverrideDoesNotInheritConfiguredModels(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	configYAML := `active_workspace: test-ws
workspaces:
  test-ws:
    slack_token: "xoxp-test-token"
ai:
  provider: claude
  models:
    strong: claude-opus-4-6
    light: claude-haiku-4-5-20251001
`
	require.NoError(t, os.WriteFile(configPath, []byte(configYAML), 0o600))

	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	oldFlag := flagProvider
	flagProvider = "codex"
	defer func() { flagProvider = oldFlag }()
	require.NoError(t, applyProviderOverride(cfg))
	require.Equal(t, "codex", cfg.AI.Provider)

	light, strong := providers.ResolveModelsFor(cfg, cfg.AI.Provider)
	assert.Equal(t, "gpt-5.6-luna", light, "override provider must get its own defaults")
	assert.Equal(t, "gpt-5.6-sol", strong, "a claude model must never leak into a codex session")

	// The yaml provider keeps its configured models (pinned full ids resolve
	// to their family alias).
	light, strong = providers.ResolveModelsFor(cfg, "claude")
	assert.Equal(t, "haiku", light)
	assert.Equal(t, "opus", strong)
}

// An unknown non-empty --provider is refused, never run on the default
// provider; a known one, or none, applies as before.
func TestApplyProviderOverride_UnknownRefused(t *testing.T) {
	orig := flagProvider
	t.Cleanup(func() { flagProvider = orig })

	cfg := &config.Config{}
	cfg.AI.Provider = "claude"
	flagProvider = "no-such-provider"
	err := applyProviderOverride(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"no-such-provider"`)
	assert.Equal(t, "claude", cfg.AI.Provider, "a refused flag leaves the config alone")

	flagProvider = ""
	require.NoError(t, applyProviderOverride(cfg))
	assert.Equal(t, "claude", cfg.AI.Provider)

	flagProvider = "codex"
	require.NoError(t, applyProviderOverride(cfg))
	assert.Equal(t, "codex", cfg.AI.Provider)
}
