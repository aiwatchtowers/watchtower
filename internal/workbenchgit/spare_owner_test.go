package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"slices"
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
		if slices.Contains(args, "read-tree") {
			key = "read-tree"
		}
		if key != "worktree add" && key != "read-tree" {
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

// killPopulate makes the build's read-tree stop half-way, as a killed prep
// does: one file written with its commit's bytes, no index, a stale
// index.lock. extra runs in the spare before the kill.
func killPopulate(t *testing.T, dir string, extra func(spare string)) *recorder {
	t.Helper()
	rec := &recorder{fail: "--git-dir="} // the pinned read-tree is the build's only such call
	rec.before = func(args []string) {
		if slices.Contains(args, "read-tree") {
			spare := sparePath(t, dir)
			writeFile(t, spare, "README.md", "hello\n")
			require.NoError(t, os.WriteFile(filepath.Join(spareAdmin(t, dir), "index.lock"), nil, 0o644))
			if extra != nil {
				extra(spare)
			}
		}
	}
	return rec
}

// A prep killed half-way through writing the spare's files leaves a tree
// that reads as dirty (some files, no index, a stale index.lock): only the
// build wrote there, so the next repair removes it and the build runs again.
// An unbuilt spare is never marked ready nor claimed.
func TestSpareKilledMidPopulateIsRemovedAndBuiltAgain(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, "b.txt", "b\n", "b")
	rec := killPopulate(t, dir, nil)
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

// The forced removal of an unbuilt spare never takes what the build did
// not write: an untracked file of the owner's, a file whose bytes are not
// its commit's, or one with another mode keeps the spare (ErrSpareDirty).
func TestSpareUnbuiltWithForeignFilesIsKept(t *testing.T) {
	ctx := context.Background()
	for name, extra := range map[string]func(spare string){
		"untracked file":   func(spare string) { writeFile(t, spare, "notes.txt", "mine\n") },
		"edited file":      func(spare string) { writeFile(t, spare, "b.txt", "mine\n") },
		"file made a link": func(spare string) { require.NoError(t, os.Symlink("README.md", filepath.Join(spare, "b.txt"))) },
		"executable bit": func(spare string) {
			writeFile(t, spare, "b.txt", "b\n")
			require.NoError(t, os.Chmod(filepath.Join(spare, "b.txt"), 0o755))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			commit(t, dir, "b.txt", "b\n", "b")
			rec := killPopulate(t, dir, extra)
			_, err := BuildSpare(ctx, options(dir, rec), spareWB, nil)
			require.Error(t, err)
			rec.fail, rec.before = "", nil
			require.ErrorIs(t, RepairSpare(ctx, options(dir, rec), spareWB, nil), ErrSpareDirty)
			assert.DirExists(t, sparePath(t, dir))
			assert.True(t, hasBranch(t, dir, "wt/spare-7"))
			(&spareFixture{dir: dir, rec: rec}).noForce(t)
		})
	}
	t.Run("same bytes as its commit pass", func(t *testing.T) {
		dir := newRepo(t)
		commit(t, dir, "b.txt", "b\n", "b")
		rec := killPopulate(t, dir, func(spare string) { writeFile(t, spare, "b.txt", "b\n") })
		_, err := BuildSpare(ctx, options(dir, rec), spareWB, nil)
		require.Error(t, err)
		rec.fail, rec.before = "", nil
		require.NoError(t, RepairSpare(ctx, options(dir, rec), spareWB, nil))
		assert.NoDirExists(t, sparePath(t, dir))
	})
}

// The populate names the spare's own admin dir and directory to git: with
// its .git file gone just before, read-tree still writes only the spare and
// never the home checkout. A folder whose .git is gone is no longer the
// spare's own checkout: it is not marked built nor handed to the installer
// (the marker stays "building" for the repair).
func TestSparePopulateIsPinnedToItsOwnCheckout(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	commit(t, dir, "b.txt", "b\n", "b")
	writeFile(t, dir, "b.txt", "owner's edit\n")
	homeIndex, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	require.NoError(t, err)
	rec := &recorder{}
	b, res, err := RegisterSpare(ctx, options(dir, rec), spareWB, nil)
	require.NoError(t, err, "%+v", res)
	admin := spareAdmin(t, dir)
	rec.before = func(args []string) {
		if slices.Contains(args, "read-tree") {
			require.NoError(t, os.Remove(filepath.Join(res.Path, ".git")))
		}
	}
	_, err = b.Populate(ctx)
	require.ErrorContains(t, err, "no longer the spare's checkout")
	var pinned []string
	for _, c := range rec.argv() {
		if slices.Contains(c, "read-tree") {
			pinned = c
		}
	}
	require.NotEmpty(t, pinned)
	assert.Equal(t, "--git-dir="+admin, pinned[0])
	assert.Equal(t, "--work-tree="+res.Path, pinned[1])
	assert.Equal(t, "b\n", readFile(t, res.Path, "b.txt"))
	assert.Equal(t, "owner's edit\n", readFile(t, dir, "b.txt"), "the home checkout is untouched")
	nowIndex, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	require.NoError(t, err)
	assert.Equal(t, homeIndex, nowIndex, "the home index is untouched")
	assert.Equal(t, "7 building", strings.TrimSpace(readFile(t, admin, spareMarkerName)))
}

// A folder put at the spare's path in place of its checkout (its .git names
// another git dir) gets no file: the populate refuses before read-tree, and
// again before the folder is marked built and handed to the installer.
func TestSparePopulateRefusesASwappedFolder(t *testing.T) {
	ctx := context.Background()
	for name, swap := range map[string]struct {
		afterReadTree bool
		do            func(t *testing.T, dir, spare string)
	}{
		"a clone in its place": {false, func(t *testing.T, dir, spare string) {
			require.NoError(t, os.RemoveAll(spare))
			gitIn(t, dir, "clone", "-q", dir, spare)
		}},
		".git pointed elsewhere after the files": {true, func(t *testing.T, dir, spare string) {
			other := addWorktree(t, dir, "other", "main")
			gitDir := gitIn(t, other, "rev-parse", "--absolute-git-dir")
			require.NoError(t, os.WriteFile(filepath.Join(spare, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			rec := &recorder{}
			b, res, err := RegisterSpare(ctx, options(dir, rec), spareWB, nil)
			require.NoError(t, err, "%+v", res)
			admin := spareAdmin(t, dir)
			if swap.afterReadTree {
				rec.before = func(args []string) {
					if len(args) > 0 && args[0] == "ls-files" { // the include, after read-tree
						rec.before = nil
						swap.do(t, dir, res.Path)
					}
				}
				writeFile(t, dir, includeFile, "x\n") // makes the include list (ls-files) run
			} else {
				swap.do(t, dir, res.Path)
			}
			_, err = b.Populate(ctx)
			require.ErrorContains(t, err, "no longer the spare's checkout")
			assert.Equal(t, "7 building", strings.TrimSpace(readFile(t, admin, spareMarkerName)))
			ranReadTree := slices.ContainsFunc(rec.argv(), func(c []string) bool { return slices.Contains(c, "read-tree") })
			assert.Equal(t, swap.afterReadTree, ranReadTree)
		})
	}
}

// A populate whose registration is no longer this build's (marker gone or
// changed) writes nothing.
func TestSparePopulateRefusesARegistrationThatIsNotItsOwn(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	rec := &recorder{}
	b, res, err := RegisterSpare(ctx, options(dir, rec), spareWB, nil)
	require.NoError(t, err, "%+v", res)
	require.NoError(t, os.Remove(filepath.Join(spareAdmin(t, dir), spareMarkerName)))
	_, err = b.Populate(ctx)
	require.Error(t, err)
	assert.False(t, slices.ContainsFunc(rec.argv(), func(c []string) bool { return slices.Contains(c, "read-tree") }))
	assert.NoFileExists(t, filepath.Join(res.Path, "README.md"))
}

// Only the exact marker forms are valid; anything else is no marker.
func TestSpareMarkerParsesOnlyExactForms(t *testing.T) {
	admin := t.TempDir()
	for content, want := range map[string]spareMarker{
		"7\n":                  {found: true, id: 7},
		"7 building\n":         {found: true, id: 7, building: true},
		"7 claim wt/s-2\n":     {found: true, id: 7, claim: "wt/s-2"},
		"7":                    {},
		"7 ready\n":            {},
		"7 building x\n":       {},
		"7  building\n":        {},
		" 7\n":                 {},
		"07\n":                 {},
		"-7\n":                 {},
		"7 claim main\n":       {},
		"7 claim wt/\n":        {},
		"7 claim wt/s x\n":     {},
		"7 claim wt/spare-3\n": {},
		"7 claim wt/spare\n":   {},
		"7 claim wt/S\n":       {},
		"7 claim wt/a/b\n":     {},
		"7 claim wt/-a\n":      {},
		"7\n\n":                {},
		"7\r\n":                {},
		"":                     {},
		"seven\n":              {},
	} {
		require.NoError(t, os.WriteFile(filepath.Join(admin, spareMarkerName), []byte(content), 0o600))
		assert.Equal(t, want, readSpareMarker(admin), "%q", content)
	}
}

// A retirement with OwnedBranchOnly leaves a wt/spare-<id> branch that no
// spare of the workbench's is on and that carries no build record — the
// owner's own branch of that name — and notes it; a build's leftover goes.
func TestSpareRetireKeepsABranchThatIsNotTheBuilds(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	gitIn(t, dir, "branch", "wt/spare-7")
	got := RetireSpare(ctx, options(dir, &recorder{}), spareWB, nil, SpareRetireOptions{OwnedBranchOnly: true})
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
	require.Len(t, got.Notes, 1)
	assert.Contains(t, got.Notes[0], "not made by the workbench's spare")

	dir = newRepo(t)
	f := newSpareFixture(t, dir, false)
	gitIn(t, dir, "worktree", "remove", sparePath(t, dir))
	got = RetireSpare(ctx, f.options(), spareWB, nil, SpareRetireOptions{OwnedBranchOnly: true})
	assert.Empty(t, got.Notes)
	assert.False(t, hasBranch(t, dir, "wt/spare-7"), "the build's own leftover branch goes")
}

// A retirement while a prep holds the builder lock leaves a spare still
// being built to that prep.
func TestSpareRetireLeavesABuildInProgress(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	_, _, err := RegisterSpare(ctx, options(dir, &recorder{}), spareWB, nil)
	require.NoError(t, err)
	got := RetireSpare(ctx, options(dir, &recorder{}), spareWB, nil, SpareRetireOptions{BuildRunning: true})
	assert.DirExists(t, sparePath(t, dir))
	assert.Equal(t, sparePath(t, dir), got.Kept)
	require.Len(t, got.Notes, 1)
	assert.Contains(t, got.Notes[0], "a prep is building the spare")
	got = RetireSpare(ctx, options(dir, &recorder{}), spareWB, nil, SpareRetireOptions{})
	assert.Empty(t, got.Notes)
	assert.NoDirExists(t, sparePath(t, dir))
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
