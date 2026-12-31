package sessionhost

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"watchtower/internal/harness"
)

// CheckTimeout bounds how long a delivery waits, after its pause, for the
// requesting connection's DeliverCheckReply. No answer in time counts as a
// failed re-check: the line stays typed and no Return follows.
const CheckTimeout = 5 * time.Second

// Deliver outcomes (DeliveredMsg.Outcome).
const (
	// OutcomeSubmitted: pasted, then Return — ours, or the owner's own
	// during the pause.
	OutcomeSubmitted = "submitted"
	// OutcomeTyped: pasted and left in the prompt without its Return.
	OutcomeTyped = "typed"
	// OutcomeHeld: nothing written (Reason HeldPromptHasText or HeldDialog;
	// with AllowNative also HeldNativeBusy, HeldNativeSlow, or a failed
	// re-check's TypedCheckFailed or TypedCannotSubmit).
	OutcomeHeld = "held"
	// OutcomeNoSession: no running session of that row, run and launch, or
	// the run changed during the pause.
	OutcomeNoSession = "no_session"
	// OutcomeNoPasteMode: bracketed paste is off; nothing written.
	OutcomeNoPasteMode = "no_paste_mode"
	// DeliverUnknown: the line went through the run's own channel, which did
	// not confirm it. It may have arrived, so it is never sent again.
	DeliverUnknown = "unknown"
)

// The holds of a line with AllowNative (DeliveredMsg.Reason with
// OutcomeHeld); nothing was written either way.
const (
	// HeldNativeBusy: another line was on the run's channel past nativeTurnWait.
	HeldNativeBusy = "native_busy"
	// HeldNativeSlow: the channel refused after nativePasteBy, too late for
	// the paste's own waits. The channel is off for the run, so the next try
	// pastes.
	HeldNativeSlow = "native_slow"
)

const (
	// nativeTurnWait bounds the wait for another line on the run's channel.
	nativeTurnWait = 5 * time.Second
	// nativePasteBy is the latest time after the request the paste may start:
	// its pause and re-check take up to 10 s more.
	nativePasteBy = 10 * time.Second
	// HostLongestNative is the longest a delivery with AllowNative takes in
	// the host: the turn, the re-check and the route's Send. The app's
	// limit sits above it (testdata/native_limits.json pins both).
	HostLongestNative = nativeTurnWait + CheckTimeout + harness.LineSendLimit
)

// MaxSettle caps DeliverReq.SettleMs: a longer pause would keep the
// pending Return, and with it every phone line held, that long.
const MaxSettle = CheckTimeout

// HeldPromptHasText is the one hold the host decides: under
// HoldIfPromptText the prompt held the owner's draft, a line in its pause or
// a line left typed. Every line gets it, HoldIfPromptText or not, while the
// row's first prompt has yet to go in (pluginwatch.go).
const HeldPromptHasText = "prompt_has_text"

// HeldDialog is the hold reason when, under HoldIfPromptText, a permission dialog was up when the
// line came: nothing is written, so the paste can never answer it (PROJ-16,
// PROJ-23), however the dialog opened after the caller's own state read.
const HeldDialog = "held_dialog"

// LostAfterPaste is OutcomeNoSession's reason when the run ended or changed
// during the pause, after the line was pasted: unlike a no_session before
// the paste, the line may have reached the agent.
const LostAfterPaste = "lost_after_paste"

// ReturnLost is OutcomeNoSession's reason when the line was pasted and the
// pause allowed its Return, but the PTY refused the Return's write: the
// paste is in, so the line may have reached the agent. Kept apart from
// LostAfterPaste because session-message delivery queues a sub-session's
// finish line again after it; any other message is unconfirmed, as after
// LostAfterPaste. A caller that must never type a line twice (Watchman's fix
// request, askanswer.DeliverLineUnsure) reads it as unsure.
const ReturnLost = "return_lost"

// Why a line was left typed (DeliveredMsg.Reason with OutcomeTyped), for the
// caller's log: codes only, never text.
const (
	TypedBesideText        = "beside_text"         // the prompt held text before the paste
	TypedNoSubmit          = "submit_if_false"     // the caller's pre-check said no Return
	TypedEndsInBackslash   = "ends_in_backslash"   // a Return after the line's `\` would be a line break
	TypedCheckFailed       = "check_failed"        // the re-check failed, timed out or its connection dropped
	TypedDialog            = "dialog"              // a permission dialog after the pause
	TypedCannotSubmit      = "cannot_submit"       // the caller's re-check said no Return
	TypedTextDuringPause   = "text_during_pause"   // the owner typed during the pause
	TypedToolOpen          = "tool_open"           // a tool call is open; the Return may still follow (EventSubmitted)
	TypedOwnerReturnDialog = "owner_return_dialog" // the owner's Return in the pause may have gone into a dialog
)

// DeliveryEvent kinds (DeliveryEventMsg.Kind).
const (
	EventPasted    = "pasted"
	EventLeftTyped = "left_typed"
	EventSubmitted = "submitted"
)

// DeliverReq asks the host to type one line into a session — one bracketed
// paste, then, after a pause, one Return of its own only into a prompt that
// held nothing before and after the pause (PROJ-12). The connection is never
// bound to the session.
type DeliverReq struct {
	// ID names the request on its connection; the DeliverCheck and the
	// Delivered answer carry it.
	ID     string `json:"id"`
	Row    int64  `json:"row"`
	Run    string `json:"run"`
	Launch uint64 `json:"launch"`
	Text   string `json:"text"`
	// KeepLineBreaks / KeepFormat: PasteText's cleaning.
	KeepLineBreaks bool `json:"keep_line_breaks,omitempty"`
	KeepFormat     bool `json:"keep_format,omitempty"`
	// SettleMs is the pause between paste and Return; zero or less uses
	// the agent profile's PasteSettle, more than MaxSettle is MaxSettle.
	SettleMs int `json:"settle_ms,omitempty"`
	// SubmitIf is the caller's pre-check: false only pastes.
	SubmitIf bool `json:"submit_if,omitempty"`
	// HoldIfPromptText: write nothing while the prompt holds text (every
	// phone line, PROJ-16); answered held(prompt_has_text).
	HoldIfPromptText bool `json:"hold_if_prompt_text,omitempty"`
	// AllowNative lets the line go through the run's own channel when it has
	// one registered for Conversation; the paste otherwise. Client.Deliver
	// drops it for a host without FeatureNativeLine.
	AllowNative bool `json:"allow_native,omitempty"`
	// Conversation is the conversation id the caller's row holds.
	Conversation string `json:"conversation,omitempty"`
	// NeverHold: a Return an open tool call keeps back is never held
	// (holdReturn), the line stays typed: a goal chat's line, whose caller is
	// not asked again whether the session is still the goal's. A host that
	// does not know the field holds it.
	NeverHold bool `json:"never_hold,omitempty"`
}

// DeliverCheckMsg asks the requesting connection, after the pause, to
// re-check the session's state before the Return.
type DeliverCheckMsg struct {
	ID string `json:"id"`
}

// DeliverCheckReplyMsg answers a DeliverCheck. Fresh: the caller's re-read
// succeeded. CanSubmit: its conditions for a Return still hold.
// AnswersDialog: a permission dialog is up, so an owner's Return during the
// pause may have answered it instead of sending the line. ToolOpen: an open
// tool call is all that keeps CanSubmit false, so the host holds the Return
// (holdReturn) and answers typed at once. A host before it leaves the line
// typed.
type DeliverCheckReplyMsg struct {
	ID            string `json:"id"`
	Fresh         bool   `json:"fresh"`
	CanSubmit     bool   `json:"can_submit"`
	AnswersDialog bool   `json:"answers_dialog,omitempty"`
	ToolOpen      bool   `json:"tool_open,omitempty"`
}

// DeliveredMsg answers a Deliver.
type DeliveredMsg struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	// ReturnHeld (with OutcomeTyped): the host keeps the line's Return and
	// presses it itself when the open tool call ends. Absent from a host that
	// leaves it to the owner.
	ReturnHeld bool `json:"return_held,omitempty"`
}

// DeliveryEventMsg tells the session's attached client what a delivery did,
// so its pane keeps showing its hints. BesideText (with EventLeftTyped): the
// line shares the prompt with other text not submitted, so the owner's
// Return sends them together (Desktop's sharedPrompts).
//
// With EventLeftTyped, ID is the delivery's DeliverReq.ID (the requester's
// own id, so only a requester whose ids are unique can tell its own line from
// another client's) and EndsInBackslash whether the line left typed ends in
// `\`, so the pane's mirror of the prompt applies the line's `\` where the
// host did, whichever of this event and the requester's Delivered comes
// first. Both are absent from a host before them: the line's `\` is unknown.
//
// ReturnHeld (with EventLeftTyped): the Return is held for an open tool call
// and the owner presses nothing. It ends with one more event of the same ID:
// EventSubmitted when it went, or EventLeftTyped without ReturnHeld when the
// host gave it up and the Return is the owner's; or with the run, with no
// event. EventSubmitted carries an ID for such a line only.
type DeliveryEventMsg struct {
	Row             int64  `json:"row"`
	Run             string `json:"run"`
	Kind            string `json:"kind"`
	BesideText      bool   `json:"beside_text,omitempty"`
	ID              string `json:"id,omitempty"`
	EndsInBackslash *bool  `json:"ends_in_backslash,omitempty"`
	ReturnHeld      bool   `json:"return_held,omitempty"`
}

// deliver starts a delivery for c. It runs on its own goroutine: its pause
// and re-check must not stop the connection's other frames (the
// DeliverCheckReply among them).
func (s *Server) deliver(c *conn, p []byte) {
	start := s.opts.Now() // the paste's deadline counts from here
	var req DeliverReq
	if err := json.Unmarshal(p, &req); err != nil {
		c.sendError(fmt.Sprintf("deliver: bad request: %v", err))
		return
	}
	if req.ID == "" {
		c.sendError("deliver: empty id")
		return
	}
	// A line that cleans to nothing types nothing: no empty paste, no
	// Return into an empty prompt.
	if PasteText(req.Text, req.KeepLineBreaks, req.KeepFormat) == "" {
		c.sendError("deliver: empty text")
		return
	}
	replies, ok := c.expectCheck(req.ID)
	if !ok {
		c.sendError(fmt.Sprintf("deliver: id %q already in use", req.ID))
		return
	}
	go func() {
		defer c.dropCheck(req.ID)
		out := s.runDelivery(c, req, replies, start)
		out.ID = req.ID
		c.send(Delivered, encode(out))
		if s.opts.delivered != nil {
			s.opts.delivered()
		}
	}()
}

// runDelivery is Deliver's algorithm: the run's own channel first when the
// request allows it, else the paste.
func (s *Server) runDelivery(c *conn, req DeliverReq, replies <-chan DeliverCheckReplyMsg, start time.Time) DeliveredMsg {
	sess := s.lookup(req.Row, req.Run)
	if sess == nil || sess.launch != req.Launch {
		return DeliveredMsg{Outcome: OutcomeNoSession}
	}
	if sess.heldPromptFirst() {
		// The reason every caller knows and tries again after.
		return heldFor(HeldPromptHasText)
	}
	text := PasteText(req.Text, req.KeepLineBreaks, req.KeepFormat)
	// A run its hooks have not reported goes no other way than the paste.
	triedNative := false
	if req.AllowNative && req.SubmitIf {
		out, done, tried := s.deliverNative(c, sess, req, text, replies, start)
		if done {
			return out
		}
		triedNative = tried
	}
	return s.pasteLine(c, sess, req, PastePayload(text), replies, triedNative)
}

// pasteLine pastes the line and, after a pause, submits it (PROJ-12). Every
// exit clears the pending Return it set. afterNative: the run's own channel
// refused the line, which then holds at a permission dialog as a native
// line would (spec C4), HoldIfPromptText or not.
func (s *Server) pasteLine(c *conn, sess *session, req DeliverReq, payload []byte, replies <-chan DeliverCheckReplyMsg, afterNative bool) DeliveredMsg {
	// Decide and paste under wmu, so no owner key lands between the
	// prompt read and the paste.
	sess.wmu.Lock()
	sess.mu.Lock()
	if sess.exited || sess.reaped {
		sess.mu.Unlock()
		sess.wmu.Unlock()
		return DeliveredMsg{Outcome: OutcomeNoSession}
	}
	if !sess.modes.On(bracketedPasteMode) {
		sess.mu.Unlock()
		sess.wmu.Unlock()
		return DeliveredMsg{Outcome: OutcomeNoPasteMode}
	}
	if sess.prompt.dialog && (req.HoldIfPromptText || afterNative) {
		sess.mu.Unlock()
		sess.wmu.Unlock()
		return DeliveredMsg{Outcome: OutcomeHeld, Reason: HeldDialog}
	}
	besideText := sess.prompt.holdsText()
	if besideText && req.HoldIfPromptText {
		sess.mu.Unlock()
		sess.wmu.Unlock()
		return DeliveredMsg{Outcome: OutcomeHeld, Reason: HeldPromptHasText}
	}
	pause := sess.prompt.pasteLine(payload, req.SubmitIf)
	sess.mu.Unlock()
	_, err := sess.ptmx.Write(payload)
	sess.wmu.Unlock()
	if err != nil {
		// Only a closed PTY refuses a write: the session is gone.
		if pause {
			sess.endPauseLocked()
		}
		return DeliveredMsg{Outcome: OutcomeNoSession}
	}
	sess.event(EventPasted)
	if !pause {
		sess.leftTyped(req.ID, besideText, pasteEndsInBackslash(payload))
		reason := TypedNoSubmit
		switch {
		case besideText:
			reason = TypedBesideText
		case req.SubmitIf:
			reason = TypedEndsInBackslash
		}
		return DeliveredMsg{Outcome: OutcomeTyped, Reason: reason}
	}

	s.opts.settle(settleFor(req.SettleMs, sess.profile))
	if s.opts.inPause != nil {
		s.opts.inPause()
	}
	reply := s.recheck(c, req.ID, replies)
	return s.afterPause(sess, req, reply)
}

// settleFor is the pause for settleMs: the profile's PasteSettle for zero or
// less, at most MaxSettle.
func settleFor(settleMs int, prof Profile) time.Duration {
	if settleMs <= 0 {
		return prof.PasteSettle
	}
	return min(time.Duration(settleMs)*time.Millisecond, MaxSettle)
}

// recheck sends the DeliverCheck and waits for its reply. A reply that
// does not come within the check timeout, or a connection that drops,
// reads as not fresh. A delivery can ask twice (the run's own channel
// refused the line, then the paste): an extra or late reply to the first
// question never answers the second.
func (s *Server) recheck(c *conn, id string, replies <-chan DeliverCheckReplyMsg) DeliverCheckReplyMsg {
	c.checkSent(id)
	defer c.checkAnswered(id)
	c.send(DeliverCheck, encode(DeliverCheckMsg{ID: id}))
	select {
	case r := <-replies:
		return r
	case <-s.opts.after(s.opts.checkTimeout):
	case <-c.done:
	}
	return DeliverCheckReplyMsg{ID: id}
}

// afterPause ends the pause and writes the Return only when the run is the
// same, the re-check is fresh and allows it, no dialog is up and nothing
// reached the prompt meanwhile, by lookBeforeReturn too; an open tool call
// hands it to holdReturn, or leaves a NeverHold line typed. An
// owner's submitting Return during the pause sent the line, unless the re-check failed or shows a dialog.
func (s *Server) afterPause(sess *session, req DeliverReq, reply DeliverCheckReplyMsg) DeliveredMsg {
	sess.wmu.Lock()
	defer sess.wmu.Unlock()
	cur := s.lookup(req.Row, req.Run)
	if cur == sess && reply.Fresh && reply.CanSubmit && !reply.ToolOpen && !reply.AnswersDialog && !sess.promptTouched() {
		reply = s.lookBeforeReturn(sess, req, reply)
	}
	sess.mu.Lock()
	draft := sess.prompt.draft.holdsText()
	if !req.NeverHold && cur == sess && !sess.exited && !sess.reaped && reply.Fresh && reply.ToolOpen && !reply.AnswersDialog &&
		!sess.prompt.dialog && !sess.prompt.ownerReturnInPause && !draft && s.holds(sess) {
		sess.mu.Unlock()
		noBackslash := false
		sess.sendEvent(DeliveryEventMsg{Kind: EventLeftTyped, ID: req.ID, EndsInBackslash: &noBackslash, ReturnHeld: true})
		go s.holdReturn(sess, req)
		return DeliveredMsg{Outcome: OutcomeTyped, Reason: TypedToolOpen, ReturnHeld: true}
	}
	ownerReturned := sess.prompt.endPause()
	if cur != sess || sess.exited || sess.reaped {
		sess.mu.Unlock()
		return DeliveredMsg{Outcome: OutcomeNoSession, Reason: LostAfterPaste}
	}
	dialog := reply.AnswersDialog || sess.prompt.dialog
	reason := ""
	switch {
	case !reply.Fresh:
		reason = TypedCheckFailed
	case ownerReturned && (dialog || reply.ToolOpen): // the call may wait at a prompt
		reason = TypedOwnerReturnDialog
	case ownerReturned:
		sess.mu.Unlock()
		sess.event(EventSubmitted)
		return DeliveredMsg{Outcome: OutcomeSubmitted}
	case reply.ToolOpen && !draft && !dialog:
		reason = TypedToolOpen
	case !reply.CanSubmit && !reply.ToolOpen:
		reason = TypedCannotSubmit
	case draft:
		reason = TypedTextDuringPause
	case dialog:
		reason = TypedDialog
	}
	if reason != "" {
		besideText := draft
		sess.prompt.leaveTyped()
		sess.mu.Unlock()
		sess.leftTyped(req.ID, besideText, false) // a line with its pause ends in no `\`
		return DeliveredMsg{Outcome: OutcomeTyped, Reason: reason}
	}
	sess.prompt.appSubmitted()
	sess.mu.Unlock()
	if err := s.writeSubmit(sess); err != nil {
		return DeliveredMsg{Outcome: OutcomeNoSession, Reason: ReturnLost}
	}
	sess.event(EventSubmitted)
	return DeliveredMsg{Outcome: OutcomeSubmitted}
}

// promptTouched reports what alone keeps a paused line's Return back: the
// owner's own Return or text, a dialog, an exit.
func (s *session) promptTouched() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited || s.reaped || s.prompt.dialog || s.prompt.ownerReturnInPause || s.prompt.draft.holdsText()
}

// writeSubmit writes the line's Return (a test's submitWrite instead).
func (s *Server) writeSubmit(sess *session) error {
	if s.opts.submitWrite != nil {
		return s.opts.submitWrite()
	}
	_, err := sess.ptmx.Write(sess.profile.Submit)
	return err
}

// endPauseLocked ends a pause on an exit path that writes no Return.
func (s *session) endPauseLocked() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompt.endPause()
}

// event sends a DeliveryEvent to the session's attached client, if any.
func (s *session) event(kind string) {
	s.sendEvent(DeliveryEventMsg{Kind: kind})
}

// leftTyped sends the EventLeftTyped of delivery id, whose line ends in `\`
// or not.
func (s *session) leftTyped(id string, besideText, endsInBackslash bool) {
	s.sendEvent(DeliveryEventMsg{
		Kind: EventLeftTyped, BesideText: besideText, ID: id, EndsInBackslash: &endsInBackslash,
	})
}

func (s *session) sendEvent(m DeliveryEventMsg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		m.Row, m.Run = s.key.row, s.key.run
		s.conn.send(DeliveryEvent, encode(m))
	}
}

// expectCheck registers a delivery's id on the connection; false when the
// id is already in flight there.
func (c *conn) expectCheck(id string) (<-chan DeliverCheckReplyMsg, bool) {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	if c.checks == nil {
		c.checks = map[string]*pendingCheck{}
	}
	if _, ok := c.checks[id]; ok {
		return nil, false
	}
	pc := &pendingCheck{replies: make(chan DeliverCheckReplyMsg, 1)}
	c.checks[id] = pc
	return pc.replies, true
}

// pendingCheck is one delivery waiting on its connection. sent: the host
// asked its DeliverCheck; a reply before that is not an answer to it.
type pendingCheck struct {
	replies chan DeliverCheckReplyMsg
	sent    bool
}

// checkSent marks the delivery's DeliverCheck as asked, from here on a
// reply counts.
func (c *conn) checkSent(id string) {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	if pc := c.checks[id]; pc != nil {
		pc.sent = true
	}
}

// checkAnswered closes the delivery's question: a reply from here on, or
// one already queued, is dropped.
func (c *conn) checkAnswered(id string) {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	if pc := c.checks[id]; pc != nil {
		pc.sent = false
		select {
		case <-pc.replies:
		default:
		}
	}
}

func (c *conn) dropCheck(id string) {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	delete(c.checks, id)
}

// answerCheck hands a DeliverCheckReply to its waiting delivery. A reply
// for no delivery in flight (late, or a second one), or one sent before the
// host asked (a pre-answer), is dropped.
func (c *conn) answerCheck(p []byte) {
	var m DeliverCheckReplyMsg
	if err := json.Unmarshal(p, &m); err != nil {
		c.sendError(fmt.Sprintf("deliver_check_reply: bad request: %v", err))
		return
	}
	// Sent under checksMu, so a reply read before checkAnswered drained the
	// question can never land after it and answer the next one. The send
	// never blocks: the channel is buffered and a full one drops it.
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	if pc := c.checks[m.ID]; pc != nil && pc.sent {
		select {
		case pc.replies <- m:
		default:
		}
	}
}

// deliverIDs numbers a Client's deliveries when the caller names none.
var deliverIDs atomic.Uint64

// Deliver types r.Text into a session (PROJ-12) and returns the host's
// outcome. After the pause the host asks for a re-check: check runs with a
// context bounded by CheckTimeout and its answer decides the Return. check
// must not use this Client. The call holds the Client for the whole delivery
// — the pause (up to MaxSettle) plus up to CheckTimeout for the re-check —
// so every other call on it (PromptHint, an Interrupt's InputTo, List, Stop)
// waits behind it: deliver on a Client of its own and send hints and
// interrupts on another. An empty r.ID is filled in. Text that cleans to
// nothing is refused (a *HostError), nothing written. With r.AllowNative the
// check runs before the line goes through the run's own channel, and once more
// when the channel refused it and the line is pasted; the call can then take
// up to HostLongestNative and end DeliverUnknown.
func (c *Client) Deliver(ctx context.Context, r DeliverReq, check func(context.Context) DeliverCheckReplyMsg) (DeliveredMsg, error) {
	if r.ID == "" {
		r.ID = "d" + strconv.FormatUint(deliverIDs.Add(1), 10)
	}
	// An older host would paste the line and leave the caller expecting a
	// native outcome.
	if !c.Supports(FeatureNativeLine) {
		r.AllowNative = false
	}
	// Too large for one frame: no retry can send it, so it is refused here,
	// before any I/O, and never reads as not written (that is requeued).
	req := encode(r)
	if len(req) > MaxPayload {
		return DeliveredMsg{}, fmt.Errorf("deliver: %w", ErrDeliverTooLarge)
	}
	// wrote: a byte of the request went out, so the host may have read it
	// and the line is maybe-sent; none (a context done first, or a write
	// failed with nothing written) is not sent.
	wrote := false
	_, p, err := c.do(ctx, func() (FrameType, []byte, error) {
		n, err := writeFrameN(c.nc, Deliver, req)
		wrote = n > 0
		if err != nil {
			return 0, nil, err
		}
		for {
			ft, p, err := c.readUntilAny(Delivered, DeliverCheck)
			if err != nil {
				return ft, p, err
			}
			if ft == Delivered {
				var m DeliveredMsg
				if json.Unmarshal(p, &m) == nil && m.ID == r.ID {
					return ft, p, nil
				}
				continue
			}
			var m DeliverCheckMsg
			if json.Unmarshal(p, &m) != nil || m.ID != r.ID {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, CheckTimeout)
			reply := check(cctx)
			cancel()
			reply.ID = r.ID
			if err := WriteFrame(c.nc, DeliverCheckReply, encode(reply)); err != nil {
				return 0, nil, err
			}
		}
	})
	if err != nil && !wrote {
		return DeliveredMsg{}, fmt.Errorf("deliver: %w: %w", ErrDeliverNotWritten, err)
	}
	if err != nil {
		return DeliveredMsg{}, fmt.Errorf("deliver: %w", err)
	}
	var m DeliveredMsg
	if err := json.Unmarshal(p, &m); err != nil {
		return DeliveredMsg{}, fmt.Errorf("deliver: %w", err)
	}
	return m, nil
}
