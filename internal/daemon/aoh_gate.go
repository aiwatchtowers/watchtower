package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/purge"
)

// The always-on hub's writer-lease gate (AOH spec §6.1, §10 "Writers").
//
// On a host with a workspace link only the holder of the workspace's
// writer lease runs the source syncs, the derive phases and the
// automations; every other phase (the LLM ledger, Watchman, the account
// purge, the coach, the spec review sweep) runs as on main, except that
// the always-on host itself runs no memory consolidation and no Knowledge
// work (the index of owner data, image descriptions, the Confluence sync;
// aoh_memory.go), which stay on the primary. Without a link (no aoh.json, or a link still being made) the gate
// is off and the daemon is main's.
//
// Writers of the gated data: this daemon only while HeldNow says it holds
// the lease, and the other host of the link only while it holds it; the
// lease hands the right over through the relay alone, so with the relay
// down for both hosts nobody writes once the holder's lease runs out by
// relay time. The check runs before each gated phase, never once per
// cycle: a lease lost or expired mid-cycle (a sleep, a relay out of reach)
// stops the next phase. A phase already running when the lease is lost
// finishes (the host runner's hand-back waits for it, aoh_phases.go); the
// rows it writes after the last journal ship are re-derived by the next
// holder. A crash mid-phase needs
// nothing here: a restarted daemon starts with no answer from the relay,
// so it is not the holder until the lease says so again.
//
// A skipped phase writes no pipeline_runs or automation_runs row and takes
// no lock, like a feature gate (FEAT-01) or the background-AI gate
// (BGAI-01); the skip is logged once per change of the lease state.

// LeaseSource is the writer lease as this host sees it (*lease.Lease).
type LeaseSource interface {
	HeldNow() (epoch uint64, ok bool)
}

// aohGate is the Daemon's lease gate. hubDir is where the workspace link
// lives ("" = never linked: main's behaviour, set once before Run); lease
// is set by the lease runner whenever it has one; logged is the last
// lease state logged. The link is read again whenever aoh.json or the key
// ring changes on disk (an lstat of both before each check), so a link that
// `aoh accept` or `aoh link` finishes while the daemon runs turns the gate
// on at the next check, and an unlink turns it off.
type aohGate struct {
	hubDir string
	lease  atomic.Pointer[leaseHandle]

	mu     sync.Mutex
	stamp  string    // linkStamp of aoh.json and the key ring the state below was read at
	link   linkState // the link as last read
	read   bool      // the link has been read once
	badAt  time.Time // when the link was last read as linkBad: read again linkRetryAfter later
	logged int8      // 0 nothing logged yet, 1 held, -1 not held
	onAOH  bool      // the finished link names this host the always-on host
	// stampLogged is each stamp gate's answer as last logged
	// (askLeaseGate): "" nothing logged yet, else its log line.
	stampLogged [stampGates]string
	// cycleRefreshErr is the stamp refresh error of this cycle's first
	// purge phase (gateDueLeases), taken by its lease pass (gateLeasePass)
	// so a gated host does not wait the runner's budget twice a cycle;
	// phaseAccountPurge clears it first, nil when it did not fail.
	cycleRefreshErr error

	onLinked func() // SetLinkedHook: a finished link with no lease set

	now  func() time.Time                  // nil: time.Now (tests set it)
	load func(hubDir string) (bool, error) // nil: WorkspaceLinked (tests set it)
	role func(hubDir string) string        // nil: linkRole (tests set it)
}

// loadRole is linkRole, or the test's reader.
func (g *aohGate) loadRole(hubDir string) string {
	if g.role != nil {
		return g.role(hubDir)
	}
	return linkRole(hubDir)
}

// linkRole is the role hubDir's link gives this host ("" when it cannot be
// read: the primary's rules, which are main's).
func linkRole(hubDir string) string {
	st, _, err := link.Load(hubDir)
	if err != nil {
		return ""
	}
	return st.Role
}

// clock is the gate's time.Now.
func (g *aohGate) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// loadLink is WorkspaceLinked, or the test's loader.
func (g *aohGate) loadLink(hubDir string) (bool, error) {
	if g.load != nil {
		return g.load(hubDir)
	}
	return WorkspaceLinked(hubDir)
}

// linkRetryAfter is how long a link read that failed stands before it is
// read again with its files unchanged (a transient error: an EINTR, a file
// caught mid-replace).
const linkRetryAfter = 30 * time.Second

// linkState is the workspace link as the gate last read it.
type linkState int8

const (
	linkNone linkState = iota // no aoh.json, or a link still being made
	linkOK                    // a finished link
	linkBad                   // a link this host cannot read: fail closed
)

type leaseHandle struct{ LeaseSource }

// WorkspaceLinked reports whether hubDir holds a finished workspace link
// (link.Open). A link still being made is no link. An aoh.json, or the key
// ring it links, that cannot be read is a link this host cannot vouch for:
// linked, with the error.
func WorkspaceLinked(hubDir string) (bool, error) {
	if hubDir == "" {
		return false, nil
	}
	_, _, err := link.Open(hubDir)
	switch {
	case errors.Is(err, link.ErrNotLinked):
		return false, nil
	case err != nil:
		return true, err
	}
	return true, nil
}

// UseWorkspaceLink points the lease gate at hubDir's workspace link: from
// then on, while hubDir holds a finished link, a gated phase runs only
// while SetWriterLease's lease is held, and never before one is set. A
// link that cannot be read keeps every gated phase off (fail closed),
// logged once per change. Call it before Run.
func (d *Daemon) UseWorkspaceLink(hubDir string) {
	d.aoh.hubDir = hubDir
	d.writerAllowed()
}

// linkStamp is the lstat of the link's two files: a change of either (a
// link finished or removed, a key added, a mode changed, a file replaced
// or turned into a symlink) reads it again. Lstat, not Stat: a symlink in
// place of aoh.json (link.Load refuses one) must not read as no file.
func linkStamp(hubDir string) string {
	var b strings.Builder
	for _, name := range []string{link.StateFileName, peer.KeyRingFileName} {
		fi, err := os.Lstat(filepath.Join(hubDir, name))
		if err != nil {
			fmt.Fprintf(&b, "%s:%v;", name, errors.Is(err, fs.ErrNotExist))
			continue
		}
		fmt.Fprintf(&b, "%s:%s;", name, peer.FileStamp(fi))
	}
	return b.String()
}

// writerAllowed reports whether the gate is on (gated) and, if so, whether
// this host may write now (held): unlinked → not gated; a link that cannot
// be read → gated, never held; a finished link → the lease asked afresh.
// The link is read again when its files changed, and — while it cannot be
// read — every linkRetryAfter even unchanged (an error that passed); a
// change is logged.
func (d *Daemon) writerAllowed() (gated, held bool) {
	if d.aoh.hubDir == "" {
		return false, true
	}
	d.aoh.mu.Lock()
	now := d.aoh.clock()
	stamp := linkStamp(d.aoh.hubDir)
	retry := d.aoh.link == linkBad && now.Sub(d.aoh.badAt) >= linkRetryAfter
	if !d.aoh.read || stamp != d.aoh.stamp || retry {
		state := linkNone
		if linked, err := d.aoh.loadLink(d.aoh.hubDir); linked && err != nil {
			state = linkBad
			d.aoh.badAt = now
		} else if linked {
			state = linkOK
		}
		first := !d.aoh.read
		if first || state != d.aoh.link {
			d.logLinkChange(state, first)
		}
		d.aoh.stamp, d.aoh.link, d.aoh.read = stamp, state, true
		d.aoh.onAOH = state == linkOK && d.aoh.loadRole(d.aoh.hubDir) == link.RoleAOH
	}
	state := d.aoh.link
	d.aoh.mu.Unlock()
	switch state {
	case linkNone:
		return false, true
	case linkBad:
		return true, false
	case linkOK:
	}
	if d.aoh.lease.Load() == nil && d.aoh.onLinked != nil {
		d.aoh.onLinked()
	}
	return true, d.writerLeaseHeld()
}

// logLinkChange logs a change of the link as read. The first read logs
// only a link that cannot be read (an unlinked daemon logs nothing, a
// linked one logs its lease state at the first gated phase). The error may
// name a local path: the log says what, not where.
func (d *Daemon) logLinkChange(state linkState, first bool) {
	switch {
	case state == linkBad:
		d.logger.Printf("aoh: the workspace link cannot be read; the sync, derive and automation phases stay off")
	case first:
	case state == linkOK:
		d.logger.Printf("aoh: a workspace link appeared; the sync, derive and automation phases run only with the writer lease")
	default:
		d.logger.Printf("aoh: the workspace link is gone; the sync, derive and automation phases run as without a link")
	}
}

// SetWriterLease sets the lease the gate asks before each gated phase (the
// lease runner); nil drops it (no gated phase runs on a linked host).
func (d *Daemon) SetWriterLease(l LeaseSource) {
	if l == nil {
		d.aoh.lease.Store(nil)
		return
	}
	d.aoh.lease.Store(&leaseHandle{l})
}

// writerLeaseHeld asks the lease afresh; false while none is set.
func (d *Daemon) writerLeaseHeld() bool {
	h := d.aoh.lease.Load()
	if h == nil {
		return false
	}
	_, ok := h.HeldNow()
	return ok
}

// AutomationsWriter is the writer probe of the automations scheduler and
// executor: nil when the daemon was given no hub dir (never linked, always
// the writer), else the gate asked afresh on each call — true while
// unlinked, the lease while linked, false while the link cannot be read.
// The automations log their own hold. A held answer first runs the step of
// a new hold (leaseHeldStep) and the deferred built-in sweep
// (ensureBuiltinsSwept), once.
func (d *Daemon) AutomationsWriter() func() bool {
	if d.aoh.hubDir == "" {
		return nil
	}
	return func() bool {
		gated, held := d.writerAllowed()
		if gated && held && !d.builtinsSwept.Load() {
			// The built-in sweep a start without the lease deferred runs
			// at the first held check, not only before a sync slot (a
			// paused sync runs none). It may take a while: the lease is
			// asked again after it.
			d.ensureBuiltinsSwept()
			_, held = d.writerAllowed()
		}
		if !held {
			d.leaseNotHeld()
			return false
		}
		// The step of a new hold runs before the automations do any gated
		// work (the sweep above only ends runs a previous daemon left); the
		// lease is asked again after it.
		ran, owed := d.leaseHeldStep()
		if ran {
			_, held = d.writerAllowed()
		}
		return held && !owed
	}
}

// AutomationsLease is AutomationsWriter with the lease's epoch and this
// host's role (automations.HostLease, Task 21): nil when the daemon was
// given no hub dir; else, per call, Held as AutomationsWriter, the epoch
// HeldNow gives while held (0 unlinked: one epoch for good), and AOH while
// the finished link names this host the always-on host — held or not, so
// the executor still refuses a Mac-only recipe on the always-on host
// without the lease. A lease that lapses between the reads answers not
// held.
func (d *Daemon) AutomationsLease() func() automations.HostLease {
	writer := d.AutomationsWriter()
	if writer == nil {
		return nil
	}
	return func() automations.HostLease {
		held := writer()
		return d.leaseSnapshot(held)
	}
}

// AutomationsLeaseNow is the gate's in-memory answer to the automations'
// lease question (ExecutorOptions.LeaseNow): what AutomationsLease last
// read, with the lease asked afresh, and no file read or built-in sweep,
// so the executor may ask it inside its finish transaction. Nil when the
// daemon was given no hub dir. A link not yet read, or one that cannot be
// read, answers not held.
func (d *Daemon) AutomationsLeaseNow() func() automations.HostLease {
	if d.aoh.hubDir == "" {
		return nil
	}
	return func() automations.HostLease { return d.leaseSnapshot(true) }
}

// leaseSnapshot is the HostLease of the link as last read: Held unlinked;
// on a finished link the lease's held answer and epoch (held false when
// the caller's own check already answered no), AOH from the role; a link
// not read yet or unreadable is not held.
func (d *Daemon) leaseSnapshot(held bool) automations.HostLease {
	d.aoh.mu.Lock()
	read, state, aoh := d.aoh.read, d.aoh.link, d.aoh.onAOH
	d.aoh.mu.Unlock()
	switch {
	case !read || state == linkBad:
		return automations.HostLease{}
	case state == linkNone:
		return automations.HostLease{Held: held}
	}
	if !held {
		return automations.HostLease{AOH: aoh}
	}
	h := d.aoh.lease.Load()
	if h == nil {
		return automations.HostLease{AOH: aoh}
	}
	epoch, ok := h.HeldNow()
	if !ok {
		return automations.HostLease{AOH: aoh}
	}
	return automations.HostLease{Held: true, Epoch: epoch, AOH: aoh}
}

// LeaseHolder is the tower's writer-lease probe (tower.Options.Holder, AOH
// spec P1): nil when the daemon was given no hub dir (never linked, always
// the holder), else the gate asked afresh on each call — true while
// unlinked, the lease while linked, false while the link cannot be read.
// Unlike AutomationsWriter it runs no deferred sweep.
func (d *Daemon) LeaseHolder() func() bool {
	if d.aoh.hubDir == "" {
		return nil
	}
	return func() bool {
		_, held := d.writerAllowed()
		return held
	}
}

// leaseAllows reports whether a gated phase may run now: always without a
// link, else only while the lease is held. A change of the answer is
// logged once, naming the phase it was seen at. runSync calls it as
// `if d.leaseAllows(name) { d.phaseX(ctx) }`, never through a closure, so
// the phase-order tests (topLevelCallOrder) still see each phase call, and
// TestAOHGatedPhasesWrapped checks every gated call is so wrapped. A
// lease that brackets phases (PhaseHooks, aoh_phases.go) hears the phase
// open here and may still refuse it. A held answer first runs the step of
// a new hold (leaseHeldStep), which is no phase of its own.
func (d *Daemon) leaseAllows(name string) bool {
	gated, held := d.writerAllowed()
	if held {
		// Before any gated work of a new hold its step runs (lease_held.go),
		// and while the hold lasts the Inbox rules are followed. Either may
		// take a while, so the lease is asked again.
		ran, owed := d.leaseHeldStep()
		if ran {
			gated, held = d.writerAllowed()
		}
		if owed { // also when the link went away meanwhile
			gated, held = true, false
		}
	} else {
		d.leaseNotHeld()
	}
	if !gated {
		d.aoh.mu.Lock()
		d.aoh.logged = 0
		d.aoh.mu.Unlock()
		return true
	}
	held = d.bracketPhase(name, held)
	state := int8(-1)
	if held {
		state = 1
	}
	d.aoh.mu.Lock()
	changed := d.aoh.logged != state
	d.aoh.logged = state
	d.aoh.mu.Unlock()
	if changed {
		if held {
			d.logger.Printf("aoh: this host holds the writer lease; the sync, derive and automation phases run (from %s)", name)
		} else {
			d.logger.Printf("aoh: this host does not hold the writer lease; the sync, derive and automation phases are skipped (from %s)", name)
		}
	}
	return held
}

// stampSource is the optional part of a LeaseSource that knows the access
// stamps (the host runner, internal/aoh/host): whether it applied the
// lease holder's access stamps after t, and the sources of the stamped
// keys that apply could not map here.
type stampSource interface {
	StampsSince(t time.Time) bool
	UnmappedStampSources() []string
}

// stampRefresher is the optional part of a LeaseSource that can bring the
// holder's access stamps in on demand (host.Host.RefreshStamps: one runner
// tick up to its stamp apply, bounded by its own budget).
type stampRefresher interface {
	RefreshStamps(ctx context.Context) error
}

// stampGate names a purge step that waits for the access stamps; each logs
// its own changes.
type stampGate int

const (
	gateLeasePass stampGate = iota // phaseAccountPurgeLeases, its live-account lease rows
	gateDueLeases                  // phaseAccountPurge, its due lease rows
	stampGates
)

var stampGateNames = [stampGates]string{"the purge lease pass", "due lease purges"}

// leaseGate is one purge step's stamp gate (AOH spec §6.1, P12, decisions
// 45 and 46) on a linked host without the writer lease; nil elsewhere
// (unlinked, or holding the lease: the host's own syncs keep its access
// clocks, and every row goes as on main). It decides only the scheduled
// lease rows of live accounts: their clocks are this host's, which no
// sync of its own moved. Revoke rows, removed accounts' lease rows and a
// running row go as on main.
type leaseGate struct {
	removed map[purgeKey]bool // accounts removed here
	open    bool              // askLeaseGate: the holder's stamps landed after the step's start
	held    map[string]bool   // open: sources with a stamped key not mapped here
}

// newLeaseGate is the gate of one purge step, nil when none applies. An
// account list that cannot be read counts every account as live, so every
// lease row waits.
func (d *Daemon) newLeaseGate() *leaseGate {
	gated, held := d.writerAllowed()
	if !gated || held {
		d.aoh.mu.Lock()
		d.aoh.stampLogged = [stampGates]string{}
		d.aoh.mu.Unlock()
		return nil
	}
	g := &leaseGate{removed: map[purgeKey]bool{}}
	accounts, err := d.db.ListPurgeAccounts()
	if err != nil {
		d.logger.Printf("account purge: reading accounts: %v", err)
	}
	for _, a := range accounts {
		if a.Status == "removed" {
			g.removed[purgeKey{a.Source, a.ID}] = true
		}
	}
	return g
}

// waits reports whether a lease row of source's account id waits: an
// account not removed, while the gate is shut (before askLeaseGate, too)
// or while its source has a stamped key not mapped here (the holder's
// stamp of that account could not land, and purge.leaseDeadlines counts a
// live account's clock per source).
func (g *leaseGate) waits(source string, id int64) bool {
	if g == nil || g.removed[purgeKey{source, id}] {
		return false
	}
	return !g.open || g.held[source]
}

// waitsRow is waits for a ledger row: a scheduled lease row only.
func (g *leaseGate) waitsRow(p db.AccountPurge) bool {
	return p.Reason == purge.ReasonLease && p.State == "scheduled" && g.waits(p.Source, p.AccountID)
}

// allows is waits for a row the scheduling pass would write
// (purge.ApplyIf; it asks only for lease rows).
func (g *leaseGate) allows(s purge.ScheduleItem) bool { return !g.waits(s.Source, s.AccountID) }

// askLeaseGate opens g when the holder's access stamps landed after since
// (the step's start): it first asks the lease source to refresh them
// (stampRefresher, so the answer does not wait for the runner's own tick)
// and opens only when that refresh succeeded and StampsSince says so; then
// the sources of the stamped keys not mapped here stay held. A refresh
// error, a source that cannot say (no stampSource), or no stamps since
// leave it shut. A refresh that failed in the cycle's first phase
// (gateDueLeases) is not tried again by its lease pass (gateLeasePass):
// the pass holds at once with the same error, since each try may wait the
// runner's whole budget. A refresh that succeeded does not carry over: the
// lease pass needs stamps landed after the syncs started. Ask only when a
// row would wait otherwise: each call costs a runner tick, and the daemon
// holds no transaction while it waits. A change of a gate's answer is
// logged once.
func (d *Daemon) askLeaseGate(ctx context.Context, g *leaseGate, since time.Time, gate stampGate) {
	var refreshErr error
	var unmapped []string
	if gate == gateLeasePass {
		// The cycle's first phase already failed to refresh: hold at once.
		d.aoh.mu.Lock()
		refreshErr, d.aoh.cycleRefreshErr = d.aoh.cycleRefreshErr, nil
		d.aoh.mu.Unlock()
	}
	if h := d.aoh.lease.Load(); h != nil && refreshErr == nil {
		if r, ok := h.LeaseSource.(stampRefresher); ok {
			refreshErr = r.RefreshStamps(ctx)
		}
		if gate == gateDueLeases {
			d.aoh.mu.Lock()
			d.aoh.cycleRefreshErr = refreshErr
			d.aoh.mu.Unlock()
		}
		if s, ok := h.LeaseSource.(stampSource); ok && refreshErr == nil && s.StampsSince(since) {
			g.open, unmapped = true, s.UnmappedStampSources()
		}
	}
	g.held = map[string]bool{}
	for _, src := range unmapped {
		g.held[src] = true
	}
	var line string
	switch {
	case g.open && len(unmapped) > 0:
		line = fmt.Sprintf("aoh: %s on: the writer lease holder's access stamps are in; held for %s until their accounts are mapped here",
			stampGateNames[gate], strings.Join(unmapped, ", "))
	case g.open:
		line = fmt.Sprintf("aoh: %s on: the writer lease holder's access stamps are in", stampGateNames[gate])
	case refreshErr != nil:
		line = fmt.Sprintf("aoh: %s held until the writer lease holder's access stamps are in: %v", stampGateNames[gate], refreshErr)
	default:
		line = fmt.Sprintf("aoh: %s held until the writer lease holder's access stamps are in", stampGateNames[gate])
	}
	d.aoh.mu.Lock()
	changed := d.aoh.stampLogged[gate] != line
	d.aoh.stampLogged[gate] = line
	d.aoh.mu.Unlock()
	if changed {
		d.logger.Print(line)
	}
}
