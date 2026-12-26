package automations

import "sync/atomic"

// The always-on hub's writer lease (AOH spec §6.1): on a host with a
// workspace link only the holder of the lease queues scheduled runs and
// claims runs; the other host of the link holds both until it holds the
// lease. The probe is asked afresh before each scheduler tick and each
// executor poll. A run already running when the lease is lost finishes.

// HostLease is one answer of the lease probe.
type HostLease struct {
	// Held: this host may write automation rows (it holds the writer
	// lease, or it has no workspace link at all).
	Held bool
	// Epoch is the lease epoch while Held on a linked host (0 = no link,
	// or a probe that does not know it). A waiting run resumes only under
	// the epoch it was claimed under (AUTO-08 amendment, AOH spec §3).
	Epoch uint64
	// AOH: this host is the always-on host of its link (not the primary).
	// It runs no slack:live recipe and no workbench recipe (AUTO-10
	// amendment), never rescans the owner's recipe files (AUTO-06), and an
	// mcp() call to a connection it is not signed in to ends the run as
	// connection_unavailable.
	AOH bool
}

// writerGate is a lease probe with its once-per-change log state.
type writerGate struct {
	probe   func() HostLease // nil = always the writer (no workspace link)
	holding atomic.Bool      // the last answer was "not the writer"
}

// boolProbe adapts a plain writer probe (no epoch, never the AOH host).
func boolProbe(p func() bool) func() HostLease {
	if p == nil {
		return nil
	}
	return func() HostLease { return HostLease{Held: p()} }
}

// lease asks the probe without logging.
func (g *writerGate) lease() HostLease {
	if g.probe == nil {
		return HostLease{Held: true}
	}
	return g.probe()
}

// allowsLease asks the probe and reports a change of Held once through logf.
func (g *writerGate) allowsLease(logf func(format string, args ...any), what string) HostLease {
	l := g.lease()
	if g.probe == nil {
		return l
	}
	if g.holding.Swap(!l.Held) != !l.Held {
		if l.Held {
			logf("automations: writes allowed again (the writer lease is held, or the link is gone); the %s runs again", what)
		} else {
			logf("automations: this host does not hold the writer lease; the %s waits until it does", what)
		}
	}
	return l
}

// SetWriterProbe sets the writer-lease probe Run asks before each tick; a
// tick while it says no only rescans the workbench recipe folders (no
// personal rescan, no run queued, last_scheduled_for kept) and moves the
// workbench recipes' due times without a run. nil (the default) = always
// the writer. Call it before Run. SetLeaseProbe replaces it.
func (s *Scheduler) SetWriterProbe(probe func() bool) { s.writer.probe = boolProbe(probe) }

// SetLeaseProbe is SetWriterProbe with the lease's epoch and the host's
// role (HostLease). Call it before Run.
func (s *Scheduler) SetLeaseProbe(probe func() HostLease) { s.writer.probe = probe }
