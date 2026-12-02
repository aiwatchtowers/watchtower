package workbenchgit

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids, not a security use
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unbuiltWithGitlink is a repository whose HEAD holds a gitlink at "sub"
// and a spare registered from it whose files read-tree wrote (index and
// all) while its marker still says "building": a prep killed after the
// checkout, mid-include.
func unbuiltWithGitlink(t *testing.T) (dir string, rec *recorder) {
	t.Helper()
	dir = newRepo(t)
	head := gitIn(t, dir, "rev-parse", "HEAD")
	gitIn(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub")
	gitIn(t, dir, "commit", "-q", "-m", "submodule")
	rec = &recorder{}
	_, _, err := RegisterSpare(context.Background(), options(dir, rec), spareWB, nil)
	require.NoError(t, err)
	gitIn(t, sparePath(t, dir), "read-tree", "-m", "-u", "HEAD")
	require.Equal(t, "7 building", markerOf(t, dir))
	return dir, rec
}

// Status never looks inside a submodule's folder: an unbuilt spare whose
// gitlink folder holds files the build never wrote (it populates no
// submodule) is kept, never force-removed; an empty one is the build's.
func TestSpareUnbuiltWithFilesInASubmoduleFolderIsKept(t *testing.T) {
	ctx := context.Background()
	dir, rec := unbuiltWithGitlink(t)
	spare := sparePath(t, dir)
	require.NoError(t, os.MkdirAll(filepath.Join(spare, "sub"), 0o755))
	writeFile(t, filepath.Join(spare, "sub"), "mine.txt", "mine\n")
	err := RepairSpare(ctx, options(dir, rec), spareWB, nil)
	require.ErrorIs(t, err, ErrSpareDirty)
	assert.Contains(t, err.Error(), "sub")
	assert.Equal(t, "mine\n", readFile(t, filepath.Join(spare, "sub"), "mine.txt"))
	(&spareFixture{dir: dir, rec: rec}).noForce(t)

	assert.True(t, emptyOrMissingDir(filepath.Join(t.TempDir(), "absent")))
	assert.True(t, emptyOrMissingDir(t.TempDir()))
	assert.False(t, emptyOrMissingDir(filepath.Join(spare, "sub")))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(t.TempDir(), link))
	assert.False(t, emptyOrMissingDir(link), "a symlink is not the build's empty folder")
}

// A claim that failed before its move leaves the workbench's spare on the
// session branch it recorded; that tree says nothing about who made
// wt/spare-<id>, so a retirement with OwnedBranchOnly keeps a spare branch
// without the build's record and notes it.
func TestSpareRetireAfterAFailedClaimKeepsAnUnrecordedSpareBranch(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, true)
	f.rec.fail = "worktree move"
	res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
	require.True(t, ok)
	require.NotEmpty(t, res.Error)
	f.rec.fail = ""
	require.Equal(t, "7 claim wt/s", markerOf(t, dir))
	gitIn(t, dir, "config", "--unset", spareBranchRecord(spareWB))

	got := RetireSpare(ctx, f.options(), spareWB, nil, SpareRetireOptions{OwnedBranchOnly: true})
	assert.NoDirExists(t, sparePath(t, dir), "the workbench's own tree goes")
	assert.True(t, hasBranch(t, dir, "wt/spare-7"), "a spare branch nothing vouches for stays")
	require.Len(t, got.Notes, 1, "%v", got.Notes)
	assert.Contains(t, got.Notes[0], "not made by the workbench's spare")
	f.noForce(t)
}

// A show-ref that fails for any reason but "absent" (exit 1) is never taken
// for an absent branch: it is a note.
func TestSpareRetireNotesAFailedBranchRead(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	gitIn(t, dir, "branch", "wt/spare-7")
	rec := &recorder{fail: "show-ref"}
	got := RetireSpare(ctx, options(dir, rec), spareWB, nil, SpareRetireOptions{OwnedBranchOnly: true})
	assert.True(t, hasBranch(t, dir, "wt/spare-7"))
	require.Len(t, got.Notes, 1, "%v", got.Notes)
	assert.Contains(t, got.Notes[0], "reading the branch wt/spare-7 failed")

	dir = newRepo(t) // no such branch: exit 1, nothing to say
	got = RetireSpare(ctx, options(dir, &recorder{}), spareWB, nil, SpareRetireOptions{OwnedBranchOnly: true})
	assert.Empty(t, got.Notes)
}

// The blob check hashes a file larger than its buffer as a stream and
// agrees with git; a file of other bytes or another size does not pass.
func TestFileIsBlobStreamsALargeFile(t *testing.T) {
	dir := newRepo(t)
	content := strings.Repeat("0123456789abcdef", 3*blobReadBuffer/16+7)
	writeFile(t, dir, "big.bin", content)
	want := headEntry{mode: "100644", oid: gitIn(t, dir, "hash-object", "big.bin")}
	path := filepath.Join(dir, "big.bin")
	assert.True(t, fileIsBlob(path, want, sha1.New))
	writeFile(t, dir, "big.bin", content+"x")
	assert.False(t, fileIsBlob(path, want, sha1.New), "grown")
	writeFile(t, dir, "big.bin", "X"+content[1:])
	assert.False(t, fileIsBlob(path, want, sha1.New), "other bytes")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink(filepath.Join(dir, "README.md"), path))
	assert.False(t, fileIsBlob(path, want, sha1.New), "a link is never followed")
}

// The build reads no full-tree status of the home folder: its caller, the
// prep, read it once already.
func TestSpareBuildRunsNoFullStatus(t *testing.T) {
	dir := newRepo(t)
	rec := &recorder{}
	built, err := BuildSpare(context.Background(), options(dir, rec), spareWB, nil)
	require.NoError(t, err, "%+v", built)
	assert.False(t, rec.ran("status"), "%v", rec.argv())
	assert.Equal(t, gitIn(t, dir, "rev-parse", "HEAD"), built.Base)
}

// On a case-insensitive repository (core.ignoreCase) a path that differs
// only in case from a tracked one is tracked — by simple folding, as
// strings.EqualFold matches, non-ASCII too (Σ σ ς); with case-sensitive
// matching only the exact candidate, or a folder with a tracked child, is.
func TestHeadPathsFoldCaseWhenTheRepositoryIgnoresIt(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "Dir"), 0o755))
	commit(t, dir, filepath.Join("Dir", "File.txt"), "x\n", "file")
	commit(t, dir, "Σa.txt", "s\n", "sigma")
	r, err := open(options(dir, &recorder{}))
	require.NoError(t, err)
	gitIn(t, dir, "config", "core.ignorecase", "true")
	h := &headPaths{r: r, dest: dir}
	for rel, want := range map[string]bool{
		"Dir/File.txt": true, "dir/file.txt": true, "DIR": true, "dir/other.txt": false, "di": false, "README.md": true,
		"σa.txt": true, "ςA.TXT": true, "sa.txt": false,
	} {
		got, err := h.tracks(ctx, filepath.FromSlash(rel))
		require.NoError(t, err)
		assert.Equal(t, want, got, rel)
	}
	assert.Equal(t, foldKey("Σ"), foldKey("ς"))
	assert.Equal(t, foldKey("σ"), foldKey("ς"))

	gitIn(t, dir, "config", "core.ignorecase", "false")
	cands := []string{"dir/file.txt", "Dir/File.txt", "Dir", "Dir/none", "a*", "σa.txt"}
	h = &headPaths{r: r, dest: dir, candidates: cands}
	for rel, want := range map[string]bool{
		"dir/file.txt": false, "Dir/File.txt": true, "Dir": true, "Dir/none": false, "a*": false, "σa.txt": false,
	} {
		got, err := h.tracks(ctx, filepath.FromSlash(rel))
		require.NoError(t, err)
		assert.Equal(t, want, got, rel)
	}
}

// A claim re-copying N include paths reads core.ignoreCase and HEAD's
// paths once, not once per path (the click path).
func TestClaimReadsHeadPathsOnceForEveryInclude(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	names := []string{"a.env", "b.env", "c.env", "d.env"}
	writeFile(t, dir, ".gitignore", strings.Join(names, "\n")+"\n")
	writeFile(t, dir, ".worktreeinclude", strings.Join(names, "\n")+"\n")
	gitIn(t, dir, "add", ".gitignore", ".worktreeinclude")
	gitIn(t, dir, "commit", "-q", "-m", "include")
	for _, n := range names {
		writeFile(t, dir, n, "KEY=1\n")
	}
	for _, ignoreCase := range []string{"true", "false"} {
		t.Run("core.ignorecase="+ignoreCase, func(t *testing.T) {
			dir := dir
			if ignoreCase == "false" {
				dir = newRepo(t)
				writeFile(t, dir, ".gitignore", strings.Join(names, "\n")+"\n")
				writeFile(t, dir, ".worktreeinclude", strings.Join(names, "\n")+"\n")
				gitIn(t, dir, "add", ".gitignore", ".worktreeinclude")
				gitIn(t, dir, "commit", "-q", "-m", "include")
				for _, n := range names {
					writeFile(t, dir, n, "KEY=1\n")
				}
			}
			gitIn(t, dir, "config", "core.ignorecase", ignoreCase)
			f := newSpareFixture(t, dir, true)
			rec := &recorder{}
			f.rec = rec
			res, ok := ClaimSpare(ctx, f.options(), spareWB, "s", nil)
			require.True(t, ok)
			require.True(t, res.Created, "%+v", res)
			assert.ElementsMatch(t, names, res.Included, "%+v", res)
			config, lsTree := 0, 0
			for _, c := range rec.argv() {
				if slices.Contains(c, "core.ignorecase") {
					config++
				}
				if slices.Contains(c, "ls-tree") {
					lsTree++
				}
			}
			assert.LessOrEqual(t, config, 1)
			assert.LessOrEqual(t, lsTree, 1)
		})
	}
}

// A folder reached only through a symlinked component of the destination
// (/a/link → /b/c/d) holds it too.
func TestHoldsSeesAncestorsBehindASymlink(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	target := filepath.Join(root, "b", "c", "d")
	require.NoError(t, os.MkdirAll(filepath.Join(target, "wt"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a"), 0o755))
	require.NoError(t, os.Symlink(target, filepath.Join(root, "a", "link")))
	dest := filepath.Join(root, "a", "link", "wt")
	assert.True(t, holds(filepath.Join(root, "b", "c"), dest))
	assert.True(t, holds(filepath.Join(root, "b"), dest))
	assert.True(t, holds(filepath.Join(root, "a"), dest), "the given path's own ancestors still count")
	assert.False(t, holds(filepath.Join(root, "a", "other"), dest))
}

// The prep's last check before its installer writes: the built, unmarked
// spare is its own checkout and the session folder a real folder in it; a
// .git naming another git dir, a symlinked session folder, a folder outside
// the spare, or a spare that is not the workbench's built one is refused.
func TestCheckSpareCheckout(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	spare := sparePath(t, dir)
	require.NoError(t, CheckSpareCheckout(ctx, f.options(), spareWB, spare))
	require.NoError(t, os.MkdirAll(filepath.Join(spare, "app"), 0o755))
	require.NoError(t, CheckSpareCheckout(ctx, f.options(), spareWB, filepath.Join(spare, "app")))
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(spare, "linked")))
	require.Error(t, CheckSpareCheckout(ctx, f.options(), spareWB, filepath.Join(spare, "linked")))
	require.Error(t, CheckSpareCheckout(ctx, f.options(), spareWB, outside))
	require.NoError(t, os.Remove(filepath.Join(spare, "linked")))

	admin := spareAdmin(t, dir)
	require.NoError(t, writeSpareMarker(admin, spareWB, spareMarkerBuilding))
	require.Error(t, CheckSpareCheckout(ctx, f.options(), spareWB, spare), "not built")
	require.NoError(t, writeSpareMarker(admin, spareWB+1))
	require.Error(t, CheckSpareCheckout(ctx, f.options(), spareWB, spare), "another workbench's")
	require.NoError(t, writeSpareMarker(admin, spareWB))
	gitIn(t, spare, "switch", "-q", "-c", "other")
	require.Error(t, CheckSpareCheckout(ctx, f.options(), spareWB, spare), "switched")
	gitIn(t, spare, "switch", "-q", "wt/spare-7")

	other := addWorktree(t, dir, "other2", "main")
	gitDir := gitIn(t, other, "rev-parse", "--absolute-git-dir")
	require.NoError(t, os.WriteFile(filepath.Join(spare, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644))
	require.Error(t, CheckSpareCheckout(ctx, f.options(), spareWB, spare))
}

// Only the checkout that held a missing folder (a file strictly below it
// tracked there) is the one to retire its spare from: an enclosing
// repository that merely contains the path, a submodule or a blob at the
// path itself, or a pathspec pattern is not; a symlinked parent of the
// folder asked from is resolved as git resolves the top level.
func TestHeldMissingFolder(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "app"), 0o755))
	commit(t, dir, filepath.Join("app", "a.txt"), "a\n", "app")
	commit(t, dir, "blob", "b\n", "blob")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "x1"), 0o755))
	commit(t, dir, filepath.Join("x1", "f.txt"), "f\n", "x1")
	head := gitIn(t, dir, "rev-parse", "HEAD")
	gitIn(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub")
	gitIn(t, dir, "commit", "-q", "-m", "submodule")
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "app")))
	for missing, want := range map[string]bool{
		filepath.Join(dir, "app"):   true,
		filepath.Join(dir, "inner"): false, // never tracked: another repository's place
		filepath.Join(dir, "sub"):   false,
		filepath.Join(dir, "blob"):  false,
		filepath.Join(dir, "x?"):    false, // a literal name, no pattern
	} {
		top, held, err := HeldMissingFolder(ctx, dir, missing)
		require.NoError(t, err)
		assert.Equal(t, dir, top)
		assert.Equal(t, want, held, missing)
	}
	_, held, err := HeldMissingFolder(ctx, dir, filepath.Dir(dir))
	require.NoError(t, err)
	assert.False(t, held, "above the top")

	link := filepath.Join(t.TempDir(), "projects")
	require.NoError(t, os.Symlink(dir, link))
	top, held, err := HeldMissingFolder(ctx, link, filepath.Join(link, "app"))
	require.NoError(t, err)
	assert.Equal(t, dir, top)
	assert.True(t, held, "asked through a symlinked parent")

	plain := t.TempDir()
	top, held, err = HeldMissingFolder(ctx, plain, filepath.Join(plain, "app"))
	require.NoError(t, err)
	assert.Empty(t, top)
	assert.False(t, held, "no repository")
}

// A retirement that keeps something on purpose (work in the spare) is no
// failure; a git removal that fails is (SpareRemoval.Err).
func TestRetireSpareTellsKeptFromFailed(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	f := newSpareFixture(t, dir, false)
	writeFile(t, sparePath(t, dir), "notes.txt", "mine\n")
	got := RetireSpare(ctx, f.options(), spareWB, nil, SpareRetireOptions{})
	assert.NotEmpty(t, got.Notes)
	assert.NoError(t, got.Err, "kept for its work")

	dir = newRepo(t)
	f = newSpareFixture(t, dir, false)
	f.rec.fail = "worktree remove"
	got = RetireSpare(ctx, f.options(), spareWB, nil, SpareRetireOptions{})
	assert.Error(t, got.Err)
	assert.DirExists(t, sparePath(t, dir))
}
