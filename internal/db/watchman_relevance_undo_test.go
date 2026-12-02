package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closedRelevanceLeaf seeds a leaf at prior, closes it to closedAs as the
// system the way the relevance pass does (CloseTargetIfTx plus its verdict
// row naming the close's history row), and adds the journal item.
func closedRelevanceLeaf(t *testing.T, d *DB, wb int64, parent sql.NullInt64, prior, closedAs string) (item, leaf int64) {
	t.Helper()
	leaf = SeedTestWorkbenchTarget(t, d, wb, parent, "leaf")
	if prior != "todo" {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return updateTargetStatusOn(tx, int(leaf), prior, ActorAgent) }))
	}
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		ok, err := CloseTargetIfTx(tx, leaf, prior, 0, closedAs, "")
		require.True(t, ok)
		return err
	}))
	require.NoError(t, d.PutWatchmanRelevance(WatchmanRelevance{TargetID: leaf, MainHead: "abc", Verdict: "done_already",
		ClosedStatus: closedAs, ClosedHistoryID: lastHistoryID(t, d, leaf), CheckedAt: time.Date(2026, 11, 17, 2, 0, 0, 0, time.UTC)}))
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at)
		VALUES (?, ?, 'relevance', 'target', ?, 'done', 'answered', 'Task closed', 'done', '2026-11-17T02:14:00Z')`, wb, leaf, leaf)
	require.NoError(t, err)
	item, err = res.LastInsertId()
	require.NoError(t, err)
	return item, leaf
}

func undoRelevance(t *testing.T, d *DB, item int64, now time.Time) bool {
	t.Helper()
	var applied bool
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		applied, _, err = UndoWatchmanRelevanceTx(tx, item, now)
		return err
	}))
	return applied
}

// Undo on a relevance close reopens the leaf at the status it held before the
// close, as the owner, keeps it open and marks the item — once.
func TestUndoWatchmanRelevance_ReopensAsOwner(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	item, leaf := closedRelevanceLeaf(t, d, wb, sql.NullInt64{}, "in_progress", "done")
	now := time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)

	require.True(t, undoRelevance(t, d, item, now))
	assert.Equal(t, "in_progress", targetStatus(t, d, leaf))
	var actor string
	require.NoError(t, d.QueryRow(`SELECT actor FROM target_status_history WHERE target_id = ? ORDER BY id DESC LIMIT 1`, leaf).Scan(&actor))
	assert.Equal(t, "owner", actor)
	r, err := d.WatchmanRelevanceFor(leaf)
	require.NoError(t, err)
	assert.True(t, r.OwnerKept)
	var doneAt string
	require.NoError(t, d.QueryRow(`SELECT owner_done_at FROM watchman_items WHERE id = ?`, item).Scan(&doneAt))
	assert.Equal(t, "2026-11-17T08:00:00Z", doneAt)

	assert.False(t, undoRelevance(t, d, item, now.Add(time.Hour)), "once only")
	assert.False(t, undoRelevance(t, d, item+99, now), "an unknown item")
}

// An agent finished the task after Watchman closed it: Undo changes nothing.
func TestUndoWatchmanRelevance_NoOpWhenAgentMovedTheLeaf(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	item, leaf := closedRelevanceLeaf(t, d, wb, sql.NullInt64{}, "todo", "dismissed")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return updateTargetStatusOn(tx, int(leaf), "done", ActorAgent) }))

	assert.False(t, undoRelevance(t, d, item, time.Now()))
	assert.Equal(t, "done", targetStatus(t, d, leaf))
	r, err := d.WatchmanRelevanceFor(leaf)
	require.NoError(t, err)
	assert.False(t, r.OwnerKept)
	var doneAt sql.NullString
	require.NoError(t, d.QueryRow(`SELECT owner_done_at FROM watchman_items WHERE id = ?`, item).Scan(&doneAt))
	assert.False(t, doneAt.Valid)
}

// A later system transition back to the closed status (a sync, a rollup) is
// not Watchman's close: no Undo.
func TestUndoWatchmanRelevance_NoOpAfterALaterSystemTransition(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	item, leaf := closedRelevanceLeaf(t, d, wb, sql.NullInt64{}, "in_progress", "done")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		if err := updateTargetStatusOn(tx, int(leaf), "todo", ActorSystem); err != nil {
			return err
		}
		return updateTargetStatusOn(tx, int(leaf), "done", ActorSystem)
	}))

	assert.False(t, undoRelevance(t, d, item, time.Now()))
	assert.Equal(t, "done", targetStatus(t, d, leaf))
}

// Reopening a done leaf takes its progress and its parent's back, and
// touches updated_at.
func TestUndoWatchmanRelevance_RecomputesProgress(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	parent := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "parent")
	item, leaf := closedRelevanceLeaf(t, d, wb, sql.NullInt64{Int64: parent, Valid: true}, "todo", "done")
	_, err := d.Exec(`UPDATE targets SET progress = 1.0, updated_at = '2020-01-01T00:00:00Z' WHERE id IN (?, ?)`, leaf, parent)
	require.NoError(t, err)

	require.True(t, undoRelevance(t, d, item, time.Now()))
	var leafProgress, parentProgress float64
	var updated string
	require.NoError(t, d.QueryRow(`SELECT progress, updated_at FROM targets WHERE id = ?`, leaf).Scan(&leafProgress, &updated))
	require.NoError(t, d.QueryRow(`SELECT progress FROM targets WHERE id = ?`, parent).Scan(&parentProgress))
	assert.InDelta(t, 0.0, leafProgress, 1e-9)
	assert.InDelta(t, 0.0, parentProgress, 1e-9)
	assert.NotEqual(t, "2020-01-01T00:00:00Z", updated)
	assert.Equal(t, "todo", targetStatus(t, d, leaf))
}
