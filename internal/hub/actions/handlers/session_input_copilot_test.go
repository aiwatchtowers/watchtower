package handlers

import (
	"context"
	"errors"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
)

// PROJ-16 over a Copilot row, with the module's own capabilities: phone_input
// without midturn_input or permission_wait. What sets it apart: its
// sessionStart hook comes with the first prompt, not with the launch, and an
// Esc fires no hook.

const copilotFinishLine = "Please wrap up: update the board, then call finish_session with a short summary."

func newCopilotLine(t *testing.T, state string) (*lineEnv, int64) {
	t.Helper()
	le := newLineEnv(t)
	sid := le.agentSession("copilot")
	le.lp.start(sid)
	le.setState(sid, state)
	return le, sid
}

func TestCopilotIdleTakesThePhoneLineAndTheFinishRequest(t *testing.T) {
	le, sid := newCopilotLine(t, "stopped")

	wantLine(t, le.send(le.h, le.input(sid, "Also update the changelog")), deliverySubmitted, false)
	if !le.port.lines()[0].HoldIfPromptText {
		t.Fatal("a phone line must set HoldIfPromptText")
	}

	// The next one waits for a hook after the first.
	finish := le.finish(sid)
	wantOutcome(t, le.send(le.h, finish), wire.StatusHeld, inputReasonAgentBusy)
	le.setStateAt(sid, "stopped", le.clock.Now().Add(time.Second))
	le.h.DeliverHeld(context.Background())
	settled(le.h)
	wantEchoes(t, le, finish, "applied:submitted")
	wantPastes(t, le, "Also update the changelog", copilotFinishLine)
}

func TestCopilotWorkingHoldsThePhoneLineUntilTheTurnEnds(t *testing.T) {
	le, sid := newCopilotLine(t, "working")
	line := le.input(sid, "Also update the changelog")

	wantOutcome(t, le.send(le.h, line), wire.StatusHeld, inputReasonAgentBusy)
	wantPastes(t, le)

	le.setStateAt(sid, "stopped", le.clock.Now().Add(time.Second))
	for range 3 {
		le.h.DeliverHeld(context.Background())
	}
	settled(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Also update the changelog")
}

func TestCopilotNeedsApprovalNeverGetsAPhoneLine(t *testing.T) {
	le, sid := newCopilotLine(t, "needs_approval")

	wantOutcome(t, le.send(le.h, le.input(sid, "yes")), wire.StatusHeld, inputReasonNeedsApproval)
	wantOutcome(t, le.send(le.h, le.finish(sid)), wire.StatusHeld, inputReasonNeedsApproval)
	for range 3 {
		le.h.DeliverHeld(context.Background())
	}
	wantPastes(t, le)
}

// Started, no prompt yet: no hook reported in this run, and Copilot may still
// be starting up, when it refuses an Enter and keeps the text. The line waits,
// also through the run mark (the first prompt's turn is starting then), and
// goes once, when that turn ended.
func TestCopilotStartedWithoutAPromptHoldsThePhoneLine(t *testing.T) {
	le, sid := newCopilotLine(t, "running")
	line := le.input(sid, "Start with the tests")

	wantOutcome(t, le.send(le.h, line), wire.StatusHeld, inputReasonAgentBusy)
	for i, state := range []string{"running", "marked", "working"} {
		le.setStateAt(sid, state, le.clock.Now().Add(time.Duration(i)*time.Second))
		le.h.DeliverHeld(context.Background())
		wantPastes(t, le)
	}
	le.setStateAt(sid, "stopped", le.clock.Now().Add(5*time.Second))
	le.h.DeliverHeld(context.Background())
	le.h.DeliverHeld(context.Background())

	settled(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Start with the tests")
}

// A resumed session starts as a new one does: the idle state its earlier run
// left does not count.
func TestCopilotIdleStateOfAnEarlierRunHoldsThePhoneLine(t *testing.T) {
	le, sid := newCopilotLine(t, "running")
	earlier := db.AgentStateStamp(time.Now().Add(-time.Hour))
	le.exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`, earlier, sid)

	wantOutcome(t, le.send(le.h, le.input(sid, "Next one")), wire.StatusHeld, inputReasonAgentBusy)
	wantPastes(t, le)
}

// Esc in the first turn: nothing reports it, so the row stays Working, or
// Needs approval when the Esc closed a dialog. The line waits for the next
// hook; the phone can cancel it, and after 24 h it expires. Nothing is typed.
func TestCopilotEscInTheFirstTurnHoldsThePhoneLine(t *testing.T) {
	for state, reason := range map[string]string{
		"working": inputReasonAgentBusy, "needs_approval": inputReasonNeedsApproval,
	} {
		t.Run(state, func(t *testing.T) {
			le, sid := newCopilotLine(t, state)
			cancelled, expires := le.input(sid, "First"), le.input(sid, "Second")
			wantOutcome(t, le.send(le.h, cancelled), wire.StatusHeld, reason)
			wantOutcome(t, le.send(le.h, expires), wire.StatusHeld, reason)

			wantOutcome(t, le.send(le.h, le.cancel(cancelled)), wire.StatusApplied, "")
			le.clock.advance(heldLineLifetime + time.Minute)
			le.h.DeliverHeld(context.Background())

			settled(le.h)
			wantEchoes(t, le, expires, "expired:"+inputReasonExpired)
			wantPastes(t, le)
			if n := le.heldRows(); n != 0 {
				t.Fatalf("held rows = %d", n)
			}
		})
	}
}

// A turn or a dialog that starts between the gate and the Return: the
// session-host gets no leave to press it (it leaves the line typed, and the
// phone says so).
func TestCopilotATurnOrADialogDuringThePasteGetsNoReturn(t *testing.T) {
	for _, state := range []string{"marked", "working", "needs_approval"} {
		t.Run(state, func(t *testing.T) {
			le, sid := newCopilotLine(t, "stopped")
			le.port.onDeliver = func(DeliverRequest) { le.setStateAt(sid, state, le.clock.Now().Add(time.Second)) }

			le.send(le.h, le.input(sid, "Go on"))

			got := le.port.checks[0]
			if !got.Fresh || got.CanSubmit || got.AnswersDialog != (state == "needs_approval") {
				t.Fatalf("check = %+v, want fresh and no Return", got)
			}
		})
	}
	// Codex takes a line mid-turn: its Return still goes.
	le := newLineEnv(t)
	sid := le.agentSession("codex")
	le.lp.start(sid)
	le.setState(sid, "stopped")
	le.port.onDeliver = func(DeliverRequest) { le.setStateAt(sid, "working", le.clock.Now().Add(time.Second)) }
	le.send(le.h, le.input(sid, "Go on"))
	if !le.port.checks[0].CanSubmit {
		t.Fatal("a Codex turn that starts during the paste must keep the Return")
	}
}

// The connection to the session-host breaks, the session closes, or the hub
// restarts in the middle of a delivery: the outcome every agent has, and the
// line is never typed again.
func TestCopilotADeliveryCutShortIsNeverTypedAgain(t *testing.T) {
	t.Run("host lost", func(t *testing.T) {
		le, sid := newCopilotLine(t, "stopped")
		le.port.err = errors.New("connection lost")
		wantOutcome(t, le.send(le.h, le.input(sid, "Go on")), wire.StatusFailed, reasonOutcomeUnknown)
		le.port.err = nil
		le.h.DeliverHeld(context.Background())
		wantPastes(t, le, "Go on") // the one try
	})
	t.Run("session closed", func(t *testing.T) {
		le, sid := newCopilotLine(t, "stopped")
		le.lp.setResult(DeliverResult{Outcome: DeliverNoSession})
		wantOutcome(t, le.send(le.h, le.input(sid, "Go on")), wire.StatusFailed, inputReasonNotRunning)
		le.h.DeliverHeld(context.Background())
		wantPastes(t, le, "Go on") // the one try
	})
	t.Run("hub restarted", func(t *testing.T) {
		le, sid := newCopilotLine(t, "running")
		line := le.input(sid, "Half way")
		le.send(le.h, line)
		if ok, err := le.h.claimHeld(line.RecordName); !ok || err != nil {
			t.Fatalf("claim %v %v", ok, err)
		}
		after := le.register()
		le.setState(sid, "stopped")
		after.DeliverHeld(context.Background())
		settled(after)
		wantEchoes(t, le, line, "failed:outcome_unknown")
		wantPastes(t, le)
	})
}
