// Package lease is the always-on hub's writer lease (spec §6.1): one small
// E2E record "lease" in the workspace's peer zone says which host of the
// workspace may write derived data now. A lease's age is relay time only —
// the relay's save time of the record against the relay's clock in an
// answer — never a host clock.
//
// Writers of the lease record. Every write is a conditional save on the
// RecordSeq this host read (ExpectSeq), or ExpectAbsent when there is no
// record, so the relay applies exactly one write per seq:
//   - take (Tick): any host, when the record is absent, released
//     (holder none) — by another host, by itself idle (from its next wake
//     on: a new process, a sleep, Resume), or by itself for a hand-back TTL
//     ago or more — or expired by relay time; epoch + 1,
//     holder and last_writer itself, final_seq carried over,
//     released_for_handback cleared.
//   - renew (Tick): the holder, the record as read (epoch, final_seq and
//     handback_requested kept), once the record is Renew old; and a
//     restarted host whose own fresh record it reads, which holds again
//     only once the relay accepts that renewal.
//   - release (Release, or Tick retrying one that failed): the holder,
//     while the lease is fresh; holder none, last_writer itself, final_seq
//     raised to the given values, handback_requested cleared,
//     released_for_handback set when it answers a hand-back request (asked
//     for by the caller, or handback_requested on the record it replaces),
//     epoch kept; and a release of its own that landed but carries less
//     than a retry asks for, rewritten while it is still free and fresh.
//   - hand-back request (RequestHandback): a host that does not hold the
//     lease sets handback_requested on the holder's fresh record.
//
// Who wins a race: the first conditional write on a seq; every other one
// gets a conflict carrying the record as it is now. A taker that loses
// counts the lease as held by the other host and writes nothing more. A
// holder whose renewal or release conflicts reads that record: the lease
// is still held only when holder and epoch are both its own (its earlier
// write that landed but whose answer was lost, or a hand-back request);
// otherwise it is fenced (ErrFenced) and stops writing at once. A requester
// whose write conflicts re-reads and tries again (bounded). A Release and
// a Tick of the same host never write at once: Release waits for a Tick in
// flight, releases only the epoch held when it was called, and a Tick
// started while a Release waits writes nothing.
//
// The holder's own deadline runs on its boot clock, from the moment it
// sent the request whose answer it last read: the relay applied the save at
// or after that moment, so the relay's expiry is never earlier than this
// host's. Other hosts age a foreign lease by relay time (the answer's relay
// clock minus the record's save time).
//
// The lease reads the peer zone through Changes from a cursor it keeps in
// a small state file next to aoh.json (Persist), with the last lease record
// as stored (sealed) and a release still to retry (sealed); the file is
// bound to its zone and host. Sharing one pull of the zone with the journal
// consumer is Task 16's job. Deferred: the VoidAfter accessor the journal
// fence needs (Task 13), and keeping a held lease when its record comes
// sealed under a key epoch this host does not have yet (P5; today that is
// Unknown and drops the lease).
//
// Record text, host names and keys never reach a log or an error
// (TestFILES01_AOHLeaseLogsNoRecordText): Record's String hides its fields.
package lease

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/transport"
)

// TTL is the lease's life by relay time after its last save; Renew is the
// holder's renewal cadence (relay time); MaxSkew is the most this host's
// clock may differ from the relay's for it to take the lease.
const (
	TTL     = 10 * time.Minute
	Renew   = 60 * time.Second
	MaxSkew = 30 * time.Second
)

// StateFileName is the lease's state file (cursor and the last lease
// record, sealed), kept next to aoh.json.
const StateFileName = "aoh-lease.json"

// sleepSlack is how far the boot clock (which counts a sleep) may run
// ahead of Go's monotonic clock (which does not) before the host counts as
// having slept: during a request (the answer is Unknown) or since the last
// answer (not held until the next one).
const sleepSlack = 5 * time.Second

// writeTries bounds a release's or a hand-back request's retries on
// conflicts that leave it allowed to write.
const writeTries = 4

// Errors of Tick, Release and RequestHandback.
var (
	// ErrClockUnsynced: the lease is free but this host's clock is not
	// synchronised, or differs from the relay's by more than MaxSkew, so
	// it does not take it (status clock_unsynced; it only applies
	// journals).
	ErrClockUnsynced = errors.New("aoh lease: this host's clock is not synchronised with the relay's")
	// ErrFenced: this host held the lease and finds it no longer does
	// (another holder or epoch on the record, released by another, or
	// expired by relay time before its release); it stops writing at once
	// and treats rows written since its last renewal as never shipped.
	// Release on a host that does not hold the lease is ErrFenced too.
	ErrFenced = errors.New("aoh lease: this host no longer holds the lease")
	// ErrRefusedNotAdmitted: the lease is free but the hub is paused (no
	// paying phone: needs_relay), its vouch was revoked, or PayingWatch
	// has not answered yet, so it does not take it.
	ErrRefusedNotAdmitted = errors.New("aoh lease: the hub is not admitted on the relay")
	// ErrHandbackDeferred: the holder has not renewed for 2×Renew but its
	// lease has not expired; a request now would only extend it. Ask
	// again later: by TTL the lease is free to take.
	ErrHandbackDeferred = errors.New("aoh lease: the holder is quiet; ask for the lease again later")
	// ErrFormatNewer: the lease is free but its last writer runs a newer
	// journal format than this host (SetFormat), so it does not take it
	// (status format_mismatch on both hosts; spec §5). Updating this
	// host's build ends it.
	ErrFormatNewer = errors.New("aoh lease: the lease's last writer runs a newer journal format")
)

var (
	// errNoRelayTime: an answer without the relay's clock; the lease's
	// age is unknown, so nothing is decided on it.
	errNoRelayTime = errors.New("aoh lease: the relay's answer carries no relay time")
	// errSlept: the host slept while a request was in flight, so it
	// cannot tell when the relay answered; the answer counts as Unknown.
	errSlept = errors.New("aoh lease: this host slept while waiting for the relay's answer")
	// errStillConflicting: the release or request kept meeting new writes.
	errStillConflicting = errors.New("aoh lease: the lease record kept changing; try again")
)

// Record is the lease's plaintext inside its envelope (spec §6.1). Holder
// "" is a released lease. FinalSeq is keyed by writer host (spec §6.3
// "Layout"): the last batch seq that host shipped before the release or
// hand-back. LastWriter is the host that wrote it last as holder.
type Record struct {
	Holder            string            `json:"holder"`
	Epoch             uint64            `json:"epoch"`
	FinalSeq          map[string]uint64 `json:"final_seq,omitempty"`
	LastWriter        string            `json:"last_writer,omitempty"`
	HandbackRequested bool              `json:"handback_requested,omitempty"`
	// ReleasedForHandback: the release answered a hand-back request, so
	// its writer leaves the lease to the requester and takes it back only
	// after TTL (spec §6.2 step 3). An idle release (spec §6.1) is taken
	// back at the writer's next wake.
	ReleasedForHandback bool `json:"released_for_handback,omitempty"`
	// Format and Version are the newest journal format, and its binary
	// version, of the hosts that took, renewed or released the lease (spec
	// §5; SetFormat): a host rolled back to an older build that releases
	// keeps the newer stamp (stamp). A host does not take a lease whose
	// Format is newer than its own (ErrFormatNewer): it could not read the
	// holder's batches. Zero: written by a build before the field (format
	// 1). Limit: such a release re-saves the record through this build's
	// Record, so a field a newer format adds is dropped by it; a future
	// lease field must read its zero value as "not set".
	Format  int    `json:"format,omitempty"`
	Version string `json:"version,omitempty"`
}

// ReleaseReason is why Release gives the lease up.
type ReleaseReason int

const (
	// ReleaseIdle: a sleeping AOH's last write before it idles; it takes
	// the lease again at its next wake if nobody holds it.
	ReleaseIdle ReleaseReason = iota
	// ReleaseHandback: the answer to handback_requested; the requester
	// takes it, this host not before TTL.
	ReleaseHandback
)

// String hides the record's text (host names): FILES-01.
func (r Record) String() string { return fmt.Sprintf("lease.Record{epoch %d}", r.Epoch) }

// GoString is String, for %#v.
func (r Record) GoString() string { return r.String() }

func (r Record) clone() Record {
	r.FinalSeq = maps.Clone(r.FinalSeq)
	return r
}

// State is what Tick found.
type State int

// The states. Unknown is the zero value: the relay was not reachable, or
// its answer could not be read; it is never held.
const (
	Unknown State = iota
	Held
	HeldByOther
	Free
)

func (s State) String() string {
	switch s {
	case Held:
		return "held"
	case HeldByOther:
		return "held_by_other"
	case Free:
		return "free"
	default:
		return "unknown"
	}
}

// Keys is the workspace key ring the lease seals and opens its record with
// (peer.KeyStore): Current seals, KeyRing opens.
type Keys interface {
	peer.KeyRing
	Current() (peer.WorkspaceKey, bool)
}

// Lease is one host's view of the workspace's writer lease. Tick, Release,
// RequestHandback and Persist run one at a time; HeldNow, Record and
// SetAdmitted may be called from any goroutine.
type Lease struct {
	t     transport.Transport
	zone  string
	keys  Keys
	self  string
	clock ClockCheck

	wall func() time.Time              // host wall clock: only the MaxSkew check
	boot func() (time.Duration, error) // monotonic, counts sleep
	mono func() time.Duration          // monotonic, stops in sleep

	op         sync.Mutex // one relay exchange at a time; guards the fields below
	path       string     // the state file; "" keeps nothing
	stored     fileState  // what the state file holds
	pending    *Record    // a release that failed: epoch, final_seq, reason; retried by Tick
	pendingEnv []byte     // pending, sealed for the state file
	syncDir    func(string) error
	beforeOp   func() // test hook: Release, before it waits on op
	format     int    // this build's journal format; 0: not checked (SetFormat)
	version    string // this build's version, written with format

	mu        sync.Mutex
	admitted  bool
	releasing int           // Releases started: not held meanwhile
	idle      bool          // released idle in this process: no take until the next wake
	idleDrift time.Duration // boot − mono when idle was set: a sleep since shows as growth
	idleBase  bool          // idleDrift was read (the boot clock may have failed)
	idleSure  bool          // an idle release landed or is pending: idle stays until the next wake
	wakeGen   uint64        // wakes so far (Resume, a sleep seen): a Release's idle is of its generation only
	cursor    uint64        // the peer zone's change cursor
	rec       *Record       // the lease record as last read or written; nil: none
	env       []byte        // its envelope, sealed
	seq       uint64        // its RecordSeq
	savedAt   time.Time     // its relay save time; zero: unknown (expired)
	anchor    relayAnswer   // the answer rec, seq and savedAt came with
	fromFile  bool          // rec came from the state file, not from the relay since
	held      bool
	epoch     uint64
}

// relayAnswer is the relay's clock in an answer, this host's boot clock
// when it sent the request, and its two monotonic clocks when the answer
// arrived.
type relayAnswer struct {
	relayNow          time.Time
	bootSend, bootArr time.Duration
	monoArr           time.Duration
	ok                bool
}

// fileState is the state file: the zone cursor and the lease record as
// the relay stores it (sealed; no plain text on disk or in a log).
// Zone and Self bind it to its zone and host (hashed: no names on disk);
// Pending is a release still to retry, sealed like the record.
type fileState struct {
	Zone     string    `json:"zone"`
	Self     string    `json:"self"`
	Cursor   uint64    `json:"cursor"`
	Seq      uint64    `json:"seq,omitempty"`
	SavedAt  time.Time `json:"saved_at,omitzero"`
	Envelope []byte    `json:"envelope,omitempty"`
	Pending  []byte    `json:"release_pending,omitempty"`
}

func (f fileState) equal(g fileState) bool {
	return f.Zone == g.Zone && f.Self == g.Self && f.Cursor == g.Cursor && f.Seq == g.Seq &&
		f.SavedAt.Equal(g.SavedAt) && bytes.Equal(f.Envelope, g.Envelope) && bytes.Equal(f.Pending, g.Pending)
}

// bindID is how the state file names its zone and host.
func bindID(s string) string {
	sum := sha256.Sum256([]byte("aoh-lease-state\x00" + s))
	return hex.EncodeToString(sum[:])
}

// New is the lease in zone (transport.PeerZone of the workspace link) for
// host self (its device id; the holder name). It is not admitted until
// SetAdmitted(true), and keeps no state file until Persist.
func New(t transport.Transport, zone string, keys Keys, self string, clock ClockCheck) *Lease {
	born := time.Now()
	return &Lease{
		t: t, zone: zone, keys: keys, self: self, clock: clock,
		wall: time.Now, boot: bootClock, mono: func() time.Duration { return time.Since(born) },
		syncDir: syncDir,
	}
}

// SetFormat is this build's journal format and version: every take,
// renewal and release writes them on the record, and a take refuses a
// record whose Format is newer (ErrFormatNewer). Call it before the first
// Tick; without it nothing is checked or written.
func (l *Lease) SetFormat(format int, version string) {
	l.op.Lock()
	defer l.op.Unlock()
	l.format, l.version = format, version
}

// stamp writes this build's format on r (SetFormat), never over a newer
// one: a host restarted on an older build that retries the release its
// newer build left pending keeps the newer stamp, so no peer of the older
// format takes a lease whose journal the newer build wrote
// (TestAOHLeaseFormatRolledBackPendingReleaseKeepsStamp). A take starts
// from an empty record and a renewal runs only on a record not newer
// (Tick refuses that first), so only that release keeps a stamp. op held.
func (l *Lease) stamp(r *Record) {
	if l.format != 0 && l.format >= r.Format {
		r.Format, r.Version = l.format, l.version
	}
}

// Persist loads the state file at path (StateFileName next to aoh.json)
// and keeps it up to date from then on: the next read resumes from its
// cursor instead of paging the whole zone. Call it before the first Tick.
// A missing file is a first start; a damaged one, one of another zone or
// host, or a record no key opens, is logged (without its content) and read
// again from the start. A record from the file is never held on by itself:
// Tick holds again only once the relay accepts a renewal of it. A release
// the file keeps pending is retried by the next Tick.
func (l *Lease) Persist(path string) error {
	l.op.Lock()
	defer l.op.Unlock()
	l.path = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("aoh lease: reading the lease state: %w", err)
	}
	var fs fileState
	if err := json.Unmarshal(raw, &fs); err != nil {
		log.Printf("aoh lease: the lease state file is damaged; reading the zone from the start")
		return nil
	}
	if fs.Zone != bindID(l.zone) || fs.Self != bindID(l.self) {
		log.Printf("aoh lease: the lease state file belongs to another zone or host; reading the zone from the start")
		return nil
	}
	var rec, pending *Record
	for _, f := range []struct {
		env []byte
		to  **Record
	}{{fs.Envelope, &rec}, {fs.Pending, &pending}} {
		if len(f.env) == 0 {
			continue
		}
		r, err := l.open(f.env)
		if err != nil {
			log.Printf("aoh lease: the stored lease record cannot be read; reading the zone from the start")
			return nil
		}
		*f.to = &r
	}
	l.stored, l.pending, l.pendingEnv = fs, pending, fs.Pending
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cursor, l.rec, l.env, l.seq, l.savedAt, l.fromFile = fs.Cursor, rec, fs.Envelope, fs.Seq, fs.SavedAt, rec != nil
	return nil
}

// SetAdmitted says whether the hub may take the lease: the runner feeds it
// PayingWatch's answers (paying) and false while the hub is paused for any
// other reason (vouch_revoked). It never touches a lease already held.
func (l *Lease) SetAdmitted(ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.admitted = ok
}

// HeldNow says whether this host holds the lease now, and at which epoch:
// held as of the last relay answer, the record last read names this host
// and that epoch, no Release has started, and the deadline has not passed
// — the boot clock when the request of that answer was sent, plus what was
// left of the record's TTL by the answer's relay clock. The boot clock
// counts sleep, so a suspend never extends the deadline — a short one
// under sleepSlack included, which the sleep check lets through; a sleep
// longer than sleepSlack since the last answer is Unknown on top of that:
// not held until the next answer.
func (l *Lease) HeldNow() (epoch uint64, ok bool) {
	epoch, _, ok = l.HeldUntil()
	return epoch, ok
}

// HeldUntil is HeldNow with its deadline: the boot-clock reading (BootClock
// on this host, counting sleep) at which the lease runs out unless renewed.
// The host runner writes it into the held-status file other processes of
// this host read (they compare it with their own BootClock, never a wall
// clock). Zero and false when not held.
func (l *Lease) HeldUntil() (epoch uint64, deadline time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, r := l.anchor, l.rec
	if !l.held || l.releasing > 0 || r == nil || r.Holder != l.self || r.Epoch != l.epoch || l.savedAt.IsZero() || !a.ok {
		return 0, 0, false
	}
	boot, err := l.boot()
	if err != nil {
		return 0, 0, false
	}
	if (boot-a.bootArr)-(l.mono()-a.monoArr) > sleepSlack {
		return 0, 0, false
	}
	deadline = a.bootSend + l.savedAt.Add(TTL).Sub(a.relayNow)
	if boot >= deadline {
		return 0, 0, false
	}
	return l.epoch, deadline, true
}

// ExpiresAt is when the lease record as last read runs out (its save at
// relay time plus TTL), and whether one is known: what a host waiting to
// take the lease from a quiet holder waits until (Task 35's progress).
func (l *Lease) ExpiresAt() (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rec == nil || l.savedAt.IsZero() {
		return time.Time{}, false
	}
	return l.savedAt.Add(TTL), true
}

// Record is the lease record as last read or written, and whether there
// is one (Task 16 reads FinalSeq and HandbackRequested from it).
func (l *Lease) Record() (Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rec == nil {
		return Record{}, false
	}
	return l.rec.clone(), true
}

// freshLocked: the record is younger than TTL at relay time now; an
// unknown save time is expired. mu held.
func (l *Lease) freshLocked(now time.Time) bool {
	return l.rec != nil && !l.savedAt.IsZero() && now.Sub(l.savedAt) < TTL
}

// Tick reads the lease and acts on it: takes it when it is free or expired
// and this host is allowed to (clock synchronised and within MaxSkew of
// the relay, hub admitted, not its own fresh hand-back release), renews it when held
// and Renew old. Run it every few seconds; it writes at most once.
//
// Failure paths: the relay unreachable is Unknown (no take; a holder keeps
// HeldNow until its deadline, Decision 31); a save whose answer is lost,
// or arrives after a sleep, is Unknown, and the next Tick reads what
// landed; another holder where this host held is ErrFenced.
//
// A release that failed (relay unreachable, answer lost, host restarted
// meanwhile) is retried here, before anything else, instead of holding the
// lease again. While a Release waits for this Tick, and after an idle
// release until this host's next wake (Resume, or a sleep the boot and
// monotonic clocks show; a new process starts awake), the Tick writes
// nothing else; it still fences an epoch it finds taken over.
func (l *Lease) Tick(ctx context.Context) (State, error) {
	l.op.Lock()
	defer l.op.Unlock()
	l.wokeFromIdle()
	l.mu.Lock()
	releasing := l.releasing > 0
	l.mu.Unlock()
	if p := l.pending; p != nil && !releasing {
		if err := l.release(ctx, p.Epoch, p.FinalSeq, p.ReleasedForHandback); err != nil && !errors.Is(err, ErrFenced) {
			return Unknown, err
		} else if err != nil {
			return l.stateNow(), err
		}
		return Free, nil
	}
	if err := l.read(ctx); err != nil {
		return Unknown, err
	}
	l.mu.Lock()
	cur, seq, now := l.recLocked(), l.seq, l.anchor.relayNow
	age, fresh := now.Sub(l.savedAt), l.freshLocked(now)
	held, epoch, fromFile := l.held, l.epoch, l.fromFile
	readOnly := l.releasing > 0 || l.idle
	l.mu.Unlock()

	// epoch is the one this host holds, or is releasing (held is false
	// then): fencing goes by it.
	switch {
	case fresh && cur.Holder != "" && cur.Holder != l.self:
		if epoch != 0 {
			return HeldByOther, l.fence(epoch)
		}
		return HeldByOther, nil
	case fresh && cur.Holder == l.self:
		switch {
		case l.format != 0 && cur.Format > l.format:
			// Its own lease, last written by a newer build (a rollback):
			// it may not hold it on, nor stamp the older format over it.
			// Not held from here; the record is left to run out.
			l.setHeld(false, 0)
			return Free, ErrFormatNewer
		case epoch != 0 && cur.Epoch != epoch:
			return HeldByOther, l.fence(epoch)
		case readOnly:
			return Unknown, nil // a Release decides, or decided
		case !held && fromFile:
			// A restart, our own fresh record known only from the
			// file: held again only once the relay accepts its renewal.
			return l.renew(ctx, cur, seq, false)
		case !held:
			// Our own fresh record as the relay showed it: a take whose
			// answer was lost, or a restart that read it.
			l.setHeld(true, cur.Epoch)
			log.Printf("aoh lease: holding again at epoch %d", cur.Epoch)
			if age < Renew {
				return Held, nil
			}
		case age < Renew:
			return Held, nil
		}
		return l.renew(ctx, cur, seq, true)
	}
	// Free: absent, released or expired.
	if epoch != 0 {
		if cur == nil || cur.Holder != l.self || cur.Epoch != epoch {
			return Free, l.fence(epoch) // released or rewritten by another
		}
		l.setHeld(false, 0) // our own lease ran out
	}
	if readOnly {
		return Free, nil
	}
	if fresh && cur.LastWriter == l.self && cur.ReleasedForHandback {
		// Our own hand-back release (spec §6.2 step 3): the requester
		// takes it. Taken back only after TTL, if nobody did.
		return Free, nil
	}
	return l.take(ctx, cur, seq, now)
}

// Resume ends an idle release's hold-off: the runner calls it when the
// host wakes for work, and the next Tick may take the lease again.
func (l *Lease) Resume() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.idle, l.idleSure = false, false
	l.wakeGen++
}

// wokeFromIdle ends an idle release's hold-off when the boot clock has run
// ahead of the monotonic one by more than sleepSlack since: the host slept.
func (l *Lease) wokeFromIdle() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.idle {
		return
	}
	boot, err := l.boot()
	switch {
	case err != nil:
		// No reading: still idle.
	case !l.idleBase:
		// The first reading since an idle release taken without one is
		// its baseline, not a wake.
		l.idleDrift, l.idleBase = boot-l.mono(), true
	case boot-l.mono()-l.idleDrift > sleepSlack:
		l.idle, l.idleSure = false, false
		l.wakeGen++
	}
}

// stateNow is the state the record as last read or written shows for a
// host that does not hold it.
func (l *Lease) stateNow() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.freshLocked(l.anchor.relayNow) && l.rec.Holder != "" && l.rec.Holder != l.self {
		return HeldByOther
	}
	return Free
}

// take writes epoch + 1 with this host as holder, conditional on the seq
// read (absent: must not exist).
func (l *Lease) take(ctx context.Context, cur *Record, seq uint64, relayNow time.Time) (State, error) {
	l.mu.Lock()
	admitted := l.admitted
	l.mu.Unlock()
	if !admitted {
		return Free, ErrRefusedNotAdmitted
	}
	if !l.clock.Synced() {
		return Free, ErrClockUnsynced
	}
	if skew := l.wall().Sub(relayNow); skew > MaxSkew || skew < -MaxSkew {
		return Free, ErrClockUnsynced
	}
	if cur != nil && l.format != 0 && cur.Format > l.format {
		return Free, ErrFormatNewer
	}
	next := Record{Holder: l.self, Epoch: 1, LastWriter: l.self}
	l.stamp(&next)
	expect := transport.Expect{Mode: transport.ExpectAbsent}
	if cur != nil {
		next.Epoch, next.FinalSeq = cur.Epoch+1, maps.Clone(cur.FinalSeq)
		expect = transport.Expect{Mode: transport.ExpectSeq, Seq: seq}
	}
	conflict, err := l.save(ctx, next, expect)
	switch {
	case err != nil:
		return Unknown, fmt.Errorf("aoh lease: taking the lease: %w", err)
	case conflict == nil:
		l.setHeld(true, next.Epoch)
		log.Printf("aoh lease: taken at epoch %d", next.Epoch)
		return Held, nil
	case conflict.Holder == l.self && conflict.Epoch == next.Epoch && l.freshNow():
		l.setHeld(true, next.Epoch) // our take landed earlier; its answer was lost
		log.Printf("aoh lease: taken at epoch %d", next.Epoch)
		return Held, nil
	case conflict.Holder != "" && l.freshNow():
		return HeldByOther, nil // lost the race: write nothing more
	default:
		return Free, nil // changed under us; the next Tick reads it again
	}
}

// renew re-saves our own record as read, conditional on its seq. held:
// this host holds it (a lost race is ErrFenced); otherwise it is a
// restart's re-hold, which holds only on the relay's word (a lost race
// just leaves it not holding).
func (l *Lease) renew(ctx context.Context, cur *Record, seq uint64, held bool) (State, error) {
	next := cur.clone()
	l.stamp(&next)
	conflict, err := l.save(ctx, next, transport.Expect{Mode: transport.ExpectSeq, Seq: seq})
	switch {
	case err != nil:
		// The renewal may have landed: the next Tick reads it. HeldNow
		// keeps the deadline of the last answer read.
		return Unknown, fmt.Errorf("aoh lease: renewing the lease: %w", err)
	case conflict == nil, conflict.Holder == l.self && conflict.Epoch == cur.Epoch && l.freshNow():
		// Saved; or our renewal landed already, or a hand-back request.
		if !held {
			l.setHeld(true, cur.Epoch)
			log.Printf("aoh lease: holding again at epoch %d", cur.Epoch)
		}
		return Held, nil
	default:
		st := Free
		if conflict.Holder != "" && l.freshNow() {
			st = HeldByOther
		}
		if !held {
			return st, nil
		}
		return st, l.fence(cur.Epoch)
	}
}

// Release gives the lease up: holder none, last_writer this host,
// final_seq raised to finalSeq (each writer's entry to at least the value
// given; the rest kept), handback_requested cleared, released_for_handback
// set for ReleaseHandback or when the record carries handback_requested,
// epoch kept — the answer to a hand-back request and a sleeping AOH's last
// write. It releases the epoch held when it is called, and HeldNow is false
// from then on, before it waits for a Tick in flight. After ReleaseIdle
// this process takes the lease again only from its next wake (Resume, a
// sleep, a new process); a Tick queued behind the release already holds
// off.
//
// It is ErrFenced when this host does not hold the lease, holds another
// epoch by the time the Tick in flight is done, or the lease expired by
// relay time first (nothing is written then). ErrFenced also covers a
// release that landed but whose answer was lost when another host has
// taken the lease since: the caller treats ErrFenced after Release as
// "released or lost" — no more writes either way. A release that fails
// otherwise (relay unreachable, answer lost) is an error and stays
// pending, in memory and in the state file: the next Tick retries it
// (recognising one that had landed, and bringing it up to what the retry
// asks for) instead of holding the lease again, and so does a new Release.
func (l *Lease) Release(ctx context.Context, finalSeq map[string]uint64, reason ReleaseReason) error {
	l.mu.Lock()
	l.releasing++
	l.held = false
	epoch, gen := l.epoch, l.wakeGen
	setIdle := reason == ReleaseIdle && !l.idle
	if setIdle {
		l.idle, l.idleBase = true, false
		if boot, err := l.boot(); err == nil {
			l.idleDrift, l.idleBase = boot-l.mono(), true
		}
	}
	l.mu.Unlock()
	if l.beforeOp != nil {
		l.beforeOp()
	}
	// fenced ends this call without a write of its own: it takes back
	// the idle hold-off it set, unless an idle release (an overlapping
	// call, or a pending one) has landed or is pending since — that one
	// keeps it until the next wake.
	fenced := func() error {
		if setIdle {
			l.mu.Lock()
			if !l.idleSure && l.wakeGen == gen {
				l.idle = false
			}
			l.mu.Unlock()
		}
		return ErrFenced
	}
	defer func() {
		l.mu.Lock()
		l.releasing--
		l.mu.Unlock()
	}()
	l.op.Lock()
	defer l.op.Unlock()
	l.mu.Lock()
	same := l.epoch == epoch
	if same {
		l.held = false // a Tick that ran meanwhile may have renewed it
	}
	l.mu.Unlock()
	handback := reason == ReleaseHandback
	if p := l.pending; p != nil {
		if epoch == 0 {
			epoch = p.Epoch // a restart with a release pending
		}
		if p.Epoch == epoch {
			handback = handback || p.ReleasedForHandback
			merged := maps.Clone(p.FinalSeq)
			if merged == nil {
				merged = map[string]uint64{}
			}
			for w, s := range finalSeq {
				merged[w] = max(merged[w], s) // a retry never lowers an earlier ask
			}
			finalSeq = merged
		}
	}
	switch {
	case epoch == 0:
		return fenced()
	case !same:
		// The Tick in flight found epoch run out (and maybe took a new
		// one): this release's final_seq belongs to the old one only.
		log.Printf("aoh lease: fenced at epoch %d", epoch)
		return fenced()
	}
	err := l.release(ctx, epoch, finalSeq, handback)
	if reason == ReleaseIdle && !errors.Is(err, ErrFenced) {
		l.idleLanded(gen) // landed or pending
	}
	return err
}

// idleLanded keeps the idle hold-off of an idle release that landed or is
// pending, re-asserting it (with a new sleep baseline) if an overlapping
// call took it back meanwhile — unless the host woke since the release
// began (generation gen): the wake wins.
func (l *Lease) idleLanded(gen uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wakeGen != gen {
		return
	}
	if !l.idle {
		l.idle, l.idleBase = true, false
		if boot, err := l.boot(); err == nil {
			l.idleDrift, l.idleBase = boot-l.mono(), true
		}
	}
	l.idleSure = true
}

// release writes the release of epoch, kept pending until it lands or is
// fenced. op held.
func (l *Lease) release(ctx context.Context, epoch uint64, finalSeq map[string]uint64, handback bool) error {
	l.setPending(&Record{Epoch: epoch, FinalSeq: maps.Clone(finalSeq), ReleasedForHandback: handback})
	err := l.releaseOnce(ctx, epoch, finalSeq, handback)
	if err == nil || errors.Is(err, ErrFenced) {
		l.setPending(nil)
	}
	return err
}

func (l *Lease) releaseOnce(ctx context.Context, epoch uint64, finalSeq map[string]uint64, handback bool) error {
	if err := l.read(ctx); err != nil {
		return fmt.Errorf("aoh lease: releasing the lease: %w", err)
	}
	for range writeTries {
		l.mu.Lock()
		cur, seq, fresh := l.recLocked(), l.seq, l.freshLocked(l.anchor.relayNow)
		l.mu.Unlock()
		landed := cur != nil && cur.Holder == "" && cur.LastWriter == l.self && cur.Epoch == epoch
		switch {
		case landed && covers(cur, finalSeq, handback):
			l.setHeld(false, 0) // our release landed
			return nil
		case landed && fresh:
			// Our release landed with less than this retry asks for:
			// brought up to it below while nobody took the lease.
		case cur == nil || cur.Holder != l.self || cur.Epoch != epoch || !fresh:
			return l.fence(epoch)
		}
		next := cur.clone()
		next.Holder, next.LastWriter, next.HandbackRequested = "", l.self, false
		l.stamp(&next)
		next.ReleasedForHandback = handback || cur.HandbackRequested || (landed && cur.ReleasedForHandback)
		if len(finalSeq) > 0 && next.FinalSeq == nil {
			next.FinalSeq = map[string]uint64{}
		}
		for w, s := range finalSeq {
			next.FinalSeq[w] = max(next.FinalSeq[w], s)
		}
		conflict, err := l.save(ctx, next, transport.Expect{Mode: transport.ExpectSeq, Seq: seq})
		if err != nil {
			// Not known whether it landed: still not held, the epoch
			// kept and the release pending for the retry.
			return fmt.Errorf("aoh lease: releasing the lease: %w", err)
		}
		if conflict == nil {
			l.setHeld(false, 0)
			log.Printf("aoh lease: released at epoch %d", epoch)
			return nil
		}
		// A conflict: the loop reads the record it carries.
	}
	return errStillConflicting
}

// covers: a landed release carries at least finalSeq for every writer and
// the hand-back reason when one is asked for.
func covers(r *Record, finalSeq map[string]uint64, handback bool) bool {
	for w, s := range finalSeq {
		if r.FinalSeq[w] < s {
			return false
		}
	}
	return !handback || r.ReleasedForHandback
}

// RequestHandback asks the holder for the lease (handback_requested on its
// record, spec §6.2). It writes nothing when there is nothing to ask: no
// record, a released or expired one (the next Tick takes it), this host's
// own, or a flag already set. A holder that has not renewed for 2×Renew is
// ErrHandbackDeferred: the request's save refreshes the record's save
// time, so asking a holder that has gone quiet would only keep its lease
// alive longer.
func (l *Lease) RequestHandback(ctx context.Context) error {
	l.op.Lock()
	defer l.op.Unlock()
	if err := l.read(ctx); err != nil {
		return fmt.Errorf("aoh lease: requesting the lease: %w", err)
	}
	for range writeTries {
		l.mu.Lock()
		cur, seq, now := l.recLocked(), l.seq, l.anchor.relayNow
		fresh, age := l.freshLocked(now), now.Sub(l.savedAt)
		l.mu.Unlock()
		switch {
		case !fresh || cur.Holder == "" || cur.Holder == l.self || cur.HandbackRequested:
			return nil
		case age >= 2*Renew:
			return ErrHandbackDeferred
		case l.format != 0 && cur.Format > l.format:
			return ErrFormatNewer // checked on the record each try writes over
		}
		next := cur.clone()
		next.HandbackRequested = true
		conflict, err := l.save(ctx, next, transport.Expect{Mode: transport.ExpectSeq, Seq: seq})
		if err != nil {
			return fmt.Errorf("aoh lease: requesting the lease: %w", err)
		}
		if conflict == nil {
			return nil
		}
	}
	return errStillConflicting
}

// recLocked is a copy of the record (nil for none). mu held.
func (l *Lease) recLocked() *Record {
	if l.rec == nil {
		return nil
	}
	r := l.rec.clone()
	return &r
}

// freshNow: the record as last read or written is fresh at the last
// answer's relay time.
func (l *Lease) freshNow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.freshLocked(l.anchor.relayNow)
}

func (l *Lease) setHeld(held bool, epoch uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held, l.epoch = held, epoch
}

// fence drops a held lease and returns ErrFenced.
func (l *Lease) fence(epoch uint64) error {
	l.setHeld(false, 0)
	if l.pending != nil {
		l.pending, l.pendingEnv = nil, nil
		l.store()
	}
	log.Printf("aoh lease: fenced at epoch %d", epoch)
	return ErrFenced
}

// sent reads the boot and Go monotonic clocks before a request.
func (l *Lease) sent() (boot, mono time.Duration, err error) {
	boot, err = l.boot()
	return boot, l.mono(), err
}

// arrived anchors an answer's relay clock to the clocks of its request.
// A sleep while the request was in flight is errSlept: when the relay
// answered is unknown.
func (l *Lease) arrived(relayNow time.Time, bootSend, monoSend time.Duration) (relayAnswer, error) {
	if relayNow.IsZero() {
		return relayAnswer{}, errNoRelayTime
	}
	boot, err := l.boot()
	if err != nil {
		return relayAnswer{}, err
	}
	mono := l.mono()
	if (boot-bootSend)-(mono-monoSend) > sleepSlack {
		return relayAnswer{}, errSlept
	}
	return relayAnswer{relayNow: relayNow, bootSend: bootSend, bootArr: boot, monoArr: mono, ok: true}, nil
}

// read brings the lease record up to date from the peer zone's changes
// after the cursor (from the start on a first start and after an expired
// cursor) and anchors the relay's clock in the last page. On any error
// nothing is kept and the record and the anchor stay as they were; an
// unreadable record also drops a held lease (never held on a record this
// host cannot check).
func (l *Lease) read(ctx context.Context) error {
	l.mu.Lock()
	since, rec, env, seq, savedAt := l.cursor, l.recLocked(), l.env, l.seq, l.savedAt
	l.mu.Unlock()
	var got *transport.Stored
	gone, retried := false, false
	var b transport.Batch
	var bootSend, monoSend time.Duration
	for {
		var err error
		if bootSend, monoSend, err = l.sent(); err != nil {
			return err
		}
		b, err = l.t.Changes(ctx, l.zone, since)
		if errors.Is(err, transport.ErrTokenExpired) && since != 0 && !retried {
			since, retried, got, gone = 0, true, nil, true
			continue
		}
		if err != nil {
			return fmt.Errorf("aoh lease: reading the lease: %w", err)
		}
		if b.Reset {
			got, gone = nil, true
		}
		for i := range b.Changed {
			if b.Changed[i].Name == peer.LeaseName {
				got, gone = &b.Changed[i], false
			}
		}
		for _, n := range b.Deleted {
			if n == peer.LeaseName {
				got, gone = nil, true
			}
		}
		since = b.NewSeq
		if !b.More {
			break
		}
	}
	ans, err := l.arrived(b.RelayNow, bootSend, monoSend)
	if err != nil {
		return err
	}
	switch {
	case got != nil:
		r, err := l.open(got.Envelope)
		if err != nil {
			l.setHeld(false, 0)
			return err
		}
		rec, env, seq, savedAt = &r, got.Envelope, got.RecordSeq, got.SavedAt
	case gone:
		rec, env, seq, savedAt = nil, nil, 0, time.Time{}
	}
	l.mu.Lock()
	l.cursor, l.rec, l.env, l.seq, l.savedAt, l.anchor = since, rec, env, seq, savedAt, ans
	if got != nil || gone {
		l.fromFile = false
	}
	l.mu.Unlock()
	l.store()
	return nil
}

// open opens and decodes a stored lease record. A record of epoch 0
// ("null", "{}") is malformed: every lease write has an epoch of 1 or
// more. Its errors name no field.
func (l *Lease) open(envelope []byte) (Record, error) {
	plain, err := peer.Open(l.keys, peer.LeaseName, envelope)
	if err != nil {
		return Record{}, fmt.Errorf("aoh lease: opening the lease record: %w", err)
	}
	var r Record
	if err := json.Unmarshal(plain, &r); err != nil || r.Epoch == 0 {
		return Record{}, fmt.Errorf("aoh lease: decoding the lease record: %w", peer.ErrMalformed)
	}
	return r, nil
}

// save seals r and saves it with expect. It returns the conflicting record
// (opened) on a failed precondition, nil when saved; the record kept and
// the relay anchor follow the answer. A conflict with no current record is
// an empty Record (nothing there). A refusal, a transport error or an
// answer after a sleep is an error: the write may or may not have landed.
//
// A saved record's save time is taken as the answer's relay clock: the
// relay applied it at or before that, and at or after the request was
// sent, which is where HeldNow's deadline counts from.
func (l *Lease) save(ctx context.Context, r Record, expect transport.Expect) (*Record, error) {
	k, ok := l.keys.Current()
	if !ok {
		return nil, errors.New("aoh lease: no workspace key to seal the lease with")
	}
	plain, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("aoh lease: encoding the lease record: %w", err)
	}
	sealed, err := peer.SealRecord(k, l.zone, peer.LeaseName, plain)
	if err != nil {
		return nil, err
	}
	bootSend, monoSend, err := l.sent()
	if err != nil {
		return nil, err
	}
	outs, err := l.t.Save(ctx, []transport.SaveItem{{Record: sealed, Expect: expect}})
	if err != nil {
		return nil, err
	}
	if len(outs) != 1 {
		return nil, fmt.Errorf("aoh lease: %d outcomes for one save", len(outs))
	}
	o := outs[0]
	if o.Refused != nil {
		return nil, fmt.Errorf("aoh lease: save refused: %w", o.Refused)
	}
	ans, err := l.arrived(o.RelayNow, bootSend, monoSend)
	if err != nil {
		return nil, err
	}
	var cur *Record
	switch {
	case o.Saved:
		l.mu.Lock()
		l.rec, l.env, l.seq, l.savedAt, l.anchor = &r, sealed.Envelope(), o.RecordSeq, o.RelayNow, ans
		l.fromFile = false
		l.mu.Unlock()
	case o.Conflict == nil:
		l.mu.Lock()
		l.rec, l.env, l.seq, l.savedAt, l.anchor = nil, nil, 0, time.Time{}, ans
		l.fromFile = false
		l.mu.Unlock()
		cur = &Record{}
	default:
		c, err := l.open(o.Conflict.Envelope)
		if err != nil {
			l.setHeld(false, 0)
			return nil, err
		}
		l.mu.Lock()
		l.rec, l.env, l.seq, l.savedAt, l.anchor = &c, o.Conflict.Envelope, o.Conflict.RecordSeq, o.Conflict.SavedAt, ans
		l.fromFile = false
		l.mu.Unlock()
		cur = &c
	}
	l.store()
	return cur, nil
}

// setPending keeps (nil: drops) a release to retry and stores it. A
// pending release that cannot be sealed is kept in memory only. op held.
func (l *Lease) setPending(p *Record) {
	l.pending, l.pendingEnv = p, nil
	if p != nil {
		plain, err := json.Marshal(p)
		k, ok := l.keys.Current()
		if err == nil && ok {
			if sealed, err := peer.SealRecord(k, l.zone, peer.LeaseName, plain); err == nil {
				l.pendingEnv = sealed.Envelope()
			}
		}
	}
	l.store()
}

// store writes the cursor, the record as stored and a pending release to the state file when
// they changed (atomically, mode 0600). A failed write is logged and the
// lease goes on: the next start reads more of the zone. op held.
func (l *Lease) store() {
	if l.path == "" {
		return
	}
	l.mu.Lock()
	fs := fileState{
		Zone: bindID(l.zone), Self: bindID(l.self),
		Cursor: l.cursor, Seq: l.seq, SavedAt: l.savedAt, Envelope: l.env, Pending: l.pendingEnv,
	}
	l.mu.Unlock()
	if fs.equal(l.stored) {
		return
	}
	raw, err := json.Marshal(fs)
	if err == nil {
		err = fsutil.WriteFileAtomic(l.path, raw, 0o600)
	}
	if err == nil && fs.Pending != nil {
		// A pending release must survive a crash: the rename too.
		err = l.syncDir(filepath.Dir(l.path))
	}
	if err != nil {
		log.Printf("aoh lease: keeping the lease state: %v", err)
		return
	}
	l.stored = fs
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
