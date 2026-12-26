package cmd

import (
	"context"
	"log"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/powerstate"
)

// wireAutomations attaches the automations scheduler and executor to the
// daemon (spec 2026-10-14 §7; always on since board #671 — a recipe runs only
// after the owner confirms and enables it); the daemon runs them beside the
// sync loop and wakes them on SIGUSR2. With them comes the event bus (§8) the
// sync phases publish into; a run its per-cycle flush queues wakes the
// executor. runSyncDaemon skips it only when the one-time upgrade step failed
// (pauseAutomationsTurnedOff).
func wireAutomations(d *daemon.Daemon, cfg *config.Config, database *db.DB, gen digest.Generator, logger *log.Logger) {
	sched, exec := newDaemonAutomations(cfg, database, gen, logger, d.AutomationsLease(), d.AutomationsLeaseNow(), d.AutomationsShipThrough())
	d.SetAutomations(sched, exec)
	d.SetAutomationEvents(automations.NewBus(database, automations.RealClock{}, exec.Wake, logger))
}

// newDaemonAutomations builds the daemon's scheduler and executor: the
// indexer over the personal folder <WorkspaceDir>/automations (D8, inside the
// workspace data dir — never a TCC-protected folder) and, each tick, every
// workbench folder that is not privacy-protected (the scheduler never
// touches a protected one), the executor on
// automationBackends with the daemon's generator, both logging to the
// daemon logger. A run the scheduler queues wakes the executor. Both hold
// their work while the Mac is in a Power Nap dark wake (powerstate.Probe,
// #880), and on an always-on hub link while this host does not hold the
// writer lease (lease; nil without a link), and on the always-on host they
// leave the primary-only recipes alone (automations.HostLease, Task 21). A
// journalled run's end asks leaseNow, the gate's in-memory answer, under
// the end's write lock (ExecutorOptions.LeaseNow; nil without a link); an
// External effect of a journalled run waits for its begun record to ship
// (ship, the host runner's barrier: ExecutorOptions.ShipThrough, Task 20).
func newDaemonAutomations(cfg *config.Config, database *db.DB, gen digest.Generator, logger *log.Logger, lease, leaseNow func() automations.HostLease, ship func(context.Context, []db.JournalRow, int64) error) (*automations.Scheduler, *automations.Executor) {
	clock := automations.RealClock{}
	exec := automations.NewExecutor(database, routingBackends(cfg, database, gen), automations.ExecutorOptions{Logger: logger, FullWake: powerstate.Probe, Lease: lease, LeaseNow: leaseNow, ShipThrough: ship})
	ix := automations.NewIndexer(database, cfg.WorkspaceDir(), clock)
	sched := automations.NewScheduler(database, ix, clock, exec.Wake)
	sched.SetLogger(logger)
	sched.SetFullWakeProbe(powerstate.Probe)
	sched.SetLeaseProbe(lease)
	return sched, exec
}
