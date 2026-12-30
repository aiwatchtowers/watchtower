package watchmangoal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// chatEnv is a goal (revision 1) with one armed session, its chat's binding
// (a Mac turn: its gate lets every write through) and the chat's tools over
// a sender that records the lines it queues. The owner's trust for the four
// tools is set to ask, so each call files a card (the path an owner who wants
// cards keeps, ask #2543); newActingChatEnv keeps the seeded execute.
type chatEnv struct {
	d               *db.DB
	wb              int64
	target, session int64
	reg             *tools.Registry
	b               tools.Binding
	lines           []string
	sendErr         error
}

func newChatEnv(t *testing.T) *chatEnv {
	t.Helper()
	e := newActingChatEnv(t)
	exec(t, e.d, `UPDATE tool_trust SET trust = 'ask' WHERE surface = ? AND tool IN (?, ?, ?, ?, ?)`,
		ChatSurface, goalSetName, instructionSetName, agentLineName, decisionRecordName, criterionTasksName)
	return e
}

// newActingChatEnv is chatEnv under the trust migrations 00234 and 00284
// seed: the four tools act at once, without a card.
func newActingChatEnv(t *testing.T) *chatEnv {
	t.Helper()
	e := &chatEnv{}
	e.d, e.wb = board(t)
	e.target = newTarget(t, e.d, e.wb, 0)
	mustSet(t, e.d, e.target, 0, "tests pass")
	e.session = newSession(t, e.d, e.wb, "claude", e.target)
	arm(t, e.d, e.session, "cli")
	e.reg = tools.New(e.d)
	for _, tool := range ChatTools(ChatDeps{SendLine: func(_ context.Context, _ *db.DB, wb, session, _ int64, line string) (int64, error) {
		if wb != e.wb {
			return 0, fmt.Errorf("sent on workbench %d, want %d", wb, e.wb)
		}
		if e.sendErr != nil {
			return 0, e.sendErr
		}
		e.lines = append(e.lines, fmt.Sprintf("%d:%s", session, line))
		return int64(len(e.lines)), nil
	}}) {
		require.NoError(t, e.reg.Register(tool))
	}
	e.b = tools.Binding{Surface: ChatSurface, ConversationID: goalChat(t, e.d, e.target), TurnID: "t1", WorkbenchID: e.wb,
		ContextType: db.WatchmanGoalContextType, ContextID: fmt.Sprint(e.target),
		TurnGate: func(string, json.RawMessage) error { return nil }}
	return e
}

func (e *chatEnv) goalArgs(revision int) map[string]any {
	return map[string]any{"target_id": e.target, "goal": "ship it faster", "criteria": []string{"tests pass", "fast"}, "revision": revision, "reason": "asked"}
}

func (e *chatEnv) lineArgs() map[string]any {
	return map[string]any{"session_id": e.session, "text": "Please run the tests.", "reason": "asked"}
}

func (e *chatEnv) instructionArgs(scope string, ref int64) map[string]any {
	return map[string]any{"scope": scope, "ref_id": ref, "text": "be careful", "reason": "asked"}
}

func (e *chatEnv) try(t *testing.T, tool string, args map[string]any) (tools.Receipt, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	return e.reg.Propose(context.Background(), tool, raw, e.b)
}

func (e *chatEnv) propose(t *testing.T, tool string, args map[string]any) int64 {
	t.Helper()
	rc, err := e.try(t, tool, args)
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	return rc.ActionID
}

func (e *chatEnv) approve(t *testing.T, id int64) {
	t.Helper()
	ok, err := e.reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
}

// decide approves and applies id, as the card's Approve does.
func (e *chatEnv) decide(t *testing.T, id int64) *db.AgentAction {
	t.Helper()
	e.approve(t, id)
	row, err := e.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	return row
}

func (e *chatEnv) instruction(t *testing.T, scope string, ref int64) string {
	t.Helper()
	text, err := e.d.WatchmanInstruction(scope, ref)
	require.NoError(t, err)
	return text
}

func TestWatchmanChatActions_PendingUntilApprove(t *testing.T) {
	e := newChatEnv(t)
	goal := e.propose(t, goalSetName, e.goalArgs(1))
	forTarget := e.propose(t, instructionSetName, e.instructionArgs("target", e.target))
	forSession := e.propose(t, instructionSetName, e.instructionArgs("session", e.session))
	line := e.propose(t, agentLineName, e.lineArgs())
	assert.Equal(t, 1, get(t, e.d, e.target).Revision)
	assert.Empty(t, e.instruction(t, "target", e.target)+e.instruction(t, "session", e.session))
	assert.Empty(t, e.lines, "nothing is written or typed before Approve")
	for _, id := range []int64{goal, line} {
		_, err := e.reg.Apply(context.Background(), id)
		require.ErrorIs(t, err, tools.ErrBadTransition, "a pending row does not run")
	}

	for _, id := range []int64{goal, forTarget, forSession, line} {
		row := e.decide(t, id)
		assert.Equal(t, "applied", row.Status, row.Error)
	}
	g := get(t, e.d, e.target)
	assert.Equal(t, "ship it faster", g.Goal)
	assert.Equal(t, []string{"tests pass", "fast"}, texts(g))
	assert.Equal(t, "owner_chat", g.UpdatedBy)
	assert.Equal(t, 2, g.Revision)
	assert.Equal(t, "be careful", e.instruction(t, "target", e.target))
	assert.Equal(t, "be careful", e.instruction(t, "session", e.session))
	assert.Equal(t, []string{fmt.Sprintf("%d:Please run the tests.", e.session)}, e.lines, "queued as the card showed it")
}

func TestWatchmanChatActions_StaleGoalCard(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, goalSetName, e.goalArgs(1))
	mustSet(t, e.d, e.target, 1, "the owner's own")
	row := e.decide(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "Goal changed — ask again", row.Error)
	// The goal moved after the scope check: the write itself refuses.
	raw, err := json.Marshal(e.goalArgs(1))
	require.NoError(t, err)
	tool, _ := e.reg.Get(goalSetName)
	_, err = tool.Execute(context.Background(), e.d, tools.Call{Args: raw, Binding: e.b})
	require.EqualError(t, err, "Goal changed — ask again")
	assert.Equal(t, []string{"the owner's own"}, texts(get(t, e.d, e.target)))
}

// TestWatchmanChatActions_ApproveTwice: the second click decides nothing and
// a second Apply runs nothing.
func TestWatchmanChatActions_ApproveTwice(t *testing.T) {
	e := newChatEnv(t)
	for _, id := range []int64{e.propose(t, goalSetName, e.goalArgs(1)), e.propose(t, agentLineName, e.lineArgs())} {
		e.decide(t, id)
		ok, err := e.reg.Approve(context.Background(), id, nil)
		require.NoError(t, err)
		assert.False(t, ok)
		_, err = e.reg.Apply(context.Background(), id)
		require.ErrorIs(t, err, tools.ErrBadTransition)
	}
	assert.Equal(t, 2, get(t, e.d, e.target).Revision)
	assert.Len(t, e.lines, 1)
}

func TestWatchmanChatActions_ApproveAfterTargetDeleted(t *testing.T) {
	e := newChatEnv(t)
	ids := []int64{e.propose(t, goalSetName, e.goalArgs(1)), e.propose(t, instructionSetName, e.instructionArgs("target", e.target)),
		e.propose(t, agentLineName, e.lineArgs())}
	require.NoError(t, e.d.DeleteTarget(int(e.target)))
	for _, id := range ids {
		row := e.decide(t, id)
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "deleted")
	}
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM watchman_goals`))
	assert.Empty(t, e.instruction(t, "target", e.target))
	assert.Empty(t, e.lines)
}

func TestWatchmanChatActions_AgentLineToAClosedSession(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, agentLineName, e.lineArgs())
	exec(t, e.d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T10:00:00Z' WHERE id = ?`, e.session)
	row := e.decide(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "closed")
	assert.Empty(t, e.lines)
}

// TestWatchmanChatActions_ApproveAfterChatDeleted: the card of a deleted chat
// changes nothing, also when the target has a new chat by then.
func TestWatchmanChatActions_ApproveAfterChatDeleted(t *testing.T) {
	e := newChatEnv(t)
	ids := []int64{e.propose(t, goalSetName, e.goalArgs(1)), e.propose(t, instructionSetName, e.instructionArgs("target", e.target)),
		e.propose(t, agentLineName, e.lineArgs())}
	exec(t, e.d, `DELETE FROM chat_conversations WHERE id = ?`, e.b.ConversationID)
	exec(t, e.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('new', ?, ?, 1, 1)`,
		db.WatchmanGoalContextType, fmt.Sprint(e.target))
	for _, id := range ids {
		row := e.decide(t, id)
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "chat of target")
	}
	_, err := e.try(t, goalSetName, e.goalArgs(1))
	require.ErrorContains(t, err, "was deleted", "nor can its still running turn propose")
	assert.Equal(t, 1, get(t, e.d, e.target).Revision)
	assert.Empty(t, e.instruction(t, "target", e.target))
	assert.Empty(t, e.lines)
}

// TestWatchmanChatActions_ApproveAfterSessionReboundOrDeleted: a session that
// left the goal between the proposal and Approve gets no line and no
// instruction.
func TestWatchmanChatActions_ApproveAfterSessionReboundOrDeleted(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *chatEnv){
		"re-bound": func(t *testing.T, e *chatEnv) {
			exec(t, e.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, newTarget(t, e.d, e.wb, 0), e.session)
		},
		"deleted": func(t *testing.T, e *chatEnv) {
			exec(t, e.d, `DELETE FROM terminal_sessions WHERE id = ?`, e.session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChatEnv(t)
			ids := []int64{e.propose(t, agentLineName, e.lineArgs()), e.propose(t, instructionSetName, e.instructionArgs("session", e.session))}
			change(t, e)
			for _, id := range ids {
				row := e.decide(t, id)
				assert.Equal(t, "failed", row.Status)
				assert.Contains(t, row.Error, "is closed, or Watchman does not act for it")
			}
			assert.Empty(t, e.lines)
			assert.Empty(t, e.instruction(t, "session", e.session))
		})
	}
}

// TestWatchmanChatActions_TwoDevicesAtOnce: Approve and Apply from two
// devices at the same moment type the line once (AGENT-05).
func TestWatchmanChatActions_TwoDevicesAtOnce(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, agentLineName, e.lineArgs())
	var wg sync.WaitGroup
	var won, ran atomic.Int32
	for range 8 {
		wg.Go(func() {
			if ok, err := e.reg.Approve(context.Background(), id, nil); err == nil && ok {
				won.Add(1)
			}
			if _, err := e.reg.Apply(context.Background(), id); err == nil {
				ran.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, won.Load())
	assert.EqualValues(t, 1, ran.Load())
	assert.Len(t, e.lines, 1)
}

// TestWatchmanChatActions_ProcessDiesAfterTheClaim: the process that claimed
// the card died before its effect. The card stays executing, the next turn
// says so, and no later Apply types the line, also after a reclaim.
func TestWatchmanChatActions_ProcessDiesAfterTheClaim(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, agentLineName, e.lineArgs())
	e.approve(t, id)
	ok, err := e.d.TransitionAgentAction(id, []string{"approved"}, "executing", "", "")
	require.NoError(t, err)
	require.True(t, ok)
	_, err = e.reg.Apply(context.Background(), id)
	require.ErrorIs(t, err, tools.ErrBadTransition)
	_, _, data := composed(t, e.d, e.b.ConversationID, "t2", "Hi", true)
	require.Len(t, data.Proposals, 1)
	assert.Equal(t, "executing", data.Proposals[0].Status)
	ok, err = e.d.TransitionAgentAction(id, []string{"executing"}, "failed", "", "reclaimed after an interrupted apply")
	require.NoError(t, err)
	require.True(t, ok)
	_, err = e.reg.Apply(context.Background(), id)
	require.ErrorIs(t, err, tools.ErrBadTransition)
	assert.Empty(t, e.lines)
}

// TestWatchmanChatActions_NoSenderQueuesNothing: a registry built without a
// line sender refuses the line when it runs (the card fails) and queues
// nothing; the goal and instruction tools run there.
func TestWatchmanChatActions_NoSenderQueuesNothing(t *testing.T) {
	e := newChatEnv(t)
	bare := tools.New(e.d)
	for _, tool := range ChatTools(ChatDeps{}) {
		require.NoError(t, bare.Register(tool))
	}
	e.reg = bare
	row := e.decide(t, e.propose(t, agentLineName, e.lineArgs()))
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "this chat cannot type to sessions")
	row = e.decide(t, e.propose(t, instructionSetName, e.instructionArgs("target", e.target)))
	assert.Equal(t, "applied", row.Status)
	assert.Empty(t, e.lines)
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_messages`))
}

// TestWatchmanChatActions_LineScopeLostAfterTheCheck: what commits between
// Apply's scope check and the queueing (a delete, a take-back, a re-bind, a
// chat delete) is caught by the tool's own check right before the insert:
// nothing is queued and the card says why.
func TestWatchmanChatActions_LineScopeLostAfterTheCheck(t *testing.T) {
	for name, c := range map[string]struct{ change, says string }{
		"session deleted":       {`DELETE FROM terminal_sessions WHERE id = ?1`, "is closed"},
		"session being deleted": {`UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T10:00:00Z' WHERE id = ?1`, "is closed"},
		"not an agent":          {`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?1`, "is closed"},
		"off the target":        {`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?1`, "is closed"},
		"taken back":            {`DELETE FROM watchman_arming WHERE ref_id = ?1`, "is closed"},
		"chat deleted":          {`DELETE FROM chat_conversations WHERE ?1 > 0`, "chat of target"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChatEnv(t)
			id := e.propose(t, agentLineName, e.lineArgs())
			tool, ok := e.reg.Get(agentLineName)
			require.True(t, ok)
			scope := tool.Scope
			tool.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
				require.NoError(t, scope(ctx, d, raw, b), "the check passes")
				exec(t, e.d, c.change, e.session)
				return nil
			}
			row := e.decide(t, id)
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Error, c.says)
			assert.Empty(t, e.lines)
		})
	}
}

// TestWatchmanChatActions_ApproveAgainstReject: the two decisions at once on
// one card: the first write of the pending row wins, the other is told no.
func TestWatchmanChatActions_ApproveAgainstReject(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, agentLineName, e.lineArgs())
	var approved, rejected bool
	var approveErr, rejectErr error
	var wg sync.WaitGroup
	wg.Go(func() { approved, approveErr = e.reg.Approve(context.Background(), id, nil) })
	wg.Go(func() { rejected, rejectErr = e.reg.Reject(id) })
	wg.Wait()
	require.NoError(t, approveErr)
	require.NoError(t, rejectErr)
	require.NotEqual(t, approved, rejected, "one decision")
	row, err := e.reg.Apply(context.Background(), id)
	if rejected {
		require.ErrorIs(t, err, tools.ErrBadTransition)
		assert.Empty(t, e.lines)
		return
	}
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.Len(t, e.lines, 1)
}

// TestWatchmanChatActions_AgentLineQueued: a queued line makes an applied
// card that names its message; a refused send fails it with nothing queued.
// Neither runs a second time.
func TestWatchmanChatActions_AgentLineQueued(t *testing.T) {
	for name, c := range map[string]struct {
		sendErr error
		status  string
		says    string
		lines   int
	}{
		"queued":  {nil, "applied", `"state":"queued"`, 1},
		"refused": {fmt.Errorf("#1 is not running"), "failed", "#1 is not running: nothing was queued", 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChatEnv(t)
			e.sendErr = c.sendErr
			row := e.decide(t, e.propose(t, agentLineName, e.lineArgs()))
			assert.Equal(t, c.status, row.Status)
			assert.Contains(t, row.ResultJSON+row.Error, c.says)
			_, err := e.reg.Apply(context.Background(), row.ID)
			require.ErrorIs(t, err, tools.ErrBadTransition, "never queued a second time")
			assert.Len(t, e.lines, c.lines)
		})
	}
}

// TestAgentLineResult_SaysNotDeliveredYet: the tool's result names the session
// and the message and says that nothing arrived yet.
func TestAgentLineResult_SaysNotDeliveredYet(t *testing.T) {
	e := newChatEnv(t)
	row := e.decide(t, e.propose(t, agentLineName, e.lineArgs()))
	require.Equal(t, "applied", row.Status)
	var got struct {
		SessionID int64  `json:"session_id"`
		MessageID int64  `json:"message_id"`
		State     string `json:"state"`
		Note      string `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &got))
	assert.NotZero(t, got.MessageID)
	assert.Equal(t, "queued", got.State)
	assert.Equal(t, fmt.Sprintf("Queued for #%d, not delivered yet", got.SessionID), got.Note)
}

// TestWatchmanChatActions_StatusChangeFailsAfterTheWrite: the write landed,
// the card did not learn it. The row stays executing, no Apply repeats the
// write, and a reclaim (`actions apply --force`: executing → failed) does
// not either.
func TestWatchmanChatActions_StatusChangeFailsAfterTheWrite(t *testing.T) {
	e := newChatEnv(t)
	ids := []int64{e.propose(t, goalSetName, e.goalArgs(1)), e.propose(t, agentLineName, e.lineArgs())}
	exec(t, e.d, `CREATE TRIGGER lost BEFORE UPDATE ON agent_actions WHEN NEW.status = 'applied' BEGIN SELECT RAISE(ABORT, 'lost'); END`)
	for _, id := range ids {
		e.approve(t, id)
		_, err := e.reg.Apply(context.Background(), id)
		require.Error(t, err)
	}
	exec(t, e.d, `DROP TRIGGER lost`)
	for _, id := range ids {
		row, err := e.d.GetAgentAction(id)
		require.NoError(t, err)
		assert.Equal(t, "executing", row.Status)
		_, err = e.reg.Apply(context.Background(), id)
		require.ErrorIs(t, err, tools.ErrBadTransition)
		ok, err := e.d.TransitionAgentAction(id, []string{"executing"}, "failed", "", "reclaimed after an interrupted apply")
		require.NoError(t, err)
		require.True(t, ok)
		_, err = e.reg.Apply(context.Background(), id)
		require.ErrorIs(t, err, tools.ErrBadTransition)
	}
	assert.Equal(t, 2, get(t, e.d, e.target).Revision, "written once")
	assert.Len(t, e.lines, 1, "queued once")
}

// TestAgentLine_ClosedSessionIsARefusal: the look right before the line is
// queued refuses a session that left the chat's scope as the scope check does,
// so a check-in's row is dismissed.
func TestAgentLine_ClosedSessionIsARefusal(t *testing.T) {
	e := newChatEnv(t)
	exec(t, e.d, `DELETE FROM terminal_sessions WHERE id = ?`, e.session)
	raw, err := json.Marshal(e.lineArgs())
	require.NoError(t, err)
	tool, ok := e.reg.Get(agentLineName)
	require.True(t, ok)
	_, err = tool.Execute(context.Background(), e.d, tools.Call{Args: raw, Binding: e.b})
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "is closed, or Watchman does not act for it")
	assert.Empty(t, e.lines)
}

// TestWatchmanChatActions_DeletedBetweenTheCheckAndTheWrite: the writes
// look again themselves, so a delete after the scope check leaves no row.
func TestWatchmanChatActions_DeletedBetweenTheCheckAndTheWrite(t *testing.T) {
	e := newChatEnv(t)
	require.NoError(t, e.d.DeleteTarget(int(e.target)))
	exec(t, e.d, `DELETE FROM terminal_sessions WHERE id = ?`, e.session)
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{goalSetName, e.goalArgs(0)},
		{instructionSetName, e.instructionArgs("target", e.target)},
		{instructionSetName, e.instructionArgs("session", e.session)},
	} {
		raw, err := json.Marshal(c.args)
		require.NoError(t, err)
		tool, ok := e.reg.Get(c.tool)
		require.True(t, ok)
		_, err = tool.Execute(context.Background(), e.d, tools.Call{Args: raw, Binding: e.b})
		require.Error(t, err)
	}
	assert.Zero(t, count(t, e.d, `SELECT (SELECT COUNT(*) FROM watchman_goals) + (SELECT COUNT(*) FROM watchman_instructions)`))
}

// TestWatchmanChatActions_SessionBeingDeleted: a session whose delete has
// started (delete_requested_at) takes no instruction, also when it starts after the
// scope check.
func TestWatchmanChatActions_SessionBeingDeleted(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, instructionSetName, e.instructionArgs("session", e.session))
	exec(t, e.d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T10:00:00Z' WHERE id = ?`, e.session)
	raw, err := json.Marshal(e.instructionArgs("session", e.session))
	require.NoError(t, err)
	tool, _ := e.reg.Get(instructionSetName)
	_, err = tool.Execute(context.Background(), e.d, tools.Call{Args: raw, Binding: e.b})
	require.ErrorContains(t, err, "is closed")
	assert.Equal(t, "failed", e.decide(t, id).Status)
	assert.Empty(t, e.instruction(t, "session", e.session))
}

// TestWatchmanChatActions_InstructionScopeLostAfterTheCheck: what commits
// between Apply's scope check and the write (a take-back, a re-bind, a
// finish) fails the card, and the instruction is not written.
func TestWatchmanChatActions_InstructionScopeLostAfterTheCheck(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *chatEnv){
		"take back": func(t *testing.T, e *chatEnv) { exec(t, e.d, `DELETE FROM watchman_arming`) },
		"re-bind": func(t *testing.T, e *chatEnv) {
			exec(t, e.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, newTarget(t, e.d, e.wb, 0), e.session)
		},
		"finish": func(t *testing.T, e *chatEnv) {
			exec(t, e.d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T10:00:00Z' WHERE id = ?`, e.session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChatEnv(t)
			id := e.propose(t, instructionSetName, e.instructionArgs("session", e.session))
			tool, ok := e.reg.Get(instructionSetName)
			require.True(t, ok)
			scope, checked := tool.Scope, 0
			tool.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
				err := scope(ctx, d, raw, b)
				require.NoError(t, err, "the check passes")
				checked++
				change(t, e)
				return nil
			}
			e.approve(t, id)
			require.Zero(t, checked)
			row, err := e.reg.Apply(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, 1, checked)
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Error, "Watchman does not act for it")
			assert.Empty(t, e.instruction(t, "session", e.session))
		})
	}
}

// TestWatchmanChatActions_ScopeReadFails: a scope that was not read files no
// card and runs none: it is never taken for "no goal" or "no sessions".
func TestWatchmanChatActions_ScopeReadFails(t *testing.T) {
	for _, table := range []string{"watchman_goals", "watchman_arming"} {
		t.Run(table, func(t *testing.T) {
			e := newChatEnv(t)
			id := e.propose(t, agentLineName, e.lineArgs())
			e.approve(t, id)
			exec(t, e.d, `DROP TABLE `+table)
			for tool, args := range map[string]map[string]any{
				goalSetName:        e.goalArgs(0),
				instructionSetName: e.instructionArgs("target", e.target),
				agentLineName:      e.lineArgs(),
			} {
				_, err := e.try(t, tool, args)
				require.ErrorContains(t, err, "no such table", tool)
			}
			raw, err := json.Marshal(e.instructionArgs("target", e.target))
			require.NoError(t, err)
			tool, _ := e.reg.Get(instructionSetName)
			_, err = tool.Execute(context.Background(), e.d, tools.Call{Args: raw, Binding: e.b})
			require.ErrorContains(t, err, "no such table", "the write's own check")

			row, err := e.reg.Apply(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, "failed", row.Status)
			assert.Empty(t, e.lines)
			assert.Empty(t, e.instruction(t, "target", e.target))
			assert.Equal(t, 1, count(t, e.d, `SELECT COUNT(*) FROM agent_actions`), "no new card")
		})
	}
}

// TestWatchmanChatActions_WriteFails: a failed write leaves the goal whole
// and a failed card.
func TestWatchmanChatActions_WriteFails(t *testing.T) {
	e := newChatEnv(t)
	id := e.propose(t, goalSetName, e.goalArgs(1))
	refuse(t, e.d, "INSERT", "watchman_criterion_events")
	assert.Equal(t, "failed", e.decide(t, id).Status)
	g := get(t, e.d, e.target)
	assert.Equal(t, 1, g.Revision)
	assert.Equal(t, []string{"tests pass"}, texts(g))
}

// TestWatchmanChatActions_RefusedProposals: what reaches past the chat's own
// goal, or would not be typed as shown, files no card.
func TestWatchmanChatActions_RefusedProposals(t *testing.T) {
	e := newChatEnv(t)
	other := newTarget(t, e.d, e.wb, 0)
	stranger := newSession(t, e.d, e.wb, "claude", other)
	arm(t, e.d, stranger, "cli")
	notArmed := newSession(t, e.d, e.wb, "claude", e.target)
	with := func(args map[string]any, key string, v any) map[string]any { args[key] = v; return args }
	for name, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"another target's goal":        {goalSetName, with(e.goalArgs(0), "target_id", other)},
		"a revision not seen":          {goalSetName, e.goalArgs(7)},
		"no criteria":                  {goalSetName, with(e.goalArgs(1), "criteria", []string{" "})},
		"no reason":                    {goalSetName, with(e.goalArgs(1), "reason", "")},
		"another target's instruction": {instructionSetName, e.instructionArgs("target", other)},
		"another goal's session":       {instructionSetName, e.instructionArgs("session", stranger)},
		"the project's instruction":    {instructionSetName, e.instructionArgs("workbench", e.wb)},
		"an instruction cut short":     {instructionSetName, with(e.instructionArgs("target", e.target), "text", strings.Repeat("a", db.WatchmanInstructionMaxRunes+1))},
		"a line to another goal":       {agentLineName, with(e.lineArgs(), "session_id", stranger)},
		"a line to a session not ours": {agentLineName, with(e.lineArgs(), "session_id", notArmed)},
		"an empty line":                {agentLineName, with(e.lineArgs(), "text", "  ")},
		"two lines":                    {agentLineName, with(e.lineArgs(), "text", "one\ntwo")},
		"an escape":                    {agentLineName, with(e.lineArgs(), "text", "a\x1b[201~b")},
		"a hidden direction mark":      {agentLineName, with(e.lineArgs(), "text", "a\u202eb")},
		"a line separator":             {agentLineName, with(e.lineArgs(), "text", "a\u2028b")},
		"a shell command":              {agentLineName, with(e.lineArgs(), "text", "!rm -r x")},
		"an agent command":             {agentLineName, with(e.lineArgs(), "text", "/clear")},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.try(t, c.tool, c.args)
			var invalid *tools.ValidationError
			require.ErrorAs(t, err, &invalid)
		})
	}
	e.b.ContextType, e.b.ContextID = "target", fmt.Sprint(e.target)
	_, err := e.try(t, goalSetName, e.goalArgs(1))
	require.Error(t, err, "only from a Watchman chat")
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM agent_actions`))
}

// TestWatchmanChat_NoArmDisarmTool: exactly five tools, each one a write
// that never runs twice, on this chat's surface alone. Since ask #2543 none
// is AlwaysAsk: trust decides whether it files a card.
func TestWatchmanChat_NoArmDisarmTool(t *testing.T) {
	var names []string
	for _, tool := range ChatTools(ChatDeps{}) {
		names = append(names, tool.Name)
		assert.Equal(t, tools.AccessWrite, tool.Access)
		assert.True(t, tool.NoRetry, tool.Name)
		assert.Equal(t, []string{ChatSurface}, tool.Surfaces)
	}
	assert.Equal(t, []string{"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line", "watchman_decision_record",
		"watchman_criterion_tasks"}, names)
}

// A goal within its limits can be longer than an approval card off the Mac
// shows: its args are then marked cut, which takes Approve off the card
// (ChatUI's AgentActionCard.wholeTextCut). A full line or instruction fits.
func TestWatchmanChatActions_FullArgsOnTheCard(t *testing.T) {
	criteria := make([]string, maxCriteria)
	for i := range criteria {
		criteria[i] = strings.Repeat("c", maxCriterionRunes)
	}
	for name, c := range map[string]struct {
		args  any
		whole bool
	}{
		"goal":        {goalSetInput{TargetID: 1, Goal: strings.Repeat("g", maxGoalRunes), Criteria: criteria, Reason: "asked"}, false},
		"instruction": {instructionSetInput{Scope: "target", RefID: 1, Text: strings.Repeat("i", 2000), Reason: "asked"}, true},
		"line":        {agentLineInput{SessionID: 1, Text: strings.Repeat("l", 2000), Reason: "asked"}, true},
	} {
		raw, err := json.Marshal(c.args)
		if err != nil {
			t.Fatal(err)
		}
		if _, whole := tools.ArgsDisplay(string(raw)); whole != c.whole {
			t.Errorf("%s: whole = %v, want %v", name, whole, c.whole)
		}
	}
}
