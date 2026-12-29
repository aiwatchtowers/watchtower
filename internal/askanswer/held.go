package askanswer

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"watchtower/internal/asks"
)

// HeldStore keeps the held answers' ids across a restart (the hub's
// *state.Store, hub_meta).
type HeldStore interface {
	Meta(key string) (string, bool, error)
	SetMeta(key, value string) error
}

// HeldMetaKey is the hub's HeldStore key of the held answers (Deps.HeldKey's
// default): ask, session and run ids only (no content); the line is rebuilt
// from owner_asks at start.
const HeldMetaKey = "handlers_held_asks"

// heldLine is a line waiting for its session to leave a permission prompt, a
// failed state read or the owner's draft (SessionLineDelivery's held line):
// never typed into a later launch (that launch's brief lists the answer).
// An ask's line (askID set) is kept in Held; a line of no ask
// (DeliverLine) lives in memory only.
type heldLine struct {
	id               uint64 // this Answerer's own handle on the entry
	askID, sessionID int64
	// roundID is a review round's line (DeliverRoundLine): its retry
	// reports under it.
	roundID int64
	// native lets the line go to the agent's own channel, on every try
	// (an answer's line and a round's line).
	native bool
	// run is the launch the line was meant for, when known (pinned): a line
	// held because the host could not be read has none yet.
	run    uint64
	pinned bool
	line   string
	// notAfter, for a held line with no pinned run, is when the answer was
	// stored: a launch started after it already lists the answer in its
	// brief, so the line never goes into it.
	notAfter time.Time
	// once marks a line that is never kept for later (DeliverLineOnce).
	once bool
	// noCopy keeps the line off the owner's clipboard (Hooks.NoPasteMode).
	noCopy bool
	// still, when set, is asked right before every try to type the line:
	// false drops it (DeliverLineUnsure).
	still func() bool
	// done, when set, hears the final outcome of the held line
	// (DeliverLineTracked).
	done func(delivery string)
	// returnHeld, when set, takes DeliverResult.ReturnHeld of the try made
	// while the caller waits (Answer); a held line's retry has nobody to tell.
	returnHeld *bool
}

// heldRecord is a held answer as Held keeps it. Sending marks one a retry
// is trying: a restart never sends it again (it may have been written).
type heldRecord struct {
	Ask     int64  `json:"ask"`
	Session int64  `json:"session"`
	Run     uint64 `json:"run"`
	Pinned  bool   `json:"pinned"`
	Sending bool   `json:"sending,omitempty"`
}

// HeldDone is the final outcome of a held answer line (AskID) or round line
// (RoundID) that a retry settled; Delivery is never DeliveryHeld.
type HeldDone struct {
	AskID, RoundID int64
	Delivery       string
}

func (a *Answerer) hold(line heldLine) {
	if line.once {
		return
	}
	line.returnHeld = nil // its caller has its answer; a retry has none waiting
	a.mu.Lock()
	defer a.mu.Unlock()
	// Held again by its own retry: the sending record goes in the same
	// save, so a restart never finds the line twice.
	a.dropSendingLocked(line.id)
	a.seq++
	line.id = a.seq
	a.held = append(a.held, line)
	a.saveHeldLocked()
}

func (a *Answerer) dropSendingLocked(id uint64) bool {
	for i, l := range a.sending {
		if l.id == id {
			a.sending = append(a.sending[:i:i], a.sending[i+1:]...)
			return true
		}
	}
	return false
}

// saveHeldLocked writes the held answers' ids to Held, so a restart
// (session-host keeps the sessions) still delivers them. Called with a.mu.
func (a *Answerer) saveHeldLocked() {
	if a.d.Held == nil {
		return
	}
	recs := make([]heldRecord, 0, len(a.held)+len(a.sending)+len(a.unmarked))
	for _, l := range a.held {
		if l.askID != 0 {
			recs = append(recs, heldRecord{Ask: l.askID, Session: l.sessionID, Run: l.run, Pinned: l.pinned})
		}
	}
	for _, l := range a.sending {
		if l.askID != 0 {
			recs = append(recs, heldRecord{Ask: l.askID, Session: l.sessionID, Run: l.run, Pinned: l.pinned, Sending: true})
		}
	}
	recs = append(recs, a.unmarked...)
	b, err := json.Marshal(recs)
	if err == nil {
		err = a.d.Held.SetMeta(a.d.HeldKey, string(b))
	}
	if err != nil {
		log.Printf("askanswer: held answers not kept (%d)", len(recs))
	}
}

// loadHeld rebuilds the held answers at start: each kept id whose ask is
// still answered (not delivered by the brief since) in the same session gets
// its line again from owner_asks, native as on its first try (Held keeps
// answer lines only). A record a retry was sending when the process ended is
// never sent again: the ask, if still answered, is marked line_unknown; a
// mark that fails keeps the record (still never sent) for a later try.
func (a *Answerer) loadHeld() {
	if a.d.Held == nil {
		return
	}
	raw, ok, err := a.d.Held.Meta(a.d.HeldKey)
	if err != nil || !ok {
		if err != nil {
			log.Printf("askanswer: held answers not read")
		}
		return
	}
	var recs []heldRecord
	if err := json.Unmarshal([]byte(raw), &recs); err != nil {
		log.Printf("askanswer: held answers unreadable")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, rec := range recs {
		if rec.Sending {
			if err := a.d.DB.MarkAskLineUnknown(rec.Ask); err != nil {
				log.Printf("askanswer: ask %d: line_unknown not written, kept for a later try: %v", rec.Ask, err)
				a.keepUnmarkedLocked(rec)
			}
			continue
		}
		ask, err := a.d.DB.GetOwnerAskByID(rec.Ask)
		if err != nil || ask.Status != "answered" || !ask.SessionID.Valid || ask.SessionID.Int64 != rec.Session ||
			ask.AutomationRunID.Valid {
			continue
		}
		ans, err := asks.ParseAnswer([]byte(ask.Answer))
		if err != nil {
			log.Printf("askanswer: ask %d: held answer unreadable", rec.Ask)
			continue
		}
		a.seq++
		a.held = append(a.held, heldLine{id: a.seq, askID: rec.Ask, sessionID: rec.Session, run: rec.Run, pinned: rec.Pinned,
			line: asks.DeliveryLine(rec.Ask, ask.Kind, ans), native: true})
	}
	a.saveHeldLocked()
}

// DeliverHeld tries every held line again (after a read of the session
// states): one whose session still waits on a permission prompt, or whose
// host or state cannot be read, is held again; one whose session stopped or
// runs another launch goes nowhere — the session's brief lists it. Lines are
// grouped by session, one goroutine per session (a blocked session never
// holds another), in order inside a group; it returns when all have ended.
// A session another retry delivers into is left to that retry. Each line
// leaves the queue just before its own delivery and its record stays in
// Held, marked sending, until the try ends, so neither an overlapping call
// nor a restart mid-delivery sends a line twice.
func (a *Answerer) DeliverHeld(ctx context.Context) {
	a.deliverHeld(ctx, func(heldLine) bool { return true })
}

// RetryHeld tries the held paste lines in the caller, as DeliverHeld does,
// and the native ones in the background (a native delivery may wait for the
// agent's confirmation): one background retry at a time, and a call during
// it gives exactly one more after it. Wait waits for it.
func (a *Answerer) RetryHeld(ctx context.Context) {
	a.deliverHeld(ctx, func(l heldLine) bool { return !l.native })
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.retrying {
		a.again = true
		return
	}
	if !a.hasNativeLocked() {
		return
	}
	a.retrying = true
	a.wg.Add(1)
	go a.retryNative(ctx)
}

func (a *Answerer) retryNative(ctx context.Context) {
	defer a.wg.Done()
	for {
		a.deliverHeld(ctx, func(l heldLine) bool { return l.native })
		a.mu.Lock()
		if !a.again || ctx.Err() != nil {
			a.retrying, a.again = false, false
			a.mu.Unlock()
			return
		}
		a.again = false
		a.mu.Unlock()
	}
}

func (a *Answerer) hasNativeLocked() bool {
	for _, l := range a.held {
		if l.native {
			return true
		}
	}
	return false
}

// Wait returns once RetryHeld's background retry has ended. The caller stops
// calling RetryHeld first (and cancels its context to end a blocked one).
func (a *Answerer) Wait() { a.wg.Wait() }

// HeldAsks lists the asks whose line still waits here (held, or being
// tried), those reloaded at start included.
func (a *Answerer) HeldAsks() []int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []int64
	for _, ls := range [][]heldLine{a.held, a.sending} {
		for _, l := range ls {
			if l.askID != 0 {
				out = append(out, l.askID)
			}
		}
	}
	return out
}

// keepUnmarkedLocked keeps an ask whose line_unknown write failed, once.
func (a *Answerer) keepUnmarkedLocked(rec heldRecord) {
	for _, r := range a.unmarked {
		if r.Ask == rec.Ask {
			return
		}
	}
	rec.Sending = true
	a.unmarked = append(a.unmarked, rec)
}

// markUnmarked writes line_unknown again for the asks a failed write left
// (the write runs outside mu); one that is written leaves Held.
func (a *Answerer) markUnmarked() {
	a.mu.Lock()
	todo := append([]heldRecord(nil), a.unmarked...)
	a.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	marked := map[int64]bool{}
	for _, rec := range todo {
		if err := a.d.DB.MarkAskLineUnknown(rec.Ask); err != nil {
			log.Printf("askanswer: ask %d: line_unknown still not written: %v", rec.Ask, err)
			continue
		}
		marked[rec.Ask] = true
	}
	if len(marked) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.unmarked[:0]
	for _, r := range a.unmarked {
		if !marked[r.Ask] {
			kept = append(kept, r)
		}
	}
	a.unmarked = kept
	a.saveHeldLocked()
}

// deliverHeld tries the held lines pick selects, grouped by session; it
// first marks again the asks a failed line_unknown write left.
func (a *Answerer) deliverHeld(ctx context.Context, pick func(heldLine) bool) {
	a.markUnmarked()
	a.mu.Lock()
	groups := map[int64][]heldLine{}
	var order []int64
	for _, l := range a.held {
		if !pick(l) {
			continue
		}
		if _, mine := groups[l.sessionID]; !mine {
			if a.busy[l.sessionID] {
				continue // another retry delivers into it
			}
			order = append(order, l.sessionID)
			a.busy[l.sessionID] = true
		}
		groups[l.sessionID] = append(groups[l.sessionID], l)
	}
	a.mu.Unlock()
	var wg sync.WaitGroup
	for _, sid := range order {
		wg.Add(1)
		go func(sid int64, lines []heldLine) {
			defer wg.Done()
			defer func() {
				a.mu.Lock()
				delete(a.busy, sid)
				a.mu.Unlock()
			}()
			for _, line := range lines {
				a.retryOne(ctx, line)
			}
		}(sid, groups[sid])
	}
	wg.Wait()
}

// retryOne is one held line's try; its final outcome (anything but held)
// goes to OnHeldDone.
func (a *Answerer) retryOne(ctx context.Context, line heldLine) {
	if !a.takeHeld(line) {
		return // an overlapping call took it
	}
	delivery := a.tryHeld(ctx, line)
	a.mu.Lock()
	if a.dropSendingLocked(line.id) {
		a.saveHeldLocked()
	}
	a.mu.Unlock()
	switch delivery {
	case "", DeliveryHeld:
		return
	case DeliveryCannotType:
		log.Printf("askanswer: ask %d: held line cannot be typed", line.askID)
	}
	if line.done != nil {
		line.done(delivery)
	}
	if a.d.OnHeldDone != nil && (line.askID != 0 || line.roundID != 0) {
		a.d.OnHeldDone(HeldDone{AskID: line.askID, RoundID: line.roundID, Delivery: delivery})
	}
}

// tryHeld delivers a taken line; "" when its ask could not be read (its
// outcome stays open: the next start settles it).
func (a *Answerer) tryHeld(ctx context.Context, line heldLine) string {
	line, status := a.stillAnswered(line)
	switch status {
	case "":
		return ""
	case "delivered":
		// The agent read the answer meanwhile (get_ask or its brief).
		return DeliverySubmitted
	case "answered":
		return a.deliver(ctx, line)
	}
	return DeliveryNoSession
}

// takeHeld moves line from the held set to the sending one (its record stays
// in Held, marked); false when it was no longer held.
func (a *Answerer) takeHeld(line heldLine) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, l := range a.held {
		if l.id == line.id {
			a.held = append(a.held[:i:i], a.held[i+1:]...)
			a.sending = append(a.sending, l)
			a.saveHeldLocked()
			return true
		}
	}
	return false
}

// stillAnswered re-reads an ask's line right before it is typed: status is
// "answered" when it goes (still answered, not read by the agent or
// delivered by the brief, not withdrawn, in the same session; its
// answered_at bounds an unpinned line's launch), the ask's status otherwise
// ("moved" for another session), "" when it could not be read. A line of no
// ask always goes.
func (a *Answerer) stillAnswered(line heldLine) (heldLine, string) {
	if line.askID == 0 {
		return line, "answered"
	}
	ask, err := a.d.DB.GetOwnerAskByID(line.askID)
	if err != nil {
		return line, ""
	}
	if ask.Status != "answered" {
		return line, ask.Status
	}
	if !ask.SessionID.Valid || ask.SessionID.Int64 != line.sessionID {
		return line, "moved"
	}
	if at, err := time.Parse(answeredAtLayout, ask.AnsweredAt); err == nil {
		line.notAfter = at
	}
	return line, "answered"
}
