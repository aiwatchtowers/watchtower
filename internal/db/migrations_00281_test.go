package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 00281 (#3950): targets.blocked_by_plan, the mark of a hold that
// comes from a plan's "Depends on" line.

func planFlag(t *testing.T, d *DB, id int64) (by bool) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT blocked_by_plan FROM targets WHERE id = ?`, id).Scan(&by))
	return by
}

func TestMigration281_StatusChangeClearsTheFlag(t *testing.T) {
	d := openTestDB(t)
	id := SeedTestWorkbenchTarget(t, d, newTestWorkbench(t, d), sql.NullInt64{}, "importer")
	setTargetStatusRaw(t, d, id, "blocked")
	storeBlock(t, d, id)
	tcExec(t, d.DB, `UPDATE targets SET blocked_by_plan = 1 WHERE id = ?`, id)

	setTargetStatusRaw(t, d, id, "blocked")
	assert.True(t, planFlag(t, d, id), "the same status written again keeps the hold")
	setTargetStatusRaw(t, d, id, "todo")
	assert.False(t, planFlag(t, d, id))
	assert.Empty(t, setBlockColumns(t, d.DB, id))

	tcExec(t, d.DB, `UPDATE targets SET blocked_by_plan = 1 WHERE id = ?`, id)
	setTargetStatusRaw(t, d, id, "in_progress")
	assert.False(t, planFlag(t, d, id), "a flag alone goes too")
}

func TestMigration281_OldRowsKeepAndDownRestoresTheTrigger(t *testing.T) {
	raw := openRawDBAtVersion(t, 277)
	tcExec(t, raw, `INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	tcExec(t, raw, `INSERT INTO targets (id, text, level, custom_label, period_start, period_end, source_type, project_id, status)
		VALUES (1, 'importer', 'custom', 'project', '2026-12-25', '2026-12-25', 'chat', 1, 'blocked')`)
	tcExec(t, raw, `UPDATE targets SET blocked_who = 'owner', blocked_step = 'Sign in' WHERE id = 1`)

	require.NoError(t, gooseUpTo(raw, "migrations", 281))
	var by int
	require.NoError(t, raw.QueryRow(`SELECT blocked_by_plan FROM targets WHERE id = 1`).Scan(&by))
	assert.Zero(t, by)
	assert.Equal(t, []string{"blocked_who", "blocked_step"}, setBlockColumns(t, raw, 1))

	require.NoError(t, gooseDownTo(raw, "migrations", 277))
	assert.False(t, columnNames(t, raw, "targets")["blocked_by_plan"])
	assert.False(t, columnNames(t, raw, "targets")["blocked_plan_line"])
	assert.Equal(t, []string{"blocked_who", "blocked_step"}, setBlockColumns(t, raw, 1))
	tcExec(t, raw, `UPDATE targets SET status = 'todo' WHERE id = 1`)
	assert.Empty(t, setBlockColumns(t, raw, 1), "the trigger of 00259 is back")
	require.NoError(t, gooseUpTo(raw, "migrations", 281))
}

// The line of a plan's hold outlives it only when the owner ended the hold: it
// is the mark that he released the task from that line. The end he makes of a
// block that is not the plan's leaves the mark with no line yet.
func TestMigration281_TheLineStaysOnlyAfterTheOwnersRelease(t *testing.T) {
	const line = "plan.md#5: 2"
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	held := func(t *testing.T) int64 {
		t.Helper()
		id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "importer")
		setTargetStatusRaw(t, d, id, "blocked")
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return d.SetTargetPlanHoldTx(tx, id, line, &TargetBlock{Who: "task", On: 7, Step: "Finish Task 2", At: &now})
		}))
		return id
	}
	move := func(t *testing.T, id int64, status string, actor any) {
		t.Helper()
		tcExec(t, d.DB, `UPDATE targets SET status = ?, status_actor = ? WHERE id = ?`, status, actor, id)
	}
	lineOf := func(t *testing.T, id int64) (l string) {
		t.Helper()
		require.NoError(t, d.QueryRow(`SELECT blocked_plan_line FROM targets WHERE id = ?`, id).Scan(&l))
		return l
	}
	for _, owner := range []any{"owner", nil} {
		id := held(t)
		move(t, id, "todo", owner)
		assert.Equal(t, line, lineOf(t, id), "the owner's move, actor %v", owner)
		assert.False(t, planFlag(t, d, id))
		move(t, id, "blocked", "agent")
		move(t, id, "todo", "agent")
		assert.Equal(t, line, lineOf(t, id), "an agent's own block changes nothing about the release")
		move(t, id, "blocked", owner)
		assert.Equal(t, line, lineOf(t, id), "his own block changes nothing about it either, actor %v", owner)
		move(t, id, "todo", owner)
		assert.Equal(t, PlanReleased, lineOf(t, id), "he took away a block that was not the plan's, actor %v", owner)

		id = held(t)
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return d.SetTargetBlockTx(tx, id, &TargetBlock{Who: "outside", Step: "Merge", At: &now})
		}))
		assert.Empty(t, lineOf(t, id), "another took the hold over")
		move(t, id, "todo", owner)
		assert.Equal(t, PlanReleased, lineOf(t, id), "actor %v", owner)

		id = held(t)
		move(t, id, "snoozed", owner)
		assert.Empty(t, lineOf(t, id), "a snooze is no release, actor %v", owner)
		move(t, id, "blocked", "agent")
		move(t, id, "snoozed", owner)
		assert.Empty(t, lineOf(t, id), "of another's block neither, actor %v", owner)

		tcExec(t, d.DB, `UPDATE targets SET intent = 'plan.md — Task 5' WHERE id = ?`, id)
		move(t, id, "blocked", "agent")
		move(t, id, "todo", owner)
		assert.Equal(t, PlanReleased+"plan.md — Task 5", lineOf(t, id), "actor %v", owner)
		move(t, id, "blocked", "agent")
		move(t, id, "snoozed", owner)
		assert.Equal(t, PlanReleased+"plan.md — Task 5", lineOf(t, id), "an earlier release stays, actor %v", owner)
	}
	for _, actor := range []string{"system", "agent"} {
		id := held(t)
		move(t, id, "todo", actor)
		assert.Empty(t, lineOf(t, id), "%s ended the hold", actor)
	}
}

// TestTargetBlock_OnlyThePlanHoldSetsTheFlag: every other write of the block
// takes the hold over, a new reason alone included.
func TestTargetBlock_OnlyThePlanHoldSetsTheFlag(t *testing.T) {
	d := openTestDB(t)
	id := SeedTestWorkbenchTarget(t, d, newTestWorkbench(t, d), sql.NullInt64{}, "importer")
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	step := &TargetBlock{Who: "task", On: 7, Step: "Finish Task 2", Why: "The plan says so", At: &now}
	hold := func() {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.SetTargetPlanHoldTx(tx, id, "plan.md#5: 2", step) }))
		require.True(t, planFlag(t, d, id))
	}
	for name, write := range map[string]func(tx *sql.Tx) error{
		"another block": func(tx *sql.Tx) error { return d.SetTargetBlockTx(tx, id, step) },
		"no block":      func(tx *sql.Tx) error { return d.SetTargetBlockTx(tx, id, nil) },
		"a new reason":  func(tx *sql.Tx) error { return d.SetTargetBlockWhyTx(tx, id, "Mine") },
	} {
		hold()
		require.NoError(t, d.WithTx(write), name)
		assert.False(t, planFlag(t, d, id), name)
	}
}

// TestTargetBlock_HeldLeavesLeaveOutPlanHolds: the pass over the holds agents
// and the owner set does not see the plan's.
func TestTargetBlock_HeldLeavesLeaveOutPlanHolds(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	plan, agent := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "plan"), SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "agent")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		if err := d.SetTargetPlanHoldTx(tx, plan, "plan.md#5: 2", &TargetBlock{Who: "task", On: agent, Step: "s", Why: "w"}); err != nil {
			return err
		}
		return d.SetTargetBlockTx(tx, agent, &TargetBlock{Who: "outside", Step: "s", Why: "w"})
	}))
	ids, err := d.HeldLeavesAfter(context.Background(), 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []int64{agent}, ids)
}
