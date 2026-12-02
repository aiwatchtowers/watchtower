package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SpareCleanHead does the full-tree check; LockSpareAt marks the spare
// ready with a few small git calls and no status or tree read.
func TestSpareCleanHeadThenLockSpareAtMarksReady(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	head, err := SpareCleanHead(ctx, f.options(), spareWB)
	require.NoError(t, err)
	before := len(f.rec.argv())
	require.NoError(t, LockSpareAt(ctx, f.options(), spareWB, head))
	for _, c := range f.rec.argv()[before:] {
		assert.False(t, slices.Contains([]string{"status", "checkout", "ls-files", "diff"}, c[0]), "a small call only: %v", c)
	}
	_, state, err := FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareReady, state)
}

func TestSpareCleanHeadRefusesADirtySpare(t *testing.T) {
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	writeFile(t, sparePath(t, dir), "notes.txt", "mine\n")
	_, err := SpareCleanHead(context.Background(), f.options(), spareWB)
	require.ErrorIs(t, err, ErrSpareDirty)
}

// A spare that moved, was locked or went away since its check is not marked.
func TestLockSpareAtRefusesAChangedSpare(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	head, err := SpareCleanHead(ctx, f.options(), spareWB)
	require.NoError(t, err)

	require.Error(t, LockSpareAt(ctx, f.options(), spareWB, "0000000000000000000000000000000000000000"))
	assert.False(t, isLocked(t, dir, sparePath(t, dir)))

	gitIn(t, dir, "worktree", "lock", "--reason", "someone", sparePath(t, dir))
	require.Error(t, LockSpareAt(ctx, f.options(), spareWB, head))
	gitIn(t, dir, "worktree", "unlock", sparePath(t, dir))

	gitIn(t, dir, "worktree", "remove", sparePath(t, dir))
	require.Error(t, LockSpareAt(ctx, f.options(), spareWB, head))
}

// With another process's worktree lock held, LockSpareAt answers
// ErrWorktreesBusy instead of waiting; once it is free it marks.
func TestLockSpareAtNeverWaitsForTheWorktreeLock(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	head, err := SpareCleanHead(ctx, f.options(), spareWB)
	require.NoError(t, err)
	common := gitIn(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	held, err := LockWorktrees(ctx, common)
	require.NoError(t, err)
	require.ErrorIs(t, LockSpareAt(ctx, f.options(), spareWB, head), ErrWorktreesBusy)
	assert.False(t, isLocked(t, dir, sparePath(t, dir)))
	held()
	require.NoError(t, WaitWorktrees(ctx, f.options()))
	require.NoError(t, LockSpareAt(ctx, f.options(), spareWB, head))
	assert.True(t, isLocked(t, dir, sparePath(t, dir)))
}

// SpareUnmarked: an unlocked spare on its own branch is one an install left
// unmarked; a ready one, or one on another branch, is not.
func TestSpareUnmarked(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	path, unmarked, err := SpareUnmarked(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.True(t, unmarked)
	assert.Equal(t, sparePath(t, dir), path)

	gitIn(t, path, "checkout", "-q", "-b", "wt/other")
	_, unmarked, err = SpareUnmarked(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.False(t, unmarked, "a claim stopped after its checkout is broken")
	gitIn(t, path, "checkout", "-q", "wt/spare-"+strconv.FormatInt(spareWB, 10))

	require.NoError(t, markReady(ctx, f.options(), spareWB))
	_, unmarked, err = SpareUnmarked(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.False(t, unmarked)
}

// SpareReusable allows exactly an unmarked spare RepairSpare would remove
// without refusing: not held, no changes, no ignored work.
func TestSpareReusableUsesRepairSparesRules(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	cwd, ok, err := SpareReusable(ctx, f.options(), spareWB, nil)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, sparePath(t, dir), cwd)

	_, ok, err = SpareReusable(ctx, f.options(), spareWB, []string{"wt/spare-" + strconv.FormatInt(spareWB, 10)})
	require.NoError(t, err)
	assert.False(t, ok, "a session holds its branch")

	writeFile(t, sparePath(t, dir), "notes.txt", "mine\n")
	_, ok, err = SpareReusable(ctx, f.options(), spareWB, nil)
	require.NoError(t, err)
	assert.False(t, ok, "untracked work")
	require.NoError(t, os.Remove(filepath.Join(sparePath(t, dir), "notes.txt")))

	writeFile(t, dir, ".gitignore", "*.log\n")
	gitIn(t, dir, "add", ".gitignore")
	gitIn(t, dir, "commit", "-q", "-m", "ignore")
	gitIn(t, sparePath(t, dir), "merge", "-q", "--ff-only", "main")
	writeFile(t, sparePath(t, dir), "debug.log", "kept\n")
	_, ok, err = SpareReusable(ctx, f.options(), spareWB, nil)
	require.NoError(t, err)
	assert.False(t, ok, "ignored work")

	require.NoError(t, markReady(ctx, f.options(), spareWB))
	_, ok, err = SpareReusable(ctx, f.options(), spareWB, nil)
	require.NoError(t, err)
	assert.False(t, ok, "a ready spare is not reinstalled")
}

// The session folder in a reused spare is the workbench folder's path below
// the top level, as BuildSpare's: a subfolder named `..tools` is inside it,
// one named " tools" keeps its space; one missing from the spare makes it
// not reusable (nothing is created on the reuse path).
func TestSpareReusableCwdOfASubfolderWorkbench(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"..tools", " tools"} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
			commit(t, dir, name+"/a.txt", "a\n", "tools")
			o := options(filepath.Join(dir, name), &recorder{})
			built, err := BuildSpare(ctx, o, spareWB, nil)
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(sparePath(t, dir), name), built.Cwd, "BuildSpare keeps the name as it is")
			cwd, ok, err := SpareReusable(ctx, o, spareWB, nil)
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, filepath.Join(sparePath(t, dir), name), cwd)
		})
	}

	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "empty"), 0o755))
	eo := options(filepath.Join(dir, "empty"), &recorder{})
	_, err := BuildSpare(ctx, eo, spareWB, nil)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(sparePath(t, dir), "empty")))
	_, ok, err := SpareReusable(ctx, eo, spareWB, nil)
	require.NoError(t, err)
	assert.False(t, ok, "a missing session folder: repaired and built again")
	assert.NoDirExists(t, filepath.Join(sparePath(t, dir), "empty"), "nothing created")
}

// A committed symlink where the workbench folder is (the owner turned it
// into a real folder, uncommitted): the spare's build fails rather than make
// the session folder through the link, it is not reused, and nothing is
// created outside the spare. CreateWorktree starts the session at the
// worktree's top instead, with a warning.
func TestSymlinkedWorkbenchFolderIsNeverFollowed(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "sub")))
	gitIn(t, dir, "add", "sub")
	gitIn(t, dir, "commit", "-q", "-m", "link")
	require.NoError(t, os.Remove(filepath.Join(dir, "sub")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub", "inner"), 0o755))
	o := options(filepath.Join(dir, "sub", "inner"), &recorder{})

	_, err := BuildSpare(ctx, o, spareWB, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sub is not a folder")
	_, ok, err := SpareReusable(ctx, o, spareWB, nil)
	require.NoError(t, err)
	assert.False(t, ok)

	res := CreateWorktree(ctx, o, WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, res.Path, res.Cwd, "the session starts at the worktree's top")
	assert.Contains(t, res.Warning, "the session starts at its top")

	// Restored after a cleanup removed it: the same cwd, the same refusal.
	gitIn(t, dir, "worktree", "remove", res.Path)
	again := EnsureWorktree(ctx, o, res.Path, res.Branch)
	require.True(t, again.Created, "%+v", again)
	assert.Equal(t, res.Cwd, again.Cwd, "a restored worktree's session lands where it first did")
	assert.Contains(t, again.Warning, "the session starts at its top")

	after, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, after, "nothing created outside the worktrees")
}

func TestShowPrefixKeepsSpaces(t *testing.T) {
	assert.Equal(t, " tools", showPrefix([]byte(" tools/\n")))
	assert.Equal(t, "a/b ", showPrefix([]byte("a/b /\n")))
	assert.Empty(t, showPrefix([]byte("\n")))
}

// A restored worktree of a subfolder workbench gets the same session folder
// as when it was made.
func TestEnsureWorktreeKeepsTheSubfolderCwd(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "..tools"), 0o755))
	commit(t, dir, "..tools/a.txt", "a\n", "tools")
	o := options(filepath.Join(dir, "..tools"), &recorder{})
	res := CreateWorktree(ctx, o, WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	gitIn(t, dir, "worktree", "remove", res.Path)
	again := EnsureWorktree(ctx, o, res.Path, res.Branch)
	require.True(t, again.Created, "%+v", again)
	assert.Equal(t, filepath.Join(res.Path, "..tools"), again.Cwd)
	assert.Equal(t, res.Cwd, again.Cwd)
}

// A workbench folder that is itself an ignored folder the .worktreeinclude
// selects (`local/`): the include copies it in whole before the session
// folder is looked for, on a new worktree and on a restored one alike.
func TestIncludedWorkbenchFolderIsCopiedBeforeTheCwd(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, ".gitignore", "local/\n", "ignore")
	commit(t, dir, ".worktreeinclude", "local/\n", "include")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "local"), 0o755))
	writeFile(t, filepath.Join(dir, "local"), "secret.env", "K=v\n")
	o := options(filepath.Join(dir, "local"), &recorder{})

	res := CreateWorktree(ctx, o, WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, filepath.Join(res.Path, "local"), res.Cwd)
	assert.FileExists(t, filepath.Join(res.Cwd, "secret.env"))
	assert.NotContains(t, res.Warning, "created it empty")

	gitIn(t, dir, "worktree", "remove", "--force", res.Path) // the test's own cleanup of an ignored copy
	again := EnsureWorktree(ctx, o, res.Path, res.Branch)
	require.True(t, again.Created, "%+v", again)
	assert.Equal(t, res.Cwd, again.Cwd)
	assert.FileExists(t, filepath.Join(again.Cwd, "secret.env"), "the restored session has the included files")
}

// `.claude/` included while the worktrees live in .claude/worktrees (this
// repository's own layout): the include would copy the worktree into
// itself, so it is skipped with a warning — clones or the copy fallback.
func TestIncludeThatHoldsTheWorktreeIsSkipped(t *testing.T) {
	saved := cloneFile
	t.Cleanup(func() { cloneFile = saved })
	cloneFile = func(string, string) error { return errCloneUnsupported }
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, ".gitignore", ".claude/\n", "ignore")
	commit(t, dir, ".worktreeinclude", ".claude/\n", "include")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".claude"), 0o755))
	writeFile(t, filepath.Join(dir, ".claude"), "settings.json", "{}\n")
	res := CreateWorktree(ctx, options(dir, &recorder{}), WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	assert.NotContains(t, res.Included, ".claude/")
	require.NotEmpty(t, res.IncludeWarnings)
	assert.Contains(t, strings.Join(res.IncludeWarnings, "\n"), "it holds the worktree")
}

// The copy never walks into its own output, even when asked to copy a
// folder into itself.
func TestCopyTreeSkipsItsOwnOutput(t *testing.T) {
	src := t.TempDir()
	writeFile(t, src, "a.txt", "a\n")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "inner"), 0o755))
	writeFile(t, filepath.Join(src, "inner"), "b.txt", "b\n")
	dst := filepath.Join(src, "inner", "out")
	require.NoError(t, copyTree(src, dst))
	assert.FileExists(t, filepath.Join(dst, "a.txt"))
	assert.NoDirExists(t, filepath.Join(dst, "inner", "out"), "its own output is not copied")
}

// holds compares folders by identity: on a case-insensitive volume another
// spelling of the folder holding the worktree holds it too.
func TestHoldsComparesFoldersByIdentity(t *testing.T) {
	dir := t.TempDir()
	inner := filepath.Join(dir, ".claude", "worktrees", "s")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	assert.True(t, holds(filepath.Join(dir, ".claude"), inner))
	assert.True(t, holds(inner, inner))
	assert.False(t, holds(filepath.Join(dir, ".claude", "worktrees", "other"), inner))
	other := filepath.Join(dir, ".CLAUDE")
	if _, err := os.Stat(other); err != nil {
		t.Skip("case-sensitive volume: .CLAUDE is another folder")
	}
	assert.True(t, holds(other, inner), "the other spelling names the same folder")
}

// An included symlink to a folder above the worktree is copied as a link —
// never walked — so it is not skipped as one that holds the worktree.
func TestIncludedSymlinkToAnAncestorIsCopied(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, ".gitignore", "up\n", "ignore")
	commit(t, dir, ".worktreeinclude", "up\n", "include")
	require.NoError(t, os.Symlink("..", filepath.Join(dir, "up")))
	res := CreateWorktree(ctx, options(dir, &recorder{}), WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	assert.Contains(t, res.Included, "up")
	target, err := os.Readlink(filepath.Join(res.Path, "up"))
	require.NoError(t, err)
	assert.Equal(t, "..", target)
}

// A claim re-copies the include paths with replace, but never over a path
// the worktree's own commit tracks (the main work tree only dropped it from
// its index).
func TestClaimNeverReplacesATrackedPath(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, ".gitignore", ".env\n", "ignore")
	commit(t, dir, ".worktreeinclude", ".env\n", "include")
	writeFile(t, dir, ".env", "KEY=committed\n")
	gitIn(t, dir, "add", "-f", ".env")
	gitIn(t, dir, "commit", "-q", "-m", "env")
	f := newSpareFixture(t, dir, true)
	gitIn(t, dir, "rm", "-q", "--cached", ".env")
	writeFile(t, dir, ".env", "KEY=main\n")
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "KEY=committed\n", readFile(t, res.Path, ".env"))
	assert.NotContains(t, res.Included, ".env")
	assert.Contains(t, strings.Join(res.IncludeWarnings, "\n"), "not replaced: .env")
}
