package sessionstart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionmsg"
)

// finishedCall is one EarlyStart.Finished.
type finishedCall struct {
	id  int64
	err error
}

// earlyCalls records the callbacks of early starts.
type earlyCalls struct {
	refuse    error          // what Started answers
	onStarted func(id int64) // runs inside Started; may be nil
	finished  chan finishedCall
	mu        sync.Mutex
	started   []int64
}

func newEarlyCalls() *earlyCalls { return &earlyCalls{finished: make(chan finishedCall, 8)} }

func (e *earlyCalls) hooks() *handlers.EarlyStart {
	return &handlers.EarlyStart{
		Started: func(id int64) error {
			e.mu.Lock()
			e.started = append(e.started, id)
			e.mu.Unlock()
			if e.onStarted != nil {
				e.onStarted(id)
			}
			return e.refuse
		},
		Finished: func(id int64, err error) { e.finished <- finishedCall{id, err} },
	}
}

func (e *earlyCalls) startedIDs() []int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]int64{}, e.started...)
}

// only closes p, which waits for its background work, and asserts that
// Finished was not called again.
func (e *earlyCalls) only(t *testing.T, p *Port) {
	t.Helper()
	require.NoError(t, p.Close())
	assert.Empty(t, e.finished, "Finished is called once per piece of work")
}

// earlyPort is a port whose Close waits for the background work without a
// bound. The cleanup's Close does not wait: a failed test leaves a finish at
// its gate.
func (w *world) earlyPort(d Deps) *Port {
	w.t.Helper()
	if d.LaunchWatch == 0 {
		d.LaunchWatch = time.Nanosecond
	}
	p := NewPort(d, nil)
	p.closeBound = func() <-chan struct{} { return nil }
	w.t.Cleanup(func() {
		passed := make(chan struct{})
		close(passed)
		p.closeBound = func() <-chan struct{} { return passed }
		_ = p.Close()
	})
	return p
}

// gate holds what calls wait until open; at is closed by the first wait.
type gate struct {
	at, through chan struct{}
	atOnce      sync.Once
	openOnce    sync.Once
}

// newGate is a gate the test's end opens.
func newGate(t *testing.T) *gate {
	g := &gate{at: make(chan struct{}), through: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *gate) wait() {
	g.atOnce.Do(func() { close(g.at) })
	<-g.through
}

func (g *gate) open() { g.openOnce.Do(func() { close(g.through) }) }

// running reports a live run of row in the host.
func (w *world) running(row int64) bool {
	w.t.Helper()
	info, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	return ok && !info.Exited
}

func (w *world) exit127() string {
	w.t.Helper()
	path := filepath.Join(w.stub, "exit127")
	writeScript(w.t, path, "exit 127\n")
	return path
}

// The early answer comes after the row's insert and Started, before any call
// to the host; the finish then launches the row as the request asked.
func TestAnEarlyStartAnswersBeforeTheFinish(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	dialled, launching := newGate(t), newGate(t)
	d := w.deps()
	d.beforeHost = func(int64) { launching.wait() }
	p := w.earlyPort(d)
	var dials atomic.Int32
	p.control.dial = func(ctx context.Context) (*sessionhost.Client, error) {
		dials.Add(1)
		dialled.wait()
		return sessionhost.Dial(ctx, w.socket)
	}
	calls := newEarlyCalls()
	calls.onStarted = func(id int64) {
		assert.Zero(t, dials.Load(), "Started comes before the finish")
		assert.True(t, Starting(id))
	}

	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Brief: "Match this",
		Images: []string{"/u/a.png"}, Early: calls.hooks()})
	require.NoError(t, err)
	assert.Equal(t, handlers.StartResult{SessionID: res.SessionID, State: StateStarting}, res)
	assert.Equal(t, []int64{res.SessionID}, calls.startedIDs())
	<-dialled.at // the finish's first call to the host, still unanswered

	dialled.open()
	<-launching.at
	assert.False(t, w.running(res.SessionID))
	assert.True(t, Starting(res.SessionID))
	assert.Empty(t, calls.finished)

	launching.open()
	assert.Equal(t, finishedCall{id: res.SessionID}, <-calls.finished)
	assert.False(t, Starting(res.SessionID))
	w.launched(res.SessionID)
	assert.Equal(t, "--session-id\n"+w.row(res.SessionID).claudeID+"\nMatch this\n\nImages: /u/a.png",
		w.stubFile("argv", res.SessionID))
	calls.only(t, p)
}

// A start that cannot keep its marker, or whose port closed since it was
// let in, is finished by the call itself, as one that is not early.
func TestARefusedStartedFallsBackToTheSynchronousStart(t *testing.T) {
	t.Run("Started refuses", func(t *testing.T) {
		w := newWorld(t)
		p := w.earlyPort(w.deps())
		calls := newEarlyCalls()
		calls.refuse = errors.New("no marker")
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		assert.Equal(t, StateRunning, res.State)
		assert.Equal(t, []int64{res.SessionID}, calls.startedIDs())
		assert.False(t, Starting(res.SessionID))
		w.launched(res.SessionID)
		calls.only(t, p)
	})
	t.Run("the launch fails", func(t *testing.T) {
		w := newWorld(t)
		d := w.deps()
		d.Shell, d.LaunchWatch = w.exit127(), time.Hour // ends with the run
		p := w.earlyPort(d)
		calls := newEarlyCalls()
		calls.refuse = errors.New("no marker")
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		var missing *handlers.AgentNotFoundError
		require.ErrorAs(t, err, &missing)
		assert.Equal(t, StateFailed, res.State)
		assert.Equal(t, "claude was not found", w.row(res.SessionID).agentError)
		calls.only(t, p)
	})
	t.Run("the port closed", func(t *testing.T) {
		w := newWorld(t)
		p := w.earlyPort(w.deps())
		beforeInsert = func() { _ = p.Close() }
		t.Cleanup(func() { beforeInsert = nil })
		calls := newEarlyCalls()
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.ErrorIs(t, err, errPortClosed)
		assert.Equal(t, StateFailed, res.State)
		assert.True(t, w.row(res.SessionID).failed)
		assert.Empty(t, calls.startedIDs())
		calls.only(t, p)
	})
}

// A refusal before the row is the call's own answer.
func TestAnEarlyStartRefusedBeforeItsRowIsAnsweredByTheCall(t *testing.T) {
	w := newWorld(t)
	p := w.earlyPort(w.deps())
	calls := newEarlyCalls()
	_, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Target: ptr(999), Early: calls.hooks()})
	require.ErrorIs(t, err, handlers.ErrStartNotOnBoard)
	assert.Zero(t, w.sessionCount())
	assert.Empty(t, calls.startedIDs())
	calls.only(t, p)
}

// A start that fails after the answer says why on the row, and once to the
// caller.
func TestAnEarlyStartWritesItsFailureOnTheRow(t *testing.T) {
	missing := func(t *testing.T, err error) {
		t.Helper()
		var m *handlers.AgentNotFoundError
		assert.ErrorAs(t, err, &m)
	}
	for name, tc := range map[string]struct {
		deps   func(w *world) Deps
		reason string
		check  func(t *testing.T, err error)
	}{
		"host down": {func(w *world) Deps {
			d := w.deps()
			d.Socket = droppingSocket(w.t)
			return d
		}, "the session host is not running", func(t *testing.T, err error) { t.Helper(); assert.Error(t, err) }},
		"no agent": {func(w *world) Deps {
			d := w.deps()
			d.Shell, d.LaunchWatch = w.exit127(), time.Hour // ends with the run
			return d
		}, "claude was not found", missing},
		"not marked": {func(w *world) Deps {
			d := w.preparedDeps()
			d.LaunchWatch = time.Hour // ends with the run
			w.setRefuseMark(true)
			return d
		}, RunNotMarkedReason, func(t *testing.T, err error) { t.Helper(); assert.ErrorIs(t, err, ErrRunNotMarked) }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := w.earlyPort(tc.deps(w))
			calls := newEarlyCalls()
			res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Place: "folder", Early: calls.hooks()})
			require.NoError(t, err)
			assert.Equal(t, StateStarting, res.State)
			f := <-calls.finished
			assert.Equal(t, res.SessionID, f.id)
			tc.check(t, f.err)
			r := w.row(res.SessionID)
			assert.Equal(t, tc.reason, r.agentError)
			assert.True(t, r.failedAtState)
			calls.only(t, p)
		})
	}
}

// The parent of a sub-session whose early start failed is told, as after any
// failed start.
func TestAnEarlyStartThatFailsTellsTheParent(t *testing.T) {
	w := newWorld(t)
	w.installHome()
	parent := w.begin(handlers.StartRequest{Workbench: w.wb})
	d := w.deps()
	d.Shell, d.LaunchWatch = w.exit127(), time.Hour // ends with the run
	p := w.earlyPort(d)
	calls := newEarlyCalls()
	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, ParentSessionID: parent, Brief: "go", Place: "folder",
		Early: calls.hooks()})
	require.NoError(t, err)
	require.Error(t, (<-calls.finished).err)
	var kind string
	require.NoError(t, w.db.QueryRow(`SELECT kind FROM session_messages WHERE from_session_id = ? AND to_session_id = ?`,
		res.SessionID, parent).Scan(&kind))
	assert.Equal(t, sessionmsg.KindFailure, kind)
	calls.only(t, p)
}

// A reason only the fallback wrote reaches the parent too: it is on the row
// before the parent is told.
func TestAnEarlyStartCutByCloseTellsTheParent(t *testing.T) {
	w := newWorld(t)
	w.installHome()
	parent := w.begin(handlers.StartRequest{Workbench: w.wb})
	waiting := make(chan struct{})
	stubPlacementLock(t, func(ctx context.Context, _ string) (func(), error) {
		close(waiting)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	p := w.earlyPort(w.deps())
	calls := newEarlyCalls()
	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, ParentSessionID: parent, Brief: "go", Early: calls.hooks()})
	require.NoError(t, err)
	<-waiting
	require.NoError(t, p.Close())
	var text string
	require.NoError(t, w.db.QueryRow(`SELECT text FROM session_messages WHERE from_session_id = ? AND to_session_id = ?`,
		res.SessionID, parent).Scan(&text))
	assert.Equal(t, sessionmsg.FailureLine(res.SessionID, sessionmsg.StartFailureReason(StartNotFinishedReason)), text)
}

// Another start that holds the placement lock too long is still named.
func TestAnEarlyStartNamesAPlacementLockTimeout(t *testing.T) {
	w := newWorld(t)
	stubPlacementLock(t, func(context.Context, string) (func(), error) { return nil, context.DeadlineExceeded })
	p := w.earlyPort(w.deps())
	calls := newEarlyCalls()
	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
	require.NoError(t, err)
	require.Error(t, (<-calls.finished).err)
	assert.Equal(t, LockTimeoutReason, w.row(res.SessionID).agentError)
	calls.only(t, p)
}

// A panic in the background is that start's failure, not the hub's end: the
// row gets a reason, its target is free again and Close does not wait on it.
func TestAnEarlyStartContainsAPanic(t *testing.T) {
	t.Run("before the launch", func(t *testing.T) {
		w := newWorld(t)
		beforeLaunch = func(int64) { panic("private words") }
		t.Cleanup(func() { beforeLaunch = nil })
		logged := captureLog(t)
		p := w.earlyPort(w.deps())
		calls := newEarlyCalls()
		req := handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Early: calls.hooks()}
		res, err := p.Start(t.Context(), req)
		require.NoError(t, err)
		f := <-calls.finished
		assert.Equal(t, res.SessionID, f.id)
		require.ErrorIs(t, f.err, errStartPanicked)
		assert.NotErrorIs(t, f.err, handlers.ErrStartNotSettled)
		assert.Equal(t, StartNotFinishedReason, w.row(res.SessionID).agentError)
		assert.False(t, Starting(res.SessionID))

		beforeLaunch = nil
		again, err := p.Start(t.Context(), req)
		require.NoError(t, err, "the target is not held")
		assert.Equal(t, finishedCall{id: again.SessionID}, <-calls.finished)
		w.launched(again.SessionID)
		calls.only(t, p)
		assert.Contains(t, logged.String(), "panicked (string)")
		assert.NotContains(t, logged.String(), "private words")
	})
	t.Run("in the watch", func(t *testing.T) {
		w := newWorld(t)
		d := w.deps()
		d.beforeWatchPoll = func(int64) { panic("private words") }
		p := w.earlyPort(d)
		calls := newEarlyCalls()
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		require.ErrorIs(t, (<-calls.finished).err, handlers.ErrStartNotSettled)
		assert.False(t, w.row(res.SessionID).failed, "its run is in the host")
		w.launched(res.SessionID)
		assert.False(t, Starting(res.SessionID))
		calls.only(t, p)
	})
	t.Run("in Started", func(t *testing.T) {
		w := newWorld(t)
		p := w.earlyPort(w.deps())
		calls := newEarlyCalls()
		calls.onStarted = func(int64) { panic("private words") }
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		assert.Equal(t, StateRunning, res.State)
		w.launched(res.SessionID)
		assert.False(t, Starting(res.SessionID))
		calls.only(t, p)
	})
}

// A start whose reason could not be written is not settled.
func TestAnEarlyStartWhoseReasonIsNotWrittenIsNotSettled(t *testing.T) {
	for name, deps := range map[string]func(w *world) Deps{
		"the fallback's": func(w *world) Deps {
			d := w.deps()
			d.Socket = droppingSocket(w.t)
			return d
		},
		"the watch's": func(w *world) Deps {
			d := w.deps()
			d.Shell, d.LaunchWatch = w.exit127(), time.Hour // ends with the run
			return d
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			_, err := w.db.Exec(`CREATE TRIGGER full BEFORE UPDATE OF agent_error ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
			require.NoError(t, err)
			p := w.earlyPort(deps(w))
			calls := newEarlyCalls()
			res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
			require.NoError(t, err)
			f := <-calls.finished
			assert.Equal(t, res.SessionID, f.id)
			require.ErrorIs(t, f.err, handlers.ErrStartNotSettled)
			assert.Empty(t, w.row(res.SessionID).agentError)
			calls.only(t, p)
		})
	}
}

// The fallback's reason is for a row that has neither a state nor a run.
func TestTheFallbackReason(t *testing.T) {
	unfinished := errors.New("nothing recorded")
	for name, tc := range map[string]struct {
		err      error
		launched bool
		reason   string // the row's before
		want     string
	}{
		"nothing recorded": {err: unfinished, want: StartNotFinishedReason},
		"a reason":         {err: unfinished, reason: "claude was not found", want: "claude was not found"},
		"launched":         {err: unfinished, launched: true},
		"no error":         {},
		"already launched": {err: ErrAlreadyLaunched},
		"row running":      {err: fmt.Errorf("launch: %w", sessionhost.ErrRowRunning)},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			st, done, _, err := begin(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb})
			require.NoError(t, err)
			defer done()
			if tc.reason != "" {
				st.markFailed(ctx, tc.reason)
			}
			st.launched = tc.launched
			cancel() // the port closed
			require.NoError(t, st.recordUnfinished(ctx, tc.err))
			r := w.row(st.id)
			assert.Equal(t, tc.want, r.agentError)
			assert.Equal(t, tc.want != "", r.failed)
		})
	}
	t.Run("cancelled in its watch", func(t *testing.T) {
		w := newWorld(t)
		d := w.deps()
		d.LaunchWatch = time.Hour // ends with the cancel
		watching := make(chan struct{})
		cancelled := make(chan struct{})
		var once sync.Once
		d.beforeWatchPoll = func(int64) { once.Do(func() { close(watching) }); <-cancelled }
		p := w.earlyPort(d)
		context.AfterFunc(p.work.ctx, func() { close(cancelled) })
		calls := newEarlyCalls()
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		<-watching
		require.NoError(t, p.Close())
		f := <-calls.finished
		assert.Equal(t, res.SessionID, f.id)
		require.ErrorIs(t, f.err, handlers.ErrStartNotSettled)
		assert.False(t, w.row(res.SessionID).failed)
		w.launched(res.SessionID)
	})
	t.Run("launched, then deleted", func(t *testing.T) {
		w := newWorld(t)
		beforeLaunch = func(id int64) { w.markDeleting(id) }
		t.Cleanup(func() { beforeLaunch = nil })
		d := w.deps()
		// Stopped at any moment, so it writes nothing (see launched).
		d.Shell = filepath.Join(w.stub, "idle")
		writeScript(t, d.Shell, "exec cat\n")
		p := w.earlyPort(d)
		calls := newEarlyCalls()
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		require.ErrorContains(t, (<-calls.finished).err, "was deleted before it started")
		assert.False(t, w.row(res.SessionID).failed, "its run is the delete's to end")
	})
}

// A watch that lost the host did not see how the launch ended.
func TestAnEarlyStartWhoseWatchLosesTheHostIsNotSettled(t *testing.T) {
	w := newWorld(t)
	var conn *sessionhost.Client // the finish's
	d := w.deps()
	d.LaunchWatch = time.Hour // ends with the connection
	d.beforeWatchPoll = func(int64) { _ = conn.Close() }
	p := w.earlyPort(d)
	p.control.dial = func(ctx context.Context) (*sessionhost.Client, error) {
		c, err := sessionhost.Dial(ctx, w.socket)
		conn = c
		return c, err
	}
	calls := newEarlyCalls()
	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
	require.NoError(t, err)
	f := <-calls.finished
	assert.Equal(t, res.SessionID, f.id)
	require.ErrorIs(t, f.err, handlers.ErrStartNotSettled)
	assert.False(t, w.row(res.SessionID).failed)
	w.launched(res.SessionID)
	calls.only(t, p)
}

// Close cancels an early finish and waits for it, but no longer than its
// bound.
func TestCloseWaitsForAnEarlyFinish(t *testing.T) {
	t.Run("before its place", func(t *testing.T) {
		w := newWorld(t)
		waiting := make(chan struct{})
		stubPlacementLock(t, func(ctx context.Context, _ string) (func(), error) {
			close(waiting)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		p := w.earlyPort(w.deps())
		calls := newEarlyCalls()
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		<-waiting
		require.NoError(t, p.Close())
		require.Len(t, calls.finished, 1, "the finish ended before Close returned")
		f := <-calls.finished
		require.Error(t, f.err)
		assert.NotErrorIs(t, f.err, handlers.ErrStartNotSettled, "its reason is on the row")
		assert.Equal(t, StartNotFinishedReason, w.row(res.SessionID).agentError)
		assert.False(t, Starting(res.SessionID))
	})
	// The host is not at fault when the port's close cut the call to it.
	for name, answer := range map[string]func(ctx context.Context, socket string) (*sessionhost.Client, error){
		"reaching the host": func(ctx context.Context, _ string) (*sessionhost.Client, error) { return nil, ctx.Err() },
		"reading the host": func(ctx context.Context, socket string) (*sessionhost.Client, error) {
			return sessionhost.Dial(context.WithoutCancel(ctx), socket) // its List then ends with ctx
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := w.earlyPort(w.deps())
			waiting := make(chan struct{})
			p.control.dial = func(ctx context.Context) (*sessionhost.Client, error) {
				close(waiting)
				<-ctx.Done()
				return answer(ctx, w.socket)
			}
			calls := newEarlyCalls()
			res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
			require.NoError(t, err)
			<-waiting
			require.NoError(t, p.Close())
			f := <-calls.finished
			require.ErrorIs(t, f.err, context.Canceled)
			assert.NotErrorIs(t, f.err, handlers.ErrStartNotSettled, "its reason is on the row")
			assert.Equal(t, StartNotFinishedReason, w.row(res.SessionID).agentError)
		})
	}
	t.Run("past the bound", func(t *testing.T) {
		w := newWorld(t)
		launching := newGate(t)
		d := w.deps()
		d.beforeHost = func(int64) { launching.wait() } // does not heed the cancel
		p := w.earlyPort(d)
		bound, waiting := make(chan struct{}), make(chan struct{})
		p.closeBound = func() <-chan struct{} { close(waiting); return bound }
		calls := newEarlyCalls()
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Brief: "go", Early: calls.hooks()})
		require.NoError(t, err)
		<-launching.at
		closed := make(chan error, 1)
		go func() { closed <- p.Close() }()
		<-waiting
		assert.Empty(t, closed, "Close waits for the finish")
		close(bound)
		require.NoError(t, <-closed)
		assert.Empty(t, calls.finished, "the finish is still held")
		assert.Empty(t, w.row(res.SessionID).agentError)

		launching.open()
		f := <-calls.finished
		assert.Equal(t, res.SessionID, f.id)
		assert.Error(t, f.err)
		// The launch itself records its failure on the cancelled context, so
		// the fallback finds a reason and keeps it.
		r := w.row(res.SessionID)
		assert.Equal(t, "the session host did not launch the session", r.agentError)
		assert.True(t, r.failedAtState)
		assert.False(t, w.running(res.SessionID))
	})
}

func TestCloseWithoutEarlyWorkWaitsForNothing(t *testing.T) {
	w := newWorld(t)
	p := NewPort(w.deps(), nil)
	p.closeBound = func() <-chan struct{} {
		t.Error("Close waited")
		return nil
	}
	require.NoError(t, p.Close())
	require.NoError(t, p.Close(), "twice is as good as once")
	calls := newEarlyCalls()
	_, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Early: calls.hooks()})
	require.ErrorIs(t, err, errPortClosed)
	assert.Zero(t, w.sessionCount())
}

// Two finishes of two workbenches run at once on the port's one control
// connection: the later one may end first.
func TestTwoEarlyFinishesRunSideBySide(t *testing.T) {
	w := newWorld(t)
	gates := map[int64]*gate{}
	var mu sync.Mutex
	gateOf := func(id int64) *gate {
		mu.Lock()
		defer mu.Unlock()
		if gates[id] == nil {
			gates[id] = newGate(t)
		}
		return gates[id]
	}
	d := w.deps()
	d.beforeHost = func(id int64) { gateOf(id).wait() }
	p := w.earlyPort(d)
	calls := newEarlyCalls()
	start := func(wb, target int64) int64 {
		res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: wb, Target: ptr(target), Early: calls.hooks()})
		require.NoError(t, err)
		return res.SessionID
	}
	first := start(w.wb, w.target("Ship it"))
	other, err := w.db.CreateWorkbench("other", newRepo(t, true))
	require.NoError(t, err)
	home := w.wb
	w.wb = other
	otherTarget := w.target("Ship that")
	w.wb = home
	second := start(other, otherTarget)
	<-gateOf(first).at
	<-gateOf(second).at

	gateOf(second).open()
	assert.Equal(t, finishedCall{id: second}, <-calls.finished)
	assert.False(t, w.running(first))
	gateOf(first).open()
	assert.Equal(t, finishedCall{id: first}, <-calls.finished)
	w.launched(first)
	w.launched(second)
	calls.only(t, p)
}

// The target is taken until the finish ends, not only until the answer.
func TestASecondStartOfTheTargetWaitsForTheFinish(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	launching := newGate(t)
	d := w.deps()
	d.beforeHost = func(int64) { launching.wait() }
	p := w.earlyPort(d)
	calls := newEarlyCalls()
	req := handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Early: calls.hooks()}
	first, err := p.Start(t.Context(), req)
	require.NoError(t, err)
	<-launching.at
	_, err = p.Start(t.Context(), req)
	require.ErrorIs(t, err, handlers.ErrStartInProgress)
	assert.Equal(t, 1, w.sessionCount())

	launching.open()
	assert.Equal(t, finishedCall{id: first.SessionID}, <-calls.finished)
	second, err := p.Start(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, finishedCall{id: second.SessionID}, <-calls.finished)
	w.launched(first.SessionID)
	w.launched(second.SessionID)
	calls.only(t, p)
}

// A row deleted while its finish waits for the placement lock is not
// launched; one only marked (Undo may bring it back) does not stay in
// Starting….
func TestADeletedRowIsNotLaunched(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("gone=%v", gone), func(t *testing.T) {
			w := newWorld(t)
			placing := newGate(t)
			stubPlacementLock(t, func(ctx context.Context, path string) (func(), error) {
				placing.wait()
				return fsutil.LockFile(ctx, path)
			})
			d := w.deps()
			d.beforeHost = func(int64) { t.Error("the host was asked for a launch") }
			p := w.earlyPort(d)
			calls := newEarlyCalls()
			res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Early: calls.hooks()})
			require.NoError(t, err)
			<-placing.at
			if gone {
				_, err = w.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, res.SessionID)
				require.NoError(t, err)
			} else {
				w.markDeleting(res.SessionID)
			}
			placing.open()
			require.ErrorContains(t, (<-calls.finished).err, "was deleted before it started")
			assert.False(t, w.running(res.SessionID))
			if gone {
				assert.Zero(t, w.sessionCount())
			} else {
				assert.Equal(t, StartNotFinishedReason, w.row(res.SessionID).agentError)
			}
			calls.only(t, p)
		})
	}
}

func TestAnEarlyOpenExistingWithNoSessionStartsANewOne(t *testing.T) {
	w := newWorld(t)
	p := w.earlyPort(w.deps())
	calls := newEarlyCalls()
	res, err := p.Start(t.Context(), handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), OpenExisting: true,
		Early: calls.hooks()})
	require.NoError(t, err)
	assert.Equal(t, StateStarting, res.State)
	assert.Equal(t, []int64{res.SessionID}, calls.startedIDs())
	assert.Equal(t, finishedCall{id: res.SessionID}, <-calls.finished)
	w.launched(res.SessionID)
	calls.only(t, p)
}

// The recovery of an interrupted start whose run is over: the row gets what
// the launch watch would have written, unless it has a state.
func TestFailInterruptedStartOfAnExitedRun(t *testing.T) {
	// exited is a session whose run is over in the host, with nothing said on
	// the row.
	exited := func(w *world, d Deps, script string) int64 {
		w.t.Helper()
		if script != "" {
			d.Shell = filepath.Join(w.stub, "exits")
			writeScript(w.t, d.Shell, script)
		}
		d.LaunchWatch = 0 // not watched
		res, err := Start(w.t.Context(), d, handlers.StartRequest{Workbench: w.wb, Brief: "go", Place: "folder"})
		require.NoError(w.t, err)
		eventually(w.t, "the run is over", func() bool {
			info, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
			return ok && info.Exited
		})
		require.False(w.t, w.row(res.SessionID).failed)
		return res.SessionID
	}
	for name, tc := range map[string]struct {
		script string
		deps   func(w *world) Deps
		want   string
	}{
		"no agent":     {"exit 127\n", (*world).deps, "claude was not found"},
		"another exit": {"exit 3\n", (*world).deps, StartNotFinishedReason},
		"not marked":   {"", func(w *world) Deps { d := w.preparedDeps(); w.setRefuseMark(true); return d }, RunNotMarkedReason},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			id := exited(w, tc.deps(w), tc.script)
			require.NoError(t, w.port().FailInterruptedStart(t.Context(), id))
			r := w.row(id)
			assert.Equal(t, tc.want, r.agentError)
			assert.True(t, r.failedAtState)
			_, held := findRun(w.list(), sessionhost.Scope(w.dbPath), id)
			assert.True(t, held, "the run is not forgotten")
		})
	}
	t.Run("a state", func(t *testing.T) {
		w := newWorld(t)
		id := exited(w, w.deps(), "exit 127\n")
		_, err := w.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-12-31T12:00:00.000Z' WHERE id = ?`, id)
		require.NoError(t, err)
		before := w.row(id)
		require.NoError(t, w.port().FailInterruptedStart(t.Context(), id))
		assert.Equal(t, before, w.row(id))
	})
	t.Run("launched again before the write", func(t *testing.T) {
		w := newWorld(t)
		id := exited(w, w.deps(), "exit 127\n")
		p, before := w.launchedAgainBeforeTheWrite(id)
		require.NoError(t, p.FailInterruptedStart(t.Context(), id))
		assert.Equal(t, before, w.failureFields(id))
	})
	t.Run("the write fails", func(t *testing.T) {
		w := newWorld(t)
		id := exited(w, w.deps(), "exit 127\n")
		_, err := w.db.Exec(`CREATE TRIGGER full BEFORE UPDATE OF agent_error ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
		require.NoError(t, err)
		require.Error(t, w.port().FailInterruptedStart(t.Context(), id))
		assert.False(t, w.row(id).failed)
	})
}

// The recovery of a start its tower did not live to finish: only a row with
// no run in any host and no state gets the reason.
func TestFailInterruptedStart(t *testing.T) {
	t.Run("no run", func(t *testing.T) {
		w := newWorld(t)
		id := w.begin(handlers.StartRequest{Workbench: w.wb})
		require.NoError(t, w.port().FailInterruptedStart(t.Context(), id))
		r := w.row(id)
		assert.Equal(t, TowerRestartedReason, r.agentError)
		assert.True(t, r.failedAtState)
	})
	t.Run("a reason", func(t *testing.T) {
		w := newWorld(t)
		id := w.begin(handlers.StartRequest{Workbench: w.wb})
		require.NoError(t, w.db.SetTerminalSessionLaunchError(t.Context(), id, "claude was not found", time.Now()))
		require.NoError(t, w.port().FailInterruptedStart(t.Context(), id))
		assert.Equal(t, "claude was not found", w.row(id).agentError)
	})
	t.Run("launched again before the write", func(t *testing.T) {
		w := newWorld(t)
		id := w.begin(handlers.StartRequest{Workbench: w.wb})
		p, before := w.launchedAgainBeforeTheWrite(id)
		require.NoError(t, p.FailInterruptedStart(t.Context(), id))
		assert.Equal(t, before, w.failureFields(id))
	})
	t.Run("a gone row", func(t *testing.T) {
		w := newWorld(t)
		require.NoError(t, w.port().FailInterruptedStart(t.Context(), 999))
	})
	t.Run("a run", func(t *testing.T) {
		w := newWorld(t)
		res, err := Start(t.Context(), w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "go"})
		require.NoError(t, err)
		w.launched(res.SessionID)
		before := w.row(res.SessionID)
		require.NoError(t, w.port().FailInterruptedStart(t.Context(), res.SessionID))
		assert.Equal(t, before, w.row(res.SessionID))
	})
	t.Run("a run in an earlier host", func(t *testing.T) {
		w := newWorld(t)
		id := w.begin(handlers.StartRequest{Workbench: w.wb})
		socket := w.legacyHost()
		w.legacyRun(socket, id)
		p := NewPort(w.legacyDeps(socket), nil)
		t.Cleanup(func() { _ = p.Close() })
		require.NoError(t, p.FailInterruptedStart(t.Context(), id))
		assert.False(t, w.row(id).failed)
	})
	t.Run("host unreadable", func(t *testing.T) {
		w := newWorld(t)
		id := w.begin(handlers.StartRequest{Workbench: w.wb})
		d := w.deps()
		d.Socket = droppingSocket(t)
		p := NewPort(d, nil)
		t.Cleanup(func() { _ = p.Close() })
		require.Error(t, p.FailInterruptedStart(t.Context(), id))
		assert.False(t, w.row(id).failed)
	})
}

// failureFields is what a recorded start failure writes on row id: its state,
// its failure stamp, its reason and its finish.
func (w *world) failureFields(id int64) (f struct{ state, failedAt, reason, finished string }) {
	w.t.Helper()
	require.NoError(w.t, w.db.QueryRow(`SELECT COALESCE(agent_state, ''), COALESCE(agent_failed_at, ''), agent_error,
		COALESCE(finished_at, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&f.state, &f.failedAt, &f.reason, &f.finished))
	return f
}

// launchedAgainBeforeTheWrite is a port whose recovery of finished row id
// loses to another client's launch of it: once the recovery has looked at the
// hosts and is about to write (it reads the clock for the write's stamp), the
// row gets that launch's generation, and its agent has said nothing yet. The
// fields are the row's before the recovery, which it must keep.
func (w *world) launchedAgainBeforeTheWrite(id int64) (*Port, struct{ state, failedAt, reason, finished string }) {
	w.t.Helper()
	_, err := w.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-31T11:00:00Z' WHERE id = ?`, id)
	require.NoError(w.t, err)
	d := w.deps()
	d.LaunchWatch = time.Nanosecond
	var once sync.Once
	d.Clock = func() time.Time {
		once.Do(func() {
			_, err := w.db.Exec(`UPDATE terminal_sessions SET launch_gen = launch_gen + 1 WHERE id = ?`, id)
			assert.NoError(w.t, err)
		})
		return time.Now()
	}
	p := NewPort(d, nil)
	w.t.Cleanup(func() { _ = p.Close() })
	before := w.failureFields(id)
	require.Equal(w.t, "2026-12-31T11:00:00Z", before.finished)
	require.Empty(w.t, before.state)
	return p, before
}

// captureLog collects the log's lines until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}
