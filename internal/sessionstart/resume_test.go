package sessionstart

import (
	"context"
	"database/sql"
	"fmt"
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

// The conversation id a writer stored after the row was picked (the
// Desktop's Start fresh undo, a hook) is the one reopen launches: the
// touch reads it in the same statement (#2965).
func TestResume_LaunchesTheIDStoredSinceTheRowWasRead(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	const later = "00000000-0000-4000-8000-0000000000e2"
	reopenLocked = func(id int64) {
		_, err := w.db.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, later, id)
		assert.NoError(t, err)
	}
	t.Cleanup(func() { reopenLocked = nil })

	require.NoError(t, w.resumePort(time.Nanosecond).Resume(context.Background(), row))
	w.launched(row)
	assert.Equal(t, "--resume\n"+later, w.stubFile("argv", row))
}

// The reopen's touch bumps launch_gen (#2965): Start fresh's undo, which
// writes only under the generation Start fresh got, is refused after it.
func TestResume_BumpsTheLaunchGeneration(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	gen := func() (g int64) {
		require.NoError(t, w.db.QueryRow(`SELECT launch_gen FROM terminal_sessions WHERE id = ?`, row).Scan(&g))
		return g
	}
	before := gen()
	require.NoError(t, w.resumePort(time.Nanosecond).Resume(context.Background(), row))
	w.launched(row)
	assert.Equal(t, before+1, gen())
}

// A wake is bound to the conversation its Admit judged: Start fresh
// replacing it between Admit and the launch's touch stops the wake before
// any launch (ErrWakeReplaced), so the new, never-run id is not resumed.
// The aborted wake neither bumps launch_gen nor touches last_active_at:
// Start fresh's pending undo still holds its generation and restores.
func TestWake_ConversationReplacedAfterAdmitLaunchesNothing(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	var old string
	require.NoError(t, w.db.QueryRow(`SELECT agent_session_id FROM terminal_sessions WHERE id = ?`, row).Scan(&old))
	const fresh = "00000000-0000-4000-8000-0000000000f1"
	type stamp struct {
		gen    int64
		active string
	}
	read := func() (s stamp) {
		require.NoError(t, w.db.QueryRow(`SELECT launch_gen, COALESCE(last_active_at, '') FROM terminal_sessions WHERE id = ?`,
			row).Scan(&s.gen, &s.active))
		return s
	}
	var started stamp
	// No launch watch: a launch that slipped through returns at once and
	// the assertions below catch it, instead of a watch on a live run.
	err := w.resumePort(-1).Wake(context.Background(), row, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) {
			// The Desktop's Start fresh, as its write does it: a new id, a
			// launch (its own bump), and a stamp this test can tell apart.
			_, err := w.db.Exec(`UPDATE terminal_sessions SET agent_session_id = ?, launch_gen = launch_gen + 1,
				last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?`, fresh, row)
			started = read()
			return err == nil, err
		},
	})
	require.ErrorIs(t, err, ErrWakeReplaced)
	_, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, ok, "nothing launched")
	assert.Equal(t, started, read(), "no launch_gen bump, no last_active_at touch")

	// Start fresh's undo (TerminalSessionQueries.restoreConversation).
	res, err := w.db.Exec(`UPDATE terminal_sessions SET agent_session_id = ?
		WHERE id = ? AND agent_session_id IS ? AND launch_gen = ?`, old, row, fresh, started.gen)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "the pending undo still restores")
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
	// A regression (the second open never reaches the lock) fails the test
	// here instead of hanging it into the package timeout.
	barrier, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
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
			select { // hold the lock until the second open is at it
			case <-secondAtLock:
			case <-barrier.Done():
				t.Error("the second open never reached the reopen lock")
			}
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

// The deliverer's wake: a reopen lock another open holds past the guard's
// bound answers ErrReopenBusy; under the lock, a false Admit or a live run
// skips the wake. Nothing launches in any of them.
func TestWake_GuardBusySkipped(t *testing.T) {
	t.Run("lock busy", func(t *testing.T) {
		w := newWorld(t)
		row := w.existingSession(w.target("Ship it"))
		unlock, err := lockReopen(t.Context(), w.dbPath, row, 0) // the other open
		require.NoError(t, err)
		defer unlock()
		admitted := false
		err = w.resumePort(time.Hour).Wake(t.Context(), row, WakeGuard{
			LockWait: time.Nanosecond,
			Admit:    func(context.Context, map[int64]bool) (bool, error) { admitted = true; return true, nil },
		})
		require.ErrorIs(t, err, ErrReopenBusy)
		assert.False(t, admitted)
		_, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
		assert.False(t, ok, "nothing launched")
	})
	t.Run("admit says no", func(t *testing.T) {
		w := newWorld(t)
		row := w.existingSession(w.target("Ship it"))
		err := w.resumePort(time.Hour).Wake(t.Context(), row, WakeGuard{
			Admit: func(context.Context, map[int64]bool) (bool, error) { return false, nil },
		})
		require.ErrorIs(t, err, ErrWakeSkipped)
		_, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
		assert.False(t, ok, "nothing launched")
	})
	t.Run("a live run", func(t *testing.T) {
		w := newWorld(t)
		row := w.existingSession(w.target("Ship it"))
		_, err := w.client().Launch(t.Context(), sessionhost.LaunchReq{
			Row: row, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
			Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
		})
		require.NoError(t, err)
		admitted := false
		err = w.resumePort(time.Hour).Wake(t.Context(), row, WakeGuard{
			Admit: func(context.Context, map[int64]bool) (bool, error) { admitted = true; return true, nil },
		})
		require.ErrorIs(t, err, ErrWakeSkipped)
		require.ErrorIs(t, err, ErrWakeLive, "a live run is told apart: the deliverer counts it live")
		assert.False(t, admitted)
		run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
		require.True(t, ok)
		assert.Equal(t, "desktop-run", run.Run)
	})
}

// A wake that races a launch outside the reopen lock — the Desktop's click
// lands after the wake listed the host and before it launched — answers
// that run: the host refuses a second live run of the row, and the wake is
// no failure (no agent_error on the row, one run).
func TestWake_RacingADesktopLaunchAnswersRunning(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	var desktop sessionhost.SessionInfo
	beforeReopenLaunch = func(id int64) {
		c := w.client()
		info, err := c.Launch(context.Background(), sessionhost.LaunchReq{
			Row: id, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
			Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
		})
		assert.NoError(t, err)
		desktop = info
	}
	t.Cleanup(func() { beforeReopenLaunch = nil })

	require.NoError(t, w.resumePort(time.Hour).Resume(context.Background(), row))
	run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	require.True(t, ok)
	assert.Equal(t, "desktop-run", run.Run)
	assert.Equal(t, desktop.Launch, run.Launch, "one launch: the Desktop's")
	var agentErr string
	require.NoError(t, w.db.QueryRow(`SELECT COALESCE(agent_error, '') FROM terminal_sessions WHERE id = ?`, row).Scan(&agentErr))
	assert.Empty(t, agentErr, "the refusal is no launch failure")
}

// The same race on the deliverer's wake: Admit said yes, then the Desktop's
// launch won the row and the host refused the wake's. The wake answers
// ErrWakeRaced (it did not bring the run up), one launch stands, and the
// refusal is no launch failure on the row.
func TestWake_RacingADesktopLaunchIsRaced(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	var desktop sessionhost.SessionInfo
	beforeReopenLaunch = func(id int64) {
		info, err := w.client().Launch(context.Background(), sessionhost.LaunchReq{
			Row: id, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
			Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
		})
		assert.NoError(t, err)
		desktop = info
	}
	t.Cleanup(func() { beforeReopenLaunch = nil })

	admitted := false
	err := w.resumePort(time.Hour).Wake(context.Background(), row, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { admitted = true; return true, nil },
	})
	require.ErrorIs(t, err, ErrWakeRaced)
	assert.True(t, admitted, "the race comes after Admit")
	run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	require.True(t, ok)
	assert.Equal(t, desktop.Launch, run.Launch, "one launch: the Desktop's")
	var agentErr string
	require.NoError(t, w.db.QueryRow(`SELECT COALESCE(agent_error, '') FROM terminal_sessions WHERE id = ?`, row).Scan(&agentErr))
	assert.Empty(t, agentErr)
}

// A delete marks the row after the wake's touch and before its launch
// (agent bus #2965, PROJ-17): the Desktop's commit may have listed the
// host's runs before this launch, so the wake reads the row again once the
// run is up, stops it, and answers ErrWakeReplaced. Nothing stays live.
func TestWake_ADeleteMarkBetweenTheTouchAndTheLaunchStopsTheRun(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	launched := false
	beforeReopenLaunch = func(id int64) { launched = true; w.markDeleting(id) }
	t.Cleanup(func() { beforeReopenLaunch = nil })

	err := w.resumePort(time.Hour).Wake(context.Background(), row, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { return true, nil },
	})

	require.ErrorIs(t, err, ErrWakeReplaced)
	assert.True(t, launched, "the mark landed after the touch")
	info, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.True(t, !ok || info.Exited, "the wake's run of a deleting row is stopped")
}

// A post-launch rollback whose stop cannot confirm the run's exit (here the
// bound has already passed) is its own error, not ErrWakeReplaced, so the
// deliverer settles the wake failed and the cool-down holds.
func TestWake_AnUnconfirmedRollbackStopIsAFailedWake(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	beforeReopenLaunch = func(id int64) { w.markDeleting(id) }
	old := wakeRollbackWait
	wakeRollbackWait = 0
	t.Cleanup(func() { beforeReopenLaunch = nil; wakeRollbackWait = old })

	err := w.resumePort(time.Hour).Wake(context.Background(), row, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { return true, nil },
	})

	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrWakeReplaced)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// A host without FeatureRowGuard (an older one alive across an update)
// would launch a wake beside a racing open: the wake is refused before
// Admit (no wake row) and nothing launches. Resume (the open) is unchanged.
func TestWake_HostWithoutTheRowGuardIsNotWoken(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	p := w.resumePort(time.Hour)
	p.control.dial = fakeHost{features: []string{sessionhost.FeaturePromptState}}.dialer()
	// The fake host never answers a launch: a regression that launches
	// fails here at once (this hook runs on the test goroutine), and the
	// deadline bounds anything else.
	beforeReopenLaunch = func(int64) { t.Fatal("a wake launched on a host without the row guard") }
	t.Cleanup(func() { beforeReopenLaunch = nil })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admitted := false
	err := p.Wake(ctx, row, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { admitted = true; return true, nil },
	})
	require.ErrorIs(t, err, ErrNoRowGuard)
	var e *NoRowGuardError
	require.ErrorAs(t, err, &e, "the answer names the host process")
	assert.False(t, admitted, "no wake row on an older host")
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

// BGAI-01 (#2965 final review): a wake launches its agent as background
// work admitted under the wake's unit (WakeGuard.Unit), so the agent's own
// watchtower calls are background, not the owner's; the owner's open of
// the same kind of row carries no origin.
func TestBGAI01_WokenAgentRunsAdmitted(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	require.NoError(t, w.resumePort(time.Nanosecond).Wake(context.Background(), row, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { return true, nil },
		Unit:  func() string { return "wake:7" },
	}))
	w.launched(row)
	assert.Equal(t, "background\nwake:7", w.stubFile("origin", row))

	owner := newWorld(t)
	opened := owner.existingSession(owner.target("Ship it"))
	require.NoError(t, owner.resumePort(time.Nanosecond).Resume(context.Background(), opened))
	owner.launched(opened)
	assert.Empty(t, owner.stubFile("origin", opened), "the owner's open carries no origin")
}

// #2965 final review: Admit gets the rows the host lists running, read
// under the reopen lock, so a session launched since the caller's own list
// (Watchman's start in the same armed subtree) is seen.
func TestWake_AdmitSeesTheRunsListedUnderTheLock(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	const sibling = 9001
	_, err := w.client().Launch(context.Background(), sessionhost.LaunchReq{
		Row: sibling, Run: "sibling-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
		Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
	})
	require.NoError(t, err)
	var seen map[int64]bool
	err = w.resumePort(time.Hour).Wake(context.Background(), row, WakeGuard{
		Admit: func(_ context.Context, live map[int64]bool) (bool, error) { seen = live; return false, nil },
	})
	require.ErrorIs(t, err, ErrWakeSkipped)
	assert.True(t, seen[sibling], "the sibling launched meanwhile is live")
	assert.False(t, seen[row])
}

// #2965 final review: a wake switch turned off after Admit (while the
// agent's install ran) is read again right before the launch: nothing
// launches, the row is not touched (launch_gen, last_active_at), and the
// answer is ErrWakeOff.
func TestWake_SwitchOffBeforeTheLaunchLaunchesNothing(t *testing.T) {
	w := newWorld(t)
	row := w.existingSession(w.target("Ship it"))
	read := func() (gen int64, active string) {
		require.NoError(t, w.db.QueryRow(`SELECT launch_gen, COALESCE(last_active_at, '') FROM terminal_sessions WHERE id = ?`,
			row).Scan(&gen, &active))
		return gen, active
	}
	gen, active := read()
	beforeReopenLaunch = func(int64) { t.Error("a wake launched after its switch went off") }
	t.Cleanup(func() { beforeReopenLaunch = nil })
	admitted := false
	err := w.resumePort(time.Hour).Wake(context.Background(), row, WakeGuard{
		Admit:   func(context.Context, map[int64]bool) (bool, error) { admitted = true; return true, nil },
		StillOn: func(context.Context) (bool, error) { return false, nil },
	})
	require.ErrorIs(t, err, ErrWakeOff)
	assert.True(t, admitted)
	_, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, ok, "nothing launched")
	g, a := read()
	assert.Equal(t, gen, g, "no launch_gen bump")
	assert.Equal(t, active, a, "no last_active_at touch")
}

// #2965 final review: a wake whose launch fails (claude not found) records
// the launch error but keeps finished_at, so a finished sub-session stays
// one only its parent wakes; the owner's open still clears it as before.
func TestWake_FailedLaunchKeepsFinishedAt(t *testing.T) {
	for _, wake := range []bool{true, false} {
		w := newWorld(t)
		row := w.existingSession(w.target("Ship it"))
		_, err := w.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-18T09:00:00Z' WHERE id = ?`, row)
		require.NoError(t, err)
		shell := filepath.Join(w.stub, "exit127")
		writeScript(t, shell, "exit 127\n")
		d := w.deps()
		d.LaunchWatch = time.Hour
		d.Shell = shell
		p := NewPort(d, nil)
		t.Cleanup(func() { _ = p.Close() })
		if wake {
			err = p.Wake(context.Background(), row, WakeGuard{
				Admit: func(context.Context, map[int64]bool) (bool, error) { return true, nil },
			})
		} else {
			err = p.Resume(context.Background(), row)
		}
		var missing *handlers.AgentNotFoundError
		require.ErrorAs(t, err, &missing, "wake=%v", wake)
		var finished sql.NullString
		var agentErr string
		require.NoError(t, w.db.QueryRow(`SELECT finished_at, COALESCE(agent_error, '') FROM terminal_sessions WHERE id = ?`,
			row).Scan(&finished, &agentErr))
		assert.Equal(t, "claude was not found", agentErr, "wake=%v", wake)
		assert.Equal(t, wake, finished.Valid, "wake=%v: finished_at kept only by the wake", wake)
	}
}

// An early reopen answers once the host holds the launch and watches it after
// the answer: the target is free again, Started is not called and the row is
// not one being started.
func TestAnEarlyReopenAnswersBeforeTheWatch(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	row := w.existingSession(tid)
	watching := newGate(t)
	d := w.deps()
	d.beforeWatchPoll = func(int64) { watching.wait() }
	p := w.earlyPort(d)
	calls := newEarlyCalls()
	req := handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true, Early: calls.hooks()}
	res, err := p.Start(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, handlers.StartResult{SessionID: row, State: StateRunning}, res)
	<-watching.at
	w.launched(row)
	assert.False(t, Starting(row))
	assert.Empty(t, calls.finished)

	// The session runs now: a second open is answered with no work of its own.
	res, err = p.Start(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, handlers.StartResult{SessionID: row, State: StateRunning}, res)

	watching.open()
	assert.Equal(t, finishedCall{id: row}, <-calls.finished)
	assert.Empty(t, calls.startedIDs())
	calls.only(t, p)
}

func TestAnEarlyReopenRefusedIsAnsweredByTheCall(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	row := w.existingSession(tid)
	socket := w.legacyHost()
	w.legacyRun(socket, row)
	p := w.earlyPort(w.legacyDeps(socket))
	calls := newEarlyCalls()
	_, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true, Early: calls.hooks()})
	var legacy *LegacyRunError
	require.ErrorAs(t, err, &legacy)
	assert.Empty(t, calls.startedIDs())
	calls.only(t, p)
}

func TestAnEarlyReopenWritesAnExit127OnTheRow(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	row := w.existingSession(tid)
	d := w.deps()
	d.Shell, d.LaunchWatch = w.exit127(), time.Hour // ends with the run
	p := w.earlyPort(d)
	calls := newEarlyCalls()
	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true, Early: calls.hooks()})
	require.NoError(t, err)
	assert.Equal(t, row, res.SessionID)
	f := <-calls.finished
	assert.Equal(t, row, f.id)
	var missing *handlers.AgentNotFoundError
	require.ErrorAs(t, f.err, &missing)
	assert.Equal(t, "claude was not found", w.row(row).agentError)
	assert.Empty(t, calls.startedIDs())
	calls.only(t, p)
}

// A reopen whose watch did not see the launch through is not settled, and its
// run gets no reason: Close cut the watch, or the watch panicked.
func TestAnEarlyReopenWhoseWatchIsCutIsNotSettled(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprintf("panics=%v", panics), func(t *testing.T) {
			w := newWorld(t)
			tid := w.target("Ship it")
			row := w.existingSession(tid)
			d := w.deps()
			d.LaunchWatch = time.Hour // ends with the cut
			watching := make(chan struct{})
			var closing <-chan struct{}
			d.beforeWatchPoll = func(int64) {
				if panics {
					panic("private words")
				}
				close(watching)
				<-closing
			}
			p := w.earlyPort(d)
			closing = p.work.ctx.Done()
			calls := newEarlyCalls()
			_, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true, Early: calls.hooks()})
			require.NoError(t, err)
			if !panics {
				<-watching
				require.NoError(t, p.Close())
			}
			f := <-calls.finished
			assert.Equal(t, row, f.id)
			require.ErrorIs(t, f.err, handlers.ErrStartNotSettled)
			assert.False(t, w.row(row).failed)
			w.launched(row)
			calls.only(t, p)
		})
	}
}
