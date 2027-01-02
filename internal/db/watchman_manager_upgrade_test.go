package db

import (
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mainBeforeWatchmanManager is main's last migration below the
// Watchman-manager ones (00278 to 00289).
const mainBeforeWatchmanManager = 277

func hasTableColumn(t *testing.T, d *sql.DB, table, column string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, d.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name = ?)`, table, column).Scan(&ok))
	return ok
}

// A database at main's version opens at the top: every Watchman-manager
// table and column is there, and main's own data stays.
func TestWatchmanManagerMigrations_FromMainsLastVersion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "wt.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	require.NoError(t, gooseUpTo(raw, "migrations", mainBeforeWatchmanManager))
	require.True(t, hasTableColumn(t, raw, "workbench_folders", "protection_accepted_at"))
	require.False(t, hasTableColumn(t, raw, "watchman_channel_cursors", "workbench_id"), "no Watchman-manager migration ran yet")
	tcExec(t, raw, `INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/code/acme')`)
	tcExec(t, raw, `INSERT INTO targets (id, text, period_start, period_end) VALUES (5, 'ship', '2026-01-01', '2026-01-01')`)
	tcExec(t, raw, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (5, 'ship it', '2026-01-01T00:00:00Z', 'owner_ui')`)
	tcExec(t, raw, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name, protection_accepted_at) VALUES (1, '/code/acme', 0, 'owner', 'acme', '2026-01-01T00:00:00Z')`)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	versions, err := embeddedMigrationVersions()
	require.NoError(t, err)
	var applied int
	require.NoError(t, d.QueryRow(`SELECT COUNT(DISTINCT version_id) FROM goose_db_version WHERE is_applied = 1 AND version_id > 0`).Scan(&applied))
	assert.Equal(t, len(versions), applied, "every embedded migration is applied")
	for table, columns := range map[string][]string{
		"watchman_channel_cursors": {"workbench_id"},
		"channel_posts":            {"from_watchman", "watchman_goal_id"},
		"watchman_goals":           {"checkin_digest", "checkin_pr_seen", "start_done_at", "start_wrote_at", "start_tasks_state", "plan_finished", "merge_cap"},
		"targets":                  {"blocked_by_plan", "blocked_plan_line"},
		"session_messages":         {"hold_reason", "failed_at"},
		"watchman_long_calls":      {"session_id"},
		"watchman_criterion_tasks": {"criterion_id", "target_id"},
		"watchman_criteria":        {"uncheckable", "rewrite_card_rev"},
		"terminal_sessions":        {"target_inherited", "start_prompt_sha256", "restarted_from"},
		"watchman_arming":          {"replaced_by_session_id"},
		"watchman_takebacks":       {"replaced"},
		"chat_taken_turns":         {"turn_id", "conversation_id"},
		"orchestrator_turns":       {"pick_dropped"},
	} {
		for _, c := range columns {
			assert.True(t, hasTableColumn(t, d.DB, table, c), "%s.%s", table, c)
		}
	}
	var goal, accepted string
	require.NoError(t, d.QueryRow(`SELECT goal FROM watchman_goals WHERE target_id = 5`).Scan(&goal))
	require.NoError(t, d.QueryRow(`SELECT protection_accepted_at FROM workbench_folders WHERE folder_path = '/code/acme'`).Scan(&accepted))
	assert.Equal(t, "ship it", goal)
	assert.Equal(t, "2026-01-01T00:00:00Z", accepted)
}

// A known limit, not repaired: before the merge with main the
// Watchman-manager migrations were numbered 00277 to 00288, one lower, and
// only dev builds of that branch ran them. goose compares numbers alone, so
// on such a file it takes main's 00277 for applied and runs the last one the
// file had once more under its new number. Most fail there and the file does
// not open; one that can run twice opens it without main's column.
func TestWatchmanManagerMigrations_OldNumbersAreNotRepaired(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		last int64 // the file's last migration under its old number
		err  string
	}{
		{"all twelve", 288, "chat_taken_turns already exists"},
		{"up to a trust seed", 278, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "wt.db")
			raw, err := sql.Open("sqlite3", path)
			require.NoError(t, err)
			raw.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = raw.Close() })
			// The same tables under the old numbers: one version lower and
			// without main's column.
			require.NoError(t, gooseUpTo(raw, "migrations", tc.last+1))
			tcExec(t, raw, `ALTER TABLE workbench_folders DROP COLUMN protection_accepted_at`)
			tcExec(t, raw, `DELETE FROM goose_db_version WHERE version_id > `+strconv.FormatInt(tc.last, 10))
			require.NoError(t, raw.Close())

			d, err := Open(path)
			if tc.err != "" {
				require.ErrorIs(t, err, ErrSchemaSetup)
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			t.Cleanup(func() { _ = d.Close() })
			assert.True(t, hasTableColumn(t, d.DB, "chat_taken_turns", "turn_id"))
			assert.False(t, hasTableColumn(t, d.DB, "workbench_folders", "protection_accepted_at"))
		})
	}
}
