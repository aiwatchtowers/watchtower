package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime/debug"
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
	// closeStopVerify is the end of closeStopWait kept from StopLaunch: a
	// stop that ran out of its share (the production one waits for the exit
	// and then forgets the run) is followed by one Live in it, so an agent
	// that did exit is not reported as not stopping.
	closeStopVerify = time.Second
	// closeForgetTimeout bounds the best-effort Forget of a run whose stop
	// ran out of its share before forgetting it; it is outside closeStopWait.
	closeForgetTimeout = 2 * time.Second
	// closeHostCallTimeout bounds each session-host call outside the stop
	// (the first Live, the live re-check before the DELETE): the host
	// client honours only a context deadline, and a stalled host must not
	// leave the row hidden.
	closeHostCallTimeout = 10 * time.Second
	// closeClearTimeout bounds each try of taking the mark back.
	closeClearTimeout = 10 * time.Second

	closeNotStoppedMessage = "The agent did not stop. Nothing was closed."
	closeBusyMessage       = "This session is already closing."
	closeGoneMessage       = "That session no longer exists."
	closeFailedFormat      = "Could not clean up: %s. Nothing was removed."
	closeLockedMessage     = "Another cleanup of this repository is still running. Nothing was removed."
	closeInternalMessage   = "Your tower hit an internal error closing this session — check it there"
	closeHiddenMessage     = "Your tower could not finish closing this session. It may stay hidden until the Mac app next starts."
	// The phone-safe descriptions of a failed cleanup (closeFailedFormat):
	// never the error's text, which can carry paths or SQLite's words.
	closeFailedSlow        = "it took too long"
	closeFailedOther       = "your tower hit an error"
	closeLateMessage       = "Your tower did not finish closing this session in time — check it there"
	closeUnreadableMessage = "Your tower could not read this session — try again"
	closeMarkFailedMessage = "Your tower could not close this session — try again"
	closeStopFailedMessage = "Your tower could not stop this session — check it there"
	// The close was confirmed for a finished session (no stop: true) and
	// its agent started since: the owner was never told it would be
	// stopped, so nothing is (codex P1-2). The next tap asks again, with
	// the live confirmation.
	closeStartedMessage = "The agent started working again. Nothing was closed."

	// The outcomes of an applied close (result.outcome).
	closeOutcomeClosed = "closed"
	closeOutcomeKept   = "kept"

	// The reasons of the kept items the close adds itself — codes of
	// sessioncleanup (reason_codes.json), which the phone has words for —
	// and two of the close's own (reopened, delete_failed), which only the
	// hub gives and the phone's CleanupReasonText names too.
	closeReasonProcessRunning = "process_running"
	closeReasonProcessUnknown = "process_unknown"
	closeReasonSessionInIt    = "session_in_it"
	closeReasonReopened       = "reopened"
	closeReasonDeleteFailed   = "delete_failed"
	// closeItemSession names the kept row itself.
	closeItemSession = "this session"
)

// ErrCloseRepositoryBusy is the cleanup's answer when another cleanup of
// the same repository held its lock past the wait (Deps.SessionClose wraps
// it): the phone gets closeLockedMessage.
var ErrCloseRepositoryBusy = errors.New("another cleanup of this repository is still running")

// ErrStopNoExit is StopLaunch's answer when the host took the stop but the
// run had not exited within the port's own wait (sessionstart aliases it):
// the agent did not stop.
var ErrStopNoExit = errors.New("the session did not exit after the stop request")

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
	stop := string(r.Action.Params["stop"]) == "true"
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
	if refused, stopped := h.closeStop(ctx, sessionID, stop); !stopped {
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
	return h.closeMarked(ctx, workbenchID, sessionID, stamp)
}

// closeMarked is the close past its mark: cleanup, decide, tell the
// Desktop. A panic here never leaves the row hidden behind the mark: it is
// recovered here (not re-panicked, so await's generic words never claim
// less than happened), the mark taken back (only this close's stamp, so a
// row already deleted stays deleted), and the answer says whether the row
// is visible again.
func (h *Handlers) closeMarked(ctx context.Context, workbenchID, sessionID int64, stamp string) (o actions.Outcome) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// The value's type and the stack, never the value (FILES-01).
		log.Printf("hub handlers: session_close panicked after the mark (%T)\n%s", p, debug.Stack())
		if !h.clearCloseMark(sessionID, stamp) {
			o = failed(reasonFailed, closeHiddenMessage)
			return
		}
		o = failed(reasonFailed, closeInternalMessage)
	}()
	res, err := h.d.SessionClose(ctx, CloseRequest{WorkbenchID: workbenchID, SessionID: sessionID})
	if err != nil {
		log.Printf("hub handlers: %s", failureClass("session_close: cleaning up", err))
		// The Desktop's launch recovery may have run the same cleanup
		// first and deleted the row (whoever deletes first wins): then the
		// session is closed, whatever this run hit (codex P1-1).
		if _, gone, _ := h.closeRowMark(sessionID); gone {
			return h.closedElsewhere(workbenchID, sessionID)
		}
		if !h.clearCloseMark(sessionID, stamp) {
			return failed(reasonFailed, closeHiddenMessage)
		}
		return failed(reasonFailed, closeFailedText(err))
	}
	kept := res.Kept
	if len(kept) == 0 {
		kept = h.closeDelete(ctx, sessionID, stamp)
		if kept == nil {
			h.notifyClosed(workbenchID, sessionID)
			return applied(map[string]any{"outcome": closeOutcomeClosed, "summary": res.Summary, "kept": []CloseItem{}})
		}
	}
	if !h.clearCloseMark(sessionID, stamp) {
		return failed(reasonFailed, closeHiddenMessage)
	}
	return applied(map[string]any{"outcome": closeOutcomeKept, "summary": res.Summary, "kept": kept})
}

// closedElsewhere answers a close whose row another writer deleted (the
// Desktop's recovery of marked rows): closed, with nothing this close can
// count as removed.
func (h *Handlers) closedElsewhere(workbenchID, sessionID int64) actions.Outcome {
	h.notifyClosed(workbenchID, sessionID)
	return applied(map[string]any{"outcome": closeOutcomeClosed, "summary": "", "kept": []CloseItem{}})
}

// notifyClosed tells the Desktop the row is gone (its drop is idempotent).
func (h *Handlers) notifyClosed(workbenchID, sessionID int64) {
	if h.d.SessionClosed != nil {
		h.d.SessionClosed(workbenchID, sessionID)
	}
}

// closeRowMark re-reads the row's mark on a context of its own (the
// close's may have ended): gone when the row is, mark "" when it is
// unmarked; ok false when the read failed (neither is known).
func (h *Handlers) closeRowMark(sessionID int64) (mark string, gone, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), closeClearTimeout)
	defer cancel()
	mark, err := h.d.DB.TerminalDeleteRequestedAt(ctx, sessionID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return "", true, true
	}
	if err != nil {
		log.Printf("hub handlers: %s", failureClass("session_close: re-reading the mark", err))
		return "", false, false
	}
	return mark, false, true
}

// closeFailedText is the phone's words for a failed cleanup: the lock wait
// its own sentence, else the spec's form with a safe description.
func closeFailedText(err error) string {
	switch {
	case errors.Is(err, ErrCloseRepositoryBusy):
		return closeLockedMessage
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf(closeFailedFormat, closeFailedSlow)
	}
	return fmt.Sprintf(closeFailedFormat, closeFailedOther)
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

// closeStop stops the session's run and waits for it to exit. The first
// Live is bounded on its own (closeHostCallTimeout); everything from the
// stop on — StopLaunch with its own exit wait, a re-read after a replaced
// launch, the exit polls — shares closeStopWait on the hub's Clock (spec:
// "within 15 s of the stop"). A stalled host ends at that bound, nothing
// marked. A StopLaunch that ran out of its share (closeStopShare; a socket
// deadline counts) is followed by one Live in the rest: an exited run is
// forgotten on the host and goes on, anything else is the agent not
// stopping. A launch replaced before the stop reached it
// is stopped once more; a third one is the owner's (the conflict refusal).
// stopped false carries the refusal; nothing was marked.
//
// stop is the phone's stop: true — its confirmation said the agent would be
// stopped. Without it a live run is refused (closeStartedMessage), nothing
// stopped: the session was finished when the owner confirmed.
func (h *Handlers) closeStop(ctx context.Context, sessionID int64, stop bool) (refused actions.Outcome, stopped bool) {
	_, hostless := h.d.Sessions.(Hostless)
	live, running, err := h.closeHostLive(ctx, sessionID)
	if err != nil {
		return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
	}
	if !running || live.Exited {
		return actions.Outcome{}, true
	}
	if hostless {
		return failed(reasonSessionNotRunning, notRunningMessage), false
	}
	if !stop {
		return failed(reasonConflict, closeStartedMessage), false
	}
	// The stop's whole budget, the port's own exit wait inside StopLaunch
	// included, is closeStopWait from here (codex P2-8): the production
	// StopLaunch waits for the exit itself, past closeHostCallTimeout.
	deadline := h.d.Clock().Add(closeStopWait)
	for attempt := 0; ; attempt++ {
		share, ok := closeStopShare(deadline.Sub(h.d.Clock()))
		if !ok {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
		sctx, cancel := context.WithTimeout(ctx, share)
		err = h.d.Sessions.StopLaunch(sctx, sessionID, live.Run)
		stopEnded := sctx.Err() != nil
		cancel()
		if err == nil {
			break
		}
		if errors.Is(err, ErrStopNoExit) {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
		// Out of time: the share's own timer, or the host client's socket
		// deadline, which can fire first (codex residual P2).
		if ctx.Err() == nil && (stopEnded && errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)) {
			return h.closeStopOverrun(ctx, sessionID, live.Run, deadline)
		}
		if !errors.Is(err, ErrRunChanged) {
			return writeFailed("session_close: stopping the session", err, closeStopFailedMessage), false
		}
		// The new run's re-read gets what is left of the budget, not a
		// fresh host-call bound (codex re-review 2).
		live, running, err = h.closeLive(ctx, sessionID, deadline)
		if err != nil {
			if ctx.Err() == nil && hostTimedOut(err) {
				return failed(reasonConflict, closeNotStoppedMessage), false
			}
			return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
		}
		if !running || live.Exited {
			return actions.Outcome{}, true
		}
		if attempt > 0 {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
	}
	return h.closeWaitExit(ctx, sessionID, deadline)
}

// closeStopShare is StopLaunch's part of what is left of the stop's budget:
// all but closeStopVerify, kept for the read after a stop that runs out —
// or half of it when less than twice that is left, so a launch replaced
// near the end still gets its stop (codex residual P3). Nothing left is ok
// false: the agent did not stop in time.
func closeStopShare(left time.Duration) (time.Duration, bool) {
	if left <= 0 {
		return 0, false
	}
	return left - min(closeStopVerify, left/2), true
}

// hostTimedOut reports a session-host call that ran out of time: its
// context's deadline or the client's socket deadline.
func hostTimedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)
}

// closeStopOverrun follows a StopLaunch that ran out of its share of the
// stop's budget: one Live in what is left of it. An exited or gone run is
// stopped — and forgotten on the host, which the stop did not get to; a run
// still there, or no answer in time, is the agent not stopping (never
// "could not reach").
func (h *Handlers) closeStopOverrun(ctx context.Context, sessionID int64, launch uint64, deadline time.Time) (actions.Outcome, bool) {
	live, running, err := h.closeLive(ctx, sessionID, deadline)
	if err == nil && (!running || live.Exited) {
		h.closeForget(ctx, sessionID, launch)
		return actions.Outcome{}, true
	}
	if err != nil && (ctx.Err() != nil || !hostTimedOut(err)) {
		return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
	}
	return failed(reasonConflict, closeNotStoppedMessage), false
}

// closeForget drops the stopped launch's exited record from the session
// host, best-effort under its own closeForgetTimeout (codex residual P2):
// the production StopLaunch forgets it after the exit, and one that ran out
// of time first left it there, where it keeps the host from going idle and
// handing over. A failure is logged; the close goes on either way (the
// Desktop's pane forgets an exited run it shows too).
func (h *Handlers) closeForget(ctx context.Context, sessionID int64, launch uint64) {
	f, ok := h.d.Sessions.(LaunchForgetter)
	if !ok {
		return
	}
	fctx, cancel := context.WithTimeout(ctx, closeForgetTimeout)
	defer cancel()
	if err := f.ForgetLaunch(fctx, sessionID, launch); err != nil {
		log.Printf("hub handlers: session %d: %s", sessionID, failureClass("session_close: forgetting the stopped run", err))
	}
}

// closeRemoveFolder removes the deleted session's own folder
// (SessionFolderRemover). A failure is logged: the daemon's sweep takes the
// folder later, and the close is done either way.
func (h *Handlers) closeRemoveFolder(ctx context.Context, sessionID int64) {
	r, ok := h.d.Sessions.(SessionFolderRemover)
	if !ok {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, closeHostCallTimeout)
	defer cancel()
	if err := r.RemoveSessionFolder(rctx, sessionID); err != nil {
		log.Printf("hub handlers: session %d: %s", sessionID, failureClass("session_close: removing the session folder", err))
	}
}

// closeHostLive is Live bounded by closeHostCallTimeout.
func (h *Handlers) closeHostLive(ctx context.Context, sessionID int64) (LiveRun, bool, error) {
	lctx, cancel := context.WithTimeout(ctx, closeHostCallTimeout)
	defer cancel()
	return h.d.Sessions.Live(lctx, sessionID) //nolint:wrapcheck // the caller names the step
}

// closeLive is Live with what is left until deadline as its deadline.
func (h *Handlers) closeLive(ctx context.Context, sessionID int64, deadline time.Time) (LiveRun, bool, error) {
	lctx, cancel := context.WithTimeout(ctx, deadline.Sub(h.d.Clock()))
	defer cancel()
	return h.d.Sessions.Live(lctx, sessionID) //nolint:wrapcheck // the caller names the step
}

// closeWaitExit polls Live until the run is gone or exited, until deadline
// on the hub's Clock.
func (h *Handlers) closeWaitExit(ctx context.Context, sessionID int64, deadline time.Time) (actions.Outcome, bool) {
	for {
		if !h.d.Clock().Before(deadline) {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
		live, running, err := h.closeLive(ctx, sessionID, deadline)
		if err != nil {
			return writeFailed("session_close: reaching the session host", err, sessionHostUnreachableMessage), false
		}
		if !running || live.Exited {
			return actions.Outcome{}, true
		}
		if err := h.closePoll(ctx); err != nil {
			return failed(reasonConflict, closeNotStoppedMessage), false
		}
	}
}

// closeDelete deletes the cleaned row: nil when it went — by this DELETE or
// by the Desktop's recovery of marked rows, which may run the same cleanup
// and delete first. A run that appeared during the cleanup, a host that
// cannot say, a mark no longer this close's (a Mac Resume took it back:
// reopened; another writer's: session_in_it) or a failed DELETE keeps the
// row, named by the returned item.
func (h *Handlers) closeDelete(ctx context.Context, sessionID int64, stamp string) []CloseItem {
	live, running, err := h.closeHostLive(ctx, sessionID)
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
		return []CloseItem{{Kind: "session", Name: closeItemSession, Reason: closeReasonDeleteFailed}}
	}
	if deleted {
		h.closeRemoveFolder(ctx, sessionID)
		return nil
	}
	switch mark, gone, ok := h.closeRowMark(sessionID); {
	case gone:
		return nil
	case ok && mark == "":
		return []CloseItem{{Kind: "session", Name: closeItemSession, Reason: closeReasonReopened}}
	}
	return []CloseItem{{Kind: "session", Name: closeItemSession, Reason: closeReasonSessionInIt}}
}

// clearCloseMark takes this close's mark back (only its own stamp), each
// try on a context of its own, so the row is visible again even when the
// close's context ended; a failed try is retried once. false when both
// failed: the mark stays and the row stays hidden until the Desktop's
// launch recovery of marked rows takes it over.
func (h *Handlers) clearCloseMark(sessionID int64, stamp string) bool {
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), closeClearTimeout)
		err := h.d.DB.ClearTerminalDeleteRequested(ctx, sessionID, stamp)
		cancel()
		if err == nil {
			return true
		}
		log.Printf("hub handlers: %s", failureClass("session_close: clearing the mark", err))
	}
	return false
}
