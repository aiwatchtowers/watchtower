package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Without the column (a database `watchman arm --check` opened unmigrated)
// nothing is accepted and nothing fails.
func TestProtectionAcceptedPaths_NoColumn(t *testing.T) {
	d, err := Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`ALTER TABLE workbench_folders DROP COLUMN protection_accepted_at`)
	require.NoError(t, err)
	paths, err := d.ProtectionAcceptedPaths(context.Background())
	require.NoError(t, err)
	assert.Empty(t, paths)
}

// Accepting a folder under another spelling finds its row, and the set
// answers for either spelling.
func TestSetProtectionAccepted_OtherCase(t *testing.T) {
	d, err := Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'app', '/Code/App')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT OR IGNORE INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (1, '/Code/App', 0, 'owner', 'App')`)
	require.NoError(t, err)
	require.NoError(t, d.SetProtectionAccepted(context.Background(), []string{"/code/app"}, true, time.Now()))
	paths, err := d.ProtectionAcceptedPaths(context.Background())
	require.NoError(t, err)
	assert.True(t, paths[ProtectionPathKey("/CODE/app")])
}
