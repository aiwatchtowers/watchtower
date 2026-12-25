package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every row counts, a delete-requested one too; a shell's row (no id) does
// not, and an unreadable table is an error, never "no ids".
func TestRowAgentSessionIDs(t *testing.T) {
	d := openTestDB(t)
	id := newAgentStateRow(t, d, newTestWorkbench(t, d), "claude", agentStateUUID)
	_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
		SELECT project_id, 'shell', 'sh', folder_path FROM terminal_sessions WHERE id = ?`, id)
	require.NoError(t, err)
	got, err := d.RowAgentSessionIDs()
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{agentStateUUID: true}, got)

	// An earlier conversation of the row counts until the row is deleted.
	const older = "00000000-0000-4000-8000-0000000000aa"
	_, err = d.Exec(`INSERT INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
		VALUES (?, ?, '2026-01-01T00:00:00Z')`, id, older)
	require.NoError(t, err)
	got, err = d.RowAgentSessionIDs()
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{agentStateUUID: true, older: true}, got)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, id)
	require.NoError(t, err)
	got, err = d.RowAgentSessionIDs()
	require.NoError(t, err)
	assert.Empty(t, got)

	require.NoError(t, d.Close())
	got, err = d.RowAgentSessionIDs()
	require.Error(t, err)
	assert.Nil(t, got)
}
