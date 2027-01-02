package automations

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
)

// maxAbandonedRuns is how many abandoned script goroutines (AbandonedRuns)
// make the executor stop claiming: each one still burns a CPU, so past this
// many no new run starts until they end.
const maxAbandonedRuns = 2

// runawayDisabledReason is what the executor writes on a run whose script
// goroutine it had to abandon, after disabling the automation.
const runawayDisabledReason = "runaway script — check and re-enable"

// ErrRunNotClaimed is what ExecuteInline returns when its run could not be
// claimed: it is no longer queued, or its automation is at its concurrency.
var ErrRunNotClaimed = errors.New("automation run could not be claimed")

// ErrNotRunnable is what ExecuteBuiltinInline returns for a run whose
// automation is not a confirmed slot automation; the run was cancelled
// not_runnable, never claimed.
var ErrNotRunnable = errors.New("the automation is not runnable")

// ErrRecipeChanged is what ExecuteInlinePinned returns when the automation's
// approval hash is no longer the one its caller checked; the run was
// cancelled, never claimed.
var ErrRecipeChanged = errors.New("the recipe changed since it was checked")

// ExecutorOptions tunes NewExecutor.
type ExecutorOptions struct {
	// MaxConcurrent is how many runs may be running at once across every
	// automation (waiting runs do not count); ≤ 0 = MaxConcurrentRuns.
	MaxConcurrent int
	// Modules builds each run's SDK; nil = DefaultModules.
	Modules func(b Backends) []Module
	// Logger receives the executor's errors and notices; nil = log.Default().
	Logger *log.Logger
	// FullWake reports the system capability bits and whether the Mac is
	// fully awake (board #877; powerstate.Probe); while full is false (a
	// Power Nap dark wake) Step claims no queued run and resumes no run kept
	// for a resume. caps go into the dark/full log lines. nil = always awake.
	FullWake func() (caps uint32, full bool)
	// Consent reads the background-AI state before a background run of an
	// AI recipe is claimed (heldForConsent); nil reads aiconsent.Current,
	// which fails closed.
	Consent aiconsent.Reader
	// Writer is the always-on hub's writer-lease probe (writer.go): while
	// it says no, the executor runs and sweeps only workbench recipes'
	// owner-started runs (localRun) and writes no other run row. nil =
	// always the writer (no workspace link).
	Writer func() bool
	// Lease is Writer with the lease epoch and the host's role
	// (HostLease); it wins over Writer when both are set.
	Lease func() HostLease
	// LeaseNow is the lease as this process holds it in memory — no file
	// read, no database write — asked inside a journalled run's finish
	// transaction with the write lock held (finishFence). nil = the Lease
	// (or Writer) probe, which may run the daemon's deferred built-in sweep
	// and so must not be asked there in the daemon.
	LeaseNow func() HostLease
	// ShipThrough blocks until the current state of rows has shipped to
	// the relay (host.Host.ShipThrough): the barrier before a
	// journalled run's External effect (Task 20, beforeEffect); voidMark
	// is the run's db.HandbackSkipMark read before its claim. nil = no
	// workspace link, nothing to ship.
	ShipThrough func(ctx context.Context, rows []db.JournalRow, voidMark int64) error
	// EffectLease is the lease as this process holds it in memory, for an
	// executor that runs without Lease (the daemon's slot executor: its
	// inline claims are at epoch 0, so the run fence never applies to
	// them). Set, an inline run records its epoch when claimed, and its
	// External effect (beforeEffect) and that effect's result write
	// (Binding.Fence) are refused once the lease is not held or held under
	// another epoch. nil = the run fence (LeaseNow).
	EffectLease func() HostLease
}

// Executor claims queued runs and executes them (spec §7.3): it cancels a
// queued run of a non-runnable automation, claims under the per-automation
// concurrency and MaxConcurrent, runs the claimed recipe snapshot in a fresh
// sandbox, and commits state and outputs only with a succeeded run (AUTO-04).
type Executor struct {
	db            *db.DB
	b             Backends
	clock         Clock
	maxConcurrent int
	modules       func(Backends) []Module
	logger        *log.Logger
	// abandoned counts abandoned script goroutines (AbandonedRuns); tests
	// replace it.
	abandoned func() int
	// finishPause waits before finish attempt n+1 (finishRetryPause; tests
	// replace it).
	finishPause func(ctx context.Context, attempt int)

	// fullWake is ExecutorOptions.FullWake (always true when unset).
	fullWake func() (caps uint32, full bool)
	// consent is ExecutorOptions.Consent (aiconsent.Current when unset).
	consent aiconsent.Reader
	// writer is ExecutorOptions.Writer's gate.
	writer writerGate
	// leaseNow is ExecutorOptions.LeaseNow (the writer probe when unset).
	leaseNow func() HostLease
	// shipThrough is ExecutorOptions.ShipThrough.
	shipThrough func(ctx context.Context, rows []db.JournalRow, voidMark int64) error
	// effectLease is ExecutorOptions.EffectLease.
	effectLease func() HostLease
	// othersUnswept: the start sweep ran without the lease, over the
	// workbench runs only; the rest is swept at the first poll holding it,
	// before any of them is claimed. A wait that left because the lease
	// moved (leaseMovedLeave) sets it again: its run is swept then.
	othersUnswept atomic.Bool
	// sweptEpoch is the lease epoch the last sweep of the journalled runs
	// ran under. A poll holding the lease under another epoch sweeps them
	// again (sweepOthers): the lease went to the other host and came back,
	// so a run the other host claimed, ran or kept waiting is now this
	// host's to end or resume — once (AUTO-08 amendment, Task 21).
	sweptEpoch atomic.Uint64
	// effectsUnsettled: the last settle of stranded effects
	// (settleStrandedEffects) left a row; the next poll holding the lease
	// tries again — after settleRetryAt (unix nanos) when the pass failed on
	// a write or a list, so a row that keeps failing does not rerun every
	// lookup at every poll; at once when it only stopped for the lease.
	effectsUnsettled atomic.Bool
	settleRetryAt    atomic.Int64
	// settleNextAt (unix nanos): when a poll holding the lease runs a settle
	// pass with nothing pending, so a row left executing by a slot run whose
	// result write was fenced under the same epoch (no sweep follows it) is
	// settled within settleRetryGap.
	settleNextAt atomic.Int64
	// live is the runs this executor has in flight (claimed or resumed,
	// not yet finished or left); sweepOthers never ends one of them, and
	// the resume pass never claims one again.
	liveMu sync.Mutex
	live   map[int64]*liveRun

	gated atomic.Bool // claims refused for abandoned goroutines (logged once per change)
	dark  atomic.Bool // claims held for a dark wake (logged once per change)
	// readyWaits counts waits whose ready check passed and that wait for a
	// running slot: resumes take priority, so Step leaves them those slots.
	// localReadyWaits is the part of them a host without the writer lease
	// can resume (localRun): only those hold its slots (freeSlots(true)) —
	// a non-local wait stays parked until the lease returns.
	readyWaits      atomic.Int64
	localReadyWaits atomic.Int64
	wakeCh          chan struct{}
	nudgeMu         sync.Mutex
	nudge           chan struct{} // closed and replaced by every Wake
	wg              sync.WaitGroup
}

// leaseProbe is opts' lease probe: Lease, else Writer without an epoch.
func leaseProbe(opts ExecutorOptions) func() HostLease {
	if opts.Lease != nil {
		return opts.Lease
	}
	return boolProbe(opts.Writer)
}

// NewExecutor returns an executor over d. b.Clock defaults to RealClock and
// b.DB to d.
func NewExecutor(d *db.DB, b Backends, opts ExecutorOptions) *Executor {
	if b.Clock == nil {
		b.Clock = RealClock{}
	}
	if b.DB == nil {
		b.DB = d
	}
	e := &Executor{
		db: d, b: b, clock: b.Clock, maxConcurrent: opts.MaxConcurrent,
		modules: opts.Modules, logger: opts.Logger, abandoned: AbandonedRuns, finishPause: finishRetryPause,
		fullWake: opts.FullWake, consent: opts.Consent, writer: writerGate{probe: leaseProbe(opts)}, leaseNow: opts.LeaseNow, shipThrough: opts.ShipThrough, effectLease: opts.EffectLease, live: map[int64]*liveRun{}, wakeCh: make(chan struct{}, 1), nudge: make(chan struct{}),
	}
	if e.consent == nil {
		e.consent = aiconsent.Current
	}
	if e.fullWake == nil {
		e.fullWake = alwaysFullWake
	}
	if e.leaseNow == nil {
		e.leaseNow = e.writer.lease
	}
	if e.maxConcurrent <= 0 {
		e.maxConcurrent = MaxConcurrentRuns
	}
	if e.modules == nil {
		e.modules = DefaultModules
	}
	if e.logger == nil {
		e.logger = log.Default()
	}
	return e
}

// Wake asks Run for a poll now and makes every in-flight run and wait
// re-read its status (a CLI cancel, an answered ask). It never blocks.
func (e *Executor) Wake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
	e.nudgeMu.Lock()
	close(e.nudge)
	e.nudge = make(chan struct{})
	e.nudgeMu.Unlock()
}

// nudged is closed by the next Wake. Take it before reading a status, so a
// Wake after the read is never missed.
func (e *Executor) nudged() <-chan struct{} {
	e.nudgeMu.Lock()
	defer e.nudgeMu.Unlock()
	return e.nudge
}

// Wait blocks until every run goroutine Step started has finished.
func (e *Executor) Wait() { e.wg.Wait() }

// Run first ends the runs a previous daemon left running or waiting
// (failed/interrupted, AUTO-08; a live CLI dry run is spared, and a waiting
// run that can resume is kept for Step to resume) and withdraws their open
// asks (sweepAsks), then polls
// every PollInterval and on Wake until ctx is done. In-flight runs are
// interrupted with ctx and finished before Run returns nil.
func (e *Executor) Run(ctx context.Context) error {
	defer e.Wait()
	if !e.markInterrupted(ctx) {
		return nil
	}
	if err := e.sweepAsks(); err != nil {
		e.logger.Printf("automations: executor start: %v", err)
	}
	for ctx.Err() == nil {
		if _, err := e.Step(ctx); err != nil && ctx.Err() == nil {
			e.logger.Printf("automations: executor poll: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-e.clock.After(PollInterval):
		case <-e.wakeCh:
		}
	}
	return nil
}

// markInterrupted retries MarkInterruptedAutomationRuns every PollInterval
// until it succeeds (nothing is claimed before it does); false when ctx ended
// first.
//
// Without the writer lease it sweeps the workbench recipes' runs only (the
// rest are journalled rows; sweepOthers ends them once the lease is held).
func (e *Executor) markInterrupted(ctx context.Context) bool {
	for {
		lease := e.writer.allowsLease(e.logger.Printf, "executor")
		held := lease.Held
		var n int
		var err error
		if held {
			n, err = e.db.MarkInterruptedAutomationRuns(e.clock.Now())
		} else {
			n, err = e.db.MarkInterruptedAutomationRunsScoped(e.clock.Now(), true)
		}
		if err == nil {
			e.othersUnswept.Store(!held)
			e.sweptEpoch.Store(lease.Epoch)
			if held {
				e.effectsUnsettled.Store(!e.settleStrandedEffects(ctx, lease.Epoch))
			}
			if n > 0 {
				e.logger.Printf("automations: %d run(s) left by the previous daemon ended as interrupted", n)
			}
			switch kept, err := e.db.NextResumePendingAutomationRuns(); {
			case err != nil:
				e.logger.Printf("automations: executor start: listing the runs kept for a resume: %v", err)
			case len(kept) > 0:
				e.logger.Printf("automations: %d waiting run(s) left by the previous daemon will be resumed", len(kept))
			}
			return true
		}
		e.logger.Printf("automations: executor start: %v (retrying)", err)
		select {
		case <-ctx.Done():
			return false
		case <-e.clock.After(PollInterval):
		}
	}
}

// Step is one poll (the test seam): it ends dry runs whose CLI died,
// withdraws the open asks of ended runs (sweepAsks), resumes the waiting
// runs the start kept for a resume (oldest first, before any queued run;
// one whose recipe changed meanwhile is ended interrupted), cancels
// queued runs of non-runnable automations, and claims queued runs oldest
// first while running runs are fewer than MaxConcurrent, starting one
// goroutine per claim. It claims nothing while AbandonedRuns() ≥ 2 or in a
// dark wake (ExecutorOptions.FullWake false), but still cancels
// non-runnable queued runs and ends kept runs that can no longer resume. Every
// failure is returned, joined; one run's failure does not stop the others.
//
// On a host without the writer lease (ExecutorOptions.Writer, AOH spec
// §6.1) it ends only workbench dry runs, and resumes, cancels and claims
// only workbench recipes' owner-started runs (localRun): every other run
// row is journalled, so it is left as it is (a queued one runs when this
// host holds the lease again). The asks sweep runs either way (owner_asks
// are never journalled). The first poll holding the lease after a start
// without it, or under another epoch than the last sweep, first ends the
// journalled runs (sweepOthers). On the always-on host (HostLease.AOH) a
// queued run of a slack:live or workbench recipe ends unstarted
// (endOnAOHHost).
func (e *Executor) Step(ctx context.Context) (started int, err error) {
	lease := e.writer.allowsLease(e.logger.Printf, "executor")
	local := !lease.Held
	passed := false
	if !local && (e.othersUnswept.Load() || e.sweptEpoch.Load() != lease.Epoch) {
		if err := e.sweepOthers(ctx, lease.Epoch); err != nil {
			e.fenceLive(lease)
			return 0, err
		}
		passed = true
	} else if at := e.clock.Now().UnixNano(); !local && at >= e.settleRetryAt.Load() &&
		(e.effectsUnsettled.Load() || at >= e.settleNextAt.Load()) {
		e.effectsUnsettled.Store(!e.settleStrandedEffects(ctx, lease.Epoch))
		passed = true
	}
	// The settle pass runs lookups and can outlast the lease: one that
	// moved or was lost meanwhile claims nothing under the old answer; the
	// next poll sweeps under the new one.
	if l := e.leaseNow(); passed && (!l.Held || l.Epoch != lease.Epoch) {
		e.fenceLive(l)
		return 0, nil
	}
	// After the sweep, which leaves the live runs alone: a run stopped here
	// is swept at the next poll holding the lease (untrack).
	e.fenceLive(lease)
	now := e.clock.Now()
	var errs []error
	markStale := e.db.MarkStaleDryRuns
	if local {
		markStale = e.db.MarkStaleWorkbenchDryRuns
	}
	if n, err := markStale(now); err != nil {
		errs = append(errs, err)
	} else if n > 0 {
		e.logger.Printf("automations: %d dry run(s) past their deadline ended (their CLI process stopped)", n)
	}
	if err := e.sweepAsks(); err != nil {
		errs = append(errs, err)
	}
	gated := e.claimsGated()
	gated = e.darkWakeGated() || gated // both run, so each logs its own change
	resumes, err := e.db.NextResumePendingAutomationRuns()
	if err != nil {
		return 0, errors.Join(append(errs, err)...)
	}
	queued, err := e.db.NextQueuedAutomationRuns(0)
	if err != nil {
		return 0, errors.Join(append(errs, err)...)
	}
	free := 0
	if !gated {
		if free, err = e.freeSlots(local); err != nil {
			return 0, errors.Join(append(errs, err)...)
		}
	}
	p := poll{e: e, ctx: ctx, now: now, free: free, local: local, lease: lease, autos: map[int64]*db.Automation{}}
	for _, r := range resumes {
		if ctx.Err() != nil {
			break
		}
		if err := p.resume(r); err != nil {
			errs = append(errs, fmt.Errorf("automation run %d: %w", r.ID, err))
		}
	}
	for _, r := range queued {
		if ctx.Err() != nil {
			break
		}
		if err := p.consider(r); err != nil {
			errs = append(errs, fmt.Errorf("automation run %d: %w", r.ID, err))
		}
	}
	return p.started, errors.Join(errs...)
}

// sweepOthers is the part of the start sweep (AUTO-08) a start without the
// writer lease skipped, run again whenever the lease comes back under a new
// epoch: every run but the workbench recipes' and this executor's own live
// ones, ended as interrupted or kept for a resume (the next resume pass
// claims a kept one under epoch). A run the other host held meanwhile is
// thus ended or resumed here once; this host's own live runs are left to
// their goroutine, which leaves without a write if its wait sees the new
// epoch (leaseMovedLeave) and then has the sweep run once more.
func (e *Executor) sweepOthers(ctx context.Context, epoch uint64) error {
	e.othersUnswept.Store(false)
	n, err := e.db.MarkInterruptedAutomationRunsExcept(e.clock.Now(), false, e.liveRuns())
	if err != nil {
		e.othersUnswept.Store(true)
		return fmt.Errorf("executor: the sweep of the journalled runs for the writer lease: %w", err)
	}
	e.sweptEpoch.Store(epoch)
	e.effectsUnsettled.Store(!e.settleStrandedEffects(ctx, epoch))
	if n > 0 {
		e.logger.Printf("automations: %d run(s) left by the previous daemon or the other host ended as interrupted", n)
	}
	return nil
}

// liveRun is one run this executor has in flight.
type liveRun struct {
	// journalled: a personal recipe's run (not a workbench one), whose row
	// is replicated and written only under the writer lease.
	journalled bool
	// epoch is the lease epoch the run was claimed (or resumed) under.
	epoch uint64
	// cancel stops the run's goroutine (fenceLive: errLeaseMoved).
	cancel context.CancelCauseFunc
	// waiting: the run is in a wait (Wait), which parks while the lease
	// is away and leaves on its own on a new epoch (leaseMovedLeave), so
	// fenceLive leaves it be.
	waiting bool
	// moved: the run stopped, or its wait left, because the lease moved;
	// it writes nothing more, and its row is swept once it is no longer
	// live (untrack).
	moved bool
}

// errLeaseMoved is the cause fenceLive cancels a running journalled run
// with: the writer lease was lost or is held under another epoch.
var errLeaseMoved = errors.New("the writer lease moved")

// track adds runID to the live runs before its goroutine starts, with
// cancel, the cancel of its ctx; false (nothing added) when runID is live
// already: a second goroutine for one run is never started.
func (e *Executor) track(runID int64, a *db.Automation, epoch uint64, cancel context.CancelCauseFunc) bool {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	if _, ok := e.live[runID]; ok {
		return false
	}
	e.live[runID] = &liveRun{journalled: a.Scope != string(ScopeWorkbench), epoch: epoch, cancel: cancel}
	processLive.add(e.db, runID)
	return true
}

// untrack drops runID from the live runs; a run that stopped or left
// because the lease moved has the journalled runs swept again at the next
// poll (after it is no longer live, so the sweep sees it).
func (e *Executor) untrack(runID int64) {
	e.liveMu.Lock()
	lr := e.live[runID]
	delete(e.live, runID)
	if lr != nil {
		processLive.remove(e.db, runID)
	}
	e.liveMu.Unlock()
	if lr != nil && lr.moved {
		e.othersUnswept.Store(true)
	}
}

// markLeaseMoved records that runID left (its wait, or its finish the fence
// refused) because the lease moved.
func (e *Executor) markLeaseMoved(runID int64) {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	if lr, ok := e.live[runID]; ok {
		lr.moved = true
	}
}

// leaseMoved reports whether runID stopped or left because the lease moved.
func (e *Executor) leaseMoved(runID int64) bool {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	lr, ok := e.live[runID]
	return ok && lr.moved
}

// isLive reports whether runID is one of the live runs.
func (e *Executor) isLive(runID int64) bool {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	_, ok := e.live[runID]
	return ok
}

// enterWait marks runID in a wait; false when fenceLive stopped it
// already (the wait then leaves without a write).
func (e *Executor) enterWait(runID int64) bool {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	lr, ok := e.live[runID]
	if !ok {
		return true // not tracked: nothing fences it
	}
	if lr.moved {
		return false
	}
	lr.waiting = true
	return true
}

// leaveWait marks runID out of its wait.
func (e *Executor) leaveWait(runID int64) {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	if lr, ok := e.live[runID]; ok {
		lr.waiting = false
	}
}

// fenceLive stops every journalled live run that is running (not in a
// wait) while this host does not hold the writer lease under the epoch the
// run was claimed under (spec §6.1 fencing, Task 21): its ctx is cancelled
// with errLeaseMoved and the run ends with no write, like a daemon stop
// (runClaimed); its row stays as it is for the holder's sweep. A run in a
// wait is left to the wait (parked without the lease, leaseMovedLeave on a
// new epoch); a workbench run is never journalled and never stopped.
func (e *Executor) fenceLive(l HostLease) {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	for _, lr := range e.live {
		if !lr.journalled || lr.waiting || lr.moved || (l.Held && l.Epoch == lr.epoch) {
			continue
		}
		lr.moved = true
		lr.cancel(errLeaseMoved)
	}
}

// liveRuns is the live run ids.
func (e *Executor) liveRuns() []int64 {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	ids := make([]int64, 0, len(e.live))
	for id := range e.live {
		ids = append(ids, id)
	}
	return ids
}

// processLive is every executor's live runs in this process, by database:
// the daemon's polling executor and its slot executor share one database,
// and the settle pass (settleStrandedEffects) leaves both's runs alone — a
// slot run the owner cancelled is ended in its row while its Execute still
// runs. Another process's runs (a CLI command's built-in run) are not
// here: one the owner cancels while its effect is in flight can still be
// settled under it, as an owner's --force can (docs/features/always-on-hub-effects.md).
var processLive = liveSet{runs: map[*db.DB]map[int64]int{}}

// liveSet counts live run ids per database.
type liveSet struct {
	mu   sync.Mutex
	runs map[*db.DB]map[int64]int
}

func (s *liveSet) add(d *db.DB, runID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs[d] == nil {
		s.runs[d] = map[int64]int{}
	}
	s.runs[d][runID]++
}

func (s *liveSet) remove(d *db.DB, runID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.runs[d]
	if _, ok := m[runID]; !ok {
		return
	}
	if m[runID]--; m[runID] <= 0 {
		delete(m, runID)
	}
	if len(m) == 0 {
		delete(s.runs, d)
	}
}

// ids is d's live run ids.
func (s *liveSet) ids(d *db.DB) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int64, 0, len(s.runs[d]))
	for id := range s.runs[d] {
		ids = append(ids, id)
	}
	return ids
}

// goRun starts runClaimed in a tracked goroutine. Its untrack runs before
// the Wake (defers run last in, first out), so the poll that Wake brings
// sees the run gone and sweeps it when it stopped for the lease.
func (e *Executor) goRun(ctx context.Context, runID int64, a *db.Automation, how claimKind) {
	ctx, cancel := context.WithCancelCause(ctx)
	if !e.track(runID, a, how.epoch, cancel) {
		cancel(nil)
		e.logger.Printf("automations: run %d is in flight already; not started again", runID)
		return
	}
	e.wg.Go(func() {
		defer cancel(nil)
		defer e.Wake() // a finished run frees a slot: claim the next queued run, resume a waiting one
		defer e.untrack(runID)
		e.runClaimed(ctx, runID, a, how)
	})
}

// inlineClaim is an inline run's claimKind under the lease as it stands,
// with mark its voidMark read before the claim.
func (e *Executor) inlineClaim(owner bool, mark int64) claimKind {
	l := e.writer.lease()
	how := claimKind{inline: true, owner: owner, epoch: l.Epoch, aoh: l.AOH, voidMark: mark}
	if e.effectLease != nil {
		how.effectEpoch = e.effectLease().Epoch
	}
	return how
}

// runInline is runClaimed in the caller's goroutine, tracked as goRun.
func (e *Executor) runInline(ctx context.Context, runID int64, a *db.Automation, how claimKind) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if !e.track(runID, a, how.epoch, cancel) {
		e.logger.Printf("automations: run %d is in flight already; not started again", runID)
		return
	}
	defer e.Wake()
	defer e.untrack(runID)
	e.runClaimed(ctx, runID, a, how)
}

// localRun reports whether a host without the writer lease runs r of a:
// a workbench recipe's run the owner started (a button, a manual run, an
// Inbox reply); such a run is local and never journalled (spec §6.1, P16).
// Its scheduled and event runs wait for the lease like every other run.
func localRun(r db.AutomationRun, a *db.Automation) bool {
	if a.Scope != string(ScopeWorkbench) {
		return false
	}
	switch r.Trigger {
	case db.TriggerButton, db.TriggerManual, db.TriggerReply:
		return true
	}
	return false
}

// sweepAsks withdraws (agent) the open asks of runs that ended: no run waits
// for them any more (a daemon restart, a cancel racing ask()'s insert, a
// withdraw that failed when the wait ended).
func (e *Executor) sweepAsks() error {
	n, err := e.db.WithdrawAsksOfEndedAutomationRuns()
	if n > 0 {
		e.logger.Printf("automations: withdrew %d open ask(s) of ended runs", n)
	}
	return err
}

// claimsGated reports whether AbandonedRuns() ≥ maxAbandonedRuns (no claim;
// queued runs of non-runnable automations are still cancelled). The change
// into and out of that state is logged once each.
func (e *Executor) claimsGated() bool {
	n := e.abandoned()
	gated := n >= maxAbandonedRuns
	if e.gated.Swap(gated) == gated {
		return gated
	}
	if gated {
		e.logger.Printf("automations: %d abandoned script goroutines still running; no run is claimed until fewer than %d remain",
			n, maxAbandonedRuns)
	} else {
		e.logger.Printf("automations: abandoned script goroutines down to %d; claiming again", n)
	}
	return gated
}

// darkWakeGated reports whether the FullWake probe says dark wake (no claim,
// no resume of a kept run). The change into and out of that state is logged
// once each. Runs already running, and waits resuming in their own
// goroutine, are not touched.
func (e *Executor) darkWakeGated() bool {
	caps, full := e.fullWake()
	dark := !full
	if e.dark.Swap(dark) == dark {
		return dark
	}
	if dark {
		e.logger.Printf("automations: dark wake (Power Nap, caps 0x%02x), no run is claimed until full wake", caps)
	} else {
		e.logger.Printf("automations: full wake (caps 0x%02x); claiming again", caps)
	}
	return dark
}

// freeSlots is MaxConcurrent minus the runs in status running (waiting runs
// hold no slot) and minus the ready waits about to resume (they go first).
// Without the writer lease (local) only the workbench runs count: the
// journalled runs a previous daemon left running wait for the holder's
// sweep and must not starve the owner's local runs (the claims bound the
// same set: ClaimWorkbenchAutomationRunWithin); so do only the ready waits
// of local runs (localReadyWaits).
func (e *Executor) freeSlots(local bool) (int, error) {
	list := e.db.ListActiveAutomationRuns
	if local {
		list = e.db.ListActiveWorkbenchAutomationRuns
	}
	active, err := list()
	if err != nil {
		return 0, err
	}
	running := 0
	for _, r := range active {
		if r.Status == db.RunRunning {
			running++
		}
	}
	waits := &e.readyWaits
	if local {
		waits = &e.localReadyWaits
	}
	return e.maxConcurrent - running - int(waits.Load()), nil
}

// poll is one Step's walk over the queued runs.
type poll struct {
	e       *Executor
	ctx     context.Context
	now     time.Time
	free    int
	started int
	local   bool      // no writer lease: only localRun runs are touched
	lease   HostLease // the probe's answer for this poll
	autos   map[int64]*db.Automation
}

// consider cancels r when its automation is not runnable, else claims and
// starts it when a slot is free. A run of a slot automation (RunsAtSlot) is
// left alone, never claimed or cancelled: the slot executor runs it at its
// slot (ExecuteBuiltinInline).
func (p *poll) consider(r db.AutomationRun) error {
	a, err := p.automation(r.AutomationID)
	if err != nil {
		return err
	}
	if a.RunsAtSlot() || (p.local && !localRun(r, a)) {
		return nil
	}
	if !a.Runnable() {
		return p.e.cancelNotRunnable(r.ID, p.now)
	}
	// The daemon's poll serves no owner gesture: only the trigger decides.
	if held, err := p.e.heldForConsent(false, &r, a, p.now); err != nil || held {
		return err
	}
	if ended, err := p.e.endOnAOHHost(&r, a, p.lease, p.now); err != nil || ended {
		return err
	}
	if p.free <= 0 {
		return nil
	}
	if limited, err := p.e.limitLiveSlack(&r, a, p.now); err != nil || limited {
		return err
	}
	claim := p.e.claim
	if p.local {
		claim = p.e.claimWorkbench
	}
	mark := p.e.voidMark()
	claimed, err := claim(r.ID, a, p.now, p.e.maxConcurrent)
	if err != nil || !claimed {
		return err // not claimed: another executor won, or the automation is at its concurrency
	}
	p.free--
	p.started++
	p.e.goRun(p.ctx, r.ID, a, claimKind{epoch: p.lease.Epoch, aoh: p.lease.AOH, voidMark: mark})
	return nil
}

// automation reads automation id once per poll.
func (p *poll) automation(id int64) (*db.Automation, error) {
	if a, ok := p.autos[id]; ok {
		return a, nil
	}
	a, err := p.e.db.GetAutomation(id)
	if err != nil {
		return nil, err
	}
	p.autos[id] = a
	return a, nil
}

// notResumedMessage ends a kept run whose automation changed while it
// waited for its resume.
const notResumedMessage = "interrupted by a daemon restart: the recipe or its confirmation changed, so the run was not resumed"

// resume claims a waiting run the start kept for a resume when a running
// slot is free and starts its replay. A run whose automation is no longer
// runnable, or confirmed at another hash than the run was claimed with, is
// ended failed/interrupted instead, as a restart did before (AUTO-08). A run
// of a slot automation (RunsAtSlot) is left alone, as in consider.
func (p *poll) resume(r db.AutomationRun) error {
	a, err := p.automation(r.AutomationID)
	if err != nil {
		return err
	}
	// Without the lease a workbench run resumes whatever its trigger (it
	// was claimed already); no other run is touched. A run in flight here
	// (a wait the sweep raced) is never claimed twice. The always-on host
	// leaves a slack:live or workbench recipe's kept run for the Mac
	// (AUTO-10 amendment): it stays waiting with resume_pending.
	if a.RunsAtSlot() || (p.local && a.Scope != string(ScopeWorkbench)) || p.e.isLive(r.ID) ||
		(p.lease.AOH && (a.Scope == string(ScopeWorkbench) || AutomationSlackLive(a))) {
		return nil
	}
	if !a.Runnable() || a.ConfirmedHash != r.RecipeHash {
		err := p.e.db.FinishAutomationRun(r.ID, db.RunFinish{Status: db.RunFailed, ErrorKind: db.ErrKindInterrupted,
			Error: notResumedMessage, Now: p.now}, nil)
		if errors.Is(err, db.ErrRunNotActive) {
			return nil // ended meanwhile (a cancel)
		}
		return err
	}
	if p.free <= 0 {
		return nil
	}
	resume := p.e.db.ClaimResumeAutomationRun
	if p.local {
		resume = p.e.db.ClaimResumeWorkbenchAutomationRun
	}
	mark := p.e.voidMark()
	claimed, err := resume(r.ID, p.e.maxConcurrent)
	if err != nil || !claimed {
		return err // not claimed: no slot after all, or cancelled meanwhile
	}
	p.free--
	p.started++
	how := claimKind{resumeReason: r.WaitingReason, epoch: p.lease.Epoch, aoh: p.lease.AOH, voidMark: mark}
	if how.resumeReason == "" {
		how.resumeReason = db.WaitApp
	}
	p.e.goRun(p.ctx, r.ID, a, how)
	return nil
}

// heldForConsent ends queued run r unstarted (cancelled/cancelled,
// BackgroundAIPausedMessage) when it is a background run (a schedule,
// catch_up, event or sync trigger) of an AI recipe (AutomationUsesAI) while
// background AI is not allowed, and reports whether it did (spec §4.2,
// BGAI-01). owner = the caller serves the owner's gesture (an inline path
// whose ctx is owner-started, D3): such a run is never held, whatever its
// trigger (BGAI-02). A run claimed or ended meanwhile is left to its owner
// (held, no error).
func (e *Executor) heldForConsent(owner bool, r *db.AutomationRun, a *db.Automation, now time.Time) (bool, error) {
	if owner || !aiconsent.BackgroundTrigger(r.Trigger) || !AutomationUsesAI(a) || e.consent().Allowed() {
		return false, nil
	}
	if err := e.db.CancelQueuedBackgroundPaused(r.ID, now); err != nil && !errors.Is(err, db.ErrRunNotQueued) {
		return false, err
	}
	return true, nil
}

// gateInline is an inline claim's checks before it claims run: the consent
// hold (heldForConsent, owner = ctx serves the owner's gesture) and the
// live-Slack limit (limitLiveSlack). ended = the run was ended unstarted
// (or moved by another claimer meanwhile): the caller answers with its row.
func (e *Executor) gateInline(ctx context.Context, run *db.AutomationRun, a *db.Automation, now time.Time) (owner, ended bool, err error) {
	owner = ownerStarted(ctx)
	if ended, err := e.endOnAOHHost(run, a, e.writer.lease(), now); err != nil || ended {
		return owner, ended, err
	}
	if held, err := e.heldForConsent(owner, run, a, now); err != nil || held {
		return owner, held, err
	}
	limited, err := e.limitLiveSlack(run, a, now)
	return owner, limited, err
}

// AOHHostSkipMessage ends a queued run of a slack:live or workbench recipe
// on the always-on host (AUTO-10 amendment, Task 21): such a recipe runs on
// the primary only.
const AOHHostSkipMessage = "not run on the always-on host: this recipe runs only on your Mac"

// endOnAOHHost ends queued run r of a unstarted (cancelled, not_runnable,
// AOHHostSkipMessage) when this host is the always-on host and a is a
// slack:live or workbench recipe, and reports whether it did. A run claimed
// or ended meanwhile is left to its owner (ended, no error).
func (e *Executor) endOnAOHHost(r *db.AutomationRun, a *db.Automation, l HostLease, now time.Time) (bool, error) {
	if !l.AOH || (a.Scope != string(ScopeWorkbench) && !AutomationSlackLive(a)) {
		return false, nil
	}
	if err := e.db.LimitQueuedLiveSlackRun(r.ID, AOHHostSkipMessage, now); err != nil && !errors.Is(err, db.ErrRunNotQueued) {
		return false, err
	}
	return true, nil
}

// ownerStarted reports whether ctx serves the owner's gesture: its own
// origin mark, else the process default (aiconsent.OriginOf).
func ownerStarted(ctx context.Context) bool {
	o, _ := aiconsent.OriginOf(ctx)
	return o == aiconsent.OriginOwner
}

// cancelNotRunnable ends a queued run of a non-runnable automation. A run
// claimed or ended meanwhile (ErrRunNotQueued) is not an error: whoever
// moved it owns it now.
func (e *Executor) cancelNotRunnable(runID int64, now time.Time) error {
	if err := e.db.CancelQueuedNotRunnable(runID, now); err != nil && !errors.Is(err, db.ErrRunNotQueued) {
		return err
	}
	return nil
}

// claim moves the run to running with a snapshot of a's indexed recipe and
// budgets; the run executes that snapshot, never the file (AUTO-06). The
// daemon's claims pass maxRunning (the global running bound is part of the
// claim's UPDATE); ExecuteInline's dry-run claim passes 0 (no global bound).
func (e *Executor) claim(runID int64, a *db.Automation, now time.Time, maxRunning int) (bool, error) {
	return e.db.ClaimAutomationRunWithin(runID, a.ApprovalHash, a.RecipeText, a.BudgetTokens, a.BudgetMinutes,
		maxRunning, now)
}

// claimWorkbench is claim for an executor without the writer lease: the
// global bound counts the workbench recipes' running runs only.
func (e *Executor) claimWorkbench(runID int64, a *db.Automation, now time.Time, maxRunning int) (bool, error) {
	return e.db.ClaimWorkbenchAutomationRunWithin(runID, a.ApprovalHash, a.RecipeText, a.BudgetTokens, a.BudgetMinutes,
		maxRunning, now)
}

// ExecuteInline claims run runID and executes it in the caller's goroutine
// (the CLI's dry-run, which the daemon never picks up), then returns the
// finished row. A dry run is claimed even when its automation is not
// runnable (AUTO-06's dry-run exemption; a recipe that does not parse ends
// failed/not_runnable); any other trigger of a non-runnable automation is
// cancelled as not_runnable instead. ErrRunNotClaimed when the claim lost.
func (e *Executor) ExecuteInline(ctx context.Context, runID int64) (*db.AutomationRun, error) {
	return e.ExecuteInlinePinned(ctx, runID, "")
}

// ExecuteInlinePinned is ExecuteInline for a caller that gated the run on the
// recipe it checked at approvalHash ("" = no pin) — the CLI's dry run, whose
// D16 gate (ask #271) looked at the recipe's confirmation before queueing.
// The automation row is read once here and the claim snapshots exactly that
// row's recipe, so when its approval_hash is no longer approvalHash (a rescan
// between the caller's check and the claim) the queued run is cancelled,
// never claimed, and ErrRecipeChanged is returned.
func (e *Executor) ExecuteInlinePinned(ctx context.Context, runID int64, approvalHash string) (*db.AutomationRun, error) {
	run, err := e.db.GetAutomationRun(runID)
	if err != nil {
		return nil, err
	}
	a, err := e.db.GetAutomation(run.AutomationID)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	}
	now := e.clock.Now()
	if approvalHash != "" && a.ApprovalHash != approvalHash {
		if _, err := e.db.CancelAutomationRun(runID, now); err != nil {
			return nil, fmt.Errorf("automation run %d: %w", runID, err)
		}
		return nil, fmt.Errorf("automation run %d: %w (approval hash %s, checked %s); check it again",
			runID, ErrRecipeChanged, a.ApprovalHash, approvalHash)
	}
	if run.Trigger != db.TriggerDryRun && !a.Runnable() {
		if err := e.cancelNotRunnable(runID, now); err != nil {
			return nil, fmt.Errorf("automation run %d: %w", runID, err)
		}
		return e.db.GetAutomationRun(runID)
	}
	owner, ended, err := e.gateInline(ctx, run, a, now)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	} else if ended {
		return e.db.GetAutomationRun(runID)
	}
	mark := e.voidMark()
	claimed, err := e.claim(runID, a, now, 0)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	}
	if !claimed {
		return nil, fmt.Errorf("automation run %d: %w", runID, ErrRunNotClaimed)
	}
	e.runInline(ctx, runID, a, e.inlineClaim(owner, mark))
	return e.db.GetAutomationRun(runID)
}

// limitLiveSlack ends queued run r of a slack:live recipe unstarted
// (cancelled, not_runnable, LiveSlackLimitedError) when it comes too soon
// after the recipe's previous run (D15, liveSlackLimited; every trigger, dry
// runs included) and reports whether it did. A run claimed or ended
// meanwhile is left to its owner (limited, no error).
func (e *Executor) limitLiveSlack(r *db.AutomationRun, a *db.Automation, now time.Time) (bool, error) {
	limited, err := liveSlackLimited(e.db, a, r, now)
	if err != nil || !limited {
		return false, err
	}
	if err := e.db.LimitQueuedLiveSlackRun(r.ID, LiveSlackLimitedError, now); err != nil && !errors.Is(err, db.ErrRunNotQueued) {
		return false, err
	}
	return true, nil
}

// ExecuteBuiltinInline claims a slot automation's run runID and executes it
// in the caller's goroutine (the slot executor at its slot, the CLI's
// built-in commands), then returns the finished row. The automation must be
// a confirmed slot automation (RunsAtSlot); whether a built-in is enabled is
// the caller's gate, while a watch recipe (a Personal slot recipe) must be
// enabled too. Otherwise the run is cancelled not_runnable and
// ErrNotRunnable returned. ErrRunNotClaimed when the claim lost (another run
// of it is active, or the run is no longer queued); the run is left as is.
func (e *Executor) ExecuteBuiltinInline(ctx context.Context, runID int64) (*db.AutomationRun, error) {
	run, err := e.db.GetAutomationRun(runID)
	if err != nil {
		return nil, err
	}
	a, err := e.db.GetAutomation(run.AutomationID)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	}
	now := e.clock.Now()
	if !a.RunsAtSlot() || !a.Confirmed() || (!a.IsBuiltin() && !a.Enabled) {
		if err := e.cancelNotRunnable(runID, now); err != nil {
			return nil, fmt.Errorf("automation run %d: %w", runID, err)
		}
		return nil, fmt.Errorf("automation run %d of %q: %w", runID, a.Slug, ErrNotRunnable)
	}
	// The reaction-command dispatcher's sync runs come with an
	// owner-started ctx (D3) and pass. A slot's sync run is checked here,
	// at claim time, whatever the slot read before; once claimed, its calls
	// are admitted as run:<id> (runOrigin) and finish after a pause (D12).
	// Defensive on the live-Slack limit: a slot recipe cannot list
	// slack:live (refused at parse with trigger.sync and in built-ins), but
	// an index row that did would still be held to the hourly limit.
	owner, ended, err := e.gateInline(ctx, run, a, now)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	} else if ended {
		return e.db.GetAutomationRun(runID)
	}
	mark := e.voidMark()
	claimed, err := e.claim(runID, a, now, 0)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	}
	if !claimed {
		return nil, fmt.Errorf("automation run %d: %w", runID, ErrRunNotClaimed)
	}
	e.runInline(ctx, runID, a, e.inlineClaim(owner, mark))
	return e.db.GetAutomationRun(runID)
}
