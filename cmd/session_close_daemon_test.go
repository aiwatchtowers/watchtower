package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessioncleanup"
)

// dbPath is the database path the fixture's cleanup locks are keyed by.
func (f *cleanupFixture) dbPath() string { return filepath.Join(f.base, "watchtower.db") }

// markClosing marks the session's row as the hub's close does before it
// calls the cleanup.
func (f *cleanupFixture) markClosing() {
	f.t.Helper()
	marked, err := f.database.MarkTerminalDeleteRequested(context.Background(), f.session,
		time.Now().UTC().Format(time.RFC3339Nano))
	require.NoError(f.t, err)
	require.True(f.t, marked)
}

// closeRun is the daemon's close over the fixture, its log discarded.
func (f *cleanupFixture) closeRun(lock func(context.Context, string) (func(), error)) func(context.Context, handlers.CloseRequest) (handlers.CloseResult, error) {
	return daemonSessionClose(f.database, log.New(io.Discard, "", 0), lock)
}

// A phone close removes the session's pushed worktree and keeps nothing.
func TestDaemonSessionClose_RemovesPushedWork(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	f.markClosing()
	run := f.closeRun(closeCleanupLock(f.dbPath(), cleanupLockWait))

	res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.NoError(t, err)
	assert.NotNil(t, res.Kept)
	assert.Empty(t, res.Kept)
	assert.NotEmpty(t, res.Summary)
	assert.NoDirExists(t, root)
}

// Uncommitted work is kept, by its reason; the worktree stays.
func TestDaemonSessionClose_KeepsUncommittedWork(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	require.NoError(t, os.WriteFile(filepath.Join(root, "draft.txt"), []byte("wip"), 0o600))
	f.markClosing()
	run := f.closeRun(closeCleanupLock(f.dbPath(), cleanupLockWait))

	res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.NoError(t, err)
	require.NotEmpty(t, res.Kept)
	assert.Equal(t, "worktree", res.Kept[0].Kind)
	assert.Equal(t, filepath.Base(root), res.Kept[0].Name)
	assert.NotEmpty(t, res.Kept[0].Reason)
	assert.DirExists(t, root)
}

// A kept worktree loses its ignored SwiftPM build output, as the Desktop
// delete's unnamed apply does (PROJ-18 build prune); the work stays.
func TestDaemonSessionClose_PrunesKeptWorktreesBuild(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	require.NoError(t, os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".build/\n"), 0o644))
	f.gitIn(root, "add", ".gitignore")
	f.gitIn(root, "commit", "-q", "-m", "ignore build output")
	f.gitIn(root, "push", "-q", "origin", "feat/x")
	build := filepath.Join(root, ".build")
	require.NoError(t, os.MkdirAll(filepath.Join(build, "debug"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(build, "workspace-state.json"), []byte("{}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "draft.txt"), []byte("wip"), 0o600))
	f.markClosing()
	run := f.closeRun(closeCleanupLock(f.dbPath(), cleanupLockWait))

	res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.NoError(t, err)
	require.NotEmpty(t, res.Kept)
	assert.DirExists(t, root)
	assert.FileExists(t, filepath.Join(root, "draft.txt"))
	assert.NoDirExists(t, build)
}

// noticeSignal closes ch on the first write: waitCleanupLock's notice,
// written once its try of the lock failed and the wait begins.
type noticeSignal struct {
	once sync.Once
	ch   chan struct{}
}

func (n *noticeSignal) Write(p []byte) (int, error) {
	n.once.Do(func() { close(n.ch) })
	return len(p), nil
}

// A close waits for another cleanup of the same repository, as the CLI
// does, and goes on once it ends.
func TestDaemonSessionClose_WaitsForTheRepositoryLock(t *testing.T) {
	assert.Equal(t, 5*time.Minute, cleanupLockWait, "the close waits as long as the CLI")
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	f.markClosing()
	// Another cleanup holds the repository's lock before the close starts.
	unlock, ok, err := fsutil.TryLockFile(sessioncleanup.LockPath(f.dbPath(), filepath.Join(f.repo, ".git")))
	require.NoError(t, err)
	require.True(t, ok)
	waiting := &noticeSignal{ch: make(chan struct{})}
	prev := closeLockNotice
	closeLockNotice = waiting
	t.Cleanup(func() { closeLockNotice = prev })
	run := f.closeRun(closeCleanupLock(f.dbPath(), cleanupLockWait))
	type outcome struct {
		res handlers.CloseResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})
		done <- outcome{res, err}
	}()

	select {
	case <-waiting.ch:
	case o := <-done:
		unlock()
		t.Fatalf("the close returned without waiting for the lock: %+v", o)
	}
	unlock()
	o := <-done

	require.NoError(t, o.err)
	assert.Empty(t, o.res.Kept)
	assert.NoDirExists(t, root)
}

// A lock that never comes free is ErrCloseRepositoryBusy, nothing removed.
func TestDaemonSessionClose_BusyRepositoryIsSaid(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	f.markClosing()
	inner := closeCleanupLock(f.dbPath(), 0)
	lock := func(ctx context.Context, repo string) (func(), error) {
		unlock, ok, err := fsutil.TryLockFile(sessioncleanup.LockPath(f.dbPath(), repo))
		require.NoError(t, err)
		require.True(t, ok)
		defer unlock()
		return inner(ctx, repo)
	}
	run := f.closeRun(lock)

	_, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.Error(t, err)
	assert.True(t, errors.Is(err, handlers.ErrCloseRepositoryBusy), "err %v", err)
	assert.DirExists(t, root)
}

// Only a wait that ran out with the caller still waiting is busy: a caller
// that gave up, or a lock that could not be taken at all, is its own error
// (the phone's generic "Could not clean up").
func TestWaitCleanupLock_OnlyTheWaitRunningOutIsBusy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "repo.lock")
	unlock, ok, err := fsutil.TryLockFile(path)
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()

	_, err = waitCleanupLock(context.Background(), path, io.Discard, 0)
	assert.ErrorIs(t, err, errCleanupBusy, "the wait ran out")

	gaveUp, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = waitCleanupLock(gaveUp, path, io.Discard, cleanupLockWait)
	require.Error(t, err)
	assert.NotErrorIs(t, err, errCleanupBusy, "the caller gave up")

	past, cancelPast := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelPast()
	_, err = waitCleanupLock(past, path, io.Discard, cleanupLockWait)
	require.Error(t, err)
	assert.NotErrorIs(t, err, errCleanupBusy, "the caller's own deadline")

	blocker := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	_, err = waitCleanupLock(context.Background(), filepath.Join(blocker, "repo.lock"), io.Discard, cleanupLockWait)
	require.Error(t, err)
	assert.NotErrorIs(t, err, errCleanupBusy, "the lock could not be taken")
}

// The close's log line names the session and the class, never the text.
func TestDaemonSessionClose_LogsTheClassOnly(t *testing.T) {
	f := newCleanupFixture(t)
	f.pushedWorktree("wt", "feat/x")
	f.markClosing()
	const secret = "/Users/someone/private-repo: fatal: secret words" // leak-check:allow
	var buf bytes.Buffer
	run := daemonSessionClose(f.database, log.New(&buf, "", 0), func(context.Context, string) (func(), error) {
		return nil, errors.New(secret)
	})

	_, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})

	require.Error(t, err)
	assert.NotContains(t, buf.String(), "secret words")
	assert.NotContains(t, buf.String(), "/Users/")
	assert.Contains(t, buf.String(), fmt.Sprintf("session %d", f.session))
}
