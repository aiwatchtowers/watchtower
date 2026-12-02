package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// A folder remove that moves the home while a prep holds the builder flock
// (here: during the round's delay, before the prep reads the home) leaves
// the old home's spare still marked "building" to that prep. The prep read
// the home as its round began, so it retires that spare at the end of the
// round, under the folder lock, before it lets the flock go.
func TestSpareRoundRetiresTheOldHomesBuildLeftToIt(t *testing.T) {
	f := newWorktreeFixture(t)
	ctx := context.Background()
	_, _, err := workbenchgit.RegisterSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, nil) // a killed prep's
	require.NoError(t, err)
	spare := filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg)
	other := t.TempDir()
	dbPath := f.dbPath(t)
	spareRoundStarted = func() {
		spareRoundStarted = nil
		_, database, err := openJiraCmdDB()
		require.NoError(t, err)
		defer database.Close()
		_, err = database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, other, f.id)
		require.NoError(t, err)
		// What the folder remove does next: the builder flock is held.
		left := removeWorkbenchSpare(ctx, dbPath, &db.Workbench{ID: f.id, FolderPath: f.folder}, nil, nil, true)
		require.Equal(t, spare, left.Kept, "%v", left.Notes)
	}
	t.Cleanup(func() { spareRoundStarted = nil })

	assert.Empty(t, runSpare(t, f.idArg))
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
	assert.NoDirExists(t, spare)
	assert.Empty(t, strings.TrimSpace(gitOut(t, f.folder, "branch", "--list", "wt/spare-"+f.idArg)))
}

// A round whose home did not change retires nothing: the spare it built is
// ready.
func TestSpareRoundKeepsTheSpareOfAnUnchangedHome(t *testing.T) {
	f := newWorktreeFixture(t)
	assert.Empty(t, runSpare(t, f.idArg))
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
}

// A builder flock that cannot be read at all is not "a prep is running":
// a spare still being built is left (nothing proves no build runs), and the
// failure is said in a note.
func TestRemoveWorkbenchSpareNotesAnUnreadableBuilderLock(t *testing.T) {
	f := newWorktreeFixture(t)
	ctx := context.Background()
	_, _, err := workbenchgit.RegisterSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, nil)
	require.NoError(t, err)
	dbPath := f.dbPath(t)
	require.NoError(t, os.MkdirAll(spareLockPath(dbPath, f.id), 0o755)) // a folder: no lock file opens
	got := removeWorkbenchSpare(ctx, dbPath, &db.Workbench{ID: f.id, FolderPath: f.folder}, nil, nil, true)
	assert.NotEmpty(t, got.Kept)
	assert.Contains(t, strings.Join(got.Notes, " "), "could not be checked")
}

// Locating the home folder moves the home: the old home's spare worktree is
// retired as a folder remove retires it. Locate takes only a folder gone
// from its path, so git is asked from the checkout that held it.
func TestFolderLocateOfTheHomeRetiresItsSpare(t *testing.T) {
	f := newFolderFixture(t)
	repo := gitBranchRepo(t)
	home := filepath.Join(repo, "app")
	require.NoError(t, os.MkdirAll(home, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, "a.txt"), []byte("a\n"), 0o644))
	gitOut(t, repo, "add", "app")
	gitOut(t, repo, "commit", "-q", "-m", "app")
	pid, err := f.database.CreateWorkbench("real", home)
	require.NoError(t, err)
	f.pid, f.app = pid, home
	ctx := context.Background()
	o := workbenchgit.Options{Folder: home}
	built, err := workbenchgit.BuildSpare(ctx, o, pid, nil)
	require.NoError(t, err, "%+v", built)
	head, err := workbenchgit.SpareCleanHead(ctx, o, pid)
	require.NoError(t, err)
	require.NoError(t, workbenchgit.LockSpareAt(ctx, o, pid, head))
	require.NoError(t, os.RemoveAll(home))
	moved := repoDir(t, "app-moved")

	out, errOut, err := runFolder(t, "locate", "--workbench", f.id(), "--folder", home, "--to", moved, "--json")
	require.NoError(t, err, errOut)
	res := decodeFolderResult(t, out)
	require.True(t, res.OK, out)
	assert.Empty(t, res.Notes, out)
	assert.NoDirExists(t, built.Path)
	assert.Empty(t, strings.TrimSpace(gitOut(t, repo, "branch", "--list", "wt/"+workbenchgit.SpareName(pid))))
	wb, err := f.database.GetWorkbench(pid)
	require.NoError(t, err)
	assert.Equal(t, moved, wb.FolderPath)
}

// A folder remove that moves the home just after the prep read it and
// before the prep takes the flock, then finds the flock held and leaves the
// building spare: the prep read the home before its flock, so it still
// retires that spare.
func TestSpareRoundReadsTheHomeBeforeItsFlock(t *testing.T) {
	f := newWorktreeFixture(t)
	ctx := context.Background()
	_, _, err := workbenchgit.RegisterSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, nil)
	require.NoError(t, err)
	spare := filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg)
	other := t.TempDir()
	dbPath := f.dbPath(t)
	spareHomeRead = func() { // the remove moves the home
		spareHomeRead = nil
		_, database, err := openJiraCmdDB()
		require.NoError(t, err)
		defer database.Close()
		_, err = database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, other, f.id)
		require.NoError(t, err)
	}
	spareRoundStarted = func() { // then finds the flock held
		spareRoundStarted = nil
		left := removeWorkbenchSpare(ctx, dbPath, &db.Workbench{ID: f.id, FolderPath: f.folder}, nil, nil, true)
		require.Equal(t, spare, left.Kept, "%v", left.Notes)
	}
	t.Cleanup(func() { spareHomeRead, spareRoundStarted = nil, nil })

	assert.Empty(t, runSpare(t, f.idArg))
	assert.NoDirExists(t, spare)
}

// What the round's retirement leaves (a spare holding the owner's file) is
// its ordinary outcome, not a prep failure: nothing on stderr or in the log.
func TestSpareRoundRetireNotesAreNoFailure(t *testing.T) {
	f := newWorktreeFixture(t)
	ctx := context.Background()
	_, _, err := workbenchgit.RegisterSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, nil)
	require.NoError(t, err)
	spare := filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg)
	require.NoError(t, os.WriteFile(filepath.Join(spare, "notes.txt"), []byte("mine\n"), 0o600))
	other := t.TempDir()
	dbPath := f.dbPath(t)
	spareRoundStarted = func() {
		spareRoundStarted = nil
		_, database, err := openJiraCmdDB()
		require.NoError(t, err)
		defer database.Close()
		_, err = database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, other, f.id)
		require.NoError(t, err)
		removeWorkbenchSpare(ctx, dbPath, &db.Workbench{ID: f.id, FolderPath: f.folder}, nil, nil, true)
	}
	t.Cleanup(func() { spareRoundStarted = nil })

	assert.Empty(t, runSpare(t, f.idArg))
	assert.FileExists(t, filepath.Join(spare, "notes.txt"), "the owner's file stays")
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	if b, err := os.ReadFile(syncLogFilePath(cfg)); err == nil {
		assert.NotContains(t, string(b), "was not prepared")
	}
}

// Locating the home to another folder of the same checkout retires nothing:
// the spare's path is the new home's too, and its prep keeps it.
func TestFolderLocateWithinTheCheckoutKeepsTheSpare(t *testing.T) {
	f := newFolderFixture(t)
	repo := gitBranchRepo(t)
	home := filepath.Join(repo, "app")
	require.NoError(t, os.MkdirAll(home, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, "a.txt"), []byte("a\n"), 0o644))
	gitOut(t, repo, "add", "app")
	gitOut(t, repo, "commit", "-q", "-m", "app")
	pid, err := f.database.CreateWorkbench("real", home)
	require.NoError(t, err)
	f.pid, f.app = pid, home
	ctx := context.Background()
	o := workbenchgit.Options{Folder: home}
	built, err := workbenchgit.BuildSpare(ctx, o, pid, nil)
	require.NoError(t, err, "%+v", built)
	moved := filepath.Join(repo, "app2")
	require.NoError(t, os.Rename(home, moved))

	out, errOut, err := runFolder(t, "locate", "--workbench", f.id(), "--folder", home, "--to", moved, "--json")
	require.NoError(t, err, errOut)
	require.True(t, decodeFolderResult(t, out).OK, out)
	assert.DirExists(t, built.Path, "the same checkout's spare stays")
}
