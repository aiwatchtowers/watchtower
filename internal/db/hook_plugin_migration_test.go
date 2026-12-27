package db

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 00271 adds both columns empty: a folder heard before the upgrade is not
// copied into the plugin's mark. A failure between its two ADD COLUMNs leaves
// the table and the version as they were, and the next open runs it whole.
func TestMigration00271_AddsTheMarkAndTheHeldPrompt(t *testing.T) {
	t.Parallel()
	d, err := Open(filepath.Join(t.TempDir(), "hook-plugin-cycle.db"))
	require.NoError(t, err)
	defer d.Close()
	id := newAgentStateRow(t, d, newTestWorkbench(t, d), "claude", agentStateUUID)
	require.NoError(t, gooseDownTo(d.DB, "migrations", 270))
	version := func() (v int) {
		require.NoError(t, d.QueryRow(`SELECT MAX(version_id) FROM goose_db_version WHERE is_applied`).Scan(&v))
		return v
	}
	before := version()
	require.Less(t, before, 271)
	cols := columnNames(t, d.DB, "terminal_sessions")
	assert.False(t, cols["hook_plugin_at"] || cols["held_prompt"], "Down kept a column")
	_, err = d.Exec(`UPDATE terminal_sessions SET agent_cwd = '/tmp/acme', agent_cwd_at = '2026-12-26T10:00:00.000Z' WHERE id = ?`, id)
	require.NoError(t, err)

	_, err = d.Exec(`ALTER TABLE terminal_sessions ADD COLUMN held_prompt TEXT`) // the second ADD COLUMN fails on it
	require.NoError(t, err)
	require.Error(t, gooseUp(d.DB, "migrations"))
	assert.False(t, columnNames(t, d.DB, "terminal_sessions")["hook_plugin_at"], "the first ADD COLUMN stayed")
	assert.Equal(t, before, version())

	_, err = d.Exec(`ALTER TABLE terminal_sessions DROP COLUMN held_prompt`)
	require.NoError(t, err)
	require.NoError(t, gooseUp(d.DB, "migrations"))
	var cwdAt string
	var empty bool
	require.NoError(t, d.QueryRow(`SELECT agent_cwd_at, hook_plugin_at IS NULL AND held_prompt IS NULL
		FROM terminal_sessions WHERE id = ?`, id).Scan(&cwdAt, &empty))
	assert.Equal(t, "2026-12-26T10:00:00.000Z", cwdAt)
	assert.True(t, empty, "no backfill")
}
