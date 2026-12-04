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
	ws := t.TempDir()
	assert.Equal(t, filepath.Join(ws, "chat-work", "42"), ChatWorkDir(ws, 42))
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
}

// TestChatCwd_WorkbenchFolderOrOwn: a chat with a workbench works in its
// home folder (nothing of its own is made); without one, or when the
// workbench or its folder is gone, in its own folder.
func TestChatCwd_WorkbenchFolderOrOwn(t *testing.T) {
	d := db.OpenTestDB(t)
	ws := t.TempDir()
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
	ws := t.TempDir()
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
	ws := t.TempDir()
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
	ws := t.TempDir()
	live := insertConversation(t, d)
	for _, conv := range []int64{live, live + 1, live + 2} {
		_, err := EnsureChatWorkDir(ws, conv)
		require.NoError(t, err)
	}
	root := filepath.Join(ws, ChatWorkDirName)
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

	n, err = SweepChatWorkDirs(d, t.TempDir())
	require.NoError(t, err)
	assert.Zero(t, n, "no chat-work folder yet")
}

// A delete that removes the folder between a run's open and its lock: the
// run notices the folder it locked is no longer the one at the path and
// takes the new one, so the run never works in a folder no delete can see.
func TestChatWorkDir_HoldRetakesAFolderRemovedBeforeItsLock(t *testing.T) {
	ws := t.TempDir()
	dir := ChatWorkDir(ws, 12)
	opened := 0
	chatWorkDirOpenedHook = func() {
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
	ws := t.TempDir()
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
