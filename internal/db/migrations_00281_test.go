package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A goal that exists at the update had its chat already: its start turn counts
// as done and its tasks as asked about, so no old goal is rewritten by itself.
// The rebuild keeps every row, the criteria that reference it included.
func TestMigration280_FillsEveryExistingRow(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 280)
	tcExec(t, raw, `INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	tcExec(t, raw, `INSERT INTO targets (id, text, project_id, period_start, period_end) VALUES
		(11, 'a', 1, '2026-12-10', '2026-12-10'), (12, 'b', 1, '2026-12-10', '2026-12-10')`)
	tcExec(t, raw, `INSERT INTO watchman_goals (target_id, goal, revision, updated_at, updated_by, checkin_due_at, checkin_digest) VALUES
		(11, 'ship it', 3, '2026-12-10T09:00:00Z', 'owner_ui', '2026-12-10T10:00:00Z', 'abc'),
		(12, 'fix it', 1, '2026-12-10T09:00:00Z', 'orchestrator', NULL, '')`)
	tcExec(t, raw, `INSERT INTO watchman_criteria (id, target_id, pos, text) VALUES (1, 11, 0, 'tests pass'), (2, 12, 0, 'merged')`)
	tcExec(t, raw, `INSERT INTO watchman_criterion_events (id, target_id, criterion_id, at, verdict, by) VALUES
		(7, 11, 1, '2026-12-10T09:00:00Z', 'open', 'owner_edit')`)

	count := func(q string) int {
		t.Helper()
		var n int
		require.NoError(t, raw.QueryRow(q).Scan(&n))
		return n
	}
	before := time.Now().UTC().Truncate(time.Second)
	applyNextMigration(t, raw)
	rows, err := raw.Query(`SELECT start_done_at, start_tasks_state FROM watchman_goals`)
	require.NoError(t, err)
	defer rows.Close()
	filled := 0
	for rows.Next() {
		var at, state string
		require.NoError(t, rows.Scan(&at, &state))
		done, err := time.Parse(time.RFC3339, at)
		require.NoError(t, err)
		assert.False(t, done.Before(before))
		assert.Equal(t, "closed", state)
		filled++
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	assert.Equal(t, 2, filled)
	assert.Equal(t, 2, count(`SELECT COUNT(*) FROM watchman_goals WHERE start_wrote_at = ''`), "no start turn wrote them")
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_goals WHERE target_id = 11 AND goal = 'ship it' AND revision = 3
		AND updated_by = 'owner_ui' AND checkin_due_at = '2026-12-10T10:00:00Z' AND checkin_digest = 'abc'`))
	assert.Equal(t, 2, count(`SELECT COUNT(*) FROM watchman_criteria`), "the rebuild cascades into nothing")
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_criterion_events WHERE id = 7 AND by = 'owner_edit'`))
	assert.Zero(t, count(`SELECT COUNT(*) FROM pragma_foreign_key_check`))

	// A goal written after the update has its start turn ahead, and the start
	// turn has a name of its own.
	tcExec(t, raw, `INSERT INTO targets (id, text, project_id, period_start, period_end) VALUES (13, 'c', 1, '2026-12-10', '2026-12-10')`)
	tcExec(t, raw, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (13, 'new', '2026-12-10T09:00:00Z', 'watchman_start')`)
	tcExec(t, raw, `INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, by) VALUES (13, 3, '2026-12-10T09:00:00Z', 'open', 'watchman_start')`)
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_goals WHERE target_id = 13 AND start_done_at = '' AND start_wrote_at = '' AND start_tasks_state = ''`))
	_, err = raw.Exec(`UPDATE watchman_goals SET start_tasks_state = 'other' WHERE target_id = 13`)
	require.Error(t, err)
	tcExec(t, raw, `DELETE FROM targets WHERE id = 12`)
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_criteria`), "a criterion still goes with its goal")

	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Zero(t, count(`SELECT COUNT(*) FROM pragma_table_info('watchman_goals') WHERE name LIKE 'start_%'`))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_goals WHERE target_id = 13 AND updated_by = 'orchestrator'`))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_criterion_events WHERE target_id = 13 AND by = 'judge'`), "never the owner's")
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_criteria`))
	assert.Zero(t, count(`SELECT COUNT(*) FROM pragma_foreign_key_check`))
}
