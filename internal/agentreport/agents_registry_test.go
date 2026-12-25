package agentreport

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
)

// A session of any agent but Claude is found by the agent session ledger, so
// its report reads the folder it ran in, not the workbench folder.
func TestSessionFolder_LedgerAgentInAnotherFolder(t *testing.T) {
	d, wb := buildDB(t)
	folder := filepath.Join(t.TempDir(), "side")
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 9, 'owner', 'side')`, wb, folder)
	require.NoError(t, err)
	folderID, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, workbench_folder_id)
		VALUES (?, 'opencode', 'T', ?, 'ses_1', ?)`, wb, folder, folderID)
	require.NoError(t, err)

	got, err := sessionFolder(d.DB, wb, agentlogdb.AgentReportSession{SessionUUID: "ses_1", Agent: "opencode"})
	require.NoError(t, err)
	assert.Equal(t, folder, got)
}

// The refused agent filter names every registered agent.
func TestHistory_UnknownAgentNamesTheChoices(t *testing.T) {
	d, wb := buildDB(t)
	_, err := BuildHistory(d.DB, d.al, wb, "day", "gemini", time.Now(), time.UTC)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "("+FilterChoices()+")")
}
