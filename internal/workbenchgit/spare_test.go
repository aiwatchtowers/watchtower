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

const spareWB int64 = 7

// spareFixture is a repository with a ready spare for workbench spareWB
// whose every git call is recorded.
type spareFixture struct {
	dir string
	rec *recorder
}

func (f *spareFixture) options() Options { return options(f.dir, f.rec) }

// noForce fails when any recorded git argv carries --force (PROJ-18).
func (f *spareFixture) noForce(t *testing.T) {
	t.Helper()
	require.NotEmpty(t, f.rec.argv())
	for _, c := range f.rec.argv() {
		for _, arg := range c {
			assert.NotEqual(t, "--force", arg, "git %s", strings.Join(c, " "))
			assert.NotEqual(t, "-f", arg, "git %s", strings.Join(c, " "))
		}
	}
}

func newSpareFixture(t *testing.T, dir string, ready bool) *spareFixture {
	t.Helper()
	f := &spareFixture{dir: dir, rec: &recorder{}}
	ctx := context.Background()
	built, err := BuildSpare(ctx, f.options(), spareWB)
	require.NoError(t, err, "%+v", built)
	require.True(t, built.Created)
	if ready {
		require.NoError(t, MarkSpareReady(ctx, f.options(), spareWB))
	}
	return f
}

func top(t *testing.T, dir string) string {
	t.Helper()
	return gitIn(t, dir, "rev-parse", "--show-toplevel")
}

func sparePath(t *testing.T, dir string) string {
	return filepath.Join(top(t, dir), ".claude", "worktrees", SpareName(spareWB))
}

func listsWorktree(t *testing.T, dir, path string) bool {
	t.Helper()
	return strings.Contains(gitIn(t, dir, "worktree", "list", "--porcelain")+"\n", "worktree "+path+"\n")
}

func hasBranch(t *testing.T, dir, branch string) bool {
	t.Helper()
	return gitIn(t, dir, "branch", "--list", branch) != ""
}

func isLocked(t *testing.T, dir, path string) bool {
	t.Helper()
	for block := range strings.SplitSeq(gitIn(t, dir, "worktree", "list", "--porcelain"), "\n\n") {
		if strings.HasPrefix(block, "worktree "+path+"\n") {
			return strings.Contains(block, "\nlocked")
		}
	}
	return false
}

func TestSPARE01_NamesAndReadyReason(t *testing.T) {
	assert.Equal(t, "spare-12", SpareName(12))
	assert.Equal(t, "watchtower spare 12 ready", SpareReadyReason(12))
}

func TestSPARE02_ClaimLandsOnFolderHead(t *testing.T) {
	ctx := context.Background()
	t.Run("home folder", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		path, state, err := FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareReady, state)
		assert.Equal(t, sparePath(t, dir), path)
		commit(t, dir, "a.txt", "a\n", "a")
		commit(t, dir, "b.txt", "b\n", "b")

		res, ok := ClaimSpare(ctx, f.options(), spareWB, "session-2", nil)
		require.True(t, ok)
		require.True(t, res.Created, "%+v", res)
		assert.Empty(t, res.Error)
		assert.Empty(t, res.Warning)
		assert.Equal(t, "wt/session-2", res.Branch)
		head := gitIn(t, dir, "rev-parse", "HEAD")
		assert.Equal(t, head, res.Base)
		assert.Equal(t, "main", res.BaseBranch)
		assert.Equal(t, head, gitIn(t, dir, "rev-parse", "wt/session-2"))
		assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "session-2"), res.Path)
		assert.Equal(t, res.Path, res.Cwd)
		assert.Equal(t, "b\n", readFile(t, res.Path, "b.txt"))
		assert.Equal(t, "wt/session-2", gitIn(t, res.Path, "branch", "--show-current"))
		assert.False(t, listsWorktree(t, dir, sparePath(t, dir)))
		assert.NoDirExists(t, sparePath(t, dir))
		assert.False(t, hasBranch(t, dir, "wt/spare-7"))
		assert.False(t, isLocked(t, dir, res.Path))
		_, state, err = FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareNone, state)
		f.noForce(t)
	})
	t.Run("subfolder workbench", func(t *testing.T) {
		dir := newRepo(t)
		sub := filepath.Join(dir, "sub")
		require.NoError(t, os.MkdirAll(sub, 0o755))
		commit(t, sub, "x.txt", "x\n", "sub")
		f := newSpareFixture(t, sub, true)
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "session-3", nil)
		require.True(t, ok)
		require.True(t, res.Created, "%+v", res)
		assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "session-3"), res.Path)
		assert.Equal(t, filepath.Join(res.Path, "sub"), res.Cwd)
		f.noForce(t)
	})
	t.Run("detached head", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		gitIn(t, dir, "switch", "-q", "--detach", "feature")
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "session-4", nil)
		require.True(t, ok)
		require.True(t, res.Created, "%+v", res)
		assert.Empty(t, res.BaseBranch)
		assert.Equal(t, gitIn(t, dir, "rev-parse", "feature"), gitIn(t, dir, "rev-parse", "wt/session-4"))
		assert.Equal(t, "feature\n", readFile(t, res.Path, "feature.txt"))
		f.noForce(t)
	})
	t.Run("taken slug gets a suffix", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", []string{"wt/s"})
		require.True(t, ok)
		assert.Equal(t, "wt/s-2", res.Branch)
		f.noForce(t)
	})
}

func TestSPARE03_NoReadySpareMeansNoClaim(t *testing.T) {
	ctx := context.Background()
	t.Run("no spare", func(t *testing.T) {
		dir := newRepo(t)
		rec := &recorder{}
		_, state, err := FindSpare(ctx, options(dir, rec), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareNone, state)
		_, ok := ClaimSpare(ctx, options(dir, rec), spareWB, "s", nil)
		assert.False(t, ok)
		assert.False(t, rec.ran("checkout"))
	})
	t.Run("built, not marked", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, false)
		_, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		assert.False(t, ok)
		assert.True(t, listsWorktree(t, dir, sparePath(t, dir)), "the spare is untouched")
		assert.True(t, hasBranch(t, dir, "wt/spare-7"))
		assert.False(t, hasBranch(t, dir, "wt/s"))
		assert.False(t, f.rec.ran("checkout"))
		f.noForce(t)
	})
	t.Run("not a repository", func(t *testing.T) {
		_, ok := ClaimSpare(ctx, options(t.TempDir(), &recorder{}), spareWB, "s", nil)
		assert.False(t, ok)
	})
}

func TestSPARE04_BrokenSpareIsRepairedNotClaimed(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	_, state, err := FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareBroken, state)
	require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil))
	assert.NoDirExists(t, sparePath(t, dir))
	assert.False(t, listsWorktree(t, dir, sparePath(t, dir)))
	assert.False(t, hasBranch(t, dir, "wt/spare-7"))
	_, state, err = FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareNone, state)
	require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil), "nothing to repair is no failure")
	f.noForce(t)
}

func TestSPARE04_LockedByAnotherReasonIsBroken(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	gitIn(t, dir, "worktree", "lock", "--reason", "owner's", sparePath(t, dir))
	_, state, err := FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareBroken, state)
	_, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	assert.False(t, ok)
	require.Error(t, RepairSpare(ctx, f.options(), spareWB, nil), "another lock is never lifted")
	assert.DirExists(t, sparePath(t, dir))
	f.noForce(t)
}

func TestSPARE04_DirtySpareIsNotClaimedOrRemoved(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, true)
	spare := sparePath(t, dir)
	writeFile(t, spare, "README.md", "edited in the spare\n")
	commit(t, dir, "README.md", "moved on\n", "readme")

	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	assert.False(t, ok, "checkout refuses to overwrite the spare's edit")
	assert.Contains(t, res.Warning, "the spare was not claimed")
	assert.True(t, isLocked(t, dir, spare), "the spare is locked again")
	assert.Equal(t, "edited in the spare\n", readFile(t, spare, "README.md"))
	assert.NoDirExists(t, filepath.Join(dir, ".claude", "worktrees", "s"))

	err := RepairSpare(ctx, f.options(), spareWB, nil)
	require.ErrorIs(t, err, ErrSpareDirty)
	assert.DirExists(t, spare)
	assert.Equal(t, "edited in the spare\n", readFile(t, spare, "README.md"))
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
	_, state, err := FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareBroken, state, "a dirty spare is no longer offered as ready")
	f.noForce(t)
}

func TestSPARE07_SpareSlugNeverHandedOut(t *testing.T) {
	dir := newRepo(t)
	rec := &recorder{}
	res := CreateWorktree(context.Background(), options(dir, rec), WorktreeRequest{Slug: "spare-1"})
	assert.Equal(t, RefusedInvalidName, res.Refused)
	assert.False(t, res.Created)
	// "spare" would be suffixed into a spare name once wt/spare is taken.
	for _, slug := range []string{"spare", "spare-x", "spare-12"} {
		res = CreateWorktree(context.Background(), options(dir, rec), WorktreeRequest{Slug: slug})
		assert.Equal(t, RefusedInvalidName, res.Refused, slug)
	}
	_, ok := ClaimSpare(context.Background(), options(dir, rec), spareWB, "spare-7", nil)
	assert.False(t, ok, "a claim never names a session after a spare")
	plain := CreateWorktree(context.Background(), options(dir, rec), WorktreeRequest{Slug: "spares"})
	assert.True(t, plain.Created, "%+v", plain)
	(&spareFixture{dir: dir, rec: rec}).noForce(t)

	assert.Equal(t, OriginSpare, WorktreeOrigin("/r", "/r/.claude/worktrees/spare-3", "wt/spare-3"))
	assert.Equal(t, OriginPlaced, WorktreeOrigin("/r", "/r/.claude/worktrees/spare-x", "wt/spare-x"))
}

func TestSPARE13_ClaimFailingAtOrAfterMove(t *testing.T) {
	ctx := context.Background()
	t.Run("move fails", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		f.rec.fail = "worktree move"
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.False(t, res.Created)
		assert.Contains(t, res.Error, "simulated")
		spare := sparePath(t, dir)
		assert.DirExists(t, spare)
		assert.Equal(t, "wt/s", gitIn(t, spare, "branch", "--show-current"))
		assert.False(t, isLocked(t, dir, spare))
		f.rec.fail = ""
		require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil))
		assert.NoDirExists(t, spare)
		assert.False(t, hasBranch(t, dir, "wt/s"))
		assert.False(t, hasBranch(t, dir, "wt/spare-7"))
		f.noForce(t)
	})
	t.Run("move fails, branch held by a row", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		f.rec.fail = "worktree move"
		_, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		f.rec.fail = ""
		require.NoError(t, RepairSpare(ctx, f.options(), spareWB, []string{"wt/s"}))
		assert.NoDirExists(t, sparePath(t, dir))
		assert.True(t, hasBranch(t, dir, "wt/s"), "a held branch stays")
		f.noForce(t)
	})
	t.Run("spare branch delete fails", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		f.rec.fail = "branch -D"
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.True(t, res.Created, "%+v", res)
		assert.Contains(t, res.Warning, "wt/spare-7")
		assert.Equal(t, "wt/s", gitIn(t, res.Path, "branch", "--show-current"))
		assert.True(t, hasBranch(t, dir, "wt/spare-7"))
		f.noForce(t)
	})
	t.Run("include warning", func(t *testing.T) {
		dir := includeRepo(t)
		f := newSpareFixture(t, dir, true)
		saved, savedLimit := cloneFile, copyFallbackLimit
		t.Cleanup(func() { cloneFile, copyFallbackLimit = saved, savedLimit })
		require.NoError(t, os.RemoveAll(filepath.Join(sparePath(t, dir), "node_modules")))
		cloneFile = func(string, string) error { return errCloneUnsupported }
		copyFallbackLimit = 0
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.True(t, res.Created, "%+v", res)
		require.Len(t, res.IncludeWarnings, 1)
		assert.Contains(t, res.IncludeWarnings[0], "node_modules/")
		assert.Equal(t, "KEY=1\n", readFile(t, res.Path, ".env"), "copied at build time, kept")
		f.noForce(t)
	})
}

func TestSPARE14_BuildRefusesWithoutACommit(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	gitIn(t, dir, "init", "-q", "-b", "main")
	res, err := BuildSpare(context.Background(), options(dir, &recorder{}), spareWB)
	require.Error(t, err)
	assert.Equal(t, RefusedUnborn, res.Refused)
}
