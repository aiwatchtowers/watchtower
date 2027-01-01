package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessionhost"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfiles"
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
	{"watchman_channel_post", `{"channel":"target:1","text":"x"}`, "typing"},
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
// every session tool — the binding itself never fails, so its tools stay mounted.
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

// TestWatchmanTurn_ChannelReadMarksOnlyInRunningTurn: read_goal_channel moves
// the goal's cursor only while its own turn runs. A child whose turn check
// failed, and one whose turn ended after the mount, read and move nothing.
func TestWatchmanTurn_ChannelReadMarksOnlyInRunningTurn(t *testing.T) {
	fx, target := newWatchmanTurnFx(t)
	_, err := fx.d.Exec(`INSERT INTO channel_posts (workbench_id, channel, text) VALUES (?, 'bench', 'note')`, fx.wb)
	require.NoError(t, err)
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	read := func(b tools.Binding) (cursors int) {
		res, err := reg.CallRead(context.Background(), "read_goal_channel", json.RawMessage(`{}`), b)
		require.NoError(t, err)
		require.Len(t, res.(map[string]any)["posts"], 1)
		require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM watchman_channel_cursors`).Scan(&cursors))
		assert.Equal(t, cursors == 1, res.(map[string]any)["marked_read"])
		return cursors
	}
	lockPath, err := chatstore.TurnLockPathFor(fx.dbPath, fx.conv)
	require.NoError(t, err)
	assert.Zero(t, read(fx.watchmanBinding(t, target, "t1")), "no turn row")

	fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
	t.Setenv(orchestrator.TurnEnv, "t1")
	assert.Zero(t, read(fx.watchmanBinding(t, target, "t1")), "no turn lock: the turn is not running")
	unlock := fx.holdLock(t, fx.conv)
	b := fx.watchmanBinding(t, target, "t1")
	unlock()
	assert.Zero(t, read(b), "the turn ended after the mount")
	// The turn crashed (its reply stays partial) and the next one took the
	// lock: until that one has its row, t1 is still the newest turn.
	fx.holdLock(t, fx.conv)
	require.NoError(t, chatstore.ClearTurnLockHolder(lockPath))
	assert.Zero(t, read(b), "a next turn composes and has not named itself")
	require.NoError(t, chatstore.WriteTurnLockHolder(lockPath, "t2"))
	assert.Zero(t, read(b), "another turn holds the lock")
	require.NoError(t, chatstore.WriteTurnLockHolder(lockPath, "t1"))
	assert.Equal(t, 1, read(b), "the running turn marks the post read")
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

// watchmanOwnCalls are the goal chat's four own tools with the grant a
// phone turn needs for each (ask #2543: they act at once, gated like the
// session tools).
var watchmanOwnCalls = []struct {
	tool, args, grants string
}{
	{"watchman_goal_set", `{"text":"x"}`, "permissions"},
	{"watchman_instruction_set", `{"text":"x"}`, "permissions"},
	{"watchman_agent_line", `{"text":"x"}`, "typing"},
	{"watchman_criterion_tasks", `{"criterion":1}`, "typing"},
}

// TestWatchmanTurn_UnattendedOnlyForACheckin: the binding says nobody is at
// the keyboard only for a check-in's turn that passed its checks.
func TestWatchmanTurn_UnattendedOnlyForACheckin(t *testing.T) {
	for _, c := range []struct {
		origin string
		want   bool
	}{
		{orchestrator.OriginWatchman, true},
		{orchestrator.OriginMac, false},
		{orchestrator.OriginPhone, false},
	} {
		t.Run(c.origin, func(t *testing.T) {
			fx, target := newWatchmanTurnFx(t)
			// A fresh send time and the grant: without them a phone turn is a
			// stale one and never reaches the flag as a phone's.
			fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: c.origin,
				Grants: "typing", SentAt: time.Now().UTC().Format(time.RFC3339)})
			fx.holdLock(t, fx.conv)
			t.Setenv(orchestrator.TurnEnv, "t1")
			b := fx.watchmanBinding(t, target, "t1")
			if !c.want {
				require.NoError(t, b.TurnGate("stop_session", json.RawMessage(`{"session":1}`)), "the owner's valid turn")
			}
			assert.Equal(t, c.want, b.Unattended)
		})
	}
	t.Run("failed binding check", func(t *testing.T) {
		fx, target := newWatchmanTurnFx(t)
		fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginWatchman})
		t.Setenv(orchestrator.TurnEnv, "t1") // no turn lock held: the turn is not running
		assert.False(t, fx.watchmanBinding(t, target, "t1").Unattended)
	})
}

// TestWatchmanTurn_NoGateRefusesAll: a turn with no origin, one with no turn
// row, and a binding with no gate at all only read — the four own tools
// included, which no longer pass on any turn (ask #2543).
func TestWatchmanTurn_NoGateRefusesAll(t *testing.T) {
	gates := map[string]func(*testing.T) func(string, json.RawMessage) error{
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
			for _, c := range watchmanOwnCalls {
				require.ErrorContains(t, gate(c.tool, json.RawMessage(c.args)), "only reads", c.tool)
			}
		})
	}
	t.Run("no gate", func(t *testing.T) {
		fx, target := newWatchmanTurnFx(t)
		reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
		b := tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: fx.conv, TurnID: "t1",
			ContextType: db.WatchmanGoalContextType, ContextID: strconv.FormatInt(target, 10)}
		for _, c := range watchmanOwnCalls {
			_, err := reg.Propose(context.Background(), c.tool, json.RawMessage(`{}`), b)
			require.ErrorContains(t, err, "only reads", c.tool)
		}
		var rows int
		require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
		assert.Zero(t, rows, "no row, no card")
	})
}

// TestWatchmanTurn_StaleTurnOnlyReads: a phone turn sent over ten minutes
// before its compose only reads, with every grant: the own tools too, and
// through the real registry nothing is filed.
func TestWatchmanTurn_StaleTurnOnlyReads(t *testing.T) {
	fx, target := newWatchmanTurnFx(t)
	stale := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone,
		Grants: "typing,start_sessions,permissions", SentAt: stale})
	unlock := fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t1")
	b := fx.watchmanBinding(t, target, "t1")
	unlock()
	for _, c := range watchmanOwnCalls {
		require.ErrorContains(t, b.TurnGate(c.tool, json.RawMessage(c.args)), "say it again to act", c.tool)
	}
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	_, err := reg.Propose(context.Background(), "watchman_instruction_set",
		json.RawMessage(`{"scope":"target","ref_id":`+strconv.FormatInt(target, 10)+`,"text":"be careful","reason":"asked"}`), b)
	require.ErrorContains(t, err, "say it again to act")
	var rows int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
	assert.Zero(t, rows)
}

// TestWatchmanTurn_GoalSetRefusedOnPhoneWithoutPermissions: a fresh phone
// turn with typing only may queue a line but not change the goal or an
// instruction; with permissions the goal is written at once.
func TestWatchmanTurn_GoalSetRefusedOnPhoneWithoutPermissions(t *testing.T) {
	sent := time.Now().UTC().Format(time.RFC3339)
	goal := func(target int64) json.RawMessage {
		return json.RawMessage(`{"target_id":` + strconv.FormatInt(target, 10) + `,"goal":"Ship it","criteria":["Tests pass"],"revision":0,"reason":"asked"}`)
	}
	fx, target := newWatchmanTurnFx(t)
	gate := fx.watchmanGate(t, target, "t1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "typing", SentAt: sent})
	require.ErrorIs(t, gate("watchman_goal_set", goal(target)), orchestrator.ErrPhoneNotAllowed)
	require.ErrorIs(t, gate("watchman_instruction_set", json.RawMessage(`{}`)), orchestrator.ErrPhoneNotAllowed)
	require.NoError(t, gate("watchman_agent_line", json.RawMessage(`{}`)), "typing is the line's grant")

	fx.turnWith(t, "t2", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "permissions", SentAt: sent})
	unlock := fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t2")
	b := fx.watchmanBinding(t, target, "t2")
	unlock()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	rc, err := reg.Propose(context.Background(), "watchman_goal_set", goal(target), b)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, rc.Error)
	g, err := watchmangoal.Get(context.Background(), fx.d, target)
	require.NoError(t, err)
	assert.Equal(t, "Ship it", g.Goal)
}

// TestWatchmanTurn_DecisionOnAnyOwnersTurn: the owner's decision needs no
// grant on a fresh phone turn and is written at once through the real
// registry; a stale turn, a turn of no origin and a check-in refuse it.
func TestWatchmanTurn_DecisionOnAnyOwnersTurn(t *testing.T) {
	const tool = "watchman_decision_record"
	args := json.RawMessage(`{"decision":"keep task 8","owner_quote":"keep task 8 for now","reason":"asked"}`)
	fx, target := newWatchmanTurnFx(t)
	for turn, c := range map[string]struct {
		access db.OrchestratorTurnAccess
		msg    string
	}{
		"stale": {db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "typing,start_sessions,permissions",
			SentAt: time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)}, "say it again to act"},
		"none":    {db.OrchestratorTurnAccess{}, "only reads"},
		"checkin": {db.OrchestratorTurnAccess{Origin: orchestrator.OriginWatchman}, orchestrator.ErrCheckinNotAllowed.Error()},
	} {
		require.ErrorContains(t, fx.watchmanGate(t, target, turn, c.access)(tool, args), c.msg, turn)
	}

	fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, SentAt: time.Now().UTC().Format(time.RFC3339)})
	_, err := fx.d.Exec(`UPDATE chat_messages SET text = 'Keep task 8 for now.' WHERE turn_id = 't1' AND role = 'user'`)
	require.NoError(t, err)
	unlock := fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t1")
	b := fx.watchmanBinding(t, target, "t1")
	unlock()
	rc, err := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d).Propose(context.Background(), tool, args, b)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, rc.Error)
	var rows int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM session_decisions WHERE decided_by = 'owner' AND target_id = ?`, target).Scan(&rows))
	assert.Equal(t, 1, rows)
}

// TestWatchmanTurn_AgentLineExecutesOnMacTurn: on a Mac turn the real tool
// set (the registry buildToolRegistry mounts, over orchestratorToolDeps;
// only the session host's answer "this session runs" is faked) queues the
// line at once as one session_messages row with the plain text and no
// header, and the row is applied. Without a running session the real
// registry fails it and queues nothing.
func TestWatchmanTurn_AgentLineExecutesOnMacTurn(t *testing.T) {
	fx, target := newWatchmanTurnFx(t)
	session := newGoalSession(t, fx, target)
	fx.turnWith(t, "t1", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
	unlock := fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t1")
	b := fx.watchmanBinding(t, target, "t1")
	unlock()
	args := json.RawMessage(`{"session_id":` + strconv.FormatInt(session, 10) + `,"text":"run the billing tests","reason":"asked"}`)
	// The machine's own session host and data root stay out of sight: a
	// socket nothing listens on (short: a unix path has ~104 bytes), a
	// temporary home.
	sockDir, err := os.MkdirTemp("", "wtsock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv(sessionhost.SocketEnv, filepath.Join(sockDir, "h.sock"))
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws"}

	rc, err := buildToolRegistry(cfg, fx.d).Propose(context.Background(), "watchman_agent_line", args, b)
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status, "no session host runs it")
	assert.Contains(t, rc.Error, "nothing was queued")

	deps := orchestratorToolDeps(cfg, fx.d)
	deps.Run = func(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
		return askanswer.LiveRun{SessionID: id, Run: 1, Agent: "claude"}, id == session, nil
	}
	reg := tools.New(fx.d)
	for _, tool := range watchmangoal.ChatTools(deps.GoalChatDeps()) {
		require.NoError(t, reg.Register(tool))
	}
	rc, err = reg.Propose(context.Background(), "watchman_agent_line", args, b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	var text string
	var from sql.NullInt64
	require.NoError(t, fx.d.QueryRow(`SELECT text, from_session_id FROM session_messages WHERE to_session_id = ?`, session).Scan(&text, &from))
	assert.Equal(t, "run the billing tests", text, "the owner's words, no header")
	assert.False(t, from.Valid)
}

// newGoalSession is an agent session of target on fx's workbench, handed
// to Watchman.
func newGoalSession(t *testing.T, fx *orchestratorFx, target int64) int64 {
	t.Helper()
	res, err := fx.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid', ?)`, fx.wb, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = fx.d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now().UTC(), ArmedBy: "desktop"})
	require.NoError(t, err)
	return id
}

// checkinCmdFx is newWatchmanTurnFx with the goal chat's real tools over
// orchestratorToolDeps, only the session host faked: runs are the live
// sessions, stops and starts what reached the host.
type checkinCmdFx struct {
	*orchestratorFx
	target int64
	reg    *tools.Registry
	runs   map[int64]bool
	stops  []int64
	starts []watchmanact.StartPlace
	closes []int64
	// endTurn ends the running turn as its process does: its name goes, then
	// its lock.
	endTurn func()
}

// noCheckinHost is a session host that runs nothing.
type noCheckinHost struct{}

func (noCheckinHost) Live(context.Context, int64) (askanswer.LiveRun, bool, error) {
	return askanswer.LiveRun{}, false, nil
}

func (noCheckinHost) Deliver(context.Context, askanswer.DeliverRequest) (askanswer.DeliverResult, error) {
	return askanswer.DeliverResult{}, errors.New("no host")
}

func newCheckinCmdFx(t *testing.T) *checkinCmdFx {
	t.Helper()
	base, target := newWatchmanTurnFx(t)
	fx := &checkinCmdFx{orchestratorFx: base, target: target, runs: map[int64]bool{}}
	// The machine's own session host and data root stay out of sight.
	sockDir, err := os.MkdirTemp("", "wtsock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv(sessionhost.SocketEnv, filepath.Join(sockDir, "h.sock"))
	t.Setenv("HOME", t.TempDir())

	deps := orchestratorToolDeps(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	deps.Run = func(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
		if !fx.runs[id] {
			return askanswer.LiveRun{}, false, nil
		}
		return askanswer.LiveRun{SessionID: id, Run: 1, Agent: "claude"}, true, nil
	}
	deps.Stop = func(_ context.Context, id int64, _ uint64) error {
		fx.stops = append(fx.stops, id)
		delete(fx.runs, id)
		return nil
	}
	deps.StartIn = func(_ context.Context, p watchmanact.StartPlace) (int64, error) {
		fx.starts = append(fx.starts, p)
		res, err := fx.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
			VALUES (?, 'claude', 'started', ?, ?, ?)`, p.WorkbenchID, p.Dir, "started-"+strconv.Itoa(len(fx.starts)), p.TargetID)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	deps.CheckFolder = func(context.Context, int64, int64, bool) error { return nil }
	deps.CheckAgent = func(context.Context, string) error { return nil }
	deps.Close = func(_ context.Context, _, id int64) (orchestrator.CloseOutcome, error) {
		fx.closes = append(fx.closes, id)
		return orchestrator.CloseOutcome{Summary: "removed the worktree"}, nil
	}
	deps.NotifyClosed = func(context.Context, int64, int64) error { return nil }
	deps.RemoveFolder = func(context.Context, int64) error { return nil }
	deps.ChatsGone = func([]int64) {}
	deps.Answer = askanswer.New(askanswer.Deps{DB: fx.d, Sessions: noCheckinHost{}}).Answer
	deps.CloseReady = func(context.Context, int64, int64) error { return nil }
	deps.AskParked = func(context.Context, int64, string) (string, bool, error) { return "", false, nil }
	deps.WakeMessages, deps.WakeLearner = func() {}, func() {}

	fx.reg = tools.New(fx.d)
	all := append(orchestrator.WriteTools(deps), orchestrator.GoalTools(deps)...)
	for _, tool := range append(all, watchmangoal.ChatTools(deps.GoalChatDeps())...) {
		require.NoError(t, fx.reg.Register(tool))
	}
	return fx
}

// session is a running session of the goal's tree with an open ask, handed to
// Watchman or not.
func (fx *checkinCmdFx) session(t *testing.T, armed bool) (id, ask int64) {
	t.Helper()
	id = newGoalSession(t, fx.orchestratorFx, fx.target)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, "uuid-"+strconv.FormatInt(id, 10), id)
	require.NoError(t, err)
	// The ledger keeps the insert's id as an earlier conversation, which would
	// read as one whose transcript is lost; the session has had one only.
	_, err = fx.d.Exec(`DELETE FROM terminal_session_agent_sessions WHERE terminal_session_id = ? AND agent_session_id = 'uuid'`, id)
	require.NoError(t, err)
	if !armed {
		_, err = fx.d.Exec(`DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, id)
		require.NoError(t, err)
	}
	res, err := fx.d.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, summary)
		VALUES (?, ?, 'question', 'Which report first?', 'pick')`, fx.wb, id)
	require.NoError(t, err)
	ask, err = res.LastInsertId()
	require.NoError(t, err)
	fx.runs[id] = true
	return id, ask
}

// turn is the binding of a running turn from origin. The turn runs until the
// next one starts, fx.endTurn or the test's end.
func (fx *checkinCmdFx) turn(t *testing.T, turn, origin string) tools.Binding {
	t.Helper()
	if fx.endTurn != nil {
		fx.endTurn()
		fx.endTurn = nil
	}
	fx.turnWith(t, turn, "user", db.OrchestratorTurnAccess{Origin: origin})
	return fx.rerun(t, turn)
}

// rerun is the binding of a turn already written, running again in a new
// process.
func (fx *checkinCmdFx) rerun(t *testing.T, turn string) tools.Binding {
	t.Helper()
	if fx.endTurn != nil {
		fx.endTurn()
		fx.endTurn = nil
	}
	unlock := fx.holdLock(t, fx.conv)
	lockPath, err := chatstore.TurnLockPathFor(fx.dbPath, fx.conv)
	require.NoError(t, err)
	require.NoError(t, chatstore.WriteTurnLockHolder(lockPath, turn))
	fx.endTurn = func() {
		require.NoError(t, chatstore.ClearTurnLockHolder(lockPath))
		unlock()
	}
	t.Setenv(orchestrator.TurnEnv, turn)
	return fx.watchmanBinding(t, fx.target, turn)
}

func (fx *checkinCmdFx) count(t *testing.T, q string, args ...any) (n int) {
	t.Helper()
	require.NoError(t, fx.d.QueryRow(q, args...).Scan(&n))
	return n
}

// TestWATCHMAN10_CheckinActsOnlyOnArmed: a check-in acts on a session of the
// goal's tree handed to Watchman; on one that is not, it changes nothing: no
// row, no line, no stop, no start, no answer. The owner's own turn acts on
// that same session (watchman_agent_line excepted: it types only into
// sessions handed to Watchman, whoever asks).
func TestWATCHMAN10_CheckinActsOnlyOnArmed(t *testing.T) {
	sessionArgs := func(id, _ int64) map[string]any { return map[string]any{"session_id": id} }
	lineArgs := func(id, _ int64) map[string]any {
		return map[string]any{"session_id": id, "text": "run the billing tests"}
	}
	for _, c := range []struct {
		tool string
		args func(session, ask int64) map[string]any
		// done counts what the call left behind for the session.
		done func(t *testing.T, fx *checkinCmdFx, session, ask int64) int
		// armedOnly: refused in the owner's turn too.
		armedOnly bool
		// speaks: it reaches a sub-session covered through its parent.
		speaks bool
	}{
		{tool: "message_session", args: lineArgs, done: queuedLines, speaks: true},
		{tool: "watchman_agent_line", args: lineArgs, done: queuedLines, armedOnly: true, speaks: true},
		{tool: "restart_session", args: sessionArgs, done: func(_ *testing.T, fx *checkinCmdFx, _, _ int64) int { return len(fx.starts) }},
		{tool: "stop_session", args: sessionArgs, done: func(_ *testing.T, fx *checkinCmdFx, _, _ int64) int { return len(fx.stops) }},
		{tool: "close_session", args: sessionArgs, done: func(_ *testing.T, fx *checkinCmdFx, _, _ int64) int { return len(fx.closes) }},
		{tool: "answer_ask", speaks: true, args: func(_, ask int64) map[string]any {
			return map[string]any{"ask_id": ask, "answer": map[string]any{"note": "yes"}}
		}, done: func(t *testing.T, fx *checkinCmdFx, _, ask int64) int {
			return fx.count(t, `SELECT COUNT(*) FROM owner_asks WHERE id = ? AND status = 'answered'`, ask)
		}},
	} {
		t.Run(c.tool, func(t *testing.T) {
			fx := newCheckinCmdFx(t)
			armed, armedAsk := fx.session(t, true)
			idle, idleAsk := fx.session(t, false)
			propose := func(b tools.Binding, session, ask int64) (tools.Receipt, error) {
				args := c.args(session, ask)
				args["reason"] = "unblocks the goal"
				raw, err := json.Marshal(args)
				require.NoError(t, err)
				return fx.reg.Propose(context.Background(), c.tool, raw, b)
			}

			checkin := fx.turn(t, "c1", orchestrator.OriginWatchman)
			_, err := propose(checkin, idle, idleAsk)
			require.ErrorContains(t, err, "session #"+strconv.FormatInt(idle, 10)+" is not handed to Watchman; report it")
			assert.Zero(t, c.done(t, fx, idle, idleAsk), "nothing done")
			assert.Empty(t, fx.stops)
			assert.Empty(t, fx.starts)
			assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM session_messages`))
			assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM agent_actions`), "a refused write files nothing")

			rc, err := propose(checkin, armed, armedAsk)
			require.NoError(t, err)
			require.Equal(t, "applied", rc.Status, rc.Error)
			assert.Equal(t, 1, c.done(t, fx, armed, armedAsk))

			// A sub-session covered only through its parent: it is written to
			// and its ask answered; its life is not the check-in's.
			parent, _ := fx.session(t, true)
			child, childAsk := fx.session(t, false)
			_, err = fx.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
			require.NoError(t, err)
			childBefore := c.done(t, fx, child, childAsk)
			rc, err = propose(checkin, child, childAsk)
			if c.speaks {
				require.NoError(t, err)
				require.Equal(t, "applied", rc.Status, rc.Error)
				assert.Equal(t, childBefore+1, c.done(t, fx, child, childAsk))
			} else {
				require.ErrorContains(t, err, "with Watchman only through session #"+strconv.FormatInt(parent, 10))
				assert.Equal(t, childBefore, c.done(t, fx, child, childAsk))
			}

			before := c.done(t, fx, idle, idleAsk)
			rc, err = propose(fx.turn(t, "t2", orchestrator.OriginMac), idle, idleAsk)
			if c.armedOnly {
				require.Error(t, err)
				assert.Equal(t, before, c.done(t, fx, idle, idleAsk))
				return
			}
			require.NoError(t, err)
			require.Equal(t, "applied", rc.Status, "the owner's own turn: %s", rc.Error)
			assert.Equal(t, before+1, c.done(t, fx, idle, idleAsk))
		})
	}
}

func queuedLines(t *testing.T, fx *checkinCmdFx, session, _ int64) int {
	t.Helper()
	return fx.count(t, `SELECT COUNT(*) FROM session_messages WHERE to_session_id = ?`, session)
}

// TestCheckin_CreateTargetsRerunCreatesOnce: a check-in's turn dies after its
// create_targets and before the reply. The rerun of the slot has the same turn
// id: it is told what was created, and the board holds one set.
func TestCheckin_CreateTargetsRerunCreatesOnce(t *testing.T) {
	fx := newCheckinCmdFx(t)
	fx.session(t, true)
	for _, tool := range orchestrator.BoardTools([]*tools.Tool{
		tools.NewCreateTargets(workbenchfiles.New(t.TempDir()), func() string { return "" }, nil),
	}) {
		require.NoError(t, fx.reg.Register(tool))
	}
	args := json.RawMessage(`{"items":[{"key":"a","text":"Add the export"},{"text":"Test the export","parent_key":"a"}],"reason":"the plan has them"}`)
	const slot = "checkin-1-20261229T090000Z"
	rc, err := fx.reg.Propose(context.Background(), "create_targets", args, fx.turn(t, slot, orchestrator.OriginWatchman))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "%s", rc.Error)
	created := fx.count(t, `SELECT id FROM targets WHERE text = 'Add the export' AND parent_id = ?`, fx.target)

	_, err = fx.reg.Propose(context.Background(), "create_targets", args, fx.rerun(t, slot))
	require.ErrorContains(t, err, "already done in this check-in")
	require.ErrorContains(t, err, `"target_id":`+strconv.Itoa(created))
	assert.Equal(t, 2, fx.count(t, `SELECT COUNT(*) FROM targets WHERE text LIKE '%the export'`))
	assert.Equal(t, 1, fx.count(t, `SELECT COUNT(*) FROM agent_actions WHERE tool = 'create_targets'`))
}

// TestCheckin_CriterionTasksOncePerCriterion: a rerun of a check-in's slot
// with other tasks for the same criterion is refused with the stored result;
// another criterion passes; each call counts in the check-in's budget.
func TestCheckin_CriterionTasksOncePerCriterion(t *testing.T) {
	fx := newCheckinCmdFx(t)
	fx.session(t, true)
	ctx := context.Background()
	goal, err := watchmangoal.Set(ctx, fx.d, watchmangoal.SetRequest{TargetID: fx.target, Goal: "Ship the export",
		Criteria: []string{"The file opens", "Tests pass"}, By: "owner_ui"})
	require.NoError(t, err)
	task := func(text string) int64 {
		t.Helper()
		res, err := fx.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id) VALUES (?, '2026-12-10', '2026-12-10', ?, ?)`,
			text, fx.wb, fx.target)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	first, second := task("Write the export"), task("Test the export")
	link := func(b tools.Binding, criterion int, ids ...int64) (tools.Receipt, error) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"criterion": criterion, "revision": goal.Revision, "target_ids": ids, "reason": "they deliver it"})
		require.NoError(t, err)
		return fx.reg.Propose(ctx, "watchman_criterion_tasks", raw, b)
	}
	links := func() int { return fx.count(t, `SELECT COUNT(*) FROM watchman_criterion_tasks`) }
	stored := func(id int64) int {
		return fx.count(t, `SELECT COUNT(*) FROM watchman_criterion_tasks WHERE target_id = ?`, id)
	}

	const slot = "checkin-1-20261229T090000Z"
	rc, err := link(fx.turn(t, slot, orchestrator.OriginWatchman), 1, first)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)

	rerun := fx.rerun(t, slot)
	_, err = link(rerun, 1, second)
	require.ErrorContains(t, err, "already done in this check-in")
	require.ErrorContains(t, err, `"target_ids":[`+strconv.FormatInt(first, 10)+`]`)
	assert.Equal(t, []int{1, 1}, []int{links(), stored(first)}, "the first list stands")

	rc, err = link(rerun, 2, second)
	require.NoError(t, err, "another criterion")
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, 2, links())

	// Two of the budget are used: the rest, then no more.
	for range orchestrator.CheckinBudget - 2 {
		_, err := fx.d.InsertAgentAction(db.AgentAction{Tool: "message_session", Surface: tools.SurfaceWatchman,
			ConversationID: rerun.ConversationID, TurnID: slot, ArgsJSON: `{}`, Status: "applied"})
		require.NoError(t, err)
	}
	_, err = link(rerun, 2, first)
	require.ErrorContains(t, err, orchestrator.ErrCheckinBudget.Error())

	// The owner's turn sets it again.
	rc, err = link(fx.turn(t, "t2", orchestrator.OriginMac), 1, second)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, []int{2, 0}, []int{links(), stored(first)})
}

// TestCheckin_BoundsReachTheBinding: the MCP child of a check-in's turn gets
// the check-in's budget, cards and read gate; the owner's turn gets none.
func TestCheckin_BoundsReachTheBinding(t *testing.T) {
	fx := newCheckinCmdFx(t)
	armed, _ := fx.session(t, true)
	line := json.RawMessage(`{"session_id":` + strconv.FormatInt(armed, 10) + `,"text":"run the billing tests","reason":"unblocks"}`)
	checkin := fx.turn(t, "c1", orchestrator.OriginWatchman)
	require.NotNil(t, checkin.ReadGate)
	require.Error(t, checkin.ReadGate("search_knowledge"))
	require.Error(t, checkin.ReadGate("get_knowledge_document"))
	require.NoError(t, checkin.ReadGate("get_target"))
	require.NotNil(t, checkin.CardOnly)
	assert.True(t, checkin.CardOnly("watchman_goal_set"))
	assert.False(t, checkin.CardOnly("message_session"))
	assert.False(t, checkin.AskOnly)
	assert.False(t, checkin.CardOnly("create_targets"))
	assert.NotNil(t, checkin.AdmitTx)

	for range orchestrator.CheckinBudget {
		_, err := fx.d.InsertAgentAction(db.AgentAction{Tool: "message_session", Surface: tools.SurfaceWatchman,
			ConversationID: checkin.ConversationID, TurnID: "c1", ArgsJSON: `{}`, Status: "applied"})
		require.NoError(t, err)
	}
	_, err := fx.reg.Propose(context.Background(), "message_session", line, checkin)
	require.ErrorContains(t, err, orchestrator.ErrCheckinBudget.Error())
	assert.Zero(t, queuedLines(t, fx, armed, 0))

	owner := fx.turn(t, "t2", orchestrator.OriginMac)
	assert.Nil(t, owner.CardOnly)
	assert.Nil(t, owner.ReadGate)
	assert.False(t, owner.Unattended)
	assert.Nil(t, owner.AdmitTx)
}

// TestCheckin_RerunActsOncePerSubject: a second MCP child of one check-in slot
// repeats a write in other words: refused, the session gets one line. The
// owner's turn repeats it freely.
func TestCheckin_RerunActsOncePerSubject(t *testing.T) {
	fx := newCheckinCmdFx(t)
	armed, _ := fx.session(t, true)
	send := func(b tools.Binding, text string) (tools.Receipt, error) {
		raw, err := json.Marshal(map[string]any{"session_id": armed, "text": text, "reason": "unblocks"})
		require.NoError(t, err)
		return fx.reg.Propose(context.Background(), "message_session", raw, b)
	}
	rc, err := send(fx.turn(t, "checkin-5-1700000000", orchestrator.OriginWatchman), "run the billing tests")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	_, err = send(fx.watchmanBinding(t, fx.target, "checkin-5-1700000000"), "please check billing again")
	require.ErrorContains(t, err, "already done in this check-in")
	assert.Equal(t, 1, queuedLines(t, fx, armed, 0))

	owner := fx.turn(t, "t2", orchestrator.OriginMac)
	for range 2 {
		rc, err = send(owner, "run the billing tests")
		require.NoError(t, err)
		require.Equal(t, "applied", rc.Status, rc.Error)
	}
	assert.Equal(t, 3, queuedLines(t, fx, armed, 0))
}

// TestCheckin_EndedTurnWritesNothing: an MCP child that outlives its check-in
// (cancelled, its lock released) writes nothing more.
func TestCheckin_EndedTurnWritesNothing(t *testing.T) {
	fx := newCheckinCmdFx(t)
	armed, _ := fx.session(t, true)
	stop := json.RawMessage(`{"session_id":` + strconv.FormatInt(armed, 10) + `,"reason":"unblocks"}`)
	checkin := fx.turn(t, "c1", orchestrator.OriginWatchman)
	fx.endTurn()
	_, err := fx.reg.Propose(context.Background(), "stop_session", stop, checkin)
	require.ErrorContains(t, err, "this check-in has ended")
	assert.Empty(t, fx.stops)
	assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM agent_actions`))
}

// TestCheckin_LabelAskedOncePerPassedText: a text the label let through is
// not paid for again; a parked one and a failed call are asked again.
func TestCheckin_LabelAskedOncePerPassedText(t *testing.T) {
	calls := map[string]int{}
	label := rememberNotParked(func(_ context.Context, text string) (bool, string, error) {
		calls[text]++
		switch text {
		case "parked":
			return true, "a trade-off", nil
		case "failed":
			return false, "", errors.New("no model")
		}
		return false, "", nil
	})
	for range 2 {
		parked, _, err := label(context.Background(), "clear")
		require.NoError(t, err)
		assert.False(t, parked)
		parked, reason, err := label(context.Background(), "parked")
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, "a trade-off", reason)
		_, _, err = label(context.Background(), "failed")
		require.Error(t, err)
	}
	assert.Equal(t, map[string]int{"clear": 1, "parked": 2, "failed": 2}, calls)
}

// TestWatchmanTurn_CheckinOnlyFilesCards: a check-in turn (origin watchman)
// acts on a session handed to Watchman and is refused on one that is not; a
// goal and an instruction it only files as cards the owner approves, though
// their seeded trust is execute (00234); a tool outside its list is refused.
// A refused write files nothing. An owner turn in the same chat keeps its
// execute trust (#3014).
func TestWatchmanTurn_CheckinOnlyFilesCards(t *testing.T) {
	fx := newCheckinCmdFx(t)
	target, reg := fx.target, fx.reg
	armed, _ := fx.session(t, true)
	idle, _ := fx.session(t, false)
	b := fx.turn(t, "c2", orchestrator.OriginWatchman)
	for _, name := range []string{"ask_owner", "watchman_goal_undo", "start_session"} {
		require.ErrorIs(t, b.TurnGate(name, json.RawMessage(`{}`)), orchestrator.ErrCheckinNotAllowed, name)
	}
	stop := func(id int64) json.RawMessage {
		return json.RawMessage(`{"session_id":` + strconv.FormatInt(id, 10) + `,"reason":"unblocks"}`)
	}
	_, err := reg.Propose(context.Background(), "stop_session", stop(idle), b)
	require.ErrorContains(t, err, "not handed to Watchman; report it")
	require.Zero(t, fx.count(t, `SELECT COUNT(*) FROM agent_actions`), "a refused write files nothing")
	require.Empty(t, fx.stops)
	rc, err := reg.Propose(context.Background(), "stop_session", stop(armed), b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, []int64{armed}, fx.stops)

	for _, name := range orchestrator.CheckinCards {
		trust, err := reg.Trust(name, tools.SurfaceWatchman)
		require.NoError(t, err)
		require.Equal(t, tools.TrustExecute, trust, "the seeded trust a check-in must not use: %s", name)
	}
	instruction := func(text string) json.RawMessage {
		return json.RawMessage(`{"scope":"target","ref_id":` + strconv.FormatInt(target, 10) + `,"text":"` + text + `","reason":"unblocks"}`)
	}
	rc, err = reg.Propose(context.Background(), "watchman_instruction_set", instruction("be careful"), b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "a check-in's proposal is a card, whatever the trust")
	rc, err = reg.Propose(context.Background(), "watchman_goal_set", json.RawMessage(`{"target_id":`+strconv.FormatInt(target, 10)+
		`,"goal":"Ship it","criteria":["Tests pass"],"revision":0,"reason":"unblocks"}`), b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "a check-in's proposal is a card, whatever the trust")
	assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM watchman_instructions`), "nothing changes before the owner approves")
	assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM watchman_goals WHERE goal = 'Ship it'`), "nothing changes before the owner approves")

	owner := fx.turn(t, "t3", orchestrator.OriginMac)
	rc, err = reg.Propose(context.Background(), "watchman_instruction_set", instruction("ship it"), owner)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, "the owner's turn keeps its execute trust: %s", rc.Error)
	var text string
	require.NoError(t, fx.d.QueryRow(`SELECT text FROM watchman_instructions WHERE scope = 'target' AND ref_id = ?`, target).Scan(&text))
	assert.Equal(t, "ship it", text)
}
