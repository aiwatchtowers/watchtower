package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"runtime/debug"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
)

// The restart marker of an early session start (#4097): a new session whose
// request is answered at its row has a row in the sidecar's early_starts until
// its start ended. One found by a hub's start belongs to a start that a stopped
// process did not finish: its session is given a reason (InterruptedStartFailer).

// earlyHub is what the attached hub gives the early starts that end from now
// on, a hub without late echoes included. A nil hook is not there.
type earlyHub struct {
	st           *state.Store           // nil = no sidecar, no markers
	fail         InterruptedStartFailer // nil = the port is not one
	starting     func(sessionID int64) bool
	nudge        func()
	bringForward func(workbenchID, sessionID int64)
	// ctx ends when the hub is detached: nothing is written through it then.
	ctx    context.Context
	cancel context.CancelFunc
	// forgetting (tests) runs in forget right before its transaction.
	forgetting func(ctx context.Context)
}

// earlyForward is a session to bring forward once its launch is confirmed.
type earlyForward struct{ workbench int64 }

// attachEarly makes h the hub the early starts end through, and settles the
// markers it finds in the background: the hub's start never waits for the
// session host.
func (s *Running) attachEarly(h *Handlers) {
	hub := &earlyHub{st: h.d.Store, starting: h.d.Starting, bringForward: h.d.BringForward}
	hub.fail, _ = h.d.Sessions.(InterruptedStartFailer)
	if hub.starting == nil {
		hub.starting = func(int64) bool { return false }
	}
	hub.nudge = func() {
		if h.d.NudgeSlices != nil {
			h.d.NudgeSlices([]string{"terminal_session"})
		}
	}
	hub.ctx, hub.cancel = context.WithCancel(context.Background()) //nolint:gosec // G118: detachEarlyLocked calls it
	s.mu.Lock()
	s.detachEarlyLocked()
	s.early = hub
	s.mu.Unlock()
	s.wg.Go(func() { s.recoverEarly(hub) })
}

// detachEarlyLocked ends what still runs through the attached hub, without
// waiting for it (s.mu held).
func (s *Running) detachEarlyLocked() {
	if s.early != nil {
		s.early.cancel()
		s.early = nil
	}
}

// earlyStarted keeps the marker of r's new session and leaves its id where a
// restart answers r from, all or nothing: r's begun ledger record, and its
// running_actions row when the deadline already passed (one stored later takes
// the id itself, withLateSession). The port answers r once this returned
// nil, so nothing here may fail after the commit; an error makes the port
// finish the start before it answers, and Finished is not called then.
func (h *Handlers) earlyStarted(r actions.Request, sessionID int64) error {
	s := h.d.Running
	// The sidecar of the hub attached now: the one that accepted r may be
	// closed by now.
	st := h.d.Store
	s.mu.Lock()
	if s.early != nil && s.early.st != nil {
		st = s.early.st
	}
	s.mu.Unlock()
	if st == nil {
		return errors.New("an early start needs the sidecar")
	}
	err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO early_starts (session_id, started_at) VALUES (?, ?)
			ON CONFLICT(session_id) DO UPDATE SET started_at = excluded.started_at`,
			sessionID, h.d.Clock().UnixMilli()); err != nil {
			return err
		}
		return keepSessionID(tx, r, sessionID)
	})
	if err != nil {
		return fmt.Errorf("keeping an early start: %w", err)
	}
	return nil
}

// earlyFinished is the end of an early start's background part: err as in
// EarlyStart.Finished. The attached hub, not the one that took the request,
// forgets the marker, publishes the session's row and brings it forward when
// forward is set and the launch was confirmed.
func (s *Running) earlyFinished(sessionID int64, forward *earlyForward, err error) {
	switch {
	case errors.Is(err, ErrStartNotSettled):
		s.earlyUnsettled(sessionID)
	case err != nil:
		s.earlyEnded(sessionID, nil)
	default:
		s.earlyEnded(sessionID, forward)
	}
}

// earlyEnded settles a start whose outcome is known. With no hub attached it is
// owed, in memory, to the next one: only the process's end drops it, and leaves
// the marker.
func (s *Running) earlyEnded(sessionID int64, forward *earlyForward) {
	for {
		s.mu.Lock()
		hub := s.early
		if hub == nil {
			s.oweLocked(sessionID, forward)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(hub.ctx, actions.LateEchoWriteTimeout)
		ended := s.endThrough(ctx, hub, sessionID, forward)
		cancel()
		if ended {
			return
		}
	}
}

// endThrough settles an ended start through hub; false = hub was detached
// before the marker was deleted, and nothing was told: through the next one. A
// marker that could not be deleted is owed, so that no pass takes the start for
// an interrupted one. The hooks run without the lock, so a hub detached
// meanwhile may still hear them: both only signal and are safe on a stopping
// hub.
func (s *Running) endThrough(ctx context.Context, hub *earlyHub, sessionID int64, forward *earlyForward) bool {
	_, err := hub.forget(ctx, sessionID)
	s.mu.Lock()
	switch {
	case err != nil && s.early != hub:
		s.mu.Unlock()
		return false
	case err != nil:
		s.oweLocked(sessionID, nil)
	case s.owed[sessionID] == nil:
		// One that holds a forward was put back by a goroutine that took it
		// before this one: the next hub's to bring forward.
		delete(s.owed, sessionID)
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("hub handlers: the marker of session %d's ended start was not deleted (%s)", sessionID, errClass(err))
	}
	hub.nudge()
	if forward != nil && hub.bringForward != nil {
		hub.bringForward(forward.workbench, sessionID)
	}
	return true
}

// oweLocked owes an ended start to the next hub (s.mu held). A forward already
// owed stays: no other goroutine holds it.
func (s *Running) oweLocked(sessionID int64, forward *earlyForward) {
	if s.owed[sessionID] == nil {
		s.owed[sessionID] = forward
	}
}

// earlyUnsettled is the end of a start that left neither a run nor a reason on
// its row (ErrStartNotSettled): the attached hub settles its marker as an
// interrupted start's. What it cannot settle, and a start that ends with no hub
// attached, waits for the next StartRunning.
func (s *Running) earlyUnsettled(sessionID int64) {
	for {
		s.mu.Lock()
		hub := s.early
		s.mu.Unlock()
		if hub == nil {
			return
		}
		ctx, cancel := context.WithTimeout(hub.ctx, actions.LateEchoWriteTimeout)
		removed, err := s.settleMarker(ctx, hub, sessionID)
		cancel()
		if removed {
			s.nudgeSettled(sessionID)
			return
		}
		if hub.ctx.Err() != nil {
			continue // detached meanwhile: through the next one
		}
		if err != nil {
			log.Printf("hub handlers: the unfinished start of session %d was not settled (%s)", sessionID, errClass(err))
		}
		hub.nudge()
		return
	}
}

// nudgeSettled publishes a session whose marker is gone, so no pass will: with
// no hub attached any more, the next one is owed the nudge.
func (s *Running) nudgeSettled(sessionID int64) {
	s.mu.Lock()
	hub := s.early
	if hub == nil {
		s.oweLocked(sessionID, nil)
	}
	s.mu.Unlock()
	if hub != nil {
		hub.nudge()
	}
}

// recoverEarly is a hub's marker pass: first the starts that ended while no hub
// was attached, then the markers no start of this process stands behind. One
// bound covers it all; what is left past it, or when the hub is detached, waits
// for the next start.
func (s *Running) recoverEarly(hub *earlyHub) {
	ctx, cancel := context.WithTimeout(hub.ctx, actions.LateEchoWriteTimeout)
	defer cancel()
	s.payOwed(ctx, hub)
	if hub.st == nil || hub.fail == nil {
		return
	}
	ids, err := earlyMarkers(ctx, hub.st)
	failures, removed := 0, int64(0) // removed: a session whose marker went
	if err != nil {
		failures++
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		gone, ferr := s.settleMarker(ctx, hub, id)
		if gone {
			removed = id
		}
		if ferr != nil {
			failures++
			err = ferr
		}
	}
	if hub.ctx.Err() == nil && failures > 0 {
		log.Printf("hub handlers: interrupted session starts were not all settled, the next start tries again (%d failed, %s)",
			failures, errClass(err))
	}
	if removed != 0 {
		s.nudgeSettled(removed) // one nudge publishes every removed marker's row
	}
}

// payOwed settles the ended starts owed to a hub. An entry stays owed until its
// marker is gone, but its session is brought forward by the first who takes it.
func (s *Running) payOwed(ctx context.Context, hub *earlyHub) {
	s.mu.Lock()
	ids := make([]int64, 0, len(s.owed))
	for id := range s.owed {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.mu.Lock()
		forward, ok := s.owed[id]
		if s.early != hub || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		if ok {
			s.owed[id] = nil
		}
		s.mu.Unlock()
		if ok && !s.endThrough(ctx, hub, id, forward) {
			s.earlyEnded(id, forward)
		}
	}
}

// settleMarker lets the port fail the start behind sessionID's marker and then
// deletes the marker; an error keeps it. A start this process still runs, one
// that ended here and only owes its marker, and a session without a marker (a
// reopened one, or settled meanwhile) are left alone. No transaction is open
// during the port's call.
func (s *Running) settleMarker(ctx context.Context, hub *earlyHub, sessionID int64) (removed bool, err error) {
	if hub.st == nil || hub.fail == nil || hub.starting(sessionID) {
		return false, nil
	}
	s.mu.Lock()
	_, ended := s.owed[sessionID]
	s.mu.Unlock()
	if ended {
		return false, nil
	}
	if there, err := markerThere(ctx, hub.st, sessionID); err != nil || !there {
		return false, err
	}
	if err := hub.failStart(ctx, sessionID); err != nil {
		return false, err
	}
	return hub.forget(ctx, sessionID)
}

// failStart is the port's FailInterruptedStart; a panic is an error.
func (e *earlyHub) failStart(ctx context.Context, sessionID int64) (err error) {
	defer func() {
		if v := recover(); v != nil {
			// The value may carry the session's text: its type only.
			log.Printf("hub handlers: failing the interrupted start of session %d panicked: %T\n%s", sessionID, v, debug.Stack())
			err = errors.New("failing an interrupted start panicked")
		}
	}()
	return e.fail.FailInterruptedStart(ctx, sessionID)
}

// forget deletes sessionID's marker; none there is not an error. Nothing is
// written once ctx ended.
func (e *earlyHub) forget(ctx context.Context, sessionID int64) (removed bool, err error) {
	if err := ctx.Err(); err != nil || e.st == nil {
		return false, err
	}
	if e.forgetting != nil {
		e.forgetting(ctx)
	}
	err = e.st.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM early_starts WHERE session_id = ?`, sessionID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		removed = n > 0
		return err
	})
	if err != nil {
		return false, fmt.Errorf("deleting an early start's marker: %w", err)
	}
	return removed, nil
}

func earlyMarkers(ctx context.Context, st *state.Store) ([]int64, error) {
	var ids []int64
	err := st.ReadTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT session_id FROM early_starts ORDER BY session_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("reading the early starts' markers: %w", err)
	}
	return ids, nil
}

func markerThere(ctx context.Context, st *state.Store, sessionID int64) (there bool, err error) {
	err = st.ReadTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM early_starts WHERE session_id = ?)`, sessionID).Scan(&there)
	})
	if err != nil {
		return false, fmt.Errorf("reading an early start's marker: %w", err)
	}
	return there, nil
}
