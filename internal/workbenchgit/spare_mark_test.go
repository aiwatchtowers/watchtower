package workbenchgit

import (
	"context"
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
