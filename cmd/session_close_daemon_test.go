package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
)

// A phone close removes the session's pushed worktree and keeps nothing.
func TestDaemonSessionClose_RemovesPushedWork(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	run := daemonSessionClose(f.database, filepath.Join(f.base, "watchtower.db"))

	res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.NoError(t, err)
	assert.NotNil(t, res.Kept)
	assert.Empty(t, res.Kept)
	assert.NotEmpty(t, res.Summary)
	assert.NoDirExists(t, root)
}

// Uncommitted work is kept, by its reason; the worktree stays.
func TestDaemonSessionClose_KeepsUncommittedWork(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	require.NoError(t, os.WriteFile(filepath.Join(root, "draft.txt"), []byte("wip"), 0o600))
	run := daemonSessionClose(f.database, filepath.Join(f.base, "watchtower.db"))

	res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.NoError(t, err)
	require.NotEmpty(t, res.Kept)
	assert.Equal(t, "worktree", res.Kept[0].Kind)
	assert.Equal(t, filepath.Base(root), res.Kept[0].Name)
	assert.NotEmpty(t, res.Kept[0].Reason)
	assert.DirExists(t, root)
}
