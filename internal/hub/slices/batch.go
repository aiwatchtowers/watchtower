package slices

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"watchtower/internal/hub/logreason"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
)

// The relay batch: every Save to the hosted relay costs a change
// notification, so a cycle on the relay sends the changed records of the
// kinds that are not urgent in one Save. Each kind is still read, sealed,
// recorded and settled on its own. These go on their own, as every kind does
// on CloudKit: the heartbeat (first while it is healthy, so that no other
// kind's refusal holds it back), the urgent kinds and PublishNow's (ahead of the batch), a kind
// with an asset file to upload or with more than a batch holds, a kind that
// only deletes, a kind of Publisher.alone (after the batch), and a newly
// linked phone's first cycle (its order and count are what the phone shows).
const (
	// batchBytes caps a batch so that it fits one request of the relay
	// transport (its budget is 960 KiB): a Save split over several requests
	// that fails part-way leaves the records of the earlier ones in the zone
	// with nothing recorded, and must not do that to several kinds.
	batchBytes = 768 << 10
	// batchRecordSlack over-counts a record's names and framing.
	batchRecordSlack = 512
)

// prepared is one kind read, diffed and sealed in a cycle, not saved yet.
type prepared struct {
	kind      Kind
	now       time.Time // the cycle's clock when the kind was started (its spacing)
	epoch     uint32
	readAt    time.Time      // when its source read began
	transport transport.Kind // of its first write ("" before it)
	known     map[string]state.SliceRecord
	seen      map[string]bool
	items     []Item
	resignal  map[string]bool
	saves     []transport.SaveItem
	pending   []pushed
	bytes     int  // what saves take of a batch, measured when it may join one
	queued    bool // sealed earlier in the cycle, its own Save still to come
	skipped   bool // a record of it was skipped
	wrote     bool // a record of it was saved or deleted
	recorded  bool // a save of it is in the slice state
	handled   []handledRecord
	doneAt    time.Time // when its own work ended, last its save or its delete
	// feedChanges is feedReads.changes before its source read (session_chat).
	feedChanges uint64
}

// handledRecord is the latency stamp of one record of a prepared kind, kept
// until the kind settles: when it was found as published or its save was
// recorded (wrote), the transport of that moment, and when the read behind
// its payload began.
type handledRecord struct {
	id        string
	readAt    time.Time
	transport transport.Kind
	doneAt    time.Time
	wrote     bool
}

// prepareKind reads and diffs pr's kind and seals what changed; nothing is
// written. ok is false when a source failed or keeps what is published.
func (p *Publisher) prepareKind(ctx cycleCtx, pr *prepared, rep *CycleReport) (ok bool, err error) {
	k := pr.kind
	if pr.epoch, err = latestEpoch(p.c.Store.Epochs()); err != nil {
		return false, err
	}
	p.trackEpoch(pr.epoch)
	p.fillEpoch(pr.epoch)
	if pr.known, err = p.c.Store.SliceHashes(string(k)); err != nil {
		return false, err
	}
	pr.readAt = p.clock()
	p.startFeedRead(pr)
	if pr.items, ok, err = p.readItems(ctx.read, k, p.sourcesOf(k), rep); !ok || err != nil {
		return false, err
	}
	if k == KindDeviceGrant {
		// A keybox payload carries epoch keys: wiped once sealed.
		defer func() {
			for _, it := range pr.items {
				clear(it.Payload)
			}
		}()
	}
	// A stop or a pause during the reads (the heartbeat's accounts read,
	// which may not heed ctx) writes nothing, whatever the transport does
	// with an ended ctx.
	if err := ctx.read.Err(); err != nil {
		return false, err
	}
	if k == KindAskAlert {
		pr.resignal = p.resignalWanted()
	}
	skipped := len(rep.Skipped)
	pr.saves, pr.pending, pr.seen = p.diffItems(pr, rep)
	pr.skipped = len(rep.Skipped) > skipped
	return true, nil
}

// finishKind saves what pr still has to save, in a Save of its own, and
// deletes the kind's gone records.
func (p *Publisher) finishKind(ctx cycleCtx, pr *prepared, rep *CycleReport) error {
	if err := ctx.read.Err(); err != nil {
		return err // it may have waited behind other kinds since it was read
	}
	if pr.queued {
		pr.now = p.clock()
		// Also with only deletes left: a kind of a retired epoch is not
		// through, its records are to be resealed.
		if err := p.sealedUnderLatest(pr); err != nil {
			return err
		}
	}
	skipped := len(rep.Skipped)
	defer func() { pr.skipped = pr.skipped || len(rep.Skipped) > skipped }()
	if len(pr.saves) > 0 {
		if err := p.saveChanged(ctx, pr, rep); err != nil {
			return err
		}
	}
	if pr.kind == KindAskAlert {
		// An alert asked for that the slice no longer has resolved before
		// it was signalled: nothing is left to write for it.
		p.resignalGone(pr.resignal, pr.items)
	}
	deleted, err := p.deleteGone(ctx, pr, rep)
	pr.wrote = pr.wrote || deleted
	if err != nil {
		return err
	}
	pr.doneAt = p.clock()
	return nil
}

// sealedUnderLatest is errEpochMoved when any of prs was sealed under an
// epoch retired since: such records must not go out.
func (p *Publisher) sealedUnderLatest(prs ...*prepared) error {
	epoch, err := latestEpoch(p.c.Store.Epochs())
	if err != nil {
		return err
	}
	if slices.ContainsFunc(prs, func(pr *prepared) bool { return pr.epoch != epoch }) {
		return errEpochMoved
	}
	return nil
}

// batchOrder is the order of a cycle that batches: the heartbeat, the urgent
// kinds, those of solo, then the rest, each in publishOrder, and last those of
// alone (nudged or not) in its order. A heartbeat in alone goes there too: one
// that keeps failing holds no other kind back. The urgent kinds keep their
// place.
func batchOrder(solo map[Kind]bool, alone []Kind) []Kind {
	rank := func(k Kind) int {
		switch {
		case slices.Contains(UrgentKinds, k):
			return 1
		case slices.Contains(alone, k):
			return 4 + slices.Index(alone, k)
		case k == KindHeartbeat:
			return 0
		case solo[k]:
			return 2
		default:
			return 3
		}
	}
	order := slices.Clone(publishOrder)
	slices.SortStableFunc(order, func(a, b Kind) int { return rank(a) - rank(b) })
	return order
}

// cycleRun is the state of one running cycle.
type cycleRun struct {
	p    *Publisher
	rep  *CycleReport
	todo []Kind // the cycle's kinds in order; Cycle walks it
	// solo is the kinds never batched: PublishNow's, and those of a batch
	// that failed.
	solo map[Kind]bool
	read []Kind // the kinds tried so far, in the order they were read
	// ready is the kinds of todo still to come that are sealed already.
	ready map[Kind]*prepared
	// group is the batch being collected: kinds of todo Cycle is past.
	group      []*prepared
	groupBytes int
	errs       []error
	published  int
}

func kindsOf(prs []*prepared) []Kind {
	out := make([]Kind, len(prs))
	for i, pr := range prs {
		out[i] = pr.kind
	}
	return out
}

// waiting is the kinds not saved yet when the cycle is before todo[i].
func (c *cycleRun) waiting(i int) []Kind { return append(kindsOf(c.group), c.todo[i:]...) }

// order is the order the cycle takes the kinds in.
func (c *cycleRun) order(newlyLinked bool) []Kind {
	switch {
	case newlyLinked:
		return fillOrder
	case c.rep.batched:
		return batchOrder(c.solo, c.p.alone)
	default:
		return publishOrder
	}
}

// batchable: pr has records to save and may share a Save. It measures pr.
func (c *cycleRun) batchable(pr *prepared) bool {
	if !c.rep.batched || len(pr.saves) == 0 || c.solo[pr.kind] || c.last(pr.kind) || pr.kind == KindHeartbeat || slices.Contains(UrgentKinds, pr.kind) {
		return false
	}
	if pr.bytes == 0 {
		for _, it := range pr.saves {
			if it.Record.AssetPath() != "" {
				return false
			}
			pr.bytes += len(it.Record.Envelope()) + batchRecordSlack
		}
	}
	return pr.bytes <= batchBytes
}

// last: k goes after the batch, on its own (Publisher.alone).
func (c *cycleRun) last(k Kind) bool {
	return c.rep.batched && slices.Contains(c.p.alone, k) && !slices.Contains(UrgentKinds, k)
}

// joinNow puts the kinds of a PublishNow that came in while todo[:i] were
// handled next, ahead of the kinds still waiting and of the batch (an applied
// action's answer is not held to the end of a full diff); a kind already read
// this cycle waits for Run, and so does one that goes last while a batch is
// unsaved. Before the count only firstOfFill kinds join; another keeps its
// mark and joins right after it.
func (c *cycleRun) joinNow(i int, linked, beforeCount bool) {
	done := slices.Clone(c.todo[:i])
	for k := range c.ready {
		done = append(done, k)
	}
	extra := c.p.takeNowDuring(done, func(k Kind) bool {
		return joinable(linked, k) && !(len(c.group) > 0 && c.last(k)) && (!beforeCount || slices.Contains(firstOfFill, k))
	})
	if len(extra) == 0 {
		return
	}
	c.rep.Joined = append(c.rep.Joined, extra...)
	for _, k := range extra {
		c.solo[k] = true
	}
	rest := slices.DeleteFunc(slices.Clone(c.todo[i:]), func(k Kind) bool { return slices.Contains(extra, k) })
	c.todo = append(append(c.todo[:i:i], extra...), rest...)
}

// requeue puts prs, sealed kinds of todo[:i], back in front of todo[i:], each
// to be finished on its own; next is the first one's place.
func (c *cycleRun) requeue(prs []*prepared, i int) (next int) {
	kinds := kindsOf(prs)
	for j, k := range kinds {
		c.solo[k] = true
		c.ready[k] = prs[j]
		prs[j].queued = true
	}
	before := slices.DeleteFunc(slices.Clone(c.todo[:i]), func(k Kind) bool { return slices.Contains(kinds, k) })
	next = len(before)
	c.todo = append(append(before, kinds...), c.todo[i:]...)
	return next
}

// saveGroup saves the batch in one Save and settles its kinds; one that also
// has records to delete is requeued for that. next is where Cycle goes on in
// todo, stop is true when the cycle ends here. A failure that depends on what
// was sent (a record the relay refuses the whole request for, the quota)
// requeues every kind, so that each gets its own Save and outcome (#1761). A
// batch refused whole (refusedWhole, judged over all its records) ends the
// cycle like a failed call: records of one kind refused in a batch that took
// others are that kind's skips. A pause has its grace for the batch as for any
// Save; one that outlives it is unrecorded for every kind of the batch.
func (c *cycleRun) saveGroup(ctx cycleCtx, i int) (next int, stop bool) {
	p, group := c.p, c.group
	c.group, c.groupBytes = nil, 0
	if len(group) < 2 || p.transportKind() != transport.KindRelay {
		return c.requeue(group, i), false
	}
	rest := append(kindsOf(group[1:]), c.todo[i:]...)
	var outs []transport.Outcome
	err := ctx.read.Err() // a stop or a pause: the batch does not begin
	if err == nil {
		err = p.sealedUnderLatest(group...)
	}
	if err == nil {
		err = ctx.read.Err() // a pause that came during the epoch lookup: no Save begins after it
	}
	if err == nil {
		var items []transport.SaveItem
		now := p.clock()
		for _, pr := range group {
			items = append(items, pr.saves...)
			pr.now = now // the spacing counts from the send
			p.noteWriteTransport(pr)
		}
		doing := "saving a batch (" + kindList(kindsOf(group)) + ")"
		if outs, err = p.c.Transport.Save(ctx.write, items); err != nil {
			err = fmt.Errorf("slices: %s: %w", doing, err)
		} else if len(outs) != len(items) {
			err = fmt.Errorf("slices: %s: %d outcomes for %d records", doing, len(outs), len(items))
		} else {
			err = refusedWhole(doing, group[0].pending[0].name, outs, c.rep)
		}
	}
	switch {
	case err == nil:
	case errors.Is(err, errEpochMoved) || c.stops(ctx, err):
		// The first kind stands for them all: the rest back off by Stop.
		c.setAlone(ctx, err, kindsOf(group)...)
		return i, c.settle(ctx, group[0], err, rest)
	default:
		p.failLog.Printf("hub slices: a batch of %d kinds failed (%s): each is saved on its own", len(group), logreason.With(errClass(err), err))
		return c.requeue(group, i), false
	}

	// Every kind is recorded before anything else goes out: the records are
	// in the zone.
	errs := make([]error, len(group))
	for j, pr := range group {
		n, skipped := len(pr.saves), len(c.rep.Skipped)
		pr.wrote, errs[j] = p.recordSaved(ctx, pr, outs[:n], c.rep)
		pr.skipped = pr.skipped || len(c.rep.Skipped) > skipped
		if pr.wrote {
			p.lastWrite[pr.kind] = pr.now
		}
		pr.saves, outs = nil, outs[n:]
	}
	if slices.ContainsFunc(errs, func(err error) bool { return errors.Is(err, errEpochMoved) }) {
		// The rotation wiped the hashes of the kinds recorded before it: they
		// are all resealed. A kind's own failure is reported as ever.
		var moved *prepared
		for j, pr := range group {
			switch {
			case errors.Is(errs[j], errEpochMoved):
				if moved == nil {
					moved = pr
				}
			case errs[j] != nil:
				c.settle(ctx, pr, errs[j], rest)
			}
		}
		return i, c.settle(ctx, moved, errEpochMoved, append(kindsOf(group), rest...))
	}
	var deletes []*prepared
	for j, pr := range group {
		if errs[j] == nil && len(pr.goneRecords()) > 0 {
			deletes = append(deletes, pr)
		}
	}
	rest = append(kindsOf(deletes), c.todo[i:]...)
	for j, pr := range group {
		if !slices.Contains(deletes, pr) && c.settle(ctx, pr, errs[j], rest) {
			stop = true
		}
	}
	if stop {
		return i, true
	}
	return c.requeue(deletes, i), false
}

// stops: err ends the cycle. In a cycle that batches the hub's quota does not:
// it depends on what a Save adds, and a kind it refuses must not keep those
// behind it from being tried.
func (c *cycleRun) stops(ctx cycleCtx, err error) bool {
	return ctx.caller.Err() != nil || ctx.cut(err) || cycleWide(err) && !(c.rep.batched && errors.Is(err, transport.ErrHubQuota))
}

// setAlone puts kinds, those of a Save that failed with err, at the end of
// Publisher.alone when their content may be why: a Save that never gets
// through, or the quota.
func (c *cycleRun) setAlone(ctx cycleCtx, err error, kinds ...Kind) {
	if !c.rep.batched || ctx.caller.Err() != nil || ctx.cut(err) || !cycleWide(err) || !errors.Is(err, transport.ErrUnavailable) && !errors.Is(err, transport.ErrHubQuota) {
		return
	}
	c.p.alone = append(slices.DeleteFunc(c.p.alone, func(k Kind) bool { return slices.Contains(kinds, k) }), kinds...)
}

// settle notes how kind pr went; stop is true when its failure ends the
// cycle, which leaves rest unfinished. A kind the pause cut off is not failed
// or retried.
func (c *cycleRun) settle(ctx cycleCtx, pr *prepared, err error, rest []Kind) (stop bool) {
	p, rep, k := c.p, c.rep, pr.kind
	if ctx.cut(err) {
		c.noteCut(pr)
		c.endPaused(append([]Kind{k}, rest...))
		return true
	}
	failed, moved := slices.Contains(rep.Failed, k), errors.Is(err, errEpochMoved)
	if err == nil {
		c.stamp(pr)
	}
	if err == nil && !failed && !slices.Contains(rep.Kept, k) {
		p.kindPublished(k)
		c.published++
	}
	if !moved {
		p.noteKindOutcome(k, err == nil && !failed && !pr.skipped, pr.now)
	}
	p.noteFill(ctx.caller, k, failed, err)
	if pr.wrote {
		p.lastWrite[k] = pr.now
	}
	if err == nil {
		p.alone = slices.DeleteFunc(p.alone, func(a Kind) bool { return a == k })
		return false
	}
	c.unfinished(k)
	c.setAlone(ctx, err, k)
	if moved {
		log.Printf("hub slices: epoch rotated while %s was sealed: the rest is resealed next cycle", k)
		rep.Aborted = true
		c.unfinished(rest...)
		return true
	}
	// One kind's failure (a record the transport refuses as too large,
	// a state write) does not hold the others back (#1761): the rest
	// still go and only this kind is retried. A stop (ctx) or a failure
	// of the whole transport or zone (cycleWide: the relay closed
	// mid-way, the bridge gone, rate limiting; see stops for the quota) ends
	// the cycle: every later kind would fail the same way, so they wait
	// for the retry.
	if rep.Errors == nil {
		rep.Errors = map[Kind]error{}
	}
	rep.Errors[k] = err
	c.errs = append(c.errs, err)
	if ctx.caller.Err() == nil && cycleWide(err) {
		// A kind read after k is after it, whenever k's Save went out. The
		// heartbeat's second place is its last: those before it were tried.
		at := len(c.read)
		for at > 0 && c.read[at-1] != k {
			at--
		}
		p.voidFailures(slices.Concat([]Kind{k}, c.read[at:], rest))
	}
	if !c.stops(ctx, err) {
		return false
	}
	c.unfinished(rest...)
	rep.Stop, rep.stopped = err, rest
	return true
}

// stamp gives the latency recorder pr's records, and pr's kind unless a record
// of it did not go out: one its source could not rebuild (Item.Keep, a kept
// kind) or one that was skipped. What was applied may be in that record, and
// the phone does not show it yet.
func (c *cycleRun) stamp(pr *prepared) {
	c.p.stampRecords(pr)
	if !pr.skipped && !slices.Contains(c.rep.Failed, pr.kind) && !slices.Contains(c.rep.Kept, pr.kind) {
		c.p.stampKind(pr)
	}
}

// unfinished adds kinds to the report's Unfinished, each once (a kept record
// already left its kind there).
func (c *cycleRun) unfinished(kinds ...Kind) {
	for _, k := range kinds {
		if !slices.Contains(c.rep.Unfinished, k) {
			c.rep.Unfinished = append(c.rep.Unfinished, k)
		}
	}
}

// noteCut accounts pr, a kind a pause cut off, for what it did before: a save
// counts as in any cycle, a refused record makes the kind stuck. Only the rest
// of it (its deletes) is left to the next diff.
func (c *cycleRun) noteCut(pr *prepared) {
	if pr.wrote {
		c.p.lastWrite[pr.kind] = pr.now
	}
	if pr.recorded {
		c.stamp(pr)
	}
	if pr.skipped {
		c.p.noteKindOutcome(pr.kind, false, pr.now)
	}
}

// endPaused notes the end of a cycle a pause cut off: left is the kinds it did
// not finish. Those saved in a batch, their deletes still to come, are
// accounted for the save.
func (c *cycleRun) endPaused(left []Kind) {
	c.rep.Aborted, c.rep.paused = true, true
	c.unfinished(left...)
	for _, k := range left {
		if pr := c.ready[k]; pr != nil {
			c.noteCut(pr)
		}
	}
}

// moreToDo says whether the cycle has a kind at todo[i], or a batch to save.
// At the end of both it adds the heartbeat's second place, at most once, when a
// restamp is due (heartbeatDueAgain) and neither a pause nor the caller ended
// the cycle. What the cycle published is noted first: the stamp starts the
// heartbeat's interval anew, so it carries this cycle's last_publish_at. That
// time stays if the second place is then cut off.
func (c *cycleRun) moreToDo(ctx cycleCtx, i int) bool {
	if i < len(c.todo) || len(c.group) > 0 {
		return true
	}
	if ctx.read.Err() != nil || !c.p.heartbeatDueAgain(c.todo, *c.rep) {
		return false
	}
	c.p.notePublished(len(c.read), c.published)
	c.todo = append(c.todo, KindHeartbeat)
	return true
}

// end ends the cycle. One a pause cut off moves LastPublishAt only when it
// finished a kind.
func (c *cycleRun) end() (CycleReport, error) {
	if !c.rep.paused || c.published > 0 {
		c.p.notePublished(len(c.read), c.published)
	}
	return *c.rep, errors.Join(c.errs...)
}
