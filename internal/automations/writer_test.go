package automations_test

import (
	"errors"
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// seedWorkbenchRecipe indexes, confirms and enables a manual workbench
// recipe returning 1 in a new workbench bound to folder.
func seedWorkbenchRecipe(t *testing.T, f *exFixture, folder, slug string) db.Automation {
	t.Helper()
	return seedWorkbenchScript(t, f, folder, slug, "return 1")
}

// seedWorkbenchScript is seedWorkbenchRecipe running script.
func seedWorkbenchScript(t *testing.T, f *exFixture, folder, slug, script string) db.Automation {
	t.Helper()
	wb, err := f.d.CreateWorkbench("acme-"+slug, folder)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkbenchRecipe(t, folder, slug, "---\nname: Bench "+slug+"\ntrigger:\n  manual: true\n---\nA bench recipe.\n\n```js\n"+script+"\n```\n")
	rescanWorkbench(t, f.ix, wb, folder)
	a := workbenchRow(t, f.d, wb, slug)
	if err := f.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, exStart); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetAutomationEnabled(a.ID, true, exStart); err != nil {
		t.Fatal(err)
	}
	return workbenchRow(t, f.d, wb, slug)
}

// writerFixture is an executor fixture whose writer probe is held, with a
// workbench folder for its workbench recipes.
func writerFixture(t *testing.T, held *atomic.Bool) (*exFixture, string) {
	t.Helper()
	return writerFixtureMax(t, held, 0)
}

// writerFixtureMax is writerFixture with MaxConcurrent max (0 = default).
func writerFixtureMax(t *testing.T, held *atomic.Bool, maxConcurrent int) (*exFixture, string) {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newExFixture(t, exOpts{writer: held.Load, maxConcurrent: maxConcurrent, backends: func(_ *exFixture, b *automations.Backends) {
		b.Workbench = folderWB(folder)
	}})
	return f, folder
}

// TestExecutor_WithoutWriterLeaseOnlyWorkbenchOwnerRuns (AOH spec §6.1):
// on a host without the writer lease Step runs a workbench recipe's
// manual, button and reply runs (local, never journalled) and touches no
// other run — a personal run stays queued (not refused, not cancelled
// even when its recipe cannot run), and a workbench recipe's scheduled or
// event run waits too. Held again, it claims them all. Each change of the
// lease logs once.
func TestExecutor_WithoutWriterLeaseOnlyWorkbenchOwnerRuns(t *testing.T) {
	var held atomic.Bool
	f, folder := writerFixture(t, &held)
	personal := f.enqueue(t, f.seed(t, "digest", `return 1`, false), db.TriggerManual)
	unconfirmed := f.enqueue(t, f.seed(t, "draft", `return 1`, true), db.TriggerManual)
	bench := seedWorkbenchRecipe(t, f, folder, "build")
	manual := f.enqueue(t, bench, db.TriggerManual)

	f.step(t, 1)
	f.wantRun(t, manual, db.RunSucceeded, "")
	button := f.enqueue(t, bench, db.TriggerButton)
	f.step(t, 1)
	f.wantRun(t, button, db.RunSucceeded, "")
	// A reply run is claimed too (this recipe lacks inbox:reply, so it then
	// fails on its permission: the point is that it ran).
	reply := f.enqueue(t, bench, db.TriggerReply)
	f.step(t, 1)
	if r := f.run(t, reply); r.Status == db.RunQueued || r.StartedAt == nil {
		t.Fatalf("reply run = %s, started %v; want claimed", r.Status, r.StartedAt)
	}
	scheduled := f.enqueue(t, bench, db.TriggerSchedule)
	f.step(t, 0)
	f.wantRun(t, scheduled, db.RunQueued, "")
	f.wantRun(t, personal, db.RunQueued, "")
	f.wantRun(t, unconfirmed, db.RunQueued, "")
	if n := strings.Count(f.logs.String(), "does not hold the writer lease; the executor waits"); n != 1 {
		t.Fatalf("no-lease logged %d times over the polls; want once:\n%s", n, f.logs.String())
	}

	held.Store(true)
	f.step(t, 2)
	f.wantRun(t, personal, db.RunSucceeded, "")
	f.wantRun(t, scheduled, db.RunSucceeded, "")
	f.wantRun(t, unconfirmed, db.RunCancelled, db.ErrKindNotRunnable)
	mustContain(t, "log", f.logs.String(), "writes allowed again (the writer lease is held, or the link is gone); the executor runs again")
}

// TestExecutor_StartSweepWithoutWriterLease (AOH spec §6.1, AUTO-08): an
// executor starting without the writer lease ends only the workbench runs
// a previous daemon left running; the other runs (journalled rows) are
// ended at its first poll holding the lease, before any claim, and only
// then.
func TestExecutor_StartSweepWithoutWriterLease(t *testing.T) {
	var held atomic.Bool
	f, folder := writerFixture(t, &held)
	a := f.seed(t, "digest", `return 1`, false)
	bench := seedWorkbenchRecipe(t, f, folder, "build")
	claim := func(a db.Automation) int64 {
		id := f.enqueue(t, a, db.TriggerManual)
		if ok, err := f.d.ClaimAutomationRun(id, a.ApprovalHash, a.RecipeText, 50000, 5, f.clock.Now()); err != nil || !ok {
			t.Fatalf("claim %d = (%v, %v)", id, ok, err)
		}
		return id
	}
	personal, local := claim(a), claim(bench)

	if !automations.ExecutorMarkInterrupted(t.Context(), f.e) {
		t.Fatal("the start sweep did not finish")
	}
	f.wantRun(t, local, db.RunFailed, db.ErrKindInterrupted)
	f.wantRun(t, personal, db.RunRunning, "")
	f.step(t, 0)
	f.wantRun(t, personal, db.RunRunning, "")

	held.Store(true)
	f.step(t, 0)
	f.wantRun(t, personal, db.RunFailed, db.ErrKindInterrupted)

	// A personal dry run whose CLI died is a journalled row too: a poll
	// without the lease leaves it, the first poll holding it ends it.
	held.Store(false)
	dry := f.enqueue(t, a, db.TriggerDryRun)
	f.claimAt(t, a, dry, exStart.Add(-10*time.Minute))
	f.step(t, 0)
	f.wantRun(t, dry, db.RunRunning, "")
	held.Store(true)
	f.step(t, 0)
	f.wantRun(t, dry, db.RunFailed, db.ErrKindInterrupted)

	// A start holding the lease sweeps everything at once and leaves no
	// sweep for later: a run claimed after it is never ended by one.
	f.restart()
	if !automations.ExecutorMarkInterrupted(t.Context(), f.e) {
		t.Fatal("the start sweep did not finish")
	}
	later := claim(a)
	f.step(t, 0)
	f.wantRun(t, later, db.RunRunning, "")
}

// TestExecutor_WithoutWriterLeaseLeftoverRunsHoldNoSlot (AOH spec §6.1):
// personal runs a previous daemon left running (journalled rows only the
// holder's first poll ends) hold no slot of a host without the lease, so a
// workbench manual run still runs with MaxConcurrent of them left over.
func TestExecutor_WithoutWriterLeaseLeftoverRunsHoldNoSlot(t *testing.T) {
	var held atomic.Bool
	f, folder := writerFixtureMax(t, &held, 2)
	for _, slug := range []string{"one", "two"} {
		a := f.seed(t, slug, `return 1`, false)
		id := f.enqueue(t, a, db.TriggerManual)
		if ok, err := f.d.ClaimAutomationRun(id, a.ApprovalHash, a.RecipeText, 50000, 5, f.clock.Now()); err != nil || !ok {
			t.Fatalf("claim %d = (%v, %v)", id, ok, err)
		}
	}
	manual := f.enqueue(t, seedWorkbenchRecipe(t, f, folder, "build"), db.TriggerManual)
	f.step(t, 1)
	f.wantRun(t, manual, db.RunSucceeded, "")
}

// TestExecutor_LeaseLostPersonalWaitNotResumed: a personal run that was
// waiting when the writer lease was lost is not resumed (its resume is a
// journalled write) and does not expire either (the expiry ends the row):
// even with the workbench cap free it stays waiting until the lease
// returns. Then a wait past its pause_timeout_hours expires (the deadline
// is checked before the resume) and one within it resumes against the
// global cap as before.
func TestExecutor_LeaseLostPersonalWaitNotResumed(t *testing.T) {
	for _, c := range []struct {
		name   string
		away   time.Duration
		status string
		kind   string
	}{
		{"overdue when the lease returns", 1000 * time.Hour, db.RunExpired, db.ErrKindExpired},
		{"within the timeout", time.Hour, db.RunSucceeded, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var held, ready atomic.Bool
				held.Store(true)
				folder, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				f := newExFixture(t, exOpts{writer: held.Load, maxConcurrent: 2,
					modules:  func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} },
					backends: func(_ *exFixture, b *automations.Backends) { b.Workbench = folderWB(folder) }})
				ask := f.enqueue(t, f.seed(t, "ask", "waitFor(); return 1", false), db.TriggerManual)
				f.stepNoWait(t, 1)
				f.waitStatus(t, ask, db.RunWaiting)
				held.Store(false)
				var left []int64
				for _, a := range []db.Automation{f.seed(t, "left", `return 1`, false), seedWorkbenchRecipe(t, f, folder, "bench")} {
					id := f.enqueue(t, a, db.TriggerManual)
					if ok, err := f.d.ClaimAutomationRun(id, a.ApprovalHash, a.RecipeText, 50000, 5, f.clock.Now()); err != nil || !ok {
						t.Fatalf("claim %d = (%v, %v)", id, ok, err)
					}
					left = append(left, id)
				}
				ready.Store(true)
				f.e.Wake()
				synctest.Wait()
				f.wantRun(t, ask, db.RunWaiting, "")
				f.clock.Advance(c.away)
				f.e.Wake()
				synctest.Wait()
				f.wantRun(t, ask, db.RunWaiting, "")

				held.Store(true)
				for _, id := range left {
					if ok, err := f.d.CancelAutomationRun(id, f.clock.Now()); err != nil || !ok {
						t.Fatalf("cancel %d = (%v, %v)", id, ok, err)
					}
				}
				f.e.Wake()
				f.e.Wait()
				f.wantRun(t, ask, c.status, c.kind)
			})
		})
	}
}

// TestExecutor_ReadyAtDeadlineResumes: on an unlinked host or one holding
// the writer lease, a wait first ready at its pause_timeout_hours with a
// free slot resumes as on main (the resume is tried before the deadline);
// only a wait parked for the lease checks the deadline first.
func TestExecutor_ReadyAtDeadlineResumes(t *testing.T) {
	held := func() bool { return true }
	for _, c := range []struct {
		name   string
		writer func() bool
	}{{"unlinked", nil}, {"lease held", held}} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var ready atomic.Bool
				f := newExFixture(t, exOpts{writer: c.writer,
					modules: func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} }})
				id := f.enqueue(t, f.seed(t, "ask", "waitFor(); return 1", false), db.TriggerManual)
				f.stepNoWait(t, 1)
				f.waitStatus(t, id, db.RunWaiting)
				// Ready before the clock moves but unseen until the poll the
				// advance fires: first ready exactly at the default
				// pause_timeout_hours, whatever the scheduling.
				ready.Store(true)
				f.clock.Advance(72 * time.Hour)
				f.e.Wait()
				f.wantRun(t, id, db.RunSucceeded, "")
			})
		})
	}
}

// TestExecutor_DeferredExpiryNotResumed: a personal wait that passes its
// pause_timeout_hours while not ready and without the lease (pollReady
// leaves the expiry for the lease) expires, not resumes, when it turns
// ready only once the lease is back.
func TestExecutor_DeferredExpiryNotResumed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held, ready atomic.Bool
		held.Store(true)
		f := newExFixture(t, exOpts{writer: held.Load,
			modules: func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} }})
		id := f.enqueue(t, f.seed(t, "ask", "waitFor(); return 1", false), db.TriggerManual)
		f.stepNoWait(t, 1)
		f.waitStatus(t, id, db.RunWaiting)
		held.Store(false)
		f.clock.Advance(73 * time.Hour) // past the default pause_timeout_hours
		synctest.Wait()
		f.wantRun(t, id, db.RunWaiting, "")

		held.Store(true)
		ready.Store(true)
		f.e.Wake()
		f.e.Wait()
		f.wantRun(t, id, db.RunExpired, db.ErrKindExpired)
	})
}

// TestExecutor_ParkedPersonalWaitsHoldNoWorkbenchSlot: personal runs that
// wait for the lease to resume (ready, but no lease) hold none of the
// slots a host without the lease gives its workbench runs: a queued
// workbench manual run is claimed and runs.
func TestExecutor_ParkedPersonalWaitsHoldNoWorkbenchSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held, ready atomic.Bool
		held.Store(true)
		folder, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		f := newExFixture(t, exOpts{writer: held.Load, maxConcurrent: 2,
			modules:  func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} },
			backends: func(_ *exFixture, b *automations.Backends) { b.Workbench = folderWB(folder) }})
		var parked []int64
		for _, slug := range []string{"one", "two"} {
			parked = append(parked, f.enqueue(t, f.seed(t, slug, "waitFor(); return 1", false), db.TriggerManual))
		}
		f.stepNoWait(t, 2)
		for _, id := range parked {
			f.waitStatus(t, id, db.RunWaiting)
		}
		held.Store(false)
		ready.Store(true)
		f.e.Wake()
		synctest.Wait() // both ready, parked for the lease

		bench := f.enqueue(t, seedWorkbenchRecipe(t, f, folder, "bench"), db.TriggerManual)
		f.stepNoWait(t, 1)
		f.waitStatus(t, bench, db.RunSucceeded)
		for _, id := range parked {
			f.wantRun(t, id, db.RunWaiting, "")
		}

		held.Store(true)
		f.e.Wake()
		f.e.Wait()
		for _, id := range parked {
			f.wantRun(t, id, db.RunSucceeded, "")
		}
	})
}

// TestExecutor_WithoutWriterLeaseWaitResumesPastLeftoverRuns: a workbench
// run that waited (an ask, an approval) resumes on a host without the
// writer lease even when personal runs a previous daemon left running fill
// MaxConcurrent — the resume counts the workbench runs only, as the claims.
func TestExecutor_WithoutWriterLeaseWaitResumesPastLeftoverRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held, ready atomic.Bool
		folder, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		f := newExFixture(t, exOpts{writer: held.Load, maxConcurrent: 2,
			modules:  func(*exFixture) []automations.Module { return []automations.Module{waitModule(&ready)} },
			backends: func(_ *exFixture, b *automations.Backends) { b.Workbench = folderWB(folder) }})
		ask := f.enqueue(t, seedWorkbenchScript(t, f, folder, "ask", "waitFor(); return 1"), db.TriggerManual)
		f.stepNoWait(t, 1)
		f.waitStatus(t, ask, db.RunWaiting)
		for _, slug := range []string{"one", "two"} {
			a := f.seed(t, slug, `return 1`, false)
			id := f.enqueue(t, a, db.TriggerManual)
			if ok, err := f.d.ClaimAutomationRun(id, a.ApprovalHash, a.RecipeText, 50000, 5, f.clock.Now()); err != nil || !ok {
				t.Fatalf("claim %d = (%v, %v)", id, ok, err)
			}
		}
		ready.Store(true)
		f.e.Wake()
		synctest.Wait()
		f.wantRun(t, ask, db.RunSucceeded, "")
		f.e.Wait()
	})
}

// TestScheduler_NoTickWithoutWriterLease: while the writer probe says no a
// tick queues no scheduled run (last_scheduled_for kept, so a missed policy
// catches up once the lease returns) and queues it once it says yes.
func TestScheduler_NoTickWithoutWriterLease(t *testing.T) {
	f := newSchedFixture(t, time.Time{})
	nine := f.at(14, 9, 0)
	f.clock.Set(f.at(14, 8, 0))
	a := f.seed(t, "morning", "0 9 * * *", "run_once")
	lastBefore := f.get(t, a.ID).LastScheduledFor

	var held atomic.Bool
	logs := &syncBuffer{}
	clock := &stepClock{now: nine.Add(30 * time.Second), calls: make(chan time.Duration, 4), fire: make(chan time.Time)}
	s := zoned(automations.NewScheduler(f.d, f.ix, clock, nil), f.loc)
	s.SetLogger(log.New(logs, "", 0))
	s.SetWriterProbe(held.Load)
	stop := darkWakeRun(t, s)
	defer stop()

	clock.waitAfter(t) // the start tick, without the lease
	clock.fire <- clock.Now()
	clock.waitAfter(t)
	wantRunCount(t, f.runs(t, a.ID), 0)
	if !sameTime(f.get(t, a.ID).LastScheduledFor, lastBefore) {
		t.Fatal("last_scheduled_for moved without the writer lease")
	}
	if n := strings.Count(logs.String(), "does not hold the writer lease; the schedule waits"); n != 1 {
		t.Fatalf("no-lease logged %d times over two ticks; want once:\n%s", n, logs.String())
	}

	held.Store(true)
	clock.fire <- clock.Now()
	clock.waitAfter(t)
	rs := f.runs(t, a.ID)
	wantRunCount(t, rs, 1)
	wantRun(t, rs[0], db.TriggerSchedule, nine)
}

// TestScheduler_WithoutWriterLeaseIndexesOnlyWorkbenches: a tick without the
// writer lease still indexes the workbench recipe folders (their rows are
// local to this host) but leaves the personal folder, a journalled table,
// to the holder; with the lease the personal recipe is indexed too.
func TestScheduler_WithoutWriterLeaseIndexesOnlyWorkbenches(t *testing.T) {
	f := newSchedFixture(t, time.Time{})
	f.clock.Set(f.at(14, 8, 0))
	wb, folder := newWorkbench(t, f.d)
	writeWorkbenchRecipe(t, folder, "release", wbRecipeText("Drafts release notes.", `log("v1")`))
	f.writeRecipe(t, "fresh", "0 9 * * *", "run_once")

	var held atomic.Bool
	clock := &stepClock{now: f.at(14, 8, 0).Add(30 * time.Second), calls: make(chan time.Duration, 4), fire: make(chan time.Time)}
	s := zoned(automations.NewScheduler(f.d, f.ix, clock, nil), f.loc)
	s.SetLogger(log.New(&syncBuffer{}, "", 0))
	s.SetWriterProbe(held.Load)
	stop := darkWakeRun(t, s)
	defer stop()

	clock.waitAfter(t) // the start tick, without the lease
	if a := workbenchRow(t, f.d, wb, "release"); a.Scope != "workbench" {
		t.Fatalf("workbench row scope %q", a.Scope)
	}
	if _, err := f.d.GetAutomationBySlug("personal", 0, "fresh"); !errors.Is(err, db.ErrAutomationNotFound) {
		t.Fatalf("personal recipe looked up without the lease: %v, want not indexed", err)
	}

	held.Store(true)
	clock.fire <- clock.Now()
	clock.waitAfter(t)
	if _, err := f.d.GetAutomationBySlug("personal", 0, "fresh"); err != nil {
		t.Fatalf("personal recipe with the lease: %v, want indexed", err)
	}
}
