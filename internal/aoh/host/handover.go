package host

import (
	"context"
	"errors"
	"log"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
)

// gate is the takeover gate (spec §6.1 "Handover is tied to the previous
// writer's last batch"). At an epoch this host has no gate for, the target
// of every other writer w of this baseline is the larger of the record's
// final_seq[w] and the newest complete seq of w in this tick's pull, which
// ran after the take: a hand-back names its last seq in final_seq, and an
// expiry (the holder gone quiet) has only what the zone shows. The gate is
// saved before it can open, so a restart at the same epoch keeps it; it
// opens once handback_applied reaches every target.
//
// Failure: an error saving the gate leaves it closed (HeldNow false) and
// the next tick saves the same target again before it may open. A restart with a damaged state file computes
// the gate again from a pull from 0, which covers the same seqs.
func (h *Host) gate(_ context.Context, r *tickResult) error {
	epoch := r.rec.Epoch
	if h.st.Takeover == nil || h.st.Takeover.Epoch != epoch {
		target := map[string]uint64{}
		for w, s := range r.rec.FinalSeq {
			if w != h.cfg.Self {
				target[w] = s
			}
		}
		for _, b := range r.batches {
			if b.Host != h.cfg.Self && b.BaselineID == h.cfg.BaselineID {
				target[b.Host] = max(target[b.Host], b.SeqTo)
			}
		}
		if len(target) == 0 {
			target = nil
		}
		h.st.Takeover = &takeover{Epoch: epoch, Target: target}
		h.gateUnsaved = true
		log.Printf("aoh host: takeover gate at epoch %d over %d writers", epoch, len(target))
	}
	if h.gateUnsaved {
		// The target this tick computed stays; it is saved before the
		// gate can open, retried each tick until the save succeeds.
		if err := h.file.save(h.st); err != nil {
			h.mu.Lock()
			h.gateEpoch = 0
			h.mu.Unlock()
			return err
		}
		h.gateUnsaved = false
	}
	if !r.relayNow.IsZero() {
		h.tailClock(r)
	}
	open := true
	for w, s := range h.st.Takeover.Target {
		if a := r.applied[[2]string{w, h.cfg.BaselineID}]; a < s {
			open = false
			if !r.inPull[w] {
				h.askTail(w, a+1, r.relayNow)
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if open {
		if h.gateEpoch != epoch {
			log.Printf("aoh host: takeover gate open at epoch %d", epoch)
		}
		h.gateEpoch = epoch
	} else {
		h.gateEpoch = 0
	}
	return nil
}

// tailClock starts askTail's clock at the first pull of the gate (a
// stored gate from before the clock was kept starts it at this tick) and
// restarts it whenever a target writer's applied seq moved: the tail is
// coming, nothing is lost yet.
func (h *Host) tailClock(r *tickResult) {
	g := h.st.Takeover
	moved := false
	for w := range g.Target {
		a := r.applied[[2]string{w, h.cfg.BaselineID}]
		if a > g.Seen[w] {
			moved = true
		}
		if g.Seen == nil {
			g.Seen = map[string]uint64{}
		}
		g.Seen[w] = a
	}
	if g.At.IsZero() || moved {
		g.At = r.relayNow
	}
}

// askTail asks writer for its seqs starting at from when the gate has
// waited ResendAfter with no progress and none of writer's seqs is in the
// pull (a seq there waiting, for a gap, a parent or a sign-in, has its own
// rule): the tail the gate waits for may be gone from the relay with
// nothing shipped after it, so no gap shows in the pull and no other ask
// would ever go out. The peer's answer (a resend, or ResendGone and a
// reseed) moves the gate on; addAsk repeats the ask every ResendAfter, so
// a resend that expired again is asked again.
func (h *Host) askTail(writer string, from uint64, now time.Time) {
	if !journal.ResendDue(h.st.Takeover.At, now) {
		return
	}
	h.addAsk(writer, h.cfg.BaselineID, from, now)
}

// handback answers a hand-back request (spec §6.2): from the tick that sees
// handback_requested no gated phase starts (HeldNow false); once the open
// one ended, the tail ships and the lease is released with final_seq
// {self: last shipped seq}, ReleaseHandback.
//
// Failure: a ship error leaves the lease held and the hand-back under way;
// the next tick ships again. A release error leaves it pending in the
// lease (not held; its Tick retries it). ErrFenced after Release is
// "released or lost": no more writes either way. A restart mid-way finds
// handback_requested on the record again and starts over.
func (h *Host) handback(ctx context.Context, r *tickResult) {
	if r.state != lease.Held || !r.recOK {
		return
	}
	if r.rec.HandbackRequested {
		h.latchHandback(r.rec.Epoch)
	} else if h.cfg.Seeder != nil && h.cfg.Seeder.Yield() && h.st.PeerAppliedSeq > h.yieldedAt {
		// This host's reseed waits for a producer that needs the lease:
		// hand it over as to a request (Task 17). Once per peer record:
		// a peer that answered Wait and went quiet (idle, stopped) does
		// not get the lease handed to it again on every re-take; its next
		// record (it is awake) does.
		log.Printf("aoh host: handing the lease over to the reseed's producer")
		h.yieldedAt = h.st.PeerAppliedSeq
		h.latchHandback(r.rec.Epoch)
	}
	h.mu.Lock()
	going, running, voidOwed := h.handingBack, h.running || h.calls > 0, h.voidPending
	h.mu.Unlock()
	if !going || voidOwed {
		// A void pass still owed: a ship now packs under the old cut and
		// holds back fenced rows, so its final_seq could miss them.
		return
	}
	h.writeHeldNow([]string{ReasonHandingBack})
	if running {
		return // PhaseEnd or the last CallEnd kicks the next tick
	}
	h.writer.Epoch = r.rec.Epoch
	_, drained, err := h.shipAll(ctx)
	if err != nil {
		log.Printf("aoh host: hand-back ship: %v", err)
		return
	}
	if !drained {
		return // a tail longer than one tick's rounds: the rest ships next tick
	}
	var left bool
	left, err = h.unshipped(ctx)
	if err != nil {
		log.Printf("aoh host: hand-back: %v", err)
		return // read again next tick
	}
	if left {
		return // the rest ships next tick
	}
	last, err := h.shippedSeq(ctx)
	if err != nil {
		log.Printf("aoh host: hand-back: %v", err)
		return
	}
	err = h.lease.Release(ctx, map[string]uint64{h.cfg.Self: last}, lease.ReleaseHandback)
	switch {
	case err == nil:
		log.Printf("aoh host: handed back at epoch %d, final seq %d", r.rec.Epoch, last)
	case errors.Is(err, lease.ErrFenced):
		log.Printf("aoh host: hand-back at epoch %d: released or lost", r.rec.Epoch)
	default:
		log.Printf("aoh host: hand-back release pending: %v", err)
	}
}

// latchHandback starts a hand-back: from here no gated phase starts.
func (h *Host) latchHandback(epoch uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.handingBack {
		h.handingBack = true
		log.Printf("aoh host: hand-back requested at epoch %d", epoch)
	}
}

// endHandback ends a hand-back once the lease is not held.
func (h *Host) endHandback() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handingBack = false
	h.gateEpoch = 0
}

// requestHandback is the primary's side (spec §6.2): while another host
// holds the lease, this host is caught up (nothing pulled waits, nothing
// incomplete) and the holder's format is not newer, it asks for the lease.
// ErrHandbackDeferred (the holder went quiet: its lease runs out) and any
// error are tried again next tick.
func (h *Host) requestHandback(ctx context.Context, r *tickResult) {
	if h.cfg.Self != h.cfg.Primary || r.state != lease.HeldByOther || !r.recOK {
		return
	}
	if r.rec.Format > h.format {
		r.reason(ReasonFormatMismatch)
		return
	}
	if r.waiting > 0 || r.incomplete > 0 {
		r.reason(ReasonCatchingUp)
		return
	}
	if h.cfg.Seeder != nil {
		// A reseed of this host's own is open: its producer holds the
		// lease to ship the seed (it may be why this host yielded it), so
		// asking now would take the lease back before the seed lands.
		if ok, why := h.cfg.Seeder.Ready(); !ok {
			r.reason(why)
			return
		}
	}
	err := h.lease.RequestHandback(ctx)
	switch {
	case errors.Is(err, lease.ErrFormatNewer):
		r.reason(ReasonFormatMismatch) // the holder moved to a newer build since the Tick
	case err != nil && !errors.Is(err, lease.ErrHandbackDeferred):
		log.Printf("aoh host: requesting the lease: %v", err)
	}
}
