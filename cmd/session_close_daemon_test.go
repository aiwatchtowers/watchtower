package cmd

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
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

// A close waits for another cleanup of the same repository, as the CLI
// does, and goes on once it ends.
func TestDaemonSessionClose_WaitsForTheRepositoryLock(t *testing.T) {
	assert.Equal(t, 5*time.Minute, cleanupLockWait, "the close waits as long as the CLI")
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	f.markClosing()
	held := make(chan func(), 1)
	waiting := make(chan struct{})
	inner := closeCleanupLock(f.dbPath(), cleanupLockWait)
	lock := func(ctx context.Context, repo string) (func(), error) {
		// Another cleanup holds this repository's lock when the close asks.
		unlock, ok, err := fsutil.TryLockFile(sessioncleanup.LockPath(f.dbPath(), repo))
		require.NoError(t, err)
		require.True(t, ok)
		held <- unlock
		close(waiting)
		return inner(ctx, repo)
	}
	run := f.closeRun(lock)
	type outcome struct {
		res handlers.CloseResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: f.wb, SessionID: f.session})
		done <- outcome{res, err}
	}()

	<-waiting
	select {
	case o := <-done:
		t.Fatalf("the close went on while another cleanup held the lock: %+v", o)
	default:
	}
	(<-held)()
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
