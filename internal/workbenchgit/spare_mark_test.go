package workbenchgit

import (
	"context"
	"slices"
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
