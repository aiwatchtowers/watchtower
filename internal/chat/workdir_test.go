package chat

import (
	"os"
	"path/filepath"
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
	assert.Equal(t, physical, DatabaseFile(db2), "the opened file, absolute")
	assert.Empty(t, DatabaseFile(db.OpenTestDB(t)), "an in-memory database has no file")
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
			require.ErrorAs(t, RemoveOrphanChatWorkDirs(d, ws), &wd)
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
	removed, err := removeIfFree(dir)
	require.NoError(t, err)
	assert.False(t, removed)
	assert.DirExists(t, dir, "the run's folder is never removed under it")
	release()
}

// A delete that does not name its conversations (a meeting's, an idea's, a
// workbench's) removes every orphan folder of its database, waiting for a
// run as RemoveChatWorkDir does, and leaves the live chats' folders.
func TestChatWorkDir_RemoveOrphansAfterAnUnnamedDelete(t *testing.T) {
	dbPath := testDBPath(t)
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	live := insertConversation(t, d)
	for _, c := range []int64{live, live + 1, live + 2} {
		_, err := EnsureChatWorkDir(dbPath, c)
		require.NoError(t, err)
	}
	release, err := HoldChatWorkDir(dbPath, live+2)
	require.NoError(t, err)
	polled, tick := fakeWorkDirClock(t, 200*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- RemoveOrphanChatWorkDirs(d, dbPath) }()
	<-polled
	assert.NoDirExists(t, ChatWorkDir(dbPath, live+1))
	assert.DirExists(t, ChatWorkDir(dbPath, live+2), "waited for its run")
	release()
	tick <- time.Time{}
	require.NoError(t, <-done)
	assert.NoDirExists(t, ChatWorkDir(dbPath, live+2))
	assert.DirExists(t, ChatWorkDir(dbPath, live))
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
	removed, err := removeIfFree(dir)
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
	removed, err := removeIfFree(ChatWorkDir(ws, 13))
	require.NoError(t, err)
	assert.False(t, removed)
	b()
	removed, err = removeIfFree(ChatWorkDir(ws, 13))
	require.NoError(t, err)
	assert.True(t, removed)
}
