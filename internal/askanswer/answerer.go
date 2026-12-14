// Package askanswer is the one answer path of owner asks and permission
// requests, shared by the Go hub (the phone's answers) and Watchman (the
// owner's twin): the guarded compare-and-set write, with whatever the caller
// writes in the same transaction, then the answer's line typed into its
// session, held while the session cannot take it (PROJ-12). The hub's
// request parsing, scope checks, refusals and phone texts stay in its
// handlers.
package askanswer

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionstate"
)

// Delivery values of an answer's line (mobile POC spec §5.2): submitted
// with its own Return, typed and left, held for the session, no live session
// (its brief lists the answer), or this host cannot type it (the answer is
// stored all the same). An automation's ask is never typed: its answer goes
// to the run (DeliveryAutomation).
const (
	DeliverySubmitted  = "submitted"
	DeliveryTyped      = "typed"
	DeliveryHeld       = "held"
	DeliveryNoSession  = "no_session"
	DeliveryCannotType = "cannot_type"
	DeliveryAutomation = "automation"
	// DeliveryDropped: the line's own check refused it, nothing was typed
	// (DeliverLineUnsure).
	DeliveryDropped = "dropped"
	// DeliveryStopped: this process stopped and StopBudget ran out before the
	// session host answered a try; the line may be in the session
	// (DeliverLineSettled, always unsure).
	DeliveryStopped = "stopped"
)

// StopBudget is how long a DeliverLineSettled try already under way may go
// on after its ctx ended: more than the host needs for one line (SubmitSettle
// and one re-check of at most sessionhost.CheckTimeout), less than the 10 s
// `watchtower sync stop` waits for the daemon.
const StopBudget = 7 * time.Second

// errStopBudget is the cause of a try's context that StopBudget ended.
var errStopBudget = errors.New("stopped before the session host answered")

// Deliver outcomes (session-host's DeliveredMsg): the line was submitted with
// its own Return, pasted and left typed, held by the host (Reason
// prompt_has_text), the session is gone or runs another launch, or bracketed
// paste is off (nothing written).
const (
	DeliverSubmitted   = "submitted"
	DeliverTyped       = "typed"
	DeliverHeld        = "held"
	DeliverNoSession   = "no_session"
	DeliverNoPasteMode = "no_paste_mode"
)

// DeliverLostAfterPaste is a no_session's reason when the run ended or
// changed after the paste went out (sessionhost.LostAfterPaste): the line
// may be in the session.
const DeliverLostAfterPaste = "lost_after_paste"

// DeliverReturnLost is a no_session's reason when the paste went in and the
// Return's write failed (sessionhost.ReturnLost): the line may be in the
// session.
const DeliverReturnLost = "return_lost"

// ErrDeliverNotSent marks a Deliver error from before anything went to the
// session host (the session not read, no connection): nothing was pasted.
var ErrDeliverNotSent = errors.New("the line was not sent to the session host")

// SubmitSettle is the pause between a line's paste and its Return (both
// agent profiles, PROJ-12).
const SubmitSettle = 500 * time.Millisecond

// DeliverRequest is one line for session-host's typed-never-submitted
// delivery (PROJ-12): Run is the launch the caller checked (another one
// answers no_session), Settle the pause between the paste and the Return
// (SubmitSettle), Check the caller's re-check after that pause.
// HoldIfPromptText makes the host hold the line instead of pasting it beside
// the owner's draft, a pending Return or a line left typed (every phone line
// of PROJ-16 sets it; an answer's line does not).
type DeliverRequest struct {
	SessionID                                    int64
	Run                                          uint64
	Text                                         string
	KeepLineBreaks, KeepFormat, HoldIfPromptText bool
	Settle                                       time.Duration
	Check                                        func(ctx context.Context) CheckAnswer
}

// CheckAnswer is the caller's re-check after the pause: Fresh = the state read
// succeeded, CanSubmit = the Return may follow (the hooks reported this run
// and no permission prompt shows), AnswersDialog = a permission prompt shows,
// so the owner's own Return during the pause answered it, not the line.
type CheckAnswer struct{ Fresh, CanSubmit, AnswersDialog bool }

// DeliverResult is the host's answer: Outcome one of the Deliver* values,
// Reason why the host held it (prompt_has_text).
type DeliverResult struct{ Outcome, Reason string }

// LiveRun is one session as session-host's non-attaching list shows it:
// Run is the launch counter, StartedAt when that launch began (the run start
// sessionstate scopes the hook states to), Exited a run that ended and was not
// forgotten yet.
type LiveRun struct {
	SessionID int64
	Run       uint64
	Agent     string
	StartedAt time.Time
	Exited    bool
}

// Sessions is the part of session-host a delivery uses (the hub's
// handlers.SessionPort embeds it); the session's agent state is read from
// the database (ReadState).
type Sessions interface {
	// Live reads the session from session-host's non-attaching list, this
	// workspace's scope only; ok is false when the host runs no such session.
	Live(ctx context.Context, sessionID int64) (LiveRun, bool, error)
	Deliver(ctx context.Context, r DeliverRequest) (DeliverResult, error)
}

// Deps is what an Answerer runs against. Held keeps the held lines' ids
// across a restart under HeldKey (nil = memory only; "" = HeldMetaKey, the
// hub's): two Answerers never share one key, or each would overwrite the
// other's records. Clock nil is time.Now.
type Deps struct {
	DB       *db.DB
	Sessions Sessions
	Held     HeldStore
	HeldKey  string
	Clock    func() time.Time
}

// Hooks are the hub's additions to every delivery: Submitted hears each line
// submitted into a session (the phone lines' busy window, PROJ-16);
// NoPasteMode answers a line the host could not paste (the hub's clipboard
// fallback on a desktop host). Nil fields: nobody hears, cannot_type.
type Hooks struct {
	Submitted   func(sessionID int64, at time.Time)
	NoPasteMode func(line string) string
}

// Answerer writes answers and decisions and types their lines. One per
// daemon: its held lines live in memory and in Held.
type Answerer struct {
	d Deps

	mu    sync.Mutex
	held  []heldLine
	seq   uint64
	hooks Hooks
	// hooksOwner is the token of the SetHooks call whose hooks are set.
	hooksOwner uint64
}

// New builds an Answerer and reloads the lines Held kept.
func New(d Deps) *Answerer {
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.HeldKey == "" {
		d.HeldKey = HeldMetaKey
	}
	a := &Answerer{d: d}
	a.loadHeld()
	return a
}

// SetHooks sets the delivery hooks, replacing any set before, and returns
// their release: it clears them only while they are still these (a later
// SetHooks owns them then). One owner per Answerer — the hub that built or
// was given it; the twin runs its own Answerer.
func (a *Answerer) SetHooks(h Hooks) (release func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	token := a.seq
	a.hooks, a.hooksOwner = h, token
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.hooksOwner == token {
			a.hooks, a.hooksOwner = Hooks{}, 0
		}
	}
}

func (a *Answerer) currentHooks() Hooks {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hooks
}

// AnswerRequest is one answer to an open ask: Answer as it is stored (the
// caller normalised and validated it); Marks, the spec review's marks the
// answer carries (written only by the winner); Also, the caller's own write
// in the answer's transaction (only when the answer is stored; an error rolls
// everything back).
type AnswerRequest struct {
	Ask    *db.OwnerAsk
	Answer asks.Answer
	Marks  []db.SpecReviewMark
	Also   func(tx *sql.Tx) error
}

// Result is an answer's outcome: Stored false when the ask was no longer
// open for it (nothing written, nothing typed); Delivery, a stored answer's
// delivery; SessionID, the session the row named at the write (a stall
// restart may have moved the ask after the caller read it; 0 = none), the
// one the delivery went to.
type Result struct {
	Stored    bool
	Delivery  string
	SessionID int64
}

// answeredAtLayout is owner_asks.answered_at's form.
const answeredAtLayout = "2006-01-02T15:04:05Z"

// Answer is OwnerAskQueries.answer plus delivery: one transaction with the
// guarded write (status open, not hidden in the spec review's author loop),
// then the marks and Also when it changed the row; the line is delivered
// after the commit, to the session the row names at the write (re-read in
// the transaction, not the caller's copy). A loser (answered meanwhile on
// the Mac, withdrawn, superseded) writes nothing and types nothing.
func (a *Answerer) Answer(ctx context.Context, r AnswerRequest) (Result, error) {
	encoded, err := EncodeAnswer(r.Answer)
	if err != nil {
		return Result{}, err
	}
	at := a.d.Clock().UTC().Format(answeredAtLayout)
	stored := false
	// The session the row names at the write: a stall restart may have
	// carried the ask to its replacement after the caller read it (spec
	// 2026-12-08-watchman-held-handover §1).
	var session sql.NullInt64
	err = a.d.DB.WithTx(func(tx *sql.Tx) error {
		// Not cancelled by ctx: an answer cut by the caller's timeout may
		// still land (the hub's outcome_unknown), as before the move.
		//nolint:gosec // G202: db.AskInSpecLoopSQL returns a constant predicate; every value is a bound arg.
		res, err := tx.Exec(`UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = ?
			WHERE id = ? AND project_id = ? AND status = 'open'
			  AND NOT `+db.AskInSpecLoopSQL("owner_asks"),
			encoded, at, r.Ask.ID, r.Ask.WorkbenchID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return err
		}
		if err := tx.QueryRow(`SELECT session_id FROM owner_asks WHERE id = ?`, r.Ask.ID).Scan(&session); err != nil {
			return err
		}
		if err := writeMarks(tx, r.Ask.ID, r.Marks, at); err != nil {
			return err
		}
		if r.Also != nil {
			if err := r.Also(tx); err != nil {
				return err
			}
		}
		stored = true
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	if !stored {
		return Result{}, nil
	}
	ask := *r.Ask
	ask.SessionID = session
	return Result{Stored: true, SessionID: session.Int64,
		Delivery: a.deliverAnswer(ctx, &ask, asks.DeliveryLine(r.Ask.ID, r.Ask.Kind, r.Answer))}, nil
}

// writeMarks upserts the answer's spec review marks (an empty UpdatedAt is
// the answer's stamp).
func writeMarks(tx *sql.Tx, askID int64, marks []db.SpecReviewMark, at string) error {
	for _, m := range marks {
		updated := m.UpdatedAt
		if updated == "" {
			updated = at
		}
		if _, err := tx.Exec(`INSERT INTO spec_review_marks (ask_id, item_key, state, body, about, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (ask_id, item_key) DO UPDATE SET state = excluded.state, body = excluded.body,
				about = excluded.about, updated_at = excluded.updated_at`,
			askID, m.ItemKey, m.State, m.Body, m.About, updated); err != nil {
			return fmt.Errorf("writing spec review mark %q: %w", m.ItemKey, err)
		}
	}
	return nil
}

// deliverAnswer types a stored answer's line into its session.
func (a *Answerer) deliverAnswer(ctx context.Context, ask *db.OwnerAsk, line string) string {
	// Never typed, held or queued for an automation's ask, whatever session
	// it names.
	if ask.AutomationRunID.Valid {
		return DeliveryAutomation
	}
	if !ask.SessionID.Valid {
		return DeliveryNoSession
	}
	return a.deliver(ctx, heldLine{askID: ask.ID, sessionID: ask.SessionID.Int64, line: line})
}

// DeliverLine types a line that answers no ask (a review round's line) into
// sessionID, as an answer's line goes: held while the session cannot take it,
// in memory only and never into a launch started after now.
func (a *Answerer) DeliverLine(ctx context.Context, sessionID int64, line string) string {
	d, _ := a.deliverUnsure(ctx, heldLine{sessionID: sessionID, line: line, notAfter: a.d.Clock()})
	return d
}

// DeliverLineUnsure is DeliverLine that also reports unsure: the
// DeliveryNoSession it returns may follow a paste that went through — the
// session host's Deliver failed after the line was sent (any error but
// ErrDeliverNotSent), the run was lost after the paste
// (DeliverLostAfterPaste), or the Return's write failed after it
// (DeliverReturnLost). A caller that must never type a line twice treats
// such a line as delivered. still (nil = always) is asked right before the
// line is typed, now or by a later DeliverHeld: false drops the line for good
// (DeliveryDropped).
func (a *Answerer) DeliverLineUnsure(ctx context.Context, sessionID int64, line string, still func() bool) (delivery string, unsure bool) {
	return a.deliverUnsure(ctx, heldLine{sessionID: sessionID, line: line, notAfter: a.d.Clock(), still: still})
}

// DeliverLineSettled is DeliverLineUnsure that returns only how the line
// ended: it waits while the line is held (DeliverHeld tries it again). ctx's
// end takes a held line out of the queue and returns DeliveryHeld: nothing
// was typed and nothing will be. A try already sent to the session host is
// not cancelled with ctx: its own outcome is returned, or DeliveryStopped
// (unsure) when the host has not answered StopBudget after ctx ended.
func (a *Answerer) DeliverLineSettled(ctx context.Context, sessionID int64, line string, still func() bool) (delivery string, unsure bool) {
	settled := make(chan lineOutcome, 1)
	delivery, unsure = a.deliverUnsure(ctx, heldLine{sessionID: sessionID, line: line, notAfter: a.d.Clock(), still: still,
		settled: settled, until: ctx.Done()})
	if delivery != DeliveryHeld {
		return delivery, unsure
	}
	select {
	case o := <-settled:
		return o.delivery, o.unsure
	case <-ctx.Done():
	}
	if a.takeHeld(func(l heldLine) bool { return l.settled == settled }) {
		return DeliveryHeld, false
	}
	// A DeliverHeld has it: it settles the line, or finds until closed when
	// it would keep it again (hold).
	o := <-settled
	return o.delivery, o.unsure
}

// DeliverLineOnce is DeliverLine that never keeps the line for later: with
// the same gates (no live session or another launch → no_session; a failed
// read of the host or of the state, or a permission prompt → held), but a
// held line is dropped, never retried by DeliverHeld — a line whose news may
// be stale by then (Watchman's park line; the stall watch is its backstop).
func (a *Answerer) DeliverLineOnce(ctx context.Context, sessionID int64, line string) string {
	return a.deliver(ctx, heldLine{sessionID: sessionID, line: line, notAfter: a.d.Clock(), once: true})
}

// deliver is SessionLineDelivery.deliver for an answer (PROJ-12): no live
// session (or, for a held line, another launch) → no_session; a failed read
// of the host or of the state, or a permission prompt → held; otherwise
// session-host's Deliver without HoldIfPromptText, so a line beside the
// owner's draft is pasted and left typed, as on the Mac. A held line whose
// launch is known (line.pinned) goes only into that launch.
func (a *Answerer) deliver(ctx context.Context, line heldLine) string {
	d, _ := a.deliverUnsure(ctx, line)
	return d
}

// deliverUnsure is deliver, unsure when the line may have been pasted
// before a no_session (DeliverLineUnsure).
func (a *Answerer) deliverUnsure(ctx context.Context, line heldLine) (string, bool) {
	live, ok, err := a.d.Sessions.Live(ctx, line.sessionID)
	if err != nil {
		log.Printf("askanswer: ask %d: session %d not read from the host", line.askID, line.sessionID)
		a.hold(line)
		return DeliveryHeld, false
	}
	if !ok || live.Exited || (line.pinned && live.Run != line.run) ||
		(!line.pinned && !line.notAfter.IsZero() && live.StartedAt.After(line.notAfter)) {
		return DeliveryNoSession, false
	}
	line.run, line.pinned = live.Run, true
	if s, _, fresh := ReadState(ctx, a.d.DB, line.sessionID, live, a.d.Clock()); !fresh || sessionstate.NeedsApproval(s) {
		a.hold(line)
		return DeliveryHeld, false
	}
	if line.still != nil && !line.still() {
		return DeliveryDropped, false
	}
	tryCtx := ctx
	if line.settled != nil {
		if ctx.Err() != nil { // stopped before the try: nothing goes out
			a.hold(line)
			return DeliveryHeld, false
		}
		var end func()
		tryCtx, end = outliveStop(ctx)
		defer end()
	}
	res, err := a.d.Sessions.Deliver(tryCtx, DeliverRequest{
		SessionID: line.sessionID, Run: live.Run, Text: line.line, Settle: SubmitSettle,
		Check: a.lineCheck(line.sessionID, live),
	})
	if err != nil {
		log.Printf("askanswer: ask %d: session %d did not take the line", line.askID, line.sessionID)
		notSent := errors.Is(err, ErrDeliverNotSent)
		if errors.Is(context.Cause(tryCtx), errStopBudget) {
			if notSent { // nothing went out: as stopped before the try
				a.hold(line)
				return DeliveryHeld, false
			}
			return DeliveryStopped, true
		}
		return DeliveryNoSession, !notSent
	}
	hooks := a.currentHooks()
	switch res.Outcome {
	case DeliverSubmitted:
		if hooks.Submitted != nil {
			hooks.Submitted(line.sessionID, a.d.Clock())
		}
		return DeliverySubmitted, false
	case DeliverTyped:
		return DeliveryTyped, false
	case DeliverHeld:
		a.hold(line)
		return DeliveryHeld, false
	case DeliverNoPasteMode:
		if hooks.NoPasteMode != nil {
			return hooks.NoPasteMode(line.line), false
		}
		return DeliveryCannotType, false
	}
	pasted := res.Reason == DeliverLostAfterPaste || res.Reason == DeliverReturnLost
	return DeliveryNoSession, res.Outcome == DeliverNoSession && pasted
}

// outliveStop is ctx for one try that goes on for StopBudget after ctx ends;
// end releases it.
func outliveStop(ctx context.Context) (try context.Context, end func()) {
	try, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		budget := time.NewTimer(StopBudget)
		defer budget.Stop()
		select {
		case <-budget.C:
			cancel(errStopBudget)
		case <-try.Done():
		}
	})
	return try, func() { stop(); cancel(nil) }
}

// lineCheck is the re-check after a line's paste (PROJ-12): the Return
// follows only when the hooks reported this run and no permission prompt
// shows.
func (a *Answerer) lineCheck(sessionID int64, live LiveRun) func(ctx context.Context) CheckAnswer {
	return func(ctx context.Context) CheckAnswer {
		s, r, fresh := ReadState(ctx, a.d.DB, sessionID, live, a.d.Clock())
		return CheckAnswer{
			Fresh:         fresh,
			CanSubmit:     fresh && sessionstate.HooksReported(r) && !sessionstate.NeedsApproval(s),
			AnswersDialog: sessionstate.NeedsApproval(s),
		}
	}
}

// SubmitLineNow types a line that answers no ask into sessionID only when
// the session can take it now (the twin's stall ping): the PROJ-12 gates as
// for an answer's line, the session still stopped by the same stop the
// caller saw (sessionstate.StoppedSince = stoppedSince, read right before
// the paste and again after the pause), and the host holds it rather than
// paste it beside the owner's draft (HoldIfPromptText). Nothing is ever kept
// for later — a line the session cannot take now returns DeliveryHeld (a
// failed read, a permission prompt, the owner's draft, an agent that went on
// or asked since), DeliveryNoSession or DeliveryCannotType and is not
// queued; the caller tries again itself. An agent that went on during the
// pause, or a re-check that could not read the state, gets no Return: the
// line stays in the prompt and DeliveryTyped is returned (whatever the
// reason), so the caller counts it as typed and its stuck park can surface
// it. DeliverySubmitted is the only outcome that reached the agent.
//
// adjust, when not nil, is applied to every row read before it is resolved,
// under the read's own context (the caller's view of the session, as its own
// tick resolved it: the stall watch takes the open asks of held handovers
// out); an adjust that fails makes the read count as failed.
func (a *Answerer) SubmitLineNow(ctx context.Context, sessionID int64, stoppedSince time.Time, line string, adjust func(context.Context, *sessionstate.Row) error) string {
	live, ok, err := a.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		return DeliveryHeld
	}
	if !ok || live.Exited {
		return DeliveryNoSession
	}
	sameStop := func(s sessionstate.State, r sessionstate.Row) bool {
		if s != sessionstate.StateStopped {
			return false
		}
		at, ok := sessionstate.StoppedSince(r)
		return ok && at.Equal(stoppedSince)
	}
	read := func(ctx context.Context) (sessionstate.State, sessionstate.Row, bool) {
		now := a.d.Clock()
		s, r, fresh := ReadState(ctx, a.d.DB, sessionID, live, now)
		if !fresh || adjust == nil {
			return s, r, fresh
		}
		if adjust(ctx, &r) != nil {
			return "", r, false
		}
		return sessionstate.Resolve(r, now), r, true
	}
	if s, r, fresh := read(ctx); !fresh || !sameStop(s, r) {
		return DeliveryHeld
	}
	// lineCheck's gates and the same stop on one read: a Return only when
	// that read succeeded and confirms both.
	check := func(ctx context.Context) CheckAnswer {
		s, r, fresh := read(ctx)
		return CheckAnswer{
			Fresh:         fresh,
			CanSubmit:     fresh && sessionstate.HooksReported(r) && !sessionstate.NeedsApproval(s) && sameStop(s, r),
			AnswersDialog: sessionstate.NeedsApproval(s),
		}
	}
	res, err := a.d.Sessions.Deliver(ctx, DeliverRequest{
		SessionID: sessionID, Run: live.Run, Text: line, HoldIfPromptText: true, Settle: SubmitSettle,
		Check: check,
	})
	if err != nil {
		return DeliveryNoSession
	}
	switch res.Outcome {
	case DeliverSubmitted:
		if hooks := a.currentHooks(); hooks.Submitted != nil {
			hooks.Submitted(sessionID, a.d.Clock())
		}
		return DeliverySubmitted
	case DeliverTyped:
		return DeliveryTyped
	case DeliverHeld:
		return DeliveryHeld
	case DeliverNoPasteMode:
		return DeliveryCannotType
	}
	return DeliveryNoSession
}

// ReadState reads the session's agent status for live's run at now; fresh is
// false when the read failed (a permission prompt shown since may be missed).
func ReadState(ctx context.Context, d *db.DB, sessionID int64, live LiveRun, now time.Time) (sessionstate.State, sessionstate.Row, bool) {
	row, err := sessionstate.Load(ctx, d, sessionID)
	if err != nil {
		return "", row, false
	}
	if !live.StartedAt.IsZero() {
		row.RunStartedAt = db.AgentStateStamp(live.StartedAt)
	}
	return sessionstate.Resolve(row, now), row, true
}

// EncodeAnswer is the canonical stored form (sorted keys, compact, no HTML
// escaping — Swift's JSONEncoder with sortedKeys and withoutEscapingSlashes).
func EncodeAnswer(a asks.Answer) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(a); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
