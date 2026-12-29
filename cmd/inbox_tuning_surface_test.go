package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/providers/transport"
	"watchtower/internal/tools"
)

// The inbox Tune chat (spec 2026-11-28-inbox-redesign-design §4, plan P8) is
// bound to its conversation and its inbox_tuning context like the tuning
// chat, but never applies directly: every write on it is a pending proposal
// the owner approves.
func TestInboxTuning_NotDirectApply(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceInboxTuning, 7
	mcpFlagContextType, mcpFlagContextID = "inbox_tuning", "3"
	b, err := mcpChatBinding("t1", nil)
	require.NoError(t, err)
	assert.Equal(t, tools.Binding{Surface: "inbox_tuning", ConversationID: 7, TurnID: "t1",
		ContextType: "inbox_tuning", ContextID: "3"}, b)
	assert.False(t, b.DirectApply)
	_, err = mcpChatOptions(&config.Config{ActiveWorkspace: "test-ws"}, openMCPTestDB(t), "t1", nil)
	require.NoError(t, err)
}

func TestInboxTuning_MCPNeedsConversationAndContext(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	mcpFlagChat, mcpFlagSurface = true, tools.SurfaceInboxTuning
	mcpFlagConversation, mcpFlagContextType = 0, "inbox_tuning"
	_, err := mcpChatOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.ErrorContains(t, err, "--surface inbox_tuning needs --conversation")

	for _, ctxType := range []string{"", "analytics_tuning"} {
		mcpFlagConversation, mcpFlagContextType = 7, ctxType
		_, err = mcpChatOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		require.ErrorContains(t, err, "--surface inbox_tuning needs --context-type inbox_tuning", ctxType)
	}
}

// `ai query` checks the same binding before the provider starts.
func TestAIQuery_InboxTuningNeedsBindingBeforeProvider(t *testing.T) {
	origFlagConfig := flagConfig
	flagConfig = filepath.Join(t.TempDir(), "does-not-exist.yaml")
	t.Cleanup(func() { flagConfig = origFlagConfig })
	resetSystemPromptFlags(t)
	oldTools, oldEvents := aiFlagTools, aiFlagEvents
	t.Cleanup(func() { aiFlagTools, aiFlagEvents = oldTools, oldEvents })
	aiFlagTools, aiFlagEvents = "chat", "v1"

	setAIChatFlags(t, tools.SurfaceInboxTuning, 7, "t1", "", "3")
	out := captureStdout(t, func() {
		require.NoError(t, runAIQuery(aiQueryCmd, []string{"hi"}))
	})
	var ev map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.Split(out, "\n")[0]), &ev))
	assert.Equal(t, "error", ev["type"])
	assert.Contains(t, ev["error"], "--surface inbox_tuning needs --context-type inbox_tuning")
}

// The runtime-B loop refuses the inbox Tune chat as it does the tuning chat
// (the Desktop keeps both draft-only on such a provider).
func TestAIQuery_RuntimeBRefusesInboxTuning(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "ollama"}}
	dbPath := seedQuickConnection(t, cfg)

	oldTools, oldModel, oldSurface := aiFlagTools, aiFlagModel, aiFlagSurface
	defer func() { aiFlagTools, aiFlagModel, aiFlagSurface = oldTools, oldModel, oldSurface }()
	aiFlagTools, aiFlagModel, aiFlagSurface = "chat", "llama", tools.SurfaceInboxTuning
	client, _, err := newQueryClient(cfg, dbPath, transport.Options{})
	require.ErrorContains(t, err, "Tune chat needs Claude, Codex, OpenCode, Antigravity or GitHub Copilot — pick one")
	assert.Nil(t, client)
}

// The inbox Tune chat's server mounts main's whole set plus its own Inbox
// tools (spec 2026-12-03-chat-workbench-parity-design §1, asks #2068, #2078;
// before it, exactly its nine tools): its two reads, the automation and
// folder reads, draft_automation, save_automation (C17) and
// propose_inbox_route (FOLDER-02, AlwaysAsk). Its own writes take no trust
// there, ask included (C16: TrustAsk passes the AlwaysAsk check and reaches
// trustSurfaceErr); a write it shares with main does.
func TestBuildToolRegistry_InboxTuningSurfaceMainSetPlusInboxTools(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	for _, dt := range tools.DependentReadTools(tools.ReadDeps{}) {
		require.NoError(t, reg.Register(dt))
	}

	own := []string{"inbox_overview", "inbox_presses", "list_automations", "get_automation",
		"list_automation_runs", "list_inbox_folders", "draft_automation", "save_automation", "propose_inbox_route"}
	assert.ElementsMatch(t, own, tools.InboxTuningOwnTools())
	got := surfaceToolNames(reg, tools.SurfaceInboxTuning)
	main := surfaceToolNames(reg, "main")
	for name := range main {
		assert.True(t, got[name], "%s is on main but not on inbox_tuning", name)
	}
	for _, name := range own {
		assert.True(t, got[name], "%s missing on inbox_tuning", name)
	}
	route, ok := reg.Get("propose_inbox_route")
	require.True(t, ok)
	assert.True(t, route.AlwaysAsk, "FOLDER-02: a route always waits for the owner's Approve")
	assert.Equal(t, []string{tools.SurfaceInboxTuning}, route.Surfaces)
	for _, name := range []string{"inbox_overview", "inbox_presses", "propose_inbox_route"} {
		assert.False(t, main[name], "%s leaked onto main", name)
	}
	assert.Empty(t, tools.UndecidedReadTools(reg.All()))

	err = reg.SetTrust("save_automation", tools.SurfaceInboxTuning, tools.TrustAsk)
	require.ErrorIs(t, err, tools.ErrSurfaceNotOffered)
	assert.NotErrorIs(t, err, tools.ErrAlwaysAsk)
	assert.Contains(t, err.Error(), "inbox tuning tools only file an approval card, and the owner's Approve is the approval")
	save, ok := reg.Get("save_automation")
	require.True(t, ok)
	assert.NotContains(t, tools.TrustSurfaces(save), tools.SurfaceInboxTuning)
	require.NoError(t, reg.SetTrust("create_target", tools.SurfaceInboxTuning, tools.TrustExecute),
		"a tool shared with main takes trust on inbox_tuning")
}

// TrustSurfaces keeps a level on inbox_tuning for a tool it shares with main
// (spec 2026-12-03 §1) and none for one of its own Inbox tools (plan P8).
func TestTrustSurfaces_InboxTuningOnlyForMainTools(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	ct, ok := reg.Get("create_target")
	require.True(t, ok)
	assert.Contains(t, tools.TrustSurfaces(ct), tools.SurfaceInboxTuning)
	for _, name := range []string{"propose_inbox_route", "save_automation"} {
		tl, ok := reg.Get(name)
		require.True(t, ok, name)
		assert.NotContains(t, tools.TrustSurfaces(tl), tools.SurfaceInboxTuning, name)
	}
}

// TestBuildToolRegistry_NoRetryToolsMatchFixture pins the real registry's
// NoRetry tools plus the retired ones (tools.RetiredTools: an old failed row
// of a removed tool shows Dismiss, not Retry) to
// internal/tools/testdata/no_retry_tools.json, which the
// Swift sets (ChatWire ChatAgentAction.noRetryTools, WatchtowerInterface
// InboxApprovalModel.noRetryTools) read in their own tests, so none drifts.
func TestBuildToolRegistry_NoRetryToolsMatchFixture(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	var got []string
	for _, tl := range reg.All() {
		if tl.NoRetry {
			got = append(got, tl.Name)
		}
	}
	got = append(got, tools.RetiredTools()...)
	slices.Sort(got)
	raw, err := os.ReadFile("../internal/tools/testdata/no_retry_tools.json")
	require.NoError(t, err)
	var want []string
	require.NoError(t, json.Unmarshal(raw, &want))
	assert.Equal(t, want, got)
}

// TestBuildToolRegistry_RetiredToolsStayUnregistered: the retired names stay
// in the NoRetry contract only; the real registry never registers one, so
// nothing can call it and Apply refuses its old rows.
func TestBuildToolRegistry_RetiredToolsStayUnregistered(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	require.Len(t, tools.RetiredTools(), 10)
	for _, name := range tools.RetiredTools() {
		_, ok := reg.Get(name)
		assert.False(t, ok, "%s is retired and must stay unregistered", name)
	}
}

// TestBuildToolRegistry_SessionAppliedToolsMatchFixture pins the real
// registry's AppliedBySession tools to internal/tools/testdata/
// session_applied_tools.json, which db.SessionAppliedTools and the Swift sets
// (ChatWire ChatAgentAction.sessionAppliedTools, WatchtowerInterface
// InboxApprovalModel.sessionAppliedTools) are checked against.
func TestBuildToolRegistry_SessionAppliedToolsMatchFixture(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	var got []string
	for _, tl := range reg.All() {
		if tl.AppliedBySession {
			got = append(got, tl.Name)
		}
	}
	slices.Sort(got)
	raw, err := os.ReadFile("../internal/tools/testdata/session_applied_tools.json")
	require.NoError(t, err)
	var want []string
	require.NoError(t, json.Unmarshal(raw, &want))
	assert.Equal(t, want, got)
}

// TestDBConnectorCallFloorIsTheStoredName pins db's floor to the registry:
// the registry's connector_call names include the stored name every
// existing row carries, and db's lists include it with nothing registered
// (a process that reaches db without internal/harness/all).
func TestDBConnectorCallFloorIsTheStoredName(t *testing.T) {
	const stored = "claude_ai_connector_call"
	assert.Contains(t, tools.ConnectorCallTools(), stored, "the registry still declares the stored name")
	db.RegisterConnectorCallTools(nil)
	t.Cleanup(func() {
		db.RegisterConnectorCallTools(func() []string { return harness.ToolNames(harness.ToolClassConnectorCall) })
	})
	assert.Contains(t, db.ConnectorCallTools(), stored)
	assert.Contains(t, db.SessionAppliedTools(), stored)
	assert.Contains(t, db.AwaitingOwnerClause(), "'"+stored+"'")
}

// TestDBConnectorCallToolsFollowTheRegistry pins internal/harness/all's
// wiring: a module registered after init reaches db's lists through the
// production callback, on top of the stored-name floor.
func TestDBConnectorCallToolsFollowTheRegistry(t *testing.T) {
	const extra = "zz_test_connector_call"
	assert.NotContains(t, db.ConnectorCallTools(), extra)
	harnesstest.RegisterConnectorCaller(t, extra)
	assert.Contains(t, db.ConnectorCallTools(), extra, "harness/all wires the registry into db")
	assert.Contains(t, db.ConnectorCallTools(), "claude_ai_connector_call", "the floor stays")
	assert.Contains(t, db.SessionAppliedTools(), extra)
	assert.Contains(t, db.AwaitingOwnerClause(), "'"+extra+"'")
}
