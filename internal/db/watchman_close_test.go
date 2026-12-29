package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closable is the ids WatchmanClosableSessions lists; only as there.
func closable(t *testing.T, d *DB, only int64) []int64 {
	t.Helper()
	list, err := d.WatchmanClosableSessions(context.Background(), only)
	require.NoError(t, err)
	var ids []int64
	for _, s := range list {
		ids = append(ids, s.SessionID)
	}
	return ids
}

// A session is listed, finished or not, once its leaf is done; each thing
// still waited for keeps it out.
func TestWatchmanClosableSessions(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := a.d.Exec(sql, args...)
		require.NoError(t, err)
	}
	assert.Empty(t, closable(t, a.d, 0), "its leaf is open")
	run(`UPDATE targets SET status = 'done' WHERE id = ?`, a.l1)
	assert.Equal(t, []int64{s}, closable(t, a.d, 0))
	run(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z' WHERE id = ?`, s)
	assert.Equal(t, []int64{s}, closable(t, a.d, s), "a finished one too")
	assert.Empty(t, closable(t, a.d, s+100), "another one alone")

	run(`INSERT INTO owner_asks (project_id, session_id, kind, title) VALUES (?, ?, 'question', 'Which port?')`, a.wb, s)
	assert.Empty(t, closable(t, a.d, 0), "its ask is open")
	run(`UPDATE owner_asks SET status = 'withdrawn'`)

	run(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'handover', 'session', ?, 'queued', '2026-12-01T10:00:00Z')`, a.wb, s, s)
	assert.Empty(t, closable(t, a.d, 0), "its hand-over is not decided")
	run(`UPDATE watchman_items SET state = 'done', error = ?`, WatchmanStartPending)
	assert.Empty(t, closable(t, a.d, 0), "its next session is owed")
	run(`UPDATE watchman_items SET error = ''`)
	assert.Equal(t, []int64{s}, closable(t, a.d, 0))

	child := driveSession(t, a.d, a.wb, a.other)
	run(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, s, child)
	assert.Empty(t, closable(t, a.d, 0), "a sub-session's row names it")
	run(`UPDATE terminal_sessions SET parent_session_id = NULL WHERE id = ?`, child)

	run(`UPDATE terminal_sessions SET delete_requested_at = 'x' WHERE id = ?`, s)
	assert.Empty(t, closable(t, a.d, 0), "being deleted already")
}

// Closing needs the session's own coverage: a covered parent session gives
// its sub-session none.
func TestWatchmanClosableSessions_ParentCoverageIsNoRight(t *testing.T) {
	a := newArmedTree(t)
	parent := driveSession(t, a.d, a.wb, a.l1)
	child := driveSession(t, a.d, a.wb, a.other)
	_, err := a.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	require.NoError(t, err)
	_, err = a.d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, a.other)
	require.NoError(t, err)
	assert.Empty(t, closable(t, a.d, 0))
	a.arm(t, a.other)
	assert.Equal(t, []int64{child}, closable(t, a.d, 0))
}

// What the caller writes with the delete lands only with it: an error keeps
// the row, and a delete that takes no row writes nothing.
func TestDeleteMarkedChildless_WritesWithTheDelete(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	ctx := context.Background()
	ok, err := a.d.MarkTerminalDeleteRequested(ctx, s, closeStampA)
	require.NoError(t, err)
	require.True(t, ok)
	calls := 0
	with := func(*sql.Tx) error { calls++; return nil }
	gone, err := a.d.DeleteMarkedChildlessTerminalSession(ctx, s, "another stamp", with)
	require.NoError(t, err)
	assert.False(t, gone)
	assert.Zero(t, calls)
	_, err = a.d.DeleteMarkedChildlessTerminalSession(ctx, s, closeStampA, func(*sql.Tx) error { return errors.New("disk full") })
	require.Error(t, err)
	gone, err = a.d.DeleteMarkedChildlessTerminalSession(ctx, s, closeStampA, with)
	require.NoError(t, err)
	assert.True(t, gone, "the failed one kept the row")
	assert.Equal(t, 1, calls)
}

// A group session that finished holds the group's leaves until its hand-over
// is settled: the next session goes on with the same leaves.
func TestClaim_NextTaskGroupHandoverNotSettled(t *testing.T) {
	a := newArmedTree(t)
	task := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.l1), "task")
	group := driveSession(t, a.d, a.wb, a.l1)
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := a.d.Exec(sql, args...)
		require.NoError(t, err)
	}
	run(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, wmTime(a.now), group)
	run(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'handover', 'session', ?, 'queued', ?)`, a.wb, group, group, wmTime(a.now))
	taken := func() bool {
		t.Helper()
		got, err := a.d.WatchmanGroupTaken(context.Background(), a.r, task, a.now)
		require.NoError(t, err)
		return got
	}
	assert.True(t, taken(), "not decided")
	run(`UPDATE watchman_items SET state = 'done', error = ?`, WatchmanStartPending)
	assert.True(t, taken(), "its next session is owed")
	assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, WatchmanStart{TargetID: task, NextTask: true, DriveRoot: a.r}))
	run(`UPDATE watchman_items SET error = '', outcome = 'parked'`)
	assert.True(t, taken(), "parked for the owner")
	run(`UPDATE watchman_items SET owner_done_at = ?`, wmTime(a.now))
	assert.False(t, taken(), "the owner settled it")
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: task, NextTask: true, DriveRoot: a.r}))
}
