package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// Work past its handler's deadline (#2572): a session start, board change or
// automation run is answered held at the deadline, runs on, and its real
// outcome reaches the phone as a late echo — so the phone never shows a
// failure for a start that happened, and its Try again starts nothing twice.

// blockStarts makes the port's Start wait for the returned channel's close.
func (p *linePort) blockStarts() chan struct{} {
	release := make(chan struct{})
	p.mu.Lock()
	p.startGate = release
	p.mu.Unlock()
	return release
}

func (le *lineEnv) runningRows() int {
	le.t.Helper()
	var n int
	if err := le.store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT count(*) FROM running_actions`).Scan(&n)
	}); err != nil {
		le.t.Fatal(err)
	}
	return n
}

// A start still placing its worktree at the deadline is answered held; the
// started session's id arrives as the late applied echo, and the port is
// asked once.
func TestASlowStartIsHeldAndItsSessionEchoedLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))

		out := h.sessionStartStop(context.Background(), req)

		wantOutcome(t, out, wire.StatusHeld, "")
		if n := le.runningRows(); n != 1 {
			t.Fatalf("running rows = %d, want 1 while the start runs", n)
		}
		close(release)
		h.late.Wait()
		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusApplied || got[0].Result["session_id"] != int64(42) {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := len(le.lp.startCalls()); n != 1 {
			t.Fatalf("%d starts, want 1", n)
		}
		if n := le.runningRows(); n != 0 {
			t.Fatalf("running rows = %d after the late echo", n)
		}
	})
}

// A start that fails after the deadline reaches the phone as a late failed
// echo with the port's message.
func TestASlowStartFailingAfterTheDeadlineIsEchoedFailedLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		le.lp.startErr = &AgentNotFoundError{Agent: "claude"}
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))

		wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")
		close(release)
		h.late.Wait()

		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusFailed || got[0].Message == "" {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.runningRows(); n != 0 {
			t.Fatalf("running rows = %d after the late echo", n)
		}
	})
}

// The hub stops while a start runs past its deadline: the next start echoes
// the action outcome_unknown (nobody will echo its outcome now) and forgets
// it.
func TestAHubRestartEchoesAStillRunningStartOutcomeUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))
		wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")

		after := le.register()
		after.late.Wait()

		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusFailed || got[0].Reason != reasonOutcomeUnknown ||
			got[0].Message != restartedRunningMessage {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.runningRows(); n != 0 {
			t.Fatalf("running rows = %d after the restart's echo", n)
		}
		close(release)
		h.late.Wait()
	})
}

// A board write waiting on the database lock past the deadline is held, then
// echoed applied once the lock goes; the target is created once.
func TestASlowBoardCreateIsHeldAndEchoedLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := newLineEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		wb, _ := le.seedTarget("todo", "medium")
		tx, err := le.db.Begin() // holds the only connection and the write lock
		if err != nil {
			t.Fatal(err)
		}
		req := le.createAction(wb, "Brand new", 0, "")

		out := h.board(context.Background(), req)
		_ = tx.Rollback()

		wantOutcome(t, out, wire.StatusHeld, "")
		h.late.Wait()
		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusApplied {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.count(`SELECT count(*) FROM targets WHERE text = 'Brand new'`); n != 1 {
			t.Fatalf("%d targets created", n)
		}
	})
}

// Through the relay: the phone's start is echoed held at the deadline, then
// applied with the session id into the same record; the ledger keeps the
// applied outcome, so a re-read never starts it again.
func TestTheRelayEchoesASlowStartsSessionLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rw := newRelayWorld(t)
		rw.h.d.Timeout = 50 * time.Millisecond
		rw.le.lp.startRes = StartResult{SessionID: 42, State: "starting"}
		if err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE devices SET start_sessions_allowed = 1, start_sessions_granted = 1`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		target := rw.le.target(rw.le.wb, 0, "Ship it")
		release := rw.le.lp.blockStarts()
		a := rw.phone.NewAction("session_start")
		a.EntityID = entityStr(target)
		for k, v := range startParams(rw.le.wb, "new", false, nil) {
			b, _ := json.Marshal(v)
			a.Params[k] = b
		}
		seq := rw.send(a)

		rw.settle()
		if e := rw.phone.Echoes[seq]; e.Status != wire.StatusHeld {
			t.Fatalf("first echo %+v", e)
		}
		close(release)
		rw.h.late.Wait()
		rw.settle()

		e := rw.phone.Echoes[seq]
		if e.Status != wire.StatusApplied || string(e.Result["session_id"]) != "42" {
			t.Fatalf("late echo %+v", e)
		}
		if n := len(rw.le.lp.startCalls()); n != 1 {
			t.Fatalf("%d starts, want 1", n)
		}
		d, _, err := rw.le.store.Device(rw.phone.ID().String())
		if err != nil {
			t.Fatal(err)
		}
		key := "a-" + rw.phone.ID().String() + "-" + strconv.FormatUint(seq, 10) + "@" + strconv.FormatInt(d.LinkedAt.UnixMilli(), 10)
		if phase, outcome, _, err := rw.le.store.Phase(key); err != nil || phase != state.PhaseDone || outcome != wire.StatusApplied {
			t.Fatalf("ledger %s/%s %v", phase, outcome, err)
		}
	})
}

// A running row whose action the ledger never decided held (the hub stopped
// between the deadline and the apply's commit: the ledger still says begun,
// and the next pass answers it outcome_unknown itself) is dropped at the
// next start with nothing echoed.
func TestARunningRowOfAnUndecidedActionIsDroppedAtStart(t *testing.T) {
	rw := newRelayWorld(t)
	a := rw.phone.NewAction("session_start")
	seq := uint64(7)
	a.ActionSeq = &seq
	req := actions.Request{Device: rw.phone.ID(), RecordName: "a-" + rw.phone.ID().String() + "-7", Action: a}
	if err := rw.h.saveRunning(req); err != nil {
		t.Fatal(err)
	}

	after := Register(actions.NewDispatcher(), Deps{
		DB: rw.le.db, Store: rw.le.store, Sessions: rw.le.lp, Clock: rw.le.clock.Now, Sealer: rw.keys,
		LateEcho: rw.proc.LateEcho,
	})
	after.late.Wait()

	if n := rw.le.runningRows(); n != 0 {
		t.Fatalf("running rows = %d", n)
	}
	if _, ok := rw.phone.Echoes[seq]; ok {
		t.Fatal("an undecided action was echoed")
	}
}
