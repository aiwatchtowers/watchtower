package automations_test

import (
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// TestAOHRunningRunStopsWhenTheLeaseLeaves (spec §6.1 fencing, Task 21): a
// personal run running when this host loses the writer lease, or holds it
// under another epoch, stops like a daemon stop with no terminal write: its
// row stays running for the holder. The poll that sees the new epoch sweeps
// before it stops the run, so the run's own row is not swept while it is
// still live; the next poll holding the lease ends it interrupted.
func TestAOHRunningRunStopsWhenTheLeaseLeaves(t *testing.T) {
	for _, c := range []struct {
		name string
		move func(*epochLease)
	}{
		{"lease lost", func(l *epochLease) { l.held.Store(false) }},
		{"epoch moved", func(l *epochLease) { l.epoch.Store(2) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			gen := newBlockingGen()
			lease := newEpochLease(1)
			f := newExFixture(t, exOpts{gen: gen, lease: lease.probe})
			id := f.enqueue(t, f.seed(t, "digest", `llm("x"); return 1`, false), db.TriggerManual)
			f.stepNoWait(t, 1)
			gen.waitEntered(t)

			c.move(lease)
			f.step(t, 0)
			r := f.wantRun(t, id, db.RunRunning, "")
			if r.FinishedAt != nil || r.Error != "" {
				t.Fatalf("run = finished %v, error %q; want no terminal write", r.FinishedAt, r.Error)
			}
			mustContain(t, "log", f.logs.String(), "the writer lease moved while it ran")

			lease.held.Store(true)
			lease.epoch.Store(3)
			f.step(t, 0)
			f.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
		})
	}
}

// TestAOHWorkbenchRunNeverStoppedByTheLease: a workbench recipe's run is
// never journalled, so neither a lost lease nor a new epoch stops it.
func TestAOHWorkbenchRunNeverStoppedByTheLease(t *testing.T) {
	gen := newBlockingGen()
	lease := newEpochLease(1)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newExFixture(t, exOpts{gen: gen, lease: lease.probe,
		backends: func(_ *exFixture, b *automations.Backends) { b.Workbench = folderWB(folder) }})
	wb, err := f.d.CreateWorkbench("acme-bench", folder)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkbenchRecipe(t, folder, "bench", "---\nname: Bench\ntrigger:\n  manual: true\npermissions:\n  - llm:light\n---\nA bench recipe.\n\n```js\nllm(\"x\"); return 1\n```\n")
	rescanWorkbench(t, f.ix, wb, folder)
	bench := workbenchRow(t, f.d, wb, "bench")
	if err := f.d.ConfirmAutomation(bench.ID, db.AutomationSeen{ApprovalHash: bench.ApprovalHash, ContentHash: bench.ContentHash}, db.NoPushBase, exStart); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetAutomationEnabled(bench.ID, true, exStart); err != nil {
		t.Fatal(err)
	}
	bench = workbenchRow(t, f.d, wb, "bench")
	id := f.enqueue(t, bench, db.TriggerSchedule)
	f.stepNoWait(t, 1)
	gen.waitEntered(t)
	lease.epoch.Store(2)
	f.stepNoWait(t, 0)
	lease.held.Store(false)
	f.stepNoWait(t, 0)
	close(gen.release)
	f.e.Wait()
	f.wantRun(t, id, db.RunSucceeded, "")
}

// TestAOHScheduledWorkbenchWaitStaysOnNewEpoch: a workbench recipe's
// scheduled run (not one the owner started, so not local) waiting while the
// lease moves to another epoch stays in its wait — the epoch leave is for
// journalled runs only, and the sweep of the new epoch never touches a
// workbench run — and resumes when ready.
func TestAOHScheduledWorkbenchWaitStaysOnNewEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ready atomic.Bool
		lease := newEpochLease(1)
		folder, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		f := newExFixture(t, exOpts{lease: lease.probe,
			modules:  func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} },
			backends: func(_ *exFixture, b *automations.Backends) { b.Workbench = folderWB(folder) }})
		id := f.enqueue(t, seedWorkbenchScript(t, f, folder, "bench", "waitFor(); return 1"), db.TriggerSchedule)
		f.stepNoWait(t, 1)
		f.waitStatus(t, id, db.RunWaiting)

		lease.epoch.Store(2)
		f.stepNoWait(t, 0)
		f.e.Wake()
		f.waitStatus(t, id, db.RunWaiting)
		ready.Store(true)
		f.e.Wake()
		f.e.Wait()
		f.wantRun(t, id, db.RunSucceeded, "")
	})
}

// TestAOHLiveWaitNeverResumedTwice: a run this executor has in flight in a
// wait is never claimed by the resume pass, even with resume_pending set
// (a sweep that raced its claim): one goroutine per run.
func TestAOHLiveWaitNeverResumedTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ready atomic.Bool
		lease := newEpochLease(1)
		f := newExFixture(t, exOpts{lease: lease.probe,
			modules: func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} }})
		id := f.enqueue(t, f.seed(t, "ask", "waitFor(); return 1", false), db.TriggerManual)
		f.stepNoWait(t, 1)
		f.waitStatus(t, id, db.RunWaiting)
		if _, err := f.d.Exec(`UPDATE automation_runs SET resume_pending = 1 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		f.stepNoWait(t, 0)
		if ok, err := f.d.CancelAutomationRun(id, f.clock.Now()); err != nil || !ok {
			t.Fatalf("cancel = (%v, %v)", ok, err)
		}
		f.e.Wake()
		f.e.Wait()
		f.wantRun(t, id, db.RunCancelled, db.ErrKindCancelled)
	})
}

// TestAOHResumePassLeavesMacOnlyRunsOnTheAlwaysOnHost: on the always-on
// host the resume pass never claims a kept run of a slack:live or workbench
// recipe; it stays waiting with resume_pending for the Mac.
func TestAOHResumePassLeavesMacOnlyRunsOnTheAlwaysOnHost(t *testing.T) {
	lease := newEpochLease(0) // no epoch change: no sweep in this poll
	lease.aoh.Store(true)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newExFixture(t, exOpts{lease: lease.probe,
		backends: func(_ *exFixture, b *automations.Backends) { b.Workbench = folderWB(folder) }})
	var kept []int64
	for _, a := range []db.Automation{
		f.seedText(t, "live", liveRecipe(`return 1`), false),
		seedWorkbenchRecipe(t, f, folder, "bench"),
	} {
		id := f.enqueue(t, a, db.TriggerManual)
		if ok, err := f.d.ClaimAutomationRun(id, a.ApprovalHash, a.RecipeText, 50000, 5, f.clock.Now()); err != nil || !ok {
			t.Fatalf("claim %d = (%v, %v)", id, ok, err)
		}
		if _, err := f.d.Exec(`UPDATE automation_runs SET status = 'waiting', waiting_reason = 'approval', resume_pending = 1 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, id)
	}
	f.step(t, 0)
	for _, id := range kept {
		if r := f.wantRun(t, id, db.RunWaiting, ""); !r.ResumePending {
			t.Fatalf("run %d lost resume_pending; want it kept for the Mac", id)
		}
	}
}

// TestAOHFailedSweepIsRetried: a sweep of the journalled runs that fails
// is run again at the next poll, not dropped.
func TestAOHFailedSweepIsRetried(t *testing.T) {
	lease := newEpochLease(0)
	f := newExFixture(t, exOpts{lease: lease.probe})
	a := f.seed(t, "digest", `return 1`, false)
	id := f.enqueue(t, a, db.TriggerManual)
	if ok, err := f.d.ClaimAutomationRun(id, a.ApprovalHash, a.RecipeText, 50000, 5, f.clock.Now()); err != nil || !ok {
		t.Fatalf("claim = (%v, %v)", ok, err)
	}
	automations.SetExecutorOthersUnswept(f.e)
	if _, err := f.d.Exec(`CREATE TRIGGER fail_sweep BEFORE UPDATE ON automation_runs BEGIN SELECT RAISE(ABORT, 'sweep refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Step(t.Context()); err == nil {
		t.Fatal("Step with a failing sweep succeeded; want its error")
	}
	if _, err := f.d.Exec(`DROP TRIGGER fail_sweep`); err != nil {
		t.Fatal(err)
	}
	f.step(t, 0)
	f.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
}
