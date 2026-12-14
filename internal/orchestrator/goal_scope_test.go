package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// goalFx is toolFx plus one goal T of the project and its Watchman chat:
// in, a running session on T; out, a running session of the same project on
// another target, so in the workbench but not in T's tree.
type goalFx struct {
	*toolFx
	goal, other, conv int64
	in, out           int64
}

func newGoalFx(t *testing.T) *goalFx {
	t.Helper()
	fx := &goalFx{toolFx: newToolFx(t)}
	fx.goal = newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	fx.other = newTarget(t, fx.d, fx.wb, "feature/search", "in_progress")
	fx.conv = exec(t, fx.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.WatchmanGoalContextType, strconv.FormatInt(fx.goal, 10))
	fx.in = newSession(t, fx.d, fx.wb, "billing", fx.goal)
	fx.out = newSession(t, fx.d, fx.wb, "search", fx.other)
	fx.running(fx.in, 1)
	fx.running(fx.out, 1)
	return fx
}

// goalBinding is the goal chat's binding on the Mac's turn: GoalTargetID
// comes from the context when the binding goes live, as in the chat child.
func (fx *goalFx) goalBinding() tools.Binding {
	return tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: fx.conv, ContextType: db.WatchmanGoalContextType,
		ContextID: strconv.FormatInt(fx.goal, 10), WorkbenchID: fx.wb, TurnID: "t1",
		TurnGate: WatchmanTurnGate(ParseAccess(OriginMac, ""))}
}

// callGoal proposes tool from the goal chat; the seeded execute trust
// (migration 00233) applies it at once.
func (fx *goalFx) callGoal(reg *tools.Registry, tool string, args map[string]any) (tools.Receipt, error) {
	fx.t.Helper()
	args["reason"] = "the owner asked"
	raw, err := json.Marshal(args)
	require.NoError(fx.t, err)
	return reg.Propose(context.Background(), tool, raw, fx.goalBinding())
}

// refusedOnGoal asserts the goal chat's call is refused with msg and writes
// no row.
func (fx *goalFx) refusedOnGoal(tool string, args map[string]any, msg string) {
	fx.t.Helper()
	before := fx.count(`SELECT COUNT(*) FROM agent_actions`)
	_, err := fx.callGoal(fx.reg, tool, args)
	var verr *tools.ValidationError
	require.ErrorAs(fx.t, err, &verr, tool)
	assert.Equal(fx.t, msg, verr.Msg, tool)
	assert.Equal(fx.t, before, fx.count(`SELECT COUNT(*) FROM agent_actions`), "a refusal writes no row")
}

// appliedOn asserts a receipt applied.
func appliedOn(t *testing.T, rc tools.Receipt, err error, what string) {
	t.Helper()
	require.NoError(t, err, what)
	require.Equal(t, "applied", rc.Status, "%s: %s", what, rc.Error)
}

func notInTree(id int64) string { return fmt.Sprintf("session #%d is not in this goal's sessions", id) }

// TestGoalScope_MessageSession: the goal chat types only into its tree's
// sessions; the console's same call on the same session passes.
func TestGoalScope_MessageSession(t *testing.T) {
	fx := newGoalFx(t)
	fx.refusedOnGoal("message_session", map[string]any{"session_id": fx.out, "text": "hello"}, notInTree(fx.out))
	rc, err := fx.callGoal(fx.reg, "message_session", map[string]any{"session_id": fx.in, "text": "hello"})
	appliedOn(t, rc, err, "in the tree")
	rc, err = fx.call("message_session", map[string]any{"session_id": fx.out, "text": "hello"})
	appliedOn(t, rc, err, "the console")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ?`, fx.out))
	// The goal chat's row names its goal, the tree scope (re-checked when
	// typed); the console's names none.
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ? AND goal_target_id = ? AND goal_armed = 0`, fx.in, fx.goal))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ? AND goal_target_id IS NULL`, fx.out))
}

// TestGoalScope_StopSession: the goal chat stops only its tree's sessions.
func TestGoalScope_StopSession(t *testing.T) {
	fx := newGoalFx(t)
	fx.refusedOnGoal("stop_session", map[string]any{"session_id": fx.out}, notInTree(fx.out))
	assert.Empty(t, fx.fake.stops)
	rc, err := fx.callGoal(fx.reg, "stop_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "in the tree")
	rc, err = fx.call("stop_session", map[string]any{"session_id": fx.out})
	appliedOn(t, rc, err, "the console")
	assert.Equal(t, [][2]int64{{fx.in, 1}, {fx.out, 1}}, fx.fake.stops)
}

// TestGoalScope_RestartSession: the goal chat restarts only its tree's
// sessions; a refused restart stops nothing.
func TestGoalScope_RestartSession(t *testing.T) {
	fx := newGoalFx(t)
	fx.refusedOnGoal("restart_session", map[string]any{"session_id": fx.out}, notInTree(fx.out))
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
	rc, err := fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "in the tree")
	rc, err = fx.call("restart_session", map[string]any{"session_id": fx.out})
	appliedOn(t, rc, err, "the console")
	assert.Len(t, fx.fake.startIns, 2)
}

// TestGoalScope_AnswerAsk: the goal chat answers only an ask of its tree's
// sessions; an ask with no session is not the goal's either.
func TestGoalScope_AnswerAsk(t *testing.T) {
	fx := newGoalFx(t)
	answer := map[string]any{"note": "yes"}
	outAsk := newAsk(t, fx.d, fx.wb, fx.out, "Which?", "pick")
	noSession := exec(t, fx.d, `INSERT INTO owner_asks (project_id, session_id, kind, title, summary) VALUES (?, NULL, 'question', 'Which?', 'pick')`, fx.wb)
	inAsk := newAsk(t, fx.d, fx.wb, fx.in, "Which?", "pick")
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": outAsk, "answer": answer},
		fmt.Sprintf("ask #%d is not from this goal's sessions", outAsk))
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": noSession, "answer": answer},
		fmt.Sprintf("ask #%d is not from this goal's sessions", noSession))
	assert.Zero(t, fx.fake.answers)
	fx.fake.delivery = askanswer.DeliveryHeld // the line goes through the queue
	rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": inAsk, "answer": answer})
	appliedOn(t, rc, err, "in the tree")
	rc, err = fx.call("answer_ask", map[string]any{"ask_id": outAsk, "answer": answer})
	appliedOn(t, rc, err, "the console")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ? AND goal_target_id = ? AND goal_armed = 0`, fx.in, fx.goal))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ? AND goal_target_id IS NULL`, fx.out))
}

// TestGoalScope_StartProjectSession: the goal chat starts sessions only on a
// target under its goal, and hands nothing over (that is the project chat's
// hand-over, TestMCP_NoWatchmanSettingsWrite); the console's start on the
// other target passes.
func TestGoalScope_StartProjectSession(t *testing.T) {
	fx := newGoalFx(t)
	child := exec(t, fx.d, `INSERT INTO targets (text, period_start, period_end, status, project_id, parent_id)
		VALUES ('feature/billing-ui', '2026-12-01', '2026-12-31', 'todo', ?, ?)`, fx.wb, fx.goal)
	fx.refusedOnGoal("start_project_session", map[string]any{"target_id": fx.other},
		fmt.Sprintf("target #%d is not under this goal", fx.other))
	fx.refusedOnGoal("start_project_session", map[string]any{"target_id": child, "watchman": map[string]any{"goal": "ship"}},
		"hand a session over from the project chat")
	assert.Empty(t, fx.fake.starts)
	for _, target := range []int64{fx.goal, child} {
		rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"target_id": target})
		appliedOn(t, rc, err, "under the goal")
	}
	rc, err := fx.call("start_project_session", map[string]any{"target_id": fx.other})
	appliedOn(t, rc, err, "the console")
	assert.Len(t, fx.fake.starts, 3)
}

// TestGoalScope_RecheckedUnderLock: the tree is read again under the apply
// lock. A session that left the tree while the write waited for the lock
// (the owner moved its target) is refused there: the row fails, nothing is
// queued.
func TestGoalScope_RecheckedUnderLock(t *testing.T) {
	fx := newGoalFx(t)
	reg := tools.New(fx.d)
	for _, tl := range WriteTools(fx.fake.deps()) {
		if tl.Name == "message_session" {
			lock := tl.ApplyLock
			tl.ApplyLock = func(ctx context.Context, d *db.DB, row *db.AgentAction) (func(), error) {
				exec(t, fx.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, fx.other, fx.in)
				return lock(ctx, d, row)
			}
		}
		require.NoError(t, reg.Register(tl))
	}
	rc, err := fx.callGoal(reg, "message_session", map[string]any{"session_id": fx.in, "text": "hello"})
	require.NoError(t, err, "in the tree when proposed")
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, notInTree(fx.in), rc.Error)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestGoalScope_OrchestratorBindingUnchanged: goalScope passes every session
// on a binding with no goal (the console's), whatever the tree.
func TestGoalScope_OrchestratorBindingUnchanged(t *testing.T) {
	fx := newGoalFx(t)
	tx, err := fx.d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	assert.NoError(t, goalScope(tx, fx.binding(OriginMac, ""), fx.out))
	b := fx.goalBinding()
	b.GoalTargetID = fx.goal
	assert.NoError(t, goalScope(tx, b, fx.in))
	var verr *tools.ValidationError
	require.ErrorAs(t, goalScope(tx, b, fx.out), &verr)
	assert.Equal(t, notInTree(fx.out), verr.Msg)
}

// writeTool is the named tool of WriteTools on fx's fake host.
func (fx *goalFx) writeTool(name string) *tools.Tool {
	fx.t.Helper()
	for _, tl := range WriteTools(fx.fake.deps()) {
		if tl.Name == name {
			return tl
		}
	}
	fx.t.Fatalf("no write tool %s", name)
	return nil
}

// liveGoalBinding is goalBinding as Apply hands it to Execute: the goal
// resolved from the context.
func (fx *goalFx) liveGoalBinding() tools.Binding {
	b := fx.goalBinding()
	b.GoalTargetID = fx.goal
	return b
}

// TestGoalScope_ExecuteRechecks: Execute checks the tree on its own, with no
// registry re-scope before it: a session that left the goal's tree after
// the proposal is refused, nothing is queued.
func TestGoalScope_ExecuteRechecks(t *testing.T) {
	fx := newGoalFx(t)
	tl := fx.writeTool("message_session")
	call := tools.Call{ActionID: 1, Binding: fx.liveGoalBinding(),
		Args: json.RawMessage(fmt.Sprintf(`{"session_id":%d,"text":"hello","reason":"r"}`, fx.in))}
	require.NoError(t, tl.Scope(context.Background(), fx.d, call.Args, call.Binding), "in the tree when proposed")
	exec(t, fx.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, fx.other, fx.in)
	_, err := tl.Execute(context.Background(), fx.d, call)
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, notInTree(fx.in), verr.Msg)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestGoalScope_AnswerRecheckedInItsTransaction: the ask's session leaves the
// goal's tree after every earlier check (a stall restart, the owner's move),
// inside the answer's own run: the answer's transaction checks the tree
// again and rolls back. The ask stays open, no provenance row is written.
func TestGoalScope_AnswerRecheckedInItsTransaction(t *testing.T) {
	fx := newGoalFx(t)
	ask := newAsk(t, fx.d, fx.wb, fx.in, "Which?", "pick")
	fx.fake.probe = func(where string) {
		if where == "answer" {
			exec(t, fx.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, fx.other, fx.in)
		}
	}
	rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "yes"}})
	require.NoError(t, err, "in the tree when proposed")
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("ask #%d is not from this goal's sessions", ask), rc.Error)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND status = 'open' AND answer = ''`, ask),
		"the answer is not stored")
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM orchestrator_answers`))

	// The console's answer to the same ask is not the goal's: it stores.
	fx.fake.probe = nil
	rc, err = fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "yes"}})
	appliedOn(t, rc, err, "the console")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM orchestrator_answers WHERE ask_id = ?`, ask))
}

// TestGoalScope_ConsoleOnlyToolRefusedWithAGoal: a write with no goal check
// (a console-only tool) refuses any binding that carries a goal, at the scope
// and at the run, should one reach it outside the registry's surface row.
func TestGoalScope_ConsoleOnlyToolRefusedWithAGoal(t *testing.T) {
	fx := newGoalFx(t)
	tl := fx.writeTool("set_goal")
	b := fx.liveGoalBinding()
	args := json.RawMessage(fmt.Sprintf(`{"target_id":%d,"goal":"ship","criteria":["done"],"reason":"r"}`, fx.goal))
	var verr *tools.ValidationError
	require.ErrorAs(t, tl.Scope(context.Background(), fx.d, args, b), &verr)
	assert.Equal(t, "set_goal is not available on the watchman surface", verr.Msg)
	_, err := tl.Execute(context.Background(), fx.d, tools.Call{ActionID: 1, Args: args, Binding: b})
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "set_goal is not available on the watchman surface", verr.Msg)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals`))
}
