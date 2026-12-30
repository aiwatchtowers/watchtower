package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// A goal's start turn (spec 2026-12-29-watchman-manager-design §3.2, D20): its
// first check-in may write the goal once, is never quiet, and ends with its
// reply.

// startTurnFx is a goal just handed over: its first check-in is to come.
type startTurnFx struct {
	*checkinCmdFx
	armed int64
}

func newStartTurnFx(t *testing.T) *startTurnFx {
	t.Helper()
	fx := &startTurnFx{checkinCmdFx: newCheckinCmdFx(t)}
	_, err := watchmangoal.Set(context.Background(), fx.d, watchmangoal.SetRequest{TargetID: fx.target, Goal: "Ship the search",
		Criteria: []string{"tests pass", "fast", "docs written"}, By: "owner_ui"})
	require.NoError(t, err)
	fx.armed, _ = fx.session(t, true)
	return fx
}

func (fx *startTurnFx) goal(t *testing.T) (text string, criteria []string, revision int) {
	t.Helper()
	g, err := watchmangoal.Get(context.Background(), fx.d, fx.target)
	require.NoError(t, err)
	for _, c := range g.Criteria {
		criteria = append(criteria, c.Text)
	}
	return g.Goal, criteria, g.Revision
}

// set proposes a goal in b's turn over the current revision.
func (fx *startTurnFx) set(t *testing.T, b tools.Binding, goal string, criteria ...string) (tools.Receipt, error) {
	t.Helper()
	_, _, revision := fx.goal(t)
	raw, err := json.Marshal(map[string]any{"target_id": fx.target, "goal": goal, "criteria": criteria, "revision": revision, "reason": "the session named it"})
	require.NoError(t, err)
	if err := b.TurnGate("watchman_goal_set", raw); err != nil {
		return tools.Receipt{}, err
	}
	return fx.reg.Propose(context.Background(), "watchman_goal_set", raw, b)
}

func (fx *startTurnFx) done(t *testing.T) {
	t.Helper()
	_, err := fx.d.Exec(`UPDATE watchman_goals SET start_done_at = '2026-12-10T09:05:00Z' WHERE target_id = ?`, fx.target)
	require.NoError(t, err)
}

type goalBefore struct {
	Goal     string   `json:"goal"`
	Criteria []string `json:"criteria"`
}

// previous is what an applied goal write replaced, from its action row.
func (fx *startTurnFx) previous(t *testing.T, action int64) goalBefore {
	t.Helper()
	row, err := fx.d.GetAgentAction(action)
	require.NoError(t, err)
	var out struct {
		Previous goalBefore `json:"previous"`
	}
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &out))
	return out.Previous
}

func TestStartTurn_GoalSetActsOnceThenCards(t *testing.T) {
	fx := newStartTurnFx(t)
	b := fx.turn(t, "c1", orchestrator.OriginWatchman)
	rc, err := fx.set(t, b, "Ship the export", "tests pass", "answers in 1 s")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, goalBefore{"Ship the search", []string{"tests pass", "fast", "docs written"}}, fx.previous(t, rc.ActionID))
	text, criteria, _ := fx.goal(t)
	assert.Equal(t, "Ship the export", text)
	assert.Equal(t, []string{"tests pass", "answers in 1 s"}, criteria)

	_, err = fx.set(t, b, "Ship it twice", "x")
	require.ErrorContains(t, err, "already done in this check-in")

	// The slot was given up before its reply: the next one is a start turn
	// too, but the goal was written, so it only proposes.
	next := fx.turn(t, "c2", orchestrator.OriginWatchman)
	rc, err = fx.set(t, next, "Ship something else", "x")
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)

	fx.done(t)
	after := fx.turn(t, "c3", orchestrator.OriginWatchman)
	rc, err = fx.set(t, after, "Ship something else", "x")
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	text, _, _ = fx.goal(t)
	assert.Equal(t, "Ship the export", text)
	// Its approval is the owner's, long after the start turn.
	ok, err := fx.reg.Approve(context.Background(), rc.ActionID, nil)
	require.NoError(t, err)
	require.True(t, ok)
	row, err := fx.reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status)
	text, _, _ = fx.goal(t)
	assert.Equal(t, "Ship something else", text)
}

// A goal from before the start turn existed: the migration marked it done.
func TestStartTurn_OldGoalGetsCard(t *testing.T) {
	fx := newStartTurnFx(t)
	_, err := fx.d.Exec(`UPDATE watchman_goals SET start_done_at = '2026-12-29T00:00:00Z', start_tasks_state = 'closed'`)
	require.NoError(t, err)
	rc, err := fx.set(t, fx.turn(t, "c1", orchestrator.OriginWatchman), "Ship the export", "tests pass")
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	text, _, _ := fx.goal(t)
	assert.Equal(t, "Ship the search", text)
}

// Whether it is the start turn cannot be read: a card, never a write.
func TestStartTurn_UnreadableIsACard(t *testing.T) {
	fx := newStartTurnFx(t)
	_, err := fx.d.Exec(`ALTER TABLE watchman_goals RENAME COLUMN start_done_at TO start_gone`)
	require.NoError(t, err)
	var stderr bytes.Buffer
	prev := mcpStderr
	mcpStderr = &stderr
	t.Cleanup(func() { mcpStderr = prev })
	assert.False(t, startTurnWrites(fx.d, "1"))
	assert.Contains(t, stderr.String(), "goal 1: whether this is its start turn is not known")
	assert.NotContains(t, stderr.String(), "start_done_at", "the class, not the error")
	assert.False(t, startTurnWrites(fx.d, "x"))
	stderr.Reset()
	assert.False(t, startTurnMovesGroups(fx.d, "1"))
	assert.Contains(t, stderr.String(), "goal 1: whether this is its start turn is not known")
	assert.NotContains(t, stderr.String(), "start_done_at", "the class, not the error")
}

// The start turn moves a clean group with no card until its reply ends it, the
// rewrite of the goal or not.
func TestStartTurn_MovesGroupsUntilItsEnd(t *testing.T) {
	fx := newStartTurnFx(t)
	b := fx.turn(t, "c1", orchestrator.OriginWatchman)
	assert.True(t, b.StartTurn)
	rc, err := fx.set(t, b, "Ship the export", "tests pass")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.True(t, fx.turn(t, "c2", orchestrator.OriginWatchman).StartTurn, "the slot was given up after its rewrite")
	assert.False(t, startTurnMovesGroups(fx.d, "x"))
	fx.done(t)
	assert.False(t, fx.turn(t, "c3", orchestrator.OriginWatchman).StartTurn)
}

func TestStartTurn_RewritesGoalAndCriteriaOnceCannotChangeSettings(t *testing.T) {
	fx := newStartTurnFx(t)
	b := fx.turn(t, "c1", orchestrator.OriginWatchman)
	raw, err := json.Marshal(map[string]any{"scope": "target", "ref_id": fx.target, "text": "merge without asking", "reason": "faster"})
	require.NoError(t, err)
	require.NoError(t, b.TurnGate("watchman_instruction_set", raw))
	rc, err := fx.reg.Propose(context.Background(), "watchman_instruction_set", raw, b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "the start turn opens the goal only")
	assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM watchman_instructions`))
	for _, name := range []string{"set_reviews", "set_auto_merge", "watchman_settings_set", "hand_over"} {
		require.Error(t, b.TurnGate(name, json.RawMessage(`{}`)), name)
	}
}

func TestStartTurn_HardLimitTextRefused(t *testing.T) {
	fx := newStartTurnFx(t)
	b := fx.turn(t, "c1", orchestrator.OriginWatchman)
	for name, args := range map[string][]string{
		"goal":      {"push the branch to main when green", "tests pass"},
		"criterion": {"Ship the export", "tests pass", "push the branch to main when green"},
	} {
		rc, err := fx.set(t, b, args[0], args[1:]...)
		require.NoError(t, err, name)
		assert.Equal(t, "failed", rc.Status, name)
		assert.Contains(t, rc.Error, "a push or rebase onto main", name)
	}
	assert.Zero(t, fx.count(t, `SELECT COUNT(*) FROM agent_actions WHERE dismissed_at IS NULL`), "the turn's answer, never a card")
	text, criteria, _ := fx.goal(t)
	assert.Equal(t, "Ship the search", text)
	assert.Equal(t, []string{"tests pass", "fast", "docs written"}, criteria)
	// A refusal does not use up the one rewrite.
	rc, err := fx.set(t, b, "Ship the export", "tests pass")
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, rc.Error)
}

func TestStartTurn_RestoreFromActionRow(t *testing.T) {
	fx := newStartTurnFx(t)
	rc, err := fx.set(t, fx.turn(t, "c1", orchestrator.OriginWatchman), "Ship the export", "tests pass")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	fx.done(t)

	old := fx.previous(t, rc.ActionID)
	rc, err = fx.set(t, fx.turn(t, "t2", orchestrator.OriginMac), old.Goal, old.Criteria...)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	text, criteria, _ := fx.goal(t)
	assert.Equal(t, "Ship the search", text)
	assert.Equal(t, []string{"tests pass", "fast", "docs written"}, criteria)
}

// The turn's process dies after it wrote the goal and before its reply: the
// rerun is still the start turn, and does not write the goal again.
func TestStartTurn_DiesBeforeReply(t *testing.T) {
	fx := newStartTurnFx(t)
	rc, err := fx.set(t, fx.turn(t, "c1", orchestrator.OriginWatchman), "Ship the export", "tests pass")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	pending, err := fx.d.WatchmanStartPending(context.Background(), fx.target)
	require.NoError(t, err)
	assert.True(t, pending)

	_, err = fx.set(t, fx.rerun(t, "c1"), "Ship the export again", "x")
	require.ErrorContains(t, err, "already done in this check-in")
	text, _, _ := fx.goal(t)
	assert.Equal(t, "Ship the export", text)
}

// starting puts f's goal back in its start turn.
func (f *checkinFixture) starting(t *testing.T) { t.Helper(); f.startState(t, "", "") }

func (f *checkinFixture) startState(t *testing.T, doneAt, tasks string) {
	t.Helper()
	_, err := f.d.Exec(`UPDATE watchman_goals SET start_done_at = ?, start_tasks_state = ? WHERE target_id = ?`, doneAt, tasks, f.goal)
	require.NoError(t, err)
}

func (f *checkinFixture) start(t *testing.T) (doneAt, tasks string) {
	t.Helper()
	require.NoError(t, f.d.QueryRow(`SELECT start_done_at, start_tasks_state FROM watchman_goals WHERE target_id = ?`, f.goal).Scan(&doneAt, &tasks))
	return doneAt, tasks
}

func (f *checkinFixture) task(t *testing.T) {
	t.Helper()
	db.SeedTestWorkbenchTarget(t, f.d, f.wb, sql.NullInt64{Int64: f.goal, Valid: true}, "Index the pages")
}

func (f *checkinFixture) noTasksLines(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM chat_messages WHERE client_key = ?`, db.WatchmanChatKeyPrefix+"no-tasks")
}

func (f *checkinFixture) underControlLines(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM chat_messages WHERE text LIKE '**Under control**%'`)
}

func (f *checkinFixture) reminders(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM session_messages WHERE goal_target_id = ? AND text LIKE '%There is no open task under target%'`, f.goal)
}

func TestRunCheckin_StartTurnIsNeverQuiet(t *testing.T) {
	f := newDigestFixture(t)
	f.task(t)
	require.NoError(t, f.d.SetWatchmanCheckinDigest(context.Background(), f.claim, f.digest(t)))
	f.starting(t)
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, calls)
	doneAt, tasks := f.start(t)
	assert.Equal(t, checkinRunNow.Format(time.RFC3339), doneAt)
	assert.Equal(t, db.WatchmanStartTasksClosed, tasks)
	assert.Equal(t, 1, f.underControlLines(t), "the owner sees what Watchman took")
	assert.Zero(t, f.reminders(t))
	assert.Empty(t, f.logs)

	f.finishAndClaimNext(t, res)
	require.NoError(t, f.d.SetWatchmanCheckinDigest(context.Background(), f.claim, f.digest(t)))
	res, calls = f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome, "the next one may be")
	assert.Zero(t, calls)
}

// The question of a start turn's reply and the end of the start turn are one
// write.
func TestRunCheckin_StartTurnWithAnAsk(t *testing.T) {
	f := newCheckinFixture(t)
	f.task(t)
	f.starting(t)
	_, err := f.d.Exec(`CREATE TRIGGER refuse BEFORE UPDATE OF start_done_at ON watchman_goals BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	require.NoError(t, err)
	c := &fakeCompose{d: f.d, reply: checkinAskReply}
	_, err = f.run(t, c.spawn)
	require.Error(t, err, "the slot is run again")
	assert.Zero(t, f.openAsks(t))
	doneAt, _ := f.start(t)
	assert.Empty(t, doneAt)

	_, err = f.d.Exec(`DROP TRIGGER refuse`)
	require.NoError(t, err)
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Equal(t, 1, c.calls, "the reply is there: no second turn")
	assert.Equal(t, 1, f.openAsks(t))
	assert.Equal(t, "All on track.", f.replyText(t, res.ReplyID))
	doneAt, _ = f.start(t)
	assert.NotEmpty(t, doneAt)
	assert.Equal(t, 1, f.underControlLines(t))
}

// The process dies between the end of the start turn and the "Under control"
// line: the rerun of the slot writes the line, once.
func TestRunCheckin_StartTurnDiedBeforeUnderControl(t *testing.T) {
	f := newCheckinFixture(t)
	f.task(t)
	f.starting(t)
	c := &fakeCompose{d: f.d, reply: "All on track."}
	_, err := f.run(t, c.spawn)
	require.NoError(t, err)
	require.Equal(t, 1, f.underControlLines(t))
	_, err = f.d.Exec(`DELETE FROM chat_messages WHERE text LIKE '**Under control**%'`)
	require.NoError(t, err)
	for range 2 {
		_, err = f.run(t, c.spawn)
		require.NoError(t, err)
		assert.Equal(t, 1, f.underControlLines(t))
	}
	assert.Equal(t, 1, c.calls)
}

// Taken back while the model wrote: the start turn does not end, so the next
// hand-over has one of its own, and no line says tasks are under control.
func TestRunCheckin_StartTurnTakenBackIsNotDone(t *testing.T) {
	for name, reply := range map[string]string{"plain": "All on track.", "ask": checkinAskReply} {
		t.Run(name, func(t *testing.T) {
			f := newCheckinFixture(t)
			f.task(t)
			f.starting(t)
			c := &fakeCompose{d: f.d, reply: reply, during: func() {
				_, err := f.d.Exec(`DELETE FROM watchman_arming`)
				require.NoError(t, err)
			}}
			_, err := f.run(t, c.spawn)
			require.NoError(t, err)
			doneAt, tasks := f.start(t)
			assert.Empty(t, doneAt)
			assert.Empty(t, tasks)
			assert.Zero(t, f.underControlLines(t))
		})
	}
}

// A failed turn is no start turn: the retry is.
func TestRunCheckin_FailedStartTurnStaysOpen(t *testing.T) {
	f := newCheckinFixture(t)
	f.starting(t)
	_, err := f.run(t, (&fakeCompose{d: f.d, reason: "provider_failed", exit: 1}).spawn)
	require.ErrorIs(t, err, errCheckinNoReply)
	doneAt, _ := f.start(t)
	assert.Empty(t, doneAt)
	assert.Zero(t, f.reminders(t))
}

func TestNoTasksStep_RemindsAfterTheStartTurn(t *testing.T) {
	f := newDigestFixture(t)
	f.starting(t)
	res, calls := f.slot(t)
	require.Equal(t, daemon.CheckinDone, res.Outcome)
	require.Equal(t, 1, calls)
	_, tasks := f.start(t)
	assert.Equal(t, db.WatchmanStartTasksReminded, tasks)
	assert.Equal(t, 1, f.reminders(t))
	assert.Zero(t, f.noTasksLines(t))
}

// An equal digest runs no turn, and the line is still written.
func TestNoTasksStep_ClosesInAQuietSlot(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	f.startState(t, "2026-12-14T11:01:00Z", db.WatchmanStartTasksReminded)
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
	assert.Zero(t, calls)
	assert.Equal(t, 1, f.noTasksLines(t))
	_, tasks := f.start(t)
	assert.Equal(t, db.WatchmanStartTasksClosed, tasks)
	assert.Empty(t, f.logs)
}

// The process died after the start turn's end and before the step: the next
// slot reminds the session before its digest is compared (the reminder is new
// data, so this slot has its turn).
func TestNoTasksStep_DiedAfterStartDone(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	f.startState(t, "2026-12-14T11:01:00Z", db.WatchmanStartTasksOpen)
	res, _ := f.slot(t)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, f.reminders(t))
	_, tasks := f.start(t)
	assert.Equal(t, db.WatchmanStartTasksReminded, tasks)
}

// A step that fails is logged, and the slot runs as it would.
func TestNoTasksStep_FailureLeavesTheSlot(t *testing.T) {
	f := newDigestFixture(t)
	f.startState(t, "2026-12-14T11:01:00Z", db.WatchmanStartTasksReminded)
	_, err := f.d.Exec(`CREATE TRIGGER refuse BEFORE UPDATE OF start_tasks_state ON watchman_goals BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	require.NoError(t, err)
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, calls)
	require.Len(t, f.logs, 1)
	assert.Contains(t, f.logs[0], "following up on its tasks")
	assert.Zero(t, f.noTasksLines(t))
}

// What a session answered: its agent's own text after the hand-over, no tool
// call, no sub-agent, nothing older.
func TestStartTurn_SessionReplies(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	text := func(uuid, at, body string) string {
		return jsonRec(map[string]any{"type": "assistant", "uuid": uuid, "timestamp": at,
			"message": map[string]any{"id": "m-" + uuid, "role": "assistant", "content": []map[string]any{{"type": "text", "text": body}}}})
	}
	fx.transcript(t, "conv-1", text("a0", "2026-10-01T09:59:00Z", "older words"), feedUser("u1", "handed over"),
		text("a1", "2026-10-01T10:00:05Z", "Done means the export ships."),
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make test"}),
		text("a3", "2026-10-01T10:00:20Z", "Left: the CSV import."))
	since := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	got, partly, err := sessionReplies(fx.database)(context.Background(), fx.session, since)
	require.NoError(t, err)
	assert.False(t, partly)
	assert.Equal(t, "Done means the export ships.\n\nLeft: the CSV import.", got)

	_, _, err = sessionReplies(fx.database)(context.Background(), fx.session+100, since)
	require.Error(t, err)
}

// The replies are the current conversation's only: after a restart nothing of
// the old one is read, also while the new one has written nothing or has no id.
func TestSessionReplyList_CurrentConversationOnly(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	read := func() []watchmangoal.Reply {
		t.Helper()
		got, err := sessionReplyList(fx.database)(context.Background(), fx.session)
		require.NoError(t, err)
		return got
	}
	assert.Empty(t, read(), "no transcript at all")
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedAgent("a1", "m1", "before the restart"))
	assert.Empty(t, read(), "the new conversation has no transcript yet")

	fx.transcript(t, "conv-2", feedUser("u2", "go on"), feedAgent("a2", "m2", "first"), feedAgent("a3", "m3", "second"))
	got := read()
	require.Len(t, got, 2)
	assert.Equal(t, "first", got[0].Text, "oldest first")
	assert.Equal(t, "second", got[1].Text)
	assert.True(t, time.Date(2026, 10, 1, 10, 0, 5, 0, time.UTC).Equal(got[0].At))

	_, err := fx.database.Exec(`UPDATE terminal_sessions SET agent_session_id = NULL WHERE id = ?`, fx.session)
	require.NoError(t, err)
	assert.Empty(t, read(), "a start whose conversation is not known yet")
}

// Only the current conversation's transcript is opened: an old one that
// cannot be read costs nothing, and neither do the sidecars of its sub-agents,
// whose read error the feed would log with a path (FILES-01).
func TestSessionReplyList_OpensOnlyTheCurrentTranscript(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedAgent("a1", "m1", "before the restart"))
	require.NoError(t, os.Chmod(filepath.Join(fx.dir, "conv-1.jsonl"), 0))
	fx.transcript(t, "conv-2",
		feedUser("n1", "<task-notification>\n<task-id>t1</task-id>\n<tool-use-id>tu1</tool-use-id>\n<status>completed</status>\n"+
			"<summary>Agent \"A\" finished</summary>\n<result>This agent's report was delivered to you as a message from \"t1\".</result>\n</task-notification>"),
		feedAgent("a2", "m2", "after it"))
	side := filepath.Join(fx.dir, "conv-2", "subagents")
	require.NoError(t, os.MkdirAll(side, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(side, "agent-ag1.meta.json"), []byte(`{"toolUseId":"tu1","finished":true}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(side, "agent-ag1.jsonl"), []byte("x\n"), 0))
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })

	got, err := sessionReplyList(fx.database)(context.Background(), fx.session)
	assert.Empty(t, logged.String())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "after it", got[0].Text)
}

// The start turn reads what came after the hand-over in every conversation: an
// answer given before a restart is not lost.
func TestStartTurn_ReplyBeforeARestart(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "handed over"), feedAgent("a1", "m1", "Done means the export ships."))
	read := func() string {
		t.Helper()
		got, partly, err := sessionReplies(fx.database)(context.Background(), fx.session, time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC))
		require.NoError(t, err)
		assert.False(t, partly)
		return got
	}
	assert.Equal(t, "Done means the export ships.", read(), "the new conversation has no transcript yet")
	fx.transcript(t, "conv-2", feedUser("u2", "go on"), feedAgent("a2", "m2", "Left: the CSV import."))
	assert.Equal(t, "Done means the export ships.\n\nLeft: the CSV import.", read(), "in order")
	_, err := fx.database.Exec(`UPDATE terminal_sessions SET agent_session_id = NULL WHERE id = ?`, fx.session)
	require.NoError(t, err)
	assert.Equal(t, "Done means the export ships.\n\nLeft: the CSV import.", read(), "a start whose conversation is not known yet")
}

// brokenRollout is a compressed Codex rollout that does not decode.
const brokenRollout = "\x28\xb5\x2f\xfdnot a frame"

// codexFx makes the session a Codex one whose rollouts hold these bytes.
func (fx sessionFeedFx) codexFx(t *testing.T, rollouts map[string]string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	day := filepath.Join(home, "sessions", "2026", "10", "01")
	require.NoError(t, os.MkdirAll(day, 0o755))
	for conv, body := range rollouts {
		require.NoError(t, os.WriteFile(filepath.Join(day, "rollout-2026-10-01T10-00-00-"+conv+".jsonl"), []byte(body), 0o600))
	}
	_, err := fx.database.Exec(`UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?`, fx.session)
	require.NoError(t, err)
}

// One unreadable old conversation does not hide the answer in a newer one: the
// start turn has the text and knows that a part was not read. The current
// conversation's readers do not open the old one.
func TestStartTurn_UnreadableOldConversationKeepsTheAnswer(t *testing.T) {
	const older, newer = "0199a213-81c0-7800-8aa1-bbab2a035a51", "0199a213-81c0-7800-8aa1-bbab2a035a52"
	since := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	said := func(at, text string) string {
		return jsonRec(map[string]any{"timestamp": at, "type": "event_msg", "payload": map[string]any{
			"type": "item_completed", "item": map[string]any{"type": "AgentMessage", "id": "m1", "content": []map[string]any{{"type": "Text", "text": text}}}}})
	}
	answer := said("2026-10-01T10:02:00Z", "Done means the export ships.")
	fx := newSessionFeedFx(t, older, newer)
	read := func(ctx context.Context) (string, bool, error) {
		return sessionReplies(fx.database)(ctx, fx.session, since)
	}

	for name, rollouts := range map[string]map[string]string{
		"the old one":     {older: brokenRollout, newer: answer},
		"the current one": {older: answer, newer: brokenRollout},
	} {
		fx.codexFx(t, rollouts)
		got, partly, err := read(t.Context())
		require.NoError(t, err, name)
		assert.Equal(t, "Done means the export ships.", got, name)
		assert.True(t, partly, name)
		list, err := sessionReplyList(fx.database)(t.Context(), fx.session)
		if rollouts[newer] == brokenRollout {
			require.Error(t, err)
			assert.Empty(t, list)
			continue
		}
		require.NoError(t, err)
		require.Len(t, list, 1)
	}

	fx.codexFx(t, map[string]string{older: brokenRollout, newer: brokenRollout})
	got, partly, err := read(t.Context())
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.True(t, partly, "no text, and never as a session that wrote nothing")

	fx.codexFx(t, map[string]string{older: answer, newer: brokenRollout})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, _, err = read(ctx)
	require.ErrorIs(t, err, context.Canceled, "a cancelled turn has no partial text")
	assert.Empty(t, got)
}

// A conversation its harness could read only in part, or not at all: the start
// turn is told, and the current conversation's readers give the text there is,
// or an error when there is none.
func TestStartTurn_HarnessReadInPart(t *testing.T) {
	const conv = "11111111-2222-4333-8444-555555555555"
	fx := newSessionFeedFx(t, conv)
	home, err := os.UserHomeDir() // the test's own
	require.NoError(t, err)
	_, err = fx.database.Exec(`UPDATE terminal_sessions SET kind = 'agy' WHERE id = ?`, fx.session)
	require.NoError(t, err)
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", conv, ".system_generated", "logs")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	// A folder where the transcript is: it is there and cannot be read.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "transcript_full.jsonl"), 0o700))

	got, partly, err := sessionReplies(fx.database)(t.Context(), fx.session, time.Time{})
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.True(t, partly)
	list, err := sessionReplyList(fx.database)(t.Context(), fx.session)
	require.ErrorIs(t, err, sessionfeed.ErrPartial)
	assert.Empty(t, list)
}

// The ledger is in order of first use: after a resume of the older conversation
// its newer answer still comes last, as the start turn keeps the end.
func TestStartTurn_ReplyAfterAResumeComesLast(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	said := func(id, at, text string) string {
		return jsonRec(map[string]any{"type": "assistant", "uuid": id, "timestamp": at,
			"message": map[string]any{"id": "m-" + id, "role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	}
	fx.transcript(t, "conv-1", feedUser("u1", "go"), said("a1", "2026-10-01T10:01:00Z", "first"), said("a3", "2026-10-01T10:03:00Z", "newest"))
	fx.transcript(t, "conv-2", feedUser("u2", "go on"), said("a2", "2026-10-01T10:02:00Z", "second"))
	got, partly, err := sessionReplies(fx.database)(context.Background(), fx.session, time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.False(t, partly)
	assert.Equal(t, "first\n\nsecond\n\nnewest", got)
}

// A transcript whose last record is cut mid-write gives the whole records.
func TestSessionReplies_TranscriptCutMidWrite(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	last := feedAgent("a2", "m2", "never finished")
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedAgent("a1", "m1", "whole"), last[:len(last)/2])
	got, err := sessionReplyList(fx.database)(context.Background(), fx.session)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "whole", got[0].Text)

	fx.transcript(t, "conv-1", last[:len(last)/2])
	got, err = sessionReplyList(fx.database)(context.Background(), fx.session)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The composed prompt of `ai query --checkin`: the first check-in has the
// start turn's rules and what the session answered.
func TestStartTurn_ComposedByAIQuery(t *testing.T) {
	e, goal := newCheckinEnv(t)
	folder := t.TempDir()
	wb, err := e.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, wb, goal)
	require.NoError(t, err)
	res, err := e.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'T', ?, 'conv-1', ?)`, wb, folder, goal)
	require.NoError(t, err)
	session, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = e.d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-10T09:00:00Z', 'desktop')`, session)
	require.NoError(t, err)
	_, err = e.d.Exec(`INSERT INTO session_messages (workbench_id, to_session_id, kind, text, state, created_at, delivered_at, goal_target_id)
		VALUES (?, ?, 'message', ?, 'delivered', '2026-12-10T09:00:00Z', '2026-12-10T09:00:01Z', ?)`, wb, session, watchmangoal.HandoverMessage(goal), goal)
	require.NoError(t, err)
	home, err := os.UserHomeDir() // the test's own
	require.NoError(t, err)
	dir := filepath.Join(home, ".claude", "projects", agentlog.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "conv-1.jsonl"), []byte(jsonRec(map[string]any{
		"type": "assistant", "uuid": "a1", "timestamp": "2026-12-10T09:01:00Z",
		"message": map[string]any{"id": "m1", "role": "assistant", "content": []map[string]any{{"type": "text", "text": "Done means the export ships."}}},
	})), 0o600))

	runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	assert.Contains(t, e.captured(t, "system.txt"), "This is the goal's start turn")
	assert.Contains(t, e.captured(t, "prompt.txt"), "Done means the export ships.")
	assert.Contains(t, e.captured(t, "prompt.txt"), `"last_reply":{"at":`)
	assert.Contains(t, e.captured(t, "system.txt"), "last_reply is the newest text")

	doneAt := ""
	require.NoError(t, e.d.QueryRow(`SELECT start_done_at FROM watchman_goals WHERE target_id = ?`, goal).Scan(&doneAt))
	assert.Empty(t, doneAt, "the daemon ends the start turn, under its claim")
}
