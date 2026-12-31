package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

const (
	// StartNotFinishedReason is agent_error of an early start that ended with
	// nothing launched and no reason of its own on the row.
	StartNotFinishedReason = "The start did not finish — start it again"
	// TowerRestartedReason is agent_error of an early start whose tower ended
	// before the session ran (FailInterruptedStart).
	TowerRestartedReason = "The tower restarted before this session started"
)

// FinishBudget bounds a start finished after its answer, in the background of
// a port or in the CLI's detached `workbench session finish`: the worktree,
// its integration and the launch.
const FinishBudget = 3 * time.Minute

// errStartPanicked is the error of background work that panicked.
var errStartPanicked = errors.New("the start hit an internal error")

// contained runs work of session row and turns a panic into errStartPanicked:
// in a goroutine of its own it would end the hub. The panic's type and stack
// are logged, never its value (FILES-01).
func contained(row int64, work func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("sessionstart: session %d: its early start panicked (%T)\n%s", row, p, debug.Stack())
			err = errStartPanicked
		}
	}()
	return work()
}

// Starting reports whether this process is placing or launching the new
// session id: from its row's insert until its finish ended.
func Starting(id int64) bool {
	inFlight.Lock()
	defer inFlight.Unlock()
	_, ok := inFlight.rows[id]
	return ok
}

// earlyWork is a port's background work: the context it runs on and how many
// pieces of it run.
type earlyWork struct {
	ctx    context.Context //nolint:containedctx // outlives the calls that start the work
	cancel context.CancelFunc

	mu      sync.Mutex
	closed  bool
	running int
	// idle is closed once the work a close waits for has ended.
	idle chan struct{}
}

func newEarlyWork() *earlyWork {
	ctx, cancel := context.WithCancel(context.Background())
	return &earlyWork{ctx: ctx, cancel: cancel, idle: make(chan struct{})}
}

// reserve makes room for one piece of work, which ends with end; false after
// close.
func (w *earlyWork) reserve() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.running++
	return true
}

func (w *earlyWork) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running--
	if w.closed && w.running == 0 {
		close(w.idle)
	}
}

// close cancels the work and lets no more in, then waits until it ended or
// bound() fires; bound is not asked for when nothing runs.
func (w *earlyWork) close(bound func() <-chan struct{}) {
	w.mu.Lock()
	w.closed = true
	running := w.running
	w.mu.Unlock()
	w.cancel()
	if running == 0 {
		return
	}
	select {
	case <-w.idle:
	case <-bound():
	}
}

// run runs work of session row, whose room is reserved, in the background
// within FinishBudget.
func (w *earlyWork) run(row int64, work func(ctx context.Context)) {
	go func() {
		defer w.end()
		ctx, cancel := context.WithTimeout(w.ctx, FinishBudget)
		defer cancel()
		_ = contained(row, func() error { work(ctx); return nil }) // logged; the work contains its own steps
	}()
}

// defaultCloseBound fires handlers.StopWait after the call.
func defaultCloseBound() <-chan struct{} {
	passed := make(chan struct{})
	time.AfterFunc(handlers.StopWait, func() { close(passed) })
	return passed
}

// startEarly is Start for a request with Early: a new session is answered
// {id, starting} once its row is written and r.Early.Started accepted it, and
// is placed and launched in the background; a reopened one is answered once
// the host holds its launch, and only the launch watch runs on. Started
// refusing, or the port closed since the call came in, makes the call finish
// the start itself, as one that is not early. Finished hears
// handlers.ErrStartNotSettled of a start that may have left neither a run's
// result nor a reason on the row.
func (p *Port) startEarly(ctx context.Context, d Deps, r handlers.StartRequest) (handlers.StartResult, error) {
	var unsettled atomic.Bool
	d.unsettled = func() { unsettled.Store(true) }
	finished := func(row int64, err error) {
		switch {
		case !unsettled.Load():
		case err == nil:
			err = handlers.ErrStartNotSettled
		default:
			err = fmt.Errorf("%w: %w", handlers.ErrStartNotSettled, err)
		}
		r.Early.Finished(row, err)
	}
	d.watchLater = func(row int64, watch func(ctx context.Context) error) bool {
		if !p.work.reserve() {
			return false
		}
		p.work.run(row, func(ctx context.Context) {
			err := contained(row, func() error { return watch(ctx) })
			if errors.Is(err, errStartPanicked) {
				d.unsettled()
			}
			finished(row, err)
		})
		return true
	}
	st, done, res, err := begin(ctx, d, r)
	if st == nil {
		return res, err
	}
	if !p.work.reserve() {
		return st.finishNow(ctx, done)
	}
	if err := contained(st.id, func() error { return r.Early.Started(st.id) }); err != nil {
		p.work.end()
		log.Printf("sessionstart: session %d: its early start was refused, it is started before the answer (%s)", st.id, errClass(err))
		return st.finishNow(ctx, done)
	}
	st.early = true
	p.work.run(st.id, func(ctx context.Context) {
		err := contained(st.id, func() error { return st.finish(ctx) })
		if err != nil && contained(st.id, func() error {
			werr := st.recordUnfinished(ctx, err)
			tellParentOfFailedStart(ctx, d, st.id, err) // reads the reason off the row
			return werr
		}) != nil {
			d.unsettled()
		}
		done() // before finished: the slice its nudge publishes must read Starting false
		finished(st.id, err)
	})
	return handlers.StartResult{SessionID: st.id, State: StateStarting}, nil
}

// recordUnfinished is the last line of defence of a background finish that
// ended with err: a row it left with neither a run nor a state would stay in
// Starting… for good. Writers of the state meanwhile: finish's own reasons and
// the hooks of a run another client launched; both keep what they wrote. So
// does a launch by another client whose agent has not said anything yet: the
// write is for the row's first launch only (newRowGen, which this start
// holds). A row whose run this finish launched is its watch's and its hooks'.
// An error: the row may have neither, because the write failed or the watch
// panicked.
func (s *newStart) recordUnfinished(ctx context.Context, err error) error {
	if s.launched && errors.Is(err, errStartPanicked) {
		return err
	}
	if err == nil || s.launched || errors.Is(err, ErrAlreadyLaunched) || errors.Is(err, sessionhost.ErrRowRunning) {
		return nil
	}
	// The port may be closing: the write does not need its context.
	if _, werr := s.d.DB.SetSessionStartFailure(context.WithoutCancel(ctx), s.id, newRowGen, StartNotFinishedReason, s.d.now()); werr != nil {
		log.Printf("sessionstart: session %d: its unfinished start was not recorded (%s)", s.id, errClass(werr))
		return werr
	}
	return nil
}

// FailInterruptedStart records why a session does not run whose early start
// its tower did not live to finish, or finished as handlers.ErrStartNotSettled:
// TowerRestartedReason without a run, exitedReason for a run the session host
// still holds as exited (it stays there). A row with a live run (in an earlier
// host too), with an agent state, or gone is left as it is. So is a row
// launched again since its start: the look at the hosts and the write are not
// one step, and another client's launch between them (the Desktop's open or
// Start fresh, a reopen) has no run in the host yet or has just replaced the
// exited one, and no agent state. An early start is a new row's, so its launch
// is the row's first (newRowGen) and every later one bumps launch_gen: the
// write is for that generation only, in its own statement
// (db.SetSessionStartFailure names the writers). The newer launch wins and
// nil is returned, so the caller drops the marker and the recovery does not
// come back. An error means that nothing was written and the start is still to
// be recovered: a host that cannot be read (the session may run there), or a
// failed write.
func (p *Port) FailInterruptedStart(ctx context.Context, sessionID int64) error {
	info, held, err := p.find(ctx, sessionID)
	if err != nil || (held && !info.Exited) {
		return err
	}
	if _, live, err := p.d.legacyRunOf(ctx, sessionID); err != nil || live {
		return err
	}
	reason := TowerRestartedReason
	if held {
		if reason, err = p.d.exitedReason(ctx, sessionID, info.Code); err != nil {
			return fmt.Errorf("failing the interrupted start of session %d: %w", sessionID, err)
		}
	}
	if _, err := p.d.DB.SetSessionStartFailure(ctx, sessionID, newRowGen, reason, p.d.now()); err != nil {
		return fmt.Errorf("failing the interrupted start of session %d: %w", sessionID, err)
	}
	return nil
}

// exitedReason is what watchLaunch records of new session row's first run, over
// with code; StartNotFinishedReason for an exit that it takes for the session's
// own end. The row of a new session had no run mark before that run.
func (d Deps) exitedReason(ctx context.Context, row int64, code *int) (string, error) {
	var kind string
	err := d.DB.QueryRowContext(ctx, `SELECT kind FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, row).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return StartNotFinishedReason, nil // nothing left to write it on
	}
	if err != nil {
		return "", fmt.Errorf("reading its agent: %w", err)
	}
	agent := agentkind.Kind(kind)
	if marksRun(agent) {
		switch d.runMark(ctx, launchedRun{row: row}) {
		case unmarked:
			return RunNotMarkedReason, nil
		case unreadable:
			if code != nil && *code == harness.RunNotMarkedExit {
				return RunNotMarkedReason, nil
			}
		case marked:
		}
	}
	if code != nil && *code == 127 {
		return notFoundReason(agent), nil
	}
	return StartNotFinishedReason, nil
}
