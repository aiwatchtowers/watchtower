package askanswer

import (
	"context"
	"testing"
	"time"

	"watchtower/internal/db"
)

func (e *env) openTool(sid int64) {
	e.t.Helper()
	if err := e.db.ApplyToolChange(sid, db.ToolChange{Op: db.ToolOpen, Conversation: "c", Step: "1"}, time.Now()); err != nil {
		e.t.Fatal(err)
	}
}

// PROJ-12: a tool call opened at the prompt asks the host to hold the Return
// of the answer's line instead of refusing it.
func TestProj12_AnswerCheckSaysToolOpen(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.port.start(s.session)
	e.hooksReport(s.session, "working")
	e.openTool(s.session)
	e.answer(e.a, s)
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	if len(e.port.checks) != 1 || e.port.checks[0] != (CheckAnswer{Fresh: true, ToolOpen: true}) {
		t.Fatalf("checks = %+v, want one fresh with ToolOpen", e.port.checks)
	}
}

// Nothing is kept for later by SubmitLineNow: an open call (a subagent's, the
// session itself stopped) holds the line before the paste.
func TestAnswerer_SubmitLineNowHeldByAnOpenTool(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.exec(`UPDATE owner_asks SET status = 'answered', answer = '{}' WHERE id = ?`, s.ask)
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	stop := e.stopOf(s.session)
	e.openTool(s.session)
	if got := e.a.SubmitLineNow(context.Background(), s.session, stop, "ping", nil); got != DeliveryHeld {
		t.Fatalf("over an open tool call: %q, want held", got)
	}
	if n := len(e.port.lines()); n != 0 {
		t.Fatalf("typed %d lines", n)
	}
}
