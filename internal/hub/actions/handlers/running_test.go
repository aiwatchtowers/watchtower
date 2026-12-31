package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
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
		h.d.Running.Wait()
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
		h.d.Running.Wait()

		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusFailed || got[0].Message == "" {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.runningRows(); n != 0 {
			t.Fatalf("running rows = %d after the late echo", n)
		}
	})
}

// The hub's process stops while a start runs past its deadline: the next
// process's hub echoes the action outcome_unknown (nobody will echo its
// outcome now), with params an empty object (the Kit decodes them
// non-optionally), and forgets it.
func TestAProcessRestartEchoesAStillRunningStartOutcomeUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))
		wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")

		after := le.register() // its own Running: a new process
		after.d.Running.Wait()

		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusFailed || got[0].Reason != reasonOutcomeUnknown ||
			got[0].Message != restartedRunningMessage {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.runningRows(); n != 0 {
			t.Fatalf("running rows = %d after the restart's echo", n)
		}
		close(release)
		h.d.Running.Wait()
	})
}

// A hub stopped and started again in the same process hands work still
// running over: the new hub does not answer it outcome_unknown, and its own
// outcome is echoed through the new hub — whether it ends while the new hub
// runs or while no hub is attached.
func TestAnInProcessRestartHandsARunningStartOver(t *testing.T) {
	for _, endsDetached := range []bool{false, true} {
		t.Run(strconv.FormatBool(endsDetached), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				le := startEnv(t)
				le.timeout = 50 * time.Millisecond
				le.running = NewRunning()
				h := le.register()
				target := le.target(le.wb, 0, "Ship it")
				release := le.lp.blockStarts()
				req := le.start(&target, startParams(le.wb, "new", false, nil))
				wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")

				h.StopRunning()
				if endsDetached {
					close(release)
					le.running.Wait()
					if got := le.echoes.of(req); len(got) != 0 {
						t.Fatalf("echoed with no hub attached: %+v", got)
					}
				}
				after := le.register()
				if !endsDetached {
					synctest.Wait() // the restart's settling, the work still blocked
					if got := le.echoes.of(req); len(got) != 0 {
						t.Fatalf("live work answered at the restart: %+v", got)
					}
					close(release)
				}
				le.running.Wait()

				got := le.echoes.of(req)
				if len(got) != 1 || got[0].Status != wire.StatusApplied || got[0].Result["session_id"] != int64(42) {
					t.Fatalf("late echoes = %+v", got)
				}
				if n := le.runningRows(); n != 0 {
					t.Fatalf("running rows = %d", n)
				}
				_ = after
			})
		})
	}
}

// A hub stopped and started again right when the work ended, before its
// late echo was written: the new hub's start must not take the action for a
// dead process's (outcome_unknown) — the work's own outcome is echoed.
func TestARestartRightAsTheWorkEndsKeepsItsOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		le.running = NewRunning()
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))
		wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")
		le.running.afterWork = func() {
			h.StopRunning()
			le.register()
		}

		close(release)
		le.running.Wait()

		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusApplied {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.runningRows(); n != 0 {
			t.Fatalf("running rows = %d", n)
		}
	})
}

// A start that cannot read the kept rows keeps the outcomes that ended
// while no hub was attached, for the next start.
func TestAFailedRowReadKeepsTheEndedOutcomes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		le.running = NewRunning()
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))
		wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")
		h.StopRunning()
		close(release)
		le.running.Wait() // ended while detached: kept in memory

		// The sidecar's table goes for a moment: the rows cannot be read.
		if err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`ALTER TABLE running_actions RENAME TO running_actions_away`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		le.register()
		if got := le.echoes.of(req); len(got) != 0 {
			t.Fatalf("echoed without its row: %+v", got)
		}
		if err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`ALTER TABLE running_actions_away RENAME TO running_actions`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		le.register()
		le.running.Wait() // the start settles its rows in the background

		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusApplied {
			t.Fatalf("late echoes = %+v", got)
		}
	})
}

// Nothing is echoed before the runtime attaches the hub (after its write
// gate): a registered hub leaves a kept row alone until StartRunning.
func TestRunningActionsWaitForStartRunning(t *testing.T) {
	le := startEnv(t)
	req := le.start(id(1), startParams(le.wb, "new", false, nil))
	if err := le.h.saveRunning(req); err != nil {
		t.Fatal(err)
	}

	h := Register(actions.NewDispatcher(), Deps{DB: le.db, Store: le.store, Sessions: le.lp, LateEcho: le.echoes.add})
	h.d.Running.Wait()
	if got := le.echoes.of(req); len(got) != 0 {
		t.Fatalf("echoed before StartRunning: %+v", got)
	}
	h.StartRunning()
	h.d.Running.Wait()

	if got := le.echoes.of(req); len(got) != 1 || got[0].Reason != reasonOutcomeUnknown {
		t.Fatalf("late echoes = %+v", got)
	}
}

// A late echo the processor fails to write (not a refusal) keeps the row, so
// the next process answers it outcome_unknown.
func TestAFailedLateEchoKeepsTheRunningRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		target := le.target(le.wb, 0, "Ship it")
		release := le.lp.blockStarts()
		req := le.start(&target, startParams(le.wb, "new", false, nil))
		wantOutcome(t, h.sessionStartStop(context.Background(), req), wire.StatusHeld, "")

		le.echoes.failWith(errors.New("sidecar unavailable"))
		close(release)
		h.d.Running.Wait()

		if n := le.runningRows(); n != 1 {
			t.Fatalf("running rows = %d, want the row kept", n)
		}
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
		h.d.Running.Wait()
		got := le.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusApplied {
			t.Fatalf("late echoes = %+v", got)
		}
		if n := le.count(`SELECT count(*) FROM targets WHERE text = 'Brand new'`); n != 1 {
			t.Fatalf("%d targets created", n)
		}
	})
}

// relayStart sends a session_start of a new target from the relay world's
// phone allowed to start sessions, with the port's Start held until release
// is closed.
func (rw *relayWorld) relayStart() (seq uint64, release chan struct{}) {
	rw.t.Helper()
	rw.h.d.Timeout = 50 * time.Millisecond
	rw.le.lp.startRes = StartResult{SessionID: 42, State: "starting"}
	if err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET start_sessions_allowed = 1, start_sessions_granted = 1`)
		return err
	}); err != nil {
		rw.t.Fatal(err)
	}
	target := rw.le.target(rw.le.wb, 0, "Ship it")
	release = rw.le.lp.blockStarts()
	a := rw.phone.NewAction("session_start")
	a.EntityID = entityStr(target)
	for k, v := range startParams(rw.le.wb, "new", false, nil) {
		b, _ := json.Marshal(v)
		a.Params[k] = b
	}
	return rw.send(a), release
}

func (rw *relayWorld) ledger(seq uint64) (phase, outcome string) {
	rw.t.Helper()
	d, _, err := rw.le.store.Device(rw.phone.ID().String())
	if err != nil {
		rw.t.Fatal(err)
	}
	key := "a-" + rw.phone.ID().String() + "-" + strconv.FormatUint(seq, 10) + "@" + strconv.FormatInt(d.LinkedAt.UnixMilli(), 10)
	phase, outcome, _, err = rw.le.store.Phase(key)
	if err != nil {
		rw.t.Fatal(err)
	}
	return phase, outcome
}

// Through the relay: the phone's start is echoed held at the deadline, then
// applied with the session id into the same record, after the session
// slices were nudged as the immediate path does; the ledger keeps applied,
// so a re-read never starts it again.
func TestTheRelayEchoesASlowStartsSessionLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rw := newRelayWorld(t)
		seq, release := rw.relayStart()

		rw.settle()
		if e := rw.phone.Echoes[seq]; e.Status != wire.StatusHeld {
			t.Fatalf("first echo %+v", e)
		}
		if n := rw.nudges(); len(n) != 0 {
			t.Fatalf("nudged %v for a held start", n)
		}
		close(release)
		rw.h.d.Running.Wait()
		rw.settle()

		e := rw.phone.Echoes[seq]
		if e.Status != wire.StatusApplied || string(e.Result["session_id"]) != "42" {
			t.Fatalf("late echo %+v", e)
		}
		if n := len(rw.le.lp.startCalls()); n != 1 {
			t.Fatalf("%d starts, want 1", n)
		}
		if n := rw.nudges(); !slices.Contains(n, "terminal_session") {
			t.Fatalf("nudged %v, want the session slices", n)
		}
		if phase, outcome := rw.ledger(seq); phase != state.PhaseDone || outcome != wire.StatusApplied {
			t.Fatalf("ledger %s/%s", phase, outcome)
		}
	})
}

// Through the relay, a process restart while a start runs: the new hub's
// outcome_unknown replaces held (its params an object, as the Kit decodes),
// and the old work's later applied is refused — the phone keeps
// outcome_unknown, the ledger too.
func TestTheRelayKeepsTheRestartsOutcomeUnknownOverTheOldWorksApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rw := newRelayWorld(t)
		seq, release := rw.relayStart()
		rw.settle()

		after := Register(actions.NewDispatcher(), Deps{
			DB: rw.le.db, Store: rw.le.store, Sessions: rw.le.lp, Clock: rw.le.clock.Now, Sealer: rw.keys,
			LateEcho: rw.proc.LateEcho,
		})
		after.StartRunning()
		after.d.Running.Wait()
		rw.settle()
		e := rw.phone.Echoes[seq]
		if e.Status != wire.StatusFailed || e.Reason == nil || *e.Reason != reasonOutcomeUnknown {
			t.Fatalf("restart echo %+v", e)
		}
		if e.Params == nil {
			t.Fatal("the restart echo's params are null, not an object")
		}

		close(release)
		rw.h.d.Running.Wait()
		rw.settle()

		if e := rw.phone.Echoes[seq]; e.Status != wire.StatusFailed || *e.Reason != reasonOutcomeUnknown {
			t.Fatalf("echo after the old work ended %+v", e)
		}
		if _, outcome := rw.ledger(seq); outcome != wire.StatusFailed+":"+reasonOutcomeUnknown {
			t.Fatalf("ledger outcome %s", outcome)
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
	after.StartRunning()
	after.d.Running.Wait()

	if n := rw.le.runningRows(); n != 0 {
		t.Fatalf("running rows = %d", n)
	}
	if _, ok := rw.phone.Echoes[seq]; ok {
		t.Fatal("an undecided action was echoed")
	}
}

// A late echo of an action of an earlier link is refused: the phone was
// re-linked meanwhile (its record names start again), so old work never
// settles the new link's held action of the same name.
func TestALateEchoOfAnEarlierLinkIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rw := newRelayWorld(t)
		seq, release := rw.relayStart()
		rw.settle() // held under the current link
		d, _, err := rw.le.store.Device(rw.phone.ID().String())
		if err != nil {
			t.Fatal(err)
		}
		a := rw.phone.NewAction("session_start")
		a.ActionSeq = &seq
		old := actions.Request{
			Device: rw.phone.ID(), RecordName: "a-" + rw.phone.ID().String() + "-" + strconv.FormatUint(seq, 10),
			Action: a, LinkedAt: d.LinkedAt.Add(-time.Hour),
		}

		err = rw.proc.LateEcho(context.Background(), old, actions.Outcome{Status: wire.StatusApplied})

		if !errors.Is(err, actions.ErrNotDecided) {
			t.Fatalf("err = %v, want ErrNotDecided", err)
		}
		if _, outcome := rw.ledger(seq); outcome != wire.StatusHeld {
			t.Fatalf("ledger outcome %s, want held kept", outcome)
		}
		close(release)
		rw.h.d.Running.Wait()
	})
}

// startedWork is withStartedSession's work over the port's Start: it reports
// the session, waits for release (nil: goes on at once) and answers applied.
func startedWork(h *Handlers, release <-chan struct{}) func(context.Context, func(int64)) actions.Outcome {
	return func(ctx context.Context, launched func(int64)) actions.Outcome {
		res, err := h.d.Sessions.Start(ctx, StartRequest{Workbench: 1})
		if err != nil {
			return failed(reasonWriteFailed, "")
		}
		launched(res.SessionID)
		if release != nil {
			<-release
		}
		return applied(map[string]any{"target_id": int64(7)})
	}
}

func (le *lineEnv) startedSession(h *Handlers, r actions.Request, release <-chan struct{}) actions.Outcome {
	return h.withStartedSession(context.Background(), r, startedWork(h, release))
}

func (le *lineEnv) watchmanStartRequest() actions.Request {
	return le.action("watchman_start", nil, map[string]any{"workbench_id": le.wb, "brief": "Fix it"}, le.device)
}

// wantUnknownSession: o is outcome_unknown and names the session (0: it
// names none).
func wantUnknownSession(t *testing.T, o actions.Outcome, session int64) {
	t.Helper()
	id, has := o.Result["session_id"]
	if o.Status != wire.StatusFailed || o.Reason != reasonOutcomeUnknown || has != (session != 0) || (has && id != session) {
		t.Fatalf("outcome %+v, want outcome_unknown with session %d", o, session)
	}
}

// saveRunning keeps r as running past its deadline: its identity only.
func (h *Handlers) saveRunning(r actions.Request) error {
	return h.saveRunningSession(r, func() int64 { return 0 })
}

// restartedEcho restarts the hub as a new process and is its one late echo
// for r.
func (le *lineEnv) restartedEcho(r actions.Request) actions.Outcome {
	le.t.Helper()
	after := le.register()
	after.d.Running.Wait()
	got := le.echoes.of(r)
	if len(got) != 1 {
		le.t.Fatalf("late echoes = %+v, want one", got)
	}
	if n := le.runningRows(); n != 0 {
		le.t.Fatalf("running rows = %d after the restart's echo", n)
	}
	return got[0]
}

func (le *lineEnv) wantOneStart() {
	le.t.Helper()
	if n := len(le.lp.startCalls()); n != 1 {
		le.t.Fatalf("%d starts, want 1", n)
	}
}

// A process that stops between the launch and the hand-over: its answer was
// held with the session's id, and the next one's outcome_unknown keeps it.
func TestWatchmanStart_RestartAfterHeldCarriesTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		h, release := le.register(), make(chan struct{})
		req := le.watchmanStartRequest()

		out := le.startedSession(h, req, release)
		wantOutcome(t, out, wire.StatusHeld, "")
		if out.Result["session_id"] != int64(42) {
			t.Fatalf("held without its session: %+v", out)
		}

		wantUnknownSession(t, le.restartedEcho(req), 42)
		le.wantOneStart()
		close(release)
		h.d.Running.Wait()
	})
}

// restarted is the next hub process over the same sidecar and transport: its
// owed late echoes are written and its mailbox passes go through its own
// processor.
func (rw *relayWorld) restarted() *Handlers {
	rw.t.Helper()
	disp := actions.NewDispatcher()
	proc := actions.NewProcessor(actions.Config{
		Store: rw.le.store, Transport: rw.fake, Sealer: secure.NewSealer(rw.keys), Opener: secure.NewOpener(rw.keys, rw.keys),
		Keys: rw.keys, Dispatcher: disp, HubRelayID: testHubRelayID, Clock: rw.le.clock.Now,
	})
	h := Register(disp, Deps{
		DB: rw.le.db, Store: rw.le.store, Sessions: rw.h.d.Sessions, Clock: rw.le.clock.Now, Sealer: rw.keys,
		Watchman: &WatchmanDeps{Workspace: rw.t.TempDir()}, LateEcho: proc.LateEcho,
	})
	h.StartRunning()
	h.d.Running.Wait()
	rw.proc = proc
	return h
}

// undecidable makes every done mark of the ledger fail until the returned
// func is called: the hub stops before an answer is committed.
func (rw *relayWorld) undecidable() (restore func()) {
	rw.t.Helper()
	exec := func(q string) {
		rw.t.Helper()
		if err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(q); return err }); err != nil {
			rw.t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER hub_stops BEFORE UPDATE ON relay_processed WHEN NEW.phase = 'done'
		BEGIN SELECT RAISE(ABORT, 'the hub stops'); END`)
	return func() { exec(`DROP TRIGGER hub_stops`) }
}

// The phone never read held: the hub stops after the launch is stored and
// before held is committed (the ledger still says begun), or after held is
// committed and before the phone reads it. Either way the next process gives
// one final answer that names the session, starts nothing and leaves no row.
func TestWatchmanStart_RestartAnswerNeedsNoHeld(t *testing.T) {
	for name, committed := range map[string]bool{"held not committed": false, "held committed": true} {
		t.Run(name, func(t *testing.T) {
			rw := newRelayWorld(t)
			port, a := rw.watchmanStart()
			release := make(chan struct{})
			old := rw.h
			old.d.Watchman.prepared = func() { <-release }
			t.Cleanup(func() { old.d.Running.Wait() })
			var once sync.Once
			end := func() { once.Do(func() { close(release) }) }
			t.Cleanup(end)
			restore := func() {}
			if !committed {
				restore = rw.undecidable()
			}
			seq := rw.send(a)

			_, err := rw.proc.Pass(context.Background())
			if (err == nil) != committed {
				t.Fatalf("pass: %v", err)
			}
			restore()
			phase, outcome := rw.ledger(seq)
			if want := map[bool]string{true: state.PhaseDone, false: state.PhaseBegun}[committed]; phase != want {
				t.Fatalf("ledger %s/%s, want %s", phase, outcome, want)
			}
			if n := rw.le.runningRows(); n != 1 {
				t.Fatalf("%d running rows before the restart", n)
			}

			after := rw.restarted()
			rw.settle()

			wantAnswer := func(when string) {
				t.Helper()
				e := rw.phone.Echoes[seq]
				if e.Status != wire.StatusFailed || e.Reason == nil || *e.Reason != reasonOutcomeUnknown ||
					string(e.Result["session_id"]) != strconv.FormatInt(port.ids[0], 10) {
					t.Fatalf("%s: echo %+v", when, e)
				}
				if phase, outcome := rw.ledger(seq); phase != state.PhaseDone || outcome != wire.StatusFailed+":"+reasonOutcomeUnknown {
					t.Fatalf("%s: ledger %s/%s", when, phase, outcome)
				}
				if n, starts := rw.le.runningRows(), len(port.startCalls()); n != 0 || starts != 1 {
					t.Fatalf("%s: %d running rows, %d starts", when, n, starts)
				}
			}
			wantAnswer("after the restart")
			end()
			old.d.Running.Wait()
			after.d.Running.Wait()
			rw.settle()
			wantAnswer("after the old work ended")
		})
	}
}

// A launch past the deadline: held had no id yet, the row gets it, and both
// a restart after the launch and the work's own end name the session.
func TestWatchmanStart_LateLaunchKeepsTheSession(t *testing.T) {
	for name, restart := range map[string]bool{"restart": true, "same process": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				le := startEnv(t)
				le.timeout = 50 * time.Millisecond
				h, release := le.register(), make(chan struct{})
				launch := le.lp.blockStarts()
				req := le.watchmanStartRequest()
				out := le.startedSession(h, req, release)
				wantOutcome(t, out, wire.StatusHeld, "")
				if _, has := out.Result["session_id"]; has {
					t.Fatalf("held names a session before the launch: %+v", out)
				}
				close(launch)
				synctest.Wait() // launched wrote the id; the work waits for release

				if restart {
					wantUnknownSession(t, le.restartedEcho(req), 42)
				}
				close(release)
				h.d.Running.Wait()
				if !restart {
					got := le.echoes.of(req)
					if len(got) != 1 || got[0].Status != wire.StatusApplied || got[0].Result["session_id"] != int64(42) {
						t.Fatalf("late echoes = %+v", got)
					}
				}
				le.wantOneStart()
			})
		})
	}
}

// A process that stops during the launch knows no session.
func TestWatchmanStart_RestartAtTheLaunchIsOutcomeUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		le := startEnv(t)
		le.timeout = 50 * time.Millisecond
		h := le.register()
		launch := le.lp.blockStarts()
		req := le.watchmanStartRequest()
		wantOutcome(t, le.startedSession(h, req, nil), wire.StatusHeld, "")

		wantUnknownSession(t, le.restartedEcho(req), 0)
		close(launch)
		h.d.Running.Wait()
		le.wantOneStart()
	})
}

// Without a late-echo writer, or when the row cannot be stored, the start
// goes on without the early answer: its one answer is the final one, or
// outcome_unknown with the session's id once the deadline passes.
func TestWatchmanStart_NoLateEchoStillHandsOver(t *testing.T) {
	breaks := map[string]func(*lineEnv){
		"no late echo": func(le *lineEnv) { le.deps = func(d *Deps) { d.LateEcho = nil } },
		"row not kept": func(le *lineEnv) {
			if err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
				_, err := tx.Exec(`CREATE TRIGGER no_row BEFORE INSERT ON running_actions BEGIN SELECT RAISE(ABORT, 'no row'); END`)
				return err
			}); err != nil {
				le.t.Fatal(err)
			}
		},
	}
	for name, breakIt := range breaks {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				le := startEnv(t)
				le.timeout = 50 * time.Millisecond
				breakIt(le)
				h := le.register()

				out := le.startedSession(h, le.watchmanStartRequest(), nil)
				wantOutcome(t, out, wire.StatusApplied, "")
				if out.Result["session_id"] != int64(42) || out.Result["target_id"] != int64(7) {
					t.Fatalf("outcome %+v", out)
				}
				le.wantOneStart()

				// The deadline passes with the id known: the work goes on.
				release, ended := make(chan struct{}), false
				late := h.withStartedSession(context.Background(), le.watchmanStartRequest(),
					func(ctx context.Context, launched func(int64)) actions.Outcome {
						defer func() { ended = true }()
						return startedWork(h, release)(ctx, launched)
					})
				wantUnknownSession(t, late, 42)
				if late.Message != startTimeoutMessage {
					t.Fatalf("message %q", late.Message)
				}
				close(release)
				synctest.Wait()
				if !ended || le.runningRows() != 0 {
					t.Fatalf("work ended %v, %d rows", ended, le.runningRows())
				}
			})
		})
	}
}
