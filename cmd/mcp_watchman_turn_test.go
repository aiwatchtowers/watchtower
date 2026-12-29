package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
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

// watchmanOwnCalls are the goal chat's three own tools with the grant a
// phone turn needs for each (ask #2543: they act at once, gated like the
// session tools).
var watchmanOwnCalls = []struct {
	tool, args, grants string
}{
	{"watchman_goal_set", `{"text":"x"}`, "permissions"},
	{"watchman_instruction_set", `{"text":"x"}`, "permissions"},
	{"watchman_agent_line", `{"text":"x"}`, "typing"},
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
// row, and a binding with no gate at all only read — the three own tools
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

// TestWatchmanTurn_CheckinOnlyFilesCards: a check-in turn (origin watchman,
// #3048 D4) may only file the goal chat's three proposals, each as a card
// the owner approves, though their seeded trust is execute (00234); every
// other write is refused and writes nothing. An owner turn in the same chat
// keeps its execute trust (#3014).
func TestWatchmanTurn_CheckinOnlyFilesCards(t *testing.T) {
	fx, target := newWatchmanTurnFx(t)
	gate := fx.watchmanGate(t, target, "c1", db.OrchestratorTurnAccess{Origin: orchestrator.OriginWatchman})
	for _, c := range watchmanSessionCalls {
		require.ErrorIs(t, gate(c.tool, json.RawMessage(c.args)), orchestrator.ErrCheckinNotAllowed, c.tool)
	}
	for _, c := range watchmanOwnCalls {
		require.NoError(t, gate(c.tool, json.RawMessage(c.args)), c.tool)
	}

	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	trust, err := reg.Trust("watchman_instruction_set", tools.SurfaceWatchman)
	require.NoError(t, err)
	require.Equal(t, tools.TrustExecute, trust, "the seeded trust a check-in must not use")

	fx.turnWith(t, "c2", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginWatchman})
	unlock := fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "c2")
	b := fx.watchmanBinding(t, target, "c2")
	unlock()
	for _, c := range []struct{ tool, args string }{
		{"answer_ask", `{"ask":1,"answer":"yes","reason":"unblocks"}`},
		{"close_session", `{"session":1,"reason":"done"}`},
	} {
		_, err := reg.Propose(context.Background(), c.tool, json.RawMessage(c.args), b)
		require.ErrorContains(t, err, orchestrator.ErrCheckinNotAllowed.Error(), c.tool)
	}
	var rows int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
	require.Zero(t, rows, "a refused write files nothing")

	instruction := func(text string) json.RawMessage {
		return json.RawMessage(`{"scope":"target","ref_id":` + strconv.FormatInt(target, 10) + `,"text":"` + text + `","reason":"unblocks"}`)
	}
	rc, err := reg.Propose(context.Background(), "watchman_instruction_set", instruction("be careful"), b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "a check-in's proposal is a card, whatever the trust")
	var stored int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM watchman_instructions`).Scan(&stored))
	assert.Zero(t, stored, "nothing changes before the owner approves")

	fx.turnWith(t, "t3", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
	unlock = fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t3")
	owner := fx.watchmanBinding(t, target, "t3")
	unlock()
	rc, err = reg.Propose(context.Background(), "watchman_instruction_set", instruction("ship it"), owner)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, "the owner's turn keeps its execute trust: %s", rc.Error)
	var text string
	require.NoError(t, fx.d.QueryRow(`SELECT text FROM watchman_instructions WHERE scope = 'target' AND ref_id = ?`, target).Scan(&text))
	assert.Equal(t, "ship it", text)
}
