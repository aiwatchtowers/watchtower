package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setTargetStatusRaw(t *testing.T, d *DB, id int64, status string) {
	t.Helper()
	_, err := d.Exec(`UPDATE targets SET status = ? WHERE id = ?`, status, id)
	require.NoError(t, err)
}

func lastHistoryID(t *testing.T, d *DB, target int64) int64 {
	t.Helper()
	var id int64
	require.NoError(t, d.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM target_status_history WHERE target_id = ?`, target).Scan(&id))
	return id
}

func TestQueueWatchmanMerge_NotBlockedByReviewCode(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	_, inserted, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, Kind: "review_code", RefKind: "round", RefID: 7})
	require.NoError(t, err)
	require.True(t, inserted)

	var id1, id2 int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id1, inserted, err = QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 7, ApprovedHead: "abc"})
		return err
	}))
	assert.True(t, inserted, "a review_code row on the same ref does not block the merge item")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id2, inserted, err = QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 7})
		return err
	}))
	assert.False(t, inserted)
	assert.Equal(t, id1, id2)

	var kind, head string
	require.NoError(t, d.QueryRow(`SELECT kind, approved_head FROM watchman_items WHERE id = ?`, id1).Scan(&kind, &head))
	assert.Equal(t, "merge", kind)
	assert.Equal(t, "abc", head)
}

func TestWaitFix_CountsRequests(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 1})
		return err
	}))
	lease := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	nb := lease.Add(6 * time.Hour)
	for i := 1; i <= 2; i++ {
		_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ? WHERE id = ?`, wmTime(lease), id)
		require.NoError(t, err)
		ok, err := d.WaitFixWatchmanItem(id, lease, nb, "conflict", "head"+string(rune('0'+i)), lease.Add(time.Duration(i)*time.Minute), none, lease)
		require.NoError(t, err)
		require.True(t, ok)
		var state, reason, head string
		var reqs, attempts int
		require.NoError(t, d.QueryRow(`SELECT state, fix_reason, fix_head, fix_requests, attempts FROM watchman_items WHERE id = ?`, id).
			Scan(&state, &reason, &head, &reqs, &attempts))
		assert.Equal(t, "waiting_fix", state)
		assert.Equal(t, "conflict", reason)
		assert.Equal(t, "head"+string(rune('0'+i)), head)
		assert.Equal(t, i, reqs)
		assert.Zero(t, attempts, "the attempt is not spent")
	}
	var at string
	require.NoError(t, d.QueryRow(`SELECT fix_requested_at FROM watchman_items WHERE id = ?`, id).Scan(&at))
	assert.Equal(t, wmTime(lease.Add(2*time.Minute)), at, "every request restamps it")

	// A defer moves not_before but never fix_requested_at.
	_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding', lease_until = ? WHERE id = ?`, wmTime(lease), id)
	require.NoError(t, err)
	moved, err := d.DeferWatchmanItem(id, lease, lease.Add(48*time.Hour), 0, false, false, none, lease)
	require.NoError(t, err)
	require.True(t, moved)
	var at2 string
	require.NoError(t, d.QueryRow(`SELECT fix_requested_at FROM watchman_items WHERE id = ?`, id).Scan(&at2))
	assert.Equal(t, at, at2)
	ok, err := d.WaitFixWatchmanItem(id, lease, nb, "x", "y", lease, none, lease)
	require.NoError(t, err)
	assert.False(t, ok, "a waiting item has no lease")
}

func TestCloseTargetIf_CAS(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	replaceColumns(t, d, wb,
		BoardColumn{Status: "todo", Title: "Backlog"},
		BoardColumn{Status: "in_progress", Title: "Code"},
		BoardColumn{Status: "done", Title: "Complete"})
	tid := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
	setTargetStatusRaw(t, d, tid, "in_progress")
	hist := lastHistoryID(t, d, tid)

	closeIf := func(want string, wantHist int64, newStatus, column string) bool {
		var ok bool
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			var err error
			ok, err = CloseTargetIfTx(tx, tid, want, wantHist, newStatus, column)
			return err
		}))
		return ok
	}
	status := func() string {
		var s string
		require.NoError(t, d.QueryRow(`SELECT status FROM targets WHERE id = ?`, tid).Scan(&s))
		return s
	}

	assert.False(t, closeIf("todo", 0, "done", ""), "status moved")
	assert.False(t, closeIf("in_progress", hist-1, "done", ""), "history id moved")
	assert.Equal(t, "in_progress", status(), "the row is untouched")

	require.True(t, closeIf("in_progress", hist, "done", "Complete"))
	assert.Equal(t, "done", status())
	var col string
	require.NoError(t, d.QueryRow(`SELECT c.title FROM targets t JOIN workbench_board_columns c ON c.id = t.board_column_id WHERE t.id = ?`, tid).Scan(&col))
	assert.Equal(t, "Complete", col)
	var actor string
	require.NoError(t, d.QueryRow(`SELECT actor FROM target_status_history WHERE id = ?`, lastHistoryID(t, d, tid)).Scan(&actor))
	assert.Equal(t, ActorSystem, actor)

	// A history id of 0 skips the history check; no column writes the status only.
	t2 := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "second")
	setTargetStatusRaw(t, d, t2, "in_progress")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		ok, err := CloseTargetIfTx(tx, t2, "in_progress", 0, "done", "")
		if err != nil {
			return err
		}
		require.True(t, ok)
		return nil
	}))
	require.NoError(t, d.QueryRow(`SELECT actor FROM target_status_history WHERE id = ?`, lastHistoryID(t, d, t2)).Scan(&actor))
	assert.Equal(t, ActorSystem, actor)

	t3 := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "third")
	err := d.WithTx(func(tx *sql.Tx) error {
		_, err := CloseTargetIfTx(tx, t3, "todo", 0, "done", "No such column")
		return err
	})
	assert.Error(t, err)
}

func TestWatchmanSessionLeaves(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "umbrella")
	leafA := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "a")
	leafB := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "b")
	leafC := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "c")
	for _, l := range []int64{leafA, leafB} {
		setTargetStatusRaw(t, d, l, "in_progress")
		_, err := d.Exec(`UPDATE targets SET branch = 'wt/x' WHERE id = ?`, l)
		require.NoError(t, err)
	}
	setTargetStatusRaw(t, d, leafC, "in_progress")
	_, err := d.Exec(`UPDATE targets SET branch = 'wt/other' WHERE id = ?`, leafC)
	require.NoError(t, err)

	sess := newTestSession(t, d, wb)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ?, worktree_branch = 'wt/x' WHERE id = ?`, root, sess)
	require.NoError(t, err)

	got, err := d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	var ids []int64
	for _, l := range got {
		ids = append(ids, int64(l.ID))
	}
	assert.Equal(t, []int64{leafA, leafB}, ids, "the in-flight leaves on the session's branch")

	// The branch is the caller's, not the row's: a NULL worktree_branch finds the same leaves.
	_, err = d.Exec(`UPDATE terminal_sessions SET worktree_branch = NULL WHERE id = ?`, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 2)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "")
	require.NoError(t, err)
	assert.Empty(t, got, "no branch, no leaves")

	// Same branch name in another folder of the workbench: not this session's.
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other-repo', 1, 'owner', 'other-repo')`, wb)
	require.NoError(t, err)
	other, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, other, leafB)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, leafA, got[0].ID, "leaf B lives in another folder")
	_, err = d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, other, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, leafB, got[0].ID, "a session started for that folder finds it")

	// NULL is the home folder on both sides.
	home, err := d.HomeFolderID(context.Background(), wb)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET workbench_folder_id = NULL WHERE id = ?`, leafB)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, home, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 2, "a session with the real home id finds leaves with no folder")
	_, err = d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = NULL WHERE id = ?`, sess)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, home, leafB)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 2, "a session with no folder finds leaves with the explicit home id")
	_, err = d.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, other, leafB)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 1, "another repo stays excluded")

	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, leafC, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, leafC, got[0].ID, "a leaf bound to the session is its leaf")

	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(context.Background(), sess, "wt/x")
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestLeafStartCursor_Persists(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	c, err := d.WatchmanLeafStartCursor(wb)
	require.NoError(t, err)
	assert.Zero(t, c, "a missing row reads 0")
	require.NoError(t, d.SetWatchmanLeafStartCursor(wb, 41))
	require.NoError(t, d.SetWatchmanLeafStartCursor(wb, 42))
	c, err = d.WatchmanLeafStartCursor(wb)
	require.NoError(t, err)
	assert.EqualValues(t, 42, c)

	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "umbrella")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "leaf")
	other := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "unarmed leaf")
	_, err = d.ArmWatchman(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(t, err)
	setTargetStatusRaw(t, d, leaf, "in_progress")
	setTargetStatusRaw(t, d, other, "in_progress")
	setTargetStatusRaw(t, d, root, "in_progress")
	starts, err := d.WatchmanLeafStarts(0)
	require.NoError(t, err)
	require.Len(t, starts, 1, "only the leaf under the armed target")
	assert.Equal(t, LeafStart{HistoryID: lastHistoryID(t, d, leaf), LeafID: leaf, ArmedTargetID: root, WorkbenchID: wb}, starts[0])
	starts, err = d.WatchmanLeafStarts(starts[0].HistoryID)
	require.NoError(t, err)
	assert.Empty(t, starts)
	maxID, err := d.MaxTargetStatusHistoryID()
	require.NoError(t, err)
	var want int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM target_status_history`).Scan(&want))
	assert.Equal(t, want, maxID)
}

func TestWatchmanOpenLeaves_SkipsBlockedAskedAndParents(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "umbrella")
	mid := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "mid")
	low := SeedTestWorkbenchTarget(t, d, wb, nullID(mid), "low-prio leaf")
	high := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "high-prio leaf")
	blocked := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "blocked")
	asked := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "asked")
	started := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "started")
	outside := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "outside")
	_, err := d.Exec(`UPDATE targets SET priority = 'low' WHERE id = ?`, low)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET priority = 'high' WHERE id = ?`, high)
	require.NoError(t, err)
	setTargetStatusRaw(t, d, blocked, "blocked")
	setTargetStatusRaw(t, d, started, "in_progress")
	_, err = d.Exec(`INSERT INTO owner_asks (project_id, target_id, kind, title) VALUES (?, ?, 'question', 'q?')`, wb, asked)
	require.NoError(t, err)
	_ = outside

	got, err := d.WatchmanOpenLeaves(root)
	require.NoError(t, err)
	var ids []int64
	for _, l := range got {
		ids = append(ids, int64(l.ID))
	}
	assert.Equal(t, []int64{high, low}, ids, "todo leaves only, high priority first; parents, blocked, asked and started are skipped")
}

func TestCountWatchmanStarts_Window(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tid := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	var ids []int64
	for _, c := range []struct {
		cause string
		ago   time.Duration
	}{{"drive", 30 * time.Hour}, {"fix", 3 * time.Hour}, {"restart", time.Hour}} {
		res, err := d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at) VALUES (?, ?, ?)`, tid, c.cause, wmTime(now.Add(-c.ago)))
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		ids = append(ids, id)
	}
	n, err := d.CountWatchmanStarts(tid, since)
	require.NoError(t, err)
	assert.Equal(t, 2, n, "the start 30 h ago is outside the day")
	other := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "other")
	n, err = d.CountWatchmanStarts(other, since)
	require.NoError(t, err)
	assert.Zero(t, n)

	require.NoError(t, d.MarkWatchmanStartMade(context.Background(), ids[2], 77, ""))
	var ok int
	var sess int64
	require.NoError(t, d.QueryRow(`SELECT ok, session_id FROM watchman_starts WHERE id = ?`, ids[2]).Scan(&ok, &sess))
	assert.Equal(t, 1, ok)
	assert.EqualValues(t, 77, sess)
}

func TestClaimWatchmanStart_CapAndZeroTime(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tid := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, ok, err := d.ClaimWatchmanStart(ctx, WatchmanStart{TargetID: tid, Cause: "drive", StartedAt: now}, 2, since)
		require.NoError(t, err)
		require.True(t, ok)
	}
	id, ok, err := d.ClaimWatchmanStart(ctx, WatchmanStart{TargetID: tid, Cause: "fix", StartedAt: now}, 2, since)
	require.NoError(t, err)
	assert.False(t, ok, "the cap is reached")
	assert.Zero(t, id)
	n, err := d.CountWatchmanStarts(tid, since)
	require.NoError(t, err)
	assert.Equal(t, 2, n, "no row was inserted")

	_, ok, err = d.ClaimWatchmanStart(ctx, WatchmanStart{TargetID: tid, Cause: "fix"}, 10, since)
	require.Error(t, err, "a zero StartedAt would dodge the window")
	assert.False(t, ok)
	_, ok, err = d.ClaimWatchmanStart(ctx, WatchmanStart{TargetID: tid, Cause: "fix", StartedAt: since.Add(-time.Second)}, 10, since)
	require.Error(t, err, "a start before the window is never counted")
	assert.False(t, ok)
}

func TestWatchmanRelevance_RoundTrip(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tid := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
	r, err := d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	assert.Nil(t, r)

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	require.NoError(t, d.PutWatchmanRelevance(WatchmanRelevance{TargetID: tid, MainHead: "h1", Verdict: "done_already",
		Reason: "landed", Commits: "abc123", ClosedStatus: "done", ClosedHistoryID: 7, CheckedAt: at}))
	r, err = d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.Equal(t, "done_already", r.Verdict)
	assert.Equal(t, "done", r.ClosedStatus)
	assert.Equal(t, int64(7), r.ClosedHistoryID)
	assert.True(t, r.CheckedAt.Equal(at))
	assert.False(t, r.OwnerKept)

	// owner_kept is never written by a verdict, not even on the first insert.
	t2 := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "second")
	require.NoError(t, d.PutWatchmanRelevance(WatchmanRelevance{TargetID: t2, MainHead: "h", Verdict: "obsolete", OwnerKept: true, CheckedAt: at}))
	r2, err := d.WatchmanRelevanceFor(t2)
	require.NoError(t, err)
	assert.False(t, r2.OwnerKept)

	kept, err := d.SetWatchmanRelevanceOwnerKept(tid)
	require.NoError(t, err)
	require.True(t, kept)
	require.NoError(t, d.PutWatchmanRelevance(WatchmanRelevance{TargetID: tid, MainHead: "h2", Verdict: "current", CheckedAt: at}))
	r, err = d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	assert.True(t, r.OwnerKept, "a later verdict never clears the owner's keep")
	assert.Equal(t, "h2", r.MainHead)
}

func TestWatchmanRelevance_VerdictAndCloseInOneTx(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tid := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	verdict := WatchmanRelevance{TargetID: tid, MainHead: "h1", Verdict: "done_already", ClosedStatus: "done", CheckedAt: at}
	status := func() string {
		var st string
		require.NoError(t, d.QueryRow(`SELECT status FROM targets WHERE id = ?`, tid).Scan(&st))
		return st
	}

	errBoom := errors.New("boom")
	err := d.WithTx(func(tx *sql.Tx) error {
		if err := PutWatchmanRelevanceTx(tx, verdict); err != nil {
			return err
		}
		ok, err := CloseTargetIfTx(tx, tid, "todo", 0, "done", "")
		require.NoError(t, err)
		require.True(t, ok)
		return errBoom
	})
	require.ErrorIs(t, err, errBoom)
	r, err := d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	assert.Nil(t, r, "the rollback leaves no verdict")
	assert.Equal(t, "todo", status(), "and no close")

	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		if err := PutWatchmanRelevanceTx(tx, verdict); err != nil {
			return err
		}
		_, err := CloseTargetIfTx(tx, tid, "todo", 0, "done", "")
		return err
	}))
	r, err = d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.Equal(t, "done", status())
}

// Nested armed targets: the leaf start names the one armed first, the choice
// WatchmanSessionsUnderArmedTargets makes.
func TestWatchmanLeafStarts_NestedArmedPicksFirstArmed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	outer := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "outer")
	inner := SeedTestWorkbenchTarget(t, d, wb, nullID(outer), "inner")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(inner), "leaf")
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	// The inner target (the higher id) was armed first.
	_, err := d.ArmWatchman(WatchmanArming{Scope: "target", RefID: inner, ArmedAt: t0, ArmedBy: "cli"})
	require.NoError(t, err)
	_, err = d.ArmWatchman(WatchmanArming{Scope: "target", RefID: outer, ArmedAt: t0.Add(time.Hour), ArmedBy: "cli"})
	require.NoError(t, err)
	setTargetStatusRaw(t, d, leaf, "in_progress")
	sess := newTestSession(t, d, wb)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, leaf, sess)
	require.NoError(t, err)

	starts, err := d.WatchmanLeafStarts(0)
	require.NoError(t, err)
	var mine []LeafStart
	for _, st := range starts {
		if st.LeafID == leaf {
			mine = append(mine, st)
		}
	}
	require.Len(t, mine, 1, "one start per history row")
	under, err := d.WatchmanSessionsUnderArmedTargets()
	require.NoError(t, err)
	assert.Equal(t, under[sess], mine[0].ArmedTargetID)
	assert.Equal(t, inner, mine[0].ArmedTargetID)
}

// A parent whose children are all dismissed is a leaf, as in the progress
// recompute.
func TestWatchmanLeaves_DismissedChildrenDoNotCount(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "umbrella")
	parent := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "parent")
	child := SeedTestWorkbenchTarget(t, d, wb, nullID(parent), "child")
	live := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "live")
	got, err := d.WatchmanOpenLeaves(root)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.EqualValues(t, child, got[0].ID)

	setTargetStatusRaw(t, d, child, "dismissed")
	setTargetStatusRaw(t, d, parent, "todo") // the rollup moved it; the owner put it back
	got, err = d.WatchmanOpenLeaves(root)
	require.NoError(t, err)
	var ids []int64
	for _, l := range got {
		ids = append(ids, int64(l.ID))
	}
	assert.Equal(t, []int64{parent, live}, ids, "the parent of only dismissed children is a leaf")
}

func TestMigration00215_00216_KeepRows(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	_, err = raw.Exec(`PRAGMA foreign_keys = ON`)
	require.NoError(t, err)
	require.NoError(t, gooseUpTo(raw, "migrations", 214))
	_, err = raw.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, kind, ref_kind, ref_id, state, outcome, question, created_at, moves)
		VALUES (40, 1, 'ask', 'ask', 1, 'done', 'answered', 'q', '2026-11-20T09:00:00Z', 3)`)
	require.NoError(t, err)
	_, err = raw.Exec(`DELETE FROM watchman_items WHERE id = 40`) // the high-water mark stays 40
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, kind, ref_kind, ref_id, state, outcome, question, created_at, moves)
		VALUES (7, 1, 'ask', 'ask', 2, 'done', 'answered', 'keep me', '2026-11-20T09:00:00Z', 3)`)
	require.NoError(t, err)
	require.NoError(t, gooseUpTo(raw, "migrations", 216))

	var q string
	var moves int
	require.NoError(t, raw.QueryRow(`SELECT question, moves FROM watchman_items WHERE id = 7`).Scan(&q, &moves))
	assert.Equal(t, "keep me", q)
	assert.Equal(t, 3, moves)
	var seq int64
	require.NoError(t, raw.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'watchman_items'`).Scan(&seq))
	assert.EqualValues(t, 40, seq)
	var head string
	var reqs int
	require.NoError(t, raw.QueryRow(`SELECT approved_head, fix_requests FROM watchman_items WHERE id = 7`).Scan(&head, &reqs))
	var restarted int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('watchman_stalls') WHERE name = 'restarted_from'`).Scan(&restarted))
	assert.Equal(t, 1, restarted)

	// New-kind rows go on the way down; the old row stays.
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, kind, ref_kind, ref_id, state, question, created_at)
		VALUES (8, 1, 'merge', 'target', 5, 'waiting_fix', 'm', '2026-11-20T09:00:00Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, kind, ref_kind, ref_id, state, outcome, question, created_at)
		VALUES (9, 1, 'ask', 'ask', 3, 'done', 'merged', 'odd outcome', '2026-11-20T09:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, gooseDownTo(raw, "migrations", 214))
	var n int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM watchman_items`).Scan(&n))
	assert.Equal(t, 1, n, "the merge and merged-outcome rows are gone")
	require.NoError(t, raw.QueryRow(`SELECT question FROM watchman_items WHERE id = 7`).Scan(&q))
	assert.Equal(t, "keep me", q)
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('watchman_stalls') WHERE name = 'restarted_from'`).Scan(&restarted))
	assert.Zero(t, restarted)
	for _, tbl := range []string{"watchman_relevance", "watchman_starts"} {
		require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, tbl).Scan(&n))
		assert.Zero(t, n, tbl)
	}
	require.NoError(t, raw.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'watchman_items'`).Scan(&seq))
	assert.EqualValues(t, 40, seq, "the mark survives the way down")
}

func TestDeferFixStart_StampsOnceCountsNothing(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 1})
		return err
	}))
	lease := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ? WHERE id = ?`, wmTime(lease), id)
		require.NoError(t, err)
		ok, err := d.DeferFixStartWatchmanItem(id, lease, lease.Add(10*time.Minute), "conflict", lease.Add(time.Duration(i)*time.Hour), none, lease)
		require.NoError(t, err)
		require.True(t, ok)
	}
	var state, at, head string
	var reqs, attempts int
	require.NoError(t, d.QueryRow(`SELECT state, fix_requests, attempts, fix_requested_at, fix_head FROM watchman_items WHERE id = ?`, id).Scan(&state, &reqs, &attempts, &at, &head))
	assert.Equal(t, "queued", state)
	assert.Zero(t, reqs)
	assert.Zero(t, attempts)
	assert.Equal(t, wmTime(lease), at, "the first refusal's time is kept")
	assert.Empty(t, head, "the item stays a fresh request")
	ok, err := d.DeferFixStartWatchmanItem(id, lease, lease, "x", lease, none, lease)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease writes nothing")
}

func TestWatchmanFixStartMade_ConfirmedStartOfTheItemSince(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tid := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	zero := time.Unix(0, 0)
	made, _, err := d.WatchmanFixStartMade(tid, 5, zero)
	require.NoError(t, err)
	assert.False(t, made)
	id, ok, err := d.ClaimWatchmanStart(ctx, WatchmanStart{TargetID: tid, Cause: WatchmanStartFix, ItemID: 5, StartedAt: now}, 10, now.Add(-time.Hour))
	require.NoError(t, err)
	require.True(t, ok)
	made, _, err = d.WatchmanFixStartMade(tid, 5, zero)
	require.NoError(t, err)
	assert.False(t, made, "a claim alone is not a confirmed start")
	require.NoError(t, d.MarkWatchmanStartMade(context.Background(), id, 9, ""))
	made, at, err := d.WatchmanFixStartMade(tid, 5, zero)
	require.NoError(t, err)
	assert.True(t, made)
	assert.True(t, at.Equal(now), "the start's own time, got %v", at)
	made, _, err = d.WatchmanFixStartMade(tid, 5, now.Add(time.Second))
	require.NoError(t, err)
	assert.False(t, made, "a start before the cycle began is an earlier cycle's")
	made, _, err = d.WatchmanFixStartMade(tid, 6, zero)
	require.NoError(t, err)
	assert.False(t, made)
	made, _, err = d.WatchmanFixStartMade(tid+1, 5, zero)
	require.NoError(t, err)
	assert.False(t, made)
}

// armedTree is an armed root R with leaves L1 and L2 under it, plus an
// unrelated target, on one workbench.
type armedTree struct {
	d                    *DB
	wb, r, l1, l2, other int64
	now, since           time.Time
}

func newArmedTree(t *testing.T) *armedTree {
	t.Helper()
	return armedTreeOn(t, openTestDB(t))
}

func armedTreeOn(t *testing.T, d *DB) *armedTree {
	t.Helper()
	wb := newTestWorkbench(t, d)
	a := &armedTree{d: d, wb: wb, now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	a.since = a.now.Add(-24 * time.Hour)
	a.r = SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "root")
	a.l1 = SeedTestWorkbenchTarget(t, d, wb, nullID(a.r), "leaf 1")
	a.l2 = SeedTestWorkbenchTarget(t, d, wb, nullID(a.r), "leaf 2")
	a.other = SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "other")
	a.arm(t, a.r)
	return a
}

func (a *armedTree) arm(t *testing.T, id int64) {
	t.Helper()
	require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: id, ArmedAt: a.now, ArmedBy: "cli"}))
}

// seed writes one start of target made an hour ago: it counts toward the
// day's cap and holds no place of parallel_sessions.
func (a *armedTree) seed(t *testing.T, target int64) {
	t.Helper()
	_, err := a.d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at) VALUES (?, 'restart', ?)`, target, wmTime(a.now.Add(-time.Hour)))
	require.NoError(t, err)
}

func (a *armedTree) claim(t *testing.T, leaf, root int64) (int64, WatchmanClaim) {
	t.Helper()
	id, res, err := a.d.ClaimWatchmanStartArmed(context.Background(),
		WatchmanStart{TargetID: leaf, RootID: root, Cause: WatchmanStartFix, StartedAt: a.now}, 10, a.since)
	require.NoError(t, err)
	return id, res
}

func (a *armedTree) rows(t *testing.T, target int64) int {
	t.Helper()
	var n int
	require.NoError(t, a.d.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE target_id = ?`, target).Scan(&n))
	return n
}

func (a *armedTree) reparent(t *testing.T, id, parent int64) {
	t.Helper()
	_, err := a.d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
}

func TestWatchmanArmedAncestor_Nearest(t *testing.T) {
	a := newArmedTree(t)
	got, err := a.d.WatchmanArmedAncestor(a.l1)
	require.NoError(t, err)
	assert.Equal(t, a.r, got, "a leaf under an armed root resolves to the root")

	a.arm(t, a.l1)
	got, err = a.d.WatchmanArmedAncestor(a.l1)
	require.NoError(t, err)
	assert.Equal(t, a.l1, got, "an armed target is its own armed ancestor")

	c := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.r), "child")
	leaf := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(c), "leaf under child")
	a.arm(t, c)
	got, err = a.d.WatchmanArmedAncestor(leaf)
	require.NoError(t, err)
	assert.Equal(t, c, got, "the nested armed target wins over its armed parent")

	got, err = a.d.WatchmanArmedAncestor(a.other)
	require.NoError(t, err)
	assert.Zero(t, got, "nothing armed")
}

func TestCountWatchmanStartsUnder_CountsSubtree(t *testing.T) {
	a := newArmedTree(t)
	for _, id := range []int64{a.r, a.l1, a.l2, a.other} {
		a.seed(t, id)
	}
	n, err := a.d.CountWatchmanStartsUnder(a.r, a.since)
	require.NoError(t, err)
	assert.Equal(t, 3, n, "the root and both leaves; the unrelated target is not counted")
	n, err = a.d.CountWatchmanStartsUnder(a.l1, a.since)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "a leaf's subtree is itself")
	n, err = a.d.CountWatchmanStartsUnder(a.r, a.now.Add(time.Second))
	require.NoError(t, err)
	assert.Zero(t, n, "outside the window")
}

func TestClaimWatchmanStart_CapAcrossLeaves(t *testing.T) {
	a := newArmedTree(t)
	for i := 0; i < 10; i++ {
		a.seed(t, []int64{a.r, a.l1}[i%2])
	}
	id, res := a.claim(t, a.l2, a.r)
	assert.Equal(t, WatchmanClaimCapped, res, "10 starts split over R and L1 cap L2")
	assert.Zero(t, id)
	assert.Zero(t, a.rows(t, a.l2))
}

func TestClaimWatchmanStart_DisarmedAfterResolve(t *testing.T) {
	a := newArmedTree(t)
	_, err := a.d.DeleteWatchmanArming("target", a.r)
	require.NoError(t, err)
	id, res := a.claim(t, a.l1, a.r)
	assert.Equal(t, WatchmanClaimDisarmed, res)
	assert.Zero(t, id)
	assert.Zero(t, a.rows(t, a.l1))
}

func TestClaimWatchmanStart_ReparentedAfterResolve(t *testing.T) {
	a := newArmedTree(t)
	a.reparent(t, a.l1, a.other) // other is not armed
	id, res := a.claim(t, a.l1, a.r)
	assert.Equal(t, WatchmanClaimDisarmed, res)
	assert.Zero(t, id)
	assert.Zero(t, a.rows(t, a.l1))
	got, err := a.d.WatchmanArmedAncestor(a.l1)
	require.NoError(t, err)
	assert.Zero(t, got, "the next resolve finds no armed ancestor")
}

func TestClaimWatchmanStart_MovedToOtherArmedRoot(t *testing.T) {
	a := newArmedTree(t)
	r2 := SeedTestWorkbenchTarget(t, a.d, a.wb, sql.NullInt64{}, "root 2")
	a.arm(t, r2)
	a.reparent(t, a.l1, r2)
	id, res := a.claim(t, a.l1, a.r)
	assert.Equal(t, WatchmanClaimMoved, res)
	assert.Zero(t, id)
	assert.Zero(t, a.rows(t, a.l1))
	n, err := a.d.CountWatchmanStartsUnder(r2, a.since)
	require.NoError(t, err)
	assert.Zero(t, n, "R2 is not charged for the refused claim")

	for i := 0; i < 10; i++ {
		a.seed(t, a.l2) // R's budget is spent; R2's is not
	}
	id, res = a.claim(t, a.l1, r2)
	assert.Equal(t, WatchmanClaimMade, res, "the next pass resolves R2 and counts under it")
	assert.NotZero(t, id)
	n, err = a.d.CountWatchmanStartsUnder(r2, a.since)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	var target int64
	require.NoError(t, a.d.QueryRow(`SELECT target_id FROM watchman_starts WHERE id = ?`, id).Scan(&target))
	assert.Equal(t, a.l1, target, "the row keeps the leaf")
}

// openItem queues an open merge item on target to stand for a requester.
func (a *armedTree) openItem(t *testing.T, target, ref int64) int64 {
	t.Helper()
	id, inserted, err := a.d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: a.wb, TargetID: target, Kind: "merge", RefKind: "round", RefID: ref})
	require.NoError(t, err)
	require.True(t, inserted)
	return id
}

func (a *armedTree) itemOutcome(t *testing.T, id int64) string {
	t.Helper()
	var outcome sql.NullString
	require.NoError(t, a.d.QueryRow(`SELECT outcome FROM watchman_items WHERE id = ?`, id).Scan(&outcome))
	return outcome.String
}

func (a *armedTree) capCards(t *testing.T) map[int64]int64 {
	t.Helper()
	rows, err := a.d.Query(`SELECT target_id, ref_id FROM watchman_items WHERE kind = 'drive' AND category = ?`, WatchmanCardCap)
	require.NoError(t, err)
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var target, ref int64
		require.NoError(t, rows.Scan(&target, &ref))
		out[target] = ref
	}
	require.NoError(t, rows.Err())
	return out
}

// parkCap parks a cap hit on leaf with root as the start's reads saw it.
func (a *armedTree) parkCap(t *testing.T, leaf, root, item int64) WatchmanCapPark {
	t.Helper()
	res, err := a.d.ParkWatchmanCap(context.Background(), WatchmanStartCard{WorkbenchID: a.wb, TargetID: leaf, RootID: root, ItemID: item,
		ParkReason: "cap"}, 10, a.since, a.now)
	require.NoError(t, err)
	return res
}

// D3: a nested armed C is a root of its own — its starts are not R's; R's
// live check reads its whole subtree, C's sessions included.
func TestCountWatchmanStartsUnder_SkipsArmedDescendant(t *testing.T) {
	a := newArmedTree(t)
	c := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.r), "child")
	cl := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(c), "child's leaf")
	a.arm(t, c)
	for i := 0; i < 10; i++ {
		a.seed(t, cl)
	}
	n, err := a.d.CountWatchmanStartsUnder(a.r, a.since)
	require.NoError(t, err)
	assert.Zero(t, n, "C's starts are not R's")
	n, err = a.d.CountWatchmanStartsUnder(c, a.since)
	require.NoError(t, err)
	assert.Equal(t, 10, n)
	id, res := a.claim(t, a.l1, a.r)
	assert.Equal(t, WatchmanClaimMade, res, "R's leaf still starts")
	assert.NotZero(t, id)

	onC := driveSession(t, a.d, a.wb, cl)
	onR := driveSession(t, a.d, a.wb, a.l2)
	got, err := a.d.WatchmanTargetSessions(a.r)
	require.NoError(t, err)
	assert.Equal(t, []int64{onC, onR}, got, "R's live check sees its whole subtree, C's session included")
	got, err = a.d.WatchmanTargetSessions(c)
	require.NoError(t, err)
	assert.Equal(t, []int64{onC}, got)
}

// Nested C and R both capped the same day: two cards, one each, every
// requester superseded with its own card.
func TestParkWatchmanCap_NestedRootsBothCarded(t *testing.T) {
	a := newArmedTree(t)
	c := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.r), "child")
	cl := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(c), "child's leaf")
	a.arm(t, c)
	for i := 0; i < 10; i++ {
		a.seed(t, a.l1)
	}
	for i := 0; i < 10; i++ {
		a.seed(t, cl) // the newest start overall is C's
	}
	itC, itR := a.openItem(t, cl, 1), a.openItem(t, a.l1, 2)
	assert.Equal(t, WatchmanCapCarded, a.parkCap(t, cl, c, itC))
	assert.Equal(t, WatchmanCapCarded, a.parkCap(t, a.l1, a.r, itR))
	cards := a.capCards(t)
	require.Len(t, cards, 2)
	assert.Contains(t, cards, c)
	assert.Contains(t, cards, a.r)
	assert.NotEqual(t, cards[c], cards[a.r])
	assert.Equal(t, "superseded", a.itemOutcome(t, itC))
	assert.Equal(t, "superseded", a.itemOutcome(t, itR))
}

// A leaf moved between armed targets takes its starts along: the new root's
// card cannot reuse the ref the old root's card holds, so it gets a fresh one.
func TestParkWatchmanCap_RefTakenGetsFreshRef(t *testing.T) {
	a := newArmedTree(t)
	for i := 0; i < 10; i++ {
		a.seed(t, a.l1)
	}
	assert.Equal(t, WatchmanCapCarded, a.parkCap(t, a.l1, a.r, a.openItem(t, a.l1, 1)))
	r2 := SeedTestWorkbenchTarget(t, a.d, a.wb, sql.NullInt64{}, "root 2")
	a.arm(t, r2)
	a.reparent(t, a.l1, r2)
	it := a.openItem(t, a.l1, 2)
	assert.Equal(t, WatchmanCapCarded, a.parkCap(t, a.l1, r2, it))
	cards := a.capCards(t)
	require.Len(t, cards, 2)
	assert.NotEqual(t, cards[a.r], cards[r2])
	assert.Less(t, cards[r2], int64(0))
	assert.Equal(t, "superseded", a.itemOutcome(t, it))
}

// The cap park re-reads the root and its count: a moved target or a count
// below the cap writes nothing and leaves the item open.
func TestParkWatchmanCap_MovedOrUnderCapWritesNothing(t *testing.T) {
	a := newArmedTree(t)
	for i := 0; i < 10; i++ {
		a.seed(t, a.l1)
	}
	r2 := SeedTestWorkbenchTarget(t, a.d, a.wb, sql.NullInt64{}, "root 2")
	a.arm(t, r2)
	a.reparent(t, a.l1, r2)
	it := a.openItem(t, a.l2, 1)
	assert.Equal(t, WatchmanCapMoved, a.parkCap(t, a.l1, a.r, it), "moved under R2 since R was found capped")
	assert.Empty(t, a.capCards(t))
	assert.Empty(t, a.itemOutcome(t, it), "the item stays open")

	assert.Equal(t, WatchmanCapBelowCap, a.parkCap(t, a.l2, a.r, it), "R's own count is 0 now: under the cap")
	assert.Empty(t, a.capCards(t))
	assert.Empty(t, a.itemOutcome(t, it))

	_, err := a.d.DeleteWatchmanArming("target", r2)
	require.NoError(t, err)
	assert.Equal(t, WatchmanCapDisarmed, a.parkCap(t, a.l1, r2, it), "disarmed")
	assert.Empty(t, a.capCards(t))
}

// The armed-ancestor walk has no depth cap and ends on a cycle.
func TestWatchmanArmedAncestor_DeepChainAndCycle(t *testing.T) {
	a := newArmedTree(t)
	leaf := a.l1
	for i := 0; i < 70; i++ {
		leaf = SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(leaf), "deep")
	}
	got, err := a.d.WatchmanArmedAncestor(leaf)
	require.NoError(t, err)
	assert.Equal(t, a.r, got, "a chain deeper than 64 still reaches R")

	x := SeedTestWorkbenchTarget(t, a.d, a.wb, sql.NullInt64{}, "x")
	y := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(x), "y")
	a.reparent(t, x, y)
	got, err = a.d.WatchmanArmedAncestor(y)
	require.NoError(t, err)
	assert.Zero(t, got, "a cycle with nothing armed ends with none")
}

// M2: an ancestry that loops gets no armed target at all, from any start
// node, so it never gets an automatic start.
func TestWatchmanArmedAncestor_CycleIsUnarmed(t *testing.T) {
	a := newArmedTree(t)
	x := SeedTestWorkbenchTarget(t, a.d, a.wb, sql.NullInt64{}, "A")
	y := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(x), "B")
	below := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(y), "under the cycle")
	a.reparent(t, x, y)
	a.arm(t, x)
	a.arm(t, y)
	for _, id := range []int64{x, y, below} {
		got, err := a.d.WatchmanArmedAncestor(id)
		require.NoError(t, err)
		assert.Zero(t, got, "target %d", id)
	}
	_, res := a.claim(t, x, x)
	assert.Equal(t, WatchmanClaimDisarmed, res, "the claim refuses a looping ancestry too")
}

// D3: the claim and the cap park re-read the nearest armed target only — a
// nested armed C hung under another armed parent keeps its own claim and
// its own card.
func TestClaimAndCap_NewArmedParentAboveNearestIsNotMoved(t *testing.T) {
	a := newArmedTree(t)
	c := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.r), "child")
	cl := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(c), "child's leaf")
	a.arm(t, c)
	r3 := SeedTestWorkbenchTarget(t, a.d, a.wb, sql.NullInt64{}, "root 3")
	a.arm(t, r3)
	a.reparent(t, c, r3) // C now hangs under armed R3: its nearest stays C
	for i := 0; i < 9; i++ {
		a.seed(t, cl)
	}
	id, res := a.claim(t, cl, c)
	assert.Equal(t, WatchmanClaimMade, res)
	assert.NotZero(t, id)
	it := a.openItem(t, cl, 1)
	assert.Equal(t, WatchmanCapCarded, a.parkCap(t, cl, c, it))
	assert.Equal(t, []int64{c}, mapKeys(a.capCards(t)))
	assert.Equal(t, "superseded", a.itemOutcome(t, it))
}

func mapKeys(m map[int64]int64) []int64 {
	var out []int64
	for k := range m {
		out = append(out, k)
	}
	return out
}

// The fix request's note (spec 2026-12-02 §6a): written under the lease with
// the state left deciding, counted once, taken back to the previous stamp;
// a stale lease writes nothing either way.
func TestNoteFixRequest_UnderLeaseAndTakenBack(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 1})
		return err
	}))
	lease := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	refused := lease.Add(-time.Hour)
	_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ?, fix_requested_at = ? WHERE id = ?`,
		wmTime(lease), wmTime(refused), id)
	require.NoError(t, err)
	row := func() (state, reason, head string, reqs int, at sql.NullString) {
		require.NoError(t, d.QueryRow(`SELECT state, fix_reason, fix_head, fix_requests, fix_requested_at FROM watchman_items WHERE id = ?`, id).
			Scan(&state, &reason, &head, &reqs, &at))
		return
	}

	ok, err := d.NoteFixRequestWatchmanItem(id, lease.Add(time.Second), "conflict", "h1", lease)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease notes nothing")
	_, _, head, _, _ := row()
	assert.Empty(t, head)

	ok, err = d.NoteFixRequestWatchmanItem(id, lease, "conflict", "h1", lease)
	require.NoError(t, err)
	require.True(t, ok)
	state, reason, head, reqs, at := row()
	assert.Equal(t, "deciding", state, "the state stays deciding")
	assert.Equal(t, "conflict", reason)
	assert.Equal(t, "h1", head)
	assert.Equal(t, 1, reqs)
	assert.Equal(t, wmTime(lease), at.String)
	it, err := d.WatchmanItemByRef("round", 1, "merge")
	require.NoError(t, err)
	assert.Equal(t, "h1", it.FixHead, "a lease reads the note")

	ok, err = d.UnnoteFixRequestWatchmanItem(id, lease.Add(time.Second), &refused)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease takes nothing back")
	ok, err = d.UnnoteFixRequestWatchmanItem(id, lease, &refused)
	require.NoError(t, err)
	require.True(t, ok)
	state, _, head, reqs, at = row()
	assert.Equal(t, "deciding", state)
	assert.Empty(t, head, "a fresh request again")
	assert.Zero(t, reqs)
	assert.Equal(t, wmTime(refused), at.String, "the earlier refusal's stamp is back")

	ok, err = d.NoteFixRequestWatchmanItem(id, lease, "conflict", "h1", lease)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.UnnoteFixRequestWatchmanItem(id, lease, nil)
	require.NoError(t, err)
	require.True(t, ok)
	_, _, _, _, at = row()
	assert.False(t, at.Valid, "no earlier stamp: NULL again")
}

// A merge item carries the folder it was queued for (0 = the home folder);
// a final item is queued only for the folder its caller read, and its
// requeue takes the target's current folder.
func TestWatchmanItem_FolderReadAndRequeued(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tg := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "umbrella")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: tg, ArmedAt: time.Now(), ArmedBy: "cli"}))
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	id, res, err := d.QueueWatchmanFinalMerge(ctx, WatchmanItem{WorkbenchID: wb, TargetID: tg, Question: "feature/x", ApprovedHead: "h1"}, now, nil)
	require.NoError(t, err)
	require.Equal(t, WatchmanFinalQueued, res)
	it, err := d.WatchmanItemByRef("target", tg, "merge")
	require.NoError(t, err)
	assert.Zero(t, it.WorkbenchFolderID)

	res2, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, wb)
	require.NoError(t, err)
	folder, _ := res2.LastInsertId()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return d.SetTargetFolderTx(tx, tg, sql.NullInt64{Int64: folder, Valid: true})
	}))
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE id = ?`, id)
	require.NoError(t, err)
	// The caller read the old folder: the target moved since, nothing queued.
	_, res, err = d.QueueWatchmanFinalMerge(ctx, WatchmanItem{WorkbenchID: wb, TargetID: tg, Question: "feature/x", ApprovedHead: "h1"}, now,
		func(WatchmanItem) bool { return true })
	require.NoError(t, err)
	require.Equal(t, WatchmanFinalKept, res)
	it, err = d.WatchmanItemByRef("target", tg, "merge")
	require.NoError(t, err)
	assert.Equal(t, "done", it.State, "nothing written")
	_, res, err = d.QueueWatchmanFinalMerge(ctx, WatchmanItem{WorkbenchID: wb, TargetID: tg, Question: "feature/x", ApprovedHead: "h1",
		WorkbenchFolderID: folder}, now, func(WatchmanItem) bool { return true })
	require.NoError(t, err)
	require.Equal(t, WatchmanFinalQueued, res)
	it, err = d.WatchmanItemByRef("target", tg, "merge")
	require.NoError(t, err)
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, folder, it.WorkbenchFolderID, "requeued for the target's current folder")
}

// The final item is queued only when its approving round's merge item is the
// target's current folder's (the caller read its merges and its target
// apart): another folder's approval writes nothing.
func TestQueueWatchmanFinalMerge_RoundItemFolderMustMatch(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tg := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "umbrella")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: tg, ArmedAt: time.Now(), ArmedBy: "cli"}))
	ctx := context.Background()
	var round int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		round, _, err = QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 77, Question: "feature/x"})
		return err
	}))
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, wb)
	require.NoError(t, err)
	folder, _ := res.LastInsertId()
	_, err = d.Exec(`UPDATE watchman_items SET workbench_folder_id = ? WHERE id = ?`, folder, round)
	require.NoError(t, err)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	final := WatchmanItem{WorkbenchID: wb, TargetID: tg, Question: "feature/x", ApprovedHead: "h1", RoundID: 77}
	_, got, err := d.QueueWatchmanFinalMerge(ctx, final, now, nil)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalKept, got)
	it, err := d.WatchmanItemByRef("target", tg, "merge")
	require.NoError(t, err)
	assert.Nil(t, it, "nothing written")

	home, err := d.HomeFolderID(ctx, wb)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE watchman_items SET workbench_folder_id = ? WHERE id = ?`, home, round)
	require.NoError(t, err)
	_, got, err = d.QueueWatchmanFinalMerge(ctx, final, now, nil)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalQueued, got, "the home folder by id matches a target with none")
}

// limitClaim is claim for a start spelled out in s (its times filled in).
func (a *armedTree) limitClaim(t *testing.T, d *DB, s WatchmanStart) WatchmanClaim {
	t.Helper()
	if s.Cause == "" {
		s.Cause = WatchmanStartDrive
	}
	if s.RootID == 0 {
		s.RootID = a.r
	}
	if s.StartedAt.IsZero() {
		s.StartedAt = a.now
	}
	_, res, err := d.ClaimWatchmanStartArmed(context.Background(), s, 30, a.since)
	require.NoError(t, err)
	return res
}

func (a *armedTree) parallel(t *testing.T, value string) {
	t.Helper()
	_, err := SetWatchmanProjectSetting(a.d, a.wb, "parallel_sessions", value, a.now)
	require.NoError(t, err)
}

// Two processes at one below the limit: the claims' write transactions decide,
// so exactly one starts.
func TestClaim_TwoProcessesAtTheLimitOneStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acme.db")
	first, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })
	second, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })
	a := armedTreeOn(t, first)
	driveSession(t, first, a.wb, a.l1)
	driveSession(t, first, a.wb, a.l2)

	got := make([]WatchmanClaim, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, d := range []*DB{first, second} {
		wg.Go(func() {
			_, got[i], errs[i] = d.ClaimWatchmanStartArmed(context.Background(),
				WatchmanStart{TargetID: a.r, RootID: a.r, Cause: WatchmanStartFix, StartedAt: a.now}, 30, a.since)
		})
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	assert.ElementsMatch(t, []WatchmanClaim{WatchmanClaimMade, WatchmanClaimAtLimit}, got)
	assert.Equal(t, 1, a.rows(t, a.r), "one row")
}

// A claim whose start is not known yet holds a place for 10 min; one that
// failed, one marked made (its session is counted instead) and an old one
// hold none.
func TestClaim_UnmadeClaimCounts(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1}))
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}))
	assert.Zero(t, a.rows(t, a.l2), "a refused claim writes nothing")
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2, StartedAt: a.now.Add(10*time.Minute - time.Second)}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2, StartedAt: a.now.Add(10 * time.Minute)}))

	t.Run("failed", func(t *testing.T) {
		a := newArmedTree(t)
		a.parallel(t, "1")
		id, res := a.claim(t, a.l1, a.r)
		require.Equal(t, WatchmanClaimMade, res)
		require.NoError(t, a.d.FailWatchmanStart(id, 0))
		assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}))
	})
	t.Run("made", func(t *testing.T) {
		a := newArmedTree(t)
		a.parallel(t, "2")
		id, res := a.claim(t, a.l1, a.r)
		require.Equal(t, WatchmanClaimMade, res)
		require.NoError(t, a.d.MarkWatchmanStartMade(context.Background(), id, driveSession(t, a.d, a.wb, a.l1), ""))
		assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}), "its session and it are one")
	})
}

// A start that replaces a session is never refused by the count: three of the
// owner's own sessions do not park a restart. The daily cap still holds it.
func TestClaim_ReplacingIgnoresTheLimit(t *testing.T) {
	a := newArmedTree(t)
	old := driveSession(t, a.d, a.wb, a.l1)
	for range 3 {
		driveSession(t, a.d, a.wb, a.l2)
	}
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: old}))
	var replaces int64
	require.NoError(t, a.d.QueryRow(`SELECT replaces_session_id FROM watchman_starts`).Scan(&replaces))
	assert.Equal(t, old, replaces)
	// Another session's restart: old's own is refused by WatchmanRestartAgainAfter
	// before the cap is asked.
	sibling := driveSession(t, a.d, a.wb, a.l1)
	_, res, err := a.d.ClaimWatchmanStartArmed(context.Background(),
		WatchmanStart{TargetID: a.l1, RootID: a.r, Cause: WatchmanStartRestart, Replacing: sibling, StartedAt: a.now}, 1, a.since)
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimCapped, res)
}

func TestClaim_SubSessionNotCounted(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "2")
	parent := driveSession(t, a.d, a.wb, a.l1)
	for range 4 {
		child := driveSession(t, a.d, a.wb, a.l1)
		_, err := a.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
		require.NoError(t, err)
	}
	ids, err := a.d.WatchmanTargetSessions(a.r)
	require.NoError(t, err)
	assert.Equal(t, []int64{parent}, ids)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}))
}

// helperOf is a live session started by parent with no target.
func helperOf(t *testing.T, d *DB, wb, parent int64) int64 {
	t.Helper()
	id := newTestSession(t, d, wb)
	_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
	return id
}

func bindChildren(t *testing.T, d *DB) int {
	t.Helper()
	n, err := d.BindArmedChildren(context.Background())
	require.NoError(t, err)
	return n
}

func ticketOf(t *testing.T, d *DB, session int64) int64 {
	t.Helper()
	id, err := d.SessionTicket(session)
	require.NoError(t, err)
	return id
}

// Watchman manager D16: the session a covered session started without a
// target is bound to its parent's, once.
func TestBindArmedChildren_Repeatable(t *testing.T) {
	a := newArmedTree(t)
	child := helperOf(t, a.d, a.wb, driveSession(t, a.d, a.wb, a.l1))
	armed, err := a.d.WatchmanSessionArmed(child)
	require.NoError(t, err)
	require.True(t, armed, "covered through its parent before the binding")
	own, err := a.d.WatchmanSessionOwnArmed(context.Background(), child)
	require.NoError(t, err)
	require.False(t, own, "without the merge right")

	assert.Equal(t, 1, bindChildren(t, a.d))
	assert.Equal(t, a.l1, ticketOf(t, a.d, child))
	armed, err = a.d.WatchmanSessionArmed(child)
	require.NoError(t, err)
	assert.True(t, armed)
	own, err = a.d.WatchmanSessionOwnArmed(context.Background(), child)
	require.NoError(t, err)
	assert.True(t, own, "covered through its own target")
	var stamped bool
	require.NoError(t, a.d.QueryRow(`SELECT target_bound_at IS NOT NULL FROM terminal_sessions WHERE id = ?`, child).Scan(&stamped))
	assert.True(t, stamped)

	assert.Zero(t, bindChildren(t, a.d), "the second pass changes nothing")
	assert.Equal(t, a.l1, ticketOf(t, a.d, child))
}

// The pass binds nothing else: each case is one reason a session stays as it is.
func TestBindArmedChildren_LeavesOthersAlone(t *testing.T) {
	set := func(col string, v any) func(*testing.T, *armedTree, int64, int64) {
		return func(t *testing.T, a *armedTree, _, child int64) {
			_, err := a.d.Exec(`UPDATE terminal_sessions SET `+col+` = ? WHERE id = ?`, v, child)
			require.NoError(t, err)
		}
	}
	for name, c := range map[string]struct {
		change func(t *testing.T, a *armedTree, parent, child int64)
		want   func(a *armedTree) int64
	}{
		"the parent was taken back before the write": {change: func(t *testing.T, a *armedTree, _, _ int64) {
			_, err := a.d.DeleteWatchmanArming("target", a.r)
			require.NoError(t, err)
		}},
		"the parent finished": {change: func(t *testing.T, a *armedTree, parent, _ int64) {
			_, err := a.d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, parent)
			require.NoError(t, err)
		}},
		"the parent has no target": {change: func(t *testing.T, a *armedTree, parent, _ int64) {
			require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: parent, ArmedAt: a.now, ArmedBy: "cli"}))
			require.NoError(t, a.d.SetSessionTarget(parent, sql.NullInt64{}))
		}},
		"set_session_target came first": {change: func(t *testing.T, a *armedTree, _, child int64) {
			require.NoError(t, a.d.SetSessionTarget(child, nullID(a.other)))
		}, want: func(a *armedTree) int64 { return a.other }},
		"cleared on purpose": {change: func(t *testing.T, a *armedTree, _, child int64) {
			require.NoError(t, a.d.SetSessionTarget(child, sql.NullInt64{}))
		}},
		"the parent is armed only by its own row": {change: func(t *testing.T, a *armedTree, parent, _ int64) {
			_, err := a.d.DeleteWatchmanArming("target", a.r)
			require.NoError(t, err)
			require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: parent, ArmedAt: a.now, ArmedBy: "cli"}))
			_, armed, err := a.d.WatchmanArmedSession(parent)
			require.NoError(t, err)
			require.True(t, armed)
		}},
		"the child finished":         {change: set("finished_at", "2026-12-01T00:00:00Z")},
		"the child is being deleted": {change: set("delete_requested_at", "2026-12-01T00:00:00Z")},
		"the child is a shell":       {change: set("kind", "shell")},
		"the child has no parent":    {change: set("parent_session_id", nil)},
		"the child is on another workbench": {change: func(t *testing.T, a *armedTree, _, child int64) {
			set("project_id", newTestWorkbench(t, a.d))(t, a, 0, child)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArmedTree(t)
			parent := driveSession(t, a.d, a.wb, a.l1)
			child := helperOf(t, a.d, a.wb, parent)
			c.change(t, a, parent, child)
			assert.Zero(t, bindChildren(t, a.d))
			var want int64
			if c.want != nil {
				want = c.want(a)
			}
			assert.Equal(t, want, ticketOf(t, a.d, child))
		})
	}
}

// set_session_target wins over the pass whichever of them commits first.
func TestBindArmedChildren_RepointAfterItStays(t *testing.T) {
	a := newArmedTree(t)
	child := helperOf(t, a.d, a.wb, driveSession(t, a.d, a.wb, a.l1))
	require.Equal(t, 1, bindChildren(t, a.d))
	require.NoError(t, a.d.SetSessionTarget(child, nullID(a.other)))
	assert.Zero(t, bindChildren(t, a.d))
	assert.Equal(t, a.other, ticketOf(t, a.d, child))

	require.NoError(t, a.d.SetSessionTarget(child, sql.NullInt64{}))
	assert.Zero(t, bindChildren(t, a.d), "cleared on purpose")
	assert.Zero(t, ticketOf(t, a.d, child))
}

// A helper goes where its parent goes while the parent's target covers it,
// and still gives no leaves; one given a target on purpose stays, the
// parent's own target too.
func TestBindArmedChildren_FollowsTheParent(t *testing.T) {
	a := newArmedTree(t)
	ctx := context.Background()
	parent := driveSession(t, a.d, a.wb, a.l1)
	helper, given := helperOf(t, a.d, a.wb, parent), helperOf(t, a.d, a.wb, parent)
	require.NoError(t, a.d.SetSessionTarget(given, nullID(a.l1)))
	require.Equal(t, 1, bindChildren(t, a.d))

	require.NoError(t, a.d.SetSessionTarget(parent, nullID(a.l2)))
	inherited, err := SessionTargetInherited(ctx, a.d, helper)
	require.NoError(t, err)
	assert.True(t, inherited, "a helper before the pass too")
	assert.Equal(t, 1, bindChildren(t, a.d))
	assert.Equal(t, a.l2, ticketOf(t, a.d, helper))
	assert.Equal(t, a.l1, ticketOf(t, a.d, given))
	leaves, err := a.d.WatchmanSessionLeaves(ctx, helper, "wt/x")
	require.NoError(t, err)
	assert.Empty(t, leaves)

	foreign := newTestWorkbench(t, a.d)
	elsewhere := SeedTestWorkbenchTarget(t, a.d, foreign, sql.NullInt64{}, "Elsewhere")
	require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: elsewhere, ArmedAt: a.now, ArmedBy: "cli"}))
	for _, to := range []sql.NullInt64{{}, nullID(a.other), nullID(elsewhere)} {
		require.NoError(t, a.d.SetSessionTarget(parent, to))
		assert.Zero(t, bindChildren(t, a.d), "no target, an unarmed one and one of another workbench")
		assert.Equal(t, a.l2, ticketOf(t, a.d, helper))
	}
}

// HelperLiveParent goes up through helpers to the nearest session that works.
func TestHelperLiveParent(t *testing.T) {
	a := newArmedTree(t)
	root := driveSession(t, a.d, a.wb, a.l1)
	child := helperOf(t, a.d, a.wb, root)
	grandchild := helperOf(t, a.d, a.wb, child)
	require.Equal(t, 1, bindChildren(t, a.d))
	require.Equal(t, 1, bindChildren(t, a.d))
	above := func(session int64) int64 {
		id, err := HelperLiveParent(context.Background(), a.d, session)
		require.NoError(t, err)
		return id
	}
	set := func(col string, v any, id int64) {
		_, err := a.d.Exec(`UPDATE terminal_sessions SET `+col+` = ? WHERE id = ?`, v, id)
		require.NoError(t, err)
	}
	assert.Zero(t, above(root))
	assert.Equal(t, root, above(child))
	assert.Equal(t, child, above(grandchild))
	set("finished_at", "2026-12-01T00:00:00Z", child)
	assert.Equal(t, root, above(grandchild), "the finished one is passed over")
	set("delete_requested_at", "2026-12-01T00:00:00Z", root)
	assert.Zero(t, above(grandchild))
	set("delete_requested_at", nil, root)
	require.NoError(t, a.d.SetSessionTarget(child, nullID(a.l1)))
	assert.Zero(t, above(grandchild), "the target of the finished one was its own")
}

// Only a parent Watchman covers counts, and one it restarted counts as the
// session that replaced it.
func TestHelperLiveParent_CoveredOrRestarted(t *testing.T) {
	ctx := context.Background()
	a := newArmedTree(t)
	parent := driveSession(t, a.d, a.wb, a.l1)
	child := helperOf(t, a.d, a.wb, parent)
	require.Equal(t, 1, bindChildren(t, a.d))
	check := func(above, works int64) {
		t.Helper()
		got, err := HelperLiveParent(ctx, a.d, child)
		require.NoError(t, err)
		assert.Equal(t, above, got)
		got, err = WatchmanWorkingSession(ctx, a.d, parent)
		require.NoError(t, err)
		assert.Equal(t, works, got)
	}
	check(parent, parent)
	require.NoError(t, a.d.SetSessionTarget(parent, nullID(a.other)))
	check(0, 0)

	again := driveSession(t, a.d, a.wb, a.l1)
	_, err := a.d.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
		VALUES (?, 'restart', ?, '2026-12-01T00:00:00Z', 1, ?)`, a.l1, again, parent)
	require.NoError(t, err)
	check(again, again)
	_, err = a.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, parent)
	require.NoError(t, err)
	check(0, again)
}

// A helper's waiting merge is queued once, never without its mark or after a
// take-back; a retarget holds only under the item's lease.
func TestQueueLeftHelperMerge_CompareAndSet(t *testing.T) {
	ctx := context.Background()
	a := newArmedTree(t)
	session := driveSession(t, a.d, a.wb, a.l1)
	res, err := a.d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, error, round_id, created_at)
		VALUES (?, ?, ?, 'review_code', 'session', ?, 'done', 'approved', ?, 7, '2026-12-01T00:00:00Z')`,
		a.wb, session, a.l1, session, HelperMergeWaits(12, "wt/on branch x"))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	waiting, err := a.d.WaitingHelperMerges(ctx)
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	parent, branch, ok := ParseHelperMergeWaits(waiting[0].Error)
	assert.True(t, ok)
	assert.Equal(t, int64(12), parent)
	assert.Equal(t, "wt/on branch x", branch)

	merge := WatchmanItem{WorkbenchID: a.wb, SessionID: session, TargetID: a.l1, RefKind: "round", RefID: 7, ApprovedHead: "h1", Question: branch}
	queue := func() bool {
		queued, err := a.d.QueueLeftHelperMerge(waiting[0], merge)
		require.NoError(t, err)
		return queued
	}
	_, err = a.d.DeleteWatchmanArming("target", a.r)
	require.NoError(t, err)
	assert.False(t, queue(), "taken back")
	a.arm(t, a.r)
	left, err := HelperMergeWasLeft(ctx, a.d, 7)
	require.NoError(t, err)
	assert.False(t, left)
	assert.True(t, queue())
	assert.False(t, queue(), "the mark is gone")
	left, err = HelperMergeWasLeft(ctx, a.d, 7)
	require.NoError(t, err)
	assert.True(t, left)
	others, err := a.d.OtherRoundMerges(ctx, a.wb, session+1, branch)
	require.NoError(t, err)
	assert.Len(t, others, 1)
	waiting2, err := a.d.WaitingHelperMerges(ctx)
	require.NoError(t, err)
	assert.Empty(t, waiting2)

	moved, err := a.d.RetargetWatchmanItem(id, a.now, a.l2)
	require.NoError(t, err)
	assert.False(t, moved, "no lease on a done item")
}

// A helper's helper follows one pass later.
func TestBindArmedChildren_GrandchildNextPass(t *testing.T) {
	a := newArmedTree(t)
	child := helperOf(t, a.d, a.wb, driveSession(t, a.d, a.wb, a.l1))
	grandchild := helperOf(t, a.d, a.wb, child)
	for _, want := range []int{1, 1, 0} {
		assert.Equal(t, want, bindChildren(t, a.d))
	}
	assert.Equal(t, a.l1, ticketOf(t, a.d, grandchild))
}

// A bound helper is no work of its own: no target is made, the goal's leaves
// to do stay as they were and it takes no place of parallel_sessions.
func TestChildOfArmed_NoNewTarget(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "2")
	parent := driveSession(t, a.d, a.wb, a.l1)
	helperOf(t, a.d, a.wb, parent)
	read := func() (targets int, open []int64, live []int64) {
		require.NoError(t, a.d.QueryRow(`SELECT COUNT(*) FROM targets`).Scan(&targets))
		leaves, err := a.d.WatchmanOpenLeaves(a.r)
		require.NoError(t, err)
		for _, l := range leaves {
			open = append(open, int64(l.ID))
		}
		live, err = a.d.WatchmanTargetSessions(a.r)
		require.NoError(t, err)
		return targets, open, live
	}
	targets, open, _ := read()
	require.Equal(t, 1, bindChildren(t, a.d))
	targetsAfter, openAfter, live := read()
	assert.Equal(t, targets, targetsAfter)
	assert.Equal(t, open, openAfter)
	assert.Equal(t, []int64{parent}, live)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}), "one of two places is free")
}

// A target's leaves are its root session's: a helper on the same target has
// none, so the merge step moves them once.
func TestSessionLeaves_ParentAndChildOneMergeItem(t *testing.T) {
	a := newArmedTree(t)
	leaves := func(session int64) (ids []int64) {
		got, err := a.d.WatchmanSessionLeaves(context.Background(), session, "wt/x")
		require.NoError(t, err)
		_, gate, err := a.d.WatchmanSessionGate(context.Background(), session, "wt/x", a.since)
		require.NoError(t, err)
		require.Len(t, gate, len(got), "the merge gate reads the same leaves")
		for _, l := range got {
			ids = append(ids, int64(l.ID))
		}
		return ids
	}
	parent := driveSession(t, a.d, a.wb, a.l1)
	child := helperOf(t, a.d, a.wb, parent)
	require.Equal(t, 1, bindChildren(t, a.d))
	assert.Equal(t, []int64{a.l1}, leaves(parent))
	assert.Empty(t, leaves(child))

	// A sub-session given a target on purpose owns its leaves, the parent's
	// target too, and so does one whose parent has gone (a root now).
	given := helperOf(t, a.d, a.wb, parent)
	require.NoError(t, a.d.SetSessionTarget(given, nullID(a.l2)))
	assert.Equal(t, []int64{a.l2}, leaves(given))
	require.NoError(t, a.d.SetSessionTarget(given, nullID(a.l1)))
	assert.Equal(t, []int64{a.l1}, leaves(given))
	_, err := a.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, parent)
	require.NoError(t, err)
	assert.Equal(t, []int64{a.l1}, leaves(child))
}

// A lowered setting applies to the next start: it stops no session.
func TestClaim_SettingLoweredStopsNothing(t *testing.T) {
	a := newArmedTree(t)
	var ids []int64
	for range 3 {
		ids = append(ids, driveSession(t, a.d, a.wb, a.l1))
	}
	a.parallel(t, "1")
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: ids[0]}))
	got, err := a.d.WatchmanTargetSessions(a.r)
	require.NoError(t, err)
	assert.Equal(t, ids, got, "no session was stopped")
}

// What the claim leaves out: finished rows, shells, rows being deleted,
// another target's sessions, and rows the caller saw with no live run (Gone).
func TestClaim_CountsLiveRootSessionsOnly(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	set := func(id int64, what string) {
		t.Helper()
		_, err := a.d.Exec(`UPDATE terminal_sessions SET `+what+` WHERE id = ?`, id)
		require.NoError(t, err)
	}
	set(driveSession(t, a.d, a.wb, a.l1), `finished_at = '2026-12-01T11:00:00Z'`)
	set(driveSession(t, a.d, a.wb, a.l1), `delete_requested_at = '2026-12-01T11:00:00Z'`)
	driveSession(t, a.d, a.wb, a.other)
	exited := driveSession(t, a.d, a.wb, a.l1)
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2, Gone: []int64{exited}}))
}

// A start that asks for its target alone is refused while a session or an
// unmade claim is on that very target, below the limit too; one on another
// target of the goal does not hold it.
func TestClaim_AloneOnItsTarget(t *testing.T) {
	a := newArmedTree(t)
	require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Alone: true}))
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Alone: true}), "a claim in flight")
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2, Alone: true}))

	b := newArmedTree(t)
	on := driveSession(t, b.d, b.wb, b.l1)
	assert.Equal(t, WatchmanClaimAtLimit, b.limitClaim(t, b.d, WatchmanStart{TargetID: b.l1, Alone: true}), "a session")
	assert.Equal(t, WatchmanClaimMade, b.limitClaim(t, b.d, WatchmanStart{TargetID: b.l1, Alone: true, Gone: []int64{on}}))
	assert.Equal(t, WatchmanClaimMade, b.limitClaim(t, b.d, WatchmanStart{TargetID: b.l1}), "a start that does not ask")
}

// A hand-over's next session may be armed by its session alone: the claim
// takes the target itself for the root, counts there, and reads the arming in
// its own transaction.
func TestClaim_SessionArmedCountsItsOwnTarget(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.other)
	start := WatchmanStart{TargetID: a.other, RootID: a.other, SessionID: s, Gone: []int64{s}}
	assert.Equal(t, WatchmanClaimDisarmed, a.limitClaim(t, a.d, start), "neither is armed")
	require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: a.now, ArmedBy: "cli"}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, start))
	for range 3 {
		driveSession(t, a.d, a.wb, a.other)
	}
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, start))
	a.arm(t, a.other)
	a.reparent(t, a.other, a.r)
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, start), "its own arming is the nearest")
	_, err := a.d.DeleteWatchmanArming("target", a.other)
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimMoved, a.limitClaim(t, a.d, start), "covered by the goal now")
}

// startedAt puts a session's row at the armed tree's clock, ago before it.
func (a *armedTree) startedAt(t *testing.T, session int64, ago time.Duration) {
	t.Helper()
	_, err := a.d.Exec(`UPDATE terminal_sessions SET created_at = ? WHERE id = ?`, wmTime(a.now.Add(-ago)), session)
	require.NoError(t, err)
}

// Two of Watchman's processes at one below the limit: the second looks while
// the first one's session is being launched (its row is there, its run is
// not), and claims after the first marked its start made. The first one's
// claim holds no place any more, so its row does.
func TestClaim_ALaunchMadeSinceTheLookStillCounts(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	id, res := a.claim(t, a.l1, a.r)
	require.Equal(t, WatchmanClaimMade, res)
	launched := driveSession(t, a.d, a.wb, a.l1)
	a.startedAt(t, launched, 0)
	second := WatchmanStart{TargetID: a.l2, Gone: []int64{launched}}
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, second), "in flight")
	require.NoError(t, a.d.MarkWatchmanStartMade(context.Background(), id, launched, ""))
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, second), "made since the look")
}

// The owner's own start has no claim: Watchman's look between its row and its
// run notes the row gone, and the claim counts it anyway while it is fresh.
// A launch known to have failed holds nothing, and an old row with no run is
// an agent that exited.
func TestClaim_AnOwnersFreshStartCounts(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	owners := driveSession(t, a.d, a.wb, a.l1)
	start := WatchmanStart{TargetID: a.l2, Gone: []int64{owners}}
	a.startedAt(t, owners, 0)
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, start), "being launched")
	a.startedAt(t, owners, WatchmanStartInFlight-time.Second)
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, start), "may still be")
	a.startedAt(t, owners, WatchmanStartInFlight)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, start), "exited")

	b := newArmedTree(t)
	b.parallel(t, "1")
	id, res := b.claim(t, b.l1, b.r)
	require.Equal(t, WatchmanClaimMade, res)
	failed := driveSession(t, b.d, b.wb, b.l1)
	b.startedAt(t, failed, 0)
	require.NoError(t, b.d.FailWatchmanStart(id, failed))
	assert.Equal(t, WatchmanClaimMade, b.limitClaim(t, b.d, WatchmanStart{TargetID: b.l2, Gone: []int64{failed}}), "its launch failed")
}

// A session stopped for its restart keeps its place for the replacement: the
// marker is written before the stop, and no other start takes the place until
// it is cleared. The replacement itself is not refused.
func TestClaim_ARestartKeepsItsPlace(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	old := driveSession(t, a.d, a.wb, a.l1)
	mark := func(s string) {
		t.Helper()
		require.NoError(t, a.d.UpsertWatchmanStall(WatchmanStallRow{SessionID: old, StoppedAt: a.now, LastDelivery: s}))
	}
	other := WatchmanStart{TargetID: a.l2, Gone: []int64{old}}
	mark(WatchmanStallRestarting)
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, other), "reserved")
	replacement := WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: old, Gone: []int64{old}}
	require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, replacement))
	mark("")
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, other), "the replacement's claim holds it now")
	other.StartedAt = a.now.Add(WatchmanStartInFlight)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, other), "given up")
}

// The marker of a session taken back from Watchman reserves nothing: no
// restart is coming.
func TestClaim_ATakenBackRestartHoldsNoPlace(t *testing.T) {
	a := newArmedTree(t)
	s, left := driveSession(t, a.d, a.wb, a.other), driveSession(t, a.d, a.wb, a.other)
	a.parallel(t, "1")
	require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: a.now, ArmedBy: "cli"}))
	require.NoError(t, a.d.UpsertWatchmanStall(WatchmanStallRow{SessionID: left, StoppedAt: a.now, LastDelivery: WatchmanStallRestarting}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d,
		WatchmanStart{TargetID: a.other, RootID: a.other, SessionID: s, Gone: []int64{s, left}}))
}

// A sub-session's restart takes no place, as the sub-session took none.
func TestClaim_ASubSessionsRestartHoldsNoPlace(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "2")
	parent, child := driveSession(t, a.d, a.wb, a.l1), driveSession(t, a.d, a.wb, a.l1)
	_, err := a.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	require.NoError(t, err)
	require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: child}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2}))
}
