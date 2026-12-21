package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func treeSession(t *testing.T, d *DB, wb, target, parent int64, kind string) int64 {
	t.Helper()
	n := NewTerminalSession{WorkbenchID: wb, Kind: kind, Title: "s", TargetID: target, FolderPath: "/work", ParentSessionID: parent}
	if kind == "claude" {
		n.ClaudeSessionID = "c-" + t.Name() + "-" + uniqueSuffix()
	}
	id, err := d.CreateTerminalSession(context.Background(), n)
	require.NoError(t, err)
	return id
}

// uniqueSuffix gives a unique suffix so two claude rows never share an id.
var treeSeq int

func uniqueSuffix() string {
	treeSeq++
	return string(rune('a'+treeSeq%26)) + string(rune('A'+treeSeq/26))
}

func treeIDs(t *testing.T, d *DB, goal int64) []int64 {
	t.Helper()
	rows, err := d.GoalSessionTree(context.Background(), goal)
	require.NoError(t, err)
	var ids []int64
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}

func TestGoalSessionTree_RootWithTwoChildren(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	other := insertWorkbenchTargetRow(t, d, wb, "other")
	root := treeSession(t, d, wb, goal, 0, "claude")
	c1 := treeSession(t, d, wb, 0, root, "claude")
	c2 := treeSession(t, d, wb, other, root, "codex")
	assert.ElementsMatch(t, []int64{root, c1, c2}, treeIDs(t, d, goal))
}

func TestGoalSessionTree_FinishedChildListed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	root := treeSession(t, d, wb, goal, 0, "claude")
	done := treeSession(t, d, wb, 0, root, "claude")
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-10T09:00:00.000Z' WHERE id = ?`, done)
	require.NoError(t, err)
	rows, err := d.GoalSessionTree(context.Background(), goal)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, root, rows[0].ID, "live first")
	assert.Equal(t, "finished", rows[1].State)
	assert.Equal(t, root, rows[1].ParentSessionID)
}

func TestGoalSessionTree_SiblingTargetNotListed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	sibling := insertWorkbenchTargetRow(t, d, wb, "sibling")
	mine := treeSession(t, d, wb, goal, 0, "claude")
	theirs := treeSession(t, d, wb, sibling, 0, "claude")
	assert.Equal(t, []int64{mine}, treeIDs(t, d, goal))
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback()
	in, err := InGoalSessionTreeTx(tx, goal, theirs)
	require.NoError(t, err)
	assert.False(t, in)
}

func TestGoalSessionTree_SubtargetListed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	sub := insertWorkbenchTargetRow(t, d, wb, "sub")
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, goal, sub)
	require.NoError(t, err)
	s := treeSession(t, d, wb, sub, 0, "claude")
	assert.Equal(t, []int64{s}, treeIDs(t, d, goal))
}

func TestGoalSessionTree_DeleteMarkedNotListed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	keep := treeSession(t, d, wb, goal, 0, "claude")
	gone := treeSession(t, d, wb, goal, 0, "claude")
	_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T09:00:00Z' WHERE id = ?`, gone)
	require.NoError(t, err)
	assert.Equal(t, []int64{keep}, treeIDs(t, d, goal))
}

func TestGoalSessionTree_ShellNotListed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	root := treeSession(t, d, wb, goal, 0, "claude")
	treeSession(t, d, wb, goal, 0, "shell")
	treeSession(t, d, wb, 0, root, "shell")
	assert.Equal(t, []int64{root}, treeIDs(t, d, goal))
}

func TestGoalSessionTree_ThreeLevelChain(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	a := treeSession(t, d, wb, goal, 0, "claude")
	b := treeSession(t, d, wb, 0, a, "claude")
	c := treeSession(t, d, wb, 0, b, "claude")
	assert.ElementsMatch(t, []int64{a, b, c}, treeIDs(t, d, goal))
}

func TestGoalSessionTree_ParentCycleEnds(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	a := treeSession(t, d, wb, goal, 0, "claude")
	b := treeSession(t, d, wb, 0, a, "claude")
	_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, b, a)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{a, b}, treeIDs(t, d, goal))
}

func TestGoalSessionTree_InTreeMatchesList(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	sibling := insertWorkbenchTargetRow(t, d, wb, "sibling")
	root := treeSession(t, d, wb, goal, 0, "claude")
	child := treeSession(t, d, wb, 0, root, "claude")
	foreign := treeSession(t, d, wb, sibling, 0, "claude")
	listed := treeIDs(t, d, goal)
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback()
	for _, id := range listed {
		in, err := InGoalSessionTreeTx(tx, goal, id)
		require.NoError(t, err)
		assert.True(t, in, id)
	}
	in, err := InGoalSessionTreeTx(tx, goal, foreign)
	require.NoError(t, err)
	assert.False(t, in)
	assert.ElementsMatch(t, []int64{root, child}, listed)
}

func TestGoalSessionTree_MarkedParentKeepsChildren(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	parent := treeSession(t, d, wb, goal, 0, "claude")
	child := treeSession(t, d, wb, 0, parent, "claude")
	_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T09:00:00Z' WHERE id = ?`, parent)
	require.NoError(t, err)
	assert.Equal(t, []int64{child}, treeIDs(t, d, goal))
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback()
	in, err := InGoalSessionTreeTx(tx, goal, child)
	require.NoError(t, err)
	assert.True(t, in)
	in, err = InGoalSessionTreeTx(tx, goal, parent)
	require.NoError(t, err)
	assert.False(t, in)
}

func TestGoalSessionTree_NotReachedThroughShell(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := insertWorkbenchTargetRow(t, d, wb, "goal")
	shell := treeSession(t, d, wb, goal, 0, "shell")
	treeSession(t, d, wb, 0, shell, "claude")
	assert.Empty(t, treeIDs(t, d, goal))
}

func TestGoalSessionTree_TargetCycleEnds(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := insertWorkbenchTargetRow(t, d, wb, "a")
	b := insertWorkbenchTargetRow(t, d, wb, "b")
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, b, a)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, a, b)
	require.NoError(t, err)
	s := treeSession(t, d, wb, b, 0, "claude")
	assert.Equal(t, []int64{s}, treeIDs(t, d, a))
}
