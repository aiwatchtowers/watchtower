package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

	require.NoError(t, MarkSpareReady(ctx, f.options(), spareWB))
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

	require.NoError(t, MarkSpareReady(ctx, f.options(), spareWB))
	_, ok, err = SpareReusable(ctx, f.options(), spareWB, nil)
	require.NoError(t, err)
	assert.False(t, ok, "a ready spare is not reinstalled")
}

// The session folder in a reused spare is the workbench folder's path below
// the top level, as BuildSpare's: a subfolder named `..tools` is inside it;
// one missing from the spare is created.
func TestSpareReusableCwdOfASubfolderWorkbench(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "..tools"), 0o755))
	commit(t, dir, "..tools/a.txt", "a\n", "tools")
	sub := filepath.Join(dir, "..tools")
	o := options(sub, &recorder{})
	_, err := BuildSpare(ctx, o, spareWB, nil)
	require.NoError(t, err)
	cwd, ok, err := SpareReusable(ctx, o, spareWB, nil)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(sparePath(t, dir), "..tools"), cwd)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "empty"), 0o755))
	eo := options(filepath.Join(dir, "empty"), &recorder{})
	require.NoError(t, RepairSpare(ctx, o, spareWB, nil))
	_, err = BuildSpare(ctx, eo, spareWB, nil)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(sparePath(t, dir), "empty")))
	cwd, ok, err = SpareReusable(ctx, eo, spareWB, nil)
	require.NoError(t, err)
	require.True(t, ok)
	assert.DirExists(t, cwd)
	assert.Equal(t, filepath.Join(sparePath(t, dir), "empty"), cwd)
}
