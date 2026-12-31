// Package delivery is the daemon's agent-message deliverer (spec 2026-11-18
// §6.6, PROJ-23): it types each queued session_messages row into its
// receiving session through session-host's Deliver, behind the line gate
// the phone's lines use (sessionline), at most once. A message to a stopped
// session wakes it when agentbus.Wakeable allows (spec 2026-12-13 §4.4,
// wake.go), else waits for its next run. It lives apart from sessionmsg
// because it speaks the hub's session port types, which the MCP tools that
// queue messages cannot import.
package delivery

import (
	"context"
	"errors"
	"sync"
	"time"

	"watchtower/internal/agentbus"
	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/sessionstart"
	"watchtower/internal/sessionstate"
)

// TickInterval is how often the deliverer looks at the queue without a wake.
const TickInterval = 2 * time.Second

// HeldLifetime is how long a message (or a notice) may wait held by a live
// receiver before it fails, counted from when it was queued or, when later,
// from the start of the receiver's current run (a row that waited for that
// run is not old for it). A finish line waits as long as its parent row
// exists; QueuedLifetime still caps every other row from when it was queued.
const HeldLifetime = 24 * time.Hour

// submitSettle is the pause between the paste and its Return (the hub's).
const submitSettle = 500 * time.Millisecond

// holdPromptText is the host's hold reason for text in the prompt.
const holdPromptText = "prompt_has_text"

// Port is the deliverer's way into session-host (*sessionstart.Port). Runs
// is the host's list without ever starting a host (sessionstart.
// ErrHostNotRunning when none answers: nothing runs); Live and Deliver are
// called only for a session Runs lists. Resume reopens a stopped session
// with its stored conversation (a live run is answered as is); only a wake
// the deliverer allowed calls it.
type Port interface {
	Runs(ctx context.Context) (map[int64]time.Time, error)
	Wake(ctx context.Context, sessionID int64, g sessionstart.WakeGuard) error
	Live(ctx context.Context, sessionID int64) (handlers.LiveRun, bool, error)
	Deliver(ctx context.Context, r handlers.DeliverRequest) (handlers.DeliverResult, error)
	PromptState(ctx context.Context, sessionID int64, run uint64) (holds, known bool, err error)
}

var _ Port = (*sessionstart.Port)(nil)

// Deliverer delivers session_messages. Exactly one runs, in the daemon (the
// sync lock's single instance). A tick delivers to its recipients in
// parallel, one goroutine per recipient, each in queue order (#3436). Every
// write is one autocommit statement or one short transaction; none spans a
// Deliver.
type Deliverer struct {
	DB    *db.DB
	Port  Port
	Clock func() time.Time
	Log   func(string, ...any)
	// Maintain, when set, runs at the start of every Tick with the tick's
	// time: the agent bus's upkeep (cmd/sync.go agentBusUpkeep), on the
	// deliverer's one goroutine so it never races a claim.
	Maintain func(ctx context.Context, now time.Time)
	// FolderLock, when set, is taken around every wake (wake.go): a wake
	// never runs while a merge or a folder change does. Unset: no lock.
	FolderLock FolderLock
	// SessionLockWait bounds a wake's wait for the session's reopen lock,
	// held under FolderLock (0 = DefaultSessionLockWait): a busy session
	// defers the wake and lets the folders lock go.
	SessionLockWait time.Duration
	// Consent is the background-AI state a wake is gated on (BGAI-01);
	// nil reads aiconsent.Current, which fails closed (paused) when the
	// process has no config path. Delivery to a live run is not gated.
	Consent aiconsent.Reader

	once sync.Once
	wake chan struct{}
	// wakeMu keeps a tick's wakes one at a time across its recipients:
	// a wake reads the sessions the tick has woken so far (liveSet).
	wakeMu sync.Mutex
	// mu guards the maps below and a tick's wakes; it is never held over a
	// port call or a database write.
	mu        sync.Mutex
	submitted map[int64]time.Time // session → its last submitted line
	lastHold  map[int64]string    // message → why it was last held
	// notSent is message → the last ErrDeliverNotSent error logged for it,
	// so a row the host cannot be reached for logs once until that changes.
	notSent map[int64]string
	// oldHostLogged is session → the pid of the host without the row guard
	// whose refusal of its wake was logged (oldHost).
	oldHostLogged map[int64]int
	// started is when this deliverer first ticked; prevLive is the
	// sessions the last read of the host listed running; stoppedAt is
	// session → the first tick that found it no longer running (stopGrace).
	started   time.Time
	prevLive  map[int64]bool
	stoppedAt map[int64]time.Time

	beforeClaim func() // test seam: runs right before a row's claim
}

func (d *Deliverer) init() {
	d.once.Do(func() {
		d.wake = make(chan struct{}, 1)
		d.submitted = map[int64]time.Time{}
		d.lastHold = map[int64]string{}
		d.notSent = map[int64]string{}
		d.oldHostLogged = map[int64]int{}
		d.prevLive = map[int64]bool{}
		d.stoppedAt = map[int64]time.Time{}
		if d.started.IsZero() {
			d.started = d.now()
		}
	})
}

// consent is the background-AI state now (Consent, else the process's).
func (d *Deliverer) consent() aiconsent.State {
	if d.Consent != nil {
		return d.Consent()
	}
	return aiconsent.Current()
}

func (d *Deliverer) now() time.Time {
	if d.Clock != nil {
		return d.Clock()
	}
	return time.Now()
}

func (d *Deliverer) logf(format string, args ...any) {
	if d.Log != nil {
		d.Log("session messages: "+format, args...)
	}
}

// Wake asks for a tick now; it never blocks, and wakes that arrive during a
// tick collapse into one.
func (d *Deliverer) Wake() {
	d.init()
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Start fails every row left delivering by an earlier daemon (whether its
// paste landed is unknown: it is never retried, and its sender is told) and
// settles every wake it left waking (resumed when the session runs now,
// else failed unknown_after_restart), then ticks every TickInterval and on
// each Wake until ctx is done; it returns nil (a failed read or write is
// logged and retried next tick).
func (d *Deliverer) Start(ctx context.Context) error {
	d.init()
	// A row left delivering is never claimed again (a claim takes only
	// queued rows), so a failed sweep is logged and the next start retries.
	// Each row's notice is written with its failure: a message's sender is
	// told, a finish line's parent gets its notice.
	if _, err := d.DB.FailInFlightSessionMessages(ctx, sessionmsg.ReasonUnknownAfterRestart, func(m db.SessionMessage) *db.SessionMessage {
		if finishLine(m) {
			return parentNotice(m)
		}
		return senderNotice(m, sessionmsg.FailureLine(m.ToSessionID.Int64, sessionmsg.ReasonUnknownAfterRestart))
	}); err != nil {
		d.logf("%v", err)
	}
	d.resolveOrphanWakes(ctx)
	t := time.NewTicker(TickInterval)
	defer t.Stop()
	for {
		d.Tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-d.wake:
		}
	}
}

// Tick delivers what may go of the queue, then clears the prompt flag of
// typed messages whose text left the prompt and tells each goal's chat what
// became of its lines.
func (d *Deliverer) Tick(ctx context.Context) {
	d.init()
	if ctx.Err() != nil {
		return
	}
	if d.Maintain != nil {
		d.Maintain(ctx, d.now())
	}
	runs, err := d.Port.Runs(ctx)
	if errors.Is(err, sessionstart.ErrHostNotRunning) {
		runs, err = map[int64]time.Time{}, nil
	}
	if err != nil {
		d.logf("reading the session host: %v", err)
		d.noteGoalLines(ctx) // it needs the database alone
		return
	}
	d.noteStops(runs)
	queued, err := d.DB.QueuedSessionMessages(ctx)
	if err != nil {
		d.logf("%v", err)
		return
	}
	// One goroutine per running recipient, its rows in queue order: a
	// recipient slow to confirm a line never holds a line to another one up.
	// The rows to stopped recipients (wakes) share one goroutine in plain
	// queue order, not grouped, so a tick's wakes keep their order. The tick
	// ends when every lane has, so upkeep and the prompt flags never overlap
	// a delivery.
	tried := wakes{}
	var running []int64
	var stopped []db.SessionMessage
	groups := map[int64][]db.SessionMessage{}
	for _, m := range queued {
		to := m.ToSessionID.Int64
		if _, up := runs[to]; !up || !m.ToSessionID.Valid {
			stopped = append(stopped, m)
			continue
		}
		if _, ok := groups[to]; !ok {
			running = append(running, to)
		}
		groups[to] = append(groups[to], m)
	}
	lane := func(rows []db.SessionMessage) {
		for _, m := range rows {
			if ctx.Err() != nil {
				return
			}
			d.deliver(ctx, m, runs, tried)
		}
	}
	var wg sync.WaitGroup
	for _, to := range running {
		wg.Go(func() { lane(groups[to]) })
	}
	wg.Go(func() { lane(stopped) })
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	d.clearPromptFlags(ctx, runs)
	d.noteGoalLines(ctx)
}

// goesNative: m may go through the receiver's own channel (#3436): a peer's
// message, a finish line and a failure line. A goal chat's or the owner
// chat's line, and any other kind, is a paste.
func goesNative(m db.SessionMessage) bool {
	switch m.Kind {
	case sessionmsg.KindMessage:
		return !m.GoalTargetID.Valid && !ownerChat(m)
	case sessionmsg.KindFinished, sessionmsg.KindFailure:
		return !m.GoalTargetID.Valid
	default:
		return false
	}
}

// deliver is one queued row's turn: settled when its target is gone or it
// waited too long; with no run, noRun's wake step; left queued while the
// gate holds; else claimed and delivered.
func (d *Deliverer) deliver(ctx context.Context, m db.SessionMessage, runs map[int64]time.Time, tried wakes) {
	to := m.ToSessionID.Int64
	target, ok, err := sessionmsg.LoadSession(ctx, d.DB, to)
	if err != nil {
		d.logf("message %d: %v", m.ID, err)
		return
	}
	if !m.ToSessionID.Valid || !ok {
		d.fail(ctx, m, sessionmsg.ReasonNotFound, false)
		return
	}
	// Re-checked on every row, whoever queued it: only an agent session of
	// the row's own workbench is ever typed into.
	if !sessionmsg.IsPeer(target, m.WorkbenchID) {
		d.fail(ctx, m, sessionmsg.ReasonNotAPeer, false)
		return
	}
	if _, running := runs[to]; !running {
		d.noRun(ctx, m, runs, tried)
		return
	}
	if !finishLine(m) && d.olderThan(m, QueuedLifetime) {
		d.fail(ctx, m, d.expiryReason(m), false)
		return
	}
	live, ok, err := d.Port.Live(ctx, to)
	if err != nil {
		d.logf("message %d: reading session %d: %v", m.ID, to, err)
		return
	}
	if !ok || live.Exited {
		d.noRun(ctx, m, runs, tried)
		return
	}
	// The 24 h hold counts from the run Live just confirmed, never from the
	// tick's opening list: a receiver that restarted since that list is a
	// new run, and a row it never had a chance at is not old for it.
	if !finishLine(m) && d.heldTooLong(m, live.StartedAt) {
		d.fail(ctx, m, d.expiryReason(m), false)
		return
	}
	// Once the host held the row over prompt text, the prompt is read, not
	// tried: a try claims the row and requeues it, two commits a tick that
	// make the hub re-read its database for the phone. The first try is always
	// the host's to answer (it may be cannot_type), and so is every one after
	// the text went — so a run that stops taking pastes under a held row fails
	// it only then, or at its expiry. Read before the state below, so the gate sees a fresh row.
	stillHeld := d.heldOverPrompt(m) && d.promptHolds(ctx, to, live.Run)
	now := d.now()
	_, row, err := sessionline.Load(ctx, d.DB, target.ID, live.StartedAt, now)
	if err != nil {
		d.logf("message %d: reading session %d's state: %v", m.ID, to, err)
		return
	}
	hold, _ := sessionline.Gate(row, now)
	if hold == "" && sessionline.JustSubmitted(d.submittedAt(to), row, now) {
		hold = sessionline.HoldAgentBusy
	}
	if hold != "" {
		d.noteHold(m.ID, hold)
		d.storeHold(ctx, m, hold)
		return
	}
	if stillHeld {
		d.noteHold(m.ID, holdPromptText) // after a restart, for the goal's note
		// The claim's goal check, without its write: a line taken back fails
		// now, not once the prompt clears. An unread goal leaves it held.
		if in, err := d.inGoal(ctx, m); err != nil {
			d.logf("message %d: re-checking its goal: %v", m.ID, err)
		} else if !in {
			d.fail(ctx, m, sessionmsg.ReasonLeftGoal, false)
		}
		return
	}
	if d.beforeClaim != nil {
		d.beforeClaim()
	}
	// The claim re-checks a goal chat's line against its goal in the same
	// transaction: taken back, closed, moved to another goal or deleted
	// since it was queued fails it, nothing typed.
	claimed, err := d.DB.ClaimSessionMessage(ctx, m.ID)
	if errors.Is(err, db.ErrSessionLeftGoal) {
		d.fail(ctx, m, sessionmsg.ReasonLeftGoal, false)
		return
	}
	if err != nil || !claimed {
		if err != nil {
			d.logf("%v", err)
		}
		return
	}
	res, err := d.Port.Deliver(ctx, handlers.DeliverRequest{
		SessionID: to, Run: live.Run, Text: d.wokeText(ctx, m, live.StartedAt), KeepLineBreaks: true, HoldIfPromptText: true, Settle: submitSettle,
		AllowNative: goesNative(m), NeverHold: m.GoalTargetID.Valid,
		Check: func(ctx context.Context) handlers.CheckAnswer {
			now := d.now()
			s, row, err := sessionline.Load(ctx, d.DB, to, live.StartedAt, now)
			fresh, canSubmit, answersDialog, toolOpen := sessionline.Vouch(row, s, err == nil)
			agent, _ := agentkind.Parse(row.Kind)
			mayReturn := sessionline.MayReturn(row, now, sessionagent.CapsOf(string(agent)))
			// The host holds a Return for an open tool call without asking
			// about the goal again, so a goal's line stays typed instead
			// (NeverHold, for a call the host's own last look finds).
			canSubmit, toolOpen = canSubmit && mayReturn, toolOpen && mayReturn && !m.GoalTargetID.Valid
			// The paste's pause: a goal line whose session left the goal
			// meanwhile stays typed, never submitted.
			if in, err := d.inGoal(ctx, m); err != nil || !in {
				if err != nil { // fail-closed: typed, not submitted
					d.logf("message %d: re-checking its goal at the paste: %v", m.ID, err)
				}
				fresh = false
			}
			return handlers.CheckAnswer{Fresh: fresh, CanSubmit: canSubmit, AnswersDialog: answersDialog, ToolOpen: toolOpen}
		},
	})
	d.settle(context.WithoutCancel(ctx), m, res, err)
}

// storeHold stores hold, why queued row m is held now, only when it differs
// from the stored one: a row that waits an hour is not written every tick, nor
// by the first tick after a restart.
func (d *Deliverer) storeHold(ctx context.Context, m db.SessionMessage, hold string) {
	if hold == m.HoldReason {
		return
	}
	if err := d.DB.SetSessionMessageHold(ctx, m.ID, hold); err != nil {
		d.logf("%v", err)
	}
}

// inGoal: m is no goal chat's line, or its receiver is still the goal's.
func (d *Deliverer) inGoal(ctx context.Context, m db.SessionMessage) (bool, error) {
	if !m.GoalTargetID.Valid {
		return true, nil
	}
	return d.DB.SessionInGoalScope(ctx, m.GoalTargetID.Int64, m.ToSessionID.Int64, m.GoalArmed)
}

// settle maps Deliver's outcome onto the claimed row (spec §6.6 "At most
// once"): only a host hold or a request that never left (nothing written)
// puts it back in the queue.
func (d *Deliverer) settle(ctx context.Context, m db.SessionMessage, res handlers.DeliverResult, err error) {
	to := m.ToSessionID.Int64
	if errors.Is(err, askanswer.ErrDeliverNotSent) {
		d.notSentYet(ctx, m, err)
		return
	}
	// Refused before any I/O: nothing went out, and a requeue would loop. An
	// oversized reply (ErrFrameTooLarge alone) came after the request went
	// out, so it is any other error below: the line may have landed.
	if errors.Is(err, sessionhost.ErrDeliverTooLarge) {
		d.logf("message %d: delivering into session %d: %v", m.ID, to, err)
		d.failClaimed(ctx, m, sessionmsg.ReasonTooLarge)
		return
	}
	if err != nil {
		d.logf("message %d: delivering into session %d: %v", m.ID, to, err)
		line := sessionmsg.DeliveryUnknownLine(to)
		if goesNative(m) { // it may have gone natively: no paste to speak of
			line = sessionmsg.UnconfirmedLine(to)
		}
		d.failUnconfirmed(ctx, m, line)
		return
	}
	now := d.now()
	switch res.Outcome {
	case handlers.DeliverUnknown:
		// Written through the session's own channel and never confirmed:
		// final, never sent again; the sender (or the parent) is told.
		d.failUnconfirmed(ctx, m, sessionmsg.UnconfirmedLine(to))
	case handlers.DeliverSubmitted:
		d.noteSubmit(to, now)
		d.done(m.ID)
		d.settleRow(ctx, m.ID, db.SessionMessageDelivered, "", now)
	case handlers.DeliverTyped:
		d.done(m.ID)
		d.settleRow(ctx, m.ID, db.SessionMessageDelivered, db.SessionMessageTypedNotSubmitted, now)
		if m.Kind == sessionmsg.KindMessage {
			line := sessionmsg.TypedLine(to)
			if res.ReturnHeld { // the host presses it when the tool call ends; not followed
				line = sessionmsg.TypedHeldLine(to)
			}
			d.tellSender(ctx, m, line)
		}
	case handlers.DeliverHeld:
		reason := res.Reason
		if reason == "" {
			reason = holdPromptText
		}
		d.noteHold(m.ID, reason)
		if err := d.DB.RequeueSessionMessage(ctx, m.ID, reason); err != nil {
			d.logf("%v", err)
		}
	case handlers.DeliverNoPasteMode:
		d.fail(ctx, m, sessionmsg.ReasonCannotType, true)
	default:
		if res.Reason == sessionhost.LostAfterPaste || (res.Reason == sessionhost.ReturnLost && !finishLine(m)) {
			// Pasted, then the run ended or the terminal refused the Return:
			// it may have landed. Final, never requeued (at most once); the
			// sender is told. A finish line without its Return still waits
			// for its parent's next run (below).
			d.fail(ctx, m, sessionmsg.ReasonDeliveryUnknown, true)
			return
		}
		// no_session before any byte: the run ended or was replaced since Live.
		d.notRunning(ctx, m, true)
	}
}

// notSentYet puts back in the queue a claimed row whose request never left
// the daemon (the host could not be reached): nothing is lost, so nobody is
// told; the error is logged once per row until it changes.
func (d *Deliverer) notSentYet(ctx context.Context, m db.SessionMessage, err error) {
	d.mu.Lock()
	logged := d.notSent[m.ID] == err.Error()
	d.notSent[m.ID] = err.Error()
	d.mu.Unlock()
	if !logged {
		d.logf("message %d: not sent, queued again: %v", m.ID, err)
	}
	if err := d.DB.RequeueSessionMessage(ctx, m.ID, ""); err != nil {
		d.logf("%v", err)
	}
}

// failUnconfirmed fails a claimed row whose line may have landed (at most
// once) and, in the same transaction, tells who waits for it: a message's
// sender gets senderLine, a sub-session's finish or start-failure line its
// parent's notice. A notice that may be lost is only logged: no chain.
func (d *Deliverer) failUnconfirmed(ctx context.Context, m db.SessionMessage, senderLine string) {
	d.done(m.ID)
	var notice *db.SessionMessage
	switch {
	case m.Kind == sessionmsg.KindMessage:
		notice = senderNotice(m, senderLine)
	case finishLine(m):
		notice = parentNotice(m)
	}
	if err := d.DB.FailSessionMessage(ctx, m.ID, sessionmsg.ReasonDeliveryUnknown, notice); err != nil {
		d.logf("%v", err)
		return
	}
	if m.Kind != sessionmsg.KindMessage {
		d.logf("%s message %d to session %d may not have arrived", m.Kind, m.ID, m.ToSessionID.Int64)
	}
}

// failClaimed fails a claimed row that never went out with reason and, in
// the same transaction, queues its sender's failure line (a message's only;
// any other kind is dropped, logged): a stop between the two never leaves a
// failed row untold, and a sender or receiver deleted meanwhile drops or
// blanks that end of the notice instead of failing the write (#3436).
func (d *Deliverer) failClaimed(ctx context.Context, m db.SessionMessage, reason string) {
	d.done(m.ID)
	to := m.ToSessionID.Int64
	notice := senderNotice(m, sessionmsg.FailureLine(to, reason))
	if err := d.DB.FailSessionMessage(ctx, m.ID, reason, notice); err != nil {
		d.logf("%v", err)
		return
	}
	if m.Kind != sessionmsg.KindMessage {
		d.logf("%s message %d to session %d dropped: %s", m.Kind, m.ID, to, reason)
	}
}

// parentNotice is the parent's notice about sub-session line m, which may
// not have reached it; nil when the sub-session row is gone.
func parentNotice(m db.SessionMessage) *db.SessionMessage {
	if !m.FromSessionID.Valid {
		return nil
	}
	return &db.SessionMessage{WorkbenchID: m.WorkbenchID, FromSessionID: m.FromSessionID, ToSessionID: m.ToSessionID,
		Kind: sessionmsg.KindFailure, Text: sessionmsg.ParentNoticeLine(m.FromSessionID.Int64), Notice: true, AboutFrom: true}
}

// notRunning is a claimed row whose run ended before any byte was pasted: a
// finish line goes back in the queue for the parent's next run (or a wake);
// any other row fails not_running.
func (d *Deliverer) notRunning(ctx context.Context, m db.SessionMessage, claimed bool) {
	if finishLine(m) {
		if claimed {
			if err := d.DB.RequeueSessionMessage(ctx, m.ID, ""); err != nil {
				d.logf("%v", err)
			}
		}
		return
	}
	d.fail(ctx, m, sessionmsg.ReasonNotRunning, claimed)
}

// fail settles m failed with reason — a row this tick claimed from
// delivering, any other only while it is still queued (never a row another
// tick has claimed) — and tells its sender, except for a finished line (its
// parent was deleted: dropped, logged), a failure line (no failure about a
// failure) and a row whose receiver is no peer (dropped, logged).
func (d *Deliverer) fail(ctx context.Context, m db.SessionMessage, reason string, claimed bool) {
	d.failLine(ctx, m, reason, claimed, "")
}

// failLine is fail with line ("" for the reason's default) as the sender's
// failure line.
func (d *Deliverer) failLine(ctx context.Context, m db.SessionMessage, reason string, claimed bool, line string) {
	d.done(m.ID)
	if m.Kind == sessionmsg.KindFinished && reason == sessionmsg.ReasonNotFound {
		reason = sessionmsg.ReasonParentDeleted
	}
	var err error
	if claimed {
		err = d.DB.SettleSessionMessage(ctx, m.ID, db.SessionMessageFailed, reason, d.now())
	} else {
		err = d.DB.FailQueuedSessionMessage(ctx, m.ID, reason)
	}
	if err != nil {
		d.logf("%v", err)
		return
	}
	to := m.ToSessionID.Int64
	switch {
	case m.Kind != sessionmsg.KindMessage || reason == sessionmsg.ReasonNotAPeer || reason == sessionmsg.ReasonLeftGoal:
		d.logf("%s message %d to session %d dropped: %s", m.Kind, m.ID, to, reason)
	case line != "":
		d.tellSender(ctx, m, line)
	case reason == sessionmsg.ReasonDeliveryUnknown:
		d.tellSender(ctx, m, sessionmsg.DeliveryUnknownLine(to))
	default:
		d.tellSender(ctx, m, sessionmsg.FailureLine(to, reason))
	}
}

// settleRow settles one row; false when it was not settled here.
func (d *Deliverer) settleRow(ctx context.Context, id int64, state, reason string, at time.Time) {
	if err := d.DB.SettleSessionMessage(ctx, id, state, reason, at); err != nil {
		d.logf("%v", err)
	}
}

// tellSender queues line to the sender of m (senderNotice); a sender row
// that is gone is told nothing.
func (d *Deliverer) tellSender(ctx context.Context, m db.SessionMessage, line string) {
	n := senderNotice(m, line)
	if n == nil {
		return
	}
	if _, err := d.DB.InsertSessionMessage(ctx, *n); err != nil {
		d.logf("telling session %d about message %d: %v", m.FromSessionID.Int64, m.ID, err)
	}
}

// senderNotice is line as the row to m's sender: a failure row marked as
// the deliverer's notice, delivered through the same path (a notice never
// wakes its stopped receiver). nil when m is no message or has no sender.
func senderNotice(m db.SessionMessage, line string) *db.SessionMessage {
	if m.Kind != sessionmsg.KindMessage || !m.FromSessionID.Valid {
		return nil
	}
	return &db.SessionMessage{WorkbenchID: m.WorkbenchID, FromSessionID: m.ToSessionID, ToSessionID: m.FromSessionID,
		Kind: sessionmsg.KindFailure, Text: line, Notice: true}
}

// heldTooLong: a row held by a live receiver longer than HeldLifetime, by
// the deliverer's clock, counted from the later of its queueing and the
// start of the receiver's current run. A created_at that does not parse
// never expires.
func (d *Deliverer) heldTooLong(m db.SessionMessage, runStarted time.Time) bool {
	at, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		return false
	}
	if runStarted.After(at) {
		at = runStarted
	}
	return d.now().Sub(at) > HeldLifetime
}

// resolveOrphanWakes settles the wakes an earlier daemon left waking; a
// failed read or write is logged and the next start retries.
func (d *Deliverer) resolveOrphanWakes(ctx context.Context) {
	runs, err := d.Port.Runs(ctx)
	if errors.Is(err, sessionstart.ErrHostNotRunning) {
		runs, err = map[int64]time.Time{}, nil
	}
	if err != nil {
		d.logf("reading the session host for open wakes: %v", err)
		return
	}
	live := make(map[int64]bool, len(runs))
	for id := range runs {
		live[id] = true
	}
	if err := agentbus.ResolveOrphanWakes(ctx, d.DB, live, d.now()); err != nil {
		d.logf("%v", err)
	}
}

// expiryReason names why an expired row waited: text that stayed in the
// receiver's prompt, else plain expiry.
func (d *Deliverer) expiryReason(m db.SessionMessage) string {
	if d.heldOverPrompt(m) {
		return sessionmsg.ReasonPromptNotCleared
	}
	return sessionmsg.ReasonExpired
}

// heldOverPrompt: the message's last hold was over text in the prompt. A
// deliverer that has not held it yet (a restart) goes by the stored one.
func (d *Deliverer) heldOverPrompt(m db.SessionMessage) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	last, ok := d.lastHold[m.ID]
	if !ok {
		last = m.HoldReason
	}
	return last == holdPromptText
}

func (d *Deliverer) noteHold(id int64, reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastHold[id] = reason
}

func (d *Deliverer) done(id int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.lastHold, id)
	delete(d.notSent, id)
}

func (d *Deliverer) noteSubmit(sessionID int64, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.submitted[sessionID] = at
}

func (d *Deliverer) submittedAt(sessionID int64) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.submitted[sessionID]
}

// clearPromptFlags sets prompt_cleared_at on every typed message whose text
// left the receiver's prompt: the session or its run is gone, the host
// reads the prompt empty, or (only where the host's read is unknown) a
// prompt was submitted after the paste (a UserPromptSubmit's `working` with
// no tool run). An unknown read with no such submit keeps the flag.
func (d *Deliverer) clearPromptFlags(ctx context.Context, runs map[int64]time.Time) {
	rows, err := d.DB.UnclearedPromptMessages(ctx)
	if err != nil {
		d.logf("%v", err)
		return
	}
	for _, m := range rows {
		if ctx.Err() != nil {
			return
		}
		if d.promptCleared(ctx, m, runs) {
			if err := d.DB.ClearPromptFlag(ctx, m.ID, d.now()); err != nil {
				d.logf("%v", err)
			}
		}
	}
}

func (d *Deliverer) promptCleared(ctx context.Context, m db.SessionMessage, runs map[int64]time.Time) bool {
	to := m.ToSessionID.Int64
	target, ok, err := sessionmsg.LoadSession(ctx, d.DB, to)
	if err != nil {
		d.logf("message %d: %v", m.ID, err)
		return false
	}
	if !m.ToSessionID.Valid || !ok {
		return true
	}
	deliveredAt, err := time.Parse(time.RFC3339, m.DeliveredAt.String)
	if err != nil {
		return false
	}
	started, running := runs[to]
	// A run that started after the paste is not the one it was typed into:
	// that run ended.
	if !running || started.After(deliveredAt) {
		return true
	}
	// A UserPromptSubmit after the paste (`working`, no tool run) is a
	// submit only where the host cannot read the prompt: a native line fires
	// it too without touching the prompt (#3436), so a host's read wins.
	submitted := target.AgentState.String == "working" && !target.ToolRun && target.AgentStateAt.After(deliveredAt)
	if submitted {
		// The mark of lost events stores `working` too: it is no submit.
		row, err := sessionstate.Load(ctx, d.DB, to)
		if err != nil {
			d.logf("message %d: reading session %d's state: %v", m.ID, to, err)
		}
		submitted = err == nil && !sessionstate.EventsLost(row)
	}
	live, ok, err := d.Port.Live(ctx, to)
	if err != nil {
		d.logf("message %d: reading session %d: %v", m.ID, to, err)
		return submitted
	}
	if !ok || live.Exited {
		return true
	}
	if holds, known := d.promptState(ctx, to, live.Run); known {
		return !holds
	}
	return submitted
}

// promptHolds: the host is known to read text in the run's prompt. An
// unknown read (an older host, a timeout) is no hold: Deliver decides.
func (d *Deliverer) promptHolds(ctx context.Context, sessionID int64, run uint64) bool {
	holds, known := d.promptState(ctx, sessionID, run)
	return known && holds
}

// promptState is the host's bounded read of the run's prompt; a failed one
// is not known.
func (d *Deliverer) promptState(ctx context.Context, sessionID int64, run uint64) (holds, known bool) {
	ctx, cancel := context.WithTimeout(ctx, sessionhost.PromptStateTimeout)
	defer cancel()
	holds, known, err := d.Port.PromptState(ctx, sessionID, run)
	return holds, err == nil && known
}
