package daemon

import (
	"context"
	"errors"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/jira"
	"watchtower/internal/policy"
	"watchtower/internal/purge"
)

// purgeCycleBudget caps the time one cycle spends deleting purged accounts'
// rows; an unfinished purge resumes on the next cycle.
const purgeCycleBudget = 5 * time.Minute

// purgeKey names one account of one purge source.
type purgeKey struct {
	source string
	id     int64
}

// phaseAccountPurge is the first phase of a cycle (board #601, PURGE-01/02):
// a cheap scheduling pass over the account rows and the ledger, then the due
// purges within purgeCycleBudget. Off means off — nothing is scheduled and
// every scheduled row is cancelled — except that a running purge always
// finishes. Errors are logged and never abort the cycle. This pass schedules
// no lease rows: phaseAccountPurgeLeases does, after the cycle's syncs had
// their chance to prove access (a Mac back from a long absence would
// otherwise get a false notice). It then refreshes purgeHold, which the sync
// phases read to skip accounts being or already purged: a syncer wired at
// daemon start must not re-fill a purged account.
//
// A row given no notice (purge.NoNotice: a PurgeGraceHours of 0) is never
// run here, before this cycle's syncs: phaseAccountPurgeLeases runs it once
// a cycle's syncs that started after it was scheduled are done.
//
// On a host with a workspace link but without the writer lease a due lease
// row of a live account is held (leaseGate) unless the holder's access
// stamps landed after this phase began, the cycle's start (P12, PURGE-01
// amendment), and its source has no stamped account unmapped here: a Mac
// back after weeks away never purges before the holder's stamps did. The
// gate is asked (a runner tick) only when such a row is due; revoke and
// removal rows run as before.
func (d *Daemon) phaseAccountPurge(ctx context.Context) {
	d.aoh.mu.Lock()
	d.aoh.cycleRefreshErr = nil // this cycle's first phase: no refresh tried yet
	d.aoh.mu.Unlock()
	if d.db == nil || ctx.Err() != nil {
		return
	}
	cycleStart := time.Now()
	rules := d.purgeRules()
	due := d.duePurges(rules)
	if g := d.newLeaseGate(); g != nil && slices.ContainsFunc(due, g.waitsRow) {
		d.askLeaseGate(ctx, g, cycleStart, gateDueLeases)
		if g.open {
			// The refresh may have moved the clocks the plan read: plan
			// again, so a row a fresh stamp cancels is cancelled, not tried.
			due = d.duePurges(rules)
		}
		due = slices.DeleteFunc(due, g.waitsRow)
	}
	d.runPurges(ctx, rules, due)
	d.refreshPurgeHold()
}

// duePurges runs this phase's scheduling pass (no lease rows scheduled)
// and returns its due rows given their notice.
func (d *Daemon) duePurges(rules func(db.PurgeAccount) purge.Rule) []db.AccountPurge {
	var due []db.AccountPurge
	for _, p := range d.applyPurgeSchedule(rules, noLeases).Due {
		if !purge.NoNotice(p) {
			due = append(due, p)
		}
	}
	return due
}

// runPurges runs due rows within purgeCycleBudget and logs each outcome.
func (d *Daemon) runPurges(ctx context.Context, rules func(db.PurgeAccount) purge.Rule, rows []db.AccountPurge) {
	deadline := time.Now().Add(purgeCycleBudget)
	for _, p := range rows {
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			break
		}
		done, err := purge.Run(ctx, d.db, d.config.WorkspaceDir(), p, rules, remaining)
		switch {
		case errors.Is(err, purge.ErrNoLongerDue):
			d.logger.Printf("account purge: %s account %d not started: no longer due", p.Source, p.AccountID)
		case err != nil:
			d.logger.Printf("account purge: %s account %d: %v", p.Source, p.AccountID, err)
		case done:
			d.logger.Printf("account purge: %s account %d purged", p.Source, p.AccountID)
		default:
			d.logger.Printf("account purge: %s account %d paused, resumes next cycle", p.Source, p.AccountID)
		}
	}
}

// phaseAccountPurgeLeases is the scheduling pass after the cycle's sync
// phases: the same decision as phaseAccountPurge's, lease rows included. Of
// its due rows it runs only those given no notice (purge.NoNotice) that were
// scheduled before this cycle's syncs started at syncStart
// (purge.SyncedSince): a sync had its chance to prove access, and that
// proof cancels the row in this very pass. Other due rows run next cycle.
//
// On a host with a workspace link but without the writer lease the lease
// rows of live accounts — scheduled and run alike — wait (leaseGate) until
// the holder's access stamps landed after syncStart and for the sources
// with a stamped account unmapped here (aoh_gate.go; P12, PURGE-01
// amendment): this host's own syncs did not run, so its clocks are only as
// fresh as those stamps. Everything else in the pass — revoke rows given
// no notice, removed accounts' lease rows, the cancels — goes as on main.
// The gate is asked (a runner tick) only when such a lease row would be
// scheduled or run: never with the purge off or nothing lease-related.
func (d *Daemon) phaseAccountPurgeLeases(ctx context.Context, syncStart time.Time) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	rules := d.purgeRules()
	g := d.newLeaseGate()
	actions := d.applyPurgeSchedule(rules, g.allows)
	due := syncedDue(actions.Due, syncStart)
	if g != nil && (len(actions.Withheld) > 0 || slices.ContainsFunc(due, g.waitsRow)) {
		d.askLeaseGate(ctx, g, syncStart, gateLeasePass)
		if g.open {
			// The refresh may have moved the clocks: plan again.
			due = syncedDue(d.applyPurgeSchedule(rules, g.allows).Due, syncStart)
		}
		due = slices.DeleteFunc(due, g.waitsRow)
	}
	if len(due) > 0 {
		d.runPurges(ctx, rules, due)
		d.refreshPurgeHold()
	}
}

// syncedDue is the due rows the lease pass runs: those given no notice
// (purge.NoNotice) scheduled before this cycle's syncs started
// (purge.SyncedSince).
func syncedDue(rows []db.AccountPurge, syncStart time.Time) []db.AccountPurge {
	var due []db.AccountPurge
	for _, p := range rows {
		if purge.NoNotice(p) && purge.SyncedSince(p, syncStart) {
			due = append(due, p)
		}
	}
	return due
}

// purgeRules is the per-account purge rule of this pass (#1769, A21): the
// switch from purge.Enabled, the hold from the live policy
// (POLICY-03): a forbidden source, or an account the policy stops
// (SetAccountSyncAllowed), is not synced, so its leases are held.
func (d *Daemon) purgeRules() func(db.PurgeAccount) purge.Rule {
	on, _ := purge.Enabled(d.config)
	return purge.AccountRules(on, func(a db.PurgeAccount) bool {
		return AccountSyncAllowed(a) && d.accountAllowedQuiet(a.Source, a.ID)
	})
}

// AccountSyncAllowed reports whether the organization's policy lets the
// account sync: its source is allowed (AllowedSources, #608) and, for an
// Atlassian API-token account, so are API tokens (AllowAtlassianAPIToken,
// #1887 D24). A stopped account keeps its data: its leases are held.
func AccountSyncAllowed(a db.PurgeAccount) bool {
	p := policy.Current()
	if !p.SourceAllowed(a.Source) {
		return false
	}
	return a.AuthKind != jira.AuthKindAPIToken || p.AtlassianAPITokenAllowed()
}

// noLeases schedules no lease row (phaseAccountPurge, before the syncs).
func noLeases(purge.ScheduleItem) bool { return false }

// applyPurgeSchedule runs one scheduling pass, the lease rows allow lets
// through (purge.ApplyIf), and logs what it wrote.
func (d *Daemon) applyPurgeSchedule(rules func(db.PurgeAccount) purge.Rule, allow func(purge.ScheduleItem) bool) purge.Actions {
	actions, err := purge.ApplyIf(d.db, rules, allow, time.Now())
	if err != nil {
		d.logger.Printf("account purge: scheduling: %v", err)
	}
	for _, s := range actions.Schedule {
		d.logger.Printf("account purge: %s account %d scheduled (%s), due %s",
			s.Source, s.AccountID, s.Reason, s.DueAt.UTC().Format(time.RFC3339))
	}
	for _, id := range actions.Cancel {
		d.logger.Printf("account purge: purge %d cancelled", id)
	}
	return actions
}

// refreshPurgeHold rebuilds the set of accounts the sync phases skip: status
// purged, a purge running, or — with the purge on — a revoked or removed
// account whose purge failed its verify count with rows left
// (purge.VerifyHeld, until a Re-login or an add-back confirms access); a
// purge failed by its chunks, or a live account's, releases its account. A failed
// read keeps the previous set.
func (d *Daemon) refreshPurgeHold() {
	if d.db == nil {
		return
	}
	accounts, ledger, err := d.db.PurgeSnapshot(context.Background())
	if err != nil {
		d.logger.Printf("account purge: reading accounts and ledger: %v", err)
		return
	}
	on, _ := purge.Enabled(d.config)
	held := purge.Holds(accounts, ledger, on)
	hold := map[purgeKey]bool{}
	for _, a := range accounts {
		if held(a.Source, a.ID) {
			hold[purgeKey{a.Source, a.ID}] = true
		}
	}
	for _, p := range ledger {
		if held(p.Source, p.AccountID) {
			hold[purgeKey{p.Source, p.AccountID}] = true
		}
	}
	d.purgeHold = hold
}

// purgeHeld reports whether a sync phase must skip the account.
func (d *Daemon) purgeHeld(source string, id int64) bool {
	return d.purgeHold[purgeKey{source, id}]
}
