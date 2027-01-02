package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// The step of a new hold of the writer lease, and the Inbox rules while the
// hold lasts (quiet start spec §1.3).
//
// Each time this process begins to hold the writer lease, one step runs
// before any gated work: an unlinked daemon holds the lease from its start,
// a linked one from the moment the lease says so, again after every loss. It
// clears the old Inbox if that still waits (FreshStart, once per install), and
// matches every open Inbox item against the owner's rules again, which
// repairs a stale result and covers the items the other host wrote under
// older rules.
//
// While the hold lasts, the rules may still change under this host: the
// always-on host receives them from the Mac. So each gated phase compares
// the stored rules with the ones the last re-match used (one read, no write
// lock) and matches again when they differ. That is only the re-match, never
// the whole step.
//
// Writers of inbox_items.rule_action here: this daemon, only while it holds
// the lease (asked under the step's mutex right before the step runs); the
// detectors and the save of the rules write it in their own transactions,
// and BEGIN IMMEDIATE puts all of them in a row. A failed step or re-match
// is logged, leaves the phase to run and is tried again at the next gated
// phase; a daemon that dies in between starts with a new hold and runs the
// step again.
type leaseHeld struct {
	// mu serialises the step between a sync slot (leaseAllows) and the
	// automations' lease check (AutomationsWriter), as builtinSweepMu does
	// for the built-in sweep. It is never taken with aoh.mu held.
	mu   sync.Mutex
	step func(context.Context) error
	// runCtx gives the run's context: leaseAllows takes only the phase name
	// (TestAOHGatedPhasesWrapped). nil before RunLeaseHeldStep and Run.
	runCtx func() context.Context
	// done: the step succeeded for the hold (gated, epoch). A hold is new
	// when it was seen lost in between, or when its epoch differs: a lease
	// lost and taken again between two checks.
	done  bool
	gated bool
	epoch uint64

	// rulesMu guards the fingerprint of the rules the last successful
	// re-match used; the step takes it while mu is held, never the other
	// way round.
	rulesMu    sync.Mutex
	rulesKnown bool
	rules      string

	// armed: a step is set or a re-match was done, so there is something to
	// run. Until then a gate check costs nothing here, not even a second
	// question to the lease.
	armed atomic.Bool

	// rematch and rulesNow are db.RematchOpenInboxItemsFor and
	// db.InboxRulesFingerprint; tests set them.
	rematch  func(context.Context) (changed int, fingerprint string, err error)
	rulesNow func(context.Context) (string, error)

	// The one-time clearing of the Inbox (fresh_start.go); both are guarded
	// by mu, under which the step runs. freshTried: this process has tried.
	// freshLost: the lease was found lost inside the clearing, so the hold is
	// not done and nothing gated runs before the next try, even if the lease
	// is seen held right after.
	freshTried, freshLost bool
	// freshNow is the clock of the clearing; nil: time.Now (tests set it).
	freshNow func() time.Time
}

// SetOnLeaseHeld sets the step that runs before any gated work each time
// this process begins to hold the writer lease; an unlinked daemon holds it
// from the start. A step that returns an error is logged and runs again at
// the next gated phase. Call it before RunLeaseHeldStep and Run.
func (d *Daemon) SetOnLeaseHeld(step func(context.Context) error) {
	d.held.mu.Lock()
	d.held.step = step
	d.held.mu.Unlock()
	d.held.armed.Store(step != nil)
}

// RunLeaseHeldStep runs the step now if the lease is held, and keeps ctx for
// the runs before a gated phase. cmd/sync.go calls it before wireBuiltins.
func (d *Daemon) RunLeaseHeldStep(ctx context.Context) {
	d.setLeaseHeldContext(ctx)
	d.leaseHeldStep()
}

// setLeaseHeldContext keeps the run's context for the step.
func (d *Daemon) setLeaseHeldContext(ctx context.Context) {
	d.held.mu.Lock()
	d.held.runCtx = func() context.Context { return ctx }
	d.held.mu.Unlock()
}

// RematchInbox matches every open Inbox item against the owner's rules again
// and remembers which rules it used, so the daemon sees when other rules
// arrive. It ends the step cmd/sync.go sets (FreshStart).
func (d *Daemon) RematchInbox(ctx context.Context) error {
	rematch := d.held.rematch
	if rematch == nil {
		if d.db == nil {
			return errors.New("inbox rules: the daemon has no database")
		}
		rematch = d.db.RematchOpenInboxItemsFor
	}
	changed, fingerprint, err := rematch(ctx)
	if err != nil {
		return err
	}
	d.held.rulesMu.Lock()
	d.held.rulesKnown, d.held.rules = true, fingerprint
	d.held.rulesMu.Unlock()
	d.held.armed.Store(true)
	if changed > 0 {
		d.logger.Printf("inbox rules: matched the open items again, %d changed", changed)
	}
	return nil
}

// holdNow is the hold as the gate sees it now: unlinked, one hold for good
// (epoch 0); linked, the lease asked afresh with its epoch.
func (d *Daemon) holdNow() (gated bool, epoch uint64, held bool) {
	gated, held = d.writerAllowed()
	if !gated || !held {
		return gated, 0, held
	}
	h := d.aoh.lease.Load()
	if h == nil {
		return true, 0, false
	}
	epoch, held = h.HeldNow()
	return true, epoch, held
}

// leaseHeldStep runs before gated work whenever a caller saw the lease held
// (leaseAllows, AutomationsWriter, RunLeaseHeldStep): the step when the hold
// is new, else the re-match when the rules changed. It asks the lease again
// under its mutex and does nothing while it is not held. ran says that the
// caller's answer may be old: the step or a re-match was started, which may
// have taken a while, the call waited for the step of another goroutine, or
// the lease was found lost. The caller then asks the
// lease again. owed says that the step is still to run, because the lease was
// found lost before it or inside the clearing of the Inbox: the caller
// answers "not held", whatever the lease says now, and the next check runs it.
func (d *Daemon) leaseHeldStep() (ran, owed bool) {
	if !d.held.armed.Load() {
		return false, false
	}
	waited := !d.held.mu.TryLock()
	if waited {
		d.held.mu.Lock() // another goroutine runs the step: the caller's answer grows old here
	}
	defer d.held.mu.Unlock()
	gated, epoch, held := d.holdNow()
	if !held {
		// Lost since the caller asked: it asks again and skips its work.
		d.held.done = false
		return true, true
	}
	ctx := context.Background()
	if d.held.runCtx != nil {
		ctx = d.held.runCtx()
	}
	if d.held.done && gated == d.held.gated && epoch == d.held.epoch {
		return d.followInboxRules(ctx) || waited, false
	}
	if d.held.step != nil {
		if err := d.held.step(ctx); err != nil {
			d.held.done = false
			d.logger.Printf("writer lease: the step of a new hold failed, it runs again at the next gated phase: %v", err)
			return true, d.held.freshLost
		}
	}
	// A hold lost while its step ran is not the one the step was for: when
	// the lease is back, that is a new hold.
	g, e, still := d.holdNow()
	d.held.done, d.held.gated, d.held.epoch = still && g == gated && e == epoch && !d.held.freshLost, gated, epoch
	return true, d.held.freshLost
}

// leaseNotHeld notes that the lease was seen not held: the next hold is a
// new one.
func (d *Daemon) leaseNotHeld() {
	if !d.held.armed.Load() {
		return
	}
	d.held.mu.Lock()
	d.held.done = false
	d.held.mu.Unlock()
}

// followInboxRules matches again when the stored rules are not the ones the
// last successful re-match used, and says whether it started a re-match.
// Before any re-match of this process it does nothing: the step of the hold
// does the first one.
func (d *Daemon) followInboxRules(ctx context.Context) (ran bool) {
	d.held.rulesMu.Lock()
	known, last := d.held.rulesKnown, d.held.rules
	d.held.rulesMu.Unlock()
	if !known {
		return false
	}
	rulesNow := d.held.rulesNow
	if rulesNow == nil {
		if d.db == nil {
			return false
		}
		rulesNow = d.db.InboxRulesFingerprint
	}
	now, err := rulesNow(ctx)
	if err != nil {
		d.logger.Printf("inbox rules: reading the rules failed, tried again at the next gated phase: %v", err)
		return false
	}
	if now == last {
		return false
	}
	if err := d.RematchInbox(ctx); err != nil {
		d.logger.Printf("inbox rules: matching the open items again failed, tried again at the next gated phase: %v", err)
	}
	return true
}
