// Package host is the always-on hub's host runner (spec §6.1–§6.5): one
// goroutine per linked host that keeps the writer lease, pulls and applies
// the peer's journal, packs and ships this host's own, publishes what it
// applied, prunes what the peer applied, and tells the daemon whether its
// gated phases may run (HeldNow).
//
// # Writers and races
//
//   - The lease record (peer zone, "lease"): the lease package, driven by
//     this runner's goroutine on each host — take, renew and release by the
//     holder or taker, RequestHandback by the primary's runner. The relay's
//     conditional save decides every race (lease package).
//   - applied/<self>: this runner only (the name carries the host id); each
//     publish overwrites the whole record, the last one wins. A peer that
//     reads an older copy prunes less or serves an older resend ask: both
//     safe.
//   - handback_applied: journal.Apply, called by this runner only, one batch
//     at a time; its write transaction serialises it against the rest.
//   - The handback_log prune: this runner only (journal.Prune), and only up
//     to the seq the peer's applied/<peer> says it applied (with no peer, up
//     to the seq shipped). A purge deletes an account's rows anywhere and
//     wins over the prune, which only deletes.
//   - The runner state file and the held-status file: this runner only. One
//     runner per hub dir: it runs in the daemon, which takes the hub dir's
//     exclusive aoh-runner.lock flock first (cmd/aoh_runner.go; the
//     workspace's sync.lock alone would not do: two workspaces' daemons
//     can share one hub dir).
//   - Gated tables: the daemon's phases, only while HeldNow (lease held,
//     takeover gate open, no hand-back under way, no newer-format batch
//     waiting). PhaseStart and the hand-back take the same mutex, so a
//     hand-back never starts with a phase running and no phase starts once
//     it did.
//
// # Failure paths
//
//   - Relay unreachable or the hub off: the tick writes nothing to the
//     relay or the database; the lease is Unknown. The hub off fails closed
//     at once (HeldNow false); a relay error keeps the lease's own deadline.
//   - Killed between a write and its ship: the journal's unpacked or
//     unshipped rows stay in the database and the next run packs and ships
//     them (simtest TestAOHKillBetweenWriteAndShipEqualsUninterrupted).
//   - Restart mid takeover gate: the gate is in the state file before it
//     opens; the same epoch reuses it.
//   - Restart between pull and apply: the pull cursor moves only once every
//     batch applied, so the batches come again.
//   - A damaged or foreign state file: started over (state.go).
//   - Release fails: the lease keeps it pending and its Tick retries it;
//     this host is not held meanwhile.
//
// Deferred: one shared Changes read for the lease, the journal and the
// zone view (three cursors are correct, only slower); the per-prefix
// cleaners of Tasks 17, 18, 23 and 24 (Cleaner is the hook).
package host

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// DefaultTickEvery is how often Run ticks without a Kick.
const DefaultTickEvery = 15 * time.Second

// publishEvery is the longest an unchanged applied record goes unpublished.
const publishEvery = 5 * time.Minute

// reportEvery replaces publishEvery for a record that carries a report
// (Config.Report): the peer dates this host's last sign of life by the
// record's relay time and calls the host away after 5 minutes (UI spec
// §2.2), so a live host saves well inside that.
const reportEvery = 2 * time.Minute

// maxShipRounds bounds one tick's Pack/Ship rounds (MaxPackBatches each).
var maxShipRounds = 8 // a var for tests (export_test.go)

// Status reasons: why this host does not hold, or what it waits on.
const (
	ReasonRelayUnreachable = "relay_unreachable"
	ReasonHubOff           = "hub_off"
	ReasonClockUnsynced    = "clock_unsynced"
	ReasonFormatMismatch   = "format_mismatch"
	ReasonShipPending      = "ship_pending"
	ReasonCatchingUp       = "catching_up"
	ReasonHandingBack      = "handing_back"
	ReasonNotAdmitted      = "not_admitted"
	// ReasonApplyFailed: a pulled batch's Apply failed this tick (an error,
	// not a wait); it is retried at the next tick and the reason goes with
	// the tick that applies it. This host's own: the status block does not
	// carry it (buildAOHStatus), the log has the error.
	ReasonApplyFailed = "apply_failed"
	// ReasonRemovedSuspected (the AOH): the relay refuses this host's
	// writes into the zone, or has no zone: maybe removed, maybe a relay
	// glitch. Nothing is erased on it; only a verified removal record
	// erases (Task 35).
	ReasonRemovedSuspected = "removed_suspected"
	// ReasonSeeding: the always-on host waits for its first seed (config,
	// vault copy, snapshot); ReasonReseeding: a reseed is under way.
	ReasonSeeding   = "seeding"
	ReasonReseeding = "reseeding"
)

// Grants lists this host's signed-in accounts and connections for its
// applied record (T24's oauth.HostGrants): names, states and access stamps
// only, never a token, a secret or an error text.
type Grants interface {
	Grants(ctx context.Context) ([]journal.HostAccount, []journal.HostConnection, error)
}

// MemAck is the last memory vault copy the always-on host moved into its
// vault (Task 23's memory.Applier), for its applied record: the primary
// deletes that version's mem/ records once it reads it. 0: none yet.
type MemAck interface {
	MemApplied() uint64
}

// Ticker is host-local work the runner runs on every tick that reaches
// the relay, in any role (no lease needed): T24's sign-in flows
// (oauth.Host). t is the hub's relay transport now. An error is logged and
// the ticker runs again next tick; a crash mid-way is the ticker's own to
// recover (oauth: its flow files). The runner is its one caller.
type Ticker interface {
	Tick(ctx context.Context, t transport.Transport) error
}

// OfflineStep is host-local database work the runner runs first on every
// tick, whatever the hub, the relay and the lease do (no transport, no
// network): T19's purge conversion, so a purged account's key does not
// wait in the database for the relay. An error is logged and the step
// runs again next tick. The runner is its one caller.
type OfflineStep interface {
	RunOffline(ctx context.Context) error
}

// View is the zone as the runner last read it, for a Cleaner: the live
// record names outside jr/ with their relay order, and the peer's applied
// record (nil: none seen). T and Zone are for the cleaner's own deletes.
type View struct {
	Records     map[string]uint64
	PeerApplied *journal.AppliedRecord
	T           transport.Transport
	Zone        string
}

// Cleaner deletes this host's own peer records the peer no longer needs
// (later tasks: act/, oauth/, mem/, reseed/). It runs each tick after the
// view is read; an error is logged and it runs again next tick. A crash
// between its delete and the next tick leaves the rest to that tick. The
// runner never deletes jr/ records itself and gives no cleaner that job.
type Cleaner interface {
	Clean(ctx context.Context, v View) error
}

// Seeder is Task 17's seed and reseed (internal/aoh/seed), both sides:
// it answers the peer's seed request and asks for one when this host
// needs it. The runner calls Tick once per tick after the pull, Publish
// while it builds the applied record, HoldShip before the ship, and
// Ready from the gate (any goroutine, under the runner's lock: it must not
// block or take the runner's lock).
type Seeder interface {
	Tick(ctx context.Context, s SeedTick) error
	// Ready says whether gated phases may run, and else the status
	// reason (ReasonSeeding, ReasonReseeding).
	Ready() (bool, string)
	// HoldShip says this tick ships nothing (the primary's config record
	// is not in the zone yet: it goes before the first jr/ batch).
	HoldShip() bool
	// Publish fills the seed fields of this host's applied record.
	Publish(rec *journal.AppliedRecord)
	// Yield says this host, the asker of an open reseed, should hand the
	// lease over: its producer answered that it waits for the lease (it
	// cannot ship the seed without it), so holding on would wait forever.
	Yield() bool
}

// SeedTick is what a Seeder's Tick sees: the hub's relay transport, the
// zone view and the peer's applied record as last read (nil: none), and
// Gone: the peer served this host's open resend ask with seqs it no
// longer stores (ResendGone), so the gap never fills. Fenced: the journal
// writer's fence is not held now (the lease's own HeldNow), so Pack holds
// this host's fenced rows back, and on the always-on host voids the ones
// logged after the loss. Drained: this host's last ship (the previous
// tick's) ran and its last Pack packed nothing, so every row that can
// pack now is packed; false when it failed or did not run.
type SeedTick struct {
	T           transport.Transport
	Records     map[string]uint64
	PeerApplied *journal.AppliedRecord
	Gone        bool
	Fenced      bool
	Drained     bool
}

// Applier is gated work of the runner's own: Task 18's owner actions,
// applied on the holder. The runner calls it on each tick that holds
// (HeldNow) after the takeover gate and the hand-back steps and before
// the ship, so what it writes ships in the same tick; held is HeldNow,
// asked again by the applier inside each write transaction, so a lease
// lost meanwhile writes nothing. Hand-back runs on the same goroutine, so
// none can start while an applier runs. An error is logged and the
// applier runs again next tick that holds.
type Applier interface {
	Apply(ctx context.Context, t transport.Transport, held func() bool) error
}

// Unlink runs a removal of the always-on host (link.Unlinker). Fenced
// says the removal is past the point where this host may seal anything
// more under the zone's key (link.Unlinker.Fenced): the tick then runs the
// key intake and the unlink only.
type Unlink interface {
	Tick(ctx context.Context, f link.UnlinkFacts) (done bool, err error)
	Fenced() bool
}

// ErrUnlinked is returned when Run ended because the link is gone (Task 35); the runner's
// files are removed and nothing is left to run on.
var ErrUnlinked = errors.New("aoh host: the always-on hub link was removed")

// Config is one host runner.
type Config struct {
	DB     *sql.DB
	HubDir string
	// Zone is transport.PeerZone of the workspace link id.
	Zone string
	// Self, Peer and Primary are host ids (each host's HubID); Peer ""
	// means no peer: everything shipped is pruned.
	Self, Peer, Primary string
	Role                journal.Role
	// BaselineID is the journal baseline this host writes (Phase 1: the
	// workspace link id; Task 17 brings seeded baselines).
	BaselineID string
	Keys       lease.Keys
	// Relay is the hub's relay transport now and whether the hub is
	// admitted (not paused, not waiting for the relay, paying); t nil: the
	// hub is off.
	Relay       func() (t transport.Transport, admitted bool)
	Accounts    journal.AccountMapper
	AccountKeys journal.AccountKeys
	Grants      Grants // optional
	Offline     []OfflineStep
	Mem         MemAck // optional: the AOH's vault copy ack
	Seeder      Seeder // optional: Task 17's seed gate; nil: none
	// Report is this host's report to the peer, published in its applied
	// record (Task 26); nil publishes none. Called on the runner goroutine.
	Report func() *journal.HostStatus
	// AfterTick gets the tick's Snapshot at the end of every tick, on the
	// runner goroutine (the status block's one writer, cmd/aoh_runner.go);
	// nil: none.
	AfterTick func(Snapshot)
	// KeyIntake (Task 34's key keeper) runs once the relay is up and
	// before the lease is read: a host that slept through a rotation
	// opens a lease sealed under the new epoch only after its keybox is
	// in. nil: none.
	KeyIntake Ticker
	Tickers   []Ticker
	// Unlink (Task 35, link.Unlinker) runs at the end of every tick, the
	// hub off included; once it says the link is gone Run returns
	// ErrUnlinked. nil: none.
	Unlink    Unlink
	Appliers  []Applier
	Cleaners  []Cleaner
	Version   string
	TickEvery time.Duration
	// Workspace is the workspace whose database DB is: the runner binds
	// the hub dir's link to it (bindWorkspace) and stamps the held file
	// with it. "" (tests) binds nothing.
	Workspace string
	// RecipeDir is journal.ApplyHost.RecipeDir: the AOH's personal recipe
	// folder, where an owner recipe it lacks is inserted; "" on the
	// primary.
	RecipeDir string

	// Format is this build's journal format; 0 is journal.Format. Tests of
	// a format skew set another.
	Format int
	// Clock checks this host's clock sync; nil is lease.SystemClock().
	Clock lease.ClockCheck
	// HostClocks, Now and BootID replace the system's clocks in tests.
	// Now must stay the wall clock in production: the void cut it sets is
	// compared with handback_log.created_at, SQLite's own wall clock.
	HostClocks lease.HostClocks
	Now        func() time.Time
	BootID     func() (string, error)
}

// FromLink fills the link-derived fields of c from st: zone, roles, ids
// and the Phase-1 baseline.
func FromLink(c Config, st link.State) Config {
	c.Zone = transport.PeerZone(st.WorkspaceLinkID)
	c.Primary = st.Primary.HubID
	if st.Role == link.RolePrimary {
		c.Self, c.Peer, c.Role = st.Primary.HubID, st.AOH.HubID, journal.RolePrimary
	} else {
		c.Self, c.Peer, c.Role = st.AOH.HubID, st.Primary.HubID, journal.RoleAOH
	}
	if c.BaselineID == "" {
		c.BaselineID = st.WorkspaceLinkID
	}
	return c
}

// Status is the runner's state for the status line.
type Status struct {
	Held    bool
	Epoch   uint64
	Reasons []string
	// Waiting counts batches pulled and left waiting this tick; Incomplete
	// the peer's seqs not complete in the zone.
	Waiting    int
	Incomplete int
}

// Snapshot is the runner's state after a tick, for the status block.
type Snapshot struct {
	Status Status
	// Lease is the lease's state this tick (Unknown when the relay or the
	// hub was not reached); Record the newest lease record seen (ok false:
	// none yet).
	Lease    lease.State
	Record   lease.Record
	RecordOK bool
	// Peer is the peer's newest report (nil: none seen); PeerSeen the
	// relay time of its newest applied record (zero: none seen).
	Peer     *journal.HostStatus
	PeerSeen time.Time
}

// Host is one host runner. Run (or RunOnce) owns all relay I/O and the
// journal Writer; HeldNow, PhaseStart, PhaseEnd, CycleEnd, Kick, Resume
// and Status may be called from any goroutine.
type Host struct {
	cfg    Config
	format int
	lease  *lease.Lease
	relay  *relayProxy
	writer *journal.Writer
	kick   chan struct{}
	now    func() time.Time
	bootID func() (string, error)
	// afterPull is a test hook run between the pull and the apply.
	afterPull func() error
	// beforeVoid is a test hook run first in the void pass: an error from
	// it stands for a void pass that failed.
	beforeVoid func() error

	// Run goroutine only.
	st       runnerState
	file     stateFile
	heldPath string
	peerRec  *journal.AppliedRecord
	grants   struct {
		known bool // a list was read once: Grants is published
		accts []journal.HostAccount
		conns []journal.HostConnection
	}
	lastPub   []byte
	lastPubAt time.Time
	// lastPubEpoch is the epoch the last published applied record was
	// sealed under.
	lastPubEpoch uint32
	// refused (the AOH, runner goroutine): a write of this host into the
	// zone was refused (ErrZoneForbidden, ErrNotFound) and none went
	// through since; the status says removed_suspected meanwhile.
	refused bool

	mu            sync.Mutex
	gateEpoch     uint64 // the epoch the gate opened for; 0: closed
	handingBack   bool
	running       bool // a gated phase is open
	calls         int  // tower calls open (CallStart)
	formatBlocked bool // a pulled batch of a newer format waits
	hubOff        bool
	fenced        bool // Task 35: the unlinker fences this host (Fenced)
	unlinked      bool // Task 35: the link is gone; Run returns
	voidAfter     time.Time
	// heldEpoch: the epoch this process last held at a tick (0: none).
	// voidPending: the lease was held again at another epoch — lost by
	// relay time in between, not just unknown locally (a suspend, a relay
	// gap); until a void pass (Pack under the old cut-off) has run, nothing
	// gated runs and the fence reports not held, so a row written after the
	// loss never ships under the new epoch (AOH-04).
	heldEpoch   uint64
	voidPending bool
	// rewindOwed: a projection key is under a sticky watermark void
	// (journal.RewindVoidedWatermarks, #3122): nothing gated runs until the
	// held tick rewinds it, so no phase advances a watermark from past the
	// void window. Set from the database at New and after every Pack and
	// Ship of the tick (only they void), cleared by rewindTick.
	rewindOwed bool
	// gateUnsaved: the takeover gate in st is not in the state file yet.
	gateUnsaved bool
	// drained: the last tick's ship ran and packed everything it could
	// while this host held the fence (SeedTick.Drained).
	drained bool
	// yieldedAt: the peer record seq the last Yield hand-over answered
	// (memory only: a restart may hand over once more).
	yieldedAt uint64
	// stampsAt: when this runner last applied the lease holder's access
	// stamps (stamp.go); zero: not since it started.
	stampsAt time.Time
	// stampUnmapped: the sources of the stamped keys this host had not
	// mapped at that apply (UnmappedStampSources).
	stampUnmapped []string
	// ticksStarted counts RunOnce's ticks, ticksDone those whose stamp
	// outcome is known (signalStampsLocked: right after the stamp apply,
	// or at the end of a tick that returned before it); tickDone is
	// closed (and replaced) at each, and stampErr and stampReasons are
	// that tick's stamp outcome (nil: applied) and reasons so far:
	// RefreshStamps waits on them.
	ticksStarted, ticksDone uint64
	tickDone                chan struct{}
	stampErr                error
	stampReasons            []string
	status                  Status
}

// New builds the runner: its lease (state in <HubDir>/aoh-lease.json) and
// its state (<HubDir>/aoh-runner.json). It starts nothing.
func New(c Config) (*Host, error) {
	switch {
	case c.DB == nil || c.HubDir == "" || c.Zone == "" || c.Self == "" || c.Keys == nil || c.Relay == nil:
		return nil, errors.New("aoh host: incomplete config")
	case c.Accounts == nil || c.AccountKeys == nil || c.BaselineID == "":
		return nil, errors.New("aoh host: incomplete config")
	}
	if c.TickEvery <= 0 {
		c.TickEvery = DefaultTickEvery
	}
	if c.Format == 0 {
		c.Format = journal.Format
	}
	if c.Clock == nil {
		c.Clock = lease.SystemClock()
	}
	if err := bindWorkspace(c.HubDir, c.Zone, c.Workspace); err != nil {
		return nil, err
	}
	h := &Host{cfg: c, format: c.Format, relay: &relayProxy{}, kick: make(chan struct{}, 1), tickDone: make(chan struct{}), now: c.Now, bootID: c.BootID}
	if h.now == nil {
		h.now = time.Now
	}
	if h.bootID == nil {
		h.bootID = bootID
	}
	h.lease = lease.New(h.relay, c.Zone, c.Keys, c.Self, c.Clock)
	h.lease.SetHostClocks(c.HostClocks)
	h.lease.SetFormat(c.Format, c.Version)
	if err := h.lease.Persist(filepath.Join(c.HubDir, lease.StateFileName)); err != nil {
		return nil, fmt.Errorf("aoh host: %w", err)
	}
	h.writer = &journal.Writer{DB: c.DB, Host: c.Self, BaselineID: c.BaselineID, Role: c.Role, Keys: c.AccountKeys, Fence: fence{h}, Version: c.Version, Format: h.format}
	h.file = stateFile{path: filepath.Join(c.HubDir, StateFileName), syncDir: syncDir}
	h.heldPath = filepath.Join(c.HubDir, HeldFileName)
	h.st = loadState(h.file.path, c.Zone, c.Self)
	h.voidAfter = h.st.VoidAfter
	h.heldEpoch = h.st.HeldEpoch
	if h.heldEpoch == 0 && !h.st.VoidAfter.IsZero() {
		// A state file from before held_epoch with a past hold: any
		// epoch held next owes the void pass.
		h.heldEpoch = math.MaxUint64
	}
	if h.st.PeerApplied != nil {
		h.setPeerRec(h.openPeerApplied(h.st.PeerApplied))
	}
	// A void taken before a restart is still owed its rewind.
	h.noteVoids(context.Background())
	return h, nil
}

// HeldNow is the daemon's LeaseSource: this host holds the lease and may
// run gated phases (lease held, the takeover gate open at its epoch, no
// hand-back under way, no newer-format batch waiting, the hub on). Never
// blocks on I/O.
func (h *Host) HeldNow() (uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.heldLocked()
}

func (h *Host) heldLocked() (uint64, bool) {
	if h.fenced {
		// A removal under way: no gated phase, no write of this host's
		// processes, while the lease may still be held (the unlinker
		// reads that through gateLocked).
		return 0, false
	}
	return h.gateLocked()
}

// gateLocked is heldLocked before the unlink fence.
func (h *Host) gateLocked() (uint64, bool) {
	e, ok := h.lease.HeldNow()
	if !ok || h.gateEpoch != e || h.handingBack || h.formatBlocked || h.hubOff || h.voidPending || h.rewindOwed {
		return 0, false
	}
	if h.cfg.Seeder != nil {
		if ready, _ := h.cfg.Seeder.Ready(); !ready {
			return 0, false
		}
	}
	return e, true
}

// PhaseStart opens gated phase name when this host holds (HeldNow), and
// says whether it may run. A hand-back waits for the open phase to end.
func (h *Host) PhaseStart(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.heldLocked(); !ok {
		return false
	}
	h.running = true
	return true
}

// CallStart opens a tower call that may leave a ledger row to settle (a
// non-idempotent write's begun row, voided or finished when it ends; a
// guarded press's record, written after its effect) when
// this host holds (HeldNow), and says whether it did; a true answer is
// closed with CallEnd. A hand-back waits for open calls, as for a phase,
// so it never ships a begun row whose call has yet to settle it. Unlike
// a phase, calls overlap.
func (h *Host) CallStart() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.heldLocked(); !ok {
		return false
	}
	h.calls++
	return true
}

// CallEnd closes a call CallStart opened; the last one kicks a tick, so a
// hand-back that waited for it goes on.
func (h *Host) CallEnd() {
	h.mu.Lock()
	h.calls--
	last := h.calls == 0
	h.mu.Unlock()
	if last {
		h.Kick()
	}
}

// PhaseEnd closes the open gated phase, if any, and kicks a ship.
func (h *Host) PhaseEnd() {
	h.mu.Lock()
	was := h.running
	h.running = false
	h.mu.Unlock()
	if was {
		h.Kick()
	}
}

// CycleEnd kicks a ship at the end of the daemon's cycle.
func (h *Host) CycleEnd() { h.Kick() }

// Kick asks Run for a tick now (never blocks).
func (h *Host) Kick() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// Resume ends an idle release's hold-off (the host woke) and kicks.
func (h *Host) Resume() {
	h.lease.Resume()
	h.Kick()
}

// Status is the last tick's status.
func (h *Host) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.status
	s.Reasons = append([]string(nil), s.Reasons...)
	return s
}

// Run ticks until ctx ends: at once, every TickEvery and on each Kick. On
// return the held-status file says not held.
func (h *Host) Run(ctx context.Context) error {
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.stop()
			return ctx.Err()
		case <-t.C:
		case <-h.kick:
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
		}
		h.RunOnce(ctx)
		h.mu.Lock()
		unlinked := h.unlinked
		h.mu.Unlock()
		if unlinked {
			// No stop(): the held file is gone with the link.
			return ErrUnlinked
		}
		t.Reset(h.cfg.TickEvery)
	}
}

// unlinkTick runs the removal under way, if any, after the tick's files
// are written (so they are not written again after the drop).
func (h *Host) unlinkTick(ctx context.Context, t transport.Transport) {
	if h.cfg.Unlink == nil {
		return
	}
	f := link.UnlinkFacts{T: t, DropHost: h.dropFiles}
	h.mu.Lock()
	_, f.Held = h.gateLocked()
	h.mu.Unlock()
	if !f.Held {
		f.WaitUntil, _ = h.lease.ExpiresAt()
	}
	uctx, cancel := context.WithTimeout(ctx, localStepBudget)
	done, err := h.cfg.Unlink.Tick(uctx, f)
	cancel()
	if err != nil {
		log.Printf("aoh host: unlink: %v", err)
	}
	if done {
		h.mu.Lock()
		h.unlinked = true
		h.mu.Unlock()
		return
	}
	if h.cfg.Unlink.Fenced() {
		// The step went fenced this tick, after finish published the
		// held status: shut the gate and say not held now, not a tick
		// later.
		h.mu.Lock()
		was := h.fenced
		h.fenced = true
		h.mu.Unlock()
		if !was {
			h.writeHeldNow(nil)
		}
	}
}

// dropFiles removes the runner's own files of the link (Task 35's drop).
func (h *Host) dropFiles() error {
	var errs []error
	for _, name := range []string{lease.StateFileName, StateFileName, HeldFileName, BindFileName} {
		if err := os.Remove(filepath.Join(h.cfg.HubDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// stop marks this host not held, in the file other processes read too.
func (h *Host) stop() {
	h.mu.Lock()
	h.hubOff = true
	h.mu.Unlock()
	if err := writeHeld(h.heldPath, heldStatus{Reason: ReasonHubOff, Workspace: h.cfg.Workspace}); err != nil {
		log.Printf("aoh host: %v", err)
	}
}

// fence is the journal Writer's view of the lease: the lease's own
// HeldNow (not the gated one: a hand-back's tail ships the fenced rows of
// the last phase) and the void cut.
type fence struct{ h *Host }

func (f fence) HeldNow() bool {
	f.h.mu.Lock()
	pending := f.h.voidPending
	f.h.mu.Unlock()
	if pending {
		return false
	}
	_, ok := f.h.lease.HeldNow()
	return ok
}

func (f fence) VoidAfter() time.Time {
	if f.HeldNow() {
		return time.Time{}
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	return f.h.voidAfter
}

// relayProxy is the lease's transport: the hub's relay transport of this
// tick (the hub may restart it or be off), unavailable when there is none.
type relayProxy struct {
	mu sync.Mutex
	t  transport.Transport
}

func (p *relayProxy) set(t transport.Transport) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.t = t
}

func (p *relayProxy) get() (transport.Transport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.t == nil {
		return nil, transport.ErrUnavailable
	}
	return p.t, nil
}

func (p *relayProxy) Kind() transport.Kind { return transport.KindRelay }

func (p *relayProxy) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	t, err := p.get()
	if err != nil {
		return nil, err
	}
	return t.Save(ctx, items)
}

func (p *relayProxy) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	t, err := p.get()
	if err != nil {
		return nil, err
	}
	return t.Delete(ctx, zone, items)
}

func (p *relayProxy) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	t, err := p.get()
	if err != nil {
		return transport.Batch{}, err
	}
	return t.Changes(ctx, zone, since)
}

// Events: the runner reads no events (the hub's own loop does).
func (p *relayProxy) Events() <-chan transport.Event { return nil }

func (p *relayProxy) Download(ctx context.Context, zone, attachmentID, dst string) error {
	t, err := p.get()
	if err != nil {
		return err
	}
	return t.Download(ctx, zone, attachmentID, dst)
}

// saver is the journal's record saver over this tick's relay, sealing
// under the current workspace key.
func (h *Host) saver() (journal.TransportSaver, bool) {
	k, ok := h.cfg.Keys.Current()
	if !ok {
		return journal.TransportSaver{}, false
	}
	return journal.TransportSaver{T: h.relay, Zone: h.cfg.Zone, Key: k, Ring: h.cfg.Keys}, true
}

// setPeerRec sets the peer's applied record and keeps its report
// (st.PeerReport: a record written without one leaves it).
func (h *Host) setPeerRec(rec *journal.AppliedRecord) {
	h.peerRec = rec
	if rec != nil && rec.Status != nil {
		h.st.PeerReport = rec.Status
	}
}

// openPeerApplied opens the peer's sealed applied record; nil when it does
// not open (a key not held yet) or decode.
func (h *Host) openPeerApplied(env []byte) *journal.AppliedRecord {
	if h.cfg.Peer == "" {
		return nil
	}
	plain, err := peer.Open(h.cfg.Keys, peer.AppliedPrefix+h.cfg.Peer, env)
	if err != nil {
		return nil
	}
	rec, err := decodeApplied(plain)
	if err != nil {
		return nil
	}
	return &rec
}
