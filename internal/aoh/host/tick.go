package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// tickResult is what one tick found, for the status and the steps after
// the pull.
type tickResult struct {
	state      lease.State
	rec        lease.Record
	recOK      bool
	reasons    []string
	pulled     bool
	batches    []journal.Batch
	waiting    int
	incomplete int
	inPull     map[string]bool // writers with a batch in this pull not applied (waiting or incomplete)
	shipWait   bool
	applied    map[[2]string]uint64 // writer, baseline → applied seq, after the applies
	relayNow   time.Time            // the pull's relay time (zero: no pull)
	seq        uint64               // this tick's number (ticksStarted)
	stampErr   error                // the access stamps' outcome (applyStamps); nil: applied
	signalled  bool                 // stampErr handed to RefreshStamps (signalStampsLocked)
}

func (r *tickResult) markInPull(writer string) {
	if r.inPull == nil {
		r.inPull = map[string]bool{}
	}
	r.inPull[writer] = true
}

// relayFailed records a failed relay call of this tick: on the AOH a
// refusal (ErrZoneForbidden, ErrNotFound) is a suspected removal (Task 35,
// §6.5: nothing is erased on it); a refused write (write true) keeps it
// until a write goes through again (publishApplied). Anything else is the
// relay being unreachable.
func (h *Host) relayFailed(r *tickResult, err error, write bool) {
	if h.cfg.Role == journal.RoleAOH && (errors.Is(err, transport.ErrZoneForbidden) || errors.Is(err, transport.ErrNotFound)) {
		h.refused = h.refused || write
		r.reason(ReasonRemovedSuspected)
		return
	}
	r.reason(ReasonRelayUnreachable)
}

func (r *tickResult) reason(s string) {
	for _, x := range r.reasons {
		if x == s {
			return
		}
	}
	r.reasons = append(r.reasons, s)
}

// RunOnce runs one tick (Run's body): the offline steps, lease, pull and
// apply, seed, takeover gate, hand-back or hand-back request, ship, applied
// record, zone view and the holder's access stamps, prune and resend,
// cleaners, then the held-status file. Never call it while Run runs.
//
// A relay error at any step ends the tick's relay and database work there;
// the steps done stay done (each is safe alone) and the next tick goes on.
func (h *Host) RunOnce(ctx context.Context) {
	r := tickResult{stampErr: errStampsNotRead}
	h.mu.Lock()
	h.ticksStarted++
	r.seq = h.ticksStarted
	h.mu.Unlock()
	var t transport.Transport
	defer func() {
		h.finish(&r)
		h.unlinkTick(ctx, t)
	}()
	h.runOffline(ctx)

	t, admitted := h.cfg.Relay()
	h.relay.set(t)
	h.mu.Lock()
	h.hubOff = t == nil
	h.mu.Unlock()
	if t == nil {
		r.reason(ReasonHubOff)
		return
	}
	if k := h.cfg.KeyIntake; k != nil {
		sctx, cancel := context.WithTimeout(ctx, localStepBudget)
		err := k.Tick(sctx, t)
		cancel()
		if err != nil {
			log.Printf("aoh host: key intake: %v", err)
		}
		if errors.Is(err, peer.ErrNotDurable) {
			// The ring may still lose its current epoch to a power cut:
			// nothing is sealed under it (lease, applied, batches, tags)
			// until an intake confirms the ring on disk (the keeper's
			// KeyStore.Confirm, first thing every tick).
			return
		}
	}
	fenced := h.cfg.Unlink != nil && h.cfg.Unlink.Fenced()
	h.mu.Lock()
	h.fenced = fenced
	h.mu.Unlock()
	if fenced {
		// The removal is written (or this AOH is being wiped): nothing more
		// is sealed under a key the AOH holds, and the writer gate is shut
		// (heldLocked; the held-status file says not held at the tick's
		// end). The keeper above rotates the key out; the unlink hook
		// (deferred) goes on.
		return
	}
	h.lease.SetAdmitted(admitted)
	t0 := h.now()
	state, err := h.lease.Tick(ctx)
	r.state = state
	switch {
	case errors.Is(err, lease.ErrClockUnsynced):
		r.reason(ReasonClockUnsynced)
	case errors.Is(err, lease.ErrFormatNewer):
		r.reason(ReasonFormatMismatch)
	case errors.Is(err, lease.ErrRefusedNotAdmitted):
		r.reason(ReasonNotAdmitted)
	case errors.Is(err, lease.ErrFenced):
		log.Printf("aoh host: fenced: the lease went to another host")
	case err != nil:
		// On the AOH a refusal is removed, or a relay glitch: keep
		// everything, go on trying; the removal record (if any) is read by
		// the keeper all the same.
		h.relayFailed(&r, err, false)
		return
	}
	if h.refused {
		// A standby only reads the lease: a refusal of its last write
		// still stands until a write goes through.
		r.reason(ReasonRemovedSuspected)
	}
	r.rec, r.recOK = h.lease.Record()
	if state == lease.Held {
		h.mu.Lock()
		if e := r.rec.Epoch; r.recOK && e != h.heldEpoch {
			if h.heldEpoch != 0 {
				h.voidPending = true
			}
			h.heldEpoch = e
		}
		pending := h.voidPending
		h.mu.Unlock()
		voided := !pending
		if pending {
			if err := h.voidPass(ctx); err != nil {
				// Gated phases stay shut (heldLocked), the old cut stays
				// and no hand-back releases until it runs; the pull and
				// publish go on.
				log.Printf("aoh host: void pass after a lease gap: %v", err)
			} else {
				voided = true
			}
		}
		if voided {
			// Saved only once no void pass is owed: a crash before it
			// restarts with the old epoch and owes it again.
			h.mu.Lock()
			h.st.HeldEpoch = h.heldEpoch
			h.voidAfter = t0
			h.st.VoidAfter = t0
			h.mu.Unlock()
		}
		if pending && voided {
			// On disk before the gate can open: voidPending is cleared
			// only after the save, since a gate opened by an earlier tick
			// (a failed first void pass) would let a phase write that a
			// crash before the save then voids on restart.
			if err := h.file.save(h.st); err != nil {
				log.Printf("aoh host: saving the runner state after the void pass: %v", err)
			} else {
				h.mu.Lock()
				h.voidPending = false
				h.mu.Unlock()
			}
		}
		h.mu.Lock()
		pending = h.voidPending
		h.mu.Unlock()
		if !pending {
			if err := h.rewindTick(ctx); err != nil {
				// The gate stays shut (rewindOwed); the next held tick
				// tries again.
				log.Printf("aoh host: rewinding voided watermarks: %v", err)
			}
		}
		if r.recOK && r.rec.HandbackRequested {
			h.latchHandback(r.rec.Epoch) // before the pull: no phase starts meanwhile
			h.writeHeldNow([]string{ReasonHandingBack})
		}
	} else {
		h.endHandback()
	}

	h.tickLocal(ctx, t)
	if err := h.pullApply(ctx, &r); err != nil {
		log.Printf("aoh host: pull: %v", err)
		r.reason(ReasonRelayUnreachable)
		return
	}
	h.seedTick(ctx, t)
	if state == lease.Held {
		if err := h.gate(ctx, &r); err != nil {
			log.Printf("aoh host: takeover gate: %v", err)
			return
		}
	}
	h.handback(ctx, &r)
	h.requestHandback(ctx, &r)
	h.applyGated(ctx, t)
	if r.recOK {
		h.writer.Epoch = r.rec.Epoch
	}
	var shipped bool
	h.drained = false
	if h.cfg.Seeder == nil || !h.cfg.Seeder.HoldShip() {
		// A ship without the fence holds the fenced tables back: its empty
		// Pack says nothing of them, so it does not count as drained.
		held := fence{h}.HeldNow()
		var drained bool
		if shipped, drained, err = h.shipAll(ctx); err != nil {
			log.Printf("aoh host: ship: %v", err)
			h.relayFailed(&r, err, true)
			return
		}
		// Held before and after: the lease may run out mid-ship, and a
		// Pack after that holds the fenced tables back too.
		h.drained = drained && held && fence{h}.HeldNow()
	}
	if err := h.publishApplied(ctx, &r); err != nil {
		log.Printf("aoh host: applied record: %v", err)
		h.relayFailed(&r, err, true)
		return
	}
	if err := h.readView(ctx); err != nil {
		log.Printf("aoh host: zone view: %v", err)
		r.reason(ReasonRelayUnreachable)
		return
	}
	h.checkPeerFormat(&r)
	h.applyStamps(ctx, &r)
	if err := h.prune(ctx, shipped); err != nil {
		log.Printf("aoh host: prune: %v", err)
	}
	if err := h.serveResend(ctx); err != nil {
		log.Printf("aoh host: resend: %v", err)
	}
	h.clean(ctx)
}

// seedTick runs the seeder (Task 17) after the pull, with the zone view
// and the peer's record as last read. An error is logged and it runs
// again next tick; each of its steps is one transaction. While a rewind
// is owed (#3122) the seeder runs as fenced: a seed logged then would
// carry a voided watermark (and the rewind drops the key's unpacked log
// rows), so a new seed waits and says so (Wait), which keeps the lease
// talk going: a primary holding the lease hands it over, and this host,
// holding it, rewinds and then seeds.
func (h *Host) seedTick(ctx context.Context, t transport.Transport) {
	if h.cfg.Seeder == nil {
		return
	}
	h.mu.Lock()
	owed := h.rewindOwed
	h.mu.Unlock()
	s := SeedTick{T: t, Records: maps.Clone(h.st.View), PeerApplied: h.peerRec, Gone: h.peerGone(), Fenced: owed || !fence{h}.HeldNow(), Drained: h.drained}
	sctx, cancel := context.WithTimeout(ctx, localStepBudget)
	defer cancel()
	if err := h.cfg.Seeder.Tick(sctx, s); err != nil {
		log.Printf("aoh host: seed: %v", err)
	}
}

// peerGone says the peer served one of this host's open resend asks
// with seqs it no longer stores: the ask's writer, baseline and From
// match the peer's ResendGone.
func (h *Host) peerGone() bool {
	if h.peerRec == nil || h.peerRec.ResendGone == nil {
		return false
	}
	g := h.peerRec.ResendGone
	for _, a := range h.st.Asks {
		if a.Writer == g.Writer && a.BaselineID == g.BaselineID && a.From == g.From {
			return true
		}
	}
	return false
}

// localStepBudget bounds each host-local step per tick, so a provider that
// hangs (a sign-in's HTTP calls) cannot hold the pull, the ship and the
// next lease renew back; the step goes on next tick.
const localStepBudget = 30 * time.Second

// tickLocal runs the host-local tickers (any role, no lease needed) before
// the pull, so a sign-in finished now is in this tick's applied record.
func (h *Host) tickLocal(ctx context.Context, t transport.Transport) {
	for _, k := range h.cfg.Tickers {
		sctx, cancel := context.WithTimeout(ctx, localStepBudget)
		err := k.Tick(sctx, t)
		cancel()
		if err != nil {
			log.Printf("aoh host: host-local step: %v", err)
		}
	}
}

// runOffline runs the host-local database steps, each under the step
// budget.
func (h *Host) runOffline(ctx context.Context) {
	for _, o := range h.cfg.Offline {
		sctx, cancel := context.WithTimeout(ctx, localStepBudget)
		err := o.RunOffline(sctx)
		cancel()
		if err != nil {
			log.Printf("aoh host: host-local database step: %v", err)
		}
	}
}

// applyGated runs the appliers while this host holds (HeldNow), each
// under localStepBudget.
func (h *Host) applyGated(ctx context.Context, t transport.Transport) {
	held := func() bool { _, ok := h.HeldNow(); return ok }
	for _, a := range h.cfg.Appliers {
		if !held() {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, localStepBudget)
		err := a.Apply(sctx, t, held)
		cancel()
		if err != nil {
			log.Printf("aoh host: applier: %v", err)
		}
	}
}

// finish saves the runner state, sets the status and writes the
// held-status file.
func (h *Host) finish(r *tickResult) {
	if err := h.file.save(h.st); err != nil {
		log.Printf("aoh host: %v", err)
	}
	h.mu.Lock()
	if h.formatBlocked {
		r.reason(ReasonFormatMismatch)
	}
	if h.handingBack {
		r.reason(ReasonHandingBack)
	}
	if r.shipWait {
		r.reason(ReasonShipPending)
	}
	if h.cfg.Seeder != nil {
		if ready, why := h.cfg.Seeder.Ready(); !ready {
			r.reason(why)
		}
	}
	epoch, held := h.heldLocked()
	if e, ok := h.lease.HeldNow(); ok && !held && h.gateEpoch != e && !h.handingBack {
		r.reason(ReasonCatchingUp)
	}
	h.status = Status{Held: held, Epoch: epoch, Reasons: r.reasons, Waiting: r.waiting, Incomplete: r.incomplete}
	h.signalStampsLocked(r) // a tick that returned before applyStamps
	st := h.status
	h.mu.Unlock()
	h.writeHeldNow(r.reasons)
	if h.cfg.AfterTick != nil {
		snap := Snapshot{Status: st, Lease: r.state, Peer: h.st.PeerReport, PeerSeen: h.st.PeerAppliedAt}
		snap.Status.Reasons = append([]string(nil), st.Reasons...)
		snap.Record, snap.RecordOK = h.lease.Record()
		if snap.Lease == lease.Held && snap.RecordOK && snap.Record.Holder == "" {
			// Released this tick (a hand-back): the record says free.
			snap.Lease = lease.Free
		}
		h.cfg.AfterTick(snap)
	}
}

// writeHeldNow writes the held-status file from HeldNow and the lease's
// deadline.
func (h *Host) writeHeldNow(reasons []string) {
	s := heldStatus{Workspace: h.cfg.Workspace}
	if len(reasons) > 0 {
		s.Reason = reasons[0]
	}
	h.mu.Lock()
	epoch, held := h.heldLocked()
	h.mu.Unlock()
	if held {
		e, until, ok := h.lease.HeldUntil()
		id, err := h.bootID()
		if ok && e == epoch && err == nil {
			s = heldStatus{Held: true, Epoch: epoch, UntilBootNS: int64(until), BootID: id, Workspace: h.cfg.Workspace}
		}
	}
	if err := writeHeld(h.heldPath, s); err != nil {
		log.Printf("aoh host: %v", err)
	}
}

// pullApply pulls the peer's journal from the state's cursor and applies
// each batch in order. Waiting batches past ResendAfter and incomplete
// seqs past it become resend asks. The cursor moves only when every batch
// applied: a crash or an error between the pull and an apply pulls them
// again (Apply of an applied seq is a no-op).
func (h *Host) pullApply(ctx context.Context, r *tickResult) error {
	applied, err := journal.ReadApplied(ctx, h.cfg.DB)
	if err != nil {
		return err
	}
	pr, err := journal.Pull(ctx, h.relay, h.cfg.Zone, h.cfg.Keys, h.cfg.Self, h.st.PullCursor, applied)
	if errors.Is(err, transport.ErrTokenExpired) && h.st.PullCursor != 0 {
		// The relay no longer keeps the cursor: read the zone again from
		// 0; applied keeps every applied seq out, so nothing applies twice.
		log.Printf("aoh host: journal cursor expired; reading the zone again")
		h.st.PullCursor = 0
		pr, err = journal.Pull(ctx, h.relay, h.cfg.Zone, h.cfg.Keys, h.cfg.Self, 0, applied)
	}
	if err != nil {
		return err
	}
	r.pulled = true
	if h.afterPull != nil {
		if err := h.afterPull(); err != nil {
			return err // a test's crash between the pull and the apply
		}
	}
	r.batches = pr.Batches
	r.relayNow = pr.RelayNow
	r.incomplete = len(pr.Incomplete)
	all := len(pr.Incomplete) == 0
	blocked := false
	type wait struct {
		writer, baseline string
		savedAt          time.Time
	}
	var waits []wait
	for _, b := range pr.Batches {
		if b.Format > h.format {
			// Not applied, not retried hot: the cursor stays below it
			// and the gated phases stop (fail closed) until this build
			// is updated.
			blocked, all = true, false
			r.waiting++
			continue
		}
		b.ResendAskedAt = h.askedAt(b.Host, b.BaselineID, b.SeqFrom)
		res, err := journal.Apply(ctx, h.cfg.DB, journal.ApplyHost{Self: h.cfg.Self, Primary: h.cfg.Primary, RecipeDir: h.cfg.RecipeDir}, b, h.cfg.Accounts)
		if err != nil {
			log.Printf("aoh host: apply of seq %d failed: %v", b.SeqFrom, err)
			all = false
			r.waiting++
			r.reason(ReasonApplyFailed)
			continue
		}
		if res.Applied {
			continue
		}
		all = false
		r.waiting++
		r.markInPull(b.Host)
		switch res.Waiting {
		case journal.WaitShipPending:
			r.shipWait = true
		case journal.WaitGap, journal.WaitMissingParent:
			waits = append(waits, wait{b.Host, b.BaselineID, b.SavedAt})
		case journal.WaitUnmappedAccount:
			// Waits for this host's account map (a sign-in), not for
			// the peer: no resend would help.
		}
	}
	h.mu.Lock()
	h.formatBlocked = blocked
	h.mu.Unlock()

	after, err := journal.ReadApplied(ctx, h.cfg.DB)
	if err != nil {
		return err
	}
	r.applied = map[[2]string]uint64{}
	for _, a := range after {
		r.applied[[2]string{a.Writer, a.BaselineID}] = a.Seq
	}
	h.dropAnswered(r.applied)
	for _, w := range waits {
		if journal.ResendDue(w.savedAt, pr.RelayNow) {
			h.addAsk(w.writer, w.baseline, r.applied[[2]string{w.writer, w.baseline}]+1, pr.RelayNow)
		}
	}
	// An incomplete seq's ask starts at the writer's first seq not applied,
	// not at the incomplete seq: the seqs below it may be gone with no
	// complete batch above them to show the gap, and only an ask that
	// covers them gets ResendGone back (and the reseed). Seqs between that
	// are in the pull already are sent again, at most every ResendAfter
	// (one waiting on a sign-in too, until it applies): Ship keeps the
	// records that already landed, and asking from below never hides a
	// gone range.
	for _, inc := range pr.Incomplete {
		r.markInPull(inc.Host)
		if journal.ResendDue(inc.SavedAt, pr.RelayNow) {
			from := min(inc.Seq, r.applied[[2]string{inc.Host, inc.BaselineID}]+1)
			h.addAsk(inc.Host, inc.BaselineID, from, pr.RelayNow)
		}
	}
	if all {
		h.st.PullCursor = pr.Cursor
	}
	return nil
}

// voidPass packs once under the cut-off of the lease lost before this
// tick regained it (the fence reports not held while voidPending), so the
// rows written after that cut-off are void before the new epoch ships
// anything (journal.Pack). The tick clears voidPending once the spent cut
// is saved. It waits while a phase of the lost hold is still open: that
// phase may still write (an account's rows, then its watermark), and a
// write after the pass would ship under the new epoch as if processed
// under it (#3122); PhaseEnd kicks the next tick. Failure: voidPending
// stays set and the next tick runs it again; nothing gated runs meanwhile.
func (h *Host) voidPass(ctx context.Context) error {
	if h.beforeVoid != nil {
		if err := h.beforeVoid(); err != nil {
			return err
		}
	}
	h.mu.Lock()
	running := h.running
	h.mu.Unlock()
	if running {
		return errLostHoldPhase
	}
	last, err := h.shippedSeq(ctx)
	if err != nil {
		return err
	}
	_, err = h.writer.Pack(ctx, last+1)
	h.noteVoids(ctx)
	return err
}

// errLostHoldPhase: a gated phase opened under the lost hold is still
// running; it may still write rows or a watermark from past the void
// window, so the void pass and the rewind wait for it to end.
var errLostHoldPhase = errors.New("a phase opened before the lease was lost is still running")

// noteVoids sets rewindOwed when a projection key is under a sticky void
// (or the check fails: owed until a check says otherwise). Only Pack and
// Ship void, and only in this goroutine, so calling it after each keeps
// the gate shut from the void to its rewind: the lease cannot come back
// in between, since only this goroutine's tick renews it.
func (h *Host) noteVoids(ctx context.Context) {
	has, err := journal.HasVoidedWatermarks(ctx, h.cfg.DB)
	if err != nil {
		log.Printf("aoh host: %v", err)
	}
	if err != nil || has {
		h.mu.Lock()
		h.rewindOwed = true
		h.mu.Unlock()
	}
}

// rewindTick rewinds the watermarks of the keys under a sticky void
// (journal.RewindVoidedWatermarks) while this host holds the lease and no
// void pass is owed, with the gate shut by rewindOwed; it waits while a
// phase of the lost hold is still open. Failure: rewindOwed stays and the
// gate shut; a crash before the rewind commits leaves the keys marked, and
// New owes the rewind again; one after it leaves nothing owed.
func (h *Host) rewindTick(ctx context.Context) error {
	h.mu.Lock()
	owed, running := h.rewindOwed, h.running
	h.mu.Unlock()
	if !owed {
		return nil
	}
	if running {
		return errLostHoldPhase
	}
	if _, err := journal.RewindVoidedWatermarks(ctx, h.cfg.DB); err != nil {
		return err
	}
	h.mu.Lock()
	h.rewindOwed = false
	h.mu.Unlock()
	return nil
}

// askedAt is when a resend covering seq of writer's baseline was asked
// (zero: none), for Apply's orphan rule.
func (h *Host) askedAt(writer, baseline string, seq uint64) time.Time {
	for _, a := range h.st.Asks {
		if a.Writer == writer && a.BaselineID == baseline && a.From <= seq {
			if a.FirstAt.IsZero() {
				return a.AskedAt
			}
			return a.FirstAt
		}
	}
	return time.Time{}
}

// addAsk records a resend ask from from, at relay time now: a new one, a
// lower From (its orphan clock starts again), or a repeat once
// ResendAfter passed since the last (the clock keeps the first ask).
func (h *Host) addAsk(writer, baseline string, from uint64, now time.Time) {
	for i, a := range h.st.Asks {
		if a.Writer != writer || a.BaselineID != baseline {
			continue
		}
		switch {
		case from < a.From:
			// Widened to seqs never asked for: their orphan clock starts
			// now (a widening only goes down, toward the applied seq, so it
			// cannot keep the clock from running out).
			h.st.Asks[i] = ask{writer, baseline, from, now, now}
		case now.Sub(a.AskedAt) >= journal.ResendAfter:
			first := a.FirstAt
			if first.IsZero() {
				first = a.AskedAt
			}
			h.st.Asks[i] = ask{writer, baseline, a.From, now, first}
		}
		return
	}
	h.st.Asks = append(h.st.Asks, ask{writer, baseline, from, now, now})
}

// dropAnswered drops the asks whose From has applied.
func (h *Host) dropAnswered(applied map[[2]string]uint64) {
	keep := h.st.Asks[:0]
	for _, a := range h.st.Asks {
		if applied[[2]string{a.Writer, a.BaselineID}] < a.From {
			keep = append(keep, a)
		}
	}
	h.st.Asks = keep
	if len(keep) == 0 {
		h.st.Asks = nil
	}
}

// shippedSeq is the last seq of this host's baseline marked shipped.
func (h *Host) shippedSeq(ctx context.Context) (uint64, error) {
	var s int64
	err := h.cfg.DB.QueryRowContext(ctx, `SELECT COALESCE((SELECT shipped_seq FROM handback_ship_state WHERE baseline_id = ?), 0)`, h.cfg.BaselineID).Scan(&s)
	if err != nil {
		return 0, fmt.Errorf("aoh host: reading the shipped seq: %w", err)
	}
	return uint64(s), nil
}

// unshipped says whether a seq of this host's baseline is stored and not
// shipped.
func (h *Host) unshipped(ctx context.Context) (bool, error) {
	var n int
	err := h.cfg.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_batches WHERE baseline_id = ? AND shipped = 0`, h.cfg.BaselineID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("aoh host: counting unshipped seqs: %w", err)
	}
	return n > 0, nil
}

// shipAll packs and ships until nothing stored is unshipped (bounded by
// maxShipRounds). Ship runs in seq order and stops at the first failure,
// so the first unshipped seq is shipped_seq + 1. Failure: Pack and Ship
// keep what they did (journal); the next tick starts again from the
// first unshipped seq. shipped says whether a seq shipped; drained that
// the last Pack packed nothing, so nothing packable was left for this
// call (a tail past maxShipRounds is not drained, and
// the hand-back waits for the next tick rather than release a final_seq
// below it).
func (h *Host) shipAll(ctx context.Context) (shipped, drained bool, err error) {
	saver, ok := h.saver()
	if !ok {
		return false, false, nil // no workspace key yet: nothing can be sealed
	}
	for range maxShipRounds {
		last, err := h.shippedSeq(ctx)
		if err != nil {
			return shipped, false, err
		}
		bs, err := h.writer.Pack(ctx, last+1)
		h.noteVoids(ctx)
		if err != nil {
			return shipped, false, err
		}
		for _, b := range bs {
			err := h.writer.Ship(ctx, saver, b.SeqTo)
			h.noteVoids(ctx)
			if err != nil {
				return shipped, false, err
			}
			shipped = true
		}
		if len(bs) == 0 {
			// Only an empty Pack proves it: a short one may still leave
			// rows past its deferral cap for the next Pack.
			return shipped, true, nil
		}
	}
	return shipped, false, nil
}
