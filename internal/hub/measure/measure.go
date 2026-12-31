// Package measure keeps the hub's content-free latency samples (Go hub plan
// 4 Task 6, RC §10; live link R7): a phone action read → applied → the slice
// that shows it handled, per active transport and action kind, and a mailbox
// event's arrival → the read it starts. The processor stamps an action
// applied on its first read (Applied), the publisher stamps each kind it
// handled and each record of it, written or not (Handled); the runtime stamps
// a mailbox event read (EventRead). A waiting apply is closed by the first
// handling of one of its slice kinds whose data was read after it (or of its
// record, read after the action was): that gives nudge_saved, and applied_saved and read_saved too when
// the handling wrote. Samples are buffered in memory and written by Flush
// (once a second) outside any pass or cycle transaction; nothing leaves the
// device.
package measure

import (
	"slices"
	"sync"
	"time"

	"watchtower/internal/hub/state"
)

// Window is how long samples are kept; MaxRows caps the table; SaveWait is
// how long an applied action waits for the handling that shows it before it
// is dropped with no nudge_saved, applied_saved or read_saved sample.
const (
	Window   = 7 * 24 * time.Hour
	MaxRows  = 20000
	SaveWait = 60 * time.Second
)

// maxWaiting caps the applies waiting for a handling (the oldest dropped);
// maxBuffered caps the samples between two flushes (newer ones dropped).
const (
	maxWaiting  = 256
	maxBuffered = 4096
)

// waiting is an applied action that no handling has closed yet. item is the
// record it waits for ("" = the kind as a whole); needsWrite: only a handling
// that wrote shows it.
type waiting struct {
	transport, action string
	readAt, appliedAt time.Time
	kinds             []string
	item              string
	needsWrite        bool
}

// closedBy reports whether a handling of kind, or of its record item, on
// transport, whose data was read at readAt, shows w's apply. A kind as a whole
// shows it only when read after the apply. The one record an apply waits for
// (a session's feed), and a write a needsWrite apply waits for, may have been
// read while the action was still being applied: the apply itself starts the
// feed's read, before its outcome commits.
func (w waiting) closedBy(transport, kind, item string, readAt time.Time, wrote bool) bool {
	if w.transport != transport || w.item != item || !slices.Contains(w.kinds, kind) {
		return false
	}
	if w.needsWrite && !wrote {
		return false
	}
	if w.item != "" || w.needsWrite {
		return readAt.After(w.readAt)
	}
	return readAt.After(w.appliedAt)
}

// Recorder buffers the samples. A nil *Recorder records nothing.
type Recorder struct {
	store *state.Store
	clock func() time.Time

	mu      sync.Mutex
	waiting []waiting
	buf     []state.LatencySample
}

// New returns a recorder writing to store; clock (nil = time.Now) dates the
// expiry of waiting applies and the prune window.
func New(store *state.Store, clock func() time.Time) *Recorder {
	if clock == nil {
		clock = time.Now
	}
	return &Recorder{store: store, clock: clock}
}

// measured reports whether transport is one the table keeps.
func measured(transport string) bool { return transport == "cloudkit" || transport == "relay" }

func ms(d time.Duration) int64 { return max(0, d.Milliseconds()) }

// Applied stamps an action of kind action applied on its first read: readAt
// is when the processor reached the record, appliedAt when its outcome
// committed, kinds the slice kinds its apply nudged (none: nothing to wait
// for), item the one record of them that shows it ("" = the kind as a whole),
// needsWrite whether only a written handling does. A zero readAt (a held
// action drained later) records nothing.
func (r *Recorder) Applied(transport, action string, readAt, appliedAt time.Time, kinds []string, item string, needsWrite bool) {
	if r == nil || readAt.IsZero() || !measured(transport) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add(state.LatencySample{At: appliedAt, Transport: transport, Step: state.StepReadApplied, Kind: action, MS: ms(appliedAt.Sub(readAt))})
	if len(kinds) == 0 {
		return
	}
	if len(r.waiting) >= maxWaiting {
		r.waiting = slices.Delete(r.waiting, 0, len(r.waiting)-maxWaiting+1)
	}
	r.waiting = append(r.waiting, waiting{transport: transport, action: action, readAt: readAt, appliedAt: appliedAt, kinds: slices.Clone(kinds), item: item, needsWrite: needsWrite})
}

// Handled stamps one handling of kind, or of its record item ("" = the kind
// as a whole): its data was read at readAt, it was done at doneAt, wrote says
// whether a record was written. It closes every waiting apply it shows
// (closedBy) within SaveWait of doneAt: nudge_saved, and applied_saved and
// read_saved together when it wrote. A closed apply waits no more, so a later
// write, which is not its own, gives it nothing. Applies past SaveWait are
// dropped with no sample.
func (r *Recorder) Handled(transport, kind, item string, readAt, doneAt time.Time, wrote bool) {
	if r == nil || !measured(transport) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting = slices.DeleteFunc(r.waiting, func(w waiting) bool {
		if doneAt.Sub(w.appliedAt) > SaveWait {
			return true // too late: no sample
		}
		if !w.closedBy(transport, kind, item, readAt, wrote) {
			return false
		}
		sinceApplied := ms(doneAt.Sub(w.appliedAt))
		r.add(state.LatencySample{At: doneAt, Transport: transport, Step: state.StepNudgeSaved, Kind: w.action, MS: sinceApplied})
		if wrote {
			r.add(state.LatencySample{At: doneAt, Transport: transport, Step: state.StepAppliedSaved, Kind: w.action, MS: sinceApplied})
			r.add(state.LatencySample{At: doneAt, Transport: transport, Step: state.StepReadSaved, Kind: w.action, MS: ms(doneAt.Sub(w.readAt))})
		}
		return true
	})
}

// EventRead stamps a mailbox event that arrived at arrivedAt (the
// transport's receipt) and whose mailbox read began at readAt. A zero
// arrival (an event a transport did not date) records nothing.
func (r *Recorder) EventRead(transport string, arrivedAt, readAt time.Time) {
	if r == nil || arrivedAt.IsZero() || !measured(transport) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add(state.LatencySample{At: readAt, Transport: transport, Step: state.StepEventRead, MS: ms(readAt.Sub(arrivedAt))})
}

// add buffers x; r.mu is held.
func (r *Recorder) add(x state.LatencySample) {
	if len(r.buf) < maxBuffered {
		r.buf = append(r.buf, x)
	}
}

// Flush drops the applies that waited past SaveWait and writes the buffered
// samples in one short transaction. Samples a failed write held are dropped
// (a timing lost, never retried into a growing buffer).
func (r *Recorder) Flush() error {
	if r == nil {
		return nil
	}
	now := r.clock()
	r.mu.Lock()
	r.waiting = slices.DeleteFunc(r.waiting, func(w waiting) bool { return now.Sub(w.appliedAt) > SaveWait })
	buf := r.buf
	r.buf = nil
	r.mu.Unlock()
	return r.store.AddLatencySamples(buf)
}

// Prune keeps the samples of the last Window, at most MaxRows of them.
func (r *Recorder) Prune() error {
	if r == nil {
		return nil
	}
	return r.store.PruneLatency(r.clock().Add(-Window), MaxRows)
}
