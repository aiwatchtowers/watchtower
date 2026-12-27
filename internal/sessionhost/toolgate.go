package sessionhost

import (
	"context"
	"time"
)

// HoldEvery is how often the host looks whether the Return of a line held
// for an open tool call may follow.
const HoldEvery = time.Second

// LastLook bounds the look right before a Return is written, held or a line's
// first: the session's input waits meanwhile, the owner's keys included.
const LastLook = 250 * time.Millisecond

// ToolGate is the database side of the tool calls open in a run
// (terminal_sessions.agent_open_tools): the hold that lets a held Return go
// and the write that ends the calls of a process that exited. database is
// the launch's own (WatchSpec.Database); an error carries no path (FILES-01).
type ToolGate interface {
	// Open starts one hold of a Return; nil without an error when database
	// is older than the column, so nothing can be held on it.
	Open(database string, row int64) (ToolHold, error)
	// Ended closes every tool call of row opened before at.
	Ended(database string, row int64, at time.Time) error
}

// ToolHold is one held Return's view of its session, over one open handle.
type ToolHold interface {
	// CatchUp records the tool calls a hook could not (db.KeepToolChange).
	// Until it does, Look keeps answering toolOpen.
	CatchUp() error
	// Look reads the session again and writes nothing: canSubmit when the
	// Return may go now, toolOpen when an open tool call is all that keeps
	// it back. idleOnly asks for an idle session too, as a phone line's own
	// check did.
	Look(ctx context.Context, runStarted, now time.Time, idleOnly bool) (canSubmit, toolOpen bool, err error)
	Close()
}

// holdReturn keeps the Return of req's line, pasted while a tool call was
// open, until no call is: it goes when the gates still pass, and is dropped
// when they do not or when anything reached the prompt meanwhile. The
// prompt's pendingReturn stays set all along, so every other line is held or
// only pasted beside. A database that does not open and a look that failed
// change nothing. It ends with the run.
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
	s.holdOver(s.watchHeld(ctx, sess, req))
}

type openedHold struct {
	hold ToolHold
	err  error
}

// lookBeforeReturn is reply as the last look right before a line's first
// Return corrects it: a call may have opened since the client read for its
// re-check. It waits at most LastLook in all, the database's opening included;
// no answer reads as an open call, so the Return is held. An agent whose hooks
// report no tool calls is not looked at. The caller holds wmu.
func (s *Server) lookBeforeReturn(sess *session, req DeliverReq, reply DeliverCheckReplyMsg) DeliverCheckReplyMsg {
	if !sess.profile.ReportsTools || !s.holds(sess) {
		return reply
	}
	opened := make(chan openedHold, 1)
	go func() {
		hold, err := s.opts.ToolGate.Open(sess.database, req.Row)
		opened <- openedHold{hold, err}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.opts.lastLook)
	defer cancel()
	unread := func(err error) DeliverCheckReplyMsg {
		s.opts.Logf("session-host: deliver: session %d: the look before the Return: %v", req.Row, err)
		reply.CanSubmit, reply.ToolOpen = false, true
		return reply
	}
	var o openedHold
	select {
	case o = <-opened:
	case <-ctx.Done():
		go closeOpened(opened)
		return unread(ctx.Err())
	}
	if o.err != nil {
		return unread(o.err)
	}
	if o.hold == nil {
		return reply // a file older than the column: nothing to read
	}
	defer o.hold.Close()
	canSubmit, toolOpen, err := o.hold.Look(ctx, sess.startedAt, s.opts.Now(), req.HoldIfPromptText)
	if err != nil {
		return unread(err)
	}
	reply.CanSubmit, reply.ToolOpen = canSubmit, toolOpen
	return reply
}

// closeOpened gives back a handle nobody looks through.
func closeOpened(opened <-chan openedHold) {
	if o := <-opened; o.hold != nil {
		o.hold.Close()
	}
}

// watchHeld is holdReturn's loop; its handle is closed whichever way it ends:
// EventSubmitted, EventLeftTyped, or "" with the run.
func (s *Server) watchHeld(ctx context.Context, sess *session, req DeliverReq) string {
	var hold ToolHold
	defer func() {
		if hold != nil {
			hold.Close()
		}
	}()
	failed := false
	fail := func(what string, err error) {
		if !failed {
			s.opts.Logf("session-host: deliver: session %d: held Return: %s: %v", req.Row, what, err)
		}
		failed = true
	}
	for {
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(s.opts.holdEvery):
		}
		if hold == nil {
			var err error
			if hold, err = s.opts.ToolGate.Open(sess.database, req.Row); err != nil {
				hold = nil
				fail("no database", err)
			} else if hold == nil {
				return s.releaseHeld(ctx, sess, req, nil, false, false)
			}
		}
		canSubmit, wait := false, true
		if hold != nil {
			caughtUp := hold.CatchUp()
			var err error
			if canSubmit, wait, err = hold.Look(ctx, sess.startedAt, s.opts.Now(), req.HoldIfPromptText); ctx.Err() != nil {
				continue
			}
			switch {
			case err != nil:
				canSubmit, wait = false, true
				fail("not checked", err)
			case caughtUp != nil:
				fail("tool calls not recorded", caughtUp)
			default:
				failed = false
			}
		}
		if end := s.releaseHeld(ctx, sess, req, hold, canSubmit, wait); end != "" {
			return end
		}
	}
}

func (s *Server) holdOver(why string) {
	if s.opts.holdEnded != nil {
		s.opts.holdEnded(why)
	}
}

// releaseHeld is one step of watchHeld after its look: "" keeps the Return
// held, EventSubmitted wrote it, EventLeftTyped gave it up and told the pane,
// whose owner presses it now. The owner's own Return gives it up too: it may
// have answered the prompt the call waits at, so the line still counts as
// typed.
//
// The look may be old by the time the session's writes are ours, so hold
// looks once more right before the write, for at most LastLook; no answer
// keeps the Return held. What is left: a call that opens after that read (the
// agent has not taken the Return yet), or whose hook has not written it yet.
func (s *Server) releaseHeld(ctx context.Context, sess *session, req DeliverReq, hold ToolHold, canSubmit, wait bool) string {
	sess.wmu.Lock()
	defer sess.wmu.Unlock()
	if end := sess.heldVerdict(req.ID, canSubmit, wait); end != EventSubmitted {
		return end
	}
	lctx, cancel := context.WithTimeout(ctx, s.opts.lastLook)
	canSubmit, wait, err := hold.Look(lctx, sess.startedAt, s.opts.Now(), req.HoldIfPromptText)
	cancel()
	if end := sess.heldVerdict(req.ID, canSubmit, wait || err != nil); end != EventSubmitted {
		return end
	}
	sess.mu.Lock()
	sess.prompt.endPause()
	sess.prompt.appSubmitted()
	sess.mu.Unlock()
	if err := s.writeSubmit(sess); err != nil {
		return EventLeftTyped // only a closed PTY refuses: the run is over
	}
	sess.sendEvent(DeliveryEventMsg{Kind: EventSubmitted, ID: req.ID})
	return EventSubmitted
}

// heldVerdict is what a look means for the held Return of line id:
// EventSubmitted when it may go, "" to keep it held, EventLeftTyped when it
// is given up, which is done and told here. The caller holds wmu.
func (s *session) heldVerdict(id string, canSubmit, wait bool) string {
	s.mu.Lock()
	p := &s.prompt
	touched := p.ownerReturnInPause || p.draft.holdsText() || p.leftTyped || p.dialog
	over := s.exited || s.reaped
	switch {
	case !touched && wait:
		s.mu.Unlock()
		return ""
	case !touched && canSubmit && !over:
		s.mu.Unlock()
		return EventSubmitted
	}
	besideText := p.draft.holdsText()
	p.endPause()
	p.leaveTyped()
	s.mu.Unlock()
	if !over {
		s.leftTyped(id, besideText, false)
	}
	return EventLeftTyped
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
