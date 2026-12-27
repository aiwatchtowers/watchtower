package askanswer

import (
	"context"
	"testing"
	"time"

	_ "watchtower/internal/harness/all" // the kinds whose hooks a plugin runs
	"watchtower/internal/sessionstate"
)

// lostPath is one way a line of the Answerer reaches a session's terminal.
type lostPath struct {
	name string
	// kept: a held line is sent once the session can take it (else the
	// caller asks again itself).
	kept bool
	send func(e *env, s seeded, stop time.Time) string
}

func lostPaths() []lostPath {
	ctx := context.Background()
	return []lostPath{
		{"answer", true, func(e *env, s seeded, _ time.Time) string { return e.answer(e.a, s).Delivery }},
		{"DeliverRoundLine", true, func(e *env, s seeded, _ time.Time) string {
			return e.a.DeliverRoundLine(ctx, s.session, 7, "Round 7")
		}},
		{"DeliverLine", true, func(e *env, s seeded, _ time.Time) string { return e.a.DeliverLine(ctx, s.session, "relevance") }},
		{"DeliverLineUnsure", true, func(e *env, s seeded, _ time.Time) string {
			d, _ := e.a.DeliverLineUnsure(ctx, s.session, "merge", nil)
			return d
		}},
		{"DeliverLineOnce", false, func(e *env, s seeded, _ time.Time) string { return e.a.DeliverLineOnce(ctx, s.session, "park") }},
		{"SubmitLineNow", false, func(e *env, s seeded, stop time.Time) string {
			return e.a.SubmitLineNow(ctx, s.session, stop, "ping", nil)
		}},
	}
}

// pluginSession is seedAsk's session as one of an agent whose hooks a plugin
// of ours runs, live, stopped, and the stop a stall ping would go into.
func (e *env) pluginSession(name string) (seeded, time.Time) {
	e.t.Helper()
	s := e.seedAsk()
	e.exec(`UPDATE terminal_sessions SET kind = 'opencode', agent_session_id = 'ses_1' WHERE id = ?`, s.session)
	if name == "SubmitLineNow" { // the stall ping goes only with no open ask
		e.exec(`UPDATE owner_asks SET status = 'answered', answer = '{}' WHERE id = ?`, s.ask)
	}
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	return s, e.stopOf(s.session)
}

func (e *env) loseEvents(s seeded) {
	e.t.Helper()
	if err := e.db.MarkHookPluginLost(s.session, s.wb, "ses_1", time.Now()); err != nil {
		e.t.Fatal(err)
	}
}

// PROJ-12: once a session's plugin lost its events nobody can tell whether a
// permission prompt is up, so every line of the Answerer is held before the
// paste, from any state (a stored prompt included, which the mark replaces),
// and stays held on every retry. A new run of the session is heard again.
func TestLostEventsHoldEveryLine(t *testing.T) {
	ctx := context.Background()
	for _, p := range lostPaths() {
		for _, before := range []string{"waiting", "working", "approval"} {
			t.Run(p.name+"/"+before, func(t *testing.T) {
				e := newEnv(t)
				s, stop := e.pluginSession(p.name)
				e.hooksReport(s.session, before)
				e.loseEvents(s)

				if got := p.send(e, s, stop); got != DeliveryHeld {
					t.Fatalf("delivery = %q, want held", got)
				}
				e.a.DeliverHeld(ctx)
				if n := len(e.port.lines()); n != 0 {
					t.Fatalf("%d lines pasted, want none", n)
				}
				if got := heldCount(e.a); (got == 1) != p.kept {
					t.Fatalf("held lines = %d, kept %v", got, p.kept)
				}
				// A state hook still under way brings no line back.
				e.hooksReport(s.session, "waiting")
				e.a.DeliverHeld(ctx)
				if n := len(e.port.lines()); n != 0 {
					t.Fatalf("%d lines pasted after a late hook, want none", n)
				}

				if err := e.db.StartHookPluginRun(s.session, "ses_1", time.Now()); err != nil {
					t.Fatal(err)
				}
				e.hooksReport(s.session, "waiting")
				if got := p.send(e, s, e.stopOf(s.session)); p.name != "answer" && got != DeliverySubmitted {
					t.Fatalf("the next run: delivery = %q, want submitted", got)
				}
			})
		}
	}
}

// A loss between the paste and the Return: the re-check before it refuses,
// and says the line would answer a dialog.
func TestLostEventsAfterThePasteGetNoReturn(t *testing.T) {
	for _, p := range lostPaths() {
		t.Run(p.name, func(t *testing.T) {
			e := newEnv(t)
			s, stop := e.pluginSession(p.name)
			e.port.onDeliver = func(DeliverRequest) { e.loseEvents(s) }

			p.send(e, s, stop)

			if len(e.port.checks) != 1 {
				t.Fatalf("checks = %+v, want one", e.port.checks)
			}
			if c := e.port.checks[0]; !c.Fresh || c.CanSubmit || !c.AnswersDialog {
				t.Fatalf("check = %+v, want fresh, no submit, answers a dialog", c)
			}
		})
	}
}

// The mark is what holds, never the state beside it.
func TestLostEventsReadFromTheMark(t *testing.T) {
	e := newEnv(t)
	s, _ := e.pluginSession("answer")
	e.loseEvents(s)
	e.port.mu.Lock()
	live := e.port.live[s.session]
	e.port.mu.Unlock()
	for _, state := range []string{"waiting", "working", "approval"} {
		e.hooksReport(s.session, state)
		got, row, _ := ReadState(context.Background(), e.db, s.session, live, time.Now())
		if !sessionstate.MayShowDialog(row, got) || sessionstate.HooksReported(row) {
			t.Fatalf("%s: a session with lost events reads as heard", state)
		}
	}
}
