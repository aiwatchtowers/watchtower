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

// spareAdmin is the spare's admin dir under the repository's common dir.
func spareAdmin(t *testing.T, dir string) string {
	t.Helper()
	admin, err := adminDirOf(paths{commonDir: filepath.Join(top(t, dir), ".git")}, sparePath(t, dir))
	require.NoError(t, err)
	return admin
}

func markerOf(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(spareAdmin(t, dir), spareMarkerName))
	require.NoError(t, err)
	return strings.TrimSpace(string(raw))
}

// The build registers the spare with no checkout under the repository's
// worktree lock, marks it "building" before it lets the lock go, and writes
// the files outside the lock; the marker says "built" at the end.
func TestSpareBuildRegistersUnderTheLockAndPopulatesOutsideIt(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	common := filepath.Join(top(t, dir), ".git")
	rec := &recorder{}
	lockedAt := map[string]bool{}
	rec.before = func(args []string) {
		key := strings.Join(args[:min(2, len(args))], " ")
		if key != "worktree add" && args[0] != "read-tree" {
			return
		}
		unlock, free, err := tryLockWorktrees(common)
		require.NoError(t, err)
		if free {
			unlock()
		}
		lockedAt[key] = !free
	}
	b, res, err := RegisterSpare(ctx, options(dir, rec), spareWB, nil)
	require.NoError(t, err, "%+v", res)
	assert.Equal(t, spareWB, readSpareMarker(spareAdmin(t, dir)).id)
	assert.Equal(t, "7 building", markerOf(t, dir))
	assert.NoFileExists(t, filepath.Join(res.Path, "README.md"), "no file written under the lock")
	built, err := b.Populate(ctx)
	require.NoError(t, err, "%+v", built)
	assert.Equal(t, "hello\n", readFile(t, built.Path, "README.md"))
	assert.Equal(t, "7", markerOf(t, dir))
	assert.True(t, lockedAt["worktree add"], "the registration holds the worktree lock")
	assert.False(t, lockedAt["read-tree"], "the files are written outside it")
	var add []string
	for _, c := range rec.argv() {
		if len(c) > 1 && c[0] == "worktree" && c[1] == "add" {
			add = c
		}
	}
	assert.Contains(t, add, "--no-checkout")
	assert.False(t, rec.ran("reset"), "never reset --hard (PROJ-18)")
	(&spareFixture{dir: dir, rec: rec}).noForce(t)
	require.NoError(t, markReady(ctx, options(dir, rec), spareWB))
	_, state, err := FindSpare(ctx, options(dir, rec), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareReady, state)
}

// A prep killed half-way through writing the spare's files leaves a tree
// that reads as dirty (some files, no index, a stale index.lock): only the
// build wrote there, so the next repair removes it and the build runs again.
// An unbuilt spare is never marked ready nor claimed.
func TestSpareKilledMidPopulateIsRemovedAndBuiltAgain(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, "b.txt", "b\n", "b")
	rec := &recorder{fail: "read-tree"}
	rec.before = func(args []string) {
		if args[0] == "read-tree" { // half the files, then the kill
			writeFile(t, sparePath(t, dir), "README.md", "hel")
			require.NoError(t, os.WriteFile(filepath.Join(spareAdmin(t, dir), "index.lock"), nil, 0o644))
		}
	}
	_, err := BuildSpare(ctx, options(dir, rec), spareWB, nil)
	require.Error(t, err)
	assert.Equal(t, "7 building", markerOf(t, dir))
	rec.fail, rec.before = "", nil
	_, err = SpareCleanHead(ctx, options(dir, rec), spareWB)
	require.Error(t, err, "never marked ready")
	gitIn(t, dir, "worktree", "lock", "--reason", SpareReadyReason(spareWB), sparePath(t, dir))
	_, state, err := FindSpare(ctx, options(dir, rec), spareWB)
	require.NoError(t, err)
	assert.Equal(t, SpareBroken, state, "a ready lock on an unbuilt spare is not ready")
	_, ok := ClaimSpare(ctx, options(dir, rec), spareWB, "s", nil)
	assert.False(t, ok)
	_, reusable, err := SpareReusable(ctx, options(dir, rec), spareWB, nil)
	require.NoError(t, err)
	assert.False(t, reusable)

	require.NoError(t, RepairSpare(ctx, options(dir, rec), spareWB, nil))
	assert.NoDirExists(t, sparePath(t, dir))
	assert.False(t, hasBranch(t, dir, "wt/spare-7"))
	built, err := BuildSpare(ctx, options(dir, rec), spareWB, nil)
	require.NoError(t, err, "%+v", built)
	assert.Equal(t, "b\n", readFile(t, built.Path, "b.txt"))
}

// The unfinished build's removal still never loses a commit (R7).
func TestSpareUnbuiltWithACommitOfItsOwnIsKept(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	rec := &recorder{}
	_, _, err := RegisterSpare(ctx, options(dir, rec), spareWB, nil)
	require.NoError(t, err)
	spare := sparePath(t, dir)
	gitIn(t, spare, "read-tree", "HEAD")
	gitIn(t, spare, "commit", "-q", "--allow-empty", "-m", "own")
	require.ErrorIs(t, RepairSpare(ctx, options(dir, rec), spareWB, nil), ErrSpareDirty)
	assert.DirExists(t, spare)
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
}

// A tree at the spare's path that is not marked as the workbench's — made
// by hand on wt/spare-<id>, or marked but moved to another branch — is
// someone else's: never ready, claimed, repaired or deleted, and named.
func TestSpareForeignTreeSurvivesEverything(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func(t *testing.T, dir string){
		"hand-made on the spare branch": func(t *testing.T, dir string) {
			gitIn(t, dir, "worktree", "add", "-q", "-b", "wt/spare-7", sparePath(t, dir))
		},
		"marked, on another branch": func(t *testing.T, dir string) {
			_, err := BuildSpare(ctx, options(dir, &recorder{}), spareWB, nil)
			require.NoError(t, err)
			gitIn(t, sparePath(t, dir), "checkout", "-q", "-b", "mine")
		},
		"another workbench's marker": func(t *testing.T, dir string) {
			_, err := BuildSpare(ctx, options(dir, &recorder{}), spareWB, nil)
			require.NoError(t, err)
			require.NoError(t, writeSpareMarker(spareAdmin(t, dir), 8))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			setup(t, dir)
			spare := sparePath(t, dir)
			writeFile(t, spare, "notes.txt", "mine\n")
			gitIn(t, dir, "worktree", "lock", "--reason", SpareReadyReason(spareWB), spare)
			rec := &recorder{}
			o := options(dir, rec)

			_, state, err := FindSpare(ctx, o, spareWB)
			require.NoError(t, err)
			assert.Equal(t, SpareBroken, state)
			_, ok := ClaimSpare(ctx, o, spareWB, "s", nil)
			assert.False(t, ok)
			assert.True(t, isLocked(t, dir, spare), "a claim never touches it")
			_, unmarked, err := SpareUnmarked(ctx, o, spareWB)
			require.NoError(t, err)
			assert.False(t, unmarked)
			require.ErrorIs(t, RepairSpare(ctx, o, spareWB, nil), ErrSpareForeign)
			got := DeleteSpare(ctx, o, spareWB, nil)
			require.Len(t, got.Notes, 1)
			assert.Contains(t, got.Notes[0], "not Watchtower's spare")
			assert.Equal(t, "mine\n", readFile(t, spare, "notes.txt"))
			assert.True(t, listsWorktree(t, dir, spare))
			(&spareFixture{dir: dir, rec: rec}).noForce(t)
		})
	}
}

// The build refuses a .claude or .claude/worktrees that is not a real
// folder: git's mkdir -p would follow the symlink out of the repository.
func TestSpareBuildRefusesASymlinkedWorktreesFolder(t *testing.T) {
	ctx := context.Background()
	for _, link := range []string{".claude", ".claude/worktrees"} {
		t.Run(link, func(t *testing.T) {
			dir := newRepo(t)
			outside := t.TempDir()
			at := filepath.Join(top(t, dir), filepath.FromSlash(link))
			require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o755))
			require.NoError(t, os.Symlink(outside, at))
			rec := &recorder{}
			_, err := BuildSpare(ctx, options(dir, rec), spareWB, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "not a real folder")
			entries, err := os.ReadDir(outside)
			require.NoError(t, err)
			assert.Empty(t, entries, "nothing made through the link")
			for _, c := range rec.argv() {
				assert.False(t, len(c) > 1 && c[0] == "worktree" && c[1] == "add", "no worktree add")
			}
		})
	}
}

// A claim's worktree carries no spare marker once it is moved; a claim
// that fails at its move leaves a tree the next repair takes back.
func TestSpareClaimDropsTheMarker(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, true)
	admin := spareAdmin(t, dir)
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.True(t, res.Created, "%+v", res)
	assert.NoFileExists(t, filepath.Join(admin, spareMarkerName))
	assert.Empty(t, res.Warning)
}
