package watchmangoal

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// goalLine queues a line of goal to session at an RFC 3339 time.
func goalLine(t *testing.T, d *db.DB, wb, goal, session int64, at string) int64 {
	t.Helper()
	id, err := d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "secret words",
		ToSessionID: sql.NullInt64{Int64: session, Valid: true}, GoalTargetID: sql.NullInt64{Int64: goal, Valid: true}, GoalArmed: true})
	require.NoError(t, err)
	exec(t, d, `UPDATE session_messages SET created_at = ? WHERE id = ?`, at, id)
	return id
}

// TestProgress_TaskLine: a task carries the line to its session that did not
// arrive: the one that waits longest with what holds it, else the newest that
// failed in the last 24 h, until a later line is delivered.
func TestProgress_TaskLine(t *testing.T) {
	now := utc("2026-12-10T12:00:00Z")
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	task := moves(t, d, wb, root, "task", step{"in_progress", "2026-12-10T08:00:00Z"})
	worker := newSession(t, d, wb, "claude", task)
	s := newSession(t, d, wb, "claude", root)
	line := func() *LineState {
		t.Helper()
		p := progress(t, d, wb, s, now)
		require.Len(t, p.Items, 1)
		return p.Items[0].Line
	}
	assert.Nil(t, line())

	// The daemon's notice and a line of no goal are not Watchman's.
	_, err := d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "x",
		ToSessionID: sql.NullInt64{Int64: worker, Valid: true}})
	require.NoError(t, err)
	assert.Nil(t, line())

	failed := goalLine(t, d, wb, root, worker, "2026-12-10T09:00:00Z")
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), failed, "not_running"))
	want := &LineState{MessageID: failed, SessionID: worker, State: "failed", Reason: "not_running", QueuedAt: utc("2026-12-10T09:00:00Z")}
	assert.Equal(t, want, line())

	waits := goalLine(t, d, wb, root, worker, "2026-12-10T11:00:00Z")
	require.NoError(t, d.SetSessionMessageHold(t.Context(), waits, "agent_busy"))
	later := goalLine(t, d, wb, root, worker, "2026-12-10T11:59:00Z")
	assert.Equal(t, &LineState{MessageID: waits, SessionID: worker, State: "queued", Reason: "agent_busy", QueuedAt: utc("2026-12-10T11:00:00Z")}, line())

	// Typed without its Return did not reach the agent.
	require.NoError(t, d.SettleSessionMessage(t.Context(), waits, db.SessionMessageDelivered, db.SessionMessageTypedNotSubmitted, now))
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), later, "left_goal"))
	assert.Equal(t, later, line().MessageID)
	failedAt(t, d, failed, "2026-12-10T09:05:00Z")
	failedAt(t, d, later, "2026-12-09T11:00:00Z")
	assert.Equal(t, failed, line().MessageID, "a failure is over after 24 h")

	last := goalLine(t, d, wb, root, worker, "2026-12-10T11:59:30Z")
	require.NoError(t, d.SettleSessionMessage(t.Context(), last, db.SessionMessageDelivered, "", now))
	assert.Nil(t, line(), "a later line arrived")
}

// failedAt sets when line id failed.
func failedAt(t *testing.T, d *db.DB, id int64, at string) {
	t.Helper()
	exec(t, d, `UPDATE session_messages SET failed_at = ? WHERE id = ?`, at, id)
}

// A line that waited past its lifetime is older than a day when it fails: the
// row says when that was. One that failed before the row said so goes by the
// time it was queued.
func TestProgress_TaskLineExpiredToday(t *testing.T) {
	now := utc("2026-12-10T12:00:00Z")
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	worker := newSession(t, d, wb, "claude", newTarget(t, d, wb, root))
	s := newSession(t, d, wb, "claude", root)
	id := goalLine(t, d, wb, root, worker, "2026-12-07T09:00:00Z")
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), id, "expired"))
	load := func() *LineState { return progress(t, d, wb, s, now).Items[0].Line }
	failedAt(t, d, id, "2026-12-10T10:00:00Z")
	require.NotNil(t, load())
	assert.Equal(t, "expired", load().Reason)
	failedAt(t, d, id, "2026-12-09T11:00:00Z")
	assert.Nil(t, load())
	exec(t, d, `UPDATE session_messages SET failed_at = NULL WHERE id = ?`, id)
	assert.Nil(t, load())
	exec(t, d, `UPDATE session_messages SET created_at = '2026-12-10T09:00:00Z' WHERE id = ?`, id)
	assert.NotNil(t, load())
}

// A task and its session moved from goal A to goal B: A's lines are not B's,
// and a line of another goal that arrived hides no failure of this one.
func TestProgress_TaskLineOfAnotherGoal(t *testing.T) {
	now := utc("2026-12-10T12:00:00Z")
	d, wb := board(t)
	a, b := newTarget(t, d, wb, 0), newTarget(t, d, wb, 0)
	task := newTarget(t, d, wb, a)
	worker := newSession(t, d, wb, "claude", task)
	s := newSession(t, d, wb, "claude", b)
	goalLine(t, d, wb, a, worker, "2026-12-10T09:00:00Z")
	exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, b, task)
	line := func() *LineState {
		t.Helper()
		p := progress(t, d, wb, s, now)
		require.Len(t, p.Items, 1)
		return p.Items[0].Line
	}
	assert.Nil(t, line(), "A's line waits, on A")

	failed := goalLine(t, d, wb, b, worker, "2026-12-10T10:00:00Z")
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), failed, "not_running"))
	other := goalLine(t, d, wb, a, worker, "2026-12-10T11:00:00Z")
	require.NoError(t, d.SettleSessionMessage(t.Context(), other, db.SessionMessageDelivered, "", now))
	require.NotNil(t, line(), "A's delivery says nothing of B's line")
	assert.Equal(t, failed, line().MessageID)
}

// The session on the goal itself is no task: its line is the progress's own.
func TestProgress_RootLine(t *testing.T) {
	now := utc("2026-12-10T12:00:00Z")
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	newTarget(t, d, wb, root)
	s := newSession(t, d, wb, "claude", root)
	load := func() *LineState {
		t.Helper()
		p := progress(t, d, wb, s, now)
		require.Len(t, p.Items, 1)
		assert.Nil(t, p.Items[0].Line, "the task has none")
		return p.RootLine
	}
	assert.Nil(t, load())
	failed := goalLine(t, d, wb, root, s, "2026-12-10T09:00:00Z")
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), failed, "not_running"))
	assert.Equal(t, &LineState{MessageID: failed, SessionID: s, State: "failed", Reason: "not_running", QueuedAt: utc("2026-12-10T09:00:00Z")}, load())
	waits := goalLine(t, d, wb, root, s, "2026-12-10T11:00:00Z")
	require.NoError(t, d.SetSessionMessageHold(t.Context(), waits, "agent_busy"))
	assert.Equal(t, &LineState{MessageID: waits, SessionID: s, State: "queued", Reason: "agent_busy", QueuedAt: utc("2026-12-10T11:00:00Z")}, load())
	require.NoError(t, d.SettleSessionMessage(t.Context(), waits, db.SessionMessageDelivered, "", now))
	assert.Nil(t, load(), "it arrived")
}
