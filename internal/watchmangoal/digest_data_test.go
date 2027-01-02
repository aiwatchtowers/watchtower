package watchmangoal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
)

// The digest has the state the turn's tree shows: the row's, overlaid with
// what the session host runs. A host that was not read is an error, not a
// guess.
func TestCheckinDigestData_LivenessOverlay(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	working(t, d, s)
	read := func(running map[int64]bool) string {
		body, _, err := CheckinDigestData(context.Background(), d, goal, testNow, nil,
			func(context.Context) (map[int64]bool, error) { return running, nil }, nil)
		require.NoError(t, err)
		return string(body)
	}
	assert.Contains(t, read(map[int64]bool{s: true}), `"state":"running"`)
	assert.Contains(t, read(map[int64]bool{}), `"state":"stopped"`)

	down := errors.New("host down")
	_, _, err := CheckinDigestData(context.Background(), d, goal, testNow, nil,
		func(context.Context) (map[int64]bool, error) { return nil, down }, nil)
	require.ErrorIs(t, err, down)
	_, _, err = CheckinDigestData(context.Background(), d, goal, testNow, nil, nil, nil)
	require.ErrorIs(t, err, errNoSessionHost)
}

func digestBody(t *testing.T, d *db.DB, goal int64, now time.Time) string {
	t.Helper()
	return digestWith(t, d, goal, now, nil)
}

func digestWith(t *testing.T, d *db.DB, goal int64, now time.Time, activity ActivityFunc) string {
	t.Helper()
	body, _, err := CheckinDigestData(context.Background(), d, goal, now, activity,
		func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil }, nil)
	require.NoError(t, err)
	return string(body)
}

// An answer moves nothing else in the block, and the turn is there to act on
// it. The age of an answer is no event.
func TestCheckinDigestData_AskAnswered(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	for _, c := range []struct {
		name            string
		target, session any
	}{{"of the goal's task", newTarget(t, d, wb, goal), nil}, {"of a session under the goal", nil, s}} {
		exec(t, d, `INSERT INTO owner_asks (project_id, target_id, session_id, kind, title) VALUES (?, ?, ?, 'question', 'Which index?')`,
			wb, c.target, c.session)
		first := digestBody(t, d, goal, testNow)
		exec(t, d, `UPDATE owner_asks SET status = 'answered', answer = '{}', answered_at = '2026-12-10T08:00:00Z' WHERE status = 'open'`)
		answered := digestBody(t, d, goal, testNow)
		assert.NotEqual(t, first, answered, c.name)
		assert.Equal(t, answered, digestBody(t, d, goal, testNow.Add(72*time.Hour)), c.name)
	}
}

// The prompt lists maxChatTasks tasks; a digest reads them all.
func TestCheckinDigestData_TaskPastTheCut(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	var last int64
	for range maxChatTasks + 1 {
		last = moves(t, d, wb, goal, "task", step{"in_progress", "2026-12-09T08:00:00Z"})
	}
	first := digestBody(t, d, goal, testNow)
	exec(t, d, `UPDATE targets SET status = 'in_review' WHERE id = ?`, last)
	assert.NotEqual(t, first, digestBody(t, d, goal, testNow))
}

// A priority changes the board order a criterion lists its tasks in, and
// nothing that happened to the goal.
func TestCheckinDigestData_BoardReorderIsNoEvent(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	a, b := newTarget(t, d, wb, goal), newTarget(t, d, wb, goal)
	link(t, d, mustSet(t, d, goal, 0, "tests pass").Criteria[0].ID, a, b)
	first := digestBody(t, d, goal, testNow)
	exec(t, d, `UPDATE targets SET priority = 'high' WHERE id = ?`, b)
	assert.Equal(t, first, digestBody(t, d, goal, testNow))
}

// Which of a task's sessions was active last decides whether an agent is at
// work on it, and so which tasks the prompt shows: no event.
func TestCheckinDigestData_TurnsTakenPastTheCut(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	var last int64
	for range maxChatTasks + 1 {
		last = moves(t, d, wb, goal, "task", step{"in_progress", "2026-12-09T08:00:00Z"})
	}
	a, b := newSession(t, d, wb, "claude", last), newSession(t, d, wb, "claude", last)
	working(t, d, a)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, b)
	active := func(session int64, at string) {
		exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, at, session)
	}
	active(a, "2026-12-10T08:50:00Z")
	active(b, "2026-12-10T08:51:00Z")
	first := digestBody(t, d, goal, testNow)
	active(a, "2026-12-10T08:52:00Z")
	assert.Equal(t, first, digestBody(t, d, goal, testNow))
}

// One unread post, read by the turn, then another one: the count is 1 again.
func TestCheckinDigestData_NewPostAfterARead(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	ctx := context.Background()
	bench := agentbus.Channel{Name: agentbus.BenchChannel}
	_, err := agentbus.Post(ctx, d, wb, s, bench, "the API is ready")
	require.NoError(t, err)
	first := digestBody(t, d, goal, testNow)
	res, err := agentbus.ReadForGoal(ctx, d, wb, goal, nil, 0)
	require.NoError(t, err)
	require.Len(t, res.Posts, 1)
	_, err = agentbus.Post(ctx, d, wb, s, bench, "the API is broken")
	require.NoError(t, err)
	second := digestBody(t, d, goal, testNow)
	assert.NotEqual(t, first, second)

	_, err = agentbus.PostFromWatchman(ctx, d, wb, goal, bench, "looking")
	require.NoError(t, err)
	assert.Equal(t, second, digestBody(t, d, goal, testNow), "its own post is no news to it")
}

// The tree says running for working, waiting and approval alike; the turn's
// Sessions section tells them apart. Which session was active last is no event.
func TestCheckinDigestData_AgentStateChangesIt(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	a, b := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", goal)
	set := func(session int64, state, at string) {
		exec(t, d, `UPDATE terminal_sessions SET agent_state = ?, last_active_at = ? WHERE id = ?`, state, at, session)
	}
	set(a, "waiting", "2026-12-10T08:50:00Z")
	set(b, "waiting", "2026-12-10T08:51:00Z")
	first := digestBody(t, d, goal, testNow)
	set(a, "waiting", "2026-12-10T08:52:00Z")
	assert.Equal(t, first, digestBody(t, d, goal, testNow), "a new order by activity")
	set(a, "approval", "2026-12-10T08:52:00Z")
	assert.NotEqual(t, first, digestBody(t, d, goal, testNow))
}

// A session that finishes again with another summary stays finished.
func TestCheckinDigestData_FinishSummaryChangesIt(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:00:00Z', finish_summary = 'The index is built' WHERE id = ?`, s)
	first := digestBody(t, d, goal, testNow)
	exec(t, d, `UPDATE terminal_sessions SET finish_summary = 'The index is broken' WHERE id = ?`, s)
	assert.NotEqual(t, first, digestBody(t, d, goal, testNow))
}

func TestCheckinDigestData_DecisionChangesIt(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	other := newSession(t, d, wb, "claude", newTarget(t, d, wb, 0))
	decide := func(session, target any, decision string) {
		exec(t, d, `INSERT INTO session_decisions (workbench_id, session_id, target_id, decided_by, decision, created_at)
			VALUES (?, ?, ?, 'agent', ?, '2026-12-10T08:00:00Z')`, wb, session, target, decision)
	}
	first := digestBody(t, d, goal, testNow)
	decide(s, nil, "use sqlite")
	second := digestBody(t, d, goal, testNow)
	assert.NotEqual(t, first, second, "of a session under the goal")
	decide(nil, goal, "ship on Monday")
	third := digestBody(t, d, goal, testNow)
	assert.NotEqual(t, second, third, "of the goal's target")
	decide(other, nil, "use postgres")
	assert.Equal(t, third, digestBody(t, d, goal, testNow), "of another goal")
}

// The PRs section names a merge of any goal task's PR, which no session's
// branch need be on: the cached state alone moves it. How long ago it merged
// does not, nor does another folder's PR of the same number.
func TestCheckinDigestData_MergedPRChangesIt(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	task := newTarget(t, d, wb, goal)
	exec(t, d, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship the search', '2026-12-10T09:00:00Z', 'owner_ui')`, goal)
	exec(t, d, `UPDATE targets SET pr = '42' WHERE id = ?`, task)
	prState(t, d, wb, "pr:42", "open", time.Time{})
	first := digestBody(t, d, goal, testNow)
	exec(t, d, `UPDATE workbench_pr_states SET checked_at = '2026-12-10T12:05:00Z'`)
	assert.Equal(t, first, digestBody(t, d, goal, testNow), "read again, still open")

	exec(t, d, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, wb)
	exec(t, d, `INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, merged_at, checked_at)
		VALUES (?, (SELECT MAX(id) FROM workbench_folders), 'pr:42', 'merged', '2026-12-10T11:00:00Z', '2026-12-10T12:00:00Z')`, wb)
	assert.Equal(t, first, digestBody(t, d, goal, testNow), "another folder's")

	exec(t, d, `UPDATE workbench_pr_states SET state = 'merged', merged_at = '2026-12-10T11:30:00Z' WHERE state = 'open'`)
	merged := digestBody(t, d, goal, testNow)
	assert.NotEqual(t, first, merged)
	exec(t, d, `UPDATE watchman_goals SET checkin_at = '2026-12-10T11:45:00Z' WHERE target_id = ?`, goal)
	assert.Equal(t, merged, digestBody(t, d, goal, testNow.Add(72*time.Hour)), "the cutoff moves past it")
}

// A shell is in no tree, but the Sessions section names it with its task.
func TestCheckinDigestData_ShellChangesIt(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	task := newTarget(t, d, wb, goal)
	s := newSession(t, d, wb, "shell", goal)
	first := digestBody(t, d, goal, testNow)
	exec(t, d, `UPDATE terminal_sessions SET title = 'Load test' WHERE id = ?`, s)
	second := digestBody(t, d, goal, testNow)
	assert.NotEqual(t, first, second, "its title")
	exec(t, d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, task, s)
	assert.NotEqual(t, second, digestBody(t, d, goal, testNow), "its task")
}

// The Decisions section shows Watchman's choices on every item of the goal's
// tasks and sessions, those of sessions not handed over too, and whichever
// item was decided last. An item without a choice shows nothing there.
func TestCheckinDigestData_WatchmanChoiceChangesIt(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	ref := 0
	item := func(session, target any) (id int64) {
		ref++
		res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, created_at)
			VALUES (?, ?, ?, 'ask', 'ask', ?, 'queued','2026-12-10T08:00:00Z')`, wb, session, target, ref)
		require.NoError(t, err)
		id, err = res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	decide := func(id int64, choice string) {
		exec(t, d, `UPDATE watchman_items SET state = 'done', outcome = 'answered', choice = ?, decided_at = '2026-12-10T08:30:00Z' WHERE id = ?`, choice, id)
	}
	shown := func() []string {
		got, err := ReadCheckinDigest(context.Background(), d, goal, testNow.AddDate(0, 0, -7), 100)
		require.NoError(t, err)
		return got.Decisions
	}
	ofSession, ofTarget := item(s, nil), item(nil, newTarget(t, d, wb, goal))
	other := item(nil, newTarget(t, d, wb, 0))
	seen := []string{digestBody(t, d, goal, testNow)}
	require.Empty(t, shown())
	// The older item is decided last.
	for i, id := range []int64{ofTarget, ofSession} {
		decide(id, "Trigram")
		require.Len(t, shown(), i+1)
		got := digestBody(t, d, goal, testNow)
		assert.NotContains(t, seen, got)
		seen = append(seen, got)
	}
	// An item queued again and decided the other way between two slots: the
	// count of decisions is the same, the line is not.
	decide(ofSession, "Prefix")
	require.Contains(t, shown()[0]+shown()[1], "Prefix")
	last := digestBody(t, d, goal, testNow)
	assert.NotContains(t, seen, last)
	assert.Equal(t, last, digestBody(t, d, goal, testNow.Add(72*time.Hour)), "its age is no event")
	decide(other, "Full text")
	require.Len(t, shown(), 2)
	assert.Equal(t, last, digestBody(t, d, goal, testNow), "of another goal")
}

// A session being deleted has no mark, also when the tree read before the
// owner's delete still lists it.
func TestCheckinDigestData_DeletingSessionHasNoMark(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	kept, gone := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", goal)
	ids := func() (out []int64) {
		tx, err := d.Begin()
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		marks, err := digestSessionMarks(context.Background(), tx, goal, []db.GoalTreeSession{{ID: kept}, {ID: gone}})
		require.NoError(t, err)
		for _, m := range marks {
			out = append(out, m.ID)
		}
		return out
	}
	require.Equal(t, []int64{kept, gone}, ids())
	exec(t, d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T08:00:00Z' WHERE id = ?`, gone)
	assert.Equal(t, []int64{kept}, ids())
}

// A chat past its Live Slack mark is not read into the stored digest (LIVE-01).
// It is an error, so the turn runs: a digest without its proposals and lines
// would call a change there nothing new.
func TestCheckinDigestData_LiveSlackChatIsAnError(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	var conv, before, live int64
	require.NoError(t, d.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, CAST(? AS TEXT), 1, 1) RETURNING id`, db.WatchmanGoalContextType, goal).Scan(&conv))
	digestBody(t, d, goal, testNow) // a chat with no message yet
	for _, id := range []*int64{&before, &live} {
		require.NoError(t, d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, created_at)
			VALUES (?, 'assistant', 'a reply', 1) RETURNING id`, conv).Scan(id))
	}
	digestBody(t, d, goal, testNow)
	exec(t, d, `UPDATE chat_conversations SET live_slack_since = ? WHERE id = ?`, live, conv)
	_, _, err := CheckinDigestData(context.Background(), d, goal, testNow, nil,
		func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil }, nil)
	require.ErrorIs(t, err, errLiveSlackChat)
}

// A chat turn goes on without the progress; a digest does not.
func TestCheckinDigestData_ProgressFailureIsAnError(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	task, _ := busyTask(t, d, wb, goal, "task")
	exec(t, d, `UPDATE target_status_history SET changed_at = 'not a time' WHERE target_id = ?`, task)
	_, _, err := CheckinDigestData(context.Background(), d, goal, testNow, nil,
		func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil }, nil)
	require.ErrorIs(t, err, errNoProgress)
}
