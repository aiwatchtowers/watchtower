package handlers

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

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

func (le *lineEnv) wantOwed(n int) {
	le.t.Helper()
	if got := le.owedEchoes(); got != n {
		le.t.Fatalf("%d owed echoes, want %d", got, n)
	}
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

// pass is one DeliverHeld pass of h, its writes done.
func pass(h *Handlers) {
	h.DeliverHeld(context.Background())
	settled(h)
}

// A late echo whose write fails (a busy sidecar, a seal error) is kept and
// written on a pass after its backoff, once — not on every pass before it.
func TestAFailedLateEchoIsWrittenAfterItsBackoff(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Ship the fix")
	le.setState(sid, "stopped")
	le.echoes.failWith(errEchoNotWritten)

	pass(le.h)

	wantPastes(t, le, "Ship the fix")
	wantEchoes(t, le, line)
	le.wantOwed(1)

	le.echoes.failWith(nil)
	pass(le.h)
	wantEchoes(t, le, line) // still in its backoff
	le.clock.advance(echoRetryFirst)
	pass(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	le.wantOwed(0)
	pass(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Ship the fix")
}

// A hub that stops between the held row's removal and the echo's write: the
// next start writes the echo, once, and never types the line again.
func TestALateEchoOwedAtAStopIsWrittenAfterTheRestart(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Before the stop")
	le.setState(sid, "stopped")
	le.echoes.failWith(errEchoNotWritten)
	pass(le.h)
	wantEchoes(t, le, line)
	if n := le.heldRows(); n != 0 {
		t.Fatalf("%d held lines, want the delivered one gone", n)
	}
	le.h.StopRunning()

	le.echoes.failWith(nil)
	after := le.register()
	settled(after)

	wantEchoes(t, le, line, "applied:submitted")
	pass(after)
	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Before the stop")
	le.wantOwed(0)
}

// A cancel of a held line echoes it cancelled once, a failed first write
// included.
func TestACancelledLineIsEchoedOnceAfterAFailedWrite(t *testing.T) {
	le := newLineEnv(t)
	_, line := le.heldLine("Never mind")
	le.echoes.failWith(errEchoNotWritten)

	wantOutcome(t, le.send(le.h, le.cancel(line)), wire.StatusApplied, "")
	settled(le.h)
	wantEchoes(t, le, line)
	if n := le.heldRows(); n != 0 {
		t.Fatalf("%d held lines after the cancel", n)
	}

	le.echoes.failWith(nil)
	le.clock.advance(echoRetryFirst)
	pass(le.h)
	pass(le.h)
	wantEchoes(t, le, line, "cancelled:cancelled")
	wantPastes(t, le)
}

// A cancel whose end cannot be stored is answered failed and the line stays
// held: the phone is never told cancelled for a line a later pass types.
func TestACancelThatIsNotStoredIsAnsweredFailed(t *testing.T) {
	le := newLineEnv(t)
	_, line := le.heldLine("Maybe not")
	le.sealer.failNextSeal(errors.New("keyring not available"))

	out := le.send(le.h, le.cancel(line))

	wantOutcome(t, out, wire.StatusFailed, reasonWriteFailed)
	if out.Message != cancelNotStoredMessage {
		t.Fatalf("message %q", out.Message)
	}
	if n := le.heldRows(); n != 1 {
		t.Fatalf("%d held lines, want the line still held", n)
	}
	settled(le.h)
	wantEchoes(t, le, line)
	le.wantOwed(0)
}

// A line typed whose end cannot be stored is never typed again, and its
// known outcome is echoed on the next pass (not outcome_unknown).
func TestATypedLineWhoseEndIsNotStoredIsFinishedOnTheNextPass(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Typed once")
	le.setState(sid, "stopped")
	le.sealer.failNextSeal(errors.New("keyring not available"))

	pass(le.h)
	wantPastes(t, le, "Typed once")
	wantEchoes(t, le, line)
	if n := le.heldRows(); n != 1 {
		t.Fatalf("%d held lines, want the typed one kept", n)
	}

	pass(le.h)
	wantPastes(t, le, "Typed once")
	wantEchoes(t, le, line, "applied:submitted")
	if n := le.heldRows(); n != 0 {
		t.Fatalf("%d held lines after the finish", n)
	}
}

// A typed line whose end is not stored keeps its known outcome across a hub
// restart in the same process (not outcome_unknown).
func TestATypedLineWhoseEndIsNotStoredKeepsItsOutcomeAcrossAHubRestart(t *testing.T) {
	le := newLineEnv(t)
	le.unfinished = NewUnfinished()
	le.h = le.register()
	sid, line := le.heldLine("Typed before the restart")
	le.setState(sid, "stopped")
	le.sealer.failNextSeal(errors.New("keyring not available"))
	pass(le.h)
	wantPastes(t, le, "Typed before the restart")
	wantEchoes(t, le, line)

	after := le.register()
	settled(after)

	wantEchoes(t, le, line, "applied:submitted")
	wantPastes(t, le, "Typed before the restart")
	if n := le.heldRowsOf(after); n != 0 {
		t.Fatalf("%d held lines after the restart", n)
	}
}

// A try that claimed a line and was held again (the prompt has text) never
// leaves it marked typing when its new reason's echo does not seal: the row
// is unmarked, keeps its old reason, and the next try owes the change.
func TestAHoldWhoseEchoDoesNotSealStillUnmarksTheLine(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Held again")
	le.setState(sid, "stopped")
	le.lp.setResult(DeliverResult{Outcome: DeliverHeld, Reason: inputReasonPromptHasText})
	le.sealer.failNextSeal(errors.New("keyring not available"))

	pass(le.h)
	rows, err := le.h.heldLines()
	if err != nil || len(rows) != 1 || rows[0].typing || rows[0].reason != inputReasonAgentBusy {
		t.Fatalf("held rows %+v %v, want one unmarked with its old reason", rows, err)
	}
	wantEchoes(t, le, line)

	pass(le.h)
	wantEchoes(t, le, line, "held:"+inputReasonPromptHasText)
	wantOutcome(t, le.send(le.h, le.cancel(line)), wire.StatusApplied, "")
	settled(le.h)
	wantEchoes(t, le, line, "held:"+inputReasonPromptHasText, "cancelled:cancelled")
}

// A held line's new reason is owed in the transaction that stores it: a stop
// before its write still echoes it after the restart.
func TestANewHeldReasonOwedAtAStopIsEchoedAfterTheRestart(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Wait for it")
	le.setStateAt(sid, "needs_approval", le.clock.Now().Add(time.Second))
	le.echoes.failWith(errEchoNotWritten)
	pass(le.h)
	wantEchoes(t, le, line)
	le.wantOwed(1)
	le.h.StopRunning()

	le.echoes.failWith(nil)
	after := le.register()
	settled(after)

	wantEchoes(t, le, line, "held:"+inputReasonNeedsApproval)
	wantPastes(t, le)
}

// A newer echo of a record replaces the one still owed: a final outcome is
// never followed by the stale held echo it superseded.
func TestANewerOwedEchoReplacesTheOlderOne(t *testing.T) {
	le := newLineEnv(t)
	sid, line := le.heldLine("Newest wins")
	le.echoes.failWith(errEchoNotWritten)
	le.setStateAt(sid, "needs_approval", le.clock.Now().Add(time.Second))
	pass(le.h)
	le.wantOwed(1)
	le.setStateAt(sid, "stopped", le.clock.Now().Add(2*time.Second))
	pass(le.h)
	wantPastes(t, le, "Newest wins")
	le.wantOwed(1)

	le.echoes.failWith(nil)
	le.clock.advance(echoRetryMax)
	pass(le.h)
	wantEchoes(t, le, line, "applied:submitted")
	le.wantOwed(0)
	if n := len(le.h.lines.retries); n != 0 {
		t.Fatalf("%d backoffs kept for rows that went", n)
	}
}

// Nothing is written before StartRunning (the runtime's write gate) nor
// after StopRunning: an echo owed meanwhile waits for the next start.
func TestOwedEchoesAreWrittenOnlyWhileAttached(t *testing.T) {
	le := newLineEnv(t)
	_, line := le.heldLine("Not yet")
	le.h.StopRunning()

	wantOutcome(t, le.send(le.h, le.cancel(line)), wire.StatusApplied, "")
	pass(le.h)
	wantEchoes(t, le, line)
	le.wantOwed(1)

	d := Deps{DB: le.db, Store: le.store, Sessions: le.lp, Clock: le.clock.Now, LateEcho: le.echoes.add, Sealer: le.sealer}
	gated := Register(actions.NewDispatcher(), d)
	settled(gated)
	wantEchoes(t, le, line)

	gated.StartRunning()
	settled(gated)
	wantEchoes(t, le, line, "cancelled:cancelled")
	gated.StopRunning()
}

// StopRunning waits for a late echo being written: no writer of a stopped
// hub outlives it.
func TestStopRunningWaitsForTheEchoBeingWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := newLineEnv(t)
		_, line := le.heldLine("In flight")
		release := make(chan struct{})
		le.h.d.LateEcho = func(ctx context.Context, r actions.Request, o actions.Outcome) error {
			<-release
			return le.echoes.add(ctx, r, o)
		}
		le.send(le.h, le.cancel(line))
		synctest.Wait() // the writer is blocked in its write

		var stopped atomic.Bool
		go func() {
			le.h.StopRunning()
			stopped.Store(true)
		}()
		synctest.Wait()
		if stopped.Load() {
			t.Fatal("StopRunning returned while an echo was being written")
		}
		close(release)
		synctest.Wait()
		if !stopped.Load() {
			t.Fatal("StopRunning did not return")
		}
		wantEchoes(t, le, line, "cancelled:cancelled")
	})
}

// A write that hangs holds the hub's stop at most stopRunningWait, one
// deadline for both writers.
func TestStopRunningWaitsAtMostItsBoundForAHungEcho(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := newLineEnv(t)
		_, line := le.heldLine("Hung")
		release := make(chan struct{})
		le.h.d.LateEcho = func(ctx context.Context, r actions.Request, o actions.Outcome) error {
			<-release
			return le.echoes.add(ctx, r, o)
		}
		le.send(le.h, le.cancel(line))
		synctest.Wait()

		start := time.Now()
		le.h.StopRunning()
		if took := time.Since(start); took > stopRunningWait {
			t.Fatalf("StopRunning took %v", took)
		}
		close(release)
		settled(le.h)
	})
}

// Through the real processor: an echo decided and queued whose owed row
// outlived it (the hub stopped before removing it) is not echoed again — the
// ledger refuses the second decision and the row goes. The echo's params are
// an object (the Kit decodes them as one).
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

	pass(rw.h)
	rw.le.wantOwed(1)
	rw.le.clock.advance(echoRetryFirst)
	pass(rw.h)
	rw.settle()

	rw.le.wantOwed(0)
	if len(results) != 2 || results[0] != nil || !errors.Is(results[1], actions.ErrNotDecided) {
		t.Fatalf("late echo results %v, want one decision and one refusal", results)
	}
	e := rw.phone.Echoes[seq]
	if e.Status != wire.StatusApplied {
		t.Fatalf("echo %+v, want applied", e)
	}
	if e.Params == nil {
		t.Fatal("the late echo's params are not an object")
	}
	wantPastes(t, rw.le, "Once only")
}

// A held line keeps the link it came under across a restart, and an echo
// owed under an earlier link is refused and dropped: it never settles the
// new link's action of the same record name.
func TestAnOwedEchoOfAnEarlierLinkIsRefused(t *testing.T) {
	rw := newRelayWorld(t)
	sid := rw.le.liveSession()
	rw.le.setState(sid, "running")
	seq := rw.send(rw.lineAction(rw.phone, sid, "Linked"))
	rw.settle()
	d, _, err := rw.le.store.Device(rw.phone.ID().String())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := rw.h.heldLines()
	if err != nil || len(rows) != 1 || rows[0].req.LinkedAt.UnixMilli() != d.LinkedAt.UnixMilli() {
		t.Fatalf("held rows %+v %v, want the line's link kept", rows, err)
	}

	old := rows[0].req
	old.LinkedAt = d.LinkedAt.Add(-time.Hour)
	ow, err := rw.h.sealOwed(old, actions.Outcome{Status: wire.StatusCancelled, Reason: inputReasonCancelled})
	if err != nil {
		t.Fatal(err)
	}
	if err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error { return oweTx(tx, ow) }); err != nil {
		t.Fatal(err)
	}
	rw.h.oweKick()
	settled(rw.h)
	rw.settle()

	rw.le.wantOwed(0)
	if e := rw.phone.Echoes[seq]; e.Status != wire.StatusHeld {
		t.Fatalf("echo %+v, want held kept", e)
	}
}

// A phone still linked but with no mailbox right now (no relay device id on
// the relay) keeps its owed echo; it is written once the mailbox is back.
func TestAnOwedEchoWaitsForAPhoneWithNoMailbox(t *testing.T) {
	rw := newRelayWorld(t)
	sid := rw.le.liveSession()
	rw.le.setState(sid, "running")
	seq := rw.send(rw.lineAction(rw.phone, sid, "Wait for the mailbox"))
	rw.settle()
	setRelayID := func(v string) {
		err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE devices SET relay_device_id = ?`, v)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	setRelayID("")
	rw.le.setState(sid, "stopped")

	pass(rw.h)
	wantPastes(t, rw.le, "Wait for the mailbox")
	rw.le.wantOwed(1)

	setRelayID(rw.phone.RelayDeviceID())
	rw.le.clock.advance(echoRetryFirst)
	pass(rw.h)
	rw.settle()
	rw.le.wantOwed(0)
	if e := rw.phone.Echoes[seq]; e.Status != wire.StatusApplied {
		t.Fatalf("echo %+v, want applied", e)
	}
}

// runningAction keeps a session_start as running past its deadline.
func (le *lineEnv) runningAction(h *Handlers) actions.Request {
	le.t.Helper()
	r := le.action("session_start", nil, nil, le.device)
	if err := h.saveRunning(r); err != nil {
		le.t.Fatal(err)
	}
	return r
}

// A running action's late echo that fails while its hub stays attached is
// tried again on a DeliverHeld pass once its backoff ends — not only at the
// next start.
func TestARunningActionsFailedEchoIsRetriedWhileAttached(t *testing.T) {
	le := newLineEnv(t)
	r := le.runningAction(le.h)
	le.echoes.failWith(errEchoNotWritten)
	le.h.d.Running.lateEcho(r, actions.Outcome{Status: wire.StatusApplied})
	le.echoes.failWith(nil)

	pass(le.h)
	le.h.d.Running.Wait()
	wantEchoes(t, le, r) // in its backoff
	le.clock.advance(echoRetryFirst)
	pass(le.h)
	le.h.d.Running.Wait()

	wantEchoes(t, le, r, "applied")
	if n := le.runningRows(); n != 0 {
		t.Fatalf("%d running rows after the echo", n)
	}
	pass(le.h)
	le.h.d.Running.Wait()
	wantEchoes(t, le, r, "applied")
}

// A running action's echo still hung past the stop bound blocks nothing:
// the next hub starts and settles a dead process's leftover row at once.
func TestAHungRunningEchoPastTheStopBlocksNoStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := newLineEnv(t)
		le.running = NewRunning()
		le.h = le.register()
		hung := le.runningAction(le.h)
		release := make(chan struct{})
		s := le.running
		s.mu.Lock()
		s.echo = func(ctx context.Context, r actions.Request, o actions.Outcome) error {
			if r.RecordName == hung.RecordName {
				<-release
			}
			return le.echoes.add(ctx, r, o)
		}
		s.mu.Unlock()
		go s.lateEcho(hung, actions.Outcome{Status: wire.StatusApplied})
		synctest.Wait()
		le.h.StopRunning() // returns at its bound
		leftover := le.runningAction(le.h)

		after := le.register()
		after.d.Running.Wait()
		wantEchoes(t, le, leftover, "failed:"+reasonOutcomeUnknown)
		wantEchoes(t, le, hung)

		close(release)
		synctest.Wait()
		wantEchoes(t, le, hung, "applied")
	})
}
