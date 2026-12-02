package handlers

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// writesFail is a failNext count no test reaches: every write fails until
// failNext(0).
const writesFail = 1 << 20

// owedEchoes is how many late echoes the sidecar still owes.
func (le *lineEnv) owedEchoes() int {
	le.t.Helper()
	var n int
	err := le.store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT COUNT(*) FROM late_echoes`).Scan(&n)
	})
	if err != nil {
		le.t.Fatal(err)
	}
	return n
}

// heldLine holds a line behind a running agent.
func (le *lineEnv) heldLine(text string) (sid int64, line actions.Request) {
	le.t.Helper()
	sid = le.liveSession()
	le.setState(sid, "running")
	line = le.input(sid, text)
	wantOutcome(le.t, le.send(le.h, line), wire.StatusHeld, inputReasonAgentBusy)
	return sid, line
}

// A late echo whose write fails (a busy sidecar, a seal error) is kept and
// written on the next pass, once.
func TestAFailedLateEchoIsWrittenOnTheNextPass(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Ship the fix")
	le.setState(sid, "stopped")
	le.echoes.failNext(writesFail)

	le.h.DeliverHeld(context.Background())
	settled(le.h)

	wantPastes(t, le, "Ship the fix")
	wantEchoes(t, le, line)
	if n := le.owedEchoes(); n != 1 {
		t.Fatalf("%d owed echoes, want the failed one kept", n)
	}

	le.echoes.failNext(0)
	le.h.DeliverHeld(context.Background())
	settled(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	if n := le.owedEchoes(); n != 0 {
		t.Fatalf("%d owed echoes after the write", n)
	}
	le.h.DeliverHeld(context.Background())
	settled(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Ship the fix")
}

// A hub that stops between the held row's removal and the echo's write: the
// next start writes the echo, once, and never types the line again.
func TestALateEchoOwedAtAStopIsWrittenAfterTheRestart(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Before the stop")
	le.setState(sid, "stopped")
	le.echoes.failNext(writesFail)
	le.h.DeliverHeld(context.Background())
	settled(le.h)
	wantEchoes(t, le, line)
	if n := le.heldRows(); n != 0 {
		t.Fatalf("%d held lines, want the delivered one gone", n)
	}

	le.echoes.failNext(0)
	after := le.register()
	settled(after)

	wantEchoes(t, le, line, "applied:submitted")
	after.DeliverHeld(context.Background())
	settled(after)
	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Before the stop")
	if n := le.owedEchoes(); n != 0 {
		t.Fatalf("%d owed echoes after the restart", n)
	}
}

// A cancel of a held line echoes it cancelled once, a failed first write
// included.
func TestACancelledLineIsEchoedOnceAfterAFailedWrite(t *testing.T) {
	le := newLineEnv(t)
	_, line := le.heldLine("Never mind")
	le.echoes.failNext(writesFail)

	wantOutcome(t, le.send(le.h, le.cancel(line)), wire.StatusApplied, "")
	settled(le.h)
	wantEchoes(t, le, line)
	if n := le.heldRows(); n != 0 {
		t.Fatalf("%d held lines after the cancel", n)
	}

	le.echoes.failNext(0)
	le.h.DeliverHeld(context.Background())
	settled(le.h)
	le.h.DeliverHeld(context.Background())
	settled(le.h)
	wantEchoes(t, le, line, "cancelled:cancelled")
	wantPastes(t, le)
}

// Through the real processor: an echo decided and queued whose owed row
// outlived it (the hub stopped before removing it) is not echoed again — the
// ledger refuses the second decision and the row goes.
func TestAnOwedEchoAlreadyDecidedIsDroppedNotRepeated(t *testing.T) {
	rw := newRelayWorld(t)
	var results []error
	rw.afterLateEcho = func(err error) error {
		results = append(results, err)
		if len(results) == 1 && err == nil {
			return errEchoNotWritten // decided and queued, then the hub stopped
		}
		return err
	}
	sid := rw.le.liveSession()
	rw.le.setState(sid, "running")
	seq := rw.send(rw.lineAction(rw.phone, sid, "Once only"))
	rw.settle()
	rw.le.setState(sid, "stopped")

	rw.h.DeliverHeld(context.Background())
	settled(rw.h)
	rw.h.DeliverHeld(context.Background())
	settled(rw.h)
	rw.settle()

	if n := rw.le.owedEchoes(); n != 0 {
		t.Fatalf("%d owed echoes after the ledger refused the repeat", n)
	}
	if len(results) != 2 || results[0] != nil || !errors.Is(results[1], actions.ErrNotDecided) {
		t.Fatalf("late echo results %v, want one decision and one refusal", results)
	}
	if e := rw.phone.Echoes[seq]; e.Status != wire.StatusApplied {
		t.Fatalf("echo %+v, want applied", e)
	}
	wantPastes(t, rw.le, "Once only")
}
