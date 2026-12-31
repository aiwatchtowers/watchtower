package sessionstart

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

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

// earlyWorkBudget bounds the background part of an early start. It equals the
// budget of the CLI's detached finish (finishBudget in
// cmd/workbench_session.go).
const earlyWorkBudget = 3 * time.Minute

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

// run runs work, whose room is reserved, in the background within
// earlyWorkBudget.
func (w *earlyWork) run(work func(ctx context.Context)) {
	go func() {
		defer w.end()
		ctx, cancel := context.WithTimeout(w.ctx, earlyWorkBudget)
		defer cancel()
		work(ctx)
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
// the start itself, as one that is not early.
func (p *Port) startEarly(ctx context.Context, d Deps, r handlers.StartRequest) (handlers.StartResult, error) {
	d.watchLater = func(row int64, watch func(ctx context.Context) error) bool {
		if !p.work.reserve() {
			return false
		}
		p.work.run(func(ctx context.Context) { r.Early.Finished(row, watch(ctx)) })
		return true
	}
	st, done, res, err := begin(ctx, d, r)
	if st == nil {
		return res, err
	}
	if !p.work.reserve() {
		return st.finishNow(ctx, done)
	}
	if err := r.Early.Started(st.id); err != nil {
		p.work.end()
		log.Printf("sessionstart: session %d: its early start was refused, it is started before the answer (%s)", st.id, errClass(err))
		return st.finishNow(ctx, done)
	}
	p.work.run(func(ctx context.Context) {
		err := st.finish(ctx)
		if err != nil {
			tellParentOfFailedStart(ctx, d, st.id, err)
			st.recordUnfinished(ctx, err)
		}
		done()
		r.Early.Finished(st.id, err)
	})
	return handlers.StartResult{SessionID: st.id, State: StateStarting}, nil
}

// recordUnfinished is the last line of defence of a background finish that
// ended with err: a row it left with neither a run nor a state would stay in
// Starting… for good. Writers of the state meanwhile: finish's own reasons and
// the hooks of a run another client launched; both keep what they wrote. A
// row whose run this finish launched is its watch's and its hooks'.
func (s *newStart) recordUnfinished(ctx context.Context, err error) {
	if err == nil || s.launched || errors.Is(err, ErrAlreadyLaunched) || errors.Is(err, sessionhost.ErrRowRunning) {
		return
	}
	// The port may be closing: the write does not need its context.
	if _, werr := s.d.DB.SetSessionStartFailure(context.WithoutCancel(ctx), s.id, StartNotFinishedReason, s.d.now()); werr != nil {
		log.Printf("sessionstart: session %d: its unfinished start was not recorded (%s)", s.id, errClass(werr))
	}
}

// FailInterruptedStart records TowerRestartedReason on a session whose early
// start its tower did not live to finish. A row with a run in the session host
// (or a live one in an earlier host), with an agent state, or gone is left as
// it is. A host that cannot be read is an error, with nothing written: the
// session may run there.
func (p *Port) FailInterruptedStart(ctx context.Context, sessionID int64) error {
	_, ok, err := p.find(ctx, sessionID)
	if err != nil || ok {
		return err
	}
	if _, ok, err = p.d.legacyRunOf(ctx, sessionID); err != nil || ok {
		return err
	}
	if _, err := p.d.DB.SetSessionStartFailure(ctx, sessionID, TowerRestartedReason, p.d.now()); err != nil {
		return fmt.Errorf("failing the interrupted start of session %d: %w", sessionID, err)
	}
	return nil
}
