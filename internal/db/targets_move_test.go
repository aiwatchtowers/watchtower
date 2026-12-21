package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A personal target (project_id NULL) moves under another personal target or
// to the top level, never into a cycle or onto a workbench board, and both
// parents' progress is recomputed in the move's transaction.

func newPersonalTarget(t *testing.T, d *DB, text, status string, parent sql.NullInt64) int64 {
	t.Helper()
	today := time.Now().Format("2006-01-02")
	id, err := d.CreateTarget(Target{Text: text, Level: "day", PeriodStart: today, PeriodEnd: today,
		Status: status, Priority: "medium", Ownership: "mine", SourceType: "manual", ParentID: parent})
	require.NoError(t, err)
	return id
}

func movePersonal(t *testing.T, d *DB, id int64, parent sql.NullInt64) error {
	t.Helper()
	return d.WithTx(func(tx *sql.Tx) error { return d.MovePersonalTargetTx(tx, id, parent) })
}

func TestMovePersonalTargetTx_MovesAndRecomputesBothParents(t *testing.T) {
	d := openTestDB(t)
	p1 := newPersonalTarget(t, d, "P1", "todo", sql.NullInt64{})
	p2 := newPersonalTarget(t, d, "P2", "todo", sql.NullInt64{})
	a := newPersonalTarget(t, d, "A", "in_progress", nullID(p1))
	newPersonalTarget(t, d, "B", "done", nullID(p1))
	newPersonalTarget(t, d, "C", "todo", nullID(p2))
	require.InDelta(t, 0.75, targetProgress(t, d, p1), 1e-9, "avg of 0.5 and 1")
	require.InDelta(t, 0.0, targetProgress(t, d, p2), 1e-9)

	require.NoError(t, movePersonal(t, d, a, nullID(p2)))

	assert.Equal(t, nullID(p2), targetParent(t, d, a))
	assert.InDelta(t, 1.0, targetProgress(t, d, p1), 1e-9, "the old parent keeps only its done child")
	assert.InDelta(t, 0.25, targetProgress(t, d, p2), 1e-9, "avg of 0 and 0.5")

	// The move left both parents where a fresh recompute puts them.
	want1, want2 := targetProgress(t, d, p1), targetProgress(t, d, p2)
	require.NoError(t, d.RecomputeParentProgress(p1))
	require.NoError(t, d.RecomputeParentProgress(p2))
	assert.InDelta(t, want1, targetProgress(t, d, p1), 1e-9)
	assert.InDelta(t, want2, targetProgress(t, d, p2), 1e-9)
}

func TestMovePersonalTargetTx_TopLevel(t *testing.T) {
	d := openTestDB(t)
	p := newPersonalTarget(t, d, "P", "todo", sql.NullInt64{})
	a := newPersonalTarget(t, d, "A", "done", nullID(p))
	newPersonalTarget(t, d, "B", "todo", nullID(p))
	require.InDelta(t, 0.5, targetProgress(t, d, p), 1e-9)

	require.NoError(t, movePersonal(t, d, a, sql.NullInt64{}))

	assert.False(t, targetParent(t, d, a).Valid)
	assert.InDelta(t, 0.0, targetProgress(t, d, p), 1e-9, "only the todo child is left")
}

func TestMovePersonalTargetTx_RefusesCycle(t *testing.T) {
	d := openTestDB(t)
	p := newPersonalTarget(t, d, "P", "todo", sql.NullInt64{})
	child := newPersonalTarget(t, d, "child", "todo", nullID(p))
	grandchild := newPersonalTarget(t, d, "grandchild", "todo", nullID(child))

	err := movePersonal(t, d, p, nullID(grandchild))
	require.ErrorIs(t, err, ErrParentCycle)
	assert.False(t, targetParent(t, d, p).Valid, "the refused move changed nothing")

	require.ErrorIs(t, movePersonal(t, d, p, nullID(p)), ErrParentCycle, "nor under itself")
}

func TestMovePersonalTargetTx_RefusesWorkbenchTarget(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	board := insertWorkbenchTargetRow(t, d, wb, "on the board")
	personal := newPersonalTarget(t, d, "personal", "todo", sql.NullInt64{})

	require.ErrorIs(t, movePersonal(t, d, board, sql.NullInt64{}), ErrNotPersonalTarget, "a workbench target")
	require.ErrorIs(t, movePersonal(t, d, personal, nullID(board)), ErrNotPersonalTarget, "a workbench parent")
	assert.False(t, targetParent(t, d, personal).Valid)
}

func TestMovePersonalTargetTx_RefusesMissingTarget(t *testing.T) {
	d := openTestDB(t)
	personal := newPersonalTarget(t, d, "personal", "todo", sql.NullInt64{})

	require.ErrorIs(t, movePersonal(t, d, 9999, sql.NullInt64{}), sql.ErrNoRows, "a missing target")
	require.ErrorIs(t, movePersonal(t, d, personal, nullID(9999)), sql.ErrNoRows, "a missing parent")
	assert.False(t, targetParent(t, d, personal).Valid)
}

func TestMovePersonalTargetTx_ClosedParentAllowed(t *testing.T) {
	d := openTestDB(t)
	closed := newPersonalTarget(t, d, "closed folder", "done", sql.NullInt64{})
	a := newPersonalTarget(t, d, "A", "todo", sql.NullInt64{})

	require.NoError(t, movePersonal(t, d, a, nullID(closed)))

	assert.Equal(t, nullID(closed), targetParent(t, d, a))
	assert.Equal(t, "done", targetStatus(t, d, closed), "a personal parent's status is the owner's, not rolled up")
	assert.InDelta(t, 0.0, targetProgress(t, d, closed), 1e-9, "progress follows the todo child")
}
