package automations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// clockBackwardsReprime is how far an automation's last_scheduled_for may lie
// ahead of now before the scheduler restarts that schedule from now. Any
// smaller step back (an NTP correction, a clock set back a few hours) just
// waits: nothing fires until the clock passes last_scheduled_for again, so no
// due time fires twice. A schedule point more than a day ahead was set under
// a bogus future clock, and waiting for the clock to catch up would stall it.
const clockBackwardsReprime = 24 * time.Hour

// Scheduler turns cron schedules into queued runs (spec §7.2). It only
// inserts rows (AUTO-09); the executor runs them. Each tick it rescans the
// personal folder and every unprotected workbench's recipe folder when they
// changed (rescanWorkbenches), then for every runnable schedule
// automation looks at the due times in (last_scheduled_for, now]: the latest
// one within ScheduleGrace of now is on time and queues a `schedule` run
// (older missed ones are folded into it); otherwise `missed: run_once` queues
// one `catch_up` run for the latest missed time and `missed: skip` queues
// none (AUTO-10). While background AI is paused, a due time of an AI recipe
// (AutomationUsesAI) queues nothing and only advances last_scheduled_for, as
// `missed: skip` does, so allowing again never catches up on the paused
// window (AUTO-10, spec §4.2). last_scheduled_for advances to that latest due time in the
// same transaction as the insert, so a crash or restart never repeats it.
type Scheduler struct {
	db     *db.DB
	ix     *Indexer
	clock  Clock
	wake   func()
	wakeCh chan struct{}
	logger *log.Logger
	// zone resolves the local time zone at each tick (systemZone), so a time
	// zone change takes effect without a restart; tests replace it.
	zone func() *time.Location
	// protected is the privacy-protected folder rule (fsutil.PrivacyProtected);
	// tests replace it.
	protected func(string) bool
	// beforeWrite, when set (tests), runs between reading a row and writing
	// its schedule.
	beforeWrite func(db.Automation)
	// fullWake reports the system capability bits and whether the Mac is
	// fully awake (SetFullWakeProbe); false in a Power Nap dark wake holds
	// Run's ticks. Always awake until set.
	fullWake func() (caps uint32, full bool)
	// holding is set while Run holds the schedule for a dark wake, so the
	// hold is logged once when it starts and once when it ends; heldSince is
	// the clock's time at its start. Only Run's goroutine touches them.
	holding   bool
	heldSince time.Time
	// consent reads the background-AI state once per Tick (SetConsent);
	// nil reads aiconsent.Current.
	consent aiconsent.Reader
	// writer is the writer-lease gate (SetWriterProbe, writer.go).
	writer writerGate
}

// NewScheduler returns a scheduler over d. ix rescans the personal and
// workbench folders; a nil ix skips rescans. wake, when not nil, is called
// after a tick that inserted a run (the executor's wake).
func NewScheduler(d *db.DB, ix *Indexer, clock Clock, wake func()) *Scheduler {
	return &Scheduler{
		db: d, ix: ix, clock: clock, wake: wake, wakeCh: make(chan struct{}, 1),
		logger: log.Default(), zone: systemZone, protected: fsutil.PrivacyProtected,
		fullWake: alwaysFullWake,
	}
}

// alwaysFullWake is the default full-wake probe: every tick runs.
func alwaysFullWake() (caps uint32, full bool) { return 0, true }

// SetFullWakeProbe sets the probe Run asks before each tick whether the Mac
// is fully awake (board #877). In a Power Nap dark wake (probe false) Run
// skips the tick entirely — no folder rescan, no run queued and
// last_scheduled_for left as it is — so at full wake the usual rules decide
// (AUTO-10: on time within ScheduleGrace → `schedule`, else `missed`).
// caps are the raw system capability bits the hold's log lines carry
// (powerstate.Probe). Tick, the test seam, never asks it. nil restores the
// default (always awake), as Daemon.SetFullWakeProbe does. Call it before
// Run.
func (s *Scheduler) SetFullWakeProbe(probe func() (caps uint32, full bool)) {
	if probe == nil {
		probe = alwaysFullWake
	}
	s.fullWake = probe
}

// SetConsent sets the background-AI consent reader; nil (the default) reads
// aiconsent.Current, which fails closed. Call it before Run.
func (s *Scheduler) SetConsent(r aiconsent.Reader) { s.consent = r }

// SetLogger sets where Run reports tick errors (the daemon's logger);
// log.Default() until called. Call it before Run.
func (s *Scheduler) SetLogger(l *log.Logger) {
	if l != nil {
		s.logger = l
	}
}

// Wake asks Run for a tick now (e.g. after a recipe was saved); it never
// blocks, and wakes that arrive before the tick are coalesced.
func (s *Scheduler) Wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

// Run ticks at once, then at every minute boundary and on Wake, until ctx is
// done; it then returns nil. A tick's error is logged and the loop goes on.
// A tick in a dark wake (SetFullWakeProbe) is skipped; the next one asks
// again. A tick without the writer lease (SetWriterProbe) only indexes the
// workbench recipe folders.
func (s *Scheduler) Run(ctx context.Context) error {
	for {
		if s.awake() {
			lease := s.writer.allowsLease(s.logger.Printf, "schedule")
			if err := s.tick(ctx, s.clock.Now(), lease); err != nil && ctx.Err() == nil {
				s.logger.Printf("automations: scheduler tick: %v", err)
			}
		}
		now := s.clock.Now()
		select {
		case <-ctx.Done():
			return nil
		case <-s.clock.After(now.Truncate(time.Minute).Add(time.Minute).Sub(now)):
		case <-s.wakeCh:
		}
	}
}

// awake asks the full-wake probe and logs the change into a dark wake and
// back out of it once each.
func (s *Scheduler) awake() bool {
	caps, full := s.fullWake()
	if full {
		if s.holding {
			s.holding = false
			s.logger.Printf("automations: full wake (caps 0x%02x), schedule resumed after ~%s",
				caps, s.clock.Now().Round(0).Sub(s.heldSince).Round(time.Second))
		}
		return true
	}
	if !s.holding {
		s.holding = true
		// Round(0) drops the monotonic reading, which stops while the Mac
		// sleeps: the hold's length is wall-clock time.
		s.heldSince = s.clock.Now().Round(0)
		s.logger.Printf("automations: dark wake (Power Nap, caps 0x%02x), holding the schedule until full wake", caps)
	}
	return false
}

// Tick is one scheduler pass at now (the test seam). One automation's
// failure does not stop the others; every failure is returned, joined.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) error {
	return s.tick(ctx, now, HostLease{Held: true})
}

// TickAs is Tick under lease l (the test seam of the always-on hub's
// writer lease).
func (s *Scheduler) TickAs(ctx context.Context, now time.Time, l HostLease) error {
	return s.tick(ctx, now, l)
}

// tick is Tick under lease l. Without the lease (a host linked to an
// always-on hub whose peer holds it, AOH spec §6.1) it keeps to the
// workbench recipes, whose rows are this host's own: their folders are
// rescanned and their due times pass with no run (AUTO-10 amendment, Task
// 21: a workbench recipe runs only on the primary holding the lease, and a
// time passed while the lease was away is never caught up); the personal
// folder's rows and every scheduled run are journalled, so they are left to
// the holder, last_scheduled_for kept. The always-on host holding the lease
// schedules the personal recipes but lets a slack:live recipe's (and any
// workbench recipe's) due time pass the same way, and never rescans the
// personal folder: its rows come from the journal and its files from the
// config record, and it never confirms a recipe (AUTO-06).
func (s *Scheduler) tick(ctx context.Context, now time.Time, l HostLease) error {
	var errs []error
	if s.ix != nil {
		if l.Held && !l.AOH && s.ix.Changed(PersonalDir(s.ix.workspaceDir)) {
			if _, err := s.ix.RescanPersonal(ctx); err != nil {
				errs = append(errs, err)
			}
		}
		errs = append(errs, s.rescanWorkbenches(ctx)...)
	}
	list, err := s.db.ListAutomations(db.AutomationFilter{TriggerKind: string(TriggerSchedule), RunnableOnly: true})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("scheduler tick: %w", err))...)
	}
	loc := s.zone()
	read := s.consent
	if read == nil {
		read = aiconsent.Current
	}
	paused := !read().Allowed()
	inserted := false
	for _, a := range list {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		pass, mine := leaseRule(&a, l)
		if !mine {
			continue
		}
		ins, err := s.scheduleOne(a, loc, now, paused, pass)
		if err != nil {
			errs = append(errs, fmt.Errorf("scheduling automation %d (%s): %w", a.ID, a.Slug, err))
		}
		inserted = inserted || ins
	}
	if inserted && s.wake != nil {
		s.wake()
	}
	return errors.Join(errs...)
}

// leaseRule says whether this host under l schedules a (mine) and whether
// its due times pass with no run (pass). Without the lease only the
// workbench recipes are this host's (their rows are not journalled), and
// they pass; with it every recipe is, and on the always-on host the
// workbench and slack:live ones pass.
func leaseRule(a *db.Automation, l HostLease) (pass, mine bool) {
	workbench := a.Scope == string(ScopeWorkbench)
	switch {
	case !l.Held:
		return true, workbench
	case l.AOH:
		return workbench || AutomationSlackLive(a), true
	default:
		return false, true
	}
}

// rescanWorkbenches first retires, from the database alone, the recipes of
// every folder that left its workbench (retireLeftFolders), then rescans the
// recipe folder of every live folder of every workbench (multi-folder
// workbench, spec §6.11) that is not privacy-protected, when it changed. A
// protected folder is skipped before any filesystem call — the daemon never
// stats, lists or reads it (a background read there raises a macOS privacy
// prompt attributed to Watchtower, a dead network mount can block it); its
// rows stay as the Desktop indexed them. A folder that is gone, or whose
// path, .watchtower or automations folder is a symlink, is skipped the same
// way: a link is never followed, since it could lead into a protected folder
// (the Desktop's rescan indexes such a folder).
func (s *Scheduler) rescanWorkbenches(ctx context.Context) []error {
	wbs, err := s.db.ListWorkbenches()
	if err != nil {
		return []error{fmt.Errorf("scheduler tick: %w", err)}
	}
	var errs []error
	for _, wb := range wbs {
		if ctx.Err() != nil {
			break // the schedule loop reports ctx's end
		}
		paths, err := s.retireLeftFolders(ctx, wb)
		if err != nil {
			errs = append(errs, fmt.Errorf("workbench %d: %w", wb.ID, err))
			continue
		}
		for _, folder := range paths {
			if s.protected(folder) || !s.ix.workbenchPathPlain(folder) {
				continue
			}
			dir := WorkbenchDir(folder)
			if !s.ix.Changed(dir) {
				continue
			}
			if _, err := s.ix.RescanFolder(ctx, Scope{Kind: ScopeWorkbench, WorkbenchID: wb.ID}, dir); err != nil {
				errs = append(errs, fmt.Errorf("workbench %d: %w", wb.ID, err))
			}
		}
	}
	return errs
}

// retireLeftFolders marks removed the live recipe rows of wb whose file lies
// in the recipe folder of a folder that left the bench (and is not also a
// live folder's) — by folder membership alone, no filesystem call, so it
// holds when every remaining folder is protected, gone or linked. It returns
// wb's live folder paths (the home folder for a bench without a live row).
func (s *Scheduler) retireLeftFolders(ctx context.Context, wb db.Workbench) ([]string, error) {
	folders, err := s.db.WorkbenchFolders(ctx, wb.ID, true)
	if err != nil {
		return nil, err
	}
	var live, left []string
	for _, f := range folders {
		if f.RemovedAt.Valid {
			left = append(left, f.FolderPath)
		} else {
			live = append(live, f.FolderPath)
		}
	}
	if len(live) == 0 {
		live = []string{wb.FolderPath} // a bench without a live folder row
	}
	var dirs []string
	for _, f := range left {
		if !slices.Contains(live, f) {
			dirs = append(dirs, filepath.Clean(WorkbenchDir(f)))
		}
	}
	if _, err := s.db.MarkAutomationsRemovedIn(string(ScopeWorkbench), wb.ID, dirs, s.clock.Now()); err != nil {
		return nil, err
	}
	return live, nil
}

// scheduleOne applies the schedule decision for one runnable automation and
// reports whether it inserted a run. Every write is a compare-and-set against
// the last_scheduled_for read with the row: when another writer (a confirm,
// an enable, the indexer) moved it meanwhile, the row is skipped this tick —
// nothing written, no run — and the next tick decides from the new value.
// paused (background AI not allowed) turns a due run of an AI recipe into no
// run, and pass (leaseRule) any due run: last_scheduled_for still advances
// to the due time.
func (s *Scheduler) scheduleOne(a db.Automation, loc *time.Location, now time.Time, paused, pass bool) (bool, error) {
	var spec triggerSpec
	if err := json.Unmarshal([]byte(a.TriggerSpec), &spec); err != nil {
		return false, fmt.Errorf("decoding trigger_spec: %w", err)
	}
	cs, err := parseCronSchedule(spec.Schedule, loc)
	if err != nil {
		return false, err
	}
	dec := planSchedule(cs, a.LastScheduledFor, MissedPolicy(a.MissedPolicy), now)
	if pass || (paused && dec.trigger != "" && AutomationUsesAI(&a)) {
		dec.trigger = ""
	}
	last := a.LastScheduledFor
	if dec.advanceTo != nil {
		last = dec.advanceTo
	}
	if dec.trigger == "" && sameInstant(last, a.LastScheduledFor) && sameInstant(dec.nextRunAt, a.NextRunAt) {
		return false, nil
	}
	if s.beforeWrite != nil {
		s.beforeWrite(a)
	}
	inserted := false
	if dec.trigger != "" {
		var coalesced bool
		_, coalesced, err = s.db.EnqueueAutomationRun(db.EnqueueRequest{
			AutomationID: a.ID, Trigger: dec.trigger, ScheduledFor: &dec.scheduledFor,
			AdvanceScheduleTo: dec.advanceTo, NextRunAt: dec.nextRunAt,
			ExpectLastScheduledFor: a.LastScheduledFor, Now: now,
		})
		inserted = err == nil && !coalesced
	} else {
		err = s.db.CompareAndSetAutomationSchedule(a.ID, a.LastScheduledFor, last, dec.nextRunAt)
	}
	if errors.Is(err, db.ErrScheduleChanged) {
		return false, nil
	}
	return inserted, err
}

// scheduleDecision is what one tick does to one automation.
type scheduleDecision struct {
	trigger      string // db.TriggerSchedule, db.TriggerCatchUp, or "" for no run
	scheduledFor time.Time
	advanceTo    *time.Time // new last_scheduled_for; nil keeps it
	nextRunAt    *time.Time // nil = no due time ahead
}

// planSchedule decides one automation's tick at now from its schedule point.
func planSchedule(cs *cronSchedule, last *time.Time, missed MissedPolicy, now time.Time) scheduleDecision {
	if last == nil || last.Sub(now) > clockBackwardsReprime {
		// No schedule point yet, or one far ahead of a clock that went back:
		// start from now, with no catch-up.
		return scheduleDecision{advanceTo: &now, nextRunAt: timePtr(cs.next(now))}
	}
	if !now.After(*last) {
		return scheduleDecision{nextRunAt: timePtr(cs.next(*last))}
	}
	dec := scheduleDecision{nextRunAt: timePtr(cs.next(now))}
	latest := cs.latestDue(*last, now)
	if latest.IsZero() {
		return dec
	}
	dec.advanceTo, dec.scheduledFor = &latest, latest
	switch {
	case now.Sub(latest) <= ScheduleGrace:
		dec.trigger = db.TriggerSchedule
	case missed != MissedSkip:
		dec.trigger = db.TriggerCatchUp
	}
	return dec
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// sameInstant compares two optional times at the store's one-second precision.
func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Unix() == b.Unix()
}

// systemZone is the machine's time zone as of now. Go reads the zone once at
// start (time.Local), so a zone change in System Settings would otherwise
// need a daemon restart: the zone is read from the /etc/localtime symlink
// (…/zoneinfo/<Area>/<City>) each tick. With TZ set in the environment, or
// when the link cannot be read or names an unknown zone (no symlink on some
// Linux installs), time.Local is the answer, as for every other Go time.
func systemZone() *time.Location {
	if _, set := os.LookupEnv("TZ"); set {
		return time.Local
	}
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return time.Local
	}
	name, ok := zoneNameFromLink(target)
	if !ok {
		return time.Local
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.Local
	}
	return loc
}

// zoneNameFromLink extracts the IANA name from a zoneinfo path such as
// /var/db/timezone/zoneinfo/Europe/Berlin.
func zoneNameFromLink(target string) (string, bool) {
	const marker = "zoneinfo/"
	i := strings.LastIndex(target, marker)
	if i < 0 {
		return "", false
	}
	name := target[i+len(marker):]
	return name, name != ""
}
