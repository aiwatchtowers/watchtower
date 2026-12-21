package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helpers

func makeTarget(text, status, priority string) Target {
	return Target{
		Text:       text,
		Status:     status,
		Priority:   priority,
		Ownership:  "mine",
		SourceType: "manual",
		Level:      "day",
	}
}

// ── CreateTarget / GetTargetByID ────────────────────────────────────────────

func TestCreateTarget_RoundTrip(t *testing.T) {
	db := openTestDB(t)

	id, err := db.CreateTarget(Target{
		Text:        "Review PR #42",
		Intent:      "Check the API changes",
		Status:      "todo",
		Priority:    "high",
		Ownership:   "mine",
		Level:       "week",
		PeriodStart: "2026-04-21",
		PeriodEnd:   "2026-04-27",
		BallOn:      "alice",
		DueDate:     "2026-04-25",
		Tags:        `["review","api"]`,
		SubItems:    `[{"text":"Check tests","done":false}]`,
		SourceType:  "manual",
	})
	require.NoError(t, err)
	assert.Greater(t, id, int64(0))

	tgt, err := db.GetTargetByID(int(id))
	require.NoError(t, err)
	assert.Equal(t, "Review PR #42", tgt.Text)
	assert.Equal(t, "Check the API changes", tgt.Intent)
	assert.Equal(t, "todo", tgt.Status)
	assert.Equal(t, "high", tgt.Priority)
	assert.Equal(t, "mine", tgt.Ownership)
	assert.Equal(t, "week", tgt.Level)
	assert.Equal(t, "2026-04-21", tgt.PeriodStart)
	assert.Equal(t, "2026-04-27", tgt.PeriodEnd)
	assert.Equal(t, "alice", tgt.BallOn)
	assert.Equal(t, "2026-04-25", tgt.DueDate)
	assert.Equal(t, `["review","api"]`, tgt.Tags)
	assert.NotEmpty(t, tgt.CreatedAt)
	assert.NotEmpty(t, tgt.UpdatedAt)
}

func TestCreateTarget_Defaults(t *testing.T) {
	db := openTestDB(t)

	id, err := db.CreateTarget(makeTarget("Simple target", "todo", "medium"))
	require.NoError(t, err)

	tgt, err := db.GetTargetByID(int(id))
	require.NoError(t, err)
	assert.Equal(t, "", tgt.Intent)
	assert.Equal(t, "day", tgt.Level)
	assert.Equal(t, "[]", tgt.Tags)
	assert.Equal(t, "[]", tgt.SubItems)
	assert.Equal(t, "[]", tgt.Notes)
	assert.False(t, tgt.ParentID.Valid)
	assert.False(t, tgt.AILevelConfidence.Valid)
}

// ── GetTargets filters ───────────────────────────────────────────────────────

func TestGetTargets_FilterByStatus(t *testing.T) {
	db := openTestDB(t)

	_, err := db.CreateTarget(makeTarget("Todo", "todo", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("InProgress", "in_progress", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Done", "done", "medium"))
	require.NoError(t, err)

	targets, err := db.GetTargets(TargetFilter{Status: "todo"})
	require.NoError(t, err)
	assert.Len(t, targets, 1)
	assert.Equal(t, "Todo", targets[0].Text)
}

func TestGetTargets_DefaultExcludesDone(t *testing.T) {
	db := openTestDB(t)

	_, err := db.CreateTarget(makeTarget("Active", "todo", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Done", "done", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Dismissed", "dismissed", "medium"))
	require.NoError(t, err)

	targets, err := db.GetTargets(TargetFilter{})
	require.NoError(t, err)
	assert.Len(t, targets, 1)
	assert.Equal(t, "Active", targets[0].Text)

	all, err := db.GetTargets(TargetFilter{IncludeDone: true})
	require.NoError(t, err)
	assert.Len(t, all, 3)
}

// Regression: an explicit Status="done" (or "dismissed") filter must not be
// ANDed with the default "exclude done/dismissed" clause — that combination
// is mutually exclusive and always returns zero rows, making
// `watchtower tasks --status done` permanently empty.
func TestGetTargets_FilterByStatusDone_ReturnsDoneTargets(t *testing.T) {
	db := openTestDB(t)

	_, err := db.CreateTarget(makeTarget("Active", "todo", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Done", "done", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Dismissed", "dismissed", "medium"))
	require.NoError(t, err)

	done, err := db.GetTargets(TargetFilter{Status: "done"})
	require.NoError(t, err)
	require.Len(t, done, 1)
	assert.Equal(t, "Done", done[0].Text)

	dismissed, err := db.GetTargets(TargetFilter{Status: "dismissed"})
	require.NoError(t, err)
	require.Len(t, dismissed, 1)
	assert.Equal(t, "Dismissed", dismissed[0].Text)
}

func TestGetTargets_FilterByLevel(t *testing.T) {
	db := openTestDB(t)

	t1 := makeTarget("Quarter goal", "todo", "high")
	t1.Level = "quarter"
	t1.PeriodStart = "2026-04-01"
	t1.PeriodEnd = "2026-06-30"
	_, err := db.CreateTarget(t1)
	require.NoError(t, err)

	t2 := makeTarget("Day task", "todo", "medium")
	t2.Level = "day"
	_, err = db.CreateTarget(t2)
	require.NoError(t, err)

	targets, err := db.GetTargets(TargetFilter{Level: "quarter"})
	require.NoError(t, err)
	assert.Len(t, targets, 1)
	assert.Equal(t, "Quarter goal", targets[0].Text)
}

func TestGetTargets_Limit(t *testing.T) {
	db := openTestDB(t)

	for i := range 5 {
		_, err := db.CreateTarget(makeTarget(fmt.Sprintf("T%d", i), "todo", "medium"))
		require.NoError(t, err)
	}

	targets, err := db.GetTargets(TargetFilter{Limit: 3})
	require.NoError(t, err)
	assert.Len(t, targets, 3)
}

// ── UpdateTargetStatus ───────────────────────────────────────────────────────

func TestUpdateTargetStatus(t *testing.T) {
	db := openTestDB(t)

	id, err := db.CreateTarget(makeTarget("Status test", "todo", "medium"))
	require.NoError(t, err)

	err = db.UpdateTargetStatus(int(id), "in_progress")
	require.NoError(t, err)

	tgt, err := db.GetTargetByID(int(id))
	require.NoError(t, err)
	assert.Equal(t, "in_progress", tgt.Status)

	err = db.UpdateTargetStatus(int(id), "done")
	require.NoError(t, err)

	tgt, err = db.GetTargetByID(int(id))
	require.NoError(t, err)
	assert.Equal(t, "done", tgt.Status)
}

// TestUpdateTargetText_LeavesEverythingElseAlone (I4): the project board's
// update_target tool uses this targeted UPDATE, deliberately unlike
// UpdateTarget's full-row rewrite, so that renaming a target never
// re-derives (and so resets) its progress from its unchanged status.
func TestUpdateTargetText_LeavesEverythingElseAlone(t *testing.T) {
	db := openTestDB(t)

	id, err := db.CreateTarget(makeTarget("Original text", "in_progress", "medium"))
	require.NoError(t, err)
	require.NoError(t, db.SetTargetProgress(int(id), 0.6))

	require.NoError(t, db.UpdateTargetText(int(id), "New text", "New intent"))

	tgt, err := db.GetTargetByID(int(id))
	require.NoError(t, err)
	assert.Equal(t, "New text", tgt.Text)
	assert.Equal(t, "New intent", tgt.Intent)
	assert.Equal(t, "in_progress", tgt.Status, "status is untouched")
	assert.InDelta(t, 0.6, tgt.Progress, 1e-9, "progress must survive a text-only update")
}

// TestUpdateTargetStatus_ParentRecomputeFailureSurfaces guards F9: a failed
// RecomputeParentProgress after a status change must be reported to the
// caller, not swallowed — the status change itself has already persisted, so
// the error is the only signal that the parent's progress is now stale.
func TestUpdateTargetStatus_ParentRecomputeFailureSurfaces(t *testing.T) {
	db := openTestDB(t)

	parentID, err := db.CreateTarget(makeTarget("Parent", "todo", "medium"))
	require.NoError(t, err)
	child := makeTarget("Child", "todo", "medium")
	child.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	childID, err := db.CreateTarget(child)
	require.NoError(t, err)

	// Simulate a recompute failure: abort any progress update on the parent.
	_, err = db.Exec(fmt.Sprintf(`CREATE TRIGGER fail_parent_progress
		BEFORE UPDATE OF progress ON targets WHEN NEW.id = %d
		BEGIN SELECT RAISE(ABORT, 'simulated recompute failure'); END`, parentID))
	require.NoError(t, err)

	err = db.UpdateTargetStatus(int(childID), "done")
	require.Error(t, err, "recompute failure must surface")
	assert.Contains(t, err.Error(), "simulated recompute failure")
	assert.Contains(t, err.Error(), "status change persisted")

	// The status change itself persisted.
	tgt, gerr := db.GetTargetByID(int(childID))
	require.NoError(t, gerr)
	assert.Equal(t, "done", tgt.Status)
}

// TestUpdateTarget_RollupFailureLeavesTheRow (final review M4): a failed
// progress rollup — the leaf's own, the new parent's or the old parent's —
// fails UpdateTarget and UpdateTargetTx, and the transaction leaves the row
// as it was: never a committed move with stale progress.
func TestUpdateTarget_RollupFailureLeavesTheRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(oldParent, newParent, child int64) int64
	}{
		{"leaf", func(_, _, child int64) int64 { return child }},
		{"new_parent", func(_, newParent, _ int64) int64 { return newParent }},
		{"old_parent", func(oldParent, _, _ int64) int64 { return oldParent }},
	} {
		for _, viaTx := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/tx=%v", tc.name, viaTx), func(t *testing.T) {
				db := openTestDB(t)
				oldParent, err := db.CreateTarget(makeTarget("Old", "todo", "medium"))
				require.NoError(t, err)
				newParent, err := db.CreateTarget(makeTarget("New", "todo", "medium"))
				require.NoError(t, err)
				// A done child: the old parent's progress changes when it
				// leaves, so every rollup writes.
				child := makeTarget("Child", "done", "medium")
				child.ParentID = sql.NullInt64{Int64: oldParent, Valid: true}
				childID, err := db.CreateTarget(child)
				require.NoError(t, err)
				_, err = db.Exec(fmt.Sprintf(`CREATE TRIGGER fail_progress
					BEFORE UPDATE OF progress ON targets WHEN NEW.id = %d
					BEGIN SELECT RAISE(ABORT, 'simulated rollup failure'); END`, tc.fail(oldParent, newParent, childID)))
				require.NoError(t, err)

				moved, err := db.GetTargetByID(int(childID))
				require.NoError(t, err)
				moved.ParentID = sql.NullInt64{Int64: newParent, Valid: true}
				moved.Status = "in_progress"
				if viaTx {
					err = db.WithTx(func(tx *sql.Tx) error { return db.UpdateTargetTx(tx, *moved) })
				} else {
					err = db.UpdateTarget(*moved)
				}
				require.ErrorContains(t, err, "simulated rollup failure")

				got, err := db.GetTargetByID(int(childID))
				require.NoError(t, err)
				assert.Equal(t, oldParent, got.ParentID.Int64, "the move rolled back")
				assert.Equal(t, "done", got.Status, "the fields rolled back")
			})
		}
	}
}

// ── DeleteTarget / ON DELETE SET NULL on parent_id ───────────────────────────

func TestDeleteTarget_Basic(t *testing.T) {
	db := openTestDB(t)

	id, err := db.CreateTarget(makeTarget("To delete", "todo", "medium"))
	require.NoError(t, err)

	err = db.DeleteTarget(int(id))
	require.NoError(t, err)

	_, err = db.GetTargetByID(int(id))
	assert.Error(t, err)
}

func TestDeleteTarget_ParentIDSetNull(t *testing.T) {
	db := openTestDB(t)

	parentID, err := db.CreateTarget(makeTarget("Parent", "todo", "high"))
	require.NoError(t, err)

	child := makeTarget("Child", "todo", "medium")
	child.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	childID, err := db.CreateTarget(child)
	require.NoError(t, err)

	// Delete the parent — child.parent_id should become NULL.
	err = db.DeleteTarget(int(parentID))
	require.NoError(t, err)

	got, err := db.GetTargetByID(int(childID))
	require.NoError(t, err)
	assert.False(t, got.ParentID.Valid, "parent_id should be NULL after parent deletion")
}

// ── target_links UNIQUE constraint ──────────────────────────────────────────

func TestTargetLinks_UniqueConstraint(t *testing.T) {
	db := openTestDB(t)

	srcID, err := db.CreateTarget(makeTarget("Source", "todo", "medium"))
	require.NoError(t, err)
	dstID, err := db.CreateTarget(makeTarget("Dest", "todo", "medium"))
	require.NoError(t, err)

	link := TargetLink{
		SourceTargetID: int(srcID),
		TargetTargetID: sql.NullInt64{Int64: dstID, Valid: true},
		Relation:       "contributes_to",
		CreatedBy:      "user",
	}
	_, err = db.CreateTargetLink(link)
	require.NoError(t, err)

	// Duplicate should fail.
	_, err = db.CreateTargetLink(link)
	assert.Error(t, err, "duplicate link should violate UNIQUE constraint")
}

// ── target_links CHECK constraint ───────────────────────────────────────────

func TestTargetLinks_CheckConstraint(t *testing.T) {
	db := openTestDB(t)

	srcID, err := db.CreateTarget(makeTarget("Source", "todo", "medium"))
	require.NoError(t, err)

	// Both target_target_id NULL and external_ref '' — should fail CHECK.
	_, err = db.CreateTargetLink(TargetLink{
		SourceTargetID: int(srcID),
		TargetTargetID: sql.NullInt64{Valid: false},
		ExternalRef:    "",
		Relation:       "related",
		CreatedBy:      "user",
	})
	assert.Error(t, err, "CHECK(target_target_id IS NOT NULL OR external_ref != '') should fail")

	// external_ref non-empty with NULL target_target_id — should succeed.
	_, err = db.CreateTargetLink(TargetLink{
		SourceTargetID: int(srcID),
		TargetTargetID: sql.NullInt64{Valid: false},
		ExternalRef:    "jira:PROJ-123",
		Relation:       "related",
		CreatedBy:      "user",
	})
	require.NoError(t, err)
}

// ── target_links ON DELETE CASCADE ──────────────────────────────────────────

func TestTargetLinks_CascadeOnSourceDelete(t *testing.T) {
	db := openTestDB(t)

	srcID, err := db.CreateTarget(makeTarget("Source", "todo", "medium"))
	require.NoError(t, err)
	dstID, err := db.CreateTarget(makeTarget("Dest", "todo", "medium"))
	require.NoError(t, err)

	_, err = db.CreateTargetLink(TargetLink{
		SourceTargetID: int(srcID),
		TargetTargetID: sql.NullInt64{Int64: dstID, Valid: true},
		Relation:       "blocks",
		CreatedBy:      "user",
	})
	require.NoError(t, err)

	// Delete the source — link should cascade-delete.
	err = db.DeleteTarget(int(srcID))
	require.NoError(t, err)

	links, err := db.GetLinksForTarget(dstID, "both")
	require.NoError(t, err)
	assert.Len(t, links, 0, "links should be cascade-deleted when source target is deleted")
}

func TestTargetLinks_CascadeOnTargetDelete(t *testing.T) {
	db := openTestDB(t)

	srcID, err := db.CreateTarget(makeTarget("Source", "todo", "medium"))
	require.NoError(t, err)
	dstID, err := db.CreateTarget(makeTarget("Dest", "todo", "medium"))
	require.NoError(t, err)

	_, err = db.CreateTargetLink(TargetLink{
		SourceTargetID: int(srcID),
		TargetTargetID: sql.NullInt64{Int64: dstID, Valid: true},
		Relation:       "related",
		CreatedBy:      "ai",
	})
	require.NoError(t, err)

	// Delete the target endpoint — link should cascade-delete.
	err = db.DeleteTarget(int(dstID))
	require.NoError(t, err)

	links, err := db.GetLinksForTarget(srcID, "outbound")
	require.NoError(t, err)
	assert.Len(t, links, 0, "links should be cascade-deleted when target endpoint is deleted")
}

// ── RecomputeParentProgress ──────────────────────────────────────────────────

func TestRecomputeParentProgress_TwoLevel(t *testing.T) {
	db := openTestDB(t)

	// Create parent.
	parentID, err := db.CreateTarget(makeTarget("Parent", "todo", "high"))
	require.NoError(t, err)

	// Create 3 children: done(1.0), in_progress(0.5), todo(0.0).
	for _, spec := range []struct {
		text   string
		status string
	}{
		{"Child done", "done"},
		{"Child in_progress", "in_progress"},
		{"Child todo", "todo"},
	} {
		child := makeTarget(spec.text, spec.status, "medium")
		child.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
		_, err := db.CreateTarget(child)
		require.NoError(t, err)
	}

	// Manually trigger recompute (CreateTarget already calls it per child, but verify final state).
	err = db.RecomputeParentProgress(parentID)
	require.NoError(t, err)

	parent, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	// AVG(1.0, 0.5, 0.0) = 0.5
	assert.InDelta(t, 0.5, parent.Progress, 0.001, "parent progress should be AVG of children")
}

func TestRecomputeParentProgress_AllDismissedChildren(t *testing.T) {
	db := openTestDB(t)

	parentID, err := db.CreateTarget(makeTarget("Parent", "in_progress", "high"))
	require.NoError(t, err)

	child := makeTarget("Dismissed child", "dismissed", "low")
	child.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	_, err = db.CreateTarget(child)
	require.NoError(t, err)

	err = db.RecomputeParentProgress(parentID)
	require.NoError(t, err)

	parent, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	// No non-dismissed children → fallback to own status (in_progress = 0.5).
	assert.InDelta(t, 0.5, parent.Progress, 0.001)
}

// ── Three-level hierarchy progress rollup (fix #11) ─────────────────────────

func TestRecomputeParentProgress_ThreeLevel(t *testing.T) {
	db := openTestDB(t)

	// quarter → week → day (leaf)
	quarterID, err := db.CreateTarget(makeTarget("Quarter", "todo", "high"))
	require.NoError(t, err)

	week := makeTarget("Week", "todo", "medium")
	week.Level = "week"
	week.ParentID = sql.NullInt64{Int64: quarterID, Valid: true}
	weekID, err := db.CreateTarget(week)
	require.NoError(t, err)

	day := makeTarget("Day leaf", "todo", "medium")
	day.Level = "day"
	day.ParentID = sql.NullInt64{Int64: weekID, Valid: true}
	dayID, err := db.CreateTarget(day)
	require.NoError(t, err)

	// Mark the leaf as done; RecomputeParentProgress should walk all the way up.
	require.NoError(t, db.UpdateTargetStatus(int(dayID), "done"))

	week2, err := db.GetTargetByID(int(weekID))
	require.NoError(t, err)
	assert.InDelta(t, 1.0, week2.Progress, 0.001, "week should be 100% when only child is done")

	quarter2, err := db.GetTargetByID(int(quarterID))
	require.NoError(t, err)
	assert.InDelta(t, 1.0, quarter2.Progress, 0.001, "quarter should be 100% when week is 100%")
}

func TestRecomputeParentProgress_DismissedMidLevel(t *testing.T) {
	db := openTestDB(t)

	// quarter → week (dismissed) → day (done)
	quarterID, err := db.CreateTarget(makeTarget("Quarter", "todo", "high"))
	require.NoError(t, err)

	week := makeTarget("Week", "in_progress", "medium")
	week.Level = "week"
	week.ParentID = sql.NullInt64{Int64: quarterID, Valid: true}
	weekID, err := db.CreateTarget(week)
	require.NoError(t, err)

	day := makeTarget("Day leaf", "done", "medium")
	day.Level = "day"
	day.ParentID = sql.NullInt64{Int64: weekID, Valid: true}
	_, err = db.CreateTarget(day)
	require.NoError(t, err)

	// Dismiss the week; quarter should no longer count it in its average.
	require.NoError(t, db.UpdateTargetStatus(int(weekID), "dismissed"))

	quarter2, err := db.GetTargetByID(int(quarterID))
	require.NoError(t, err)
	// No non-dismissed children of quarter → fallback to quarter's own status (todo=0.0).
	assert.InDelta(t, 0.0, quarter2.Progress, 0.001,
		"quarter progress should fall back to its own status when only child is dismissed")
}

// ── Cycle / depth guard in RecomputeParentProgress (fix #12) ────────────────

func TestRecomputeParentProgress_CycleGuard(t *testing.T) {
	db := openTestDB(t)

	// Create two targets normally.
	aID, err := db.CreateTarget(makeTarget("A", "todo", "medium"))
	require.NoError(t, err)
	bID, err := db.CreateTarget(makeTarget("B", "todo", "medium"))
	require.NoError(t, err)

	// Manufacture a cycle by directly setting parent_id bypassing FK (FK is ON in tests,
	// but the self-referential structure is: A→B and B→A).
	// We set B.parent_id = A first (valid), then corrupt A.parent_id = B via raw Exec
	// while FK is off so we can test the cycle detection path.
	_, err = db.Exec("PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	_, err = db.Exec("UPDATE targets SET parent_id = ? WHERE id = ?", bID, aID)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE targets SET parent_id = ? WHERE id = ?", aID, bID)
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	// RecomputeParentProgress must return without panicking or looping infinitely.
	err = db.RecomputeParentProgress(aID)
	// No error required — the function logs and returns nil on cycle detection.
	// The important thing is it terminates.
	_ = err
}

// TestRecomputeParentProgress_UpdatedAtOnlyMovesWhenProgressChanges pins the
// wave-5 fix (audit finding H2 / owner decision 9): recomputeParentProgressOn
// must bump an ancestor's updated_at only when the computed average progress
// actually changed, never on every call. Uses TWO children so the average is
// a real average, not a single child's value passed through (the one-element
// fixture a broken "copy" implementation would still satisfy), and checks
// BOTH the immediate parent and a grandparent, since the walker rewrites
// every ancestor on the way up and a fix scoped to only the first level would
// still pass a single-level assertion.
func TestRecomputeParentProgress_UpdatedAtOnlyMovesWhenProgressChanges(t *testing.T) {
	db := openTestDB(t)

	grandparentID, err := db.CreateTarget(makeTarget("Grandparent", "todo", "high"))
	require.NoError(t, err)

	parent := makeTarget("Parent", "todo", "high")
	parent.ParentID = sql.NullInt64{Int64: grandparentID, Valid: true}
	parentID, err := db.CreateTarget(parent)
	require.NoError(t, err)

	child1 := makeTarget("Child 1", "in_progress", "medium")
	child1.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	child1ID, err := db.CreateTarget(child1)
	require.NoError(t, err)

	child2 := makeTarget("Child 2", "in_progress", "medium")
	child2.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	_, err = db.CreateTarget(child2)
	require.NoError(t, err)

	// AVG(0.5, 0.5) = 0.5 propagates all the way up: parent = 0.5,
	// grandparent (whose only child is parent) = 0.5 too.
	parentBefore, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.5, parentBefore.Progress, 0.001, "sanity: parent progress")
	grandparentBefore, err := db.GetTargetByID(int(grandparentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.5, grandparentBefore.Progress, 0.001, "sanity: grandparent progress")

	// Backdate both ancestors to a known, fixed past stamp, then read it back
	// so the assertions below compare against a value actually in the row
	// (not the literal we wrote, in case of any driver-level reformatting).
	const backdated = "2020-01-01T00:00:00Z"
	_, err = db.Exec(`UPDATE targets SET updated_at = ? WHERE id IN (?, ?)`, backdated, parentID, grandparentID)
	require.NoError(t, err)
	parentBackdated, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	require.Equal(t, backdated, parentBackdated.UpdatedAt)
	grandparentBackdated, err := db.GetTargetByID(int(grandparentID))
	require.NoError(t, err)
	require.Equal(t, backdated, grandparentBackdated.UpdatedAt)

	// --- No-op leg: edit a non-progress field on child1 through UpdateTarget
	// (still routes through RecomputeParentProgress). The average must not
	// move, so neither ancestor's updated_at may move either.
	got1, err := db.GetTargetByID(int(child1ID))
	require.NoError(t, err)
	got1.Text = "Child 1 (renamed)"
	require.NoError(t, db.UpdateTarget(*got1))

	parentNoOp, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.5, parentNoOp.Progress, 0.001, "no-op leg: parent progress unchanged")
	assert.Equal(t, backdated, parentNoOp.UpdatedAt, "no-op leg: parent updated_at must not move")

	grandparentNoOp, err := db.GetTargetByID(int(grandparentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.5, grandparentNoOp.Progress, 0.001, "no-op leg (chain): grandparent progress unchanged")
	assert.Equal(t, backdated, grandparentNoOp.UpdatedAt, "no-op leg (chain): grandparent updated_at must not move")

	// --- Real-change leg: flip child1 to done. AVG(1.0, 0.5) = 0.75, a real
	// move, so both ancestors' updated_at must advance off the backdated stamp.
	require.NoError(t, db.UpdateTargetStatus(int(child1ID), "done"))

	parentChanged, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.75, parentChanged.Progress, 0.001, "real-change leg: parent progress moved")
	assert.NotEqual(t, backdated, parentChanged.UpdatedAt, "real-change leg: parent updated_at must move")

	grandparentChanged, err := db.GetTargetByID(int(grandparentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.75, grandparentChanged.Progress, 0.001, "real-change leg (chain): grandparent progress moved")
	assert.NotEqual(t, backdated, grandparentChanged.UpdatedAt, "real-change leg (chain): grandparent updated_at must move")
}

// ── UpdateTarget / progress recompute ───────────────────────────────────────

func TestUpdateTarget_RecomputesParentProgress(t *testing.T) {
	db := openTestDB(t)

	// Create parent and two children attached to it.
	parentID, err := db.CreateTarget(makeTarget("Parent", "todo", "high"))
	require.NoError(t, err)

	child1 := makeTarget("Child done", "done", "medium")
	child1.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	child1ID, err := db.CreateTarget(child1)
	require.NoError(t, err)

	child2 := makeTarget("Child todo", "todo", "medium")
	child2.ParentID = sql.NullInt64{Int64: parentID, Valid: true}
	_, err = db.CreateTarget(child2)
	require.NoError(t, err)

	// Progress after two children: AVG(1.0, 0.0) = 0.5.
	parent, err := db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.5, parent.Progress, 0.001, "initial parent progress")

	// Update child1 from done→todo via UpdateTarget.
	got1, err := db.GetTargetByID(int(child1ID))
	require.NoError(t, err)
	got1.Status = "todo"
	require.NoError(t, db.UpdateTarget(*got1))

	// Parent progress must now be AVG(0.0, 0.0) = 0.0.
	parent, err = db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.0, parent.Progress, 0.001, "parent progress after child reverted to todo")

	// Now create a second parent and move child1 to it.
	parent2ID, err := db.CreateTarget(makeTarget("Parent2", "todo", "medium"))
	require.NoError(t, err)
	got1, err = db.GetTargetByID(int(child1ID))
	require.NoError(t, err)
	got1.ParentID = sql.NullInt64{Int64: parent2ID, Valid: true}
	got1.Status = "done"
	require.NoError(t, db.UpdateTarget(*got1))

	// Old parent (parent1) should now only have child2 (todo=0.0).
	parent, err = db.GetTargetByID(int(parentID))
	require.NoError(t, err)
	assert.InDelta(t, 0.0, parent.Progress, 0.001, "old parent progress after child moved away")

	// New parent (parent2) should have AVG(done=1.0) = 1.0.
	parent2, err := db.GetTargetByID(int(parent2ID))
	require.NoError(t, err)
	assert.InDelta(t, 1.0, parent2.Progress, 0.001, "new parent progress after child moved in as done")
}

// ── GetTargetCounts ──────────────────────────────────────────────────────────

func TestGetTargetCounts(t *testing.T) {
	db := openTestDB(t)

	_, err := db.CreateTarget(makeTarget("Active 1", "todo", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Active 2", "in_progress", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Done", "done", "medium"))
	require.NoError(t, err)

	overdueTarget := makeTarget("Overdue", "todo", "high")
	overdueTarget.DueDate = "2020-01-01"
	_, err = db.CreateTarget(overdueTarget)
	require.NoError(t, err)

	active, overdue, err := db.GetTargetCounts()
	require.NoError(t, err)
	assert.Equal(t, 3, active)
	assert.Equal(t, 1, overdue)
}

// ── UnsnoozeExpiredTargets ───────────────────────────────────────────────────

func TestUnsnoozeExpiredTargets(t *testing.T) {
	db := openTestDB(t)

	expired := makeTarget("Expired snooze", "snoozed", "medium")
	expired.SnoozeUntil = "2020-01-01"
	_, err := db.CreateTarget(expired)
	require.NoError(t, err)

	future := makeTarget("Future snooze", "snoozed", "medium")
	future.SnoozeUntil = "2099-12-31"
	_, err = db.CreateTarget(future)
	require.NoError(t, err)

	n, err := db.UnsnoozeExpiredTargets()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, 1)

	all, err := db.GetTargets(TargetFilter{IncludeDone: true})
	require.NoError(t, err)
	statusByText := make(map[string]string)
	for _, tgt := range all {
		statusByText[tgt.Text] = tgt.Status
	}
	assert.Equal(t, "todo", statusByText["Expired snooze"])
	assert.Equal(t, "snoozed", statusByText["Future snooze"])
}

// ── GetTargetsForBriefing ────────────────────────────────────────────────────

func TestGetTargetsForBriefing(t *testing.T) {
	db := openTestDB(t)

	_, err := db.CreateTarget(makeTarget("Todo", "todo", "high"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("InProgress", "in_progress", "medium"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Blocked", "blocked", "low"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Done", "done", "high"))
	require.NoError(t, err)
	_, err = db.CreateTarget(makeTarget("Snoozed", "snoozed", "high"))
	require.NoError(t, err)

	targets, err := db.GetTargetsForBriefing()
	require.NoError(t, err)
	assert.Len(t, targets, 3)
	// Should be ordered by level (all day) then priority.
	assert.Equal(t, "Todo", targets[0].Text)
	assert.Equal(t, "InProgress", targets[1].Text)
	assert.Equal(t, "Blocked", targets[2].Text)
}

// ── Migration v67: v65→v67 on a fixture DB ───────────────────────────────────

// TestUpdateTargetStatus_CascadeFailureSurfaces guards the H1 fix: the
// INBOX-02 cascade (closing a target resolves its pending target_due inbox
// item) must not be fire-and-forget. When the cascade UPDATE fails, the
// caller gets an error carrying the target id — while the status change
// itself, which persisted before the cascade ran, stays in place.
func TestUpdateTargetStatus_CascadeFailureSurfaces(t *testing.T) {
	db := openTestDB(t)

	id, err := db.CreateTarget(makeTarget("Cascade me", "todo", "high"))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO inbox_items
		(channel_id, message_ts, sender_user_id, trigger_type, snippet, target_id, item_class)
		VALUES (?, '1', '', 'target_due', 'Cascade me', ?, 'actionable')`,
		fmt.Sprintf("target:%d", id), id)
	require.NoError(t, err)

	// Simulate a cascade failure via a trigger on the resolve UPDATE.
	_, err = db.Exec(`CREATE TRIGGER fail_resolve BEFORE UPDATE ON inbox_items
		WHEN NEW.resolved_reason = 'target_closed'
		BEGIN SELECT RAISE(ABORT, 'simulated cascade failure'); END`)
	require.NoError(t, err)

	err = db.UpdateTargetStatus(int(id), "done")
	require.Error(t, err, "cascade failure must surface, not be swallowed")
	assert.Contains(t, err.Error(), "resolving target_due inbox items")
	assert.Contains(t, err.Error(), fmt.Sprintf("target %d", id))

	// The status update itself persisted before the cascade ran.
	got, gErr := db.GetTargetByID(int(id))
	require.NoError(t, gErr)
	assert.Equal(t, "done", got.Status)
	// The inbox item is untouched (the failed UPDATE rolled back).
	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM inbox_items WHERE target_id = ?`, id).Scan(&status))
	assert.Equal(t, "pending", status)
}

// failingQuerier runs every statement on q except the one whose text holds
// fail: that UPDATE answers err, that read a row whose Scan fails.
type failingQuerier struct {
	q    targetsQuerier
	fail string
	err  error
}

func (f failingQuerier) QueryRow(query string, args ...any) *sql.Row {
	if strings.Contains(query, f.fail) {
		return f.q.QueryRow(`SELECT parent_id FROM no_such_table WHERE id = ?`, args...)
	}
	return f.q.QueryRow(query, args...)
}

func (f failingQuerier) Exec(query string, args ...any) (sql.Result, error) {
	if strings.Contains(query, f.fail) {
		return nil, f.err
	}
	return f.q.Exec(query, args...)
}

// A failed own-progress UPDATE is returned (the auto-commit status write stays), not dropped.
func TestSetTargetStatusOn_ReturnsProgressError(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	leaf := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "leaf")
	boom := errors.New("disk said no")

	err := setTargetStatusOn(failingQuerier{q: d, fail: "SET progress = ?", err: boom}, int(leaf), "done", ActorOwner, nil)

	require.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "after the status change")
	assert.Equal(t, "done", targetStatus(t, d, leaf))
}

// A failed parent_id read is returned (the parent's progress is not
// recomputed, so it is stale), not dropped.
func TestSetTargetStatusOn_ReturnsParentReadError(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	parent := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "parent")
	leaf := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{Int64: parent, Valid: true}, "leaf")

	err := setTargetStatusOn(failingQuerier{q: d, fail: "SELECT parent_id FROM targets"}, int(leaf), "done", ActorOwner, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no_such_table")
	assert.Contains(t, err.Error(), "parent failed, so its progress was not recomputed")
	assert.Equal(t, "done", targetStatus(t, d, leaf))
}

// A target with no row reads no parent: still no error, as before.
func TestSetTargetStatusOn_MissingTargetIsNoParentReadError(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, setTargetStatusOn(d, 987654, "done", ActorOwner, nil))
}
