package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJiraFieldRefetch_MigrationMarksExistingRowsOnly: 00213 marks the
// jira_sync_state rows that exist when it runs as pending, cursor 0; a
// project row written after it (its first sync already stores every field)
// is not pending.
func TestJiraFieldRefetch_MigrationMarksExistingRowsOnly(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 212))
	_, err = raw.Exec(`INSERT INTO jira_accounts (id, cloud_id, site_url, site_name) VALUES (1, 'c', 'https://acme.example.com', 'acme')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO jira_sync_state (account_id, project_key, last_synced_at) VALUES (1, 'OLD', '2026-01-01T00:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, gooseUpTo(raw, "migrations", 213))

	var pending, after int64
	require.NoError(t, raw.QueryRow(`SELECT fields_refetch_pending, fields_refetch_after_id FROM jira_sync_state
		WHERE account_id = 1 AND project_key = 'OLD'`).Scan(&pending, &after))
	assert.Equal(t, int64(1), pending, "a row existing at migration time is pending")
	assert.Equal(t, int64(0), after)

	d := openTestDB(t)
	acct := SeedTestJiraAccount(t, d)
	require.NoError(t, d.UpdateJiraSyncState(acct, "NEW", "2026-01-02T00:00:00Z", 3))
	st, err := d.GetJiraSyncState(acct, "NEW")
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.False(t, st.FieldsRefetchPending, "a row written after the migration is not pending")
	assert.Zero(t, st.FieldsRefetchAfterID)
}

// seedRefetchProject makes projectKey a selected (or not) board's project on
// acct with a pending refetch row.
func seedRefetchProject(t *testing.T, d *DB, acct int64, boardID int, projectKey string, selected bool) {
	t.Helper()
	require.NoError(t, d.UpsertJiraBoard(JiraBoard{AccountID: acct, ID: boardID, Name: projectKey, ProjectKey: projectKey, BoardType: "scrum", IsSelected: selected}))
	require.NoError(t, d.UpdateJiraSyncState(acct, projectKey, "2026-01-01T00:00:00Z", 1))
	_, err := d.Exec(`UPDATE jira_sync_state SET fields_refetch_pending = 1 WHERE account_id = ? AND project_key = ?`, acct, projectKey)
	require.NoError(t, err)
}

// TestJiraFieldRefetch_CursorAndFinish: the cursor moves, a finished project
// leaves the pending list, and a sync stamp keeps both columns.
func TestJiraFieldRefetch_CursorAndFinish(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	acct := SeedTestJiraAccount(t, d)
	seedRefetchProject(t, d, acct, 1, "ACME", true)

	pending, err := d.JiraFieldRefetchPending(acct)
	require.NoError(t, err)
	assert.Equal(t, []JiraFieldRefetch{{ProjectKey: "ACME", AfterID: 0}}, pending)

	require.NoError(t, d.SetJiraFieldRefetchCursor(acct, "ACME", 10123))
	require.NoError(t, d.UpdateJiraSyncState(acct, "ACME", "2026-01-03T00:00:00Z", 2))
	pending, err = d.JiraFieldRefetchPending(acct)
	require.NoError(t, err)
	assert.Equal(t, []JiraFieldRefetch{{ProjectKey: "ACME", AfterID: 10123}}, pending, "a sync stamp keeps the cursor")

	require.NoError(t, d.FinishJiraFieldRefetch(acct, "ACME"))
	pending, err = d.JiraFieldRefetchPending(acct)
	require.NoError(t, err)
	assert.Empty(t, pending)
	st, err := d.GetJiraSyncState(acct, "ACME")
	require.NoError(t, err)
	assert.False(t, st.FieldsRefetchPending)
	assert.Equal(t, "2026-01-03T00:00:00Z", st.LastSyncedAt, "finishing leaves the watermark alone")
}

// TestJiraFieldRefetch_PendingOnlyForSelectedBoards: a pending project whose
// board is deselected (or another account's) is not walked; selecting the
// board again brings it back with its cursor.
func TestJiraFieldRefetch_PendingOnlyForSelectedBoards(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	acct := SeedTestJiraAccount(t, d)
	other, err := d.CreateJiraAccount(JiraAccount{CloudID: "other-cloud", SiteURL: "https://other.example.com", SiteName: "Other"})
	require.NoError(t, err)
	seedRefetchProject(t, d, acct, 1, "ON", true)
	seedRefetchProject(t, d, acct, 2, "OFF", false)
	seedRefetchProject(t, d, other, 3, "ELSE", true)
	// The same project on a second selected board is still one row.
	require.NoError(t, d.UpsertJiraBoard(JiraBoard{AccountID: acct, ID: 4, Name: "ON 2", ProjectKey: "ON", BoardType: "kanban", IsSelected: true}))
	// Another account's board selecting OFF does not count for acct.
	require.NoError(t, d.UpsertJiraBoard(JiraBoard{AccountID: other, ID: 5, Name: "OFF", ProjectKey: "OFF", BoardType: "scrum", IsSelected: true}))
	require.NoError(t, d.SetJiraFieldRefetchCursor(acct, "OFF", 77))

	pending, err := d.JiraFieldRefetchPending(acct)
	require.NoError(t, err)
	assert.Equal(t, []JiraFieldRefetch{{ProjectKey: "ON"}}, pending)

	require.NoError(t, d.SetJiraBoardSelected(acct, 2, true))
	pending, err = d.JiraFieldRefetchPending(acct)
	require.NoError(t, err)
	assert.Equal(t, []JiraFieldRefetch{{ProjectKey: "OFF", AfterID: 77}, {ProjectKey: "ON"}}, pending)
}

// TestUpdateJiraIssueCustomFields_UpdatesOnlyExistingRows: only the two
// columns of rows that exist change; an unknown key inserts nothing.
func TestUpdateJiraIssueCustomFields_UpdatesOnlyExistingRows(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	acct := SeedTestJiraAccount(t, d)
	stored := JiraIssue{
		AccountID: acct, Key: "ACME-1", ID: "10001", ProjectKey: "ACME", Summary: "s",
		Status: "Open", StatusCategory: "todo", Priority: "High", AssigneeAccountID: "acc-1",
		UpdatedAt: "2026-01-01T00:00:00Z", SyncedAt: "2026-01-01T00:00:00Z",
		RawJSON: `{"id":"10001"}`, CustomFieldsJSON: `{"story_points":"3"}`,
	}
	require.NoError(t, d.UpsertJiraIssue(stored))

	n, err := d.UpdateJiraIssueCustomFields(acct, []JiraIssueFieldsUpdate{
		{Key: "ACME-1", CustomFieldsJSON: `{"Story Points":"3","Team":"Core"}`, RawJSON: `{"id":"10001","fields":{}}`},
		{Key: "ACME-404", CustomFieldsJSON: `{"Team":"Core"}`, RawJSON: `{}`},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	got, err := d.GetJiraIssue(acct, "ACME-1")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.JSONEq(t, `{"Story Points":"3","Team":"Core"}`, got.CustomFieldsJSON)
	assert.JSONEq(t, `{"id":"10001","fields":{}}`, got.RawJSON)
	want := stored
	want.CustomFieldsJSON, want.RawJSON = got.CustomFieldsJSON, got.RawJSON
	assert.Equal(t, want.UpdatedAt, got.UpdatedAt)
	assert.Equal(t, want.SyncedAt, got.SyncedAt)
	assert.Equal(t, want.Status, got.Status)
	assert.Equal(t, want.Priority, got.Priority)
	assert.Equal(t, want.AssigneeAccountID, got.AssigneeAccountID)
	assert.Equal(t, want.Summary, got.Summary)

	missing, err := d.GetJiraIssue(acct, "ACME-404")
	require.NoError(t, err)
	assert.Nil(t, missing, "an unknown key is never inserted")
}
