package slices

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"watchtower/internal/hub/logreason"
	"watchtower/internal/hub/platform"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay"
)

// Publishing cadence (spec §9, ask #735).
const (
	// Debounce is the trailing quiet time after the last PublishSoon.
	Debounce = 150 * time.Millisecond
	// MaxDebounceWait bounds a trailing debounce: a dirty kind is never held
	// longer, so continuous writes cannot hold publishing off. On the relay it
	// is also the whole window the kinds that are not urgent are collected in,
	// from the first one marked, to go out in one Save (batch.go).
	MaxDebounceWait = time.Second
	// FullDiffEvery is the backstop full diff over every kind (clock-driven
	// values and writes nothing reported).
	FullDiffEvery = 60 * time.Second
	// RelaySpacing is the hosted relay's minimum time between two writes of
	// one kind.
	RelaySpacing = 150 * time.Millisecond
	// CloudKitSpacing is CloudKit's (the battery rule #724, phase 3).
	CloudKitSpacing = 2 * time.Second
	// RetryFirst and RetryMax bound Run's retry of the kinds a cycle did not
	// finish (a failed save, a failed source, an epoch abort): 1 s doubling
	// to 10 s per kind, reset when that kind finishes — so a transient relay
	// failure delays an ask by seconds, never a full diff, and another
	// kind's success does not restart a failing kind's backoff.
	RetryFirst = time.Second
	RetryMax   = 10 * time.Second
	// RetryPermanentMax caps the backoff of a kind failing with a class a
	// retry rarely cures (record_too_large, unsupported_version): it
	// doubles on to 5 min instead of 10 s, so a stuck kind does not retry
	// and log every few seconds forever (#1761). hub_quota (but see
	// RetryQuotaMax) and entitlement_inactive are not: the zone frees as
	// records go, the owner may pay any minute.
	RetryPermanentMax = 5 * time.Minute
	// RetryQuotaMax caps the backoff of a kind (not an urgent one, nor the
	// heartbeat: RetryMax) refused for the hub's quota in a cycle that
	// batches: that cycle goes on past the refusal, so a full zone costs one
	// request per pending kind, not one per cycle.
	RetryQuotaMax = time.Minute
	// RetryRateLimitedMax caps the relay's retry_after_s after RATE_LIMITED,
	// which replaces the backoff for that failure (the alert pusher's cap).
	RetryRateLimitedMax = 60 * time.Second

	// pauseWriteGrace is how long a pause waits for a save or delete in
	// progress before it cancels it: a cancelled write's outcome is unknown.
	pauseWriteGrace = 10 * time.Second
)

// ErrNoKeys is returned while the hub has no epoch keys yet, so nothing is read or published
// (never in the clear).
var ErrNoKeys = errors.New("slices: no hub keys: nothing is published")

// errEpochMoved: a rotation committed while a kind was sealed; nothing of it
// is recorded and the cycle stops (the rotation wiped the hashes, so the next
// cycle reseals everything under the new epoch).
var errEpochMoved = errors.New("slices: epoch rotated mid-cycle")

// errGrantID: a device_grant item whose id is not a canonical device id.
var errGrantID = errors.New("slices: device_grant id is not an uppercase device id")

// ErrKeepPublished is what a Source's Items returns (wrapped) when it cannot
// tell its records now and nothing else must wait for them. The kind's
// published records stay as they are, neither saved nor deleted, and unlike
// any other error it is no failure (CycleReport.Kept): no retry before the
// next full diff, no stuck_since, and the first load goes on without the
// kind. For a side feature whose absence the phone can bear.
var ErrKeepPublished = errors.New("slices: the kind stays as published")

// Item is one record of a slice: ID makes the record name "<kind>-<ID>" (the
// heartbeat's is empty), Payload is the plain JSON (wire.Marshal), Notify the
// frame's notify level ("" for none), Asset and AssetPath an already sealed
// asset file and its descriptor, or nil and "". The publisher owns Payload
// once Items returned it.
type Item struct {
	ID      string
	Payload []byte
	// KeyboxTo: a device_grant's recipient, read with it (wire.Keybox.To).
	KeyboxTo  *ecdh.PublicKey
	Notify    string
	Asset     *secure.AssetDescriptor
	AssetPath string
	// Keep: the source could not build this record now (one of many failed
	// to read). The published record stays as it is — neither saved nor
	// deleted — and the kind counts as a failed source (CycleReport.Failed:
	// retried, its stuck_since runs, a key rotation waits for it) until the
	// record is rebuilt or gone. Payload is unused.
	Keep bool
	// ReadAt: when the read behind Payload began; zero = read in this Items
	// call. Not part of the payload or its hash.
	ReadAt time.Time
}

// Source computes one kind's whole current slice: a record missing from what
// Items returns is deleted from the zone. An Items error skips the kind for
// the cycle (nothing of it saved or deleted) and is a failure of the kind,
// except ErrKeepPublished.
type Source interface {
	Kind() Kind
	Items(ctx context.Context) ([]Item, error)
}

// NudgedSource is a Source told when its kind is about to be marked dirty,
// never by a full diff: a source that serves remembered items to the idle
// full diff forgets them here. hard is PublishNow's mark (an applied
// action's nudges: a known edit, publish it now); PublishSoon's is soft (the
// change watch marks every database kind on any commit, a republish). Nudged
// runs before the mark, so a cycle that takes the mark sees what Nudged did,
// on the caller's goroutine, outside the publisher's locks, and must not
// block.
type NudgedSource interface {
	Source
	Nudged(hard bool)
}

// Config wires a Publisher. Spacing 0 takes the transport's (RelaySpacing,
// CloudKitSpacing on a CloudKit transport); Clock defaults to time.Now and
// stamps pushed_at and the spacing rule; Linked (nil = always linked) says
// whether a phone is linked: without one only UnlinkedKinds are published.
type Config struct {
	Store     *state.Store
	Transport transport.Transport
	Sealer    *secure.Sealer
	DataZone  string
	Sources   []Source
	Spacing   time.Duration
	Clock     func() time.Time
	Linked    func() (bool, error)
	// OnError (nil = none) sees every failed cycle's error in Run (the
	// hub's relay-only rules re-read the account state on
	// ENTITLEMENT_INACTIVE).
	OnError func(error)
	// Latency (nil = none) takes a stamp per kind a cycle handled and per
	// record of it saved or found as published (internal/hub/measure), after
	// its state write committed; and one per unchanged re-read a source
	// reports (NoteRead).
	Latency SaveLatency
	// OnAlertSaved (nil = none) is called once per alert key, after its
	// first successful save, while the transport that save went to is the
	// hosted relay (the alert pusher's Enqueue, spec §12a). On CloudKit the
	// alert's signal record runs instead; a resave (a changed payload, a
	// rotation's reseal, a switch's full diff) never calls it. It runs on the
	// publisher's cycle and must not wait on a push.
	OnAlertSaved func(key string, fields secure.WorkAlertFields, savedAt time.Time)
	// OnSaved (nil = none) is called for every record a cycle saved, after
	// its state commit, with its kind, item id and the save's time; and with
	// unchanged true for every record the cycle read that was already
	// published as it is (no write). It is the session chat's open timing
	// line. It runs on the publisher's cycle, under cycleMu, so it must not
	// block nor call back into the publisher.
	OnSaved func(kind Kind, id string, at time.Time, unchanged bool)
	// OnFirstLoad (nil = none) is called when the first load's count is
	// taken, its Ready turns true or its Missing changes (FirstLoad has
	// them). It runs on the publisher's cycle, under cycleMu, so it must not
	// block nor call back into the publisher (FirstLoad alone is safe).
	OnFirstLoad func()
	// Away is the work-alert policy's owner-away input Resignal re-checks
	// (nil = always away; an error reads as away).
	Away platform.Away
}

// SaveLatency is the publisher's side of the latency samples
// (measure.Recorder): one handling of kind, or of its record item ("" = the
// kind as a whole), on transport (the one its write went to, else the current
// one), from a source read that began at readAt (a record's own, Item.ReadAt,
// when it has one), done at doneAt; wrote says whether a record was written
// (for a kind, a delete counts). It is called from the cycle and from NoteRead,
// so from more than one goroutine.
type SaveLatency interface {
	Handled(transport, kind, item string, readAt, doneAt time.Time, wrote bool)
}

// CycleReport is what one cycle did. Skipped names records not published
// this cycle and not hashed, so a later cycle retries them (oversized,
// unsealable, refused by the transport, an invalid id), and records whose
// delete the transport refused (still known, so retried too); not the records
// of a write refused whole as unavailable, which is a Stop. Deferred holds the
// kinds the spacing rule kept back, with the time they may be written.
// Failed lists the kinds whose source failed, or kept a record it could not
// rebuild (Item.Keep). Aborted is true when an epoch
// rotation or a pause stopped the cycle. Unfinished lists the kinds the cycle was given
// and did not finish — a failed source, a kind whose save or state write
// failed (the kinds after it still go, unless the failure is cycle-wide —
// the transport or the zone refused — or ctx ended: then they are left too), the kinds left by an abort, or
// every kind asked for when the link state could not be read; Run retries
// them. Errors holds each failed kind's error (nil when none failed), so
// Run backs each kind off by its own failure; Stop is the failure that ended
// the cycle early (cycle-wide, or ctx), by which Run backs off the kinds the
// cycle never tried. An epoch abort and a pause leave Stop nil.
type CycleReport struct {
	Saved, Deleted int
	Skipped        []string
	Deferred       map[Kind]time.Time
	Failed         []Kind
	Aborted        bool
	Unfinished     []Kind
	Errors         map[Kind]error
	Stop           error
	stopped        []Kind // the kinds Stop left unsaved
	batched        bool   // the cycle's changed records may share a Save
	// FirstRefused names the first record of the write that ended the cycle
	// by refusing every record as unavailable; "" for any other cycle.
	FirstRefused string
	// Joined is the kinds a PublishNow brought into the cycle after it
	// began (not among the kinds it was asked for).
	Joined []Kind
	// Kept is the kinds left as published (ErrKeepPublished): not failed,
	// and nothing of them was published either.
	Kept []Kind
	// paused: Aborted by a pause, so the unfinished kinds without a failure
	// of their own wait for Resume's full diff, not for a retry.
	paused bool
	// pastRetryStarted is each kind the cycle started (read its source)
	// with the past-retry mark it held then: Run clears those marks only.
	pastRetryStarted map[Kind]uint64
}

// firstRefused is FirstRefused for the cycle's failure line (FILES-01: a
// record name is a kind and an id, as in warnOnce).
func (rep CycleReport) firstRefused() string {
	if rep.FirstRefused == "" {
		return ""
	}
	return "; first refused: record " + rep.FirstRefused
}

// Publisher is the slice publisher. PublishSoon is safe from any goroutine;
// cycles run one at a time, and a kind's Items and the Save of what it
// returned run inside one cycle (under cycleMu): a source may remove an
// asset file it returned before at its next Items call (the stale
// meeting_transcript assets), which so never overlaps that file's upload.
type Publisher struct {
	c       Config
	spacing time.Duration
	clock   func() time.Time
	wake    chan struct{}
	// mono and timer are Run's time (the debounce, the full diff, the
	// retries); a test replaces them with a fake clock.
	mono  func() time.Time
	timer func(d time.Duration) (<-chan time.Time, func())
	// graceTimer is the wait of a pause for a write in progress
	// (pauseWriteGrace), apart from timer: PauseFor runs beside Run, so its
	// timer is not one of Run's sleeps. A test replaces it.
	graceTimer func(d time.Duration) (<-chan time.Time, func())

	// cycleBlocked, set by tests only, runs when a Cycle finds another one
	// in progress, before it waits for it.
	cycleBlocked func()

	cycleMu sync.Mutex // one cycle at a time; guards the fields below
	// lastWrite is when each kind last saved or deleted a record.
	lastWrite map[Kind]time.Time
	// alone is the kinds whose last Save (their own, or a batch with them)
	// failed with ErrUnavailable or the hub's quota, the longest ago first.
	// Until saved each goes on its own after the batch, in this order, so
	// that one whose content always fails holds no other back for ever.
	alone []Kind
	// warned is record name → payload hash of the last skip logged, so a
	// stuck record logs once per payload.
	warned map[string]string
	// unlinkedSeen: a cycle saw no phone linked and no cycle has completed
	// since one is.
	// It is set while Run is held too (noteLinkWhileHeld).
	unlinkedSeen bool

	mu     sync.Mutex      // guards the dirty set, the pause and lastPublish
	paused bool            // a hold: no cycle runs, the dirty set waits
	holds  map[string]bool // the PauseFor reasons held
	// running is the cycle a pause can end (nil: none runs). Cycle sets and
	// clears it, PauseFor reads it.
	running    *runningCycle
	resumed    bool          // Resume: Run's next step is one full diff
	dirty      map[Kind]bool // PublishSoon's kinds, due after the debounce
	firstDirty time.Time     // monotonic, first PublishSoon of the dirty set
	lastDirty  time.Time     // monotonic, latest PublishSoon
	batch      map[Kind]bool // PublishSoon's kinds collected for one relay Save, due MaxDebounceWait after batchFirst
	batchFirst time.Time     // monotonic, first PublishSoon of the batch set
	nowDirty   map[Kind]bool // PublishNow's kinds, due at once
	// pastRetry is PublishPastRetry's kinds, each with its mark's sequence
	// number (pastRetrySeq): Run drops their own retry hold and keeps the
	// mark until a cycle tried the kind (clearPastRetry).
	pastRetry    map[Kind]uint64
	pastRetrySeq uint64
	// pastRetryHook, when set (tests only, before Run), runs between Run's
	// read of the past-retry marks and its take of the dirty kinds.
	pastRetryHook func()
	// runHeld is Run's held map (monotonic time each deferred or retried
	// kind may go) while it runs a cycle: Cycle's mid-cycle take of a
	// PublishNow honours it. Nil unless Run is in, or waiting for, a cycle.
	runHeld map[Kind]time.Time
	// runRetry is the kinds of runHeld that wait out a retry, not their
	// spacing: a newly linked cycle leaves them out.
	runRetry map[Kind]bool
	// runSolo is the kinds Run asks a cycle to save on their own, ahead of
	// the batch: PublishNow's.
	runSolo     map[Kind]bool
	lastPublish time.Time
	// stuck is each kind whose last attempt did not go through whole, from
	// its first such attempt (stuck.go, the heartbeat's stuck_since).
	stuck map[Kind]time.Time
	// failLog rate-limits the cycle and source failure lines.
	failLog *logreason.Limiter
	// resignal holds the alert keys Resignal asked to signal on CloudKit,
	// kept until a cycle saved the alert with its signal or found it gone.
	resignal map[string]bool
	// fill is the first load's state; Cycle alone writes it (first_load.go).
	fill fillState

	// repEpoch is the epoch the last publish read (0 before the first) and
	// rep the rotation republish being counted (nil for none); both under
	// cycleMu (republish.go).
	repEpoch uint32
	rep      *republish
}

// NewPublisher builds a Publisher over c.
func NewPublisher(c Config) *Publisher {
	if c.Clock == nil {
		c.Clock = time.Now
	}
	spacing := c.Spacing
	if spacing <= 0 {
		spacing = RelaySpacing
		if c.Transport != nil && c.Transport.Kind() == transport.KindCloudKit {
			spacing = CloudKitSpacing
		}
	}
	for _, s := range c.Sources {
		if !slices.Contains(AllKinds, s.Kind()) {
			log.Printf("hub slices: source of unknown kind %s is never published", s.Kind())
		}
	}
	p := &Publisher{
		c: c, spacing: spacing, clock: c.Clock, wake: make(chan struct{}, 1), mono: time.Now, timer: realTimer,
		graceTimer: realTimer,
		lastWrite:  map[Kind]time.Time{}, warned: map[string]string{}, dirty: map[Kind]bool{}, batch: map[Kind]bool{}, nowDirty: map[Kind]bool{}, resignal: map[string]bool{},
	}
	// A failing cycle or source repeats every few seconds: its line reaches
	// the log once per logreason.RepeatEvery (#1873), on Run's clock.
	p.failLog = logreason.NewLimiter(logreason.RepeatEvery, func() time.Time { return p.mono() })
	return p
}

func realTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// PublishSoon marks kinds dirty: Run diffs them Debounce after the last call,
// and never later than MaxDebounceWait after the first one of the burst. On
// the relay that is the urgent kinds only: the others wait MaxDebounceWait
// from the first of them marked, so that one Save carries them all. Neither
// set moves the other's time.
func (p *Publisher) PublishSoon(kinds ...Kind) {
	if len(kinds) == 0 {
		return
	}
	p.tellNudged(kinds, false)
	now := p.mono()
	batches := p.transportKind() == transport.KindRelay
	p.mu.Lock()
	for _, k := range kinds {
		switch {
		case p.nowDirty[k]:
		case batches && !slices.Contains(UrgentKinds, k):
			if len(p.batch) == 0 {
				p.batchFirst = now
			}
			p.batch[k] = true
		default:
			if len(p.dirty) == 0 {
				p.firstDirty = now
			}
			p.dirty[k] = true
			p.lastDirty = now
		}
	}
	p.mu.Unlock()
	p.poke()
}

// DirtyForTest reports whether k waits for a publish (PublishSoon or
// PublishNow marked it and no cycle has diffed it since). A test seam: no
// production code reads it, and none may decide on a publish by it.
func (p *Publisher) DirtyForTest(k Kind) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dirty[k] || p.batch[k] || p.nowDirty[k]
}

// PublishPastRetry is PublishNow for a change that must reach the phone
// even while a kind waits out a failure's retry (a revoked grant: the
// records it covered go on the next cycle): Run drops the kinds' own
// retry holds and backoffs, and the kinds stay marked until a cycle tried
// them. Spacing holds and the relay's retry_after_s stay.
func (p *Publisher) PublishPastRetry(kinds ...Kind) {
	if len(kinds) == 0 {
		return
	}
	p.mu.Lock()
	if p.pastRetry == nil {
		p.pastRetry = map[Kind]uint64{}
	}
	for _, k := range kinds {
		p.pastRetrySeq++
		p.pastRetry[k] = p.pastRetrySeq
	}
	p.mu.Unlock()
	p.PublishNow(kinds...)
}

// pastRetryMarks is a copy of PublishPastRetry's marks; they stay set.
func (p *Publisher) pastRetryMarks() map[Kind]uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.pastRetry)
}

// startPastRetry notes, as a cycle starts kind k, the past-retry mark k
// holds (none: nothing to note).
func (p *Publisher) startPastRetry(k Kind, rep *CycleReport) {
	p.mu.Lock()
	seq, ok := p.pastRetry[k]
	p.mu.Unlock()
	if !ok {
		return
	}
	if rep.pastRetryStarted == nil {
		rep.pastRetryStarted = map[Kind]uint64{}
	}
	rep.pastRetryStarted[k] = seq
}

// clearPastRetry clears the marks a cycle started, unless a
// PublishPastRetry marked the kind again since it started.
func (p *Publisher) clearPastRetry(started map[Kind]uint64) {
	if len(started) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, seq := range started {
		if p.pastRetry[k] == seq {
			delete(p.pastRetry, k)
		}
	}
}

// PublishNow marks kinds dirty for an applied phone action: they are due at
// once instead of after the debounce, so a steady stream of actions is not
// held to MaxDebounceWait; kinds PublishSoon marked keep their debounce.
// Bursts still coalesce: a kind written less than the spacing ago, or
// waiting out a failed save's retry, goes only when that time comes, so each
// kind is saved at most once per spacing.
func (p *Publisher) PublishNow(kinds ...Kind) {
	if len(kinds) == 0 {
		return
	}
	p.tellNudged(kinds, true)
	p.mu.Lock()
	for _, k := range kinds {
		p.nowDirty[k] = true
		delete(p.dirty, k)
		delete(p.batch, k)
	}
	p.mu.Unlock()
	p.poke()
}

// tellNudged tells each NudgedSource of kinds that its kind is being marked
// (hard: PublishNow's). It runs before the mark and outside p.mu.
func (p *Publisher) tellNudged(kinds []Kind, hard bool) {
	for _, s := range p.c.Sources {
		if n, ok := s.(NudgedSource); ok && slices.Contains(kinds, s.Kind()) {
			n.Nudged(hard)
		}
	}
}

// setHolds hands Cycle a copy of Run's held map (nil clears it).
func (p *Publisher) setHolds(held map[Kind]time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runHeld = maps.Clone(held)
}

// setRetryHolds hands Cycle the kinds of held that wait out a retry
// (retrying may name kinds whose hold is over); nil clears it.
func (p *Publisher) setRetryHolds(held map[Kind]time.Time, retrying map[Kind]bool) {
	out := map[Kind]bool{}
	for k := range held {
		if retrying[k] {
			out[k] = true
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runRetry = out
}

// setSolo hands Cycle a copy of the kinds Run asks to save on their own (nil
// clears it).
func (p *Publisher) setSolo(solo map[Kind]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runSolo = maps.Clone(solo)
}

// poke wakes Run.
func (p *Publisher) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Pause stops publishing (spec §7.3, a headless hub with no paying phone):
// no cycle runs until Resume, and the kinds marked meanwhile stay dirty. It
// ends a cycle already running and returns once that has ended (PauseFor), so
// the publisher sends nothing after it. Pause and Resume hold and release the
// admission gate's own reason ("") of PauseFor/ResumeFor.
func (p *Publisher) Pause() { p.PauseFor("") }

// Resume ends a Pause: Run's next step is one full diff, which covers what
// changed during the pause. A Resume without a Pause does nothing.
func (p *Publisher) Resume() { p.ResumeFor("") }

// PauseFor holds the publisher for reason. Holds are a set: it runs again
// only once every reason was released, so one pauser (the transport switch)
// never lifts another's (the admission gate). A cycle already running ends:
// its reads are cancelled at once, and the one Save or Delete call in progress
// has pauseWriteGrace to send all its requests (its chunks, the relay's asset
// uploads; an alert's signals too), answer and be recorded before it is
// cancelled, unrecorded as a whole even if some chunks landed. PauseFor
// returns once the cycle has ended; only a source or transport call that
// ignores its context holds it longer. A cancelled write's outcome is unknown:
// it may have reached the zone, and the CloudKit bridge, which has no cancel,
// may still finish it after PauseFor returned.
func (p *Publisher) PauseFor(reason string) {
	p.mu.Lock()
	if p.holds == nil {
		p.holds = map[string]bool{}
	}
	p.holds[reason] = true
	p.paused = true
	run := p.running
	if run != nil {
		run.cancelReads() // under mu: whoever sees the hold sees the reads cancelled
	}
	p.mu.Unlock()
	if run != nil {
		fired, stop := p.graceTimer(pauseWriteGrace)
		select {
		case <-run.ended:
		case <-fired:
			run.cancelWrites()
		}
		stop()
	}
	p.cycleMu.Lock()
	p.cycleMu.Unlock() //nolint:staticcheck // SA2001: only waits for the running cycle
}

// ResumeFor releases reason's hold; the last release resumes with one full
// diff. When the transport changed while paused (a switch), every retry
// backoff is dropped: a kind that failed on the old transport goes at once
// (spacing holds stay). Releasing a reason that holds nothing does nothing.
func (p *Publisher) ResumeFor(reason string) {
	p.mu.Lock()
	if !p.holds[reason] {
		p.mu.Unlock()
		return
	}
	delete(p.holds, reason)
	if len(p.holds) > 0 {
		p.mu.Unlock()
		return
	}
	p.paused, p.resumed = false, true
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// pauseState reads the pause and takes a pending Resume's full diff.
func (p *Publisher) pauseState() (paused, resumed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	paused, resumed = p.paused, p.resumed
	p.resumed = false
	return paused, resumed
}

// LastPublishAt is the end of the last completed cycle (the heartbeat's
// last_publish_at); ok is false before the first.
func (p *Publisher) LastPublishAt() (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastPublish, !p.lastPublish.IsZero()
}

// dirtyDue is when the next dirty kinds are due: at once with a PublishNow
// kind, else the earlier of the debounce's and the batch window's; ok is false
// when nothing is dirty.
func (p *Publisher) dirtyDue(now time.Time) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.nowDirty) > 0 {
		return now, true
	}
	due, ok := p.debounceDueLocked()
	if at, batch := p.batchDueLocked(); batch && (!ok || at.Before(due)) {
		return at, true
	}
	return due, ok
}

// batchDueLocked is the end of the relay batch's window, fixed at its first
// mark.
func (p *Publisher) batchDueLocked() (time.Time, bool) {
	return p.batchFirst.Add(MaxDebounceWait), len(p.batch) > 0
}

func (p *Publisher) debounceDueLocked() (time.Time, bool) {
	if len(p.dirty) == 0 {
		return time.Time{}, false
	}
	due := p.lastDirty.Add(Debounce)
	if limit := p.firstDirty.Add(MaxDebounceWait); limit.Before(due) {
		due = limit
	}
	return due, true
}

// takeDue empties and returns the dirty kinds due at now: PublishNow's (nudged
// too), PublishSoon's once their debounce is over, and the relay batch's once
// its window is.
func (p *Publisher) takeDue(now time.Time) (due, nudged []Kind) {
	p.mu.Lock()
	defer p.mu.Unlock()
	nudged = slices.Collect(maps.Keys(p.nowDirty))
	clear(p.nowDirty)
	due = slices.Clone(nudged)
	if at, ok := p.debounceDueLocked(); ok && !now.Before(at) {
		due = slices.AppendSeq(due, maps.Keys(p.dirty))
		clear(p.dirty)
	}
	if at, ok := p.batchDueLocked(); ok && !now.Before(at) {
		due = slices.AppendSeq(due, maps.Keys(p.batch))
		clear(p.batch)
	}
	return due, nudged
}

// joinable says whether a cycle may take k mid-cycle: without a linked
// phone only the unlinked kinds are published.
func joinable(linked bool, k Kind) bool {
	return linked || slices.Contains(UnlinkedKinds, k)
}

// takeNowDuring takes, between two kinds of a running cycle, the kinds
// PublishNow marked since the cycle began that the cycle has not tried
// (done) and Run holds no longer (backoff, spacing: those wait for their
// time as always). take says whether the cycle may publish a kind at all
// (the link state); kinds it refuses stay marked for Run.
func (p *Publisher) takeNowDuring(done []Kind, take func(Kind) bool) []Kind {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.nowDirty) == 0 {
		return nil
	}
	now := p.mono()
	var out []Kind
	for _, k := range publishOrder {
		if !p.nowDirty[k] || slices.Contains(done, k) || !take(k) || len(p.sourcesOf(k)) == 0 {
			continue
		}
		if at, ok := p.runHeld[k]; ok && now.Before(at) {
			continue
		}
		delete(p.nowDirty, k)
		out = append(out, k)
	}
	return out
}

// takeDirty empties every dirty set (a full diff covers them); nudged is
// PublishNow's kinds.
func (p *Publisher) takeDirty() (nudged []Kind) {
	p.mu.Lock()
	defer p.mu.Unlock()
	nudged = slices.Collect(maps.Keys(p.nowDirty))
	clear(p.dirty)
	clear(p.batch)
	clear(p.nowDirty)
	return nudged
}

// fullKinds is what a full diff at now covers: nil (every kind) unless some
// kind is held past now, else every kind with a source but those, which keep
// their time. Holds that have run out are dropped.
func (p *Publisher) fullKinds(now time.Time, held map[Kind]time.Time) []Kind {
	waiting := false
	for k, at := range held {
		if now.Before(at) {
			waiting = true
		} else {
			delete(held, k)
		}
	}
	if !waiting {
		return nil
	}
	out := []Kind{}
	for _, k := range p.sourceKinds() {
		if _, ok := held[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// retryWait is how long a kind a failed cycle left waits: the relay's
// retry_after_s after RATE_LIMITED (RetryFirst without one, at most
// RetryRateLimitedMax), else the kind's backoff, doubled from RetryFirst to
// RetryMax (RetryPermanentMax for a permanent class).
func retryWait(err error, backoff *time.Duration) time.Duration {
	limit := RetryMax
	if permanentFailure(err) {
		limit = RetryPermanentMax
	}
	return retryWaitUpTo(err, backoff, limit)
}

// retryWaitUpTo is retryWait with the backoff's cap given.
func retryWaitUpTo(err error, backoff *time.Duration, limit time.Duration) time.Duration {
	if errors.Is(err, transport.ErrRateLimited) {
		d := relay.RetryAfter(err)
		if d <= 0 {
			d = RetryFirst
		}
		return min(d, RetryRateLimitedMax)
	}
	*backoff = min(max(*backoff*2, RetryFirst), limit)
	return *backoff
}

// retried is the unfinished kinds that wait for a retry: not those a pause cut
// off, which Resume's full diff covers at once.
func (rep CycleReport) retried() []Kind {
	if !rep.paused {
		return rep.Unfinished
	}
	var out []Kind
	for _, k := range rep.Unfinished {
		if rep.Errors[k] != nil || slices.Contains(rep.Failed, k) {
			out = append(out, k)
		}
	}
	return out
}

// retryWaitOf is retryWait for kind k of the cycle, with RetryQuotaMax where
// it applies.
func (rep CycleReport) retryWaitOf(k Kind, err error, backoff *time.Duration) time.Duration {
	if rep.batched && errors.Is(err, transport.ErrHubQuota) && k != KindHeartbeat && !slices.Contains(UrgentKinds, k) {
		return retryWaitUpTo(err, backoff, RetryQuotaMax)
	}
	return retryWait(err, backoff)
}

// earliest is the first of t and the times of held.
func earliest(t time.Time, held map[Kind]time.Time) time.Time {
	for _, at := range held {
		if at.Before(t) {
			t = at
		}
	}
	return t
}

// retryErr is the failure unfinished kind k backs off by, err being the
// cycle's error: its own failure; for a kind the cycle never tried or
// read and did not save, what stopped it (not every kind's joined errors: an earlier kind's
// record_too_large is not its class); nil (the plain backoff) for a failed
// source or an epoch abort.
func (rep CycleReport) retryErr(k Kind, err error) error {
	switch e, ok := rep.Errors[k]; {
	case ok:
		return e
	case slices.Contains(rep.stopped, k):
		return rep.Stop
	case slices.Contains(rep.Failed, k):
		return nil
	case rep.Stop != nil:
		return rep.Stop
	case rep.Aborted:
		return nil
	}
	return err // the link state could not be read
}

// cycleWide: err refuses the transport or the data zone as a whole, so a
// cycle stops at it instead of trying every later kind. The relay's own
// failure of an op (relay.ErrRelayInternal) is not: it answers that for one
// op that throws too, so the other kinds still go (#1872).
func cycleWide(err error) bool {
	if errors.Is(err, relay.ErrRelayInternal) {
		return false
	}
	for _, e := range []error{transport.ErrUnavailable, transport.ErrHubQuota, transport.ErrRateLimited, transport.ErrForbidden,
		transport.ErrNotVouched, transport.ErrUnsupportedVersion, transport.ErrEntitlementInactive} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// permanentFailure: err is a class a quick retry does not cure.
func permanentFailure(err error) bool {
	for _, e := range []error{transport.ErrRecordTooLarge, transport.ErrUnsupportedVersion} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// noteCycleFailure logs a failed cycle and reports it to OnError. The log
// line is keyed by the reason alone: the kinds retried vary from cycle to
// cycle through one outage (#1873). A write refused whole has a key of its
// own, so that a failed call's line does not hold back the record it names.
func (p *Publisher) noteCycleFailure(rep CycleReport, err error) {
	why := logreason.With(errClass(err), err)
	key := "cycle " + why
	if rep.FirstRefused != "" {
		key += " refused whole"
	}
	p.failLog.Keyed(key, fmt.Sprintf("hub slices: publish cycle failed (%s)%s; kinds retried: %s", why, rep.firstRefused(), kindList(rep.retried())))
	if p.c.OnError != nil {
		p.c.OnError(err)
	}
}

// Run publishes until ctx ends (it returns ctx.Err()): a full cycle at once
// and every FullDiffEvery, the dirty kinds after their debounce, the kinds
// the spacing rule deferred once it allows them, and the kinds a cycle did
// not finish after a bounded backoff (RetryFirst doubling to RetryMax; the
// relay's retry_after_s after RATE_LIMITED). A kind held for its spacing or
// a retry waits for that time whatever marks it: a nudge, the periodic full
// diff and Resume's full diff alike cover only the kinds not held.
func (p *Publisher) Run(ctx context.Context) error {
	held := map[Kind]time.Time{}        // monotonic time each deferred or retried kind may go
	backoff := map[Kind]time.Duration{} // each failing kind's own backoff
	retrying := map[Kind]bool{}         // kinds whose held time is a retry, not their spacing
	rateLimited := map[Kind]bool{}      // of retrying, those the relay's RATE_LIMITED holds
	applied := map[Kind]uint64{}        // the past-retry mark each kind's holds were dropped for
	solo := map[Kind]bool{}             // PublishNow's kinds until a cycle tried to save them: never held behind the batch
	var retryOn transport.Kind          // the transport the retries above failed on
	nextFull := p.mono()
	for {
		now := p.mono()
		paused, resumed := p.pauseState()
		if paused {
			// Nothing goes out; a PublishSoon's or a Resume's wake, or the
			// full-diff period, brings Run back here. No cycle runs, so the
			// link state is looked at here.
			p.noteLinkWhileHeld()
			fired, stop := p.timer(FullDiffEvery)
			select {
			case <-ctx.Done():
				stop()
				return ctx.Err()
			case <-p.wake:
			case <-fired:
			}
			stop()
			continue
		}
		if resumed {
			nextFull = now
			// After a transport switch a kind backed off on the old
			// transport is tried on the new one at once; spacing holds stay
			// (they guard the phone, not the transport). A resume on the
			// same transport keeps its retries (the relay's retry_after_s).
			if k := p.transportKind(); k != retryOn {
				for k := range retrying {
					delete(held, k)
				}
				clear(retrying)
				clear(backoff)
				retryOn = k
			}
		}
		// A past-retry mark drops the kind's own backoff and retry hold,
		// never the relay's retry_after_s; the marked kind goes once nothing
		// holds it. Each mark drops them once: a cycle that fails before it
		// starts the kind (the link state unreadable) keeps the mark and
		// backs off like any failure, rather than going again at once.
		marks := p.pastRetryMarks()
		for k := range applied {
			if _, ok := marks[k]; !ok {
				delete(applied, k)
			}
		}
		for k, seq := range marks {
			solo[k] = true
			if applied[k] == seq {
				continue
			}
			applied[k] = seq
			delete(backoff, k)
			if retrying[k] && !rateLimited[k] {
				delete(held, k)
				delete(retrying, k)
				delete(backoff, k)
			}
		}
		if p.pastRetryHook != nil {
			p.pastRetryHook()
		}
		var (
			kinds, due, nudged []Kind
			full               = !now.Before(nextFull)
		)
		if full {
			nudged = p.takeDirty()
			kinds = p.fullKinds(now, held)
			nextFull = now.Add(FullDiffEvery)
		} else {
			due, nudged = p.takeDue(now)
			for _, k := range due {
				// A kind held for its spacing or a retry goes at that time
				// (it reads the latest state then), never earlier.
				if at, ok := held[k]; !ok || !now.Before(at) {
					kinds = append(kinds, k)
				}
			}
			for k, at := range held {
				if !now.Before(at) {
					if !slices.Contains(kinds, k) {
						kinds = append(kinds, k)
					}
					delete(held, k)
				}
			}
			// A marked kind whose dirty mark an earlier take spent while
			// its retry still held it goes now.
			for k := range marks {
				if _, ok := held[k]; !ok && !slices.Contains(kinds, k) {
					kinds = append(kinds, k)
				}
			}
		}
		for _, k := range nudged {
			solo[k] = true
		}
		if (full && kinds == nil) || len(kinds) > 0 {
			p.setHolds(held)
			p.setRetryHolds(held, retrying)
			// Read before the cycle: a pause that ends it lets the switcher
			// swap the transport before Run is back here, and the retries
			// below belong to the transport the cycle ran on.
			ranOn := p.transportKind()
			p.setSolo(solo)
			rep, err := p.Cycle(ctx, kinds)
			p.setSolo(nil)
			p.setHolds(nil)
			p.setRetryHolds(nil, nil)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				p.noteCycleFailure(rep, err)
			}
			after := p.mono()
			clockNow := p.clock()
			retryOn = ranOn
			// A kind a PublishNow brought in mid-cycle is settled like the
			// kinds asked for: its expired hold and retry are spent (before
			// a spacing deferral installs its new hold).
			for _, k := range rep.Joined {
				delete(held, k)
				delete(retrying, k)
				solo[k] = true
			}
			for k, at := range rep.Deferred {
				held[k] = after.Add(max(0, at.Sub(clockNow)))
				delete(retrying, k)
			}
			tried := kinds
			if tried == nil {
				tried = p.sourceKinds()
			}
			tried = append(slices.Clone(tried), rep.Joined...)
			for _, k := range tried {
				if _, deferred := rep.Deferred[k]; !deferred && !slices.Contains(rep.Unfinished, k) {
					delete(backoff, k)
					delete(solo, k)
				}
			}
			p.clearPastRetry(rep.pastRetryStarted)
			if rep.Aborted {
				// An abort is no failure of the kinds it never
				// started: their marks drop the abort's hold again, so they
				// go at once.
				for _, k := range rep.Unfinished {
					delete(applied, k)
				}
			}
			for _, k := range rep.retried() {
				b := backoff[k]
				kerr := rep.retryErr(k, err)
				wait := rep.retryWaitOf(k, kerr, &b)
				if rep.Errors[k] != nil {
					delete(solo, k) // it had its turn ahead of the batch
				}
				backoff[k] = b
				if at, ok := held[k]; !ok || at.Before(after.Add(wait)) {
					held[k] = after.Add(wait)
					retrying[k] = true
					rateLimited[k] = errors.Is(kerr, transport.ErrRateLimited)
				}
			}
			continue
		}
		deadline := nextFull
		if due, ok := p.dirtyDue(now); ok && due.Before(deadline) {
			deadline = due
		}
		fired, stop := p.timer(earliest(deadline, held).Sub(now))
		select {
		case <-ctx.Done():
			stop()
			return ctx.Err()
		case <-p.wake:
		case <-fired:
		}
		stop()
	}
}

// Cycle diffs kinds (nil: every kind with a source) in publishOrder, the
// heartbeat and then the urgent kinds first, and the heartbeat once more at
// the end when its restamp fell due meanwhile (heartbeatDueAgain):
// each changed record is sealed and saved, its payload hash recorded with
// its wire name, and each record gone from its source deleted. Without a
// linked phone only UnlinkedKinds are diffed; the first cycle that sees a
// phone linked after one that saw none diffs every kind, so the new phone
// gets the whole window, and repeats that until such a cycle completes; it
// publishes the heartbeat right after the urgent kinds and counts the rest
// before publishing it (FirstLoad). It leaves out the kinds that wait out a
// retry (the relay's retry_after_s too), and then it is not that completed
// cycle; the count does not wait for a heartbeat left out this way. A
// kind written less than the spacing ago is not read and comes back in
// Deferred. On the relay the changed records of the kinds that are not urgent
// go in one Save, and a kind whose own save keeps failing, the heartbeat too,
// goes last (batch.go). A record that cannot be sealed or is refused is
// skipped (logged once per payload), unless the write refused every record as
// unavailable: that is a failure of the write, and cycle-wide (refusedWhole).
// A source error skips its kind. A kind whose save or state write fails is
// left unfinished and the cycle goes on with the rest (#1761), unless the
// failure is cycle-wide (the transport or the zone refused; a cycle that
// batches goes on past the quota) or ctx ended: then it stops there. Every
// failure comes back in the cycle's (joined) error. A pause (PauseFor) ends
// the cycle, Aborted, with the kinds it interrupted (all those of a batch) and
// those after them in Unfinished, and is no failure:
// a read ends at once, and no Save or Delete call begins after the pause but
// an alert's signals, which follow their alert. The one call in progress may
// send all its requests (its chunks, the relay's asset uploads) within
// pauseWriteGrace and is recorded when it answers by then. One that outlives
// the grace, be it by its last chunk, is cancelled and unrecorded as a whole,
// as when the daemon stops in one: its outcome is unknown and the next full
// diff writes it again.
func (p *Publisher) Cycle(caller context.Context, kinds []Kind) (CycleReport, error) {
	if !p.cycleMu.TryLock() {
		if p.cycleBlocked != nil {
			p.cycleBlocked()
		}
		p.cycleMu.Lock()
	}
	defer p.cycleMu.Unlock()
	rep := CycleReport{Deferred: map[Kind]time.Time{}}
	run := cycleRun{p: p, rep: &rep, ready: map[Kind]*prepared{}}
	ctx, end, paused, retryHeld := p.beginCycle(caller, &run)
	defer end()
	if paused {
		// Paused after Run chose to cycle: nothing is read or written.
		rep.Aborted, rep.paused = true, true
		rep.Unfinished = p.askedKinds(kinds)
		return rep, nil
	}
	linked := true
	if p.c.Linked != nil {
		var err error
		if linked, err = p.c.Linked(); err != nil {
			rep.Unfinished = p.askedKinds(kinds)
			return rep, fmt.Errorf("slices: reading the link state: %w", err)
		}
	}
	newlyLinked := linked && p.unlinkedSeen
	if !linked {
		p.unlinkedSeen = true
	}
	p.beginFill(linked)
	// Run asks for a held kind itself once its hold ends.
	leftOut := func(k Kind) bool { return newlyLinked && retryHeld[k] && kinds != nil && !slices.Contains(kinds, k) }
	in := func(k Kind) bool {
		switch {
		case !linked:
			return slices.Contains(UnlinkedKinds, k) && (kinds == nil || slices.Contains(kinds, k))
		case newlyLinked:
			return !leftOut(k)
		case kinds == nil:
			return true
		default:
			return slices.Contains(kinds, k)
		}
	}
	rep.batched = linked && !newlyLinked && p.transportKind() == transport.KindRelay
	todo := p.kindsToDo(run.order(newlyLinked), in)
	// A kind asked for that this cycle cannot publish (no source, no
	// linked phone) is settled: its past-retry mark goes, or Run would ask
	// for it again at once.
	for _, k := range kinds {
		if !slices.Contains(todo, k) {
			p.startPastRetry(k, &rep)
		}
	}
	run.todo = todo
	for i := 0; run.moreToDo(ctx, i); i++ {
		// A newly linked cycle first tries its kinds of firstOfFill, then
		// counts the others (once per fill), then publishes them.
		beforeCount := newlyLinked && slices.ContainsFunc(run.todo[i:], func(k Kind) bool { return slices.Contains(firstOfFill, k) })
		if newlyLinked && !beforeCount {
			p.countFill(ctx.read)
		}
		if ctx.paused() {
			run.endPaused(run.waiting(i))
			return run.end()
		}
		if i > 0 || len(run.ready) > 0 {
			run.joinNow(i, linked, beforeCount)
		}
		if len(run.group) > 0 && (i == len(run.todo) || run.last(run.todo[i])) {
			next, stop := run.saveGroup(ctx, i)
			if stop {
				return run.end()
			}
			i = next - 1
			continue
		}
		k := run.todo[i]
		pr := run.ready[k]
		delete(run.ready, k)
		if pr == nil {
			now := p.clock()
			if last, ok := p.lastWrite[k]; ok && now.Sub(last) < p.spacing {
				rep.Deferred[k] = last.Add(p.spacing)
				continue
			}
			run.read = append(run.read, k)
			p.startPastRetry(k, &rep)
			var (
				ok  bool
				err error
			)
			pr = &prepared{kind: k, now: now}
			if ok, err = p.prepareKind(ctx, pr, &rep); !ok || err != nil {
				if run.settle(ctx, pr, err, run.waiting(i+1)) {
					return run.end()
				}
				continue
			}
		}
		if run.batchable(pr) {
			if run.groupBytes+pr.bytes > batchBytes {
				run.ready[k] = pr
				next, stop := run.saveGroup(ctx, i)
				if stop {
					return run.end()
				}
				i = next - 1
				continue
			}
			run.group = append(run.group, pr)
			run.groupBytes += pr.bytes
			continue
		}
		if run.settle(ctx, pr, p.finishKind(ctx, pr, &rep), run.waiting(i+1)) {
			return run.end()
		}
	}
	if newlyLinked && len(run.errs) == 0 && !slices.ContainsFunc(p.sourceKinds(), leftOut) {
		p.unlinkedSeen = false
	}
	p.endFill()
	return run.end()
}

// runningCycle is what a pause needs of the cycle it ends.
type runningCycle struct {
	cancelReads, cancelWrites context.CancelFunc
	ended                     chan struct{} // closed when the cycle is over
}

// cycleCtx is a cycle's contexts. read ends with a pause, and every request
// (a source read, a transport write) is preceded by a look at it; write is
// what the transport's saves and deletes run under and outlives the pause by
// up to pauseWriteGrace. Both end with caller, the context Cycle was given.
type cycleCtx struct {
	caller, read, write context.Context
}

// paused: a pause ended the cycle (a Resume since does not undo it). The
// caller's own end is not a pause.
func (c cycleCtx) paused() bool { return c.read.Err() != nil && c.caller.Err() == nil }

// cut: err is the pause's doing, not the kind's. Any other error (a refusal
// that came with the pause) is the kind's own.
func (c cycleCtx) cut(err error) bool { return c.paused() && errors.Is(err, context.Canceled) }

// beginCycle, under cycleMu, gives a cycle its contexts, which a PauseFor
// cancels until end is called, and reads the pause, Run's retry holds and the
// kinds c is not to batch.
func (p *Publisher) beginCycle(caller context.Context, c *cycleRun) (ctx cycleCtx, end func(), paused bool, retryHeld map[Kind]bool) {
	read, cancelReads := context.WithCancel(caller)
	write, cancelWrites := context.WithCancel(caller)
	run := &runningCycle{cancelReads: cancelReads, cancelWrites: cancelWrites, ended: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.paused {
		p.running = run // set with the pause read: no pause falls between
	}
	c.solo = map[Kind]bool{}
	maps.Copy(c.solo, p.runSolo)
	end = func() {
		p.mu.Lock()
		p.running = nil
		p.mu.Unlock()
		close(run.ended)
		cancelReads()
		cancelWrites()
	}
	return cycleCtx{caller, read, write}, end, p.paused, p.runRetry // the map is replaced, never written
}

// askedKinds is the kinds a cycle was given: nil means every one with a
// source.
func (p *Publisher) askedKinds(kinds []Kind) []Kind {
	if kinds == nil {
		return p.sourceKinds()
	}
	return kinds
}

// kindsToDo is the kinds of order that in takes and that have a source.
func (p *Publisher) kindsToDo(order []Kind, in func(Kind) bool) []Kind {
	var todo []Kind
	for _, k := range order {
		if in(k) && len(p.sourcesOf(k)) > 0 {
			todo = append(todo, k)
		}
	}
	return todo
}

// heartbeatDueAgain says whether a cycle that has come to the end of todo
// publishes the heartbeat once more: its first place found no restamp due, or
// made one, and the later kinds then took so long that one is due now. The
// question reads no accounts. A heartbeat the cycle did not diff, deferred or
// left unfinished has a time of its own in Run; one whose record was skipped
// (refused, unsealable) goes with the next cycle that diffs it.
func (p *Publisher) heartbeatDueAgain(todo []Kind, rep CycleReport) bool {
	places := 0
	for _, k := range todo {
		if k == KindHeartbeat {
			places++
		}
	}
	if _, deferred := rep.Deferred[KindHeartbeat]; places != 1 || deferred ||
		slices.Contains(rep.Unfinished, KindHeartbeat) || slices.Contains(rep.Skipped, string(KindHeartbeat)) {
		return false
	}
	return slices.ContainsFunc(p.sourcesOf(KindHeartbeat), func(s Source) bool {
		h, ok := s.(interface{ restampDue() bool })
		return ok && h.restampDue()
	})
}

// notePublished moves LastPublishAt (the heartbeat's last_publish_at) to
// now unless the cycle tried kinds and finished none. A cycle where one
// kind fails and the others go still moves it: the Mac is publishing, and
// a kind stuck on a refused record must not show the whole hub stale
// (the phone tells the Mac's liveness from the heartbeat's updated_at, and
// last_publish_at is the "data is flowing" line). A cycle that finished
// nothing (the transport down, every kind refused) leaves it, so a broken
// hub is not hidden behind its heartbeat. A cycle that tried nothing
// (every kind spaced) moves it as before.
func (p *Publisher) notePublished(tried, published int) {
	if tried > 0 && published == 0 {
		return
	}
	at := p.clock()
	p.mu.Lock()
	p.lastPublish = at
	p.mu.Unlock()
}

// transportKind is the kind of the transport writes go to now ("" without
// one).
func (p *Publisher) transportKind() transport.Kind {
	if p.c.Transport == nil {
		return ""
	}
	return p.c.Transport.Kind()
}

// sourceKinds is every kind with a source, in publish order.
func (p *Publisher) sourceKinds() []Kind {
	var out []Kind
	for _, k := range publishOrder {
		if len(p.sourcesOf(k)) > 0 {
			out = append(out, k)
		}
	}
	return out
}

func (p *Publisher) sourcesOf(k Kind) []Source {
	var out []Source
	for _, s := range p.c.Sources {
		if s.Kind() == k {
			out = append(out, s)
		}
	}
	return out
}

// pushed is a record saved this cycle, recorded once the save succeeded.
// signal is a new alert's signal record (zero when it has none); id is the
// item's id; alert is a new alert's fields for OnAlertSaved (nil when it is
// not pushed); resignal marks an alert Resignal asked for.
type pushed struct {
	name, wire, hash, id string
	signal               secure.Record
	alert                *secure.WorkAlertFields
	resignal             bool
	readAt               time.Time // Item.ReadAt
}

// readItems reads every source of k. ok is false, with no error, when a
// source failed (the kind is skipped this cycle and retried) or asked to keep
// what is published (ErrKeepPublished); an error is the cycle's context
// ending, whatever the source then answered.
func (p *Publisher) readItems(ctx context.Context, k Kind, srcs []Source, rep *CycleReport) (items []Item, ok bool, err error) {
	for _, s := range srcs {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		got, err := s.Items(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if errors.Is(err, ErrKeepPublished) {
				rep.Kept = append(rep.Kept, k)
				return nil, false, nil // the source logs why
			}
			p.failLog.Printf("hub slices: %s source failed (%s): kind skipped this cycle", k, logreason.With(errClass(err), err))
			rep.Failed = append(rep.Failed, k)
			rep.Unfinished = append(rep.Unfinished, k)
			return nil, false, nil
		}
		items = append(items, got...)
	}
	return items, true, nil
}

// diffItems seals pr's items whose payload changed since their last save (or
// that Resignal asked for), with a new alert's signal on CloudKit and its
// fields for OnAlertSaved on the relay. seen is every valid record name.
func (p *Publisher) diffItems(pr *prepared, rep *CycleReport) (saves []transport.SaveItem, pending []pushed, seen map[string]bool) {
	k := pr.kind
	seen = map[string]bool{}
	// A new alert is pushed when its save goes to the relay; the alerts a
	// switch to CloudKit asked for are signalled there (Resignal).
	pushAlerts := k == KindAskAlert && p.c.OnAlertSaved != nil &&
		p.c.Transport != nil && p.c.Transport.Kind() == transport.KindRelay
	for _, it := range pr.items {
		name, ok := recordName(k, it.ID)
		if !ok {
			log.Printf("hub slices: %s item with an invalid id skipped", k)
			rep.Skipped = append(rep.Skipped, string(k)+"-invalid-id")
			continue
		}
		if seen[name] {
			log.Printf("hub slices: duplicate record %s skipped", name)
			continue
		}
		seen[name] = true
		if it.Keep {
			if !slices.Contains(rep.Failed, k) {
				rep.Failed = append(rep.Failed, k)
				rep.Unfinished = append(rep.Unfinished, k)
			}
			continue
		}
		hash := itemHash(it)
		resig := pr.resignal[it.ID]
		if prev, ok := pr.known[name]; ok && prev.Hash == hash && !resig {
			if p.c.OnSaved != nil {
				p.c.OnSaved(k, it.ID, p.clock(), true)
			}
			p.noteRecordHandled(pr, it.ID, it.ReadAt, false)
			continue
		}
		rec, err := p.seal(k, name, it)
		if err != nil {
			rep.Skipped = append(rep.Skipped, name)
			p.warnOnce(name, hash, fmt.Sprintf("not sealed (%s), payload %d bytes", errClass(err), len(it.Payload)))
			continue
		}
		pu := pushed{name: name, wire: rec.WireName(), hash: hash, id: it.ID, resignal: resig, readAt: it.ReadAt}
		_, published := pr.known[name]
		if k == KindAskAlert && (!published || resig) && p.alertSignals() {
			if pu.signal, err = p.c.Sealer.Signal(rec); err != nil {
				rep.Skipped = append(rep.Skipped, name)
				p.warnOnce(name, hash, "without a signal ("+errClass(err)+")")
				continue
			}
		}
		if pushAlerts && !published {
			pu.alert = alertFields(name, it.Payload)
		}
		saves = append(saves, transport.SaveItem{Record: rec})
		pending = append(pending, pu)
	}
	return saves, pending, seen
}

// saveChanged saves pr's changed records in one Save and records them. A save
// that refused every record as unavailable is an error, as a failed call is
// (refusedWhole).
func (p *Publisher) saveChanged(ctx cycleCtx, pr *prepared, rep *CycleReport) error {
	// One Save per kind, not chunked here: after a rotation or a new phone
	// a big kind goes as one Save of up to N sealed records. The transport
	// splits it: the relay transport into ~1 MiB requests, the CloudKit
	// bridge into CloudKit-sized ones (#1761).
	if err := ctx.read.Err(); err != nil {
		return err // a stop or a pause while the records were sealed
	}
	p.noteWriteTransport(pr)
	outs, err := p.c.Transport.Save(ctx.write, pr.saves)
	if err != nil {
		return fmt.Errorf("slices: saving %s: %w", pr.kind, err)
	}
	if len(outs) != len(pr.saves) {
		return fmt.Errorf("slices: saving %s: %d outcomes for %d records", pr.kind, len(outs), len(pr.saves))
	}
	if err := refusedWhole("saving "+string(pr.kind), pr.pending[0].name, outs, rep); err != nil {
		return err
	}
	pr.wrote, err = p.recordSaved(ctx, pr, outs, rep)
	return err
}

// recordSaved follows a Save of pr's records, outs being their outcomes: it
// saves the signals of those saved and records their hashes in one
// transaction (refused while the epoch moved since the cycle read it); wrote
// is true when any was saved.
func (p *Publisher) recordSaved(ctx cycleCtx, pr *prepared, outs []transport.Outcome, rep *CycleReport) (wrote bool, err error) {
	k, saves, pending := pr.kind, pr.saves, pr.pending
	var (
		done     []pushed
		accepted []secure.Record
	)
	for i, o := range outs {
		if o.Saved {
			done = append(done, pending[i])
			accepted = append(accepted, saves[i].Record)
			continue
		}
		rep.Skipped = append(rep.Skipped, pending[i].name)
		why := "a failed precondition"
		if o.Refused != nil {
			why = errClass(o.Refused)
		}
		p.warnOnce(pending[i].name, pending[i].hash, "refused by the transport ("+why+")")
	}
	p.countSaved(k, accepted)
	// Sent after a pause too, within its grace: an alert whose signal is left
	// out is in the zone unrecorded, and no phone hears of it.
	done, sigErr := p.saveSignals(ctx.write, done, rep)
	if len(done) == 0 {
		return sigErr != nil, sigErr
	}
	at := p.clock()
	// Recorded even when ctx ended after the Save (and its signals): a
	// record in the zone that slice_state does not name is out of reach of
	// every later delete (deleteGone, the policy wipe of a stopped hub).
	// A stop during a write, or between an alert and its signal, still
	// leaves the outcome unknown and nothing recorded.
	err = p.c.Store.WithTx(context.WithoutCancel(ctx.write), func(tx *sql.Tx) error {
		now, err := latestEpoch(state.EpochsTx(tx))
		if err != nil {
			return err
		}
		if now != pr.epoch {
			return errEpochMoved
		}
		for _, d := range done {
			if err := state.SetSliceState(tx, d.name, d.wire, d.hash, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return true, errors.Join(err, sigErr)
	}
	rep.Saved += len(done)
	pr.recorded = true
	for _, d := range done {
		delete(p.warned, d.name)
	}
	p.alertsSaved(done, at)
	for _, d := range done {
		if p.c.OnSaved != nil {
			p.c.OnSaved(k, d.id, at, false)
		}
		p.noteRecordHandled(pr, d.id, d.readAt, true)
	}
	pr.doneAt = p.clock()
	return true, sigErr
}

// refusedWhole is the failure of a write (doing, whose first record is
// first) that refused every record as unavailable: the transport does not
// answer, which says nothing about a record, so it is cycle-wide like a
// failed call (#3866). It is nil for any other outcomes; the relay's own
// failure of an op is no such refusal, as in cycleWide (#1872).
func refusedWhole(doing, first string, outs []transport.Outcome, rep *CycleReport) error {
	for _, o := range outs {
		if o.Saved || !errors.Is(o.Refused, transport.ErrUnavailable) || errors.Is(o.Refused, relay.ErrRelayInternal) {
			return nil
		}
	}
	if len(outs) == 0 {
		return nil
	}
	rep.FirstRefused = first
	return fmt.Errorf("slices: %s: every record refused, record %s first (%s): %w", doing, first, errClass(outs[0].Refused), transport.ErrUnavailable)
}

// goneRecords is the published records of pr's kind its sources no longer
// list.
func (pr *prepared) goneRecords() []string {
	var gone []string
	for name := range pr.known {
		if !pr.seen[name] {
			gone = append(gone, name)
		}
	}
	return gone
}

// deleteGone deletes from the zone the kind's records its sources no longer
// list (an alert with its signal) and forgets those deleted; deleted is true
// when any was. A delete refused whole is an error (refusedWhole).
func (p *Publisher) deleteGone(ctx cycleCtx, pr *prepared, rep *CycleReport) (deleted bool, err error) {
	k, known, gone := pr.kind, pr.known, pr.goneRecords()
	if len(gone) == 0 {
		return false, nil
	}
	sort.Strings(gone)
	dels := make([]transport.DeleteItem, 0, len(gone))
	for _, name := range gone {
		w := known[name].WireName
		if w == "" {
			if w, err = p.c.Sealer.WireName(secure.ZoneData, name); err != nil {
				return false, fmt.Errorf("slices: wire name of a gone %s record: %w", k, err)
			}
		}
		dels = append(dels, transport.DeleteItem{Name: w})
	}
	dels = p.withSignalDeletes(k, dels)
	if err := ctx.read.Err(); err != nil {
		return false, err // a stop or a pause during the reads or the save
	}
	p.noteWriteTransport(pr)
	outs, err := p.c.Transport.Delete(ctx.write, p.c.DataZone, dels)
	if err != nil {
		return false, fmt.Errorf("slices: deleting %s: %w", k, err)
	}
	if len(outs) != len(dels) {
		return false, fmt.Errorf("slices: deleting %s: %d outcomes for %d records", k, len(outs), len(dels))
	}
	if err := refusedWhole("deleting "+string(k), gone[0], outs, rep); err != nil {
		return false, err
	}
	logSignalDeletes(outs[len(gone):])
	var done []string
	for i, o := range outs[:len(gone)] {
		if o.Saved {
			done = append(done, gone[i])
		} else {
			// Skipped: the kind did not go through whole (stuck_since, #1873).
			rep.Skipped = append(rep.Skipped, gone[i])
			log.Printf("hub slices: delete of %s not done (%s); retried next cycle", gone[i], errClass(o.Refused))
		}
	}
	if len(done) == 0 {
		return false, nil
	}
	// Forgotten even when ctx ended after the Delete (as saveChanged
	// records its saves).
	if err := p.c.Store.WithTx(context.WithoutCancel(ctx.write), func(tx *sql.Tx) error {
		for _, name := range done {
			if err := state.DeleteSliceState(tx, name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return true, err
	}
	rep.Deleted += len(done)
	return true, nil
}

// noteWriteTransport takes the transport of the kind's first write, before
// it is sent: a switch later in the cycle does not retag the stamp.
func (p *Publisher) noteWriteTransport(pr *prepared) {
	if p.c.Latency != nil && pr.transport == "" {
		pr.transport = p.c.Transport.Kind()
	}
}

// stampTransport is the transport pr's stamps are tagged with: the one its
// first write went to, the current one before any.
func (p *Publisher) stampTransport(pr *prepared) transport.Kind {
	if pr.transport != "" {
		return pr.transport
	}
	return p.transportKind()
}

// noteRecordHandled takes the latency stamp of pr's record id, just saved
// (wrote) or found as published, with the time it is now. The recorder gets it
// from stampRecords: a kind that then fails stamps nothing. A record without
// an id is its kind, which has a stamp of its own. itemReadAt is the item's own
// read (Item.ReadAt): a payload read before the cycle does not show what was
// applied since, however late the cycle began. Zero is the kind's read.
func (p *Publisher) noteRecordHandled(pr *prepared, id string, itemReadAt time.Time, wrote bool) {
	if p.c.Latency == nil || id == "" {
		return
	}
	readAt := itemReadAt
	if readAt.IsZero() {
		readAt = pr.readAt
	}
	pr.handled = append(pr.handled, handledRecord{id: id, readAt: readAt, transport: p.stampTransport(pr), doneAt: p.clock(), wrote: wrote})
}

// stampRecords hands the latency recorder the records of pr noted so far.
func (p *Publisher) stampRecords(pr *prepared) {
	if p.c.Latency == nil {
		return
	}
	for _, h := range pr.handled {
		p.c.Latency.Handled(string(h.transport), string(pr.kind), h.id, h.readAt, h.doneAt, h.wrote)
	}
	pr.handled = nil
}

// NoteRead hands the latency recorder a source's own re-read of record id of
// kind that began at readAt and found the record unchanged: what the phone has
// shows it already and no cycle runs for it. The recorder's mutex orders it
// with a cycle that stamps the same record; the first of them after an apply
// closes the wait, the other finds none. It takes no lock of the publisher's
// and may run on any goroutine.
func (p *Publisher) NoteRead(kind Kind, id string, readAt time.Time) {
	if p.c.Latency == nil || id == "" {
		return
	}
	p.c.Latency.Handled(string(p.transportKind()), string(kind), id, readAt, p.clock(), false)
}

// stampKind hands the latency recorder pr's kind, handled when its own work
// ended: in a batch it settles only after the other kinds are recorded.
func (p *Publisher) stampKind(pr *prepared) {
	if p.c.Latency == nil {
		return
	}
	p.c.Latency.Handled(string(p.stampTransport(pr)), string(pr.kind), "", pr.readAt, pr.doneAt, pr.wrote)
}

// alertSignals reports whether new alerts get a signal record: on CloudKit,
// where a query subscription fires on it (the Swift AskAlertSignal). The
// hosted relay pushes an alert through send_alert instead (spec §12a), so no
// signal is written there.
func (p *Publisher) alertSignals() bool {
	return p.c.Transport != nil && p.c.Transport.Kind() == transport.KindCloudKit
}

// withSignalDeletes adds each gone alert's signal to its deletes (on a
// transport that writes signals); their outcomes are not the alerts'.
func (p *Publisher) withSignalDeletes(k Kind, dels []transport.DeleteItem) []transport.DeleteItem {
	if k != KindAskAlert || !p.alertSignals() {
		return dels
	}
	n := len(dels)
	for _, d := range dels[:n] {
		dels = append(dels, transport.DeleteItem{Name: secure.SignalName(d.Name)})
	}
	return dels
}

// logSignalDeletes logs a signal delete not done (a signal never written
// reports nothing to delete, which counts as done).
func logSignalDeletes(outs []transport.Outcome) {
	for _, o := range outs {
		if !o.Saved {
			log.Printf("hub slices: delete of an alert's signal not done (%s)", errClass(o.Refused))
		}
	}
}

// saveSignals saves the signals of the alerts in done that first reached
// the zone (after the alerts, as the Swift hub's batch orders them), each on
// the condition that it is absent: one that exists already counts as saved
// and is never re-created. An alert whose signal was refused is dropped from
// done, so its hash is not recorded and the next cycle tries both again.
// Signals refused whole (refusedWhole) are an error beside the alerts still
// to record, those that owed no signal.
func (p *Publisher) saveSignals(ctx context.Context, done []pushed, rep *CycleReport) ([]pushed, error) {
	var (
		sigs  []transport.SaveItem
		owner []int
	)
	for i, d := range done {
		if d.signal.Sealed() {
			// Absent only: a signal already in the zone (saved by a cycle
			// whose hash write then failed) is never written again. The
			// phone's subscription fires on record creation only
			// (AskAlertSubscription, firesOnRecordCreation), so one stop
			// of work never buzzes twice.
			sigs = append(sigs, transport.SaveItem{Record: d.signal, Expect: transport.Expect{Mode: transport.ExpectAbsent}})
			owner = append(owner, i)
		}
	}
	if len(sigs) == 0 {
		return done, nil
	}
	outs, err := p.c.Transport.Save(ctx, sigs)
	if err != nil {
		return nil, fmt.Errorf("slices: saving alert signals: %w", err)
	}
	if len(outs) != len(sigs) {
		return nil, fmt.Errorf("slices: saving alert signals: %d outcomes for %d records", len(outs), len(sigs))
	}
	whole := refusedWhole("saving alert signals", done[owner[0]].name, outs, rep)
	refused := map[int]bool{}
	for j, o := range outs {
		if o.Saved || o.Refused == nil {
			// Saved, or a failed precondition: the signal already exists.
			continue
		}
		d := done[owner[j]]
		refused[owner[j]] = true
		if whole != nil {
			continue
		}
		rep.Skipped = append(rep.Skipped, d.name)
		p.warnOnce(d.name, d.hash, "signal refused by the transport ("+errClass(o.Refused)+")")
	}
	if len(refused) == 0 {
		return done, nil
	}
	kept := done[:0:0]
	for i, d := range done {
		if !refused[i] {
			kept = append(kept, d)
		}
	}
	return kept, whole
}

// alertFields reads an alert's payload for its push; an unreadable one is
// logged (the record name only) and not pushed.
func alertFields(name string, payload []byte) *secure.WorkAlertFields {
	var f secure.WorkAlertFields
	if err := json.Unmarshal(payload, &f); err != nil {
		log.Printf("hub slices: record %s: alert payload unreadable; not pushed", name)
		return nil
	}
	return &f
}

// alertsSaved follows the alerts whose save and state write succeeded: a
// new one saved on the relay goes to OnAlertSaved, and one Resignal asked
// for is done.
func (p *Publisher) alertsSaved(done []pushed, at time.Time) {
	var resignalled []string
	for _, d := range done {
		if d.resignal {
			resignalled = append(resignalled, d.id)
		}
		if d.alert != nil {
			p.c.OnAlertSaved(d.id, *d.alert, at)
		}
	}
	if len(resignalled) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range resignalled {
		delete(p.resignal, id)
	}
}

// resignalWanted is a copy of the alert keys Resignal asked for, on a
// transport that writes signals while the owner is still away. Otherwise the
// requests are dropped: the hub went back to the relay, which writes no
// signal, or the owner came back to the Mac before the write (a retried
// signal write included).
func (p *Publisher) resignalWanted() map[string]bool {
	p.mu.Lock()
	n := len(p.resignal)
	p.mu.Unlock()
	if n == 0 {
		return nil
	}
	back := !p.ownerAway()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.alertSignals() || back {
		if back && len(p.resignal) > 0 {
			log.Printf("hub slices: %d alerts not signalled on CloudKit: the owner is back at the Mac", len(p.resignal))
		}
		clear(p.resignal)
		return nil
	}
	out := make(map[string]bool, len(p.resignal))
	for k := range p.resignal {
		out[k] = true
	}
	return out
}

// resignalGone drops the keys asked for that the slice no longer has.
func (p *Publisher) resignalGone(asked map[string]bool, items []Item) {
	if len(asked) == 0 {
		return
	}
	present := make(map[string]bool, len(items))
	for _, it := range items {
		present[it.ID] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := range asked {
		if !present[k] {
			delete(p.resignal, k)
		}
	}
}

// ownerAway is the owner-away input: nil reads as away, an error too.
func (p *Publisher) ownerAway() bool {
	if p.c.Away == nil {
		return true
	}
	away, err := p.c.Away.Away()
	return away || err != nil
}

// Resignal follows a switch to CloudKit that dropped the pushes of keys
// (spec §12a, review ask #866). With the owner back at the Mac nothing is
// written. A key every linked phone already received over the relay
// (ReceivedAlertPushes: accepted, or expired in_flight, which may have
// reached it) is skipped, since a CloudKit signal fires for every phone of
// the zone. Every other key still in the work-alert slice has its ask_alert
// record saved on CloudKit and its signal written as for a first save, once,
// by the next cycle; a key that resolved meanwhile writes nothing.
func (p *Publisher) Resignal(keys []string) {
	if len(keys) == 0 {
		return
	}
	if !p.ownerAway() {
		log.Printf("hub slices: %d alerts not signalled on CloudKit: the owner is back at the Mac", len(keys))
		return
	}
	devices, err := p.c.Store.Devices()
	if err != nil {
		log.Printf("hub slices: %d alerts not signalled on CloudKit: devices unreadable (%s)", len(keys), errClass(err))
		return
	}
	received, err := p.c.Store.ReceivedAlertPushes(keys)
	if err != nil {
		log.Printf("hub slices: %d alerts not signalled on CloudKit: push ledger unreadable (%s)", len(keys), errClass(err))
		return
	}
	var want []string
	for _, k := range keys {
		for _, d := range devices {
			if !received[k][d.ID] {
				want = append(want, k)
				break
			}
		}
	}
	if len(want) == 0 {
		return
	}
	p.mu.Lock()
	for _, k := range want {
		p.resignal[k] = true
	}
	p.mu.Unlock()
	log.Printf("hub slices: %d alerts signalled on CloudKit after the switch", len(want))
	p.PublishSoon(KindAskAlert)
}

// seal builds the sendable record: a device_grant as the phone's keybox, an
// ask_alert as an alert, anything else as a data record.
func (p *Publisher) seal(k Kind, name string, it Item) (secure.Record, error) {
	switch k {
	case KindDeviceGrant:
		id, err := secure.ParseID(it.ID)
		if err != nil || id.String() != it.ID {
			return secure.Record{}, errGrantID
		}
		return p.c.Sealer.KeyboxTo(p.c.DataZone, id, it.Payload, it.KeyboxTo)
	case KindAskAlert:
		return p.c.Sealer.Alert(p.c.DataZone, name, it.Payload)
	default:
		return p.c.Sealer.Data(p.c.DataZone, name, it.Notify, it.Payload, it.Asset, it.AssetPath)
	}
}

// warnOnce logs a skipped record once per payload hash (FILES-01: the record
// name is a kind and an id, the rest a class and a count).
func (p *Publisher) warnOnce(name, hash, what string) {
	if p.warned[name] == hash {
		return
	}
	p.warned[name] = hash
	log.Printf("hub slices: record %s %s; skipped, retried when it changes", name, what)
}

// itemHash is the hash recorded for a published item: SHA-256 hex of its
// payload, and for an asset-backed item of the payload plus the asset's
// plaintext digest (the Swift SliceDiff.recordHash), so a changed asset
// alone republishes. Hashes are of the plaintext: envelopes differ on every
// seal.
func itemHash(it Item) string {
	h := sha256.New()
	h.Write(it.Payload)
	if it.Asset != nil {
		h.Write(it.Asset.PlaintextDigest[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// latestEpoch is the current (newest) epoch, ErrNoKeys without one.
func latestEpoch(epochs []state.Epoch, err error) (uint32, error) {
	if err != nil {
		return 0, err
	}
	if len(epochs) == 0 {
		return 0, ErrNoKeys
	}
	return epochs[len(epochs)-1].Epoch, nil
}

// kindList is kinds for a log line, "none" when empty.
func kindList(kinds []Kind) string {
	if len(kinds) == 0 {
		return "none"
	}
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// errClass names an error by its sentinel for a log line, never its text.
func errClass(err error) string {
	classes := []struct {
		err  error
		name string
	}{
		{secure.ErrOversized, "oversized"},
		{secure.ErrUnknownKind, "unknown_kind"},
		{secure.ErrWrongClass, "wrong_class"},
		{secure.ErrUnsealed, "asset_unsealed"},
		{secure.ErrSignatureRequired, "no_signer"},
		{errGrantID, "bad_device_id"},
		{ErrNoKeys, "no_keys"},
		{relay.ErrRelayInternal, "relay_internal"},
		{transport.ErrUnavailable, "unavailable"},
		{transport.ErrForbidden, "forbidden"},
		{transport.ErrHubQuota, "hub_quota"},
		{transport.ErrRecordTooLarge, "record_too_large"},
		{transport.ErrRateLimited, "rate_limited"},
		{transport.ErrUnsupportedVersion, "unsupported_version"},
		{transport.ErrEntitlementInactive, "entitlement_inactive"},
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "deadline"},
	}
	if err == nil {
		return "no outcome"
	}
	for _, c := range classes {
		if errors.Is(err, c.err) {
			return c.name
		}
	}
	if c := relay.CodeClass(err); c != "" {
		return c
	}
	return "error"
}
