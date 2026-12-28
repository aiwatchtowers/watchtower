package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The ssh a push runs is the owner's: a key or a host set up through
// core.sshCommand works as in a terminal.
func TestPush_RunsTheOwnersSSH(t *testing.T) {
	for _, inherited := range []bool{false, true} {
		t.Run(map[bool]string{false: "core.sshCommand", true: "GIT_SSH_COMMAND"}[inherited], func(t *testing.T) {
			t.Setenv("GIT_SSH_COMMAND", "") // restores the caller's afterwards
			require.NoError(t, os.Unsetenv("GIT_SSH_COMMAND"))
			f := newRecipeRepo(t)
			bin := t.TempDir()
			log := filepath.Join(bin, "calls")
			// Not a network: it runs the far side's git here.
			fake := filepath.Join(bin, "ssh")
			script(t, fake, "echo \"$*\" >> '"+log+"'\nfor last; do :; done\nexec /bin/sh -c \"$last\"")
			gitIn(t, f.dir, "remote", "set-url", Remote, "ssh://git@example.com"+f.origin)
			gitIn(t, f.dir, "config", "core.sshCommand", fake+" -i acme-key")
			key := "acme-key"
			if inherited {
				key = "other-key"
				t.Setenv("GIT_SSH_COMMAND", fake+" -i other-key")
			}
			c, main := f.build(t)
			res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
			require.NoError(t, err)
			assert.Equal(t, PushOK, res.Verdict, res.Detail)
			assert.Equal(t, c, f.originMain(t))
			raw, err := os.ReadFile(log)
			require.NoError(t, err)
			calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
			require.Len(t, calls, 3, "ls-remote, fetch and push")
			for _, call := range calls {
				assert.True(t, strings.HasPrefix(call, "-i "+key+" -o BatchMode=yes -o ConnectTimeout=10 "), call)
			}
		})
	}
}

// A replace ref of this Mac changes what git shows, not what main holds.
func TestPush_IgnoresReplaceRefs(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "main's text\n", 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	main := f.fetch(t)
	addFile(t, f.dir, recipeRel, "replaced\n", 0o644)
	addFile(t, f.dir, "secret.txt", "only on this Mac\n", 0o644)
	gitIn(t, f.dir, "replace", main.Commit, "HEAD")

	_, text, err := RecipeOnMain(context.Background(), f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, "main's text\n", string(text))
	base, err := ReadRecipeBase(context.Background(), f.options(nil), recipeRel, main.Commit, main)
	require.NoError(t, err)
	assert.Equal(t, gitIn(t, f.origin, "rev-parse", "main:"+recipeRel), base.Own)

	c, main := f.build(t)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushOK, res.Verdict, res.Detail)
	assert.Equal(t, recipeRel, gitIn(t, f.origin, "diff", "--name-only", main.Commit, "main"))
}

// A history replaced on this Mac makes no commit an ancestor of another.
func TestIsAncestor_IgnoresReplaceRefs(t *testing.T) {
	f := newRecipeRepo(t)
	first := gitIn(t, f.dir, "rev-parse", "HEAD")
	other := gitIn(t, f.dir, "commit-tree", "HEAD^{tree}", "-m", "unrelated")
	child := gitIn(t, f.dir, "commit-tree", "HEAD^{tree}", "-p", first, "-m", "child")
	gitIn(t, f.dir, "replace", other, child)
	is, err := IsAncestor(context.Background(), f.options(nil), first, other)
	require.NoError(t, err)
	assert.False(t, is)
	base, err := ReadRecipeBase(context.Background(), f.options(nil), recipeRel, other, MainRef{Branch: "main", Commit: first})
	require.NoError(t, err)
	assert.Empty(t, base.MergeCommit)
}

// A push killed while it added its checkout of main leaves an entry every
// later fetch of the repository fails on. The next run removes it first.
func TestClearLeftCheckout_HalfAdded(t *testing.T) {
	f := newRecipeRepo(t)
	common := filepath.Join(f.dir, ".git")
	require.NoError(t, os.MkdirAll(f.scratch, 0o700))
	left := recipeScratch(f.scratch, "recipe-main", common)
	registerHalfAdded(t, common, "recipe-main", left)
	f.colleaguePushes(t)

	require.NoError(t, ClearLeftCheckout(context.Background(), f.options(nil)))
	main, err := FetchMain(context.Background(), f.options(nil))
	require.NoError(t, err)
	assert.Equal(t, f.originMain(t), main.Commit)
	f.assertScratchEmpty(t)
	assert.NoDirExists(t, filepath.Join(common, "worktrees", "recipe-main"))
}

// Somebody else's half-added worktree is not ours to remove.
func TestClearLeftCheckout_LeavesAnother(t *testing.T) {
	f := newRecipeRepo(t)
	common := filepath.Join(f.dir, ".git")
	halfAddedWorktree(t, common, "recipe-main")
	f.colleaguePushes(t)
	require.NoError(t, ClearLeftCheckout(context.Background(), f.options(nil)))
	_, err := FetchMain(context.Background(), f.options(nil))
	assert.ErrorContains(t, err, "bad object")
	assert.DirExists(t, filepath.Join(common, "worktrees", "recipe-main"))
}
