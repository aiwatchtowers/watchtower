package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func spareDir(t *testing.T, repo string) string {
	t.Helper()
	return filepath.Join(top(t, repo), ".claude", "worktrees", SpareName(spareWB))
}

// An unlocked spare whose HEAD is a commit no other ref holds is kept:
// removing it would lose the commit. Detached, it is no longer the spare at
// all (a foreign tree), and kept as one.
func TestSPARE_RepairKeepsAHeadFoundNowhereElse(t *testing.T) {
	for _, detach := range []bool{false, true} {
		repo := newRepo(t)
		f := newSpareFixture(t, repo, false)
		dir := spareDir(t, repo)
		commit(t, dir, "own.txt", "x\n", "own")
		own := gitIn(t, dir, "rev-parse", "HEAD")
		if detach {
			gitIn(t, dir, "checkout", "-q", "--detach")
			gitIn(t, repo, "branch", "-D", "-f", "wt/"+SpareName(spareWB))
		}
		err := RepairSpare(context.Background(), f.options(), spareWB, nil)
		if detach {
			require.ErrorIs(t, err, ErrSpareForeign)
		} else {
			require.ErrorIs(t, err, ErrSpareDirty)
		}
		assert.DirExists(t, dir)
		assert.Equal(t, own, gitIn(t, dir, "rev-parse", "HEAD"))
	}
}

// DeleteSpare: a ready-locked path checked out detached on its own commit is
// not the spare (a lock is not ownership): it stays with its commit, named in
// a note, while the spare's own reachable branch goes.
func TestSPARE_DeleteKeepsADetachedTreeAtTheSparePath(t *testing.T) {
	repo := newRepo(t)
	f := newSpareFixture(t, repo, true)
	dir := spareDir(t, repo)
	gitIn(t, dir, "checkout", "-q", "--detach")
	commit(t, dir, "own.txt", "x\n", "own")
	own := gitIn(t, dir, "rev-parse", "HEAD")

	got := DeleteSpare(context.Background(), f.options(), spareWB, nil)
	assert.Empty(t, got.Kept)
	require.Len(t, got.Notes, 1)
	assert.DirExists(t, dir)
	assert.Equal(t, own, gitIn(t, dir, "rev-parse", "HEAD"))
	assert.Empty(t, gitIn(t, repo, "branch", "--list", "wt/"+SpareName(spareWB)), "its own branch, reachable and unheld, goes")
}

// DeleteSpare of a repository whose git cannot be found says so.
func TestSPARE_DeleteSaysWhenGitIsMissing(t *testing.T) {
	repo := newRepo(t)
	got := DeleteSpare(context.Background(), Options{Folder: repo, Locate: func() (string, bool) { return "", false }}, spareWB, nil)
	require.Len(t, got.Notes, 1)
	assert.Contains(t, got.Notes[0], "git is not available")
	// A folder that is no repository is silent.
	got = DeleteSpare(context.Background(), Options{Folder: t.TempDir(), Locate: func() (string, bool) { return "", false }}, spareWB, nil)
	assert.Empty(t, got.Notes)
}

// A folder the walk to the root cannot look through is not "no repository".
func TestSPARE_DeleteNotesAFolderItCannotLookIn(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	require.NoError(t, os.Mkdir(sub, 0o755))
	require.NoError(t, os.Chmod(base, 0o000))
	t.Cleanup(func() { _ = os.Chmod(base, 0o755) })
	if _, err := os.Lstat(filepath.Join(sub, ".git")); err == nil || os.IsNotExist(err) {
		t.Skip("permissions are not enforced here")
	}
	got := DeleteSpare(context.Background(), Options{Folder: sub}, spareWB, nil)
	require.Len(t, got.Notes, 1)
	assert.Contains(t, got.Notes[0], "could not be checked")
}
