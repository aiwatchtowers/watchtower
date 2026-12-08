package chat

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// insertConversation adds a chat conversation and returns its id.
func insertConversation(t *testing.T, d *db.DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// fakeWorkDirClock replaces the delete's wait seams: each poll moves the
// clock by step and reports itself on polled before it returns.
func fakeWorkDirClock(t *testing.T, step time.Duration) (polled chan struct{}, tick chan time.Time) {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	polled, tick = make(chan struct{}, 1), make(chan time.Time)
	prevNow, prevAfter := chatWorkDirNow, chatWorkDirAfter
	chatWorkDirNow = func() time.Time { return now }
	chatWorkDirAfter = func(d time.Duration) <-chan time.Time {
		assert.Equal(t, 200*time.Millisecond, d, "the delete polls every 200 ms")
		now = now.Add(step)
		polled <- struct{}{}
		return tick
	}
	t.Cleanup(func() { chatWorkDirNow, chatWorkDirAfter = prevNow, prevAfter })
	return polled, tick
}

func TestChatWorkDir_PathIsPrivateAndNeverALink(t *testing.T) {
	ws := testDBPath(t)
	assert.Equal(t, filepath.Join(filepath.Dir(ws), "chat-work", "watchtower.db", "42"), ChatWorkDir(ws, 42))
	dir, err := EnsureChatWorkDir(ws, 42)
	require.NoError(t, err)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	_, err = EnsureChatWorkDir(ws, 0)
	require.Error(t, err)

	require.NoError(t, os.Symlink(t.TempDir(), ChatWorkDir(ws, 43)))
	_, err = EnsureChatWorkDir(ws, 43)
	var wd *WorkDirError
	require.ErrorAs(t, err, &wd, "a planted link is never the chat's folder")
	_, err = EnsureChatWorkDir("watchtower.db", 44)
	require.Error(t, err, "a relative database path makes no folder")
}

// testDBPath is a database file path in a fresh folder (the file itself
// need not exist).
func testDBPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "watchtower.db")
}

// Two database files in one folder keep their chats' folders apart: a
// sweep on one never removes the other's (#2595 fix round 1, P1-6).
func TestChatWorkDir_OneFolderPerDatabase(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	da, err := db.Open(a)
	require.NoError(t, err)
	t.Cleanup(func() { _ = da.Close() })
	db2, err := db.Open(b)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db2.Close() })
	conv := insertConversation(t, db2) // lives in b only
	_, err = EnsureChatWorkDir(a, conv)
	require.NoError(t, err)
	_, err = EnsureChatWorkDir(b, conv)
	require.NoError(t, err)
	assert.NotEqual(t, ChatWorkDir(a, conv), ChatWorkDir(b, conv))

	n, err := SweepChatWorkDirs(db2, b)
	require.NoError(t, err)
	assert.Zero(t, n, "b's chat lives")
	n, err = SweepChatWorkDirs(da, a)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "a has no such conversation")
	assert.NoDirExists(t, ChatWorkDir(a, conv))
	assert.DirExists(t, ChatWorkDir(b, conv), "a's sweep never touches b's folder")
	physical, err := filepath.EvalSymlinks(b)
	require.NoError(t, err)
	file, err := DatabaseFile(db2)
	require.NoError(t, err)
	assert.Equal(t, physical, file, "the opened file, absolute")
	file, err = DatabaseFile(db.OpenTestDB(t))
	require.NoError(t, err)
	assert.Empty(t, file, "an in-memory database has no file")
}

// A failed read of the handle's file is an error, never taken for a
// database with no file — which would send the run to the shared neutral
// folder and skip every clean-up (#2595 fix round 2, codex P2-5).
func TestChatWorkDir_DatabaseFileErrorIsNotFileless(t *testing.T) {
	d, err := db.Open(testDBPath(t))
	require.NoError(t, err)
	require.NoError(t, d.Close())
	file, err := DatabaseFile(d)
	require.Error(t, err)
	assert.Empty(t, file)
	require.Error(t, RemoveFreeChatWorkDirs(d, []int64{1}), "a clean-up fails loudly")
}

// A chat-work level that is a link (or another user's) is never walked:
// create refuses it, and the delete and the sweep remove nothing through
// it — nothing outside the chat-work tree is ever deleted (#2595 fix round
// 1, P1-5).
func TestChatWorkDir_LinkedParentIsNeverFollowed(t *testing.T) {
	d := db.OpenTestDB(t)
	for _, level := range []string{"chat-work", "chat-work/watchtower.db"} {
		t.Run(level, func(t *testing.T) {
			ws := testDBPath(t)
			elsewhere := t.TempDir()
			victim := filepath.Join(elsewhere, "77")
			require.NoError(t, os.MkdirAll(victim, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("x"), 0o600))
			link := filepath.Join(filepath.Dir(ws), level)
			require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
			require.NoError(t, os.Symlink(elsewhere, link))

			_, err := EnsureChatWorkDir(ws, 78)
			var wd *WorkDirError
			require.ErrorAs(t, err, &wd)
			require.ErrorAs(t, RemoveChatWorkDir(ws, 77), &wd)
			_, err = SweepChatWorkDirs(d, ws)
			require.ErrorAs(t, err, &wd)
			assert.FileExists(t, filepath.Join(victim, "keep.txt"), "nothing outside the tree goes")
		})
	}
}

// A clean-up that locked a folder the path no longer names (another
// clean-up removed it and a run made it again meanwhile) removes nothing:
// the run's new folder stays (#2595 fix round 1, P2-8).
func TestChatWorkDir_RemovalSkipsAFolderRecreatedUnderIt(t *testing.T) {
	ws := testDBPath(t)
	dir, err := EnsureChatWorkDir(ws, 14)
	require.NoError(t, err)
	var release func()
	chatWorkDirOpenedHook = func(string) {
		chatWorkDirOpenedHook = nil
		require.NoError(t, os.RemoveAll(dir)) // the other clean-up
		r, err := HoldChatWorkDir(ws, 14)     // a run starting at once
		require.NoError(t, err)
		release = r
	}
	t.Cleanup(func() { chatWorkDirOpenedHook = nil })
	removed, err := removeIfFree(ws, 14)
	require.NoError(t, err)
	assert.False(t, removed)
	assert.DirExists(t, dir, "the run's folder is never removed under it")
	release()
}

// A CLI delete (a workbench's) removes the folders of the chats it
// deleted without waiting: a held one is left for the daemon's sweep, and
// another chat's folder — even an orphan — is never touched (#2595 fix
// round 2, codex P2-6).
func TestChatWorkDir_RemoveFreeTakesOnlyTheNamedChats(t *testing.T) {
	dbPath := testDBPath(t)
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	file, err := DatabaseFile(d)
	require.NoError(t, err)
	for _, c := range []int64{5, 6, 7} {
		_, err := EnsureChatWorkDir(file, c)
		require.NoError(t, err)
	}
	release, err := HoldChatWorkDir(file, 6)
	require.NoError(t, err)
	t.Cleanup(release)
	require.NoError(t, RemoveFreeChatWorkDirs(d, []int64{5, 6}))
	assert.NoDirExists(t, ChatWorkDir(file, 5))
	assert.DirExists(t, ChatWorkDir(file, 6), "held: left for the sweep")
	assert.DirExists(t, ChatWorkDir(file, 7), "an orphan it did not delete")
}

// A chat-work level swapped for a link while a delete waits for a run is
// refused on the next try: nothing outside the tree is removed (#2595 fix
// round 2, codex P1-1 / opus M-A).
func TestChatWorkDir_ParentSwappedBetweenTriesIsRefused(t *testing.T) {
	for _, level := range []string{"chat-work", "chat-work/watchtower.db"} {
		t.Run(level, func(t *testing.T) {
			ws := testDBPath(t)
			release, err := HoldChatWorkDir(ws, 31)
			require.NoError(t, err)
			elsewhere := t.TempDir()
			victim := filepath.Join(elsewhere, "watchtower.db", "31")
			if level != "chat-work" {
				victim = filepath.Join(elsewhere, "31")
			}
			require.NoError(t, os.MkdirAll(victim, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("x"), 0o600))
			polled, tick := fakeWorkDirClock(t, 200*time.Millisecond)
			done := make(chan error, 1)
			go func() { done <- RemoveChatWorkDir(ws, 31) }()
			<-polled // the first try found it held
			release()
			swapped := filepath.Join(filepath.Dir(ws), level)
			require.NoError(t, os.Rename(swapped, swapped+".moved"))
			require.NoError(t, os.Symlink(elsewhere, swapped))
			tick <- time.Time{}
			var wd *WorkDirError
			require.ErrorAs(t, <-done, &wd)
			assert.FileExists(t, filepath.Join(victim, "keep.txt"), "nothing outside the tree goes")
		})
	}
}

// A chat-work level swapped between the removal's look at it and its open
// — for a link, or for another real folder holding a chat of the same id —
// is refused: each level is opened relative to its parent's descriptor,
// never through a link, and checked on the opened descriptor to be the
// folder looked at (#2595 fix rounds 3 and 4). Nothing outside the tree is
// removed.
func TestChatWorkDir_OuterLevelSwappedAroundTheOpen(t *testing.T) {
	for _, level := range []string{ChatWorkDirName, "watchtower.db"} {
		for _, swap := range []string{"link", "folder"} {
			t.Run(level+" for a "+swap, func(t *testing.T) {
				ws := testDBPath(t)
				_, err := EnsureChatWorkDir(ws, 33)
				require.NoError(t, err)
				elsewhere := t.TempDir()
				victim := filepath.Join(elsewhere, "watchtower.db", "33")
				if level != ChatWorkDirName {
					victim = filepath.Join(elsewhere, "33")
				}
				require.NoError(t, os.MkdirAll(victim, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("x"), 0o600))
				path := filepath.Join(filepath.Dir(ws), ChatWorkDirName)
				if level != ChatWorkDirName {
					path = chatWorkRoot(ws)
				}
				var setup error
				chatWorkDirStepHook = func(step string) {
					if step != "level "+level {
						return
					}
					chatWorkDirStepHook = nil
					setup = os.Rename(path, path+".real")
					if swap == "link" {
						setup = errors.Join(setup, os.Symlink(elsewhere, path))
					} else {
						setup = errors.Join(setup, os.Rename(elsewhere, path))
					}
				}
				t.Cleanup(func() { chatWorkDirStepHook = nil })
				_, err = removeIfFree(ws, 33)
				require.NoError(t, setup)
				var wd *WorkDirError
				require.ErrorAs(t, err, &wd)
				if swap == "folder" {
					victim = filepath.Join(path, strings.TrimPrefix(victim, elsewhere))
				}
				assert.FileExists(t, filepath.Join(victim, "keep.txt"), "nothing outside the tree goes")
			})
		}
	}
}

// A FIFO swapped in at a chat-work level between the removal's look and
// its open never hangs it: the level is opened as a folder, non-blocking,
// and refused at once (#2595 fix round 4, codex P2).
func TestChatWorkDir_FIFOAtAChatWorkLevelNeverHangs(t *testing.T) {
	for _, level := range []string{ChatWorkDirName, "watchtower.db"} {
		t.Run(level, func(t *testing.T) {
			ws := testDBPath(t)
			_, err := EnsureChatWorkDir(ws, 38)
			require.NoError(t, err)
			path := filepath.Join(filepath.Dir(ws), ChatWorkDirName)
			if level != ChatWorkDirName {
				path = chatWorkRoot(ws)
			}
			var setup error
			chatWorkDirStepHook = func(step string) {
				if step == "level "+level {
					chatWorkDirStepHook = nil
					setup = errors.Join(os.Rename(path, path+".real"), syscall.Mkfifo(path, 0o600))
				}
			}
			t.Cleanup(func() { chatWorkDirStepHook = nil })
			_, err = removeIfFree(ws, 38)
			require.NoError(t, setup)
			var wd *WorkDirError
			require.ErrorAs(t, err, &wd)
			assert.DirExists(t, filepath.Join(path+".real"), "nothing removed")
		})
	}
}

// An open folder that cannot be handed to its root (no /dev/fd) is an
// error, never read as "already gone": the folder stays, and the sweep
// does not count it as removed (#2595 fix round 5, codex P2).
func TestChatWorkDir_DescriptorHandoffFailureRemovesNothing(t *testing.T) {
	prev := chatWorkDirFDDir
	chatWorkDirFDDir = filepath.Join(t.TempDir(), "no-fd") + "/"
	t.Cleanup(func() { chatWorkDirFDDir = prev })
	ws := testDBPath(t)
	dir, err := EnsureChatWorkDir(ws, 40)
	require.NoError(t, err)
	removed, err := removeIfFree(ws, 40)
	require.ErrorIs(t, err, errDescriptorRoot)
	assert.NotErrorIs(t, err, os.ErrNotExist)
	assert.False(t, removed)
	n, err := SweepChatWorkDirs(db.OpenTestDB(t), ws)
	require.ErrorIs(t, err, errDescriptorRoot)
	assert.Zero(t, n, "nothing was removed")
	assert.DirExists(t, dir)
}

// A level or a chat's folder that cannot be opened for a reason other than
// a swap (here: no permission) fails with that cause — never reported as
// "it changed" (#2595 fix round 4, codex P3).
func TestChatWorkDir_OpenFailureKeepsItsCause(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens a folder of mode 0")
	}
	for _, what := range []string{"level", "chat"} {
		t.Run(what, func(t *testing.T) {
			ws := testDBPath(t)
			dir, err := EnsureChatWorkDir(ws, 39)
			require.NoError(t, err)
			locked := dir
			if what == "level" {
				locked = chatWorkRoot(ws)
			}
			require.NoError(t, os.Chmod(locked, 0))
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
			_, err = removeIfFree(ws, 39)
			require.ErrorIs(t, err, fs.ErrPermission)
			var wd *WorkDirError
			assert.False(t, errors.As(err, &wd), "not a swap: %v", err)
		})
	}
}

// A FIFO at a conversation's name — there before the removal looks, or
// swapped in between its look and its open — never hangs a delete or the
// sweep: it is removed as an entry, or the open is refused at once (#2595
// fix round 3, codex P2).
func TestChatWorkDir_FIFOAtTheConversationNameNeverHangs(t *testing.T) {
	d := db.OpenTestDB(t)
	ws := testDBPath(t)
	_, err := EnsureChatWorkDir(ws, 36)
	require.NoError(t, err)
	fifo := ChatWorkDir(ws, 35)
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	_, err = SweepChatWorkDirs(d, ws)
	require.NoError(t, err)
	require.NoError(t, RemoveChatWorkDir(ws, 35))
	_, err = os.Lstat(fifo)
	assert.ErrorIs(t, err, os.ErrNotExist)

	dir, err := EnsureChatWorkDir(ws, 34)
	require.NoError(t, err)
	chatWorkDirStepHook = func(step string) {
		if step == "lstat" {
			require.NoError(t, os.Remove(dir))
			require.NoError(t, syscall.Mkfifo(dir, 0o600))
		}
	}
	t.Cleanup(func() { chatWorkDirStepHook = nil })
	var wd *WorkDirError
	require.ErrorAs(t, RemoveChatWorkDir(ws, 34), &wd, "a swap stops the delete, no retry")
}

// A conversation folder swapped for another between the removal's look and
// its open stops the delete with an error at once: it is not polled until
// the wait runs out (#2595 fix round 3, sonnet r2).
func TestChatWorkDir_SwapMidDeleteStopsAtOnce(t *testing.T) {
	ws := testDBPath(t)
	dir, err := EnsureChatWorkDir(ws, 37)
	require.NoError(t, err)
	polled, _ := fakeWorkDirClock(t, 200*time.Millisecond)
	// The hook runs on the delete's goroutine: its setup error comes back
	// to the test's (no FailNow off it). Unbuffered: the delete waits in
	// the hook until the test took the result, so done cannot win the
	// select below.
	setup := make(chan error)
	chatWorkDirStepHook = func(step string) {
		if step == "lstat" {
			chatWorkDirStepHook = nil
			setup <- errors.Join(os.Rename(dir, dir+".old"), os.Mkdir(dir, 0o700))
		}
	}
	t.Cleanup(func() { chatWorkDirStepHook = nil })
	done := make(chan error, 1)
	go func() { done <- RemoveChatWorkDir(ws, 37) }()
	select {
	case err := <-setup:
		require.NoError(t, err)
	case err := <-done:
		t.Fatalf("the delete ended before the swap: %v", err)
	case <-polled:
		t.Fatal("the delete polled before the swap")
	}
	select {
	case err := <-done:
		var wd *WorkDirError
		require.ErrorAs(t, err, &wd)
	case <-polled:
		t.Fatal("the delete polled again after the swap")
	}
}

// A level swapped for a link after the removal's check but before its open
// of the conversation's folder is noticed: the removal works from the
// checked folder's descriptor, never the path again.
func TestChatWorkDir_RemovalWorksFromTheCheckedFolder(t *testing.T) {
	ws := testDBPath(t)
	dir, err := EnsureChatWorkDir(ws, 32)
	require.NoError(t, err)
	elsewhere := t.TempDir()
	victim := filepath.Join(elsewhere, "32")
	require.NoError(t, os.MkdirAll(victim, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("x"), 0o600))
	root := chatWorkRoot(ws)
	chatWorkDirOpenedHook = func(string) {
		chatWorkDirOpenedHook = nil
		require.NoError(t, os.Rename(root, root+".moved"))
		require.NoError(t, os.Symlink(elsewhere, root))
	}
	t.Cleanup(func() { chatWorkDirOpenedHook = nil })
	_, err = removeIfFree(ws, 32)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(victim, "keep.txt"), "nothing outside the tree goes")
	assert.NoDirExists(t, filepath.Join(root+".moved", "32"), "the checked folder's own chat went")
	_ = dir
}

// A run with no folder of its own works in the neutral dir only while it is
// a private folder of ours, as the warm session checks (#2595 fix round 1,
// P2-7).
func TestChatWorkDir_NeutralDirMustBePrivate(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := PrepareNeutralWorkDir(nil)
	require.NoError(t, err)
	assert.Equal(t, NeutralWorkDir(), dir)
	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.Symlink(t.TempDir(), dir))
	_, err = PrepareNeutralWorkDir(nil)
	var wd *WorkDirError
	require.ErrorAs(t, err, &wd, "a planted link")
	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.WriteFile(dir, nil, 0o600))
	_, err = PrepareNeutralWorkDir(nil)
	require.ErrorAs(t, err, &wd, "a file")
}

// TestChatCwd_WorkbenchFolderOrOwn: a chat with a workbench works in its
// home folder (nothing of its own is made); without one, or when the
// workbench or its folder is gone, in its own folder.
func TestChatCwd_WorkbenchFolderOrOwn(t *testing.T) {
	d := db.OpenTestDB(t)
	ws := testDBPath(t)
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("Acme", folder)
	require.NoError(t, err)

	cwd, own, err := ChatCwd(d, ws, 5, wb)
	require.NoError(t, err)
	assert.Equal(t, folder, cwd)
	assert.False(t, own)
	assert.NoDirExists(t, ChatWorkDir(ws, 5))

	cwd, own, err = ChatCwd(d, ws, 5, 0)
	require.NoError(t, err)
	assert.Equal(t, ChatWorkDir(ws, 5), cwd)
	assert.True(t, own)
	assert.DirExists(t, cwd)

	require.NoError(t, os.RemoveAll(folder))
	cwd, own, err = ChatCwd(d, ws, 6, wb)
	require.NoError(t, err)
	assert.Equal(t, ChatWorkDir(ws, 6), cwd, "a home folder gone from disk")
	assert.True(t, own)

	require.NoError(t, d.DeleteWorkbench(wb))
	cwd, own, err = ChatCwd(d, ws, 7, wb)
	require.NoError(t, err)
	assert.Equal(t, ChatWorkDir(ws, 7), cwd, "a deleted workbench")
	assert.True(t, own)
}

// TestChatCwd_UnreachableWorkbenchFolderFailsTheRun (#2595 final review,
// codex P1-4, P2-8): a home folder that is there but cannot be checked (no
// access) fails the run with a *WorkbenchFolderError — never the own
// folder's fallback, never the delete advice of a *WorkDirError.
func TestChatCwd_UnreachableWorkbenchFolderFailsTheRun(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	d := db.OpenTestDB(t)
	ws := testDBPath(t)
	parent := t.TempDir()
	folder, err := db.ResolveWorkbenchFolder(parent, nil)
	require.NoError(t, err)
	folder = filepath.Join(folder, "repo")
	require.NoError(t, os.Mkdir(folder, 0o700))
	wb, err := d.CreateWorkbench("Acme", folder)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(filepath.Dir(folder), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(folder), 0o700) })

	_, _, err = ChatCwd(d, ws, 5, wb)
	var wf *WorkbenchFolderError
	require.ErrorAs(t, err, &wf)
	assert.Equal(t, folder, wf.Dir)
	var wd *WorkDirError
	assert.NotErrorAs(t, err, &wd)
	assert.NoDirExists(t, ChatWorkDir(ws, 5), "no fallback to the own folder")
}

// TestEnsureChatWorkDir_RefusesAnOpenFolder (#2595 final review, codex
// P2-7, residual P1-1/P1-2): a chat-work level that was already there and
// open to others is refused, at each level, and left as it is (never
// chmodded by path).
func TestEnsureChatWorkDir_RefusesAnOpenFolder(t *testing.T) {
	ws := testDBPath(t)
	dir := ChatWorkDir(ws, 3)
	for _, level := range []string{filepath.Dir(filepath.Dir(dir)), filepath.Dir(dir), dir} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.Chmod(level, 0o770))
		_, err := EnsureChatWorkDir(ws, 3)
		var wd *WorkDirError
		require.ErrorAs(t, err, &wd, level)
		assert.Equal(t, level, wd.Dir)
		info, err := os.Stat(level)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o770), info.Mode().Perm(), "nothing chmodded: %s", level)
		require.NoError(t, os.Chmod(level, 0o700))
	}
	_, err := EnsureChatWorkDir(ws, 3)
	require.NoError(t, err, "a private folder is used")
}

// TestChatCwd_WorkbenchFolderUnderAFileFallsBack (residual P2-5): a home
// folder whose parent became a file (ENOTDIR) is gone, like a missing one:
// the chat works in its own folder.
func TestChatCwd_WorkbenchFolderUnderAFileFallsBack(t *testing.T) {
	d := db.OpenTestDB(t)
	ws := testDBPath(t)
	root, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	parent := filepath.Join(root, "p")
	require.NoError(t, os.Mkdir(parent, 0o700))
	folder := filepath.Join(parent, "repo")
	require.NoError(t, os.Mkdir(folder, 0o700))
	wb, err := d.CreateWorkbench("Acme", folder)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(parent))
	require.NoError(t, os.WriteFile(parent, nil, 0o600))

	cwd, own, err := ChatCwd(d, ws, 8, wb)
	require.NoError(t, err)
	assert.Equal(t, ChatWorkDir(ws, 8), cwd)
	assert.True(t, own)
}

// TestChatWorkDir_DeleteWaitsForLiveTurn (spec failure table "Conversation
// deleted during a live turn"): the delete polls while the run holds the
// folder and removes it once the run let go.
func TestChatWorkDir_DeleteWaitsForLiveTurn(t *testing.T) {
	ws := testDBPath(t)
	release, err := HoldChatWorkDir(ws, 9)
	require.NoError(t, err)
	dir := ChatWorkDir(ws, 9)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "draft.md"), []byte("x"), 0o600))
	polled, tick := fakeWorkDirClock(t, 200*time.Millisecond)

	done := make(chan error, 1)
	go func() { done <- RemoveChatWorkDir(ws, 9) }()
	<-polled
	assert.DirExists(t, dir, "never removed under a live run")
	tick <- time.Time{}
	<-polled
	assert.DirExists(t, dir)
	release()
	tick <- time.Time{}
	require.NoError(t, <-done)
	assert.NoDirExists(t, dir)

	require.NoError(t, RemoveChatWorkDir(ws, 9), "a missing folder is no error")
}

// TestChatWorkDir_LeaseOutlivesTTLLeavesFolderForSweep: a run that still
// holds the folder after the wait (a lease's staleness bound) keeps it; the
// delete returns no error, and the next start's sweep removes it once the
// run is gone — the conversation row is gone by then.
func TestChatWorkDir_LeaseOutlivesTTLLeavesFolderForSweep(t *testing.T) {
	d := db.OpenTestDB(t)
	ws := testDBPath(t)
	release, err := HoldChatWorkDir(ws, 11)
	require.NoError(t, err)
	polled, tick := fakeWorkDirClock(t, 20*time.Second)
	done := make(chan error, 1)
	go func() { done <- RemoveChatWorkDir(ws, 11) }()
	polls := 0
	for finished := false; !finished; {
		select {
		case <-polled:
			polls++
			tick <- time.Time{}
		case err := <-done:
			require.NoError(t, err)
			finished = true
		}
	}
	assert.Equal(t, 3, polls, "60 s of 20 s polls, then it gives up")
	assert.DirExists(t, ChatWorkDir(ws, 11))

	n, err := SweepChatWorkDirs(d, ws)
	require.NoError(t, err)
	assert.Zero(t, n, "the sweep leaves a held folder too")
	release()
	n, err = SweepChatWorkDirs(d, ws)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.NoDirExists(t, ChatWorkDir(ws, 11))
}

// TestChatWorkDir_SweepRemovesOrphans: the start-up sweep removes the own
// folders of conversations that no longer exist, and nothing else.
func TestChatWorkDir_SweepRemovesOrphans(t *testing.T) {
	d := db.OpenTestDB(t)
	ws := testDBPath(t)
	live := insertConversation(t, d)
	for _, conv := range []int64{live, live + 1, live + 2} {
		_, err := EnsureChatWorkDir(ws, conv)
		require.NoError(t, err)
	}
	root := chatWorkRoot(ws)
	for _, other := range []string{"notes", "0042"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, other), 0o700))
	}
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, "99999")))

	n, err := SweepChatWorkDirs(d, ws)
	require.NoError(t, err)
	assert.Equal(t, 3, n, "two orphans and a planted link")
	assert.DirExists(t, ChatWorkDir(ws, live))
	assert.NoDirExists(t, ChatWorkDir(ws, live+1))
	assert.NoDirExists(t, ChatWorkDir(ws, live+2))
	assert.DirExists(t, filepath.Join(root, "notes"))
	assert.DirExists(t, filepath.Join(root, "0042"))

	n, err = SweepChatWorkDirs(d, testDBPath(t))
	require.NoError(t, err)
	assert.Zero(t, n, "no chat-work folder yet")
}

// A delete that removes the folder between a run's open and its lock: the
// run notices the folder it locked is no longer the one at the path and
// takes the new one, so the run never works in a folder no delete can see.
func TestChatWorkDir_HoldRetakesAFolderRemovedBeforeItsLock(t *testing.T) {
	ws := testDBPath(t)
	dir := ChatWorkDir(ws, 12)
	opened := 0
	chatWorkDirOpenedHook = func(string) {
		if opened == 0 {
			require.NoError(t, os.RemoveAll(dir))
		}
		opened++
	}
	t.Cleanup(func() { chatWorkDirOpenedHook = nil })
	release, err := HoldChatWorkDir(ws, 12)
	require.NoError(t, err)
	t.Cleanup(release)
	assert.Equal(t, 2, opened)
	assert.DirExists(t, dir)
	removed, err := removeIfFree(ws, 12)
	require.NoError(t, err)
	assert.False(t, removed, "the run holds the folder at the path")
}

// Two runs of one conversation (a warm session and a one-shot) hold its
// folder together; the delete waits for both.
func TestChatWorkDir_TwoRunsShareTheFolder(t *testing.T) {
	ws := testDBPath(t)
	a, err := HoldChatWorkDir(ws, 13)
	require.NoError(t, err)
	b, err := HoldChatWorkDir(ws, 13)
	require.NoError(t, err)
	a()
	removed, err := removeIfFree(ws, 13)
	require.NoError(t, err)
	assert.False(t, removed)
	b()
	removed, err = removeIfFree(ws, 13)
	require.NoError(t, err)
	assert.True(t, removed)
}

// The removal's open classifies a swap by the refusal itself and by the kind
// of the entry now at the name, not by its inode only: on Linux a FIFO made
// right after the folder's removal can get the folder's inode number, and
// the open fails with ENOTDIR while the name still reads as "the same file".
func TestChatWorkDir_OpenSwappedClassification(t *testing.T) {
	base := t.TempDir()
	dirPath := filepath.Join(base, "dir")
	require.NoError(t, os.Mkdir(dirPath, 0o700))
	looked, err := os.Lstat(dirPath)
	require.NoError(t, err)
	other := filepath.Join(base, "other")
	require.NoError(t, os.Mkdir(other, 0o700))
	otherInfo, err := os.Lstat(other)
	require.NoError(t, err)
	fifo := filepath.Join(base, "fifo")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	fifoInfo, err := os.Lstat(fifo)
	require.NoError(t, err)

	wrap := func(e error) error {
		return fmt.Errorf("x: %w", &fs.PathError{Op: "openat", Path: "34", Err: e})
	}
	// The refusal of a non-folder or a link is a swap even when the name
	// still reads as the folder looked at (inode reuse).
	assert.True(t, openSwapped(wrap(syscall.ENOTDIR), looked, looked))
	assert.True(t, openSwapped(wrap(syscall.ELOOP), looked, looked))
	assert.True(t, openSwapped(wrap(syscall.ENOTDIR), looked, nil))
	// Another failure is a swap only when the entry changed.
	assert.True(t, openSwapped(wrap(syscall.EACCES), looked, otherInfo))
	assert.True(t, openSwapped(wrap(syscall.EACCES), looked, fifoInfo))
	assert.False(t, openSwapped(wrap(syscall.EACCES), looked, looked))
	assert.False(t, openSwapped(wrap(syscall.EIO), looked, nil))
}
