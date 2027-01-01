package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The check-in default goes from 2h to 30m (spec 2026-12-29 D11): the waiting
// goals of a workbench that never chose an interval come forward, a chosen
// interval and a slot in flight stay, and so does a due time nearer than the
// new interval.
func TestMigration280_MovesOnlyUnsetWorkbenches(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 279)
	tcExec(t, raw, `INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme'), (2, 'example', '/tmp/example')`)
	tcExec(t, raw, `INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES
		(1, 'auto_merge', 'off', '2026-12-10T09:00:00Z'), (2, 'checkin_every', '2h', '2026-12-10T09:00:00Z')`)

	before := time.Now().UTC().Truncate(time.Second)
	far, near := wmTime(before.Add(2*time.Hour)), wmTime(before.Add(5*time.Minute))
	const (
		unset, chosen, inFlight, soon, idle = 11, 12, 13, 14, 15
	)
	for _, g := range []struct {
		id, wb    int
		due, slot any
	}{
		{unset, 1, far, nil},
		{chosen, 2, far, nil},
		{inFlight, 1, far, near},
		{soon, 1, near, nil},
		{idle, 1, nil, nil},
	} {
		tcExec(t, raw, `INSERT INTO targets (id, text, project_id, period_start, period_end) VALUES (?, 'task', ?, '2026-12-10', '2026-12-10')`, g.id, g.wb)
		tcExec(t, raw, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, checkin_due_at, checkin_slot)
			VALUES (?, 'ship it', '2026-12-10T09:00:00Z', 'owner_ui', ?, ?)`, g.id, g.due, g.slot)
	}
	due := func(id int) string {
		var got string
		require.NoError(t, raw.QueryRow(`SELECT COALESCE(checkin_due_at, '') FROM watchman_goals WHERE target_id = ?`, id).Scan(&got))
		return got
	}

	applyNextMigration(t, raw)
	moved := due(unset)
	assert.GreaterOrEqual(t, moved, wmTime(before.Add(30*time.Minute)))
	assert.LessOrEqual(t, moved, wmTime(time.Now().Add(30*time.Minute)))
	assert.Equal(t, far, due(chosen), "a chosen interval is the owner's")
	assert.Equal(t, far, due(inFlight), "the lease of a slot in flight is its claimer's")
	assert.Equal(t, near, due(soon), "never later than it was")
	assert.Empty(t, due(idle))

	var empty int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM watchman_goals WHERE checkin_digest = '' AND checkin_pr_seen = ''`).Scan(&empty))
	assert.Equal(t, 5, empty)

	require.NoError(t, gooseDown(raw, "migrations"))
	var left int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('watchman_goals') WHERE name IN ('checkin_digest', 'checkin_pr_seen')`).Scan(&left))
	assert.Zero(t, left)
	assert.Equal(t, moved, due(unset))
}
