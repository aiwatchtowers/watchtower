package db

import (
	"path/filepath"
	"testing"
	"time"
)

// seedWorkbenchRunAutomation is seedRunAutomation for a workbench recipe.
func seedWorkbenchRunAutomation(t *testing.T, d *DB, slug string) int64 {
	t.Helper()
	id := seedRunAutomation(t, d, slug, 1)
	wb, err := d.CreateWorkbench("acme-"+slug, filepath.Join(t.TempDir(), slug))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE automations SET scope = 'workbench', project_id = ? WHERE id = ?`, wb, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestAOHRunSweepsSplitByScope (AOH spec §6.1): the scoped start sweep and
// the stale dry-run sweep touch only their own side — workbench runs (local,
// never journalled) or the rest (journalled) — and the two halves together
// end what MarkInterruptedAutomationRuns ends.
func TestAOHRunSweepsSplitByScope(t *testing.T) {
	d := openTestDB(t)
	wb := seedWorkbenchRunAutomation(t, d, "bench")
	personal := seedRunAutomation(t, d, "digest", 1)
	wbRun, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: wb, Trigger: TriggerManual})
	mustClaimAutomationRun(t, d, wbRun)
	pRun, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: personal, Trigger: TriggerManual})
	mustClaimAutomationRun(t, d, pRun)

	if n, err := d.MarkInterruptedAutomationRunsScoped(runTestNow, true); err != nil || n != 1 {
		t.Fatalf("workbench sweep = (%d, %v); want 1", n, err)
	}
	wantAutomationRun(t, d, wbRun, RunFailed, ErrKindInterrupted)
	wantAutomationRun(t, d, pRun, RunRunning, "")
	// A workbench run claimed since (the host ran it without the lease) is
	// live: the later sweep of the other runs must leave it.
	live, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: wb, Trigger: TriggerButton})
	mustClaimAutomationRun(t, d, live)
	if n, err := d.MarkInterruptedAutomationRunsScoped(runTestNow, false); err != nil || n != 1 {
		t.Fatalf("other sweep = (%d, %v); want 1", n, err)
	}
	wantAutomationRun(t, d, pRun, RunFailed, ErrKindInterrupted)
	wantAutomationRun(t, d, live, RunRunning, "")

	staleWB := claimDryRunAt(t, d, seedWorkbenchRunAutomation(t, d, "bench-dry"), runTestNow.Add(-7*time.Minute), 5)
	staleP := claimDryRunAt(t, d, seedRunAutomation(t, d, "personal-dry", 1), runTestNow.Add(-7*time.Minute), 5)
	if n, err := d.MarkStaleWorkbenchDryRuns(runTestNow); err != nil || n != 1 {
		t.Fatalf("MarkStaleWorkbenchDryRuns = (%d, %v); want 1", n, err)
	}
	wantAutomationRun(t, d, staleWB, RunFailed, ErrKindInterrupted)
	wantAutomationRun(t, d, staleP, RunRunning, "")
	if _, err := d.MarkStaleWorkbenchDryRuns(time.Time{}); err == nil {
		t.Fatal("MarkStaleWorkbenchDryRuns(zero time) succeeded; want a refusal")
	}
}

// TestAOHSweepLeavesLiveRuns (Task 21): the sweep of the journalled runs a
// holder runs under a new epoch leaves the executor's own runs in flight
// (live) and ends every other running one; no live ids is the whole sweep.
func TestAOHSweepLeavesLiveRuns(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 3)
	runs := make([]int64, 3)
	for i := range runs {
		runs[i], _ = mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
		if !mustClaimAutomationRun(t, d, runs[i]) {
			t.Fatalf("claim of run %d refused", runs[i])
		}
	}
	if n, err := d.MarkInterruptedAutomationRunsExcept(runTestNow, false, []int64{runs[0], runs[2]}); err != nil || n != 1 {
		t.Fatalf("sweep except live = (%d, %v); want 1", n, err)
	}
	wantAutomationRun(t, d, runs[0], RunRunning, "")
	wantAutomationRun(t, d, runs[1], RunFailed, ErrKindInterrupted)
	wantAutomationRun(t, d, runs[2], RunRunning, "")
	if n, err := d.MarkInterruptedAutomationRunsExcept(runTestNow, false, nil); err != nil || n != 2 {
		t.Fatalf("sweep without live = (%d, %v); want 2", n, err)
	}
	wantAutomationRun(t, d, runs[0], RunFailed, ErrKindInterrupted)
}

// TestAOHNotInRunIDs: the live-id clause is empty for no ids and lists the
// integers otherwise.
func TestAOHNotInRunIDs(t *testing.T) {
	if got := notInRunIDs(nil); got != "" {
		t.Fatalf("notInRunIDs(nil) = %q; want empty", got)
	}
	if got, want := notInRunIDs([]int64{3, 41}), " AND id NOT IN (3,41)"; got != want {
		t.Fatalf("notInRunIDs = %q; want %q", got, want)
	}
}
