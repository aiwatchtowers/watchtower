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
	for agent, uuid := range map[string]string{openCode: "ses_1", agy: "00000000-0000-0000-0000-000000000001"} {
		d, wb := buildDB(t)
		folder := filepath.Join(t.TempDir(), "side")
		res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 9, 'owner', 'side')`, wb, folder)
		require.NoError(t, err)
		folderID, err := res.LastInsertId()
		require.NoError(t, err)
		_, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, workbench_folder_id)
			VALUES (?, ?, 'T', ?, ?, ?)`, wb, agent, folder, uuid, folderID)
		require.NoError(t, err)

		got, err := sessionFolder(d.DB, wb, agentlogdb.AgentReportSession{SessionUUID: uuid, Agent: agent})
		require.NoError(t, err)
		assert.Equal(t, folder, got, agent)
	}
}

// The refused agent filter names every registered agent.
func TestHistory_UnknownAgentNamesTheChoices(t *testing.T) {
	d, wb := buildDB(t)
	_, err := BuildHistory(d.DB, d.al, wb, "day", "gemini", time.Now(), time.UTC)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be "+AgentChoices()+")")
}

// ledgerRow is one OpenCode terminal session of workbench wb on conversation
// uuid, in a folder of its own.
func ledgerRow(t *testing.T, d testDBs, wb int64, uuid, name string) (id int64, folder string) {
	t.Helper()
	folder = filepath.Join(t.TempDir(), name)
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, (SELECT COUNT(*) + 9 FROM workbench_folders), 'owner', ?)`, wb, folder, name)
	require.NoError(t, err)
	folderID, err := res.LastInsertId()
	require.NoError(t, err)
	res, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, workbench_folder_id)
		VALUES (?, 'opencode', 'T', ?, ?, ?)`, wb, folder, uuid, folderID)
	require.NoError(t, err)
	id, err = res.LastInsertId()
	require.NoError(t, err)
	return id, folder
}

// One conversation on rows of two workbenches: each report reads the folder of
// its own workbench's row, not of the oldest row of any.
func TestSessionFolder_ReadsItsOwnWorkbenchRow(t *testing.T) {
	d, wb := buildDB(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	_, theirs := ledgerRow(t, d, other, "ses_1", "theirs")
	_, ours := ledgerRow(t, d, wb, "ses_1", "ours")
	s := agentlogdb.AgentReportSession{SessionUUID: "ses_1", Agent: "opencode"}

	got, err := sessionFolder(d.DB, wb, s)
	require.NoError(t, err)
	assert.Equal(t, ours, got)
	got, err = sessionFolder(d.DB, other, s)
	require.NoError(t, err)
	assert.Equal(t, theirs, got)
}

// Two rows of one workbench on one conversation: the oldest wins, as the
// conversation started in its folder. A row being deleted is passed over, and
// with none left the workbench folder is read.
func TestSessionFolder_OldestLiveRowWins(t *testing.T) {
	d, wb := buildDB(t)
	first, started := ledgerRow(t, d, wb, "ses_1", "started")
	second, resumed := ledgerRow(t, d, wb, "ses_1", "resumed")
	s := agentlogdb.AgentReportSession{SessionUUID: "ses_1", Agent: "opencode"}
	folder := func() string {
		got, err := sessionFolder(d.DB, wb, s)
		require.NoError(t, err)
		return got
	}
	deleting := func(id int64) {
		_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-10-01T00:00:00Z' WHERE id = ?`, id)
		require.NoError(t, err)
	}

	assert.Equal(t, started, folder())
	deleting(first)
	assert.Equal(t, resumed, folder())
	deleting(second)
	w, err := d.GetWorkbench(wb)
	require.NoError(t, err)
	assert.Equal(t, w.FolderPath, folder())
}

// An older terminal that switched to the conversation later does not win over
// the one it started in.
func TestSessionFolder_LaterSwitchDoesNotWin(t *testing.T) {
	d, wb := buildDB(t)
	older, _ := ledgerRow(t, d, wb, "ses_0", "older")
	_, started := ledgerRow(t, d, wb, "ses_1", "started")
	_, err := d.Exec(`UPDATE terminal_session_agent_sessions SET first_seen_at = '2026-10-01T00:00:00Z'`)
	require.NoError(t, err)
	switched, err := d.SwitchTerminalAgentSessionID(older, wb, "ses_1")
	require.NoError(t, err)
	require.True(t, switched)

	got, err := sessionFolder(d.DB, wb, agentlogdb.AgentReportSession{SessionUUID: "ses_1", Agent: "opencode"})
	require.NoError(t, err)
	assert.Equal(t, started, got)
}
