package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// leftBranch is session 11, covered through session 10 only, finished with an
// approved branch that waits for 10.
func leftBranch(t *testing.T) (d *DB, review, merge WatchmanItem) {
	t.Helper()
	d = openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 10, 1, "claude", nil, false)
	subSession(t, d, 11, 1, 10, nil)
	armRow(t, d, "session", 10, subT0)
	setSub(t, d, 11, `finished_at = '2026-12-01T12:10:00Z'`)
	mark := HelperMergeWaits(10, "feature/export")
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, error, created_at)
		VALUES (1, 11, 'review_code', 'session', 11, 'done', 'approved', ?, '2026-12-01T12:05:00Z')`, mark)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return d, WatchmanItem{ID: id, WorkbenchID: 1, SessionID: 11, Error: mark},
		WatchmanItem{WorkbenchID: 1, SessionID: 11, RefKind: "round", RefID: 7, ApprovedHead: "abc", Question: "feature/export"}
}

func leftState(t *testing.T, d *DB, review int64) (mark string, parked int) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT error FROM watchman_items WHERE id = ?`, review).Scan(&mark))
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge' AND state = 'done' AND outcome = 'parked'
		AND park_reason = 'nobody takes it'`).Scan(&parked))
	return mark, parked
}

// A finished sub-session whose approved branch nobody took keeps its finished
// parent's row, so the card can still be written; then the row goes.
func TestPruneWatchmanArming_KeepsTheParentOfAnApprovedBranch(t *testing.T) {
	d, review, merge := leftBranch(t)
	setSub(t, d, 10, `finished_at = '2026-12-01T12:20:00Z'`)
	require.Zero(t, pruned(t, d))

	ok, err := d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, 1, pruned(t, d))
}

func TestParkLeftBranch_OnceAndOnlyWhileCovered(t *testing.T) {
	d, review, merge := leftBranch(t)
	ok, err := d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
	require.NoError(t, err)
	require.True(t, ok)
	mark, parked := leftState(t, d, review.ID)
	require.Equal(t, "the merge was left by session #10 on branch feature/export", mark)
	require.Equal(t, 1, parked)
	it, err := d.LeaseArmedWatchmanItem(subT0.Add(time.Hour), time.Minute, nil)
	require.NoError(t, err)
	require.Nil(t, it, "the card is never leased")

	ok, err = d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
	require.NoError(t, err)
	require.False(t, ok, "a second pass writes nothing")
	_, parked = leftState(t, d, review.ID)
	require.Equal(t, 1, parked)

	d, review, merge = leftBranch(t)
	_, err = d.DeleteWatchmanArming("session", 10)
	require.NoError(t, err)
	ok, err = d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
	require.NoError(t, err)
	require.False(t, ok, "taken back meanwhile")
	mark, parked = leftState(t, d, review.ID)
	require.Equal(t, review.Error, mark)
	require.Zero(t, parked)
}

// The owner handed the sub-session over by itself between the pass's read and
// its write: his hand-over wins, and the branch is Watchman's to merge.
func TestParkLeftBranch_LosesToTheOwnersHandOver(t *testing.T) {
	for name, arm := range map[string]func(d *DB){
		"its own row": func(d *DB) { armRow(t, d, "session", 11, subT0) },
		"its target": func(d *DB) {
			wmTarget(t, d, 3, nil)
			setSub(t, d, 11, `target_id = 3`)
			armRow(t, d, "target", 3, subT0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, review, merge := leftBranch(t)
			arm(d)
			ok, err := d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
			require.NoError(t, err)
			require.False(t, ok)
			mark, parked := leftState(t, d, review.ID)
			require.Equal(t, review.Error, mark, "the merge is still owed")
			require.Zero(t, parked)
			merge.TargetID = 0
			queued, err := d.QueueLeftHelperMerge(review, merge)
			require.NoError(t, err)
			require.True(t, queued)
		})
	}
}

// Covered through its parent only, whatever target the review was queued
// under: its merge is never queued.
func TestQueueLeftHelperMerge_NotThroughTheParent(t *testing.T) {
	d, review, merge := leftBranch(t)
	wmTarget(t, d, 3, nil)
	armRow(t, d, "target", 3, subT0)
	merge.TargetID = 3
	queued, err := d.QueueLeftHelperMerge(review, merge)
	require.NoError(t, err)
	require.False(t, queued)
	mark, _ := leftState(t, d, review.ID)
	require.Equal(t, review.Error, mark)
}

// The parent took the branch between the pass's read and its write: the mark
// is gone, and no card says otherwise.
func TestParkLeftBranch_LosesToTheParentsMerge(t *testing.T) {
	d, review, merge := leftBranch(t)
	_, err := d.SetWatchmanItemError(review.ID, review.Error, "")
	require.NoError(t, err)
	ok, err := d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
	require.NoError(t, err)
	require.False(t, ok)
	mark, parked := leftState(t, d, review.ID)
	require.Empty(t, mark)
	require.Zero(t, parked)
}

// The merge item cannot be written: the mark stays, and the next pass tries
// again.
func TestParkLeftBranch_FailureHalfWayKeepsTheMark(t *testing.T) {
	d, review, merge := leftBranch(t)
	_, err := d.Exec(`CREATE TRIGGER wm_fail BEFORE INSERT ON watchman_items BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
	require.NoError(t, err)
	ok, err := d.ParkLeftBranch(review, merge, "nobody takes it", subT0)
	require.Error(t, err)
	require.False(t, ok)
	mark, _ := leftState(t, d, review.ID)
	require.Equal(t, review.Error, mark)
}

func TestLiveSessionOrReplacement(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 3, nil)
	wmSession(t, d, 10, 1, "claude", nil, false)
	armRow(t, d, "session", 10, subT0)
	// Its sub-session keeps the link on the old row.
	wmSession(t, d, 20, 1, "claude", nil, false)
	setSub(t, d, 20, `parent_session_id = 10`)
	live := func(id int64) int64 {
		t.Helper()
		got, err := LiveSessionOrReplacement(context.Background(), d, id)
		require.NoError(t, err)
		return got
	}
	require.EqualValues(t, 10, live(10))
	checkinRestart(t, d, 10, 11)
	require.EqualValues(t, 11, live(10), "a check-in's restart")
	stallRestart(t, d, 11, 12, false)
	require.EqualValues(t, 12, live(10), "then a stall's")
	setSub(t, d, 12, `finished_at = '2026-12-01T13:00:00Z'`)
	require.Zero(t, live(10))
	require.Zero(t, live(99))
}

func TestBranchLeftToParent(t *testing.T) {
	d, review, _ := leftBranch(t)
	branch := func() string {
		t.Helper()
		got, err := d.BranchLeftToParent(context.Background(), 11)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, "feature/export", branch())
	armRow(t, d, "session", 11, subT0)
	require.Empty(t, branch(), "in its own right Watchman merges it")
	_, err := d.DeleteWatchmanArming("session", 11)
	require.NoError(t, err)
	_, err = d.SetWatchmanItemError(review.ID, review.Error, "")
	require.NoError(t, err)
	require.Empty(t, branch(), "the parent has it")
}
