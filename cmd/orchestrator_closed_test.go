package cmd

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
)

// specOrchestratorTools is spec 2026-12-09-watchman-orchestrator-design §6.2,
// read tools then write tools.
var specOrchestratorTools = []string{
	"list_sessions", "get_agent_session", "list_targets", "get_target", "workbench_board", "list_asks", "get_ask",
	"search_knowledge", "get_action",
	"start_project_session", "stop_session", "restart_session", "message_session", "hand_over", "take_back",
	"set_goal", "move_target", "set_instructions", "set_board_columns", "set_watchman_setting", "add_hard_limit",
	"set_project_goal", "answer_ask", "undo",
}

// TestAgent04_OrchestratorMountsExactlyTheSpecSet: the console turn's server
// mounts §6.2's tools, no fewer and no more; a tool added later with no
// surfaces, or with the main chat's whole surface list, is neither listed
// nor callable there.
func TestAgent04_OrchestratorMountsExactlyTheSpecSet(t *testing.T) {
	clearAgentMarkers(t)
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	fx := newOrchestratorFx(t)
	fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t1")
	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceOrchestrator, fx.conv
	mcpFlagContextType, mcpFlagContextID = db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	opts, err := mcpModeOptions(cfg, fx.d, "t1", nil)
	require.NoError(t, err)
	names, _ := localToolNames(t, fx.d, opts)
	assert.Equal(t, slices.Sorted(slices.Values(specOrchestratorTools)), slices.Sorted(maps.Keys(names)))

	reg := buildToolRegistry(cfg, fx.d)
	schema, err := jsonschema.For[struct{}](nil)
	require.NoError(t, err)
	run := func(context.Context, *db.DB, tools.Call) (any, error) { return "ran", nil }
	valid := func(context.Context, *db.DB, json.RawMessage) error { return nil }
	extras := []*tools.Tool{
		{Name: "later_write", Description: "x", InputSchema: schema, Access: tools.AccessWrite, Validate: valid, Execute: run},
		{Name: "later_read", Description: "x", InputSchema: schema, Access: tools.AccessRead, Execute: run},
		{Name: "later_main_write", Description: "x", InputSchema: schema, Access: tools.AccessWrite, Validate: valid, Execute: run,
			Surfaces: tools.AllChatSurfaces()},
		{Name: "later_main_read", Description: "x", InputSchema: schema, Access: tools.AccessRead, Execute: run,
			Surfaces: tools.AllChatSurfaces()},
	}
	b := tools.Binding{Surface: tools.SurfaceOrchestrator, ConversationID: fx.conv, ContextType: db.OrchestratorContextType,
		ContextID: mcpFlagContextID, WorkbenchID: fx.wb}
	for _, tool := range extras {
		require.NoError(t, reg.Register(tool))
	}
	listed, err := reg.ListFor(b)
	require.NoError(t, err)
	for _, tool := range append(reg.List(tools.SurfaceOrchestrator), listed...) {
		assert.Contains(t, specOrchestratorTools, tool.Name, "listed outside §6.2")
	}
	for _, tool := range extras {
		if tool.Access == tools.AccessRead {
			_, err = reg.CallRead(context.Background(), tool.Name, json.RawMessage(`{}`), b)
		} else {
			_, err = reg.Propose(context.Background(), tool.Name, json.RawMessage(`{}`), b)
		}
		assert.ErrorContains(t, err, "is not available on the orchestrator surface", tool.Name)
	}
}

// TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP: a terminal session's
// server (workbench mode) and the main chat's server mount none of the
// console chat's write tools, so nothing but the owner's console turn hands
// a session over or changes the project's setup by them.
func TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP(t *testing.T) {
	clearAgentMarkers(t)
	writes := make([]string, 0, len(orchestrator.WriteTools(orchestrator.ToolDeps{})))
	for _, tool := range orchestrator.WriteTools(orchestrator.ToolDeps{}) {
		writes = append(writes, tool.Name)
	}
	check := func(t *testing.T, names map[string]bool) {
		t.Helper()
		require.NotEmpty(t, names)
		for _, name := range writes {
			assert.False(t, names[name], "%s is mounted", name)
		}
	}
	t.Run("session", func(t *testing.T) {
		resetMCPFlags(t)
		database := openMCPTestDB(t)
		folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
		require.NoError(t, err)
		mcpFlagWorkbench, err = database.CreateWorkbench("acme-web", folder)
		require.NoError(t, err)
		opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "", nil)
		require.NoError(t, err)
		names, _ := localToolNames(t, database, opts)
		check(t, names)
	})
	t.Run("main chat", func(t *testing.T) {
		resetMCPFlags(t)
		resetMCPChatBindingFlags(t)
		database := openMCPTestDB(t)
		mcpFlagChat, mcpFlagSurface = true, "main"
		opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		require.NoError(t, err)
		names, _ := localToolNames(t, database, opts)
		check(t, names)
	})
	// An automation run's server (--surface automation) and the automation
	// editor's chat list from the same registry: none of these tools.
	t.Run("automations", func(t *testing.T) {
		database := openMCPTestDB(t)
		reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
		for _, surface := range []string{tools.AutomationSurface, "automation_editor"} {
			check(t, surfaceToolNames(reg, surface))
		}
	})
}

// TestAgent07_OrchestratorConfirmAndTrustOwnerOnly: under an agent marker the
// CLI neither approves a console chat's Confirm card (a loosening setting, a
// loosening undo) nor raises a console write tool's trust: the seed is a
// migration's, the Confirm is the owner's.
func TestAgent07_OrchestratorConfirmAndTrustOwnerOnly(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			database := writeActionsConfig(t)
			pending, err := database.InsertAgentAction(db.AgentAction{Tool: "set_watchman_setting",
				ArgsJSON: `{"key":"auto_merge","value":"all","from":"off","reason":"r"}`, Reason: "r",
				Surface: tools.SurfaceOrchestrator, ContextType: db.OrchestratorContextType, ContextID: "1"})
			require.NoError(t, err)
			_, err = database.Exec(`UPDATE tool_trust SET trust = 'ask' WHERE tool = 'undo' AND surface = ?`, tools.SurfaceOrchestrator)
			require.NoError(t, err)
			t.Setenv(marker, "1")

			_, err = runActions(t, "approve", strconv.FormatInt(pending, 10), "--json")
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)
			_, err = runActions(t, "trust", "undo", "execute", "--surface", tools.SurfaceOrchestrator)
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)

			row, err := database.GetAgentAction(pending)
			require.NoError(t, err)
			assert.Equal(t, "pending", row.Status)
			trust, err := database.GetToolTrust("undo", tools.SurfaceOrchestrator)
			require.NoError(t, err)
			assert.Equal(t, "ask", trust)
		})
	}
}
