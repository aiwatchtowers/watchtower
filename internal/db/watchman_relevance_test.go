package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func relevanceClose(wb, leaf int64, want string, hist int64) WatchmanRelevanceClose {
	return WatchmanRelevanceClose{WorkbenchID: wb, LeafID: leaf, WantStatus: want, WantHistoryID: hist, NewStatus: "done",
		Choice: "done", Verdict: "done_already", MainHead: "m1", Reason: "landed", Commits: "abc1234",
		Title: "Add the export", Comment: "Watchman: landed (abc1234)", Rationale: "landed (abc1234)", At: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
}

// TestWatchmanRelevanceClose_OneTransaction: a relevance close moves the
// leaf, comments, journals and stores the verdict with the history row the
// close wrote; a disarmed target, a kept leaf or a moved leaf get nothing.
func TestWatchmanRelevanceClose_OneTransaction(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "leaf")

	ok, err := d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, leaf, "todo", 0))
	require.NoError(t, err)
	assert.False(t, ok, "not armed: nothing")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"}))

	ok, err = d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, leaf, "todo", lastHistoryID(t, d, leaf)+1))
	require.NoError(t, err)
	assert.False(t, ok, "moved since the read: nothing")

	ok, err = d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, leaf, "todo", lastHistoryID(t, d, leaf)))
	require.NoError(t, err)
	require.True(t, ok)
	r, err := d.WatchmanRelevanceFor(leaf)
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.Equal(t, "done", r.ClosedStatus)
	assert.Equal(t, lastHistoryID(t, d, leaf), r.ClosedHistoryID)
	it, err := d.WatchmanItemByRef("target", leaf, "relevance")
	require.NoError(t, err)
	require.NotNil(t, it)
	assert.Equal(t, "answered", it.Outcome)
	assert.Equal(t, "done", it.Choice)
	assert.Equal(t, "landed (abc1234)", it.Rationale)
	var comments int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM project_comments WHERE target_id = ? AND author = 'agent' AND agent_label = 'Watchman'`, leaf).Scan(&comments))
	assert.Equal(t, 1, comments)

	// Overridden: listed once the leaf moves off the closed status, until kept.
	over, err := d.WatchmanRelevanceOverrides(root)
	require.NoError(t, err)
	assert.Empty(t, over)
	setTargetStatusRaw(t, d, leaf, "in_review")
	over, err = d.WatchmanRelevanceOverrides(root)
	require.NoError(t, err)
	assert.Equal(t, []WatchmanRelevanceOverride{{LeafID: leaf, ItemID: it.ID}}, over)
	marked, err := d.MarkWatchmanItemOverridden(it.ID)
	require.NoError(t, err)
	assert.True(t, marked)
	_, err = d.SetWatchmanRelevanceOwnerKept(leaf)
	require.NoError(t, err)
	over, err = d.WatchmanRelevanceOverrides(root)
	require.NoError(t, err)
	assert.Empty(t, over)

	// A kept leaf is never closed again.
	setTargetStatusRaw(t, d, leaf, "todo")
	ok, err = d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, leaf, "todo", 0))
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestWatchmanArmedAncestorAndWorkbenches(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	mid := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "mid")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(mid), "leaf")
	got, err := d.WatchmanArmedAncestor(leaf)
	require.NoError(t, err)
	assert.Zero(t, got)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: at, ArmedBy: "cli"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: mid, ArmedAt: at.Add(time.Hour), ArmedBy: "cli"}))
	got, err = d.WatchmanArmedAncestor(leaf)
	require.NoError(t, err)
	assert.Equal(t, mid, got, "the nearest armed one")
	wbs, err := d.WatchmanArmedTargetWorkbenches()
	require.NoError(t, err)
	require.Len(t, wbs, 1)
	assert.Equal(t, wb, wbs[0].WorkbenchID)
	assert.True(t, wbs[0].ArmedAt.Equal(at), "the earliest arming")
}

func TestWatchmanHistoryIDBefore(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "a")
	_, err := d.Exec(`UPDATE target_status_history SET changed_at = '2020-01-01T00:00:00Z' WHERE target_id = ?`, a)
	require.NoError(t, err)
	b := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "b")
	_, err = d.Exec(`UPDATE target_status_history SET changed_at = '2026-12-01T12:00:00Z' WHERE target_id = ?`, b)
	require.NoError(t, err)
	got, err := d.WatchmanHistoryIDBefore(time.Date(2026, 12, 1, 12, 0, 0, 500, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, lastHistoryID(t, d, a), got, "a move in the arming's own second counts as after it")
}

func TestWatchmanOwnerChangedLeaves(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	mine := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "mine")
	other := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "other")
	_, err := d.Exec(`UPDATE targets SET branch = 'task/a' WHERE id = ?`, mine)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, root)
	require.NoError(t, err)
	session, _ := res.LastInsertId()
	since := time.Now().Add(-time.Minute)
	move := func(id int64, status, actor string) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.UpdateTargetStatusAsTx(tx, int(id), status, actor) }))
	}
	move(other, "dismissed", ActorOwner) // another branch's leaf
	move(mine, "todo", ActorAgent)       // not the owner
	changed, err := d.WatchmanOwnerChangedLeaves(ctx, session, "task/a", since)
	require.NoError(t, err)
	assert.False(t, changed)
	move(mine, "in_progress", ActorAgent)
	move(mine, "dismissed", ActorOwner)
	changed, err = d.WatchmanOwnerChangedLeaves(ctx, session, "task/a", since)
	require.NoError(t, err)
	assert.True(t, changed)
	changed, err = d.WatchmanOwnerChangedLeaves(ctx, session, "task/a", time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, changed, "before the round")
}

// TestPutWatchmanRelevanceVerdict_NeverErasesAClose: a verdict-only write
// updates an unclosed row and leaves a closed one as it is.
func TestPutWatchmanRelevanceVerdict_NeverErasesAClose(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "leaf")
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	wrote, err := d.PutWatchmanRelevanceVerdict(WatchmanRelevance{TargetID: leaf, MainHead: "m1", Verdict: "current", CheckedAt: at})
	require.NoError(t, err)
	assert.True(t, wrote)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"}))
	ok, err := d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, leaf, "todo", 0))
	require.NoError(t, err)
	require.True(t, ok)
	wrote, err = d.PutWatchmanRelevanceVerdict(WatchmanRelevance{TargetID: leaf, MainHead: "m2", Verdict: "current", CheckedAt: at})
	require.NoError(t, err)
	assert.False(t, wrote)
	r, err := d.WatchmanRelevanceFor(leaf)
	require.NoError(t, err)
	assert.Equal(t, "done", r.ClosedStatus)
	assert.Equal(t, "m1", r.MainHead, "the close's head")
	assert.Equal(t, "done_already", r.Verdict)
	assert.Equal(t, lastHistoryID(t, d, leaf), r.ClosedHistoryID)
}

// TestWatchmanRelevanceClose_RechecksLeafAndAsk: a leaf with a live
// sub-target, or a todo leaf with an open ask, is not closed.
func TestWatchmanRelevanceClose_RechecksLeafAndAsk(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"}))
	parent := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "has a child")
	SeedTestWorkbenchTarget(t, d, wb, nullID(parent), "child")
	asked := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "asked")
	_, err := d.Exec(`INSERT INTO owner_asks (project_id, target_id, kind, title) VALUES (?, ?, 'question', 'q?')`, wb, asked)
	require.NoError(t, err)
	for _, id := range []int64{parent, asked} {
		ok, err := d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, id, "todo", 0))
		require.NoError(t, err)
		assert.False(t, ok, "target %d", id)
	}
	// An in-progress leaf's open ask does not stop the start check's close.
	setTargetStatusRaw(t, d, asked, "in_progress")
	ok, err := d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, asked, "in_progress", 0))
	require.NoError(t, err)
	assert.True(t, ok)
}

// TestWatchmanOwnerChangedLeaves_FolderScoped: a leaf on the same branch in
// another folder of the workbench is not the session's.
func TestWatchmanOwnerChangedLeaves_FolderScoped(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	elsewhere := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "elsewhere")
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other-repo', 1, 'owner', 'other-repo')`, wb)
	require.NoError(t, err)
	other, _ := res.LastInsertId()
	_, err = d.Exec(`UPDATE targets SET branch = 'task/a', workbench_folder_id = ? WHERE id = ?`, other, elsewhere)
	require.NoError(t, err)
	res, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, root)
	require.NoError(t, err)
	session, _ := res.LastInsertId()
	since := time.Now().Add(-time.Minute)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		if err := d.UpdateTargetStatusAsTx(tx, int(elsewhere), "in_progress", ActorAgent); err != nil {
			return err
		}
		return d.UpdateTargetStatusAsTx(tx, int(elsewhere), "dismissed", ActorOwner)
	}))
	changed, err := d.WatchmanOwnerChangedLeaves(ctx, session, "task/a", since)
	require.NoError(t, err)
	assert.False(t, changed, "another repository's leaf")
	_, err = d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, other, session)
	require.NoError(t, err)
	changed, err = d.WatchmanOwnerChangedLeaves(ctx, session, "task/a", since)
	require.NoError(t, err)
	assert.True(t, changed, "the session's own folder")
}

// TestWatchmanCoveredLeafStarts: a start counts only from the arming that
// covers its leaf on.
func TestWatchmanCoveredLeafStarts(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "a")
	b := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "b")
	la := SeedTestWorkbenchTarget(t, d, wb, nullID(a), "la")
	lb := SeedTestWorkbenchTarget(t, d, wb, nullID(b), "lb")
	setTargetStatusRaw(t, d, la, "in_progress")
	setTargetStatusRaw(t, d, lb, "in_progress")
	_, err := d.Exec(`UPDATE target_status_history SET changed_at = '2026-12-01T11:00:00Z' WHERE to_status = 'in_progress'`)
	require.NoError(t, err)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: a, ArmedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), ArmedBy: "cli"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: b, ArmedAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), ArmedBy: "cli"}))
	got, err := d.WatchmanCoveredLeafStarts(0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, la, got[0].LeafID)
	assert.Equal(t, a, got[0].ArmedTargetID)
	// One start, as the list counts it.
	covered, err := d.WatchmanLeafStartCovered(got[0].HistoryID)
	require.NoError(t, err)
	assert.True(t, covered)
	covered, err = d.WatchmanLeafStartCovered(lastHistoryID(t, d, lb))
	require.NoError(t, err)
	assert.False(t, covered, "armed after the start")

	// The point lookup walks the start's ancestors: two levels up counts, an
	// arming elsewhere does not.
	mid := SeedTestWorkbenchTarget(t, d, wb, nullID(a), "mid")
	deep := SeedTestWorkbenchTarget(t, d, wb, nullID(mid), "deep")
	c := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "c")
	lc := SeedTestWorkbenchTarget(t, d, wb, nullID(c), "lc")
	setTargetStatusRaw(t, d, deep, "in_progress")
	setTargetStatusRaw(t, d, lc, "in_progress")
	setTargetStatusRaw(t, d, mid, "in_progress")
	// Moved after a's arming (10:00), at a fixed time, never the wall clock.
	_, err = d.Exec(`UPDATE target_status_history SET changed_at = '2026-12-01T11:00:00Z' WHERE target_id IN (?, ?, ?)`, deep, lc, mid)
	require.NoError(t, err)
	covered, err = d.WatchmanLeafStartCovered(lastHistoryID(t, d, deep))
	require.NoError(t, err)
	assert.True(t, covered, "armed two levels up")
	covered, err = d.WatchmanLeafStartCovered(lastHistoryID(t, d, lc))
	require.NoError(t, err)
	assert.False(t, covered, "no arming above it")
	covered, err = d.WatchmanLeafStartCovered(lastHistoryID(t, d, mid))
	require.NoError(t, err)
	assert.False(t, covered, "not a move to in_progress of a leaf")
}

// TestWatchmanSessionGate: the gate parks on Watchman's own
// dismissal only while that close is the leaf's newest move — an agent
// reopen and own dismissal is not Watchman's — and never for a session being
// deleted (PROJ-17); the owner-change predicate skips such a session too.
func TestWatchmanSessionGate(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "leaf")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now().Add(-time.Hour), ArmedBy: "cli"}))
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, leaf)
	require.NoError(t, err)
	session, _ := res.LastInsertId()
	since := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)

	c := relevanceClose(wb, leaf, "todo", lastHistoryID(t, d, leaf))
	c.NewStatus, c.Choice, c.Verdict, c.Reason = "dismissed", "obsolete", "obsolete", "superseded"
	ok, err := d.CloseWatchmanLeafForRelevance(ctx, c)
	require.NoError(t, err)
	require.True(t, ok)
	reason, leaves, err := d.WatchmanSessionGate(ctx, session, "", since)
	require.NoError(t, err)
	assert.Equal(t, "superseded", reason)
	assert.Empty(t, leaves, "parked: nothing more to read")

	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T12:00:00Z' WHERE id = ?`, session)
	require.NoError(t, err)
	reason, leaves, err = d.WatchmanSessionGate(ctx, session, "", since)
	require.NoError(t, err)
	assert.Empty(t, reason, "a session being deleted")
	assert.Empty(t, leaves)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.UpdateTargetStatusAsTx(tx, int(leaf), "todo", ActorOwner) }))
	_, err = d.WatchmanOwnerChangedLeaves(ctx, session, "", since)
	assert.ErrorIs(t, err, ErrWatchmanSessionGone, "a session being deleted is never \"nothing changed\"")
	_, err = d.WatchmanOwnerChangedLeaves(ctx, session+100, "", since)
	assert.ErrorIs(t, err, ErrWatchmanSessionGone, "a session that is gone")
	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, session)
	require.NoError(t, err)
	changed, err := d.WatchmanOwnerChangedLeaves(ctx, session, "", since)
	require.NoError(t, err)
	assert.True(t, changed)

	// The agent reopens it and dismisses it itself: Watchman's old reason is
	// not reused.
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.UpdateTargetStatusAsTx(tx, int(leaf), "in_progress", ActorAgent) }))
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.UpdateTargetStatusAsTx(tx, int(leaf), "dismissed", ActorAgent) }))
	reason, leaves, err = d.WatchmanSessionGate(ctx, session, "", since)
	require.NoError(t, err)
	assert.Empty(t, reason, "the newest move is not Watchman's close")
	require.Len(t, leaves, 1)
	assert.Equal(t, "dismissed", leaves[0].Target.Status)
	require.NotNil(t, leaves[0].Relevance)
	assert.Equal(t, "dismissed", leaves[0].Relevance.ClosedStatus)
}
