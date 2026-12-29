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
	assert.Equal(t, []string{"blocked_who", "blocked_step"}, setBlockColumns(t, raw, 1))
	tcExec(t, raw, `UPDATE targets SET status = 'todo' WHERE id = 1`)
	assert.Empty(t, setBlockColumns(t, raw, 1), "the trigger of 00259 is back")
	require.NoError(t, gooseUpTo(raw, "migrations", 281))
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
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.SetTargetPlanHoldTx(tx, id, step) }))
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
		if err := d.SetTargetPlanHoldTx(tx, plan, &TargetBlock{Who: "task", On: agent, Step: "s", Why: "w"}); err != nil {
			return err
		}
		return d.SetTargetBlockTx(tx, agent, &TargetBlock{Who: "outside", Step: "s", Why: "w"})
	}))
	ids, err := d.HeldLeavesAfter(context.Background(), 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []int64{agent}, ids)
}
