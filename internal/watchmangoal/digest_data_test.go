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
		body, _, err := CheckinDigestData(context.Background(), d, goal, testNow,
			func(context.Context) (map[int64]bool, error) { return running, nil })
		require.NoError(t, err)
		return string(body)
	}
	assert.Contains(t, read(map[int64]bool{s: true}), `"state":"running"`)
	assert.Contains(t, read(map[int64]bool{}), `"state":"stopped"`)

	down := errors.New("host down")
	_, _, err := CheckinDigestData(context.Background(), d, goal, testNow,
		func(context.Context) (map[int64]bool, error) { return nil, down })
	require.ErrorIs(t, err, down)
	_, _, err = CheckinDigestData(context.Background(), d, goal, testNow, nil)
	require.ErrorIs(t, err, errNoSessionHost)
}

func digestBody(t *testing.T, d *db.DB, goal int64, now time.Time) string {
	t.Helper()
	body, _, err := CheckinDigestData(context.Background(), d, goal, now,
		func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil })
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

// A chat turn goes on without the progress; a digest does not.
func TestCheckinDigestData_ProgressFailureIsAnError(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	task, _ := busyTask(t, d, wb, goal, "task")
	exec(t, d, `UPDATE target_status_history SET changed_at = 'not a time' WHERE target_id = ?`, task)
	_, _, err := CheckinDigestData(context.Background(), d, goal, testNow,
		func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil })
	require.ErrorIs(t, err, errNoProgress)
}
