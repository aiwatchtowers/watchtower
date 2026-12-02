package workbenchgit

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids, not a security use
	"os"
	"path/filepath"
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
// only in case from a tracked one is tracked; with case-sensitive matching
// it is not.
func TestTrackedAtFoldsCaseWhenTheRepositoryIgnoresIt(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "Dir"), 0o755))
	commit(t, dir, filepath.Join("Dir", "File.txt"), "x\n", "file")
	r, err := open(options(dir, &recorder{}))
	require.NoError(t, err)
	gitIn(t, dir, "config", "core.ignorecase", "true")
	for rel, want := range map[string]bool{
		"Dir/File.txt": true, "dir/file.txt": true, "DIR": true, "dir/other.txt": false, "di": false,
	} {
		got, err := r.trackedAt(ctx, dir, filepath.FromSlash(rel))
		require.NoError(t, err)
		assert.Equal(t, want, got, rel)
	}
	gitIn(t, dir, "config", "core.ignorecase", "false")
	got, err := r.trackedAt(ctx, dir, filepath.FromSlash("dir/file.txt"))
	require.NoError(t, err)
	assert.False(t, got, "case-sensitive: another path")
	got, err = r.trackedAt(ctx, dir, filepath.FromSlash("Dir/File.txt"))
	require.NoError(t, err)
	assert.True(t, got)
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
