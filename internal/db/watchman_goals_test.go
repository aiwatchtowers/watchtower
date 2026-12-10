package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plantGoal writes target id's goal with one criterion and its event.
func plantGoal(t *testing.T, d *DB, target int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'ship it', '2026-12-10T09:00:00Z', 'owner_ui')`, target)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO watchman_criteria (target_id, pos, text) VALUES (?, 0, 'tests pass')`, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, by) VALUES (?, ?, '2026-12-10T09:00:00Z', 'open', 'owner_edit')`, target, id)
	require.NoError(t, err)
}

func TestMigration00224_UpDown(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, wb, "board item")
	plantGoal(t, d, target)
	_, err := d.Exec(`INSERT INTO watchman_takebacks (session_id, scope, ref_id, armed_by, taken_at) VALUES (1, 'session', 1, 'cli', 'x')`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE watchman_goals SET updated_by = 'cli'`)
	require.Error(t, err, "an unknown writer is refused")

	const tables = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'
		AND name IN ('watchman_goals','watchman_criteria','watchman_criterion_events','watchman_takebacks')`
	assert.Equal(t, 4, countRows(t, d, tables))
	require.NoError(t, gooseDownTo(d.DB, "migrations", 222))
	assert.Zero(t, countRows(t, d, tables))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM targets WHERE id = ?`, target), "the target stays")
	require.NoError(t, gooseUpTo(d.DB, "migrations", 224))
	assert.Equal(t, 4, countRows(t, d, tables))
}

func TestGoalCascadeOnTargetDelete(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	gone := insertWorkbenchTargetRow(t, d, wb, "gone")
	kept := insertWorkbenchTargetRow(t, d, wb, "kept")
	plantGoal(t, d, gone)
	plantGoal(t, d, kept)
	require.NoError(t, d.DeleteTarget(int(gone)))
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_goals WHERE target_id = ?`, gone))
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_criteria WHERE target_id = ?`, gone))
	// The events carry no FK: the upkeep's prune takes them, and only them.
	n, err := d.PruneWatchmanCriterionEvents()
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_criterion_events WHERE target_id = ?`, kept))
}

func TestPruneWatchmanTakebacks(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for id, age := range map[int64]time.Duration{1: WatchmanTakebackKeep, 2: WatchmanTakebackKeep + time.Nanosecond} {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return SaveWatchmanTakebackTx(tx, id, WatchmanTakeback{Scope: "session", RefID: id, ArmedBy: "cli", TakenAt: now.Add(-age)})
		}))
	}
	n, err := d.PruneWatchmanTakebacks(now)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_takebacks WHERE session_id = 1`))
}
