package db

import (
	"database/sql"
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
		ok, err := d.WaitFixWatchmanItem(id, lease, nb, "conflict", "head"+string(rune('0'+i)))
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
	ok, err := d.WaitFixWatchmanItem(id, lease, nb, "x", "y")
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
		require.True(t, ok)
		return err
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

	got, err := d.WatchmanSessionLeaves(sess)
	require.NoError(t, err)
	var ids []int64
	for _, l := range got {
		ids = append(ids, int64(l.ID))
	}
	assert.Equal(t, []int64{leafA, leafB}, ids, "the in-flight leaves on the session's branch")

	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, leafC, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(sess)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, leafC, got[0].ID, "a leaf bound to the session is its leaf")

	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, sess)
	require.NoError(t, err)
	got, err = d.WatchmanSessionLeaves(sess)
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
	var ids []int64
	for _, c := range []struct {
		cause string
		ago   time.Duration
	}{{"drive", 30 * time.Hour}, {"fix", 3 * time.Hour}, {"restart", time.Hour}} {
		id, err := d.ClaimWatchmanStart(WatchmanStart{TargetID: tid, Cause: c.cause, StartedAt: now.Add(-c.ago)})
		require.NoError(t, err)
		ids = append(ids, id)
	}
	n, err := d.CountWatchmanStarts(tid, now.Add(-24*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 2, n, "the start 30 h ago is outside the day")
	other := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "other")
	n, err = d.CountWatchmanStarts(other, now.Add(-24*time.Hour))
	require.NoError(t, err)
	assert.Zero(t, n)

	require.NoError(t, d.MarkWatchmanStartOK(ids[2], 77))
	var ok int
	var sess int64
	require.NoError(t, d.QueryRow(`SELECT ok, session_id FROM watchman_starts WHERE id = ?`, ids[2]).Scan(&ok, &sess))
	assert.Equal(t, 1, ok)
	assert.EqualValues(t, 77, sess)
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
		Reason: "landed", Commits: "abc123", ClosedStatus: "done", CheckedAt: at}))
	r, err = d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.Equal(t, "done_already", r.Verdict)
	assert.Equal(t, "done", r.ClosedStatus)
	assert.True(t, r.CheckedAt.Equal(at))
	assert.False(t, r.OwnerKept)

	kept, err := d.SetWatchmanRelevanceOwnerKept(tid)
	require.NoError(t, err)
	require.True(t, kept)
	require.NoError(t, d.PutWatchmanRelevance(WatchmanRelevance{TargetID: tid, MainHead: "h2", Verdict: "current", CheckedAt: at}))
	r, err = d.WatchmanRelevanceFor(tid)
	require.NoError(t, err)
	assert.True(t, r.OwnerKept, "a later verdict never clears the owner's keep")
	assert.Equal(t, "h2", r.MainHead)
}
