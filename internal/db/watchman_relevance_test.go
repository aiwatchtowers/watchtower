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
		Title: "Add the export", Comment: "Watchman: landed (abc1234)", At: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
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
