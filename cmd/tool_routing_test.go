package cmd

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/externalmcp"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/providers/transport"
	"watchtower/internal/tools"
)

type toolRouteTestLeaf struct {
	calls     int
	sessionID string
	err       error
}

func (l *toolRouteTestLeaf) QuerySync(context.Context, string, string, string) (string, *ai.Usage, error) {
	l.calls++
	return "partial", nil, l.err
}
func (l *toolRouteTestLeaf) Query(ctx context.Context, s, u, id string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	c, e, ids := make(chan ai.StreamChunk, 1), make(chan error, 1), make(chan string, 1)
	text, _, err := l.QuerySync(ctx, s, u, id)
	c <- ai.StreamChunk{Text: text}
	if err != nil {
		e <- err
	}
	if l.sessionID != "" {
		ids <- l.sessionID
	}
	close(c)
	close(e)
	close(ids)
	return c, e, ids
}
func TestToolRoutingKnownQuotaAndStartedQuotaAreSingleCalls(t *testing.T) {
	policytest.Set(t, nil)
	for _, primary := range []string{"claude", "codex"} {
		t.Run(primary, func(t *testing.T) {
			reserve := "codex"
			if primary == reserve {
				reserve = "claude"
			}
			cfg := &config.Config{AI: config.AIConfig{Provider: primary, Fallback: config.AIFallbackConfig{Enabled: true, Provider: reserve}, Providers: map[string]config.AIProviderConfig{primary: {Models: config.AIModels{Strong: "preferred-model"}}, reserve: {Models: config.AIModels{Strong: "reserve-model"}}}}}
			health := providerhealth.New(t.TempDir(), nil)
			primaryLeaf := &toolRouteTestLeaf{err: &providers.Failure{Provider: primary, Category: providers.Quota, Cause: errors.New("quota")}}
			reserveLeaf := &toolRouteTestLeaf{}
			var selected []string
			p := newToolRouteProvider(cfg, func(actual *config.Config) (ai.Provider, func(), error) {
				selected = append(selected, actual.AI.Provider)
				if actual.AI.Provider == primary {
					return primaryLeaf, func() {}, nil
				}
				_, model := providers.ResolveModelsFor(actual, reserve)
				require.Equal(t, "reserve-model", model)
				return reserveLeaf, func() {}, nil
			})
			p.router = &providerrouting.Router{Health: health}
			text, _, err := p.QuerySync(context.Background(), "system", "owner", "")
			require.Error(t, err)
			require.Equal(t, "partial", text)
			require.Equal(t, 1, primaryLeaf.calls)
			require.Zero(t, reserveLeaf.calls)
			_, _, err = p.QuerySync(context.Background(), "system", "new owner", "")
			require.NoError(t, err)
			require.Equal(t, []string{primary, reserve}, selected)
			_, _, err = p.QuerySync(context.Background(), "system", "native turn", "native-id")
			require.Error(t, err)
			require.Equal(t, 1, primaryLeaf.calls)
			require.Equal(t, 1, reserveLeaf.calls)
		})
	}
}
func TestToolRoutingExplicitDefaultFlagsArePins(t *testing.T) {
	policytest.Set(t, nil)
	oldProvider := flagProvider
	t.Cleanup(func() { flagProvider = oldProvider })
	flagProvider = ""
	cfg := &config.Config{AI: config.AIConfig{Provider: "claude", Fallback: config.AIFallbackConfig{Enabled: true, Provider: "codex"}}}
	_, model := providers.ResolveModelsFor(cfg, "claude")
	_, routed := newAIClientWithModel(cfg, "", model).(*toolRouteProvider)
	require.False(t, routed)
	flagProvider = "claude"
	_, routed = newAIClient(cfg, "").(*toolRouteProvider)
	require.False(t, routed)
	flagProvider = ""
	_, routed = newAIClient(cfg, "").(*toolRouteProvider)
	require.True(t, routed)
}

func TestToolRoutingReturnedNativeIDStaysWithActualProviderAndModel(t *testing.T) {
	policytest.Set(t, nil)
	for _, preferred := range []string{"claude", "codex"} {
		t.Run(preferred, func(t *testing.T) {
			reserve := "codex"
			if preferred == reserve {
				reserve = "claude"
			}
			cfg := &config.Config{AI: config.AIConfig{Provider: preferred, Fallback: config.AIFallbackConfig{Enabled: true, Provider: reserve}, Providers: map[string]config.AIProviderConfig{reserve: {Models: config.AIModels{Strong: "reserve-model"}}}}}
			health := providerhealth.New(t.TempDir(), nil)
			require.NoError(t, health.RecordQuota(context.Background(), providerhealth.AccountScope(preferred, ""), &providers.Failure{Provider: preferred, Category: providers.Quota}))
			leaf := &toolRouteTestLeaf{sessionID: "synthetic-native-thread"}
			builds := 0
			p := newToolRouteProvider(cfg, func(actual *config.Config) (ai.Provider, func(), error) {
				builds++
				require.Equal(t, reserve, actual.AI.Provider)
				_, model := providers.ResolveModelsFor(actual, reserve)
				require.Equal(t, "reserve-model", model)
				return leaf, func() {}, nil
			})
			p.router = &providerrouting.Router{Health: health}
			stream := func(sid string) string {
				chunks, errs, ids := p.Query(context.Background(), "system", "question", sid)
				for c := range chunks {
					if c.Routing != nil {
						require.Equal(t, reserve, c.Routing.Provider)
						require.Equal(t, "reserve-model", c.Routing.Model)
					}
				}
				next := ""
				for id := range ids {
					next = id
				}
				for err := range errs {
					require.NoError(t, err)
				}
				return next
			}
			sid := stream("")
			require.Equal(t, "synthetic-native-thread", sid)
			cfg.AI.Providers[reserve] = config.AIProviderConfig{Models: config.AIModels{Strong: "changed-preference"}}
			require.Equal(t, sid, stream(sid))
			require.Equal(t, 2, builds)
			require.Equal(t, 2, leaf.calls)
			_, _, err := p.QuerySync(context.Background(), "system", "question", "unknown-native-thread")
			var failure *providers.Failure
			require.ErrorAs(t, err, &failure)
			require.Equal(t, providers.Capability, failure.Category)
			require.NotContains(t, err.Error(), "unknown-native-thread")
			require.Equal(t, 2, builds)
		})
	}
}

// The tool router's capability check is the table's, for the CLI
// children it builds: a tool preflight is met by claude and codex, refused
// for ollama (an HTTP transport the routed leaves cannot build) and an
// error for a provider with no row — no name branch (LLMTRANSPORT-01).
func TestRouting_CheckCapabilityReadsCaps(t *testing.T) {
	cfg := &config.Config{}
	cfg.AI.Provider = "claude"
	req := newToolRouteProvider(cfg, nil).request("")
	require.Equal(t, providers.ToolPreflight, req.Profile)
	for id, want := range map[string]bool{"claude": true, "codex": true, "ollama": false} {
		got, err := req.CheckCapability(id, req.Profile)
		require.NoError(t, err, id)
		assert.Equal(t, want, got, id)
	}
	_, err := req.CheckCapability("gemini", req.Profile)
	require.Error(t, err, "a provider with no capability row")

	// The router's own refusal comes first.
	p := newToolRouteProvider(cfg, nil)
	p.capable = func(string) (bool, error) { return false, nil }
	got, err := p.request("").CheckCapability("codex", providers.ToolPreflight)
	require.NoError(t, err)
	assert.False(t, got)
}

// Every chat surface reads the owner's Quick Connections on a reserve check
// (here the path is a folder, so opening the database fails): a fallback must
// not silently drop tools the chat had. A non-chat tool set checks none.
func TestQueryReserveCapable_EveryChatSurfaceNeedsConnections(t *testing.T) {
	cfg := &config.Config{}
	cfg.AI.Provider = "claude"
	missing := t.TempDir()
	for _, surface := range tools.AllChatSurfaces() {
		_, err := queryReserveCapable(cfg, missing, "chat", surface, "")("codex")
		require.Error(t, err, surface)
	}
	ok, err := queryReserveCapable(cfg, missing, "", "main", "")("codex")
	require.NoError(t, err)
	assert.True(t, ok)
	// The Watchman chat mounts no connection (ask #2332), so it needs none.
	ok, err = queryReserveCapable(cfg, missing, "chat", tools.SurfaceWatchman, "")("codex")
	require.NoError(t, err)
	assert.True(t, ok)
}

// With an enabled Quick Connection whose secret env conflicts with the
// reserve provider's launch environment, the reserve is refused on every chat
// surface, automation_editor and inbox_tuning included (as on main).
func TestQueryReserveCapable_EveryChatSurfaceRefusesAReserveThatCannotMount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("QC_RESERVE_TOKEN", "from-the-environment")
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "claude"}}
	dbPath := cfg.DBPath()
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	connID, err := database.InsertExternalConnection(db.ExternalConnection{
		Name: "trello", Kind: "stdio", Command: "npx", Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, externalmcp.NewSecretStore(cfg.WorkspaceDir(), connID).Save(&externalmcp.Secret{
		Env: map[string]string{"QC_RESERVE_TOKEN": "the-connections-own"},
	}))
	require.NoError(t, database.Close())

	for _, surface := range tools.AllChatSurfaces() {
		ok, err := queryReserveCapable(cfg, dbPath, "chat", surface, "")("codex")
		require.NoError(t, err, surface)
		assert.False(t, ok, "%s: a reserve that drops the connection is refused", surface)
	}
}

// A connection the organization's policy disallows is never mounted, so its
// conflicting env must not make the reserve look incapable on any surface; a
// reserved name behaves the same.
func TestQueryReserveCapable_UnmountableConnectionDoesNotBlockTheReserve(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("QC_RESERVE_TOKEN", "from-the-environment")
	policytest.Set(t, map[string]any{"AllowedQuickConnections": []any{"/usr/local/bin/acme-mcp"}})
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "claude"}}
	dbPath := cfg.DBPath()
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	// trello is dropped by the policy (npx is not allowed); watchtower_extra
	// is policy-allowed but dropped by the reserved-name filter.
	for name, command := range map[string]string{"trello": "npx", "watchtower_extra": "/usr/local/bin/acme-mcp"} {
		connID, err := database.InsertExternalConnection(db.ExternalConnection{
			Name: name, Kind: "stdio", Command: command, Enabled: true,
		})
		require.NoError(t, err)
		require.NoError(t, externalmcp.NewSecretStore(cfg.WorkspaceDir(), connID).Save(&externalmcp.Secret{
			Env: map[string]string{"QC_RESERVE_TOKEN": "the-connections-own"},
		}))
	}
	require.NoError(t, database.Close())

	for _, surface := range tools.AllChatSurfaces() {
		ok, err := queryReserveCapable(cfg, dbPath, "chat", surface, "")("codex")
		require.NoError(t, err, surface)
		assert.True(t, ok, "%s: a connection that is never mounted does not block the reserve", surface)
	}
}

// A folder turn with the chat tools whose reserve has no chat gate (claude
// out of quota → codex): the reserve drops the tools, so its check reads no
// Quick Connection — here the database path is a folder, so any read would
// fail — and it is capable.
func TestQueryReserveCapable_FolderTurnWithoutChatGateLoadsNoConnection(t *testing.T) {
	cfg := &config.Config{}
	cfg.AI.Provider = "claude"
	missing := t.TempDir()
	ok, err := queryReserveCapable(cfg, missing, "chat", "main", "/work/acme")("codex")
	require.NoError(t, err)
	assert.True(t, ok)
	_, err = queryReserveCapable(cfg, missing, "chat", "main", "")("codex")
	require.Error(t, err, "without a folder the reserve still needs the connections")
}

// An enabled fallback whose pair a custom ai.fallback.peers list does not
// hold is fallback off before the query wrapper is chosen: an Ollama query
// gets its own client, not the router whose child check refuses Ollama.
// The default list chooses exactly as before.
func TestToolRoutingOffForBrokenCustomPair(t *testing.T) {
	policytest.Set(t, nil)
	oldTools, oldModel, oldProvider := aiFlagTools, aiFlagModel, flagProvider
	t.Cleanup(func() { aiFlagTools, aiFlagModel, flagProvider = oldTools, oldModel, oldProvider })
	aiFlagTools, aiFlagModel, flagProvider = "", "", ""

	cfg := &config.Config{AI: config.AIConfig{Provider: "ollama"}}
	cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex", Peers: []string{"codex"}}
	require.False(t, toolRoutingEnabled(cfg, ""))
	client, cleanup, err := newQueryClient(cfg, filepath.Join(t.TempDir(), "wt.db"), transport.Options{})
	require.NoError(t, err)
	t.Cleanup(cleanup)
	_, routed := client.(*toolRouteProvider)
	assert.False(t, routed, "ollama runs alone, got %T", client)

	cfg.AI.Provider, cfg.AI.Fallback.Peers = "claude", []string{"claude", "codex", "ollama"}
	assert.True(t, toolRoutingEnabled(cfg, ""), "a custom list that holds the pair routes")

	def := &config.Config{AI: config.AIConfig{Provider: "claude"}}
	def.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
	assert.True(t, toolRoutingEnabled(def, ""), "default list")
	def.AI.Fallback.Provider = ""
	assert.True(t, toolRoutingEnabled(def, ""), "default list: a bad pair is still Validate's and the router's to refuse")
}
