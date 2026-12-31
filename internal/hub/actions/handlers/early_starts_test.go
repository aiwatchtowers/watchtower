package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// failerPort is a linePort that can fail an interrupted start; fail (nil =
// answers nil) is its answer.
type failerPort struct {
	*linePort
	fail func(ctx context.Context, id int64) error

	callsMu sync.Mutex
	calls   []int64
}

func (p *failerPort) FailInterruptedStart(ctx context.Context, id int64) error {
	p.callsMu.Lock()
	p.calls = append(p.calls, id)
	p.callsMu.Unlock()
	if p.fail == nil {
		return nil
	}
	return p.fail(ctx, id)
}

func (e *earlyHubEnv) wantFailed(p *failerPort, want ...int64) {
	e.t.Helper()
	p.callsMu.Lock()
	defer p.callsMu.Unlock()
	if !slices.Equal(p.calls, want) {
		e.t.Fatalf("starts failed at the port = %v, want %v", p.calls, want)
	}
}

// hubWith is a hub (re)start over port, settled: its marker pass has ended.
func (e *earlyHubEnv) hubWith(name string, port SessionPort, adjust func(*Deps)) {
	e.hubStarted(name, port, adjust)
	e.h.d.Running.Wait()
}

// hubStarted is hubWith whose marker pass may still run.
func (e *earlyHubEnv) hubStarted(name string, port SessionPort, adjust func(*Deps)) {
	e.told = nil // the hub before is stopped by register
	tell := e.tell(name)
	e.deps = func(d *Deps) {
		tell(d)
		d.Sessions = port
		if adjust != nil {
			adjust(d)
		}
	}
	e.h = e.register()
}

func (le *lineEnv) sidecarExec(q string, args ...any) {
	le.t.Helper()
	if err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(q, args...)
		return err
	}); err != nil {
		le.t.Fatal(err)
	}
}

func (le *lineEnv) mark(ids ...int64) {
	le.t.Helper()
	for _, id := range ids {
		le.sidecarExec(`INSERT INTO early_starts (session_id, started_at) VALUES (?, 1)`, id)
	}
}

func (le *lineEnv) wantMarkers(want ...int64) {
	le.t.Helper()
	var got []int64
	if err := le.store.ReadTx(context.Background(), func(tx *sql.Tx) error {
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
			got = append(got, id)
		}
		return rows.Err()
	}); err != nil {
		le.t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		le.t.Fatalf("markers of sessions %v, want %v", got, want)
	}
}

// earlyRelayStart is a session_start with early through the relay world's
// processor; the port starts session 42 and calls Started, whose answer goes
// to started, and Finished is left to the test.
func (rw *relayWorld) earlyRelayStart(bringForward bool, started *error) (seq uint64, early *EarlyStart) {
	rw.t.Helper()
	rw.le.setStartGrants(true, true)
	if err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET start_sessions_allowed = 1, start_sessions_granted = 1`)
		return err
	}); err != nil {
		rw.t.Fatal(err)
	}
	early = &EarlyStart{}
	rw.le.lp.startRes = StartResult{SessionID: 42, State: "starting"}
	rw.le.lp.duringStart = func(r StartRequest) {
		*early = *r.Early
		*started = r.Early.Started(42)
	}
	a := rw.phone.NewAction("session_start")
	params := startParams(rw.le.wb, "new", false, "Fix it")
	params["early"], params["bring_forward"] = true, bringForward
	for k, v := range params {
		b, err := json.Marshal(v)
		if err != nil {
			rw.t.Fatal(err)
		}
		a.Params[k] = b
	}
	return rw.send(a), early
}

func TestAnEarlyStartLeavesAMarkerAndTheSessionInTheLedger(t *testing.T) {
	rw := newRelayWorld(t)
	var started error
	seq, early := rw.earlyRelayStart(false, &started)
	restore := rw.undecidable() // the ledger as it is between Started and the answer
	if _, err := rw.proc.Pass(context.Background()); err == nil {
		t.Fatal("the answer was committed")
	}
	restore()

	if started != nil {
		t.Fatalf("Started: %v", started)
	}
	rw.le.wantMarkers(42)
	if phase, _ := rw.ledger(seq); phase != state.PhaseBegun {
		t.Fatalf("ledger phase %s", phase)
	}
	var echo string
	if err := rw.le.store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT CAST(echo AS TEXT) FROM relay_processed WHERE phase = 'begun'`).Scan(&echo)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(echo, `"session_id":42`) {
		t.Fatalf("the begun record keeps %s", echo)
	}

	early.Finished(42, nil)
	rw.le.wantMarkers()
}

// Either half failing refuses the early answer and leaves nothing: the port
// finishes the start itself and never calls Finished.
func TestAFailedMarkerWriteRefusesTheEarlyStart(t *testing.T) {
	for name, broken := range map[string]string{
		"the marker":        `CREATE TRIGGER broken BEFORE INSERT ON early_starts BEGIN SELECT RAISE(ABORT, 'no marker'); END`,
		"the ledger's echo": `CREATE TRIGGER broken BEFORE UPDATE ON relay_processed WHEN NEW.phase = 'begun' BEGIN SELECT RAISE(ABORT, 'no echo'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			rw := newRelayWorld(t)
			rw.le.sidecarExec(broken)
			var started error
			seq, _ := rw.earlyRelayStart(false, &started)
			rw.settle()

			if started == nil {
				t.Fatal("Started took the start without its marker")
			}
			rw.le.wantMarkers()
			if e := rw.phone.Echoes[seq]; e.Status != wire.StatusApplied {
				t.Fatalf("echo %+v, want the synchronous start's applied", e)
			}
		})
	}
}

func TestStartRunningFailsAnInterruptedEarlyStart(t *testing.T) {
	for _, c := range []struct {
		name     string
		starting bool
		fail     func(context.Context, int64) error
		noFailer bool
		calls    []int64
		markers  []int64
		told     []string
		logs     int
	}{
		{name: "left by another process", calls: []int64{42, 43}, told: []string{"second nudge terminal_session"}},
		{name: "still starting here", starting: true, calls: []int64{43}, markers: []int64{42}, told: []string{"second nudge terminal_session"}},
		{name: "one call fails", calls: []int64{42, 43}, markers: []int64{42}, told: []string{"second nudge terminal_session"}, logs: 1,
			fail: func(_ context.Context, id int64) error {
				if id == 42 {
					return errors.New("the host did not answer")
				}
				return nil
			}},
		{name: "every call fails", calls: []int64{42, 43}, markers: []int64{42, 43}, logs: 1,
			fail: func(context.Context, int64) error { return errors.New("the host did not answer") }},
		{name: "a call panics", calls: []int64{42, 43}, markers: []int64{42, 43}, logs: 3,
			fail: func(context.Context, int64) error { panic("a secret value") }},
		{name: "a port that cannot", noFailer: true, markers: []int64{42, 43}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			e.mark(42, 43)
			logged := captureLog(t)
			port := &failerPort{linePort: e.lp, fail: c.fail}
			var sessions SessionPort = port
			if c.noFailer {
				sessions = e.lp
			}
			e.hubWith("second", sessions, func(d *Deps) {
				d.Starting = func(id int64) bool { return c.starting && id == 42 }
			})

			e.wantFailed(port, c.calls...)
			e.wantMarkers(c.markers...)
			e.wantTold(c.told...)
			if n := strings.Count(logged(), "hub handlers: "); n != c.logs || strings.Contains(logged(), "a secret value") ||
				strings.Contains(logged(), "the host did not answer") {
				t.Fatalf("logged %d lines, want %d:\n%s", n, c.logs, logged())
			}
		})
	}
}

// The hub's process stops between the session's row and the answer: the next
// one starts nothing again, names the session and fails its start.
func TestAnInterruptedEarlyStartAnswersOutcomeUnknownWithTheSession(t *testing.T) {
	rw := newRelayWorld(t)
	var started error
	seq, _ := rw.earlyRelayStart(true, &started)
	restore := rw.undecidable()
	if _, err := rw.proc.Pass(context.Background()); err == nil || started != nil {
		t.Fatalf("pass: %v, Started: %v", err, started)
	}
	restore()
	port := &failerPort{linePort: rw.le.lp}
	rw.h.d.Sessions = port

	rw.restarted()
	rw.settle()

	e := rw.phone.Echoes[seq]
	if e.Status != wire.StatusFailed || e.Reason == nil || *e.Reason != reasonOutcomeUnknown || string(e.Result["session_id"]) != "42" {
		t.Fatalf("echo %+v, want outcome_unknown with session 42", e)
	}
	if !slices.Equal(port.calls, []int64{42}) || len(rw.le.lp.startCalls()) != 1 {
		t.Fatalf("failed starts %v, %d starts", port.calls, len(rw.le.lp.startCalls()))
	}
	rw.le.wantMarkers()
}

// The row comes after the handler's deadline (a slow checkout of the target's
// folder): held, then the late applied, whose clean-up of running_actions
// leaves the marker to Finished. The session is brought forward once.
func TestALateStartKeepsItsMarkerUntilFinished(t *testing.T) {
	rw := newRelayWorld(t)
	rw.h.d.Timeout = 50 * time.Millisecond
	var forwards []string
	rw.h.StopRunning()
	rw.h.d.BringForward = func(wb, id int64) { forwards = append(forwards, fmt.Sprintf("%d/%d", wb-rw.le.wb, id)) }
	rw.h.StartRunning()
	release := rw.le.lp.blockStarts()
	var started error
	seq, early := rw.earlyRelayStart(true, &started)

	rw.settle()
	if e := rw.phone.Echoes[seq]; e.Status != wire.StatusHeld {
		t.Fatalf("echo %+v, want held", e)
	}
	rw.le.wantMarkers()

	close(release)
	rw.h.d.Running.Wait()
	rw.settle()
	e := rw.phone.Echoes[seq]
	if started != nil || e.Status != wire.StatusApplied || string(e.Result["session_id"]) != strconv.Itoa(42) {
		t.Fatalf("late echo %+v, Started: %v", e, started)
	}
	if n := rw.le.runningRows(); n != 0 {
		t.Fatalf("%d running rows after the late echo", n)
	}
	rw.le.wantMarkers(42)
	if len(forwards) != 0 {
		t.Fatalf("brought forward %v before the launch", forwards)
	}

	early.Finished(42, nil)
	rw.le.wantMarkers()
	if !slices.Equal(forwards, []string{"0/42"}) {
		t.Fatalf("brought forward %v, want once", forwards)
	}
}

// The process stops with the late answer still owed: whichever of the session
// and the running row was stored first, the next one names the session.
func TestARestartNamesTheSessionOfAHeldEarlyStart(t *testing.T) {
	for name, rowFirst := range map[string]bool{"held before the session": true, "held after the session": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rw := newRelayWorld(t)
				rw.h.d.Timeout = 50 * time.Millisecond
				var started error
				seq, _ := rw.earlyRelayStart(true, &started)
				release, stored := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock() // a Fatal must not leave the port blocked in the bubble
				if rowFirst {
					rw.le.lp.startGate = release
				} else {
					store := rw.le.lp.duringStart
					rw.le.lp.duringStart = func(r StartRequest) { store(r); close(stored); <-release }
				}
				rw.settle()
				if e := rw.phone.Echoes[seq]; e.Status != wire.StatusHeld {
					t.Fatalf("echo %+v, want held", e)
				}
				if rowFirst {
					captureLog(t)
					restore := rw.undecidable() // the late echo is not written
					unblock()
					rw.h.d.Running.Wait()
					restore()
				} else {
					<-stored
				}
				rw.le.wantMarkers(42)
				if n := rw.le.runningRows(); started != nil || n != 1 {
					t.Fatalf("Started: %v, %d running rows before the restart", started, n)
				}

				rw.restarted()
				rw.settle()

				e := rw.phone.Echoes[seq]
				if e.Status != wire.StatusFailed || e.Reason == nil || *e.Reason != reasonOutcomeUnknown || string(e.Result["session_id"]) != "42" {
					t.Fatalf("echo %+v, want outcome_unknown with session 42", e)
				}
				if n, starts := rw.le.runningRows(), len(rw.le.lp.startCalls()); n != 0 || starts != 1 {
					t.Fatalf("%d running rows, %d starts after the restart", n, starts)
				}
				if !rowFirst {
					unblock()
					rw.h.d.Running.Wait()
				}
			})
		})
	}
}

// The running row cannot be stored at the deadline, or no hub writes late
// echoes: the phone is answered
// outcome_unknown, with the session to check once Started accepted one.
func TestAnEarlyStartWhoseRunningRowIsRefusedNamesTheSession(t *testing.T) {
	for name, c := range map[string]struct {
		started, noWriter bool
		session           string
	}{"after the session": {started: true, session: "42"}, "before the session": {},
		"no late-echo writer": {started: true, noWriter: true, session: "42"}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rw := newRelayWorld(t)
				rw.h.d.Timeout = 50 * time.Millisecond
				rw.le.sidecarExec(`CREATE TRIGGER no_row BEFORE INSERT ON running_actions BEGIN SELECT RAISE(ABORT, 'no row'); END`)
				captureLog(t)
				if c.noWriter {
					rw.h.d.LateEcho = nil
				}
				var started error
				seq, _ := rw.earlyRelayStart(false, &started)
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				if c.started {
					store := rw.le.lp.duringStart
					rw.le.lp.duringStart = func(r StartRequest) { store(r); <-release }
				} else {
					rw.le.lp.startGate = release
				}

				rw.settle()

				e := rw.phone.Echoes[seq]
				if e.Status != wire.StatusFailed || e.Reason == nil || *e.Reason != reasonOutcomeUnknown ||
					string(e.Result["session_id"]) != c.session {
					t.Fatalf("echo %+v, want outcome_unknown with session %q", e, c.session)
				}
				unblock()
				synctest.Wait() // no row kept the work: Running no longer counts it
				if c.started && started != nil {
					t.Fatalf("Started: %v", started)
				}
			})
		})
	}
}

func TestFinishedAfterTheRecoveryIsNotAnError(t *testing.T) {
	e := newEarlyHubEnv(t)
	logged := captureLog(t)
	got := e.startEarly(true, false)
	port := &failerPort{linePort: e.lp}
	e.hubWith("second", port, nil) // Starting says no: the pass takes it
	e.wantFailed(port, 42)
	e.wantMarkers()
	e.wantTold("second nudge terminal_session")

	got.Finished(42, nil)

	e.wantTold("second nudge terminal_session")
	if logged() != "" {
		t.Fatalf("logged %q", logged())
	}
}

// A start that ended while no hub was attached is settled as it ended by the
// next one, not failed as an interrupted one.
func TestAFinishWithNoHubLeavesTheMarkerForTheNextStart(t *testing.T) {
	const nudge, forward = "second nudge terminal_session", "second forward 0/42"
	for _, c := range []struct {
		name         string
		bringForward bool
		err          error
		told         []string
	}{
		{name: "to bring forward", bringForward: true, told: []string{nudge, forward}},
		{name: "in the background", told: []string{nudge}},
		{name: "failed", bringForward: true, err: errors.New("the worktree was not made"), told: []string{nudge}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			got := e.startEarly(true, c.bringForward)
			e.h.StopRunning()

			got.Finished(42, c.err)
			e.wantTold()
			e.wantMarkers(42)

			port := &failerPort{linePort: e.lp}
			e.hubWith("second", port, nil)
			e.wantFailed(port)
			e.wantMarkers()
			e.wantTold(c.told...)

			// Paid once.
			e.hubWith("third", port, nil)
			e.wantTold()
		})
	}
}

// A marker that could not be deleted still belongs to an ended start: no pass
// fails it, and the next hub deletes it.
func TestAFinishWhoseMarkerStaysIsPaidByTheNextHub(t *testing.T) {
	e := newEarlyHubEnv(t)
	logged := captureLog(t)
	got := e.startEarly(true, true)
	e.sidecarExec(`CREATE TRIGGER kept BEFORE DELETE ON early_starts BEGIN SELECT RAISE(ABORT, 'kept'); END`)

	got.Finished(42, nil)
	e.wantTold(nudgedFirst, forwardFirst)
	port := &failerPort{linePort: e.lp}
	e.hubWith("second", port, nil)
	e.wantFailed(port)
	e.wantMarkers(42)
	if n := strings.Count(logged(), "\n"); n != 2 {
		t.Fatalf("logged %q, want one line at each try", logged())
	}

	e.sidecarExec(`DROP TRIGGER kept`)
	e.hubWith("third", port, nil)
	e.wantFailed(port)
	e.wantMarkers()
	e.wantTold("third nudge terminal_session")
}

// attached is the hub the early starts end through now.
func (e *earlyHubEnv) attached() *earlyHub {
	e.t.Helper()
	s := e.h.d.Running
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.early == nil {
		e.t.Fatal("no hub is attached")
	}
	return s.early
}

// The hub stops while it deletes the marker: it is told nothing, and the next
// one deletes the marker, publishes the session and brings it forward.
func TestAFinishCaughtByAHubsStopEndsThroughTheNextHub(t *testing.T) {
	e := newEarlyHubEnv(t)
	got := e.startEarly(true, true)
	e.attached().forgetting = func(context.Context) { e.h.StopRunning() }

	got.Finished(42, nil)
	e.wantTold()
	e.wantMarkers(42)

	port := &failerPort{linePort: e.lp}
	e.hubWith("second", port, nil)
	e.wantFailed(port)
	e.wantMarkers()
	e.wantTold("second nudge terminal_session", "second forward 0/42")
}

// A goroutine that took an entry without a forward, caught by a hub change,
// ends after the one that put the forward back: the forward stays owed.
func TestAnOwedForwardOutlivesALateEndWithoutOne(t *testing.T) {
	for name, late := range map[string]func(s *Running, stopped *earlyHub){
		"with no hub": func(s *Running, _ *earlyHub) { s.earlyEnded(42, nil) },
		"its delete succeeded": func(s *Running, stopped *earlyHub) {
			if !s.endThrough(context.Background(), stopped, 42, nil) {
				panic("the delete failed")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			got := e.startEarly(true, true)
			stopped := e.attached()
			e.h.StopRunning()
			got.Finished(42, nil) // owes the forward
			late(e.h.d.Running, stopped)
			e.told = nil

			e.hubWith("third", &failerPort{linePort: e.lp}, nil)
			e.wantMarkers()
			e.wantTold("third nudge terminal_session", "third forward 0/42")
			e.hubWith("fourth", &failerPort{linePort: e.lp}, nil)
			e.wantTold()
		})
	}
}

// The hub stops after its pass removed a marker and before it published: no
// marker is left to make the next pass nudge, so the nudge is owed to it.
func TestAStopAfterTheMarkerPassRemovedOneOwesTheNudge(t *testing.T) {
	e := newEarlyHubEnv(t)
	logged := captureLog(t)
	e.mark(42, 43)
	// e.h is being assigned while the pass runs; any hub's handle detaches the
	// one attached to the shared Running.
	first := e.h
	port := &failerPort{linePort: e.lp, fail: func(ctx context.Context, id int64) error {
		if id == 42 {
			return nil
		}
		first.StopRunning()
		return ctx.Err()
	}}
	e.hubWith("second", port, nil)
	e.wantFailed(port, 42, 43)
	e.wantMarkers(43)
	e.wantTold()

	// 43 stays unsettled, so only the owed nudge is left to tell.
	next := &failerPort{linePort: e.lp, fail: func(context.Context, int64) error { return errors.New("not yet") }}
	e.hubWith("third", next, nil)
	e.wantFailed(next, 43)
	e.wantTold("third nudge terminal_session")
	if n := strings.Count(logged(), "\n"); n != 1 {
		t.Fatalf("logged %q, want one line", logged())
	}
}

// The pass's one bound covers the owed ends too.
func TestThePassPaysWhatIsOwedUnderItsOwnBound(t *testing.T) {
	e := newEarlyHubEnv(t)
	s, hub := e.h.d.Running, e.attached()
	s.mu.Lock()
	s.owed[42] = nil
	s.mu.Unlock()
	pass, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ended error
	hub.forgetting = func(ctx context.Context) { cancel(); ended = ctx.Err() }
	captureLog(t)
	s.payOwed(pass, hub)
	if !errors.Is(ended, context.Canceled) {
		t.Fatalf("the delete's context outlived the pass's: %v", ended)
	}
}

func TestTheMarkerPassDoesNotHoldTheHubsStart(t *testing.T) {
	t.Run("a stop cancels it", func(t *testing.T) {
		e := newEarlyHubEnv(t)
		e.mark(42, 43)
		called, ended := make(chan struct{}), make(chan error, 1)
		port := &failerPort{linePort: e.lp, fail: func(ctx context.Context, _ int64) error {
			close(called)
			<-ctx.Done()
			ended <- ctx.Err()
			return nil // done after all: too late for the stopped hub
		}}
		e.hubStarted("second", port, nil) // returns with the call under way
		<-called
		e.h.StopRunning()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Fatalf("the call's context ended with %v", err)
		}
		e.h.d.Running.Wait()
		e.wantFailed(port, 42)
		e.wantMarkers(42, 43)
		e.wantTold()
	})
	t.Run("one bound for the pass", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			e.mark(42, 43)
			logged := captureLog(t)
			port := &failerPort{linePort: e.lp, fail: func(ctx context.Context, _ int64) error {
				<-ctx.Done()
				return ctx.Err()
			}}
			begun := time.Now()
			e.hubWith("second", port, nil)
			if took := time.Since(begun); took != actions.LateEchoWriteTimeout {
				t.Fatalf("the pass took %v", took)
			}
			e.wantFailed(port, 42)
			e.wantMarkers(42, 43)
			if n := strings.Count(logged(), "\n"); n != 1 {
				t.Fatalf("logged %q, want one line", logged())
			}
			e.h.StopRunning()
		})
	})
	for name, prepare := range map[string]func(*earlyHubEnv) func(*Deps){
		"no late echoes": func(*earlyHubEnv) func(*Deps) { return func(d *Deps) { d.LateEcho = nil } },
		"running actions unreadable": func(e *earlyHubEnv) func(*Deps) {
			e.sidecarExec(`ALTER TABLE running_actions RENAME TO running_actions_gone`)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			captureLog(t)
			e.mark(42)
			port := &failerPort{linePort: e.lp}
			e.hubWith("second", port, prepare(e))
			e.wantFailed(port, 42)
			e.wantMarkers()
		})
	}
}

// An end that left no reason on the row is not an ended start: its marker goes
// only once the port has settled the row, as at a hub's start.
func TestAnUnsettledFinishKeepsTheMarkerForTheRecovery(t *testing.T) {
	unsettled := fmt.Errorf("%w: the write failed", ErrStartNotSettled)
	for _, c := range []struct {
		name     string
		fail     func(context.Context, int64) error
		starting bool
		calls    []int64
		markers  []int64
	}{
		{name: "settled at once", calls: []int64{42}},
		{name: "not settled again", calls: []int64{42}, markers: []int64{42},
			fail: func(context.Context, int64) error { return errors.New("the write failed") }},
		{name: "still starting", starting: true, markers: []int64{42}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			captureLog(t)
			port := &failerPort{linePort: e.lp, fail: c.fail}
			e.hubWith("first", port, func(d *Deps) { d.Starting = func(int64) bool { return c.starting } })
			e.startEarly(true, true).Finished(42, unsettled)
			e.wantFailed(port, c.calls...)
			e.wantMarkers(c.markers...)
			e.wantTold(nudgedFirst)

			if len(c.markers) != 0 {
				next := &failerPort{linePort: e.lp}
				e.hubWith("second", next, nil)
				e.wantFailed(next, 42)
				e.wantMarkers()
			}
		})
	}
	t.Run("with no hub", func(t *testing.T) {
		e := newEarlyHubEnv(t)
		got := e.startEarly(true, true)
		e.h.StopRunning()
		got.Finished(42, unsettled)
		e.wantMarkers(42)
		port := &failerPort{linePort: e.lp}
		e.hubWith("second", port, nil)
		e.wantFailed(port, 42)
		e.wantMarkers()
		e.wantTold("second nudge terminal_session")
	})
	t.Run("a hub change meanwhile", func(t *testing.T) {
		e := newEarlyHubEnv(t)
		port := &failerPort{linePort: e.lp}
		next := &failerPort{linePort: e.lp}
		port.fail = func(ctx context.Context, _ int64) error {
			e.h.StopRunning()
			return ctx.Err()
		}
		e.hubWith("first", port, nil)
		e.startEarly(true, true).Finished(42, unsettled)
		e.wantFailed(port, 42)
		e.wantMarkers(42)
		e.wantTold()
		e.hubWith("second", next, nil)
		e.wantFailed(next, 42)
		e.wantMarkers()
	})
	// The hub is detached between the marker's delete and the nudge: no marker
	// is left to make a pass publish the row, so the nudge itself goes on.
	for name, nextAttached := range map[string]bool{"settled as the hub stops": false, "settled as the hubs change": true} {
		t.Run(name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			port := &failerPort{linePort: e.lp}
			e.hubWith("first", port, nil)
			s, hub := e.h.d.Running, e.attached()
			defer hub.cancel()
			gone, cancel := context.WithCancel(context.Background())
			cancel()
			port.fail = func(context.Context, int64) error {
				// Only the delete's own context still lives.
				s.mu.Lock()
				defer s.mu.Unlock()
				hub.ctx, s.early = gone, nil
				if nextAttached {
					s.early = &earlyHub{ctx: context.Background(), cancel: func() {},
						nudge: func() { e.told = append(e.told, "next nudge") }}
				}
				return nil
			}
			e.startEarly(true, true).Finished(42, unsettled)
			e.wantMarkers()
			if nextAttached {
				e.wantTold("next nudge")
				return
			}
			e.wantTold()
			next := &failerPort{linePort: e.lp}
			e.hubWith("second", next, nil)
			e.wantFailed(next)
			e.wantTold("second nudge terminal_session")
		})
	}
	// A reopened session has no marker: its row's reason is not this start's.
	t.Run("reopened", func(t *testing.T) {
		e := newEarlyHubEnv(t)
		port := &failerPort{linePort: e.lp}
		e.hubWith("first", port, nil)
		e.startEarly(false, false).Finished(42, unsettled)
		e.wantFailed(port)
		e.wantTold(nudgedFirst)
	})
}
