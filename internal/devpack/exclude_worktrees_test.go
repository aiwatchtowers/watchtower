package devpack

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const goneLine = ".agents/acme.json"

// hiddenIn is a repository with a second worktree and goneLine hidden in both.
func hiddenIn(t *testing.T) (main, wt, exclude string) {
	t.Helper()
	main, wt = linkedWorktree(t)
	_, err := EnsureGitExclude(t.Context(), main, []string{goneLine})
	require.NoError(t, err)
	return main, wt, filepath.Join(main, ".git", "info", "exclude")
}

func atExcludeStep(t *testing.T, step string, do func()) {
	t.Helper()
	done := false
	excludeStep = func(s string) {
		if s == step && !done {
			done = true
			do()
		}
	}
	t.Cleanup(func() {
		excludeStep = func(string) {}
		assert.True(t, done, "the step was reached")
	})
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// An install in another worktree that makes its file while a removal here is
// under way keeps its line, whichever step the removal is at.
func TestRemoveGoneGitExclude_AnotherWorktreeInstallsMeanwhile(t *testing.T) {
	for _, step := range []string{excludeStepLock, excludeStepWrite} {
		t.Run(step, func(t *testing.T) {
			main, wt, exclude := hiddenIn(t)
			atExcludeStep(t, step, func() {
				file := filepath.Join(wt, filepath.FromSlash(goneLine))
				require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
				require.NoError(t, os.WriteFile(file, nil, 0o644))
			})
			require.NoError(t, RemoveGoneGitExclude(t.Context(), main, []string{goneLine}))
			assert.Contains(t, readText(t, exclude), "/"+goneLine+"\n")
		})
	}
}

// The owner makes a file of that name between the two looks, and our block
// never held its line: the second look adds none.
func TestRemoveGoneGitExclude_AddsNoLineItDidNotRemove(t *testing.T) {
	const theirs = ".agy/theirs.json"
	main, _, exclude := hiddenIn(t)
	atExcludeStep(t, excludeStepWrite, func() {
		for _, l := range []string{theirs, goneLine} {
			file := filepath.Join(main, filepath.FromSlash(l))
			require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
			require.NoError(t, os.WriteFile(file, nil, 0o644))
		}
	})
	require.NoError(t, RemoveGoneGitExclude(t.Context(), main, []string{theirs, goneLine}))
	assert.NotContains(t, readText(t, exclude), theirs)
	assert.Contains(t, readText(t, exclude), "/"+goneLine+"\n", "the line it did remove is back")
}

func TestRemoveGoneGitExclude(t *testing.T) {
	remove := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, RemoveGoneGitExclude(t.Context(), dir, []string{goneLine}))
	}
	t.Run("gone everywhere", func(t *testing.T) {
		_, wt, exclude := hiddenIn(t)
		remove(t, wt)
		assert.NotContains(t, readText(t, exclude), goneLine)
	})
	t.Run("the main worktree has it", func(t *testing.T) {
		main, wt, exclude := hiddenIn(t)
		file := filepath.Join(main, filepath.FromSlash(goneLine))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
		require.NoError(t, os.WriteFile(file, nil, 0o644))
		remove(t, wt)
		assert.Contains(t, readText(t, exclude), goneLine)
	})
	t.Run("the other worktree is deleted", func(t *testing.T) {
		main, wt, exclude := hiddenIn(t)
		require.NoError(t, os.RemoveAll(wt))
		remove(t, main)
		assert.NotContains(t, readText(t, exclude), goneLine)
	})
	t.Run("the worktrees cannot be listed", func(t *testing.T) {
		main, _, exclude := hiddenIn(t)
		admins := filepath.Join(main, ".git", "worktrees")
		require.NoError(t, os.RemoveAll(admins))
		require.NoError(t, os.WriteFile(admins, nil, 0o644))
		remove(t, main)
		assert.Contains(t, readText(t, exclude), goneLine)
	})
	t.Run("outside a repository", func(t *testing.T) { remove(t, t.TempDir()) })
}

// A place in a worktree below its top, through a link and a relative backlink.
func TestOtherWorktrees(t *testing.T) {
	main, wt := linkedWorktree(t)
	admin := filepath.Join(main, ".git", "worktrees", "s1")
	rel, err := filepath.Rel(admin, filepath.Join(wt, ".git"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(admin, "gitdir"), []byte(rel+"\n"), 0o644))
	sub := filepath.Join(main, "pkg")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(sub, link))
	realWt, err := filepath.EvalSymlinks(wt)
	require.NoError(t, err)
	got, err := OtherWorktrees(link)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(realWt, "pkg")}, got)
}
