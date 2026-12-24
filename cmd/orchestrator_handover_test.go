package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/opencode/opencodetest"
	internalmcp "watchtower/internal/mcp"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
	"watchtower/internal/workbenchfolders"
)

// handOverFx is the console chat's server for the owner's Mac turn t2 on a
// project whose Watchman choices are saved, with one agent session in the
// project's folder.
func handOverFx(t *testing.T) (*orchestratorFx, *internalmcp.LocalSession, *config.Config, int64) {
	t.Helper()
	clearAgentMarkers(t)
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	fx := newOrchestratorFx(t)
	fx.holdLock(t, fx.conv)
	fx.turnWith(t, "t2", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
	t.Setenv(orchestrator.TurnEnv, "t2")
	prevGit := watchmanGit
	watchmanGit = func(context.Context, string, ...string) ([]byte, error) { return []byte("3\n"), nil }
	t.Cleanup(func() { watchmanGit = prevGit })
	for key, value := range map[string]string{"auto_merge": "off", "review_design": "me", "review_spec": "me", "review_plan": "me"} {
		_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, key, value, time.Now())
		require.NoError(t, err)
	}
	var folder string
	require.NoError(t, fx.d.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, fx.wb).Scan(&folder))
	res, err := fx.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, last_active_at)
		VALUES (?, 'claude', 'billing', ?, 'cs-billing', '2026-12-01T00:00:00Z')`, fx.wb, folder)
	require.NoError(t, err)
	session, err := res.LastInsertId()
	require.NoError(t, err)

	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceOrchestrator, fx.conv
	mcpFlagContextType, mcpFlagContextID = db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	opts, err := mcpModeOptions(cfg, fx.d, "t2", nil)
	require.NoError(t, err)
	names, ls := localToolNames(t, fx.d, opts)
	require.True(t, names["hand_over"], "the console chat mounts hand_over")
	return fx, ls, cfg, session
}

func armedSession(t *testing.T, d *db.DB, session int64) bool {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, session).Scan(&n))
	return n > 0
}

// nothingOn asserts that session has no arming of its own and that wb has
// neither Watchman learning nor Agent analytics on.
func nothingOn(t *testing.T, d *db.DB, wb, session int64, row string) {
	t.Helper()
	assert.False(t, armedSession(t, d, session), row)
	var learning, analytics int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_workbenches WHERE workbench_id = ?`, wb).Scan(&learning))
	require.NoError(t, d.QueryRow(`SELECT agent_analytics FROM projects WHERE id = ?`, wb).Scan(&analytics))
	assert.Equal(t, [2]int{0, 0}, [2]int{learning, analytics}, row)
}

// TestWATCHMAN04_OrchestratorArmsOnlyInOwnerTurn: hand_over arms a session
// only in the console chat's owner turn. The server is not mounted with no
// conversation, for another context type, or when the turn's last message is
// not the owner's; on any other surface, and on the orchestrator surface
// without a turn gate, the registry refuses it before a row. In each case
// nothing is armed or turned on.
func TestWATCHMAN04_OrchestratorArmsOnlyInOwnerTurn(t *testing.T) {
	// The turn's last message is the assistant's: no server.
	{
		fx, _, cfg, session := handOverFx(t)
		fx.turn(t, "t-bot", "assistant")
		t.Setenv(orchestrator.TurnEnv, "t-bot")
		_, err := mcpModeOptions(cfg, fx.d, "t-bot", nil)
		require.ErrorContains(t, err, "has no owner message")
		nothingOn(t, fx.d, fx.wb, session, "last message not the owner's")
	}

	fx, ls, cfg, session := handOverFx(t)
	other := insertChat(t, fx.d, "inbox_tuning", "3")
	fx.holdLock(t, other)
	for _, c := range []struct {
		row, contextType, contextID string
		conv                        int64
		want                        string
	}{
		{"no conversation", db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10), 0, "--conversation"},
		{"another context type", "inbox_tuning", "3", other, "orchestrator"},
	} {
		mcpFlagConversation, mcpFlagContextType, mcpFlagContextID = c.conv, c.contextType, c.contextID
		_, err := mcpModeOptions(cfg, fx.d, "t2", nil)
		require.ErrorContains(t, err, c.want, c.row)
		nothingOn(t, fx.d, fx.wb, session, c.row)
	}
	mcpFlagConversation, mcpFlagContextType, mcpFlagContextID = fx.conv, db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10)

	wakes := 0
	prevWake, prevNudge := watchmanLearnerWake, watchmanArmingNudge
	watchmanLearnerWake = func(_ *cobra.Command, _ *config.Config) { wakes++ }
	watchmanArmingNudge = func(*cobra.Command, *config.Config) {}
	t.Cleanup(func() { watchmanLearnerWake, watchmanArmingNudge = prevWake, prevNudge })

	args := json.RawMessage(fmt.Sprintf(`{"session_id":%d,"goal":"The billing page ships","criteria":["the billing tests pass"],"reason":"asked"}`, session))
	reg := buildToolRegistry(cfg, fx.d)
	for _, surface := range []string{"project", "main", "target"} {
		_, err := reg.Propose(context.Background(), "hand_over", args,
			tools.Binding{Surface: surface, ConversationID: fx.conv, WorkbenchID: fx.wb})
		assert.ErrorContains(t, err, "is not available on the "+surface+" surface", surface)
		nothingOn(t, fx.d, fx.wb, session, surface)
	}
	// The orchestrator surface without the gate checkOrchestratorBinding
	// sets: the turn's origin is unknown, so it only reads.
	_, err := reg.Propose(context.Background(), "hand_over", args,
		tools.Binding{Surface: tools.SurfaceOrchestrator, ConversationID: fx.conv, WorkbenchID: fx.wb})
	assert.ErrorContains(t, err, "this turn's origin is unknown")
	nothingOn(t, fx.d, fx.wb, session, "no turn gate")
	var rows int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
	assert.Zero(t, rows)
	assert.False(t, armedSession(t, fx.d, session))

	text, isErr, err := ls.Call(context.Background(), "hand_over", map[string]any{"session_id": session,
		"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}, "reason": "asked"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, fmt.Sprintf("Handed #%d over to the Watchman", session))
	assert.True(t, armedSession(t, fx.d, session))
	var by string
	require.NoError(t, fx.d.QueryRow(`SELECT armed_by FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, session).Scan(&by))
	assert.Equal(t, "orchestrator", by)
	assert.Equal(t, 1, wakes, "the first hand-over wakes the learner")
}

// TestOrchestratorTurnOn_StdoutStaysClean: the first hand-over through the
// console chat's server — learning turned on, the daemon nudged and woken
// with no daemon running — writes nothing to stdout, the server's protocol.
func TestOrchestratorTurnOn_StdoutStaysClean(t *testing.T) {
	fx, ls, _, session := handOverFx(t)
	r, w, err := os.Pipe()
	require.NoError(t, err)
	prev := os.Stdout
	os.Stdout = w
	restored := false
	restore := func() {
		if !restored {
			os.Stdout, restored = prev, true
			_ = w.Close()
		}
	}
	t.Cleanup(restore)

	text, isErr, err := ls.Call(context.Background(), "hand_over", map[string]any{"session_id": session,
		"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}, "reason": "asked"})
	restore()
	out, readErr := io.ReadAll(r)
	require.NoError(t, readErr)
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Watchman learning and Agent analytics are on for this project")
	assert.Empty(t, string(out), "nothing but the protocol may reach stdout")
	var on int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM watchman_workbenches WHERE workbench_id = ?`, fx.wb).Scan(&on))
	assert.Equal(t, 1, on)
}

// The Watchman chat's start_session is Watchman's start: an agent nothing
// guards is refused before anything else is read (the workbench named here
// does not exist, so an unmarked start would fail on it instead).
func TestOrchestratorStart_IsWatchmansStart(t *testing.T) {
	opencodetest.Unguarded(t)
	opencodetest.KnownProvider(t)
	fx := newOrchestratorFx(t)
	deps := orchestratorToolDeps(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	_, err := deps.Start(context.Background(), orchestrator.StartRequest{WorkbenchID: fx.wb + 1000, Agent: "opencode", Brief: "b"})
	var refusal *workbenchfolders.Refusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, workbenchfolders.CodeAgentUnguarded, refusal.Code)
}
