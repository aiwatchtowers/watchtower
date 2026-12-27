package sessionhost

import (
	"context"
	"time"
)

// HoldEvery is how often the host looks whether the Return of a line held
// for an open tool call may follow.
const HoldEvery = time.Second

// ToolGate is the database side of the tool calls open in a run
// (terminal_sessions.agent_open_tools): the look that lets a held Return go
// and the write that ends the calls of a process that exited. database is
// the launch's own (WatchSpec.Database); an error carries no path (FILES-01).
type ToolGate interface {
	// Look reads the session again: canSubmit when the Return may go now,
	// toolOpen when an open tool call is all that keeps it back. idleOnly
	// asks for an idle session too, as a phone line's own check did.
	Look(ctx context.Context, database string, row int64, runStarted, now time.Time, idleOnly bool) (canSubmit, toolOpen bool, err error)
	// Ended closes every tool call of row opened before at.
	Ended(database string, row int64, at time.Time) error
}

// holdReturn keeps the Return of req's line, pasted while a tool call was
// open, until no call is: it goes when the gates still pass, and is dropped
// when they do not or when anything reached the prompt meanwhile. The
// prompt's pendingReturn stays set all along, so every other line is held or
// only pasted beside. A look that failed changes nothing. It ends with the
// run.
func (s *Server) holdReturn(sess *session, req DeliverReq) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-sess.native.runDone:
			cancel()
		case <-ctx.Done():
		}
	}()
	end, failed := "", false
	for end == "" {
		select {
		case <-ctx.Done():
			s.holdOver("")
			return
		case <-time.After(s.opts.holdEvery):
		}
		canSubmit, toolOpen, err := s.opts.ToolGate.Look(ctx, sess.database, req.Row, sess.startedAt, s.opts.Now(), req.HoldIfPromptText)
		if ctx.Err() != nil {
			continue
		}
		if err != nil && !failed {
			s.opts.Logf("session-host: deliver: session %d: held Return not checked: %v", req.Row, err)
		}
		failed = err != nil
		end = s.releaseHeld(sess, req, canSubmit, toolOpen || failed)
	}
	s.holdOver(end)
}

func (s *Server) holdOver(why string) {
	if s.opts.holdEnded != nil {
		s.opts.holdEnded(why)
	}
}

// releaseHeld is one step of holdReturn after its look: "" keeps the Return
// held, EventSubmitted wrote it, EventLeftTyped dropped it. The owner's own
// Return drops it too: it may have answered the prompt the call waits at, so
// the line still counts as typed.
func (s *Server) releaseHeld(sess *session, req DeliverReq, canSubmit, wait bool) string {
	sess.wmu.Lock()
	defer sess.wmu.Unlock()
	sess.mu.Lock()
	p := &sess.prompt
	touched := p.ownerReturnInPause || p.draft.holdsText() || p.leftTyped || p.dialog
	switch {
	case !touched && wait:
		sess.mu.Unlock()
		return ""
	case touched || !canSubmit || sess.exited || sess.reaped:
		p.endPause()
		p.leaveTyped()
		sess.mu.Unlock()
		return EventLeftTyped
	}
	p.endPause()
	p.appSubmitted()
	sess.mu.Unlock()
	if err := s.writeSubmit(sess); err != nil {
		return EventLeftTyped // only a closed PTY refuses: the run is over
	}
	sess.sendEvent(DeliveryEventMsg{Kind: EventSubmitted, ID: req.ID})
	return EventSubmitted
}

// holds reports whether the host can hold a Return for sess: it knows the
// database its tool calls are in.
func (s *Server) holds(sess *session) bool {
	return s.opts.ToolGate != nil && sess.database != "" && sess.native.runDone != nil
}

// toolsEnded closes the open tool calls of a run whose process exited at at.
func (s *Server) toolsEnded(sess *session, at time.Time) {
	if !s.holds(sess) {
		return
	}
	if err := s.opts.ToolGate.Ended(sess.database, sess.key.row, at); err != nil {
		s.opts.Logf("session-host: session %d: its open tool calls were not closed: %v", sess.key.row, err)
	}
}
