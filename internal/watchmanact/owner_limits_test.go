package watchmanact

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func TestAddOwnerLimit_ExistingIsNotCreated(t *testing.T) {
	ws, d := t.TempDir(), db.OpenTestDB(t)
	id, created, err := AddOwnerLimit(context.Background(), ws, d, "command", "terraform apply", "cli")
	require.NoError(t, err)
	assert.True(t, created)
	again, created, err := AddOwnerLimit(context.Background(), ws, d, "command", " terraform apply ", "chat")
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, id, again)
	rows, err := d.WatchmanExtraLimits()
	require.NoError(t, err)
	assert.Equal(t, []db.WatchmanExtraLimit{{ID: id, Kind: "command", Pattern: "terraform apply", AddedVia: "cli"}}, rows)
}

func TestAddOwnerLimit_RecordsVia(t *testing.T) {
	ws, d := t.TempDir(), db.OpenTestDB(t)
	_, _, err := AddOwnerLimit(context.Background(), ws, d, "tool", "create_jira_issue", "chat")
	require.NoError(t, err)
	rows, err := d.WatchmanExtraLimits()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "chat", rows[0].AddedVia)
	raw, err := os.ReadFile(SidecarPath(ws))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "create_jira_issue", "the guard's sidecar carries it")
}

func TestAddOwnerLimit_RefusesBadPattern(t *testing.T) {
	ws, d := t.TempDir(), db.OpenTestDB(t)
	_, _, err := AddOwnerLimit(context.Background(), ws, d, "tool", "two words", "chat")
	require.Error(t, err)
	rows, err := d.WatchmanExtraLimits()
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestAddOwnerLimit_SidecarFailureKeepsLimit(t *testing.T) {
	// A workspace folder that is not there: the sidecar cannot be locked.
	ws, d := filepath.Join(t.TempDir(), "file"), db.OpenTestDB(t)
	require.NoError(t, os.WriteFile(ws, nil, 0o600))
	var warning *SidecarWarning
	id, created, err := AddOwnerLimit(context.Background(), ws, d, "command", "terraform apply", "chat")
	require.ErrorAs(t, err, &warning)
	assert.True(t, created)
	rows, err := d.WatchmanExtraLimits()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, id, rows[0].ID)

	removed, err := RemoveOwnerLimit(context.Background(), ws, d, id)
	require.ErrorAs(t, err, &warning)
	assert.True(t, removed)
	rows, err = d.WatchmanExtraLimits()
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestRemoveOwnerLimit_RewritesSidecar(t *testing.T) {
	ws, d := t.TempDir(), db.OpenTestDB(t)
	id, _, err := AddOwnerLimit(context.Background(), ws, d, "command", "terraform apply", "cli")
	require.NoError(t, err)
	removed, err := RemoveOwnerLimit(context.Background(), ws, d, id)
	require.NoError(t, err)
	assert.True(t, removed)
	raw, err := os.ReadFile(SidecarPath(ws))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "terraform")
	removed, err = RemoveOwnerLimit(context.Background(), ws, d, id)
	require.NoError(t, err)
	assert.False(t, removed)
}
