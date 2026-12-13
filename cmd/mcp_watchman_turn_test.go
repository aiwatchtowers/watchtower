package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// newWatchmanTurnFx is orchestratorFx on a Watchman goal chat: a target on
// the workbench, its goal chat as fx.conv, and no turn yet. It answers the
// target's id.
func newWatchmanTurnFx(t *testing.T) (*orchestratorFx, int64) {
	t.Helper()
	clearAgentMarkers(t)
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	dir := t.TempDir()
	fx := &orchestratorFx{dbPath: filepath.Join(dir, "wt.db")}
	d, err := db.Open(fx.dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	fx.d = d
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	fx.wb, err = d.CreateWorkbench("acme-web", folder)
	require.NoError(t, err)
	target, err := d.CreateTarget(db.Target{Text: "Ship the search", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual",
		WorkbenchID: sql.NullInt64{Int64: fx.wb, Valid: true}})
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		fx.conv, err = watchmangoal.ConversationFor(tx, target)
		return err
	}))
	var stderr bytes.Buffer
	orig := mcpStderr
	mcpStderr = &stderr
	t.Cleanup(func() { mcpStderr = orig })
	return fx, target
}

// watchmanGate is the write gate the goal chat's MCP child of turn gets,
// recorded with access and running (its lock held, its env set).
func (fx *orchestratorFx) watchmanGate(t *testing.T, target int64, turn string, access db.OrchestratorTurnAccess) func(string, json.RawMessage) error {
	t.Helper()
	fx.turnWith(t, turn, "user", access)
	unlock := fx.holdLock(t, fx.conv)
	defer unlock()
	t.Setenv(orchestrator.TurnEnv, turn)
	return fx.watchmanBinding(t, target, turn).TurnGate
}

func (fx *orchestratorFx) watchmanBinding(t *testing.T, target int64, turn string) tools.Binding {
	t.Helper()
	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceWatchman, fx.conv
	mcpFlagContextType, mcpFlagContextID = db.WatchmanGoalContextType, strconv.FormatInt(target, 10)
	b, err := checkedChatBinding(fx.d, turn, nil)
	require.NoError(t, err, "a goal chat's binding never fails on its turn's access")
	require.NotNil(t, b.TurnGate)
	return b
}

// watchmanSessionCalls are the goal chat's session tools with the grants a
// phone turn needs for each (spec 2026-12-13-watchman-chat-session-control
// §4): message/stop/close need typing, restart/start start sessions and
// typing, answer_ask permissions.
var watchmanSessionCalls = []struct {
	tool, args, grants string
}{
	{"message_session", `{"session":1,"text":"x"}`, "typing"},
	{"stop_session", `{"session":1}`, "typing"},
	{"close_session", `{"session":1}`, "typing"},
	{"restart_session", `{"session":1}`, "start_sessions,typing"},
	{"start_project_session", `{"prompt":"x"}`, "start_sessions,typing"},
	{"answer_ask", `{"ask":1,"answer":"yes"}`, "permissions"},
}

// TestWatchmanTurn_MacWrites: a turn the Mac sent writes every session tool.
func TestWatchmanTurn_MacWrites(t *testing.T) {
	fx, target := newWatchmanTurnFx(t)
	gate := fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
	for _, c := range watchmanSessionCalls {
		require.NoError(t, gate(c.tool, json.RawMessage(c.args)), c.tool)
	}
}

// TestWatchmanTurn_NoOriginReadsOnly: a turn with no origin, or one whose
// MCP child fails the owner-turn checks, mounts with a gate that refuses
// every session tool — the binding itself never fails, so its cards stay.
func TestWatchmanTurn_NoOriginReadsOnly(t *testing.T) {
	t.Run("no origin", func(t *testing.T) {
		fx, target := newWatchmanTurnFx(t)
		gate := fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{})
		for _, c := range watchmanSessionCalls {
			require.ErrorContains(t, gate(c.tool, json.RawMessage(c.args)), "only reads", c.tool)
		}
	})
	t.Run("not the owner's running turn", func(t *testing.T) {
		fx, target := newWatchmanTurnFx(t)
		fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
		t.Setenv(orchestrator.TurnEnv, "t1") // no turn lock held: the turn is not running
		gate := fx.watchmanBinding(t, target, "t1").TurnGate
		for _, c := range watchmanSessionCalls {
			require.ErrorContains(t, gate(c.tool, json.RawMessage(c.args)), "only reads", c.tool)
		}
		assert.Contains(t, mcpStderr.(*bytes.Buffer).String(), "session tools only read")
	})
	t.Run("another turn's env", func(t *testing.T) {
		fx, target := newWatchmanTurnFx(t)
		fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
		fx.holdLock(t, fx.conv)
		t.Setenv(orchestrator.TurnEnv, "t0")
		gate := fx.watchmanBinding(t, target, "t1").TurnGate
		require.ErrorContains(t, gate("stop_session", json.RawMessage(`{"session":1}`)), "only reads")
	})
}

// TestWatchmanTurn_PhoneNeedsGrants: a phone turn writes a session tool only
// with the grants that tool needs; without them it is refused.
func TestWatchmanTurn_PhoneNeedsGrants(t *testing.T) {
	for _, c := range watchmanSessionCalls {
		t.Run(c.tool, func(t *testing.T) {
			sent := time.Now().UTC().Format(time.RFC3339)
			fx, target := newWatchmanTurnFx(t)
			gate := fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: c.grants, SentAt: sent})
			require.NoError(t, gate(c.tool, json.RawMessage(c.args)), "granted %s", c.grants)

			fx.turnWith(t, "t2", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "none", SentAt: sent})
			fx.holdLock(t, fx.conv)
			t.Setenv(orchestrator.TurnEnv, "t2")
			denied := fx.watchmanBinding(t, target, "t2").TurnGate
			require.ErrorIs(t, denied(c.tool, json.RawMessage(c.args)), orchestrator.ErrPhoneNotAllowed)
		})
	}
	// Each grant alone is not enough for a tool needing another.
	sent := time.Now().UTC().Format(time.RFC3339)
	fx, target := newWatchmanTurnFx(t)
	gate := fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "typing", SentAt: sent})
	require.ErrorIs(t, gate("restart_session", json.RawMessage(`{"session":1}`)), orchestrator.ErrPhoneNotAllowed)
	require.ErrorIs(t, gate("answer_ask", json.RawMessage(`{"ask":1}`)), orchestrator.ErrPhoneNotAllowed)
}

// TestWatchmanTurn_StalePhoneReadsOnly: a phone turn sent over ten minutes
// before its compose only reads, with every grant.
func TestWatchmanTurn_StalePhoneReadsOnly(t *testing.T) {
	fx, target := newWatchmanTurnFx(t)
	sent := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	gate := fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone,
		Grants: "typing,start_sessions,permissions", SentAt: sent})
	for _, c := range watchmanSessionCalls {
		require.ErrorContains(t, gate(c.tool, json.RawMessage(c.args)), "say it again to act", c.tool)
	}
}

// TestWatchmanTurn_CardToolsUngated: the three card tools pass on any turn
// — a phone turn with no grants, a stale one, one with no origin, one whose
// owner-turn checks fail — as before the gate: each only files a card the
// owner approves.
func TestWatchmanTurn_CardToolsUngated(t *testing.T) {
	sent := time.Now().UTC().Format(time.RFC3339)
	stale := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	gates := map[string]func(*testing.T) func(string, json.RawMessage) error{
		"phone none": func(t *testing.T) func(string, json.RawMessage) error {
			fx, target := newWatchmanTurnFx(t)
			return fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "none", SentAt: sent})
		},
		"stale": func(t *testing.T) func(string, json.RawMessage) error {
			fx, target := newWatchmanTurnFx(t)
			return fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone,
				Grants: "typing,start_sessions,permissions", SentAt: stale})
		},
		"no origin": func(t *testing.T) func(string, json.RawMessage) error {
			fx, target := newWatchmanTurnFx(t)
			return fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{})
		},
		"no turn row": func(t *testing.T) func(string, json.RawMessage) error {
			fx, target := newWatchmanTurnFx(t)
			return fx.watchmanBinding(t, target, "t1").TurnGate
		},
	}
	for name, gateOf := range gates {
		t.Run(name, func(t *testing.T) {
			gate := gateOf(t)
			for _, tool := range []string{"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line"} {
				require.NoError(t, gate(tool, json.RawMessage(`{"text":"x"}`)), tool)
			}
			require.Error(t, gate("stop_session", json.RawMessage(`{"session":1}`)), "a session tool is still gated")
			require.Error(t, gate("some_new_write", json.RawMessage(`{}`)), "a write with no grant entry is refused off the Mac")
		})
	}
}

// TestWatchmanTurn_CardFiledThroughRegistry: on a phone turn with no grants
// and on a stale one, the real registry behind the binding's gate files a
// card (pending, for the owner's Approve) and refuses a session tool's write
// before it reaches the tool.
func TestWatchmanTurn_CardFiledThroughRegistry(t *testing.T) {
	sent := time.Now().UTC().Format(time.RFC3339)
	stale := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	for name, access := range map[string]db.OrchestratorTurnAccess{
		"phone none": {Origin: orchestrator.OriginPhone, Grants: "none", SentAt: sent},
		"stale":      {Origin: orchestrator.OriginPhone, Grants: "typing,start_sessions,permissions", SentAt: stale},
	} {
		t.Run(name, func(t *testing.T) {
			fx, target := newWatchmanTurnFx(t)
			fx.turnWith(t, "t1", "user", access)
			unlock := fx.holdLock(t, fx.conv)
			t.Setenv(orchestrator.TurnEnv, "t1")
			b := fx.watchmanBinding(t, target, "t1")
			unlock()
			reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
			rc, err := reg.Propose(context.Background(), "watchman_instruction_set",
				json.RawMessage(`{"scope":"target","ref_id":`+strconv.FormatInt(target, 10)+`,"text":"be careful","reason":"asked"}`), b)
			require.NoError(t, err)
			assert.Equal(t, "pending", rc.Status, "a card waits for the owner's Approve")
			var rows int
			require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE tool = 'watchman_instruction_set'`).Scan(&rows))
			assert.Equal(t, 1, rows)
			require.Error(t, b.TurnGate("stop_session", json.RawMessage(`{"session_id":1}`)), "a session tool only reads")
		})
	}
}
