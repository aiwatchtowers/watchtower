package watchmangoal

import (
	"context"
	"database/sql"
	"testing"
	"time"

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
	exec(t, d, `UPDATE session_messages SET created_at = '2026-12-09T11:00:00Z' WHERE id = ?`, later)
	assert.Equal(t, failed, line().MessageID, "a failure is over after 24 h")

	last := goalLine(t, d, wb, root, worker, "2026-12-10T11:59:30Z")
	require.NoError(t, d.SettleSessionMessage(t.Context(), last, db.SessionMessageDelivered, "", now))
	assert.Nil(t, line(), "a later line arrived")
}

// A line that waited past its lifetime is older than a day when it fails: the
// chat's note of the failure says when that was.
func TestProgress_TaskLineExpiredToday(t *testing.T) {
	now := utc("2026-12-10T12:00:00Z")
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	task := newTarget(t, d, wb, root)
	worker := newSession(t, d, wb, "claude", task)
	var conv int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = ConversationFor(tx, root)
		return err
	}))
	id := goalLine(t, d, wb, root, worker, "2026-12-07T09:00:00Z")
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), id, "expired"))
	note := func(at time.Time) {
		exec(t, d, `DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
		exec(t, d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key) VALUES (?, 'assistant', 'n', ?, ?)`,
			conv, at.Unix(), db.WatchmanLineChatKey(id, "failed"))
	}
	load := func() *LineState {
		p, err := LoadProgress(context.Background(), d, wb, newSession(t, d, wb, "claude", root), now, nil)
		require.NoError(t, err)
		return p.Items[0].Line
	}
	assert.Nil(t, load(), "no note: the time it was queued counts")
	note(now.Add(-2 * time.Hour))
	require.NotNil(t, load())
	assert.Equal(t, "expired", load().Reason)
	note(now.Add(-25 * time.Hour))
	assert.Nil(t, load())
}
