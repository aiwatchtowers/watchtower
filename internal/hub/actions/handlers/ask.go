package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionstate"
)

// askTimeoutMessage is AskAnswerHandler.timeoutMessage, verbatim.
const askTimeoutMessage = "Your tower did not finish this answer in time — check the ask there"

// result.delivery values of an ask answer (mobile POC spec §5.2; the
// answer path's own in askanswer). deliveryCopied is the hub's clipboard
// fallback on a desktop host.
const (
	deliverySubmitted  = askanswer.DeliverySubmitted
	deliveryTyped      = askanswer.DeliveryTyped
	deliveryHeld       = askanswer.DeliveryHeld
	deliveryCopied     = "copied"
	deliveryNoSession  = askanswer.DeliveryNoSession
	deliveryAutomation = askanswer.DeliveryAutomation
	// deliveryUnknown: the answer line went natively and its confirmation
	// never came; kept and echoed like the others, the ask stays answered.
	deliveryUnknown = askanswer.DeliveryUnknown
	// deliveryCannotType is kept, never echoed as a delivery: the answer is
	// stored but its line could not be typed (echo failed cannot_type).
	deliveryCannotType = askanswer.DeliveryCannotType
)

// cannotTypeSavedMessage is an ask answer's cannot_type echo: the answer
// itself was stored, only its line could not be typed.
const cannotTypeSavedMessage = "Your answer was saved. " + CannotTypeMessage

// askNotOpenMessage is the ask_not_open echo's sentence; the phone's Ask
// screen names the ask's state from the reason itself.
const askNotOpenMessage = "This ask is no longer open on your tower"

// askUnreadableMessage answers an ask the tower could not read.
const askUnreadableMessage = "Your tower could not read this ask — try again"

// askAnswer is `ask_answer` (params {workbench_id, answer}, entity the ask
// id): the answer re-validated by Go's own reader, stored in one guarded write
// (WHERE status = 'open'), then delivered, held or left to the brief
// (PROJ-12). A re-run of an action whose answer is already stored is applied
// again with the delivery the sidecar kept, with no second write and no
// second line; any other ask that is not open is ask_not_open. A timeout is
// outcome_unknown: the answer may still land.
func (h *Handlers) askAnswer(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withTimeout(ctx, "ask_answer", askTimeoutMessage, func(ctx context.Context) actions.Outcome {
		return h.applyAskAnswer(ctx, r)
	})
}

func (h *Handlers) applyAskAnswer(ctx context.Context, r actions.Request) actions.Outcome {
	askID, okAsk := entityID(r)
	workbenchID, okWB := intParam(r, "workbench_id")
	rawAnswer, okAnswer := r.Action.Params["answer"]
	if !okAsk || !okWB || !okAnswer || !bytes.HasPrefix(bytes.TrimSpace(rawAnswer), []byte("{")) {
		return failed(reasonInvalidParams, "ask_answer needs an ask id, workbench_id and answer")
	}
	// Scope first (spec §5.2 rule 3). A read error is not "not found".
	ask, err := h.d.DB.GetOwnerAsk(workbenchID, askID)
	if errors.Is(err, db.ErrAskNotFound) {
		return failed(reasonNotFound, "No such ask on this workbench")
	}
	if err != nil {
		return writeFailed("ask_answer: reading the ask", err, askUnreadableMessage)
	}
	var payload asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &payload); err != nil {
		return failed(reasonWriteFailed, fmt.Sprintf("ask %d: its payload cannot be read", askID))
	}
	given, err := askanswer.DecodeAnswer(rawAnswer)
	if err != nil {
		return failed(reasonInvalidAnswer, "The answer could not be read: "+err.Error())
	}
	if ask.Status != "open" {
		return h.rerun(r, ask, payload, given)
	}
	if !h.beginAnswering(askID) {
		return failed(reasonConflict, "Another answer to this ask is being saved on your tower")
	}
	defer h.endAnswering(askID)

	answer, err := h.specReviewAnswer(ask, given)
	if err != nil {
		return writeFailed("ask_answer: reading the spec review's comments", err, "Your tower could not read the spec review's comments — try again")
	}
	answer = askanswer.NormalizeAnswer(answer, payload)
	if problem := askanswer.AnswerProblem(ask.Kind, ask.DocType, payload, answer); problem != nil {
		return failed(reasonInvalidAnswer, problem.Error())
	}
	res, err := h.d.Answerer.Answer(ctx, askanswer.AnswerRequest{Ask: ask, Answer: answer})
	if err != nil {
		return writeFailed("ask_answer: saving the answer", err, "Your tower could not save the answer — try again")
	}
	if !res.Stored {
		return failed(reasonAskNotOpen, askNotOpenMessage)
	}
	delivery := res.Delivery
	kept := delivery
	if res.ReturnHeld {
		kept = keptReturnHeld
	}
	h.rememberDelivery(r.RecordName, kept)
	if delivery == deliveryCannotType {
		return failed(reasonCannotType, cannotTypeSavedMessage)
	}
	if ask.AutomationRunID.Valid {
		h.wake()
	}
	return deliveredOutcome(delivery, res.ReturnHeld)
}

// deliveredOutcome is an applied echo of a line that went to delivery.
// returnHeld adds result.return_held beside `typed`: the host presses the
// Return itself when the open tool call ends. A phone before it reads `typed`
// alone, as it did.
func deliveredOutcome(delivery string, returnHeld bool) actions.Outcome {
	o := actions.Outcome{Status: wire.StatusApplied, Delivery: delivery}
	if returnHeld {
		o.Result = map[string]any{"return_held": true}
	}
	return o
}

// rerun answers an ask no longer open: applied again when it holds this very
// answer (answered, or delivered by the brief since), echoing the delivery the
// sidecar kept — none when the hub stopped before keeping it, or when the
// sidecar cannot be read (the answer is saved: the phone is never told it is
// not); otherwise ask_not_open.
func (h *Handlers) rerun(r actions.Request, ask *db.OwnerAsk, payload asks.Payload, given asks.Answer) actions.Outcome {
	if ask.Status != "answered" && ask.Status != "delivered" {
		return failed(reasonAskNotOpen, askNotOpenMessage)
	}
	stored, err := asks.ParseAnswer([]byte(ask.Answer))
	if err != nil || !reflect.DeepEqual(stored, askanswer.NormalizeAnswer(given, payload)) {
		return failed(reasonAskNotOpen, askNotOpenMessage)
	}
	delivery, err := h.keptDelivery(r.RecordName)
	if err != nil {
		log.Printf("hub handlers: %s", failureClass("ask_answer: reading the kept delivery", err))
		delivery = ""
	}
	if delivery == deliveryCannotType {
		return failed(reasonCannotType, cannotTypeSavedMessage)
	}
	if delivery == keptReturnHeld {
		return deliveredOutcome(deliveryTyped, true)
	}
	return deliveredOutcome(delivery, false)
}

func (h *Handlers) beginAnswering(askID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.answering[askID] {
		return false
	}
	h.answering[askID] = true
	return true
}

func (h *Handlers) endAnswering(askID int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.answering, askID)
}

// copyLine is the .copied fallback of a line the host could not paste
// (askanswer.Hooks.NoPasteMode): the line on the clipboard, only on a
// desktop host (a fresh Desktop heartbeat shows the hint); anywhere else the
// session cannot take the line.
func (h *Handlers) copyLine(line string) string {
	if h.d.DesktopHost() && h.d.Clipboard != nil {
		if err := h.d.Clipboard(line); err == nil {
			return deliveryCopied
		}
		log.Printf("hub handlers: an answer's clipboard write failed")
	}
	return deliveryCannotType
}

// readState reads the session's agent status for live's run; fresh is false
// when the read failed (a permission prompt shown since may be missed).
func (h *Handlers) readState(ctx context.Context, sessionID int64, live LiveRun) (sessionstate.State, sessionstate.Row, bool) {
	return askanswer.ReadState(ctx, h.d.DB, sessionID, live, h.d.Clock())
}

// vouch is a delivery check's answer over a readState (sessionline.Vouch).
func vouch(s sessionstate.State, row sessionstate.Row, fresh bool) CheckAnswer {
	fresh, canSubmit, answersDialog, toolOpen := sessionline.Vouch(row, s, fresh)
	return CheckAnswer{Fresh: fresh, CanSubmit: canSubmit, AnswersDialog: answersDialog, ToolOpen: toolOpen}
}

// DeliverHeld tries every held answer again (askanswer.Answerer.DeliverHeld,
// after a read of the session states) and returns when all have ended, then
// the held phone lines (PROJ-16), then the running actions' late echoes due
// again. The lane uses RetryHeld.
func (h *Handlers) DeliverHeld(ctx context.Context) {
	h.d.Answerer.DeliverHeld(ctx)
	h.afterHeldAnswers(ctx)
}

// RetryHeld is the state lane's pass after each read of the session states:
// askanswer.Answerer.RetryHeld (a native answer line that waits for the
// agent's confirmation runs in the background, so it never stops the lane),
// then the held phone lines and the late echoes, as DeliverHeld.
func (h *Handlers) RetryHeld(ctx context.Context) {
	h.d.Answerer.RetryHeld(ctx)
	h.afterHeldAnswers(ctx)
}

// WaitAnswerer returns once the Answerer's background retry has ended; the
// hub calls it after its lane stopped and its context was cancelled.
func (h *Handlers) WaitAnswerer() { h.d.Answerer.Wait() }

func (h *Handlers) afterHeldAnswers(ctx context.Context) {
	h.deliverHeldLines(ctx)
	// Late echoes of running actions that failed while this hub stayed
	// attached, once their backoff ended (#2572 F1).
	h.d.Running.RetryDone()
}

// keptReturnHeld is what ask_answer_deliveries keeps for a line left typed
// whose Return the host held; never echoed.
const keptReturnHeld = "typed_return_held"

// rememberDelivery keeps the delivery of a stored answer for a re-run of the
// same action (ask_answer_deliveries). A failure costs a re-run only its
// delivery key: the answer itself is stored, so the echo stays applied.
func (h *Handlers) rememberDelivery(record, delivery string) {
	at := float64(h.d.Clock().UnixNano()) / 1e9
	err := h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO ask_answer_deliveries (record_name, delivery, at) VALUES (?, ?, ?)`,
			record, delivery, at)
		return err
	})
	if err != nil {
		log.Printf("hub handlers: an ask answer's delivery was not kept")
	}
}

// keptDelivery is the delivery rememberDelivery kept for record; "" when none.
func (h *Handlers) keptDelivery(record string) (string, error) {
	var delivery string
	err := h.d.Store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT delivery FROM ask_answer_deliveries WHERE record_name = ?`, record).Scan(&delivery)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("reading a kept delivery: %w", err)
	}
	return delivery, nil
}
