package slices

import (
	"context"
	"errors"
	"slices"
	"time"

	"watchtower/internal/hub/logreason"
	"watchtower/internal/hub/transport"
)

// The first load (#3549): while no phone is linked only UnlinkedKinds are
// published, so the first linked cycle fills the zone while the phone already
// pulls it. The publisher counts what it is about to publish and knows when
// every kind has gone through since the fill began.

// firstLoadHold is how long a kind failing on its own holds the fill; after
// it the fill is ready without the kind, which is named in Missing. A refusal
// of the whole transport, a pause or a rotation holds it with no limit.
const firstLoadHold = 2 * time.Minute

// FirstLoad is a snapshot of the fill for the phone.
type FirstLoad struct {
	Epoch   uint32       // the store's latest epoch when the snapshot was taken
	Kinds   map[Kind]int // records per kind to expect, KindDeviceGrant left out; nil = no count
	Ready   bool
	Missing []Kind // kinds Ready did not wait for, in publishOrder; nil = none
}

// fillState is the fill since startedAt. The publisher's cycle alone writes
// it (under p.mu, for FirstLoad's reads), so the last cycle wins. The zero
// value is no fill: no phone linked, or no cycle since the hub started.
type fillState struct {
	started   bool
	startedAt time.Time // monotonic
	transport transport.Kind
	epoch     uint32       // the epoch the kinds are sealed under, 0 before the first publish
	counted   map[Kind]int // the count pass's result, nil before it
	through   map[Kind]bool
	failed    map[Kind]bool // kinds whose last failure was their own
	missing   []Kind
	ready     bool
	// refill: a rotation began this fill after an earlier one was ready, so
	// slice_state still has a row per record.
	refill bool
}

// firstOfFill are the kinds a newly linked cycle publishes before it counts:
// the link's answer must not wait, and the count travels with the heartbeat.
var firstOfFill = append(slices.Clone(UrgentKinds), KindHeartbeat)

// fillOrder is a newly linked cycle's publishOrder: firstOfFill, then the
// rest. The heartbeat, first in publishOrder, comes after the urgent kinds
// here: the link's answer goes before it.
var fillOrder = func() []Kind {
	var urgent, rest []Kind
	for _, k := range publishOrder {
		switch {
		case k == KindHeartbeat:
		case slices.Contains(firstOfFill, k):
			urgent = append(urgent, k)
		default:
			rest = append(rest, k)
		}
	}
	return slices.Concat(urgent, []Kind{KindHeartbeat}, rest)
}()

// FirstLoad reads the fill's state. Safe from any goroutine, OnFirstLoad
// included. The epoch and the transport are read before the state, and Ready
// needs both to be the fill's own: right after a rotation or a switch it is
// false, before any cycle has seen the change.
func (p *Publisher) FirstLoad() (FirstLoad, error) {
	epoch, err := latestEpoch(p.c.Store.Epochs())
	if err != nil {
		return FirstLoad{}, err
	}
	on := p.transportKind()
	p.mu.Lock()
	f := p.fill // counted is never written once set: it is read below without the lock
	ready := f.ready && f.epoch == epoch && f.transport == on
	out := FirstLoad{Epoch: epoch, Ready: ready}
	if ready && len(f.missing) > 0 {
		out.Missing = slices.Clone(f.missing)
	}
	p.mu.Unlock()

	// Another transport's zone is new and empty: no count until it is full.
	if f.transport != on || (!f.ready && !f.refill && f.counted == nil) {
		return out, nil
	}
	rows, err := p.c.Store.SliceCounts()
	if err != nil {
		return FirstLoad{}, err
	}
	out.Kinds = map[Kind]int{}
	for _, k := range p.sourceKinds() {
		if k == KindDeviceGrant {
			// A keybox per phone, and a phone stores its own only: counted,
			// the total of two phones is never reached.
			continue
		}
		n, ok := rows[string(k)]
		if !f.ready && !f.refill && !slices.Contains(firstOfFill, k) {
			n, ok = f.counted[k]
		}
		if ok {
			out.Kinds[k] = n
		}
	}
	return out, nil
}

// beginFill is told, as a cycle starts, whether a phone is linked: without
// one there is no fill, and another transport starts it again.
func (p *Publisher) beginFill(linked bool) {
	on, now := p.transportKind(), p.mono()
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !linked:
		p.fill = fillState{}
	case !p.fill.started || p.fill.transport != on:
		p.fill = newFill(on, now)
	}
}

// noteLinkWhileHeld looks at the link state for a held Run. A fresh hub is
// held until its first phone is linked and vouches for it, so no cycle ever
// sees it without a phone; this makes the first cycle after the hold a newly
// linked one. A phone already linked changes nothing (a restart is no first
// link). An unreadable state changes nothing either: Run looks again at its
// next wake, within FullDiffEvery.
func (p *Publisher) noteLinkWhileHeld() {
	if p.c.Linked == nil {
		return
	}
	p.cycleMu.Lock()
	defer p.cycleMu.Unlock()
	linked, err := p.c.Linked()
	if err != nil {
		p.failLog.Printf("hub slices: link state unreadable while held (%s)", logreason.With(errClass(err), err))
		return
	}
	if !linked {
		p.unlinkedSeen = true
		p.beginFill(false)
	}
}

func newFill(on transport.Kind, now time.Time) fillState {
	return fillState{started: true, startedAt: now, transport: on, through: map[Kind]bool{}, failed: map[Kind]bool{}}
}

// fillEpoch is told the epoch a kind's publish read. A new one starts the
// fill again: the hub seals every record anew.
func (p *Publisher) fillEpoch(epoch uint32) {
	now := p.mono()
	p.mu.Lock()
	defer p.mu.Unlock()
	f := &p.fill
	if !f.started || f.epoch == epoch {
		return
	}
	if f.epoch != 0 {
		refill := f.ready || f.refill
		*f = newFill(f.transport, now)
		f.refill = refill
	}
	f.epoch = epoch
}

// countFill is the count pass: it reads every source of the kinds outside
// firstOfFill and keeps the number of items only. A kind with a failed read is
// left out (the publish that follows reports it); a stop leaves no count.
func (p *Publisher) countFill(ctx context.Context) {
	p.mu.Lock()
	done := p.fill.counted != nil
	p.mu.Unlock()
	if done || ctx.Err() != nil {
		return
	}
	counts := map[Kind]int{}
	for _, k := range p.sourceKinds() {
		if slices.Contains(firstOfFill, k) {
			continue
		}
		var (
			n   int
			err error
		)
		for _, s := range p.sourcesOf(k) {
			if ctx.Err() != nil {
				return
			}
			var items []Item
			if items, err = s.Items(ctx); err != nil {
				break
			}
			n += len(items)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			p.failLog.Printf("hub slices: %s source failed (%s): kind not counted for the first load", k, logreason.With(errClass(err), err))
			continue
		}
		counts[k] = n
	}
	p.mu.Lock()
	p.fill.counted = counts
	p.mu.Unlock()
	p.firstLoadChanged()
}

// noteFill records what kind k's publish did for the fill: through (records
// skipped or refused for good do not matter), an own failure, or neither (a
// stop, a moved epoch or a refusal of the whole transport says nothing of k).
// A kind Missing names leaves it once it goes through.
func (p *Publisher) noteFill(ctx context.Context, k Kind, sourceFailed bool, err error) {
	through := err == nil && !sourceFailed
	if !through && (ctx.Err() != nil || cycleWide(err) || errors.Is(err, errEpochMoved)) {
		return
	}
	p.mu.Lock()
	f := &p.fill
	if !f.started {
		p.mu.Unlock()
		return
	}
	changed := false
	if through {
		f.through[k] = true
		delete(f.failed, k)
		if slices.Contains(f.missing, k) {
			f.missing = slices.DeleteFunc(f.missing, func(m Kind) bool { return m == k })
			changed = true
		}
	} else {
		f.failed[k] = true
	}
	p.mu.Unlock()
	if changed {
		p.firstLoadChanged()
	}
}

// voidFailures drops the own failures of the kinds a refusal of the whole
// transport stopped: the one it hit and those due after it. Nothing is known
// of them on a transport that works, so each must fail on its own again
// before the fill can end without it; Run retries them within its backoff.
// A kind tried earlier in the same cycle keeps its outcome.
func (p *Publisher) voidFailures(kinds []Kind) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range kinds {
		delete(p.fill.failed, k)
	}
}

// endFill is called at the end of a cycle that nothing cut short: the fill
// is ready once every kind went through, or once firstLoadHold is over and
// each kind that did not has failed on its own.
func (p *Publisher) endFill() {
	now, kinds := p.mono(), p.sourceKinds()
	p.mu.Lock()
	f := &p.fill
	if !f.started || f.ready || f.epoch == 0 {
		p.mu.Unlock()
		return
	}
	var missing []Kind
	ready := true
	for _, k := range kinds {
		if f.through[k] {
			continue
		}
		missing = append(missing, k)
		ready = ready && f.failed[k] && now.Sub(f.startedAt) >= firstLoadHold
	}
	if ready {
		f.ready, f.missing = true, missing
	}
	p.mu.Unlock()
	if ready {
		p.firstLoadChanged()
	}
}

func (p *Publisher) firstLoadChanged() {
	if p.c.OnFirstLoad != nil {
		p.c.OnFirstLoad()
	}
}
