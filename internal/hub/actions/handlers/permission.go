package handlers

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
	"watchtower/internal/sessionstate"
)

// Wire reasons of the PROJ-21 kinds (the Kit's ActionReason).
const (
	reasonNotPending        = "not_pending"
	reasonAnswerOnMac       = "answer_on_mac"
	reasonSessionNotRunning = "session_not_running"
	reasonNotWorking        = "not_working"
	reasonExpired           = "expired"
)

// PROJ-21 values (PermissionAnswerHandlers), verbatim.
const (
	// InterruptMaxAge is the oldest interrupt the hub still sends: an Esc must
	// not land on a later turn the owner never saw.
	InterruptMaxAge = 120 * time.Second

	permissionTimeoutMessage = "Your tower did not finish this in time — check the session there"
	answeredOnMacMessage     = "Answered on your tower"
	tooLateMessage           = "Too late — answer on your tower"
	terminalDialogMessage    = "Only the terminal on your tower can answer this one"
	sessionGoneMessage       = "This session no longer exists on your tower"
	promptMayBeOpenMessage   = "A permission prompt may be open — answer it on your tower or with Deny"
	notRunningMessage        = "This session is not running on your tower"
	// sessionUnreadableMessage and sessionHostUnreachableMessage answer a
	// session the tower could not read, or whose host it could not reach.
	sessionUnreadableMessage      = "Your tower could not read this session — try again"
	sessionHostUnreachableMessage = "Your tower could not reach its sessions — try again"
	requestUnreadableMessage      = "Your tower could not read this permission request — try again"
	notWorkingMessage             = "The agent is not working right now"
	requestGoneMessage            = "This permission request no longer exists on your tower"
	permissionsNotAllowedMsg      = "This phone is not allowed to answer permission prompts"
	unnamedDevice                 = "phone"
	permissionAnswerParamsMsg     = "permission_answer needs a session id, request_id and behavior"
	permissionBehaviorParamMsg    = "behavior must be allow or deny"
)

// permissionAnswer is `permission_answer` (#517, spec
// 2026-10-17-phone-permission-answers §5.3; entity the session id, params
// {request_id, behavior: allow|deny}): decides one permission_requests row
// that the session's waiting permission-wait hook polls. Order: the device's
// own permissions_allowed grant (never implied by typing; else
// device_not_allowed) → a board agent session (else not_found) whose
// capability row has PermissionWait (else not_supported: Codex) → the
// row is this session's (else not_found) and pending (else not_pending,
// its message naming why) → an allow the phone may give (AllowBlock plus
// the resolved path; else
// answer_on_mac, the row left pending; a deny always may) → the session runs
// (else session_not_running) → one guarded UPDATE … WHERE status = 'pending',
// so a Mac answer or a second phone that got there first leaves this one
// not_pending. Only the hook's JSON decides the prompt: nothing is typed into
// the terminal (PROJ-16 holds). Claimed begun before the handler, never held
// or retried.
func (h *Handlers) permissionAnswer(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withTimeout(ctx, "permission_answer", permissionTimeoutMessage, func(ctx context.Context) actions.Outcome {
		return h.applyPermissionAnswer(ctx, r)
	})
}

func (h *Handlers) applyPermissionAnswer(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, okID := entityID(r)
	requestID, okReq := intParam(r, "request_id")
	behavior, okBeh := stringParam(r, "behavior")
	if !okID || !okReq || !okBeh {
		return failed(reasonInvalidParams, permissionAnswerParamsMsg)
	}
	var allow bool
	switch behavior {
	case "allow":
		allow = true
	case "deny":
	default:
		return failed(reasonInvalidParams, permissionBehaviorParamMsg)
	}
	device, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("permission_answer: reading the device", err, grantsUnreadableMessage)
	}
	if !linked || !device.PermissionsAllowed {
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(permissionsNotAllowedMsg, r.Device, "permissions"))
	}
	agent, board, err := h.boardSession(ctx, sessionID)
	if err != nil {
		return writeFailed("permission_answer: reading the session", err, sessionUnreadableMessage)
	}
	if !board {
		return failed(reasonNotFound, requestGoneMessage)
	}
	if msg, refused := PhoneRefusal("permission_answer", agent); refused {
		return failed(reasonNotSupported, msg)
	}
	stored, found, err := h.storedRequest(ctx, requestID, sessionID)
	if err != nil {
		return writeFailed("permission_answer: reading the request", err, requestUnreadableMessage)
	}
	if !found {
		return failed(reasonNotFound, requestGoneMessage)
	}
	if stored.status != "pending" {
		return notPending(stored.status)
	}
	if stored.terminalOnly {
		return failed(reasonAnswerOnMac, terminalDialogMessage)
	}
	if allow {
		if block, blocked := storedAllowBlock(stored.tool, stored.summary, stored.clipped); blocked {
			return failed(reasonAnswerOnMac, allowBlockNotes[block])
		}
	}
	live, ok, err := h.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		return writeFailed("permission_answer: reaching the session host", err, sessionHostUnreachableMessage)
	}
	if !ok || live.Exited {
		return failed(reasonSessionNotRunning, notRunningMessage)
	}
	decided := "denied"
	if allow {
		decided = "allowed"
	}
	name := device.Name
	if name == "" {
		name = unnamedDevice
	}
	// One guarded write (askanswer): it keeps an answer that landed since the
	// read.
	closed, err := h.d.Answerer.ClosePermission(ctx, askanswer.PermissionDecision{
		RequestID: requestID, SessionID: sessionID, Allow: allow, DecidedBy: name,
	})
	if err != nil {
		return writeFailed("permission_answer: saving the answer", err, "Your tower could not save this answer — try again")
	}
	if !closed {
		after, _, err := h.storedRequest(ctx, requestID, sessionID)
		if err != nil {
			return writeFailed("permission_answer: reading the request", err, requestUnreadableMessage)
		}
		return notPending(after.status)
	}
	return applied(map[string]any{"status": decided})
}

// notPending is not_pending with a message the phone shows as it is.
func notPending(status string) actions.Outcome {
	msg := "This prompt is no longer waiting for an answer"
	switch status {
	case "answered_on_mac":
		msg = answeredOnMacMessage
	case "expired":
		msg = tooLateMessage
	case "allowed":
		msg = "Already allowed"
	case "denied":
		msg = "Already denied"
	}
	return failed(reasonNotPending, msg)
}

// storedPermission is what an answer needs of a stored request.
type storedPermission struct {
	status, tool, summary string
	clipped               bool
	// terminalOnly is a terminal dialog's request (#3700): no hook waits on
	// an answer to it.
	terminalOnly bool
}

// storedRequest is the row when it is sessionID's request; found is false
// otherwise.
func (h *Handlers) storedRequest(ctx context.Context, requestID, sessionID int64) (storedPermission, bool, error) {
	var p storedPermission
	err := h.d.DB.QueryRowContext(ctx, `SELECT status, tool_name, summary, summary_clipped, terminal_call_id <> '' FROM permission_requests
		WHERE id = ? AND terminal_session_id = ?`, requestID, sessionID).Scan(&p.status, &p.tool, &p.summary, &p.clipped, &p.terminalOnly)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

// sessionInterrupt is `session_interrupt` (entity the session id): one Esc
// through session-host's InputTo, under the typing grant. Order:
// typing_allowed → a board agent session (else not_found) whose row
// TakesInterrupt (else not_supported: Codex) → running → its resolved state is
// Working (Agents working included; never Running, which is no turn
// reported, and never Needs approval: an Esc must not answer a prompt; else
// not_working; nor once the session's events are lost, when nobody can tell
// a dialog is up: not_working with the prompt message) → the action at most
// InterruptMaxAge old (else expired) → no pending permission request (Claude
// Code draws a prompt before its hook reports it, so the state may still say
// Working; else not_working with the prompt message). Claimed begun before the handler, never held or retried.
func (h *Handlers) sessionInterrupt(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withTimeout(ctx, "session_interrupt", permissionTimeoutMessage, func(ctx context.Context) actions.Outcome {
		return h.applySessionInterrupt(ctx, r)
	})
}

func (h *Handlers) applySessionInterrupt(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "session_interrupt needs a session id")
	}
	device, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("session_interrupt: reading the device", err, grantsUnreadableMessage)
	}
	if !linked || !device.TypingAllowed {
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(typingNotAllowedLead, r.Device, "typing"))
	}
	agent, board, err := h.boardSession(ctx, sessionID)
	if err != nil {
		return writeFailed("session_interrupt: reading the session", err, sessionUnreadableMessage)
	}
	if !board {
		return failed(reasonNotFound, sessionGoneMessage)
	}
	if msg, refused := PhoneRefusal("session_interrupt", agent); refused {
		return failed(reasonNotSupported, msg)
	}
	live, running, err := h.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		return writeFailed("session_interrupt: reaching the session host", err, sessionHostUnreachableMessage)
	}
	if !running || live.Exited {
		return failed(reasonSessionNotRunning, notRunningMessage)
	}
	s, row, fresh := h.readState(ctx, sessionID, live)
	if fresh && sessionstate.EventsLost(row) {
		return failed(reasonNotWorking, promptMayBeOpenMessage)
	}
	if !fresh || !sessionstate.IsWorking(s) {
		return failed(reasonNotWorking, notWorkingMessage)
	}
	if h.d.Clock().Sub(r.Action.CreatedAt.Time) > InterruptMaxAge {
		return actions.Outcome{Status: wire.StatusExpired, Reason: reasonExpired, Message: actions.FallbackMessage(reasonExpired)}
	}
	pending, err := h.hasPendingRequest(ctx, sessionID)
	if err != nil {
		return writeFailed("session_interrupt: reading the pending requests", err, "Your tower could not read this session's permission prompts — try again")
	}
	if pending {
		return failed(reasonNotWorking, promptMayBeOpenMessage)
	}
	if err := h.d.Sessions.Interrupt(ctx, sessionID, live.Run); err != nil {
		// The Esc may or may not have reached the terminal: a session gone
		// meanwhile is not running, anything else is for the Mac to check.
		if _, still, lerr := h.d.Sessions.Live(ctx, sessionID); lerr == nil && !still {
			return failed(reasonSessionNotRunning, notRunningMessage)
		}
		return failed(reasonOutcomeUnknown, permissionTimeoutMessage)
	}
	return applied(nil)
}

func (h *Handlers) hasPendingRequest(ctx context.Context, sessionID int64) (bool, error) {
	var pending bool
	err := h.d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM permission_requests
		WHERE terminal_session_id = ? AND status = 'pending')`, sessionID).Scan(&pending)
	return pending, err
}
