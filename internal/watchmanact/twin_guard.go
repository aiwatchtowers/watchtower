package watchmanact

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/providers"
	"watchtower/internal/watchman"
)

// Watchman's check of a call the guard hook stopped and could not judge (spec
// 2026-12-25-watchman-fewer-handoffs "A review, step by step"). Go gave the
// call its class and checks it again on every run; the model only answers
// allow or deny, with what the owner wrote in the session (owner_wait.go). An
// allow is a pass for the identical call, once, within GuardPassFor of the
// answer. A check ends answered (db.AnswerGuardCheckTx), not parked: the owner
// is not asked about the command, but hears once when checks keep failing. Only
// when a conversation of the session is gone is it his (guardToOwner).
const (
	GuardPassFor = db.GuardPassFor
	// GuardFailuresToTell is how many checks of a session in a row must fail
	// before the owner gets one item about it.
	GuardFailuresToTell = 5

	// guardFactPrefix opens the situation of a stopped call; watchman.decide
	// knows one by it.
	guardFactPrefix = "The guard stopped this call:"
	// guardLineCall is how much of the call its line shows, in characters.
	guardLineCall = 120
	// guardPingAnswers caps the lost answers one stall ping carries.
	guardPingAnswers = 5
	// guardFailingReason is the park reason of the owner's item about failing
	// checks; its question adds the error.
	guardFailingReason = "Watchman cannot check commands"
	guardOutOfTime     = "every attempt ran out of time"
)

// guardCheck decides one leased check: refused with no model call while the
// workbench is learning, when the attempts are used up or when the stored
// call cannot be read; otherwise the model's allow or deny. A failed attempt
// goes back to the queue, the last one and a provider that would not run the
// call refuse. A stopping worker gives the item back. A merge is checked by
// guardMergeCheck.
func (j *job) guardCheck(ctx context.Context) {
	if j.it.MergePR != nil {
		j.guardMergeCheck(ctx, *j.it.MergePR)
		return
	}
	call, err := ReadGuardCheckedCall(j.it.GuardText)
	if err != nil {
		j.guardNotChecked(ctx, guardCallText(j.it.Question), "the stored call could not be read")
		return
	}
	learning, err := stillLearning(j.t.d.DB, j.it.WorkbenchID)
	switch {
	case err != nil:
		j.guardFailed(ctx, call.Call, err)
		return
	case learning:
		j.guardNotChecked(ctx, call.Call, LearningReason)
		return
	case j.it.Attempts > MaxAttempts:
		j.guardNotChecked(ctx, call.Call, cmp.Or(j.it.Error, guardOutOfTime))
		return
	}
	// A no the owner gives later closes this check (db.DenyGuardStopTx).
	no, err := j.t.d.DB.OwnerRefusedGuardCall(ctx, j.it.SessionID, j.it.GuardKey)
	if err != nil {
		j.guardFailed(ctx, call.Call, err)
		return
	}
	if no != nil && j.now().Before(no.Add(GuardPassFor)) {
		o := j.outcome(OutcomeAnswered)
		o.Rationale = db.GuardOwnerRefused
		j.answerGuard(ctx, call.Call, false, o)
		return
	}
	var dec watchman.Decision
	err = j.decideWaiting(ctx, func(lines []watchman.OwnerLine) (bool, error) {
		spent := dec.Usage
		var err error
		dec, err = j.t.d.Decide(ctx, watchman.Item{
			WorkbenchID: j.it.WorkbenchID, ItemID: j.it.ID, SessionID: j.it.SessionID, TargetID: j.it.TargetID, Category: watchman.CategoryPermission,
			Options: permissionOptions, Situation: guardSituation(j.it.ParkReason, call, no), DecidedBefore: j.now(), OwnerLines: lines,
		})
		dec.Usage = addUsage(spent, dec.Usage)
		return false, err
	})
	j.dec = &dec
	if err != nil {
		j.forgetDecision()
		j.guardNoDecision(ctx, call, err)
		return
	}
	o := j.outcome(OutcomeAnswered)
	o.Rationale = strings.TrimSpace(watchman.Redact(o.Rationale))
	// An allow that sends the step to the owner is none.
	allow := dec.Choice == PermissionAllow && dec.Handoff != watchman.HandoffOwnerOnly
	if !allow {
		o.Rationale = cmp.Or(o.Rationale, db.GuardRefusedNoWhy)
	}
	j.answerGuard(ctx, call.Call, allow, o)
}

// guardNoDecision ends a check that decideWaiting gave no decision for.
func (j *job) guardNoDecision(ctx context.Context, call GuardCheckedCall, err error) {
	var gone goneError
	var again tryAgainError
	switch {
	case errors.Is(err, errItemTakenBack):
		j.release()
	case errors.As(err, &gone):
		j.guardToOwner(ctx, call, gone.reason)
	case errors.As(err, &again):
		o := j.outcome(OutcomeAnswered)
		o.Rationale, o.Error = again.reason(), again.errText
		j.answerGuard(ctx, call.Call, false, o)
	default:
		j.guardFailed(ctx, call.Call, err)
	}
}

// guardToOwner makes the check the owner's stop, for a conversation of the
// session that is gone: a card with Allow once, as the hook's own stop gets.
func (j *job) guardToOwner(ctx context.Context, call GuardCheckedCall, reason string) {
	o := j.outcome(OutcomeParked)
	o.ParkReason, o.Error = reason, db.OwnerLinesGone
	text := j.it.GuardText
	if call.Tool == "Bash" { // the hook keeps the command alone of one that is the owner's
		text = call.Call
	}
	line := "Watchman: " + guardShownCall(call.Call) + " waits for the owner: a conversation of this session is gone. Continue with other work."
	j.endGuard(ctx, false, line, func(tx *sql.Tx, now time.Time) (bool, error) {
		return j.t.d.DB.LeaveGuardCheckTx(tx, j.it.ID, j.lease, text, o, now)
	})
}

// guardSituation is a stopped call as the model reads it: why it was stopped,
// when the owner refused this same call (no; nil = he did not), the tool, the
// folder and, last, so that nothing in it reads as another part, the whole
// call. The stored text is redacted already.
func guardSituation(limit string, c GuardCheckedCall, no *time.Time) string {
	lines := []string{guardFact(watchman.HardLimit(limit), c.Word)}
	if no != nil {
		lines = append(lines, "The owner was asked about this same call in this session at "+no.UTC().Format(time.RFC3339)+": the owner did not allow it.")
	}
	lines = append(lines, "Tool: "+onOneLine(c.Tool), "Folder: "+onOneLine(c.Cwd))
	if c.Description != "" {
		lines = append(lines, "The agent's description of it, which is not run: "+onOneLine(c.Description))
	}
	return strings.Join(append(lines, "The whole call:", c.Call), "\n")
}

// guardFact is the line that says why a call was stopped; word is the word or
// path that did, "" when none is known.
func guardFact(limit watchman.HardLimit, word string) string {
	fact := guardFactPrefix + " " + limitReason(limit) + "."
	if word != "" {
		fact += fmt.Sprintf(" The word or path that stopped it: %q.", word)
	}
	return fact
}

func onOneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// guardFailed is an attempt that gave no answer (decideFailed's rules, but
// for a provider's refusal: the agent waits, so there is no second try later).
// It is queued for now, behind the checks tried less often
// (db.LeaseArmedWatchmanItem).
func (j *job) guardFailed(ctx context.Context, call string, err error) {
	if j.parent.Err() != nil {
		j.release()
		return
	}
	text := watchman.Clip(watchman.Redact(reasonText(err)), errorTextLimit)
	var f *providers.Failure
	refused := ctx.Err() == nil && errors.As(err, &f) && providerRefused(f)
	if refused || j.it.Attempts >= MaxAttempts {
		j.guardNotChecked(ctx, call, cmp.Or(text, guardOutOfTime))
		return
	}
	j.requeue(j.now(), text)
}

// guardNotChecked refuses a call that could not be checked, for errText.
func (j *job) guardNotChecked(ctx context.Context, call, errText string) {
	o := j.outcome(OutcomeAnswered)
	o.Rationale, o.Error = db.GuardNotChecked, errText
	j.answerGuard(ctx, call, false, o)
}

// answerGuard stores the answer, with the owner's item when it is the
// GuardFailuresToTell-th failure in a row, then types its line.
func (j *job) answerGuard(ctx context.Context, call string, allow bool, o db.WatchmanOutcome) {
	j.endGuard(ctx, allow, guardAnswerLine(allow, call, o.Rationale), func(tx *sql.Tx, now time.Time) (bool, error) {
		done, err := j.t.d.DB.AnswerGuardCheckTx(tx, j.it.ID, j.lease, allow, o, now)
		if err != nil || !done {
			return done, err
		}
		return true, j.tellFailingChecksTx(tx, o.Error, now)
	})
}

// endGuard ends the check with write, which reports false once the lease is
// lost, then types line. An end that cannot be stored sends the item back to
// the queue. allow: the check gave a pass.
func (j *job) endGuard(ctx context.Context, allow bool, line string, write func(tx *sql.Tx, now time.Time) (bool, error)) {
	t, now := j.t, j.now()
	// Before the commit: from then on a stall ping would find it untold.
	t.guardLines.Store(j.it.ID, true)
	err := t.d.DB.WithTx(func(tx *sql.Tx) error {
		done, err := write(tx, now)
		if err == nil && !done {
			return errLeaseLost
		}
		return err
	})
	if err != nil {
		t.guardLines.Delete(j.it.ID)
		switch {
		case errors.Is(err, errLeaseLost):
			log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
		case j.parent.Err() != nil:
			j.release()
		default:
			log.Printf("watchman twin: item %d: storing the answer of a check: %v", j.it.ID, err)
			j.requeue(now.Add(ReleaseBackoff), "the answer could not be stored")
		}
		return
	}
	delivery, unsure := t.d.Answerer.DeliverLineTracked(ctx, j.it.SessionID, line, t.guardLineStill(j.it, allow), func(delivery string) {
		t.guardLineEnded(j.it.ID, delivery)
	})
	switch {
	case delivery == askanswer.DeliveryHeld:
		if err := t.d.DB.NoteWatchmanItemDelivery(j.it.ID, delivery); err != nil {
			log.Printf("watchman twin: %v", err)
		}
	case unsure:
		t.guardLineEnded(j.it.ID, askanswer.DeliveryUnknown)
	default:
		t.guardLineEnded(j.it.ID, delivery)
	}
}

// tellFailingChecksTx parks one item for the owner when errText is the
// GuardFailuresToTell-th failure of the session's checks in a row. The next
// one takes a check that worked and as many failures after it. Learning is no
// failure, nor is the owner's typing.
func (j *job) tellFailingChecksTx(tx *sql.Tx, errText string, now time.Time) error {
	if errText == "" || errText == LearningReason || errText == db.GuardOwnerWriting {
		return nil
	}
	n, err := j.t.d.DB.GuardChecksFailedTx(tx, j.it.SessionID, LearningReason)
	if err != nil || n != GuardFailuresToTell {
		return err
	}
	return j.t.d.DB.ParkWatchmanGuardTx(tx, db.WatchmanItem{WorkbenchID: j.it.WorkbenchID, SessionID: j.it.SessionID, TargetID: j.it.TargetID,
		Question: guardFailingReason + ": " + onOneLine(errText), ParkReason: guardFailingReason}, now)
}

// guardLineStill is asked right before the line is typed, now or by a later
// retry: the session is still handed over (WATCHMAN-04) and, for an allow,
// its pass still good and not used.
func (t *Twin) guardLineStill(it db.WatchmanItem, allow bool) func() bool {
	return func() bool {
		if armed, err := t.d.DB.WatchmanSessionArmed(it.SessionID); err != nil || !armed {
			if err != nil {
				log.Printf("watchman twin: item %d: %v", it.ID, err)
			}
			return false
		}
		if !allow {
			return true
		}
		cur, err := t.d.DB.WatchmanItemByID(context.Background(), it.ID)
		if err != nil {
			log.Printf("watchman twin: item %d: reading its pass: %v", it.ID, err)
			return false
		}
		return cur.PassUsedAt == nil && cur.PassUntil != nil && cur.PassUntil.After(t.d.Clock())
	}
}

// guardLineEnded records how the answer's line ended. A line that was typed
// but not recorded stays in guardLines, so no ping repeats it.
func (t *Twin) guardLineEnded(id int64, delivery string) {
	if err := t.d.DB.NoteWatchmanItemDelivery(id, delivery); err != nil {
		log.Printf("watchman twin: %v", err)
		if lineTyped(delivery) {
			return
		}
	}
	t.guardLines.Delete(id)
}

func lineTyped(delivery string) bool {
	return delivery == askanswer.DeliverySubmitted || delivery == askanswer.DeliveryTyped
}

// guardAnswerLine is the line that tells the agent about the answer; call is
// put on one line and cut to its first characters.
func guardAnswerLine(allow bool, call, reason string) string {
	call = guardShownCall(call)
	if allow {
		return "Watchman: you may run this once within 30 minutes, exactly as before: " + call
	}
	return "Watchman: do not run this: " + call + ". " + watchman.Clip(onOneLine(reason), errorTextLimit)
}

// guardShownCall is a call as its line shows it.
func guardShownCall(call string) string {
	text := []rune(onOneLine(call))
	return string(text[:min(len(text), guardLineCall)])
}

// guardCallText is the call in a guard item's question, "<limit> — <tool>:
// <call>" (the guard hook's watchmanGuardLine).
func guardCallText(question string) string {
	_, call, _ := strings.Cut(question, " — ")
	_, text, ok := strings.Cut(call, ": ")
	if !ok {
		return question
	}
	return text
}

// lostGuardAnswers is what the next stall ping of session id adds: the lines
// of the answers that never reached it for sure ("" = none). A pass that ran
// out is given again, once, for GuardPassFor from now; a merge's is not, the
// agent runs it again for a new check. told hears how the ping
// went: typed, the answers are told; in any other case the passes end again as
// before and the next ping gives them.
func (t *Twin) lostGuardAnswers(id int64, now time.Time) (text string, told func(delivery string)) {
	told = func(string) {}
	lost, err := t.untoldGuardAnswers(id, now)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return "", told
	}
	var ids []int64
	var renewed []db.GuardAnswer
	for _, a := range lost {
		if len(ids) == guardPingAnswers {
			break
		}
		if a.MergePR != nil && a.Allow && !a.PassUntil.After(now) {
			ids = append(ids, a.ID)
			text += " " + guardMergeAgainLine(*a.MergePR)
			continue
		}
		if a.Allow && !a.PassUntil.After(now) {
			ok, err := t.d.DB.MoveGuardPass(a.ID, a.PassUntil, now.Add(GuardPassFor))
			if err != nil {
				log.Printf("watchman stall: %v", err)
			}
			if err != nil || !ok {
				continue
			}
			renewed = append(renewed, a)
		}
		ids = append(ids, a.ID)
		if a.Allow && a.MergePR != nil {
			text += " " + guardMergeLine(*a.MergePR)
		} else {
			text += " " + guardAnswerLine(a.Allow, guardCallText(a.Question), a.Reason)
		}
	}
	return text, func(delivery string) {
		if lineTyped(delivery) {
			for _, id := range ids {
				if err := t.d.DB.NoteWatchmanItemDelivery(id, delivery); err != nil {
					log.Printf("watchman stall: %v", err)
				}
			}
			return
		}
		for _, a := range renewed {
			if _, err := t.d.DB.MoveGuardPass(a.ID, now.Add(GuardPassFor), a.PassUntil); err != nil {
				log.Printf("watchman stall: %v", err)
			}
		}
	}
}

// untoldGuardAnswers is the session's untold answers but those whose line
// this process is typing or holds. An answer is in guardLines from before its
// commit until its delivery is written, so one that left it after the first
// read shows its delivery in the second.
func (t *Twin) untoldGuardAnswers(id int64, now time.Time) ([]db.GuardAnswer, error) {
	first, err := t.d.DB.UntoldGuardAnswers(id, now)
	if err != nil || len(first) == 0 {
		return nil, err
	}
	free := map[int64]bool{}
	for _, a := range first {
		_, busy := t.guardLines.Load(a.ID)
		free[a.ID] = !busy
	}
	again, err := t.d.DB.UntoldGuardAnswers(id, now)
	if err != nil {
		return nil, err
	}
	var out []db.GuardAnswer
	for _, a := range again {
		if free[a.ID] {
			out = append(out, a)
		}
	}
	return out, nil
}
