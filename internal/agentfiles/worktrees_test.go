package agentfiles

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorktreeRoots_OneListForARead(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	add := func() { git("worktree", "add", "-q", "--detach", filepath.Join(t.TempDir(), "wt")) }
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "i")
	add()

	ctx := WithOneWorktreeList(context.Background())
	// A list that was cut short says nothing: the next one asks again.
	over, cancel := context.WithCancel(ctx)
	cancel()
	assert.Empty(t, WorktreeRoots(over, repo))
	assert.Len(t, WorktreeRoots(ctx, repo), 1)
	add()
	assert.Len(t, WorktreeRoots(ctx, repo), 1, "git is asked once")
	// Nor does a failure of git's.
	late := filepath.Join(t.TempDir(), "late")
	assert.Empty(t, WorktreeRoots(ctx, late))
	require.NoError(t, os.Symlink(repo, late))
	assert.NotEmpty(t, WorktreeRoots(ctx, late), "asked again")
	assert.Len(t, WorktreeRoots(WithOneWorktreeList(ctx), repo), 2, "another read asks anew")
	assert.Len(t, WorktreeRoots(context.Background(), repo), 2)
	assert.Empty(t, WorktreeRoots(ctx, t.TempDir()), "another folder")
}
