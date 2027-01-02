package daemon

// The host runner's phase brackets (AOH Task 16, internal/aoh/host): a
// writer lease that also implements PhaseHooks hears which gated phase of
// the cycle runs, so a hand-back never starts with one open and a ship
// follows each one. A plain LeaseSource (a *lease.Lease, a test's fake)
// keeps the Task 12 contract: HeldNow only.
//
// Writers of the open-phase state: the runner alone keeps it (one flag);
// the daemon opens it from the cycle goroutine only (runSync, and
// startupCalendarSync before the first cycle on the same goroutine), so
// two cycle phases never race to open or close it. The phases run off the
// cycle (approval-hook on a DB hook, automation-events inside a cycle,
// built-in-sweep from the executor's probe, and the step of a new hold with
// the Inbox re-match, lease_held.go) ask HeldNow and open nothing:
// their writes are short; one in flight when the lease goes is fenced off
// by the runner (its epoch no longer holds) and re-derived by the next
// holder from the journal.
//
// Failure paths: every return of runSync (a cycle cancelled mid-way by a
// sleep or a restart included) goes through its deferred aohCycleEnd,
// which closes the open phase, so the runner is never left waiting on a
// phase nobody runs; a daemon that dies mid-phase takes the runner with it
// (same process), and the restarted runner starts with no phase open. A PhaseStart refused (the lease lost, a
// hand-back begun since HeldNow) skips the phase as a not-held answer
// does. Cycle events queued before a lease loss and not yet flushed are
// dropped with the cycle (flushAutomationEvents asks the lease): an
// automation that would have fired on them does not; the next holder's own
// cycle sees the data, not the event (noted for Task 16, not fixed).

// PhaseHooks is the host runner's side of the cycle (*host.Host).
type PhaseHooks interface {
	// PhaseStart opens gated phase name and says whether it may run.
	PhaseStart(name string) bool
	// PhaseEnd closes the open phase, if any.
	PhaseEnd()
	// CycleEnd marks the end of the daemon's cycle.
	CycleEnd()
}

// resumer is a lease that wants to hear the host woke from sleep.
type resumer interface{ Resume() }

// towerCalls is the runner's settle window for the tower's non-idempotent
// hub calls and guarded ones with a press id (host.Host.CallStart/CallEnd).
type towerCalls interface {
	CallStart() bool
	CallEnd()
}

// TowerCall is the tower's settle window (tower.Options.Call): nil when the
// daemon was given no hub dir, else a func that returns the window's
// close. Unlinked, or a lease with no windows, it returns a no-op close
// (no hand-back to wait). Linked, it opens a window on the runner, and
// returns nil while the gate is closed, no runner is set or it does not
// hold: the tower then refuses not_holder and begins nothing.
func (d *Daemon) TowerCall() func() (end func()) {
	if d.aoh.hubDir == "" {
		return nil
	}
	return func() func() {
		gated, held := d.writerAllowed()
		switch {
		case !gated:
			return func() {}
		case !held:
			return nil
		}
		h := d.aoh.lease.Load()
		if h == nil {
			return nil
		}
		c, ok := h.LeaseSource.(towerCalls)
		if !ok {
			return func() {}
		}
		if !c.CallStart() {
			return nil
		}
		return c.CallEnd
	}
}

// cyclePhases are the gated phases of the cycle: each closes the phase
// opened before it, then opens its own. Every name in gatedPhaseCalls is
// here (TestAOHCyclePhasesMatchGatedCalls).
var cyclePhases = map[string]bool{
	"slack": true, "reaction-commands": true, "calendar": true, "caldav": true,
	"gmail": true, "imap": true, "jira": true, "linear": true, "atlassian-pdr": true,
	"digests": true, "unsnooze": true, "approval-sweep": true, "watch-slot": true,
	"tracks": true, "people": true, "auto-mark-read": true, "inbox": true,
	"waiting-for-me": true, "stream-digests": true, "ideas": true, "next-step": true,
	"morning-brief": true, "history-backfill": true,
}

// joinPhases open inside a phase still running, so they close nothing:
// caldav inside the calendar phase's closure, people alongside tracks (both
// on phasesWg, waited for before the next phase). The runner keeps one
// flag, so the pair stays open until the next phase's start.
var joinPhases = map[string]bool{"caldav": true, "people": true}

// phaseHooks is the lease as PhaseHooks, or nil.
func (d *Daemon) phaseHooks() PhaseHooks {
	h := d.aoh.lease.Load()
	if h == nil {
		return nil
	}
	p, _ := h.LeaseSource.(PhaseHooks)
	return p
}

// aohPhaseEnd closes the open gated phase, if the lease brackets phases.
// runSync calls it before a long ungated stretch (the Confluence sync, the
// coach and spec-review tail) so a hand-back does not wait on it.
func (d *Daemon) aohPhaseEnd() {
	if p := d.phaseHooks(); p != nil {
		p.PhaseEnd()
	}
}

// aohCycleEnd closes the open phase and ends the cycle (deferred by runSync
// and startupCalendarSync).
func (d *Daemon) aohCycleEnd() {
	if p := d.phaseHooks(); p != nil {
		p.PhaseEnd()
		p.CycleEnd()
	}
}

// aohResume tells the lease the host woke from sleep (cycle.go's wake).
func (d *Daemon) aohResume() {
	h := d.aoh.lease.Load()
	if h == nil {
		return
	}
	if r, ok := h.LeaseSource.(resumer); ok {
		r.Resume()
	}
}

// bracketPhase is leaseAllows's runner side for gated phase name, held as
// the gate saw it: a cycle phase closes the one before it (but a join
// phase), then, held, opens its own; the runner may still refuse.
func (d *Daemon) bracketPhase(name string, held bool) bool {
	p := d.phaseHooks()
	if p == nil || !cyclePhases[name] {
		return held
	}
	if !joinPhases[name] {
		p.PhaseEnd()
	}
	if !held {
		return false
	}
	return p.PhaseStart(name)
}

// SetLinkedHook sets fn, called (off the gate's lock, never blocking the
// gate for long) at each gate check that finds a finished link and no
// writer lease set: the lease runner starts lazily from it, for a link
// that appears while the daemon runs. Call it before Run.
func (d *Daemon) SetLinkedHook(fn func()) { d.aoh.onLinked = fn }
