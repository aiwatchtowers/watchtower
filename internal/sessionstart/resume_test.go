package sessionstart

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

// resumePort is a Port on w's host; watch is its launch watch.
func (w *world) resumePort(watch time.Duration) *Port {
	w.t.Helper()
	d := w.deps()
	d.LaunchWatch = watch
	p := NewPort(d, nil)
	w.t.Cleanup(func() { _ = p.Close() })
	return p
}

// A stopped Claude session resumes in its launch folder with its stored
// conversation, as the Desktop's open does.
func TestResume_StoppedClaudeSessionReopensWithItsConversation(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))

	require.NoError(t, w.resumePort(time.Nanosecond).Resume(context.Background(), row))
	w.launched(row)
	assert.Equal(t, "--resume\n"+existingClaudeID, w.stubFile("argv", row))
	assert.Equal(t, realPath(t, w.folder), w.stubFile("cwd", row))
}

// A run that is live is answered as is: no second launch.
func TestResume_LiveRunAnsweredAsIs(t *testing.T) {
	w := newWorld(t)
	res, err := Start(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "go"})
	require.NoError(t, err)
	first := w.launched(res.SessionID)

	// A watch of a live launch would hold Resume for the hour: Resume
	// returning at all says it did not launch.
	require.NoError(t, w.resumePort(time.Hour).Resume(context.Background(), res.SessionID))
	now, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
	require.True(t, ok)
	assert.Equal(t, first.Launch, now.Launch, "no second launch")
}

// The deliverer's wake and an owner's open of the same session: whichever
// lists the host second answers the first one's run.
func TestWake_ConcurrentOpenAnswersTheLiveRun(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	row := w.existingSession(tid)

	require.NoError(t, w.resumePort(time.Nanosecond).Resume(context.Background(), row))
	first := w.launched(row)
	d := w.deps()
	d.LaunchWatch = time.Hour
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	assert.Equal(t, row, res.SessionID)
	assert.Equal(t, StateRunning, res.State)
	require.NoError(t, w.resumePort(time.Hour).Resume(context.Background(), row), "a later wake answers the open's run")
	now, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	require.True(t, ok)
	assert.Equal(t, first.Launch, now.Launch, "one launch")
}

// Two opens of one stopped session that overlap — the daemon's wake and a
// Desktop open, from real goroutines — launch it once: the second waits on
// the row's reopen lock, then lists the host and answers the first's run.
func TestWake_OverlappingOpensLaunchOnce(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	row := w.existingSession(tid)

	var once sync.Once
	firstHolds, secondAtLock := make(chan struct{}), make(chan struct{})
	reopenLocking = func(int64) {
		select {
		case <-firstHolds: // the second open, at the lock the first holds
			once.Do(func() { close(secondAtLock) })
		default:
		}
	}
	reopenLocked = func(int64) {
		select {
		case <-firstHolds:
		default:
			close(firstHolds)
			<-secondAtLock // hold the lock until the second open is at it
		}
	}
	t.Cleanup(func() { reopenLocking, reopenLocked = nil, nil })

	port := w.resumePort(time.Nanosecond) // the first open: a short launch watch
	d := w.deps()
	d.LaunchWatch = time.Nanosecond // without the lock it would launch too: fail, not hang
	var (
		wg      sync.WaitGroup
		wakeErr error
		openRes handlers.StartResult
		openErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		wakeErr = port.Resume(context.Background(), row)
	}()
	go func() {
		defer wg.Done()
		<-firstHolds
		openRes, openErr = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	}()
	wg.Wait()

	require.NoError(t, wakeErr)
	require.NoError(t, openErr)
	assert.Equal(t, row, openRes.SessionID)
	assert.Equal(t, StateRunning, openRes.State, "the second open answers the first's run")
	run := w.launched(row)
	assert.Equal(t, uint64(1), run.Launch, "one launch: the host's per-row counter never reached 2")
}

// A run that ends within the launch watch (the agent refused to resume: its
// conversation is gone) is ErrResumeEnded, so the wake fails.
func TestResume_RunThatEndsAtOnceFails(t *testing.T) {
	w := newWorld(t)
	writeScript(t, filepath.Join(w.stub, "bin", "claude"), "echo 'No conversation found' >&2\nexit 1\n")
	row := w.existingSession(w.target("Ship it"))

	err := w.resumePort(time.Hour).Resume(context.Background(), row)
	require.ErrorIs(t, err, ErrResumeEnded)
	assert.Contains(t, err.Error(), "exit code 1")
}

// A row that is gone or being deleted is never reopened.
func TestResume_GoneOrDeletingRefused(t *testing.T) {
	w := newWorld(t)
	p := w.resumePort(time.Nanosecond)
	require.ErrorIs(t, p.Resume(context.Background(), 9999), db.ErrTerminalSessionNotFound)

	row := w.existingSession(w.target("Ship it"))
	_, err := w.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-13T00:00:00Z' WHERE id = ?`, row)
	require.NoError(t, err)
	require.ErrorIs(t, p.Resume(context.Background(), row), db.ErrTerminalSessionNotFound)
	_, launched := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, launched)
}

// A closed port refuses.
func TestResume_ClosedPortRefuses(t *testing.T) {
	w := newWorld(t)
	p := w.resumePort(time.Nanosecond)
	require.NoError(t, p.Close())
	require.ErrorIs(t, p.Resume(context.Background(), 1), errPortClosed)
}
