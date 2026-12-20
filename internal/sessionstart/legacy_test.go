package sessionstart

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionhost/sessionhosttest"
)

// #3134: a row's run may still be live in an earlier darwin session host
// (the /tmp one a client without TMPDIR started). Every reader here that
// decides whether the row is live asks it too.

// legacyHost is a second real session host on its own socket, the earlier
// host of the tests; its runs are reaped before it stops.
func (w *world) legacyHost() string {
	w.t.Helper()
	dir, err := os.MkdirTemp("", "ssl")
	require.NoError(w.t, err)
	w.t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "legacy.sock")
	l, err := sessionhost.Listen(path)
	require.NoError(w.t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sessionhost.NewServer(sessionhost.Options{}).Serve(ctx, l) }()
	w.t.Cleanup(func() {
		cancel()
		<-done
	})
	w.t.Cleanup(func() { sessionhosttest.ReapSessions(w.t, path) })
	return path
}

// legacyRun launches a long shell as row of this workspace on the host at
// socket, as an old client did.
func (w *world) legacyRun(socket string, row int64) sessionhost.SessionInfo {
	w.t.Helper()
	c, err := sessionhost.Dial(context.Background(), socket)
	require.NoError(w.t, err)
	defer func() { _ = c.Close() }()
	info, err := c.Launch(context.Background(), sessionhost.LaunchReq{
		Row: row, Run: "legacy", Executable: "/bin/sh", Args: []string{"-c", "sleep 60"},
		Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath), Detach: true,
	})
	require.NoError(w.t, err)
	return info
}

// legacyLiveRow reports whether row still has a live run on the host at socket.
func (w *world) legacyLiveRow(socket string, row int64) bool {
	w.t.Helper()
	c, err := sessionhost.Dial(context.Background(), socket)
	require.NoError(w.t, err)
	defer func() { _ = c.Close() }()
	list, err := c.List(context.Background())
	require.NoError(w.t, err)
	info, ok := findRun(list, sessionhost.Scope(w.dbPath), row)
	return ok && !info.Exited
}

func (w *world) legacyDeps(sockets ...string) Deps {
	d := w.deps()
	d.LegacySockets = sockets
	return d
}

// staleSocket is a socket file nothing listens on (a crashed earlier host).
func staleSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sss")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "stale.sock")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, l.Close())
	return path
}

// absentSocket is a socket path nothing ever created. It sits in a short
// MkdirTemp folder, not t.TempDir: the test name and counters t.TempDir adds
// push the path past the 103-byte darwin socket limit on a runner whose
// TMPDIR is /var/folders/…/T/, and the dial then fails with EINVAL instead
// of "no host" (#3346).
func absentSocket(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ssa")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

// hungSocket is an earlier host that accepts and never answers.
func hungSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ssh")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "hung.sock")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	conns := make(chan net.Conn, 16)
	go func() {
		for {
			nc, err := l.Accept()
			if err != nil {
				close(conns)
				return
			}
			conns <- nc
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		for nc := range conns {
			_ = nc.Close()
		}
	})
	return path
}

// A reopen of a row live in the earlier host is refused with the reason
// and the socket; nothing is launched in this host beside the live run.
func TestOpenExistingRefusesARunLiveInTheEarlierHost(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	tid := w.target("Ship it")
	existing := w.existingSession(tid)
	w.legacyRun(legacy, existing)

	_, err := Start(context.Background(), w.legacyDeps(legacy), handlers.StartRequest{
		Workbench: w.wb, Target: ptr(tid), OpenExisting: true,
	})
	var lr *LegacyRunError
	require.ErrorAs(t, err, &lr)
	assert.Equal(t, legacy, lr.Socket)
	assert.Contains(t, err.Error(), "still runs in an earlier session host")
	_, ran := findRun(w.list(), sessionhost.Scope(w.dbPath), existing)
	assert.False(t, ran, "no run was launched beside the earlier host's")
	assert.True(t, w.legacyLiveRow(legacy, existing), "the earlier host's run is left alone")
}

// A wake (agent bus) of a row live in an earlier host is a live run's
// skip (ErrWakeLive, no failed wake row), the refusal still named; Admit is
// never asked and nothing launches beside it.
func TestWakeOfARowLiveInTheEarlierHostIsALiveSkip(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	row := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, row)
	p := NewPort(w.legacyDeps(legacy), nil)
	t.Cleanup(func() { _ = p.Close() })

	admitted := false
	err := p.Wake(t.Context(), row, WakeGuard{
		LockWait: time.Second,
		Admit:    func(context.Context, map[int64]bool) (bool, error) { admitted = true; return true, nil },
	})
	require.ErrorIs(t, err, ErrWakeLive)
	var lr *LegacyRunError
	require.ErrorAs(t, err, &lr)
	assert.Equal(t, legacy, lr.Socket)
	assert.False(t, admitted, "Admit is not asked")
	_, ran := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, ran, "nothing launched beside the earlier host's run")
	assert.True(t, w.legacyLiveRow(legacy, row))
}

// No earlier host (no socket file) or a crashed one (a socket file nothing
// listens on): the reopen resumes exactly as before.
func TestOpenExistingWithoutALiveEarlierHostResumes(t *testing.T) {
	for name, sock := range map[string]func(t *testing.T) string{
		"no socket file": func(t *testing.T) string { return filepath.Join(t.TempDir(), "none.sock") },
		"stale socket":   staleSocket,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			tid := w.target("Ship it")
			existing := w.existingSession(tid)
			res, err := Start(context.Background(), w.legacyDeps(sock(t)), handlers.StartRequest{
				Workbench: w.wb, Target: ptr(tid), OpenExisting: true,
			})
			require.NoError(t, err)
			assert.Equal(t, StateRunning, res.State)
			w.launched(existing)
			assert.Equal(t, "--resume\n"+existingClaudeID, w.stubFile("argv", existing))
		})
	}
}

// An earlier host that does not answer is no proof the row is free: the
// reopen fails within the bound, naming the socket, and launches nothing.
func TestOpenExistingWithAHungEarlierHostLaunchesNothing(t *testing.T) {
	t.Cleanup(sessionhost.SetLegacyTimeoutForTest(200 * time.Millisecond))
	w := newWorld(t)
	hung := hungSocket(t)
	tid := w.target("Ship it")
	existing := w.existingSession(tid)

	_, err := Start(context.Background(), w.legacyDeps(hung), handlers.StartRequest{
		Workbench: w.wb, Target: ptr(tid), OpenExisting: true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), hung)
	_, ran := findRun(w.list(), sessionhost.Scope(w.dbPath), existing)
	assert.False(t, ran)
}

// The Desktop's Finish of a row live in the earlier host is refused as
// already launched, with the reason, and writes nothing.
func TestFinishOfARowLiveInTheEarlierHostIsAlreadyLaunched(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.begin(handlers.StartRequest{Workbench: w.wb})
	w.legacyRun(legacy, id)
	before := w.row(id)

	err := Finish(context.Background(), w.legacyDeps(legacy), id, "folder", "", false)
	require.ErrorIs(t, err, ErrAlreadyLaunched)
	var lr *LegacyRunError
	require.ErrorAs(t, err, &lr)
	assert.Equal(t, before, w.row(id), "the row is not written")
	_, ran := findRun(w.list(), sessionhost.Scope(w.dbPath), id)
	assert.False(t, ran)
}

// Stop (the Desktop's Start fresh and the hub's stop) stops the row's run
// in the earlier host too; a second stop is a no-op.
func TestStopStopsTheRunInTheEarlierHost(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, id)

	require.NoError(t, Stop(context.Background(), w.legacyDeps(legacy), id))
	assert.False(t, w.legacyLiveRow(legacy, id), "the earlier host's run is stopped")
	require.NoError(t, Stop(context.Background(), w.legacyDeps(legacy), id))
}

// Stop with a hung earlier host is an error naming it: the caller does not
// go on to relaunch beside a run it could not stop.
func TestStopWithAHungEarlierHostIsAnError(t *testing.T) {
	t.Cleanup(sessionhost.SetLegacyTimeoutForTest(200 * time.Millisecond))
	w := newWorld(t)
	hung := hungSocket(t)
	id := w.existingSession(w.target("Ship it"))
	err := Stop(context.Background(), w.legacyDeps(hung), id)
	require.Error(t, err)
	assert.Contains(t, err.Error(), hung)
}

// Each host numbers a row's launches from 1. The phone read the earlier
// host's launch; that run ended and the row started again in this host
// with the same number: its Stop is a run change, the new run untouched.
func TestStopLaunchOfAnEarlierRunNeverStopsAPrimaryRunWithItsNumber(t *testing.T) {
	w := newWorld(t)
	t.Cleanup(w.reapAll)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	old := w.legacyRun(legacy, id)
	p := NewPort(w.legacyDeps(legacy), nil)
	t.Cleanup(func() { _ = p.Close() })
	ctx := context.Background()
	live, ok, err := p.Live(ctx, id)
	require.NoError(t, err)
	require.True(t, ok)

	lc, err := sessionhost.Dial(ctx, legacy)
	require.NoError(t, err)
	require.NoError(t, stopLaunchOn(ctx, lc, sessionhost.Scope(w.dbPath), id, old.Launch))
	_ = lc.Close()
	fresh := w.legacyRun(w.socket, id) // the row's next run, in this host
	require.Equal(t, old.Launch, fresh.Launch, "the same number in each host")

	require.ErrorIs(t, p.StopLaunch(ctx, id, live.Run), ErrRunChanged)
	info, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), id)
	assert.True(t, ok && !info.Exited, "the new run in this host is untouched")
}

// Two earlier hosts (/tmp's and TMPDIR's) each number a row's launches from
// 1: a stop of the launch Live read reaches only the host it was read in.
func TestStopLaunchOfAnEarlierRunStopsItInItsOwnHostOnly(t *testing.T) {
	ctx := context.Background()
	t.Run("the same number in each host", func(t *testing.T) {
		w := newWorld(t)
		first, second := w.legacyHost(), w.legacyHost()
		id := w.existingSession(w.target("Ship it"))
		a, b := w.legacyRun(first, id), w.legacyRun(second, id)
		require.Equal(t, a.Launch, b.Launch)
		p := NewPort(w.legacyDeps(first, second), nil)
		t.Cleanup(func() { _ = p.Close() })
		live, ok, err := p.Live(ctx, id)
		require.NoError(t, err)
		require.True(t, ok)

		require.NoError(t, p.StopLaunch(ctx, id, live.Run))
		assert.False(t, w.legacyLiveRow(first, id), "the run Live read (the first host's) stopped")
		assert.True(t, w.legacyLiveRow(second, id), "the other host's run with its number untouched")
	})
	t.Run("the second host's run read", func(t *testing.T) {
		w := newWorld(t)
		first, second := w.legacyHost(), w.legacyHost()
		id := w.existingSession(w.target("Ship it"))
		w.legacyRun(first, id)
		// The second host's run is its launch 2: newer, so Live reads it.
		old := w.legacyRun(second, id)
		c, err := sessionhost.Dial(ctx, second)
		require.NoError(t, err)
		require.NoError(t, stopLaunchOn(ctx, c, sessionhost.Scope(w.dbPath), id, old.Launch))
		require.NoError(t, c.Forget(ctx, id, "legacy"))
		_ = c.Close()
		w.legacyRun(second, id)
		p := NewPort(w.legacyDeps(first, second), nil)
		t.Cleanup(func() { _ = p.Close() })
		live, ok, err := p.Live(ctx, id)
		require.NoError(t, err)
		require.True(t, ok)

		require.NoError(t, p.StopLaunch(ctx, id, live.Run))
		assert.False(t, w.legacyLiveRow(second, id), "the run Live read (the second host's) stopped")
		assert.True(t, w.legacyLiveRow(first, id), "the first host's run untouched")
	})
}

// A closed port stops nothing, in an earlier host either.
func TestStopLaunchAfterCloseStopsNoEarlierRun(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, id)
	p := NewPort(w.legacyDeps(legacy), nil)
	ctx := context.Background()
	live, ok, err := p.Live(ctx, id)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, p.Close())

	require.ErrorIs(t, p.StopLaunch(ctx, id, live.Run), errPortClosed)
	assert.True(t, w.legacyLiveRow(legacy, id))
}

// A hung earlier host stops nothing: the row's run in this host is still
// running after the refused Stop (fail closed, both reviews).
func TestStopWithAHungEarlierHostLeavesThePrimaryRun(t *testing.T) {
	t.Cleanup(sessionhost.SetLegacyTimeoutForTest(200 * time.Millisecond))
	w := newWorld(t)
	t.Cleanup(w.reapAll)
	res, err := Start(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "first"})
	require.NoError(t, err)
	w.launched(res.SessionID)
	hung := hungSocket(t)

	require.Error(t, Stop(context.Background(), w.legacyDeps(hung), res.SessionID))
	info, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
	assert.True(t, ok && !info.Exited, "Stop: the primary run survives")

	p := NewPort(w.legacyDeps(hung), nil)
	t.Cleanup(func() { _ = p.Close() })
	require.Error(t, p.Stop(context.Background(), res.SessionID))
	info, ok = findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
	assert.True(t, ok && !info.Exited, "Port.Stop: the primary run survives")
}

// A primary host that is there but fails its handshake is not "no primary
// host": Runs is an error, never a snapshot of the earlier host's runs
// alone (cleanup would read every primary run as ended).
func TestRunsWithAFailingPrimaryIsAnErrorEvenWithEarlierRuns(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, id)

	d := w.legacyDeps(legacy)
	d.Socket = droppingSocket(t)
	p := NewPort(d, nil)
	t.Cleanup(func() { _ = p.Close() })
	runs, err := p.Runs(context.Background())
	require.Error(t, err, "runs = %v", runs)
	assert.Nil(t, runs)
}

// The daemon's hub names the default socket: its earlier hosts are still
// asked (a port built with Socket alone, as startGoHub once did, asked none).
func TestDepsOnTheDefaultSocketAskItsEarlierHosts(t *testing.T) {
	t.Setenv(sessionhost.SocketEnv, "")
	primary, err := sessionhost.DefaultSocket()
	require.NoError(t, err)
	assert.Equal(t, sessionhost.LegacySockets(primary), Deps{Socket: primary}.legacySockets())
	assert.Equal(t, sessionhost.LegacySockets(primary), Deps{}.legacySockets())
	assert.Nil(t, Deps{Socket: filepath.Join(t.TempDir(), "other.sock")}.legacySockets())
}

// The port (the hub, the phone, the watchman) sees the earlier host's run as
// the row's live run, lists it among Runs and stops it with StopLaunch.
func TestPortSeesAndStopsTheEarlierHostsRun(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	info := w.legacyRun(legacy, id)
	p := NewPort(w.legacyDeps(legacy), nil)
	t.Cleanup(func() { _ = p.Close() })
	ctx := context.Background()

	live, ok, err := p.Live(ctx, id)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, live.Exited)
	assert.Equal(t, info.Launch|legacyLaunch, live.Run, "an earlier host's launch is tagged")

	runs, err := p.Runs(ctx)
	require.NoError(t, err)
	assert.Contains(t, runs, id)

	require.ErrorIs(t, p.StopLaunch(ctx, id, live.Run+1), ErrRunChanged, "another launch is not stopped")
	require.ErrorIs(t, p.StopLaunch(ctx, id, info.Launch), ErrRunChanged, "an untagged launch is this host's")
	assert.True(t, w.legacyLiveRow(legacy, id))
	require.NoError(t, p.StopLaunch(ctx, id, live.Run))
	assert.False(t, w.legacyLiveRow(legacy, id))
	_, ok, err = p.Live(ctx, id)
	require.NoError(t, err)
	assert.False(t, ok, "gone from both hosts")
}

// Port.Stop stops it there too.
func TestPortStopStopsTheEarlierHostsRun(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, id)
	p := NewPort(w.legacyDeps(legacy), nil)
	t.Cleanup(func() { _ = p.Close() })
	require.NoError(t, p.Stop(context.Background(), id))
	assert.False(t, w.legacyLiveRow(legacy, id))
}

// Runs with no primary host and a live earlier host lists the earlier runs;
// with neither it stays ErrHostNotRunning; a hung earlier host is an error,
// never an empty snapshot.
func TestRunsWithoutThePrimaryHost(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	id := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, id)
	absent := absentSocket(t, "absent.sock")

	d := w.legacyDeps(legacy)
	d.Socket = absent
	p := NewPort(d, nil)
	t.Cleanup(func() { _ = p.Close() })
	runs, err := p.Runs(context.Background())
	require.NoError(t, err)
	assert.Contains(t, runs, id)

	d.LegacySockets = []string{filepath.Join(t.TempDir(), "none.sock")}
	p2 := NewPort(d, nil)
	t.Cleanup(func() { _ = p2.Close() })
	_, err = p2.Runs(context.Background())
	require.ErrorIs(t, err, ErrHostNotRunning)

	t.Cleanup(sessionhost.SetLegacyTimeoutForTest(200 * time.Millisecond))
	d.LegacySockets = []string{hungSocket(t)}
	p3 := NewPort(d, nil)
	t.Cleanup(func() { _ = p3.Close() })
	_, err = p3.Runs(context.Background())
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrHostNotRunning), "a hung earlier host is not 'nothing runs'")
}

// A run live in the earlier host works in its folder: the next start goes
// into its own worktree, as beside a run of this host.
func TestPlacementCountsTheEarlierHostsRun(t *testing.T) {
	w := newWorld(t)
	legacy := w.legacyHost()
	busy := w.existingSession(w.target("Ship it"))
	w.legacyRun(legacy, busy)

	res, err := Start(context.Background(), w.legacyDeps(legacy), handlers.StartRequest{Workbench: w.wb, Brief: "next"})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.NotEqual(t, w.folder, w.row(res.SessionID).folder, "not beside the earlier host's run")
	assert.NotEmpty(t, w.row(res.SessionID).branch)
}

// An earlier host that cannot be asked counts the folder as taken.
func TestPlacementWithAHungEarlierHostTakesAWorktree(t *testing.T) {
	t.Cleanup(sessionhost.SetLegacyTimeoutForTest(200 * time.Millisecond))
	w := newWorld(t)
	res, err := Start(context.Background(), w.legacyDeps(hungSocket(t)), handlers.StartRequest{Workbench: w.wb, Brief: "next"})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.NotEqual(t, w.folder, w.row(res.SessionID).folder)
}

// No earlier host: placement is unchanged (the folder itself).
func TestPlacementWithoutAnEarlierHostUsesTheFolder(t *testing.T) {
	w := newWorld(t)
	res, err := Start(context.Background(), w.legacyDeps(filepath.Join(t.TempDir(), "none.sock")),
		handlers.StartRequest{Workbench: w.wb, Brief: "first"})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.Equal(t, w.folder, w.row(res.SessionID).folder)
}
