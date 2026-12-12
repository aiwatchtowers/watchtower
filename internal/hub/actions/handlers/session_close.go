package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
)

// sessionCloseKind closes a workbench session from the phone (phone session
// close spec §3–§4): the agent stopped, the session's cleanup run as the
// Desktop runs it, and the row deleted when nothing was kept — else the row
// stays, an ordinary finished session, and the outcome names what was kept.
const sessionCloseKind = "session_close"

const (
	// closeStopWait bounds the wait for a stopped agent to exit, on the
	// hub's Clock; closeStopPoll is how often Live is read meanwhile.
	closeStopWait = 15 * time.Second
	closeStopPoll = 250 * time.Millisecond

	closeNotStoppedMessage = "The agent did not stop. Nothing was closed."
	closeBusyMessage       = "This session is already closing."
	closeGoneMessage       = "That session no longer exists."
	closeFailedFormat      = "Could not clean up: %v. Nothing was removed."
	closeLateMessage       = "Your tower did not finish closing this session in time — check it there"
	closeUnreadableMessage = "Your tower could not read this session — try again"
	closeMarkFailedMessage = "Your tower could not close this session — try again"
	closeStopFailedMessage = "Your tower could not stop this session — check it there"

	// The outcomes of an applied close (result.outcome).
	closeOutcomeClosed = "closed"
	closeOutcomeKept   = "kept"

	// The reasons of the kept items the close adds itself — codes of
	// sessioncleanup (reason_codes.json), which the phone has words for.
	closeReasonProcessRunning = "process_running"
	closeReasonProcessUnknown = "process_unknown"
	closeReasonSessionInIt    = "session_in_it"
	closeReasonCheckFailed    = "check_failed"
)

// waitClosePoll is one poll of a close's stop wait in production.
func waitClosePoll(ctx context.Context) error {
	t := time.NewTimer(closeStopPoll)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// sessionClose answers session_close; past the deadline it is held and its
// outcome follows as the late echo.
func (h *Handlers) sessionClose(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withLateOutcome(ctx, r, sessionCloseKind, closeLateMessage, func(ctx context.Context) actions.Outcome {
		return h.closeSession(ctx, r)
	})
}

// closeSession runs spec §4.3's steps: grant, row, one close per row, stop,
// mark, cleanup, decide, tell the Desktop.
func (h *Handlers) closeSession(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "session_close needs a session id")
	}
	device, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("session_close: reading the device", err, grantsUnreadableMessage)
	}
	if !linked || !device.TypingAllowed {
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(stopNotAllowedLead, r.Device, "typing"))
	}
	// One close per row, claimed before the row is read: a second close
	// while the first runs — its mark already hides the row — is the
	// conflict, not a missing session.
	if !h.startClosing(sessionID) {
		return failed(reasonConflict, closeBusyMessage)
	}
	defer h.endClosing(sessionID)
	workbenchID, onBoard, err := h.closeTarget(ctx, sessionID)
	if err != nil {
		return writeFailed("session_close: reading the session", err, closeUnreadableMessage)
	}
	if !onBoard {
		return failed(reasonNotFound, closeGoneMessage)
	}
	if refused, stopped := h.closeStop(ctx, sessionID); !stopped {
		return refused
	}
	// The stamp is this close's own: the clear and the DELETE act only on it.
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	marked, err := h.d.DB.MarkTerminalDeleteRequested(ctx, sessionID, stamp)
	if err != nil {
		return writeFailed("session_close: marking the session", err, closeMarkFailedMessage)
	}
	if !marked {
		// A Desktop delete marked it first: that delete owns the row.
		return failed(reasonNotFound, closeGoneMessage)
	}
	res, err := h.d.SessionClose(ctx, CloseRequest{WorkbenchID: workbenchID, SessionID: sessionID})
	if err != nil {
		h.clearCloseMark(sessionID, stamp)
		return failed(reasonFailed, fmt.Sprintf(closeFailedFormat, err))
	}
	kept := res.Kept
	if len(kept) == 0 {
		kept = h.closeDelete(ctx, sessionID, stamp)
		if kept == nil {
			if h.d.SessionClosed != nil {
				h.d.SessionClosed(workbenchID, sessionID)
			}
			return applied(map[string]any{"outcome": closeOutcomeClosed, "summary": res.Summary, "kept": []CloseItem{}})
		}
	}
	h.clearCloseMark(sessionID, stamp)
	return applied(map[string]any{"outcome": closeOutcomeKept, "summary": res.Summary, "kept": kept})
}

// closeTarget is the workbench of a session on the board that is not being
// deleted (boardSession's filter); ok false when there is none.
func (h *Handlers) closeTarget(ctx context.Context, sessionID int64) (workbenchID int64, ok bool, err error) {
	err = h.d.DB.QueryRowContext(ctx, `SELECT t.project_id FROM terminal_sessions t JOIN projects p ON p.id = t.project_id
		WHERE t.id = ? AND t.kind IN `+agentkind.SQLKinds()+` AND t.`+db.NotDeletingSQL, sessionID).Scan(&workbenchID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return workbenchID, true, nil
}

// startClosing claims sessionID for this close; false when another close
// of it runs in this hub.
func (h *Handlers) startClosing(sessionID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing[sessionID] {
		return false
	}
	h.closing[sessionID] = true
	return true
}

func (h *Handlers) endClosing(sessionID int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.closing, sessionID)
}

// closeStop stops the session's run and waits up to closeStopWait for it to
// exit. A launch replaced before the stop reached it is stopped once more;
// a third one is the owner's (the conflict refusal). stopped false carries
// the refusal; nothing was marked.
func (h *Handlers) closeStop(ctx context.Context, sessionID int64) (refused actions.Outcome, stopped bool) {
	_, hostless := h.d.Sessions.(Hostless)
	live, running, err := h.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
	}
	if !running || live.Exited {
		return actions.Outcome{}, true
	}
	if hostless {
		return failed(reasonSessionNotRunning, notRunningMessage), false
	}
	for attempt := 0; ; attempt++ {
		err = h.d.Sessions.StopLaunch(ctx, sessionID, live.Run)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrRunChanged) {
			return writeFailed("session_close: stopping the session", err, closeStopFailedMessage), false
		}
		live, running, err = h.d.Sessions.Live(ctx, sessionID)
		if err != nil {
			return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
		}
		if !running || live.Exited {
			return actions.Outcome{}, true
		}
		if attempt > 0 {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
	}
	return h.closeWaitExit(ctx, sessionID)
}

// closeWaitExit polls Live until the run is gone or exited, up to
// closeStopWait on the hub's Clock.
func (h *Handlers) closeWaitExit(ctx context.Context, sessionID int64) (actions.Outcome, bool) {
	deadline := h.d.Clock().Add(closeStopWait)
	for {
		live, running, err := h.d.Sessions.Live(ctx, sessionID)
		if err != nil {
			return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
		}
		if !running || live.Exited {
			return actions.Outcome{}, true
		}
		if !h.d.Clock().Before(deadline) {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
		if err := h.closePoll(ctx); err != nil {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
	}
}

// closeDelete deletes the cleaned row: nil when it went. A run that appeared
// during the cleanup, a host that cannot say, or a mark no longer this
// close's (a Mac Resume cleared or replaced it) keeps the row, named by the
// returned item.
func (h *Handlers) closeDelete(ctx context.Context, sessionID int64, stamp string) []CloseItem {
	live, running, err := h.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		log.Printf("hub handlers: %s", failureClass("session_close: re-reading the session host", err))
		return []CloseItem{{Kind: "process", Name: "agent", Reason: closeReasonProcessUnknown}}
	}
	if running && !live.Exited {
		return []CloseItem{{Kind: "process", Name: "agent", Reason: closeReasonProcessRunning}}
	}
	deleted, err := h.d.DB.DeleteMarkedTerminalSession(ctx, sessionID, stamp)
	if err != nil {
		log.Printf("hub handlers: %s", failureClass("session_close: deleting the session", err))
		return []CloseItem{{Kind: "session", Name: "session", Reason: closeReasonCheckFailed}}
	}
	if !deleted {
		return []CloseItem{{Kind: "session", Name: "session", Reason: closeReasonSessionInIt}}
	}
	return nil
}

// clearCloseMark takes this close's mark back (only its own stamp), on a
// context of its own: the row is visible again even when the close's
// context ended. A failure is logged — the mark then stays, and the
// Desktop's re-queue of marked rows finishes the close.
func (h *Handlers) clearCloseMark(sessionID int64, stamp string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.d.DB.ClearTerminalDeleteRequested(ctx, sessionID, stamp); err != nil {
		log.Printf("hub handlers: %s", failureClass("session_close: clearing the mark", err))
	}
}
