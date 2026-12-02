package workbenchgit

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBranchWorktree_ChecksOutTheExistingBranch(t *testing.T) {
	dir := newRepo(t)
	res := BranchWorktree(context.Background(), Options{Folder: dir}, "feature")
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "br-feature"), res.Path)
	assert.Equal(t, "feature", strings.TrimSpace(gitIn(t, res.Path, "branch", "--show-current")))
	assert.Equal(t, OriginManual, WorktreeOrigin(dir, res.Path, "feature"), "never a session's own worktree")
	assert.Empty(t, strings.TrimSpace(gitIn(t, dir, "branch", "--list", "wt/*")), "no wt/ branch made")

	again := BranchWorktree(context.Background(), Options{Folder: dir}, "feature")
	assert.False(t, again.Created, "a branch checked out elsewhere is refused by git")
}

func TestBranchWorktree_TracksTheRemoteBranch(t *testing.T) {
	origin := newRepo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitIn(t, filepath.Dir(clone), "clone", "-q", origin, clone)
	res := BranchWorktree(context.Background(), Options{Folder: clone}, "feature")
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "feature", strings.TrimSpace(gitIn(t, res.Path, "branch", "--show-current")))
	assert.Equal(t, "origin/feature", strings.TrimSpace(gitIn(t, res.Path, "rev-parse", "--abbrev-ref", "feature@{upstream}")))
}

func TestBranchSlug(t *testing.T) {
	assert.Equal(t, "br-feature-x", BranchSlug("feature/X"))
	assert.Len(t, BranchSlug(strings.Repeat("a", 80)), maxSlug)
}
