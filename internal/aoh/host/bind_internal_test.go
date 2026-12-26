package host

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The hub dir's link binds to the first workspace whose runner starts;
// another workspace under the same link is refused, a new link binds
// afresh, and a damaged binding refuses (fail closed).
func TestAOHRunnerBindsToOneWorkspace(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, bindWorkspace(dir, "peer/l1", "ws-a"))
	require.NoError(t, bindWorkspace(dir, "peer/l1", "ws-a"), "a restart of the same workspace")
	require.ErrorIs(t, bindWorkspace(dir, "peer/l1", "ws-b"), ErrOtherWorkspace)
	require.NoError(t, bindWorkspace(dir, "peer/l2", "ws-b"), "a new link binds afresh")
	require.ErrorIs(t, bindWorkspace(dir, "peer/l2", "ws-a"), ErrOtherWorkspace)
	require.NoError(t, bindWorkspace(dir, "peer/l2", ""), "unbound (tests)")

	require.NoError(t, os.WriteFile(filepath.Join(dir, BindFileName), []byte("{"), 0o600))
	require.Error(t, bindWorkspace(dir, "peer/l2", "ws-b"), "damaged: refused")
}

// TestAOHWorkspaceCheckWritesNothing: the daemon's check before the
// journal setup never binds; only New (after that setup) does.
func TestAOHWorkspaceCheckWritesNothing(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, CheckWorkspace(dir, "z1", "ws-a"))
	_, err := os.Stat(filepath.Join(dir, BindFileName))
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NoError(t, bindWorkspace(dir, "z1", "ws-a"))
	require.NoError(t, CheckWorkspace(dir, "z1", "ws-a"))
	require.ErrorIs(t, CheckWorkspace(dir, "z1", "ws-b"), ErrOtherWorkspace)
	require.NoError(t, CheckWorkspace(dir, "z2", "ws-b"), "a new link is free")
}
