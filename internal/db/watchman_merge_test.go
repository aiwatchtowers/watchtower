package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The merge step's reads and writes (autofinish Task 3).

func queueMergeItem(t *testing.T, d *DB, it WatchmanItem) int64 {
	t.Helper()
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = QueueWatchmanMergeTx(tx, it)
		return err
	}))
	return id
}

func TestCountDecidingWatchmanItemsExcept_LeavesOutKinds(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i, kind := range []string{"ask", "merge", "merge"} {
		_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, lease_until, created_at)
			VALUES (?, ?, ?, ?, 'deciding', ?, ?)`, wb, kind, map[string]string{"ask": "ask", "merge": "round"}[kind], i+1,
			wmTime(now.Add(time.Minute)), wmTime(now))
		require.NoError(t, err)
	}
	all, err := d.CountDecidingWatchmanItems(now)
	require.NoError(t, err)
	assert.Equal(t, 3, all)
	n, err := d.CountDecidingWatchmanItemsExcept(now, "merge")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	n, err = d.CountDecidingWatchmanItemsExcept(now, "merge", "ask")
	require.NoError(t, err)
	assert.Zero(t, n)
}

// A waiting_fix item is leased again once its not_before comes, never before;
// RewaitFixWatchmanItem puts it back keeping the fix's columns.
func TestLease_WaitingFixAfterNotBefore(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	id := queueMergeItem(t, d, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 1, CreatedAt: now})
	it, err := d.leaseWatchmanItem(now, 10*time.Minute, nil, false)
	require.NoError(t, err)
	require.NotNil(t, it)
	ok, err := d.WaitFixWatchmanItem(id, *it.LeaseUntil, now.Add(10*time.Minute), "conflict", "h1", now)
	require.NoError(t, err)
	require.True(t, ok)

	it, err = d.leaseWatchmanItem(now.Add(9*time.Minute), 10*time.Minute, nil, false)
	require.NoError(t, err)
	assert.Nil(t, it, "not before its not_before")
	later := now.Add(10 * time.Minute)
	it, err = d.leaseWatchmanItem(later, 10*time.Minute, nil, false)
	require.NoError(t, err)
	require.NotNil(t, it)
	assert.Equal(t, "deciding", it.State)
	assert.Equal(t, "h1", it.FixHead)

	ok, err = d.RewaitFixWatchmanItem(id, *it.LeaseUntil, later.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	got, err := d.WatchmanItemByRef("round", 1, "merge")
	require.NoError(t, err)
	assert.Equal(t, "waiting_fix", got.State)
	assert.Equal(t, 1, got.FixRequests, "a re-wait is no new request")
	assert.Equal(t, "conflict", got.FixReason)
	assert.Zero(t, got.Attempts, "the attempt is not spent")
	require.NotNil(t, got.FixRequestedAt)
	assert.True(t, got.FixRequestedAt.Equal(now), "the wait's start does not move")

	ok, err = d.RewaitFixWatchmanItem(id, *it.LeaseUntil, later)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease writes nothing")
}

// A merge item outlives its session: the session's arming row stays while
// the item is open, and the lease takes it through that row.
func TestWatchmanMerge_ArmedAfterSessionFinished(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, finished_at) VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', '2026-12-01T09:00:00Z')`, wb)
	require.NoError(t, err)
	sess, _ := res.LastInsertId()
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: sess, ArmedAt: time.Now(), ArmedBy: "cli"}))
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	id := queueMergeItem(t, d, WatchmanItem{WorkbenchID: wb, SessionID: sess, RefKind: "round", RefID: 1, CreatedAt: now})

	_, err = d.PruneWatchmanArming()
	require.NoError(t, err)
	armed, err := d.WatchmanItemArmed(sess, 0)
	require.NoError(t, err)
	assert.True(t, armed, "the open merge item keeps the session's arming")

	it, err := d.LeaseArmedWatchmanItem(now, 10*time.Minute, nil)
	require.NoError(t, err)
	require.NotNil(t, it)
	assert.Equal(t, id, it.ID)

	// Finished: the row goes with the next prune.
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged', lease_until = NULL WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = d.PruneWatchmanArming()
	require.NoError(t, err)
	armed, err = d.WatchmanItemArmed(sess, 0)
	require.NoError(t, err)
	assert.False(t, armed)
}

func TestWatchmanDoneLeavesInColumn(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "root")
	a := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "a")
	b := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "b")
	c := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "c")

	got, err := d.WatchmanDoneLeavesInColumn(root, "Complete")
	require.NoError(t, err)
	assert.Empty(t, got, "no Complete column on the board")

	cols := replaceColumns(t, d, wb,
		BoardColumn{Status: "todo", Title: "Backlog"},
		BoardColumn{Status: "done", Title: "Complete"},
		BoardColumn{Status: "done", Title: "Done"})
	complete, done := columnID(t, cols, "Complete"), columnID(t, cols, "Done")
	for id, col := range map[int64]int64{a: complete, b: done} {
		_, err := d.Exec(`UPDATE targets SET status = 'done', board_column_id = ? WHERE id = ?`, col, id)
		require.NoError(t, err)
	}
	setTargetStatusRaw(t, d, c, "in_progress")

	got, err = d.WatchmanDoneLeavesInColumn(root, "Complete")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, int(a), got[0].ID)
}
