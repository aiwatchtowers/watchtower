package automations_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dop251/goja"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// leaseMoveModule defines moveLease(): it runs move, the lease leaving
// between the script's last call and its finish.
func leaseMoveModule(move func()) automations.Module {
	return exModule{name: "lease", fns: map[string]automations.SDKFunc{
		"moveLease": func(*automations.Env, goja.FunctionCall, *goja.Runtime) (any, error) {
			move()
			return nil, nil
		},
	}}
}

// wantNothingCommitted checks a's state and outputs are still empty.
func wantNothingCommitted(t *testing.T, f *exFixture, a db.Automation) {
	t.Helper()
	if s, err := f.d.GetAutomationState(a.ID); err != nil || string(s) != "{}" {
		t.Errorf("state = %s, %v; want {} (nothing committed)", s, err)
	}
	if outs, err := f.d.ListAutomationOutputs("", 0); err != nil || len(outs) != 0 {
		t.Errorf("outputs = %d, %v; want none", len(outs), err)
	}
}

// TestAOHFinishFencedWhenTheLeaseMovesAfterTheScript (spec §6.1 fencing,
// Task 21): the lease leaves after the script's last call and before its
// finish — no poll in between, so fenceLive never saw it. The finish asks
// the lease once more and writes nothing: no end, no state, no output, no
// retry and no fallback end. The holder ends the row (the next poll holding
// the lease sweeps it). "in the transaction": the probe still says held,
// the snapshot asked under the write lock (LeaseNow) says moved.
func TestAOHFinishFencedWhenTheLeaseMovesAfterTheScript(t *testing.T) {
	for _, c := range []struct {
		name string
		move func(l, now *epochLease)
	}{
		{name: "lease lost", move: func(l, now *epochLease) { l.held.Store(false); now.held.Store(false) }},
		{name: "epoch moved", move: func(l, now *epochLease) { l.epoch.Store(2); now.epoch.Store(2) }},
		{name: "in the transaction", move: func(_, now *epochLease) { now.epoch.Store(2) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			lease, now := newEpochLease(1), newEpochLease(1)
			f := newExFixture(t, exOpts{lease: lease.probe, leaseNow: now.probe,
				modules: func(*exFixture) []automations.Module {
					return []automations.Module{leaseMoveModule(func() { c.move(lease, now) })}
				}})
			a := f.seed(t, "digest", `state.set("k", 1); output.inbox({title: "t", body: "b"}); moveLease(); return 1`, false)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			r := f.wantRun(t, id, db.RunRunning, "")
			if r.FinishedAt != nil || r.Error != "" || r.ActiveMS != 0 {
				t.Fatalf("run = finished %v, error %q, active_ms %d; want no write", r.FinishedAt, r.Error, r.ActiveMS)
			}
			wantNothingCommitted(t, f, a)
			mustContain(t, "log", f.logs.String(), "the writer lease moved before its end")
			mustNotContain(t, "log", f.logs.String(), "attempt 1")

			lease.held.Store(true)
			lease.epoch.Store(3)
			now.held.Store(true)
			now.epoch.Store(3)
			f.step(t, 0)
			f.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
			wantNothingCommitted(t, f, a)
		})
	}
}

// TestAOHParkedWaitEndedByTheHolderWritesNothing (Task 21): a personal run
// waits while this host loses the lease, and the holder ends its row. The
// wait sees the end (a cancel) and the run leaves with no write at all —
// not even the active time it measured here (AddAutomationRunUsage). With
// the lease still held the measured time is recorded on the ended row, as
// before.
func TestAOHParkedWaitEndedByTheHolderWritesNothing(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := map[bool]string{false: "lease lost", true: "lease held"}[held]
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var ready atomic.Bool
				lease := newEpochLease(1)
				f := newExFixture(t, exOpts{lease: lease.probe,
					modules: func(f *exFixture) []automations.Module {
						return []automations.Module{waitModule(&ready), tickModule(f)}
					}})
				id := f.enqueue(t, f.seed(t, "ask", "tick(); waitFor(); return 1", false), db.TriggerManual)
				f.stepNoWait(t, 1)
				f.waitStatus(t, id, db.RunWaiting)

				lease.held.Store(held)
				if err := f.d.FinishAutomationRun(id, db.RunFinish{Status: db.RunFailed, ErrorKind: db.ErrKindInterrupted,
					Error: "ended by the holder", Now: f.clock.Now()}, nil); err != nil {
					t.Fatal(err)
				}
				f.e.Wake()
				f.e.Wait()
				r := f.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
				if r.Error != "ended by the holder" {
					t.Errorf("error = %q; want the holder's end kept", r.Error)
				}
				if held && r.ActiveMS < time.Minute.Milliseconds() {
					t.Errorf("held: active_ms = %d; want the measured minute recorded", r.ActiveMS)
				}
				if !held && r.ActiveMS != 0 {
					t.Errorf("lease lost: active_ms = %d; want 0 (no write without the lease)", r.ActiveMS)
				}
			})
		})
	}
}

// tickModule defines tick(): the fake clock moves a minute, active time the
// run measures.
func tickModule(f *exFixture) automations.Module {
	return exModule{name: "tick", fns: map[string]automations.SDKFunc{
		"tick": func(*automations.Env, goja.FunctionCall, *goja.Runtime) (any, error) {
			f.clock.Advance(time.Minute)
			return nil, nil
		},
	}}
}

// TestAOHFenceRefusedFinishSweptWhenTheLeaseReturnsAtTheSameEpoch (Task 21
// fix round 3, F1): the lease is lost only briefly around a run's finish
// (a format block, a voided pending, a sleep's slack) and comes back under
// the same epoch. The fence refused the finish, so the row is still
// running; the next poll holding the lease ends it interrupted and frees
// its slot, so a second queued run starts (MaxConcurrent 1). Both refusal
// paths: the probe before the write, and the in-transaction snapshot.
func TestAOHFenceRefusedFinishSweptWhenTheLeaseReturnsAtTheSameEpoch(t *testing.T) {
	for _, c := range []struct {
		name string
		move func(l, now *epochLease)
	}{
		{name: "probe", move: func(l, now *epochLease) { l.held.Store(false); now.held.Store(false) }},
		{name: "in the transaction", move: func(_, now *epochLease) { now.held.Store(false) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			lease, now := newEpochLease(1), newEpochLease(1)
			f := newExFixture(t, exOpts{lease: lease.probe, leaseNow: now.probe, maxConcurrent: 1,
				modules: func(*exFixture) []automations.Module {
					return []automations.Module{leaseMoveModule(func() { c.move(lease, now) })}
				}})
			a := f.seed(t, "digest", `moveLease(); return 1`, false)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			f.wantRun(t, id, db.RunRunning, "")

			lease.held.Store(true)
			now.held.Store(true)
			b := f.seed(t, "other", `return 2`, false)
			next := f.enqueue(t, b, db.TriggerManual)
			f.step(t, 1)
			f.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
			f.wantRun(t, next, db.RunSucceeded, "")
		})
	}
}

// TestAOHEndedRunsActiveTimeNotRecordedWhenTheLeaseLapsesAfterTheFence
// (Task 21 fix round 3, F4): the finish passes both fences (the probe and
// the in-transaction snapshot), but the row was ended meanwhile (a cancel
// by the holder: ErrRunNotActive), and the lease lapses right after the
// in-transaction check. The active time measured here is not added to the
// ended row: without the lease this host writes no journalled row. With the
// lease kept it is added, as before.
func TestAOHEndedRunsActiveTimeNotRecordedWhenTheLeaseLapsesAfterTheFence(t *testing.T) {
	for _, lapse := range []bool{true, false} {
		name := map[bool]string{true: "lease lapses", false: "lease kept"}[lapse]
		t.Run(name, func(t *testing.T) {
			lease := newEpochLease(1)
			leaseNow := func() automations.HostLease {
				l := lease.probe()
				if lapse {
					lease.held.Store(false) // lapses just after this in-transaction check
				}
				return l
			}
			f := newExFixture(t, exOpts{lease: lease.probe, leaseNow: leaseNow,
				modules: func(f *exFixture) []automations.Module {
					endSelf := exModule{name: "end", fns: map[string]automations.SDKFunc{
						"endSelf": func(env *automations.Env, _ goja.FunctionCall, _ *goja.Runtime) (any, error) {
							return nil, f.d.FinishAutomationRun(env.Run.ID, db.RunFinish{Status: db.RunCancelled,
								ErrorKind: db.ErrKindCancelled, Error: "cancelled by the holder", Now: f.clock.Now()}, nil)
						},
					}}
					return []automations.Module{tickModule(f), endSelf}
				}})
			id := f.enqueue(t, f.seed(t, "digest", `tick(); endSelf(); return 1`, false), db.TriggerManual)
			f.step(t, 1)
			r := f.wantRun(t, id, db.RunCancelled, db.ErrKindCancelled)
			if lapse && r.ActiveMS != 0 {
				t.Errorf("active_ms = %d; want 0 (no write once the lease lapsed)", r.ActiveMS)
			}
			if !lapse && r.ActiveMS < time.Minute.Milliseconds() {
				t.Errorf("active_ms = %d; want the measured minute recorded", r.ActiveMS)
			}
		})
	}
}
