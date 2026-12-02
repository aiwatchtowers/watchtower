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
	built, err := BuildSpare(ctx, f.options(), spareWB, nil)
	require.NoError(t, err, "%+v", built)
	require.True(t, built.Created)
	if ready {
		require.NoError(t, markReady(ctx, f.options(), spareWB))
	}
	return f
}

// markReady marks the spare ready the way the prep does: the full-tree
// check (SpareCleanHead), then the lock at that HEAD (LockSpareAt).
func markReady(ctx context.Context, o Options, workbenchID int64) error {
	head, err := SpareCleanHead(ctx, o, workbenchID)
	if err != nil {
		return err
	}
	return LockSpareAt(ctx, o, workbenchID, head)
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
	assert.False(t, ok, "a dirty spare is never claimed")
	assert.Contains(t, res.Warning, "the spare was not claimed")
	assert.False(t, isLocked(t, dir, spare), "unlocked: broken, for the repair")
	assert.False(t, f.rec.ran("checkout"))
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
		require.ErrorIs(t, RepairSpare(ctx, f.options(), spareWB, []string{"wt/s"}), ErrSpareHeld)
		assert.DirExists(t, sparePath(t, dir), "a held worktree stays")
		assert.True(t, hasBranch(t, dir, "wt/s"), "a held branch stays")
		assert.True(t, hasBranch(t, dir, "wt/spare-7"))
		f.noForce(t)
	})
	t.Run("spare branch delete fails", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		f.rec.fail = "update-ref --no-deref -d"
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.True(t, res.Created, "%+v", res)
		assert.Contains(t, res.Warning, "wt/spare-7")
		assert.Equal(t, "wt/s", gitIn(t, res.Path, "branch", "--show-current"))
		assert.True(t, hasBranch(t, dir, "wt/spare-7"))
		// The leftover branch, with no spare listed, gives way to the next build.
		f.rec.fail = ""
		_, state, err := FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareNone, state)
		built, err := BuildSpare(ctx, f.options(), spareWB, nil)
		require.NoError(t, err, "%+v", built)
		assert.Equal(t, "wt/spare-7", gitIn(t, built.Path, "branch", "--show-current"))
		f.noForce(t)
	})
	t.Run("spare branch with commits found nowhere else is kept", func(t *testing.T) {
		dir := newRepo(t)
		commit(t, dir, "x.txt", "x\n", "x")
		f := newSpareFixture(t, dir, true)
		gitIn(t, dir, "reset", "-q", "--keep", "HEAD~1")
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.True(t, res.Created, "%+v", res)
		assert.Contains(t, res.Warning, "wt/spare-7")
		assert.True(t, hasBranch(t, dir, "wt/spare-7"), "its commit lives only there")
		f.noForce(t)
	})
	t.Run("include warning", func(t *testing.T) {
		dir := includeRepo(t)
		f := newSpareFixture(t, dir, true)
		saved, savedLimit := cloneFile, copyFallbackLimit
		t.Cleanup(func() { cloneFile, copyFallbackLimit = saved, savedLimit })
		cloneFile = func(string, string) error { return errCloneUnsupported }
		copyFallbackLimit = 8 // bytes: .env (6) fits, node_modules (7) does not
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.True(t, res.Created, "%+v", res)
		assert.Equal(t, []string{".env"}, res.Included)
		require.Len(t, res.IncludeWarnings, 1)
		assert.Contains(t, res.IncludeWarnings[0], "node_modules/")
		assert.Equal(t, "KEY=1\n", readFile(t, res.Path, ".env"))
		f.noForce(t)
	})
}

func TestSPARE14_BuildRefusesWithoutACommit(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	gitIn(t, dir, "init", "-q", "-b", "main")
	res, err := BuildSpare(context.Background(), options(dir, &recorder{}), spareWB, nil)
	require.Error(t, err)
	assert.Equal(t, RefusedUnborn, res.Refused)
}

func TestSPARE04_DirtySpareIsNeverClaimedOrMarked(t *testing.T) {
	ctx := context.Background()
	for name, dirty := range map[string]func(spare string){
		"untracked file": func(spare string) { writeFile(t, spare, "notes.txt", "mine\n") },
		"tracked edit":   func(spare string) { writeFile(t, spare, "README.md", "edited\n") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			f := newSpareFixture(t, dir, false)
			dirty(sparePath(t, dir))
			require.ErrorIs(t, markReady(ctx, f.options(), spareWB), ErrSpareDirty)
			assert.False(t, isLocked(t, dir, sparePath(t, dir)))
			// Ready before the change: the folder HEAD did not move, so a
			// checkout would carry the change over — the claim refuses it.
			gitIn(t, dir, "worktree", "lock", "--reason", SpareReadyReason(spareWB), sparePath(t, dir))
			res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
			assert.False(t, ok)
			assert.Contains(t, res.Warning, "changes")
			assert.False(t, isLocked(t, dir, sparePath(t, dir)))
			assert.False(t, hasBranch(t, dir, "wt/s"))
			require.ErrorIs(t, RepairSpare(ctx, f.options(), spareWB, nil), ErrSpareDirty)
			assert.DirExists(t, sparePath(t, dir))
			f.noForce(t)
		})
	}
}

func TestSPARE04_InitializingLockIsRepaired(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "worktrees", SpareName(spareWB), "locked"), []byte("initializing"), 0o644))
	_, state, err := FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareBroken, state)
	require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil))
	assert.NoDirExists(t, sparePath(t, dir))
	assert.False(t, hasBranch(t, dir, "wt/spare-7"))
	f.noForce(t)
}

func TestSPARE04_IgnoredWorkKeepsTheSpare(t *testing.T) {
	ctx := context.Background()
	t.Run("unchanged include copies pass", func(t *testing.T) {
		dir := includeRepo(t)
		f := newSpareFixture(t, dir, false)
		require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil))
		assert.NoDirExists(t, sparePath(t, dir))
		f.noForce(t)
	})
	for name, work := range map[string]func(spare string){
		"ignored file not in the include list": func(spare string) { writeFile(t, spare, "secret.txt", "mine\n") },
		"edited include copy":                  func(spare string) { writeFile(t, spare, ".env", "KEY=mine\n") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := includeRepo(t)
			f := newSpareFixture(t, dir, false)
			work(sparePath(t, dir))
			require.ErrorIs(t, RepairSpare(ctx, f.options(), spareWB, nil), ErrSpareDirty)
			assert.DirExists(t, sparePath(t, dir))
			assert.True(t, hasBranch(t, dir, "wt/spare-7"))
			f.noForce(t)
		})
	}
}

func TestSPARE04_HeldSpareBranchIsNotRepaired(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	require.ErrorIs(t, RepairSpare(ctx, f.options(), spareWB, []string{"wt/spare-7"}), ErrSpareHeld)
	assert.DirExists(t, sparePath(t, dir))
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
	f.noForce(t)
}

func TestSPARE04_MissingDirOrGitFileIsBroken(t *testing.T) {
	ctx := context.Background()
	t.Run("directory gone", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		require.NoError(t, os.RemoveAll(sparePath(t, dir)))
		_, state, err := FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareBroken, state)
		_, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		assert.False(t, ok)
		assert.False(t, f.rec.ran("checkout"))
		require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil))
		assert.False(t, listsWorktree(t, dir, sparePath(t, dir)))
		assert.False(t, hasBranch(t, dir, "wt/spare-7"))
		f.noForce(t)
	})
	t.Run(".git file gone", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		spare := sparePath(t, dir)
		require.NoError(t, os.Remove(filepath.Join(spare, ".git")))
		f.rec.calls, f.rec.dirs = nil, nil
		_, state, err := FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareBroken, state)
		_, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		assert.False(t, ok)
		assert.NotContains(t, f.rec.ranIn(), spare, "no git runs where the home checkout would answer")
		require.Error(t, RepairSpare(ctx, f.options(), spareWB, nil))
		assert.DirExists(t, spare)
		f.noForce(t)
	})
}

func TestSPARE15_SpareRunsNoFilterDriver(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, ".gitattributes", "*.dat filter=x\n", "attrs")
	commit(t, dir, "a.dat", "one\n", "dat")
	marker := filepath.Join(t.TempDir(), "smudged")
	gitIn(t, dir, "config", "filter.x.smudge", "touch "+marker+"; cat")
	f := newSpareFixture(t, dir, true)
	commit(t, dir, "a.dat", "two\n", "dat 2")
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "two\n", readFile(t, res.Path, "a.dat"))
	assert.NoFileExists(t, marker, "the repository's smudge filter never ran")
	f.noForce(t)
}

func TestSPARE16_ClaimCopiesIncludesAgain(t *testing.T) {
	ctx := context.Background()
	dir := includeRepo(t)
	f := newSpareFixture(t, dir, true)
	writeFile(t, dir, ".env", "KEY=2\n")
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "KEY=2\n", readFile(t, res.Path, ".env"))
	assert.ElementsMatch(t, []string{".env", "node_modules/"}, res.Included)
	f.noForce(t)
}

func TestSPARE14_BuildKeepsAnUnreachableLeftoverBranch(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	gitIn(t, dir, "branch", "wt/spare-7")
	wt := addWorktree(t, dir, "tmp", "main")
	gitIn(t, wt, "switch", "-q", "wt/spare-7")
	commit(t, wt, "only.txt", "only here\n", "only")
	gitIn(t, dir, "worktree", "remove", wt)
	gitIn(t, dir, "branch", "-q", "-D", "tmp")
	_, err := BuildSpare(ctx, options(dir, &recorder{}), spareWB, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wt/spare-7")
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
}

func TestSPARE17_IncludeNeverWritesThroughASymlinkedFolder(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	writeFile(t, outside, "cfg.env", "outside\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "linked")))
	writeFile(t, dir, ".gitignore", "cfg.env\n")
	writeFile(t, dir, ".worktreeinclude", "linked/cfg.env\n")
	gitIn(t, dir, "add", "linked", ".gitignore", ".worktreeinclude")
	gitIn(t, dir, "commit", "-q", "-m", "linked")
	// The home folder holds a real folder there; the commit, a symlink out.
	require.NoError(t, os.Remove(filepath.Join(dir, "linked")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "linked"), 0o755))
	writeFile(t, filepath.Join(dir, "linked"), "cfg.env", "home\n")

	f := newSpareFixture(t, dir, true)
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	require.Len(t, res.IncludeWarnings, 1, "%+v", res)
	assert.Contains(t, res.IncludeWarnings[0], "linked/cfg.env")
	assert.Equal(t, "outside\n", readFile(t, outside, "cfg.env"), "nothing outside the worktree changes")
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
	f.noForce(t)
}

func TestSPARE14_BuildRefusesAHeldLeftoverBranch(t *testing.T) {
	dir := newRepo(t)
	gitIn(t, dir, "branch", "wt/spare-7")
	_, err := BuildSpare(context.Background(), options(dir, &recorder{}), spareWB, []string{"wt/spare-7"})
	require.ErrorIs(t, err, ErrSpareHeld)
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
	assert.NoDirExists(t, sparePath(t, dir))
}

func TestSPARE18_BranchMovedSinceTheCheckIsKept(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	feature := gitIn(t, dir, "rev-parse", "feature")
	f.rec.before = func(args []string) {
		if len(args) > 0 && args[0] == "update-ref" {
			gitIn(t, dir, "update-ref", "refs/heads/wt/spare-7", feature)
		}
	}
	err := RepairSpare(ctx, f.options(), spareWB, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wt/spare-7")
	assert.NoDirExists(t, sparePath(t, dir), "the worktree went; its moved branch did not")
	assert.Equal(t, feature, gitIn(t, dir, "rev-parse", "wt/spare-7"))
	f.noForce(t)
}

func TestSPARE18_CheckedOutBranchIsKept(t *testing.T) {
	dir := newRepo(t)
	gitIn(t, dir, "branch", "wt/spare-7")
	other := addWorktree(t, dir, "holder", "main")
	gitIn(t, other, "switch", "-q", "wt/spare-7")
	_, err := BuildSpare(context.Background(), options(dir, &recorder{}), spareWB, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "checked out")
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
}

func TestSPARE04_ReplacementCloneIsBroken(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, true)
	spare := sparePath(t, dir)
	require.NoError(t, os.RemoveAll(spare))
	gitIn(t, dir, "clone", "-q", dir, spare)
	_, state, err := FindSpare(ctx, f.options(), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareBroken, state)
	_, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	assert.False(t, ok)
	assert.False(t, f.rec.ran("checkout"))
	require.Error(t, RepairSpare(ctx, f.options(), spareWB, nil))
	assert.DirExists(t, filepath.Join(spare, ".git"), "the clone is left alone")
	f.noForce(t)
}

func TestSPARE04_IgnoredJudgeStopsOnADoneContext(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cache"), 0o755))
	writeFile(t, filepath.Join(root, "cache"), "a.bin", "a")
	writeFile(t, root, "b.bin", "b")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := spareJudge{root: root, source: root}.walk(ctx, "cache/")
	require.ErrorIs(t, err, context.Canceled)
	_, err = sameBytes(ctx, filepath.Join(root, "b.bin"), filepath.Join(root, "b.bin"))
	require.ErrorIs(t, err, context.Canceled)
}

func TestSPARE04_IncludeMatchGitDoesNotIgnoreIsWork(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, ".gitignore", "notes.txt\n", "ignore")
	commit(t, dir, ".worktreeinclude", "notes.txt\n", "include")
	writeFile(t, dir, "notes.txt", "same\n")
	f := newSpareFixture(t, dir, false)
	require.Equal(t, "same\n", readFile(t, sparePath(t, dir), "notes.txt"))
	writeFile(t, dir, ".gitignore", "") // the home folder no longer ignores it: the include would not copy it
	err := RepairSpare(ctx, f.options(), spareWB, nil)
	require.ErrorIs(t, err, ErrSpareDirty)
	assert.Contains(t, err.Error(), "notes.txt")
	assert.DirExists(t, sparePath(t, dir))
	f.noForce(t)
}

func TestSPARE04_IgnoredSymlinkIsWork(t *testing.T) {
	ctx := context.Background()
	dir := includeRepo(t)
	require.NoError(t, os.Remove(filepath.Join(dir, ".env")))
	require.NoError(t, os.Symlink("/etc/hosts", filepath.Join(dir, ".env")))
	f := newSpareFixture(t, dir, false)
	target, err := os.Readlink(filepath.Join(sparePath(t, dir), ".env"))
	require.NoError(t, err)
	require.Equal(t, "/etc/hosts", target)
	err = RepairSpare(ctx, f.options(), spareWB, nil)
	require.ErrorIs(t, err, ErrSpareDirty)
	assert.Contains(t, err.Error(), ".env")
	f.noForce(t)
}

func stagingLeft(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	var left []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), includeStagePrefix) {
			left = append(left, e.Name())
		}
	}
	return left
}

func TestSPARE19_LeftoverStagingFolderIsDisposable(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	assert.Contains(t, readFile(t, filepath.Join(dir, ".git", "info"), "exclude"), "\n/.watchtower-include-"+strings.Repeat("[0-9a-f]", 16)+"/\n")
	stage := filepath.Join(sparePath(t, dir), ".watchtower-include-0123456789abcdef")
	require.NoError(t, os.MkdirAll(filepath.Join(stage, "new"), 0o755))
	writeFile(t, filepath.Join(stage, "new"), "x.txt", "half a copy\n")
	require.NoError(t, markReady(ctx, f.options(), spareWB), "a staging folder is not dirt")
	require.NoError(t, RepairSpare(ctx, f.options(), spareWB, nil), "nor work")
	assert.NoDirExists(t, sparePath(t, dir))
	f.noForce(t)
}

func TestSPARE20_IncludeNamedOldIsReplaced(t *testing.T) {
	ctx := context.Background()
	for name, write := range map[string]func(dir, content string){
		"file": func(dir, content string) { writeFile(t, dir, "old", content) },
		"folder": func(dir, content string) {
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "old"), 0o755))
			writeFile(t, filepath.Join(dir, "old"), "f.txt", content)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			commit(t, dir, ".gitignore", "old\n", "ignore")
			commit(t, dir, ".worktreeinclude", "old\n", "include")
			write(dir, "v1\n")
			f := newSpareFixture(t, dir, true)
			if name == "folder" {
				require.NoError(t, os.RemoveAll(filepath.Join(dir, "old")))
			}
			write(dir, "v2\n")
			res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
			require.True(t, ok)
			require.True(t, res.Created, "%+v", res)
			assert.Empty(t, res.IncludeWarnings)
			got := filepath.Join(res.Path, "old")
			if name == "folder" {
				got = filepath.Join(got, "f.txt")
			}
			b, err := os.ReadFile(got)
			require.NoError(t, err)
			assert.Equal(t, "v2\n", string(b))
			assert.Empty(t, stagingLeft(t, res.Path))
			f.noForce(t)
		})
	}
}

func TestSPARE20_FailedPlacementKeepsTheOldCopy(t *testing.T) {
	ctx := context.Background()
	saved := renameInRoot
	t.Cleanup(func() { renameInRoot = saved })
	t.Run("old copy moved back", func(t *testing.T) {
		dir := includeRepo(t)
		f := newSpareFixture(t, dir, true)
		writeFile(t, dir, ".env", "KEY=2\n")
		renameInRoot = func(root *os.Root, from, to string) error {
			if to == ".env" && filepath.Base(from) == "new" {
				return os.ErrPermission
			}
			return saved(root, from, to)
		}
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		renameInRoot = saved
		require.True(t, ok)
		require.True(t, res.Created, "%+v", res)
		assert.Equal(t, "KEY=1\n", readFile(t, res.Path, ".env"), "the build's copy is back")
		require.NotEmpty(t, res.IncludeWarnings)
		assert.Contains(t, strings.Join(res.IncludeWarnings, "; "), ".env")
		assert.Empty(t, stagingLeft(t, res.Path))
		f.noForce(t)
	})
	t.Run("moving it back fails too", func(t *testing.T) {
		dir := includeRepo(t)
		f := newSpareFixture(t, dir, true)
		renameInRoot = func(root *os.Root, from, to string) error {
			if to == ".env" {
				return os.ErrPermission
			}
			return saved(root, from, to)
		}
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		renameInRoot = saved
		require.True(t, ok)
		left := stagingLeft(t, res.Path)
		require.Len(t, left, 1, "the staging folder holding the old copy stays")
		assert.Equal(t, "KEY=1\n", readFile(t, filepath.Join(res.Path, left[0], "bak"), ""))
		assert.Contains(t, strings.Join(res.IncludeWarnings, "; "), left[0])
		f.noForce(t)
	})
}

func TestSPARE21_SpareAgainAfterAClaimIsReady(t *testing.T) {
	ctx := context.Background()
	t.Run("after a claim", func(t *testing.T) {
		dir := newRepo(t)
		f := newSpareFixture(t, dir, true)
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		require.True(t, res.Created, "%+v", res)
		built, err := BuildSpare(ctx, f.options(), spareWB, nil)
		require.NoError(t, err, "%+v", built)
		require.NoError(t, markReady(ctx, f.options(), spareWB))
		_, state, err := FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareReady, state)
		again, ok := ClaimSpare(ctx, f.options(), spareWB, "t", nil)
		require.True(t, ok)
		assert.True(t, again.Created, "%+v", again)
		f.noForce(t)
	})
	t.Run("another worktree named spare-7 elsewhere", func(t *testing.T) {
		dir := newRepo(t)
		addWorktree(t, dir, "spare-7", "main")
		f := newSpareFixture(t, dir, true)
		_, state, err := FindSpare(ctx, f.options(), spareWB)
		require.NoError(t, err)
		assert.Equal(t, SpareReady, state)
		res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
		require.True(t, ok)
		assert.True(t, res.Created, "%+v", res)
		f.noForce(t)
	})
}

func TestSPARE18_SymbolicLeftoverDeletesOnlyItself(t *testing.T) {
	dir := newRepo(t)
	mainTip := gitIn(t, dir, "rev-parse", "main")
	gitIn(t, dir, "symbolic-ref", "refs/heads/wt/spare-7", "refs/heads/main")
	built, err := BuildSpare(context.Background(), options(dir, &recorder{}), spareWB, nil)
	require.NoError(t, err, "%+v", built)
	assert.Equal(t, mainTip, gitIn(t, dir, "rev-parse", "refs/heads/main"), "main survives")
	assert.Equal(t, "wt/spare-7", gitIn(t, built.Path, "branch", "--show-current"))
}

func TestSPARE18_DeletedBranchLeavesNoConfig(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, true)
	gitIn(t, dir, "config", "branch.wt/spare-7.description", "leftover")
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	assert.Empty(t, res.Warning)
	assert.False(t, hasBranch(t, dir, "wt/spare-7"))
	assert.NotContains(t, gitIn(t, dir, "config", "--list"), "branch.wt/spare-7.")
	f.noForce(t)
}

func TestSPARE22_IncludeNeverWritesThroughAnInnerSymlinkedFolder(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "other"), 0o755))
	writeFile(t, filepath.Join(dir, "other"), "cfg.env", "tracked\n")
	require.NoError(t, os.Symlink("other", filepath.Join(dir, "linked")))
	writeFile(t, dir, ".gitignore", "/linked/cfg.env\n")
	writeFile(t, dir, ".worktreeinclude", "linked/cfg.env\n")
	gitIn(t, dir, "add", "other", "linked", ".gitignore", ".worktreeinclude")
	gitIn(t, dir, "commit", "-q", "-m", "linked")
	// The home folder holds a real folder there; the commit, a symlink to
	// another tracked folder inside the worktree.
	require.NoError(t, os.Remove(filepath.Join(dir, "linked")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "linked"), 0o755))
	writeFile(t, filepath.Join(dir, "linked"), "cfg.env", "home\n")

	f := newSpareFixture(t, dir, true)
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	require.Len(t, res.IncludeWarnings, 1, "%+v", res)
	assert.Contains(t, res.IncludeWarnings[0], "linked/cfg.env")
	assert.Empty(t, res.Included)
	assert.Equal(t, "tracked\n", readFile(t, filepath.Join(res.Path, "other"), "cfg.env"), "the tracked file behind the link is untouched")
	entries, err := os.ReadDir(filepath.Join(res.Path, "other"))
	require.NoError(t, err)
	assert.Len(t, entries, 1)
	assert.Empty(t, gitIn(t, res.Path, "status", "--porcelain"))
	assert.Empty(t, stagingLeft(t, res.Path))
	f.noForce(t)
}

func TestSPARE19_OnlyAStagingFolderIsDisposable(t *testing.T) {
	ctx := context.Background()
	const notes, stageName = ".watchtower-include-notes", ".watchtower-include-0123456789abcdef"
	for name, c := range map[string]struct {
		entry string
		plant func(t *testing.T, spare string)
	}{
		"regular file":             {notes, func(t *testing.T, spare string) { writeFile(t, spare, notes, "mine\n") }},
		"file with a staging name": {stageName, func(t *testing.T, spare string) { writeFile(t, spare, stageName, "mine\n") }},
		"folder with another name": {notes, func(t *testing.T, spare string) {
			require.NoError(t, os.MkdirAll(filepath.Join(spare, notes), 0o755))
			writeFile(t, filepath.Join(spare, notes), "x.txt", "mine\n")
		}},
		"symlink with a staging name": {stageName, func(t *testing.T, spare string) {
			require.NoError(t, os.MkdirAll(filepath.Join(spare, "keep"), 0o755))
			writeFile(t, filepath.Join(spare, "keep"), "x.txt", "mine\n")
			require.NoError(t, os.Symlink("keep", filepath.Join(spare, stageName)))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			// The owner ignores these names too, so only the judge decides.
			commit(t, dir, ".gitignore", ".watchtower-include-*\nkeep/\n", "ignore")
			f := newSpareFixture(t, dir, false)
			spare := sparePath(t, dir)
			c.plant(t, spare)
			err := RepairSpare(ctx, f.options(), spareWB, nil)
			require.ErrorIs(t, err, ErrSpareDirty)
			assert.Contains(t, err.Error(), ".watchtower-include-")
			_, err = os.Lstat(filepath.Join(spare, c.entry))
			require.NoError(t, err, "the owner's entry is kept")
			f.noForce(t)
		})
	}
}

func TestSPARE19_StagingExcludeLineIsRootFoldersOnly(t *testing.T) {
	dir := newRepo(t)
	newSpareFixture(t, dir, false)
	spare := sparePath(t, dir)
	require.NoError(t, os.MkdirAll(filepath.Join(spare, "docs"), 0o755))
	writeFile(t, filepath.Join(spare, "docs"), ".watchtower-include-notes", "mine\n")
	writeFile(t, spare, ".watchtower-include-notes", "mine\n")
	require.NoError(t, os.MkdirAll(filepath.Join(spare, ".watchtower-include-mine"), 0o755))
	writeFile(t, filepath.Join(spare, ".watchtower-include-mine"), "x.txt", "mine\n")
	require.NoError(t, os.MkdirAll(filepath.Join(spare, ".watchtower-include-0123456789abcdef"), 0o755))
	writeFile(t, filepath.Join(spare, ".watchtower-include-0123456789abcdef"), "x.txt", "half\n")
	st := gitIn(t, spare, "status", "--porcelain", "--ignored", "--untracked-files=all")
	assert.Contains(t, st, "?? docs/.watchtower-include-notes", "a nested file is not ignored")
	assert.Contains(t, st, "?? .watchtower-include-notes", "a root file is not ignored")
	assert.Contains(t, st, "?? .watchtower-include-mine/x.txt", "a root folder under another name is not ignored")
	assert.Contains(t, st, "!! .watchtower-include-0123456789abcdef/", "a staging folder is")
}
