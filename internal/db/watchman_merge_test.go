package db

import (
	"context"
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
	ok, err := d.WaitFixWatchmanItem(id, *it.LeaseUntil, now.Add(10*time.Minute), "conflict", "h1", now, none, now)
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

	ok, err = d.RewaitFixWatchmanItem(id, *it.LeaseUntil, later.Add(10*time.Minute), "", none, later)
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

	ok, err = d.RewaitFixWatchmanItem(id, *it.LeaseUntil, later, "", none, later)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease writes nothing")
}

// A merge item outlives its session: the session's arming row stays while
// the item is open, and the lease takes it through that row.
func TestWatchmanMerge_ArmedAfterSessionFinished(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, finished_at) VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', '2026-12-01T09:00:00Z')`, wb)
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

// The mark of a merge that waits for the parent session is owed merge work too:
// it keeps a finished helper's arming until it is cleared; the mark of a merge
// already queued keeps nothing, the merge item does.
func TestWatchmanMerge_WaitingMarkKeepsArming(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, finished_at) VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', '2026-12-01T09:00:00Z')`, wb)
	require.NoError(t, err)
	sess, _ := res.LastInsertId()
	_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, round_id, state, outcome, created_at)
		VALUES (?, ?, 'review_code', 'round', 1, 1, 'done', 'approved', '2026-12-01T09:00:00Z')`, wb, sess)
	require.NoError(t, err)
	for _, tc := range []struct {
		mark, outcome string
		keeps         bool
	}{
		{HelperMergeWaits(7, "task/export"), "approved", true},
		{helperMergeLeft + "7 on branch task/export", "approved", false},
		{HelperMergeWaits(7, "task/export"), "changes", false},
		{"", "approved", false},
	} {
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: sess, ArmedAt: time.Now(), ArmedBy: "cli"}))
		_, err = d.Exec(`UPDATE watchman_items SET error = ?, outcome = ?`, tc.mark, tc.outcome)
		require.NoError(t, err)
		_, err = d.PruneWatchmanArming()
		require.NoError(t, err)
		armed, err := d.WatchmanItemArmed(sess, 0)
		require.NoError(t, err)
		assert.Equal(t, tc.keeps, armed, "%q %s", tc.mark, tc.outcome)
	}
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

	// A leaf in another folder of the workbench is another repository's: it
	// did not land with root's merge. The home folder's real id reads as NULL.
	other := addTestFolder(t, d, wb, "/tmp/acme-other", "other", 1)
	elsewhere := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "elsewhere")
	_, err = d.Exec(`UPDATE targets SET status = 'done', board_column_id = ?, workbench_folder_id = ? WHERE id = ?`, complete, other, elsewhere)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, homeFolderID(t, d, wb), a)
	require.NoError(t, err)
	got, err = d.WatchmanDoneLeavesInColumn(root, "Complete")
	require.NoError(t, err)
	require.Len(t, got, 1, "the other folder's leaf is not root's")
	assert.Equal(t, int(a), got[0].ID)
}

// A done leaf with no column shows in the first done column (BoardColumnLayout.effectiveColumn): when
// that column is Complete, it lands with the umbrella too (P2-12); when
// Complete is not the first done column, only its own leaves do.
func TestWatchmanDoneLeavesInColumn_EffectiveColumn(t *testing.T) {
	for _, first := range []string{"Complete", "Done"} {
		t.Run(first+" first", func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "root")
			stored := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "stored")
			none := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "none")
			inDone := SeedTestWorkbenchTarget(t, d, wb, nullInt(root), "in done")
			second := map[string]string{"Complete": "Done", "Done": "Complete"}[first]
			cols := replaceColumns(t, d, wb,
				BoardColumn{Status: "todo", Title: "Backlog"},
				BoardColumn{Status: "done", Title: first},
				BoardColumn{Status: "done", Title: second})
			complete, done := columnID(t, cols, "Complete"), columnID(t, cols, "Done")
			for id, col := range map[int64]any{stored: complete, none: nil, inDone: done} {
				_, err := d.Exec(`UPDATE targets SET status = 'done', board_column_id = ? WHERE id = ?`, col, id)
				require.NoError(t, err)
			}
			got, err := d.WatchmanDoneLeavesInColumn(root, "Complete")
			require.NoError(t, err)
			var ids []int64
			for _, l := range got {
				ids = append(ids, int64(l.ID))
			}
			want := []int64{stored}
			if first == "Complete" {
				want = []int64{stored, none}
			}
			assert.ElementsMatch(t, want, ids)
		})
	}
}

func TestWatchmanUnfinishedLeaves(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "root")
	ids := map[string]int64{}
	for _, st := range []string{"todo", "blocked", "in_review", "done", "dismissed"} {
		ids[st] = SeedTestWorkbenchTarget(t, d, wb, nullInt(root), st)
		setTargetStatusRaw(t, d, ids[st], st)
	}
	got, err := d.WatchmanUnfinishedLeaves(root)
	require.NoError(t, err)
	var gotIDs []int64
	for _, l := range got {
		gotIDs = append(gotIDs, int64(l.ID))
	}
	assert.ElementsMatch(t, []int64{ids["todo"], ids["blocked"], ids["in_review"]}, gotIDs)
}

func TestWatchmanBranchFixRequests_SinceLastMergeInItsFolder(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	other := addOtherFolder(t, d, wb)
	sess := func(folder any) int64 {
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, workbench_folder_id)
			VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, folder)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	homeSess, otherSess := sess(nil), sess(other)
	add := func(ref, session int64, branch, outcome string, fixes int) int64 {
		res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, question, fix_requests, created_at, workbench_folder_id)
			VALUES (?, ?, 'merge', 'round', ?, 'done', ?, ?, ?, '2026-12-01T09:00:00Z', (SELECT workbench_folder_id FROM terminal_sessions WHERE id = ?2))`, wb, session, ref, outcome, branch, fixes)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	add(1, homeSess, "task/a", "superseded", 2)
	add(2, homeSess, "task/a", "merged", 0) // the branch merged: older requests no longer count
	add(3, homeSess, "task/a", "superseded", 1)
	me := add(4, homeSess, "task/a", "superseded", 1)
	add(5, homeSess, "task/b", "superseded", 2)
	add(6, otherSess, "task/a", "superseded", 2) // the same branch name in another repository
	n, err := d.WatchmanBranchFixRequests(context.Background(), me)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestWatchmanMergedPRNumbers_OnlyWatchmansOwn(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	ctx := context.Background()
	home, err := d.HomeFolderID(ctx, wb)
	require.NoError(t, err)
	other := addOtherFolder(t, d, wb)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, workbench_folder_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, other)
	require.NoError(t, err)
	otherSess, _ := res.LastInsertId()
	for i, row := range []struct {
		session                                   any
		state, outcome, choice, rationale, errTxt string
	}{
		{nil, "done", "merged", "PR #5 into main", "abc", ""},
		{nil, "done", "merged", "PR #6 into main", WatchmanMergedBySomeoneElse, ""},
		{nil, "done", "merged", "task/a into feature/x", "", ""},
		{nil, "queued", "", "", "", WatchmanMergeCallPrefix + "#8 at 2026-12-01T10:00:00Z"},     // called, not finished
		{nil, "done", "parked", "", "", WatchmanMergeCallPrefix + "#9 at 2026-12-01T10:00:00Z"}, // called, then parked
		{otherSess, "done", "merged", "PR #10 into main", "abc", ""},                            // another repository
		{nil, "done", "parked", "", "", ""},
	} {
		_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, choice, rationale, error, created_at, workbench_folder_id)
			VALUES (?, ?, 'merge', 'round', ?, ?, ?, ?, ?, ?, '2026-12-01T09:00:00Z', (SELECT workbench_folder_id FROM terminal_sessions WHERE id = ?2))`, wb, row.session, i+1, row.state, row.outcome, row.choice, row.rationale, row.errTxt)
		require.NoError(t, err)
	}
	got, err := d.WatchmanMergedPRNumbers(ctx, wb, home)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{5: true, 8: true, 9: true}, got)
	got, err = d.WatchmanMergedPRNumbers(ctx, wb, other)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{10: true}, got)
}

// A merge item keeps the repository it was queued in: once its session row is
// deleted, its PR is still Watchman's in that folder (never the home
// folder's), and its fix budget still counts there (WATCHMAN-03).
func TestWatchmanMergeItem_FolderSurvivesSessionDelete(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	ctx := context.Background()
	home, err := d.HomeFolderID(ctx, wb)
	require.NoError(t, err)
	other := addOtherFolder(t, d, wb)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, workbench_folder_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, other)
	require.NoError(t, err)
	sess, _ := res.LastInsertId()
	id := queueMergeItem(t, d, WatchmanItem{WorkbenchID: wb, SessionID: sess, RefKind: "round", RefID: 1, Question: "task/a",
		CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)})
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', fix_requests = 2,
		error = ? WHERE id = ?`, WatchmanMergeCallPrefix+"#12 at 2026-12-01T10:00:00Z", id)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, sess)
	require.NoError(t, err)

	got, err := d.WatchmanMergedPRNumbers(ctx, wb, other)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{12: true}, got)
	got, err = d.WatchmanMergedPRNumbers(ctx, wb, home)
	require.NoError(t, err)
	assert.Empty(t, got)
	next := queueMergeItem(t, d, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: 2, Question: "task/a",
		CreatedAt: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)})
	_, err = d.Exec(`UPDATE watchman_items SET workbench_folder_id = ? WHERE id = ?`, other, next)
	require.NoError(t, err)
	n, err := d.WatchmanBranchFixRequests(ctx, next)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestWatchmanLatestRound_AnyState(t *testing.T) {
	d := openTestDB(t)
	pid, sid := seedReviewSession(t, d)
	got, err := d.WatchmanLatestRound(pid, sid)
	require.NoError(t, err)
	assert.Nil(t, got)
	sent, err := d.CreateReviewRound(ReviewRound{ProjectID: pid, SessionID: nullInt(sid), FolderRoot: "/tmp/acme", TreeSHA: "t1"})
	require.NoError(t, err)
	ok, err := d.ApproveReviewRound(pid, sent, false)
	require.NoError(t, err)
	require.True(t, ok)
	open, err := d.CreateReviewRound(ReviewRound{ProjectID: pid, SessionID: nullInt(sid), FolderRoot: "/tmp/acme", TreeSHA: "t2"})
	require.NoError(t, err)
	got, err = d.WatchmanLatestRound(pid, sid)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, open, got.ID)
}

func addOtherFolder(t *testing.T, d *DB, wb int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other-repo', 1, 'owner', 'other-repo')`, wb)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}
