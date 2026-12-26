package automations

import (
	"context"
	"time"

	"watchtower/internal/db"
)

// SetSchedulerZone replaces the scheduler's per-tick zone lookup (tests).
func SetSchedulerZone(s *Scheduler, zone func() *time.Location) { s.zone = zone }

// SetSchedulerBeforeWrite installs a hook run between reading a row and
// writing its schedule (tests simulate a concurrent writer there).
func SetSchedulerBeforeWrite(s *Scheduler, hook func(db.Automation)) { s.beforeWrite = hook }

// ZoneNameFromLink exposes zoneNameFromLink to the external tests.
var ZoneNameFromLink = zoneNameFromLink

// SetExecutorAbandoned replaces the executor's AbandonedRuns count (tests).
func SetExecutorAbandoned(e *Executor, count func() int) { e.abandoned = count }

// SetExecutorFinishPause replaces the pause before each retry of a failed
// run finish (tests).
func SetExecutorFinishPause(e *Executor, pause func(ctx context.Context, attempt int)) {
	e.finishPause = pause
}

// ExecutorWriteFinish exposes writeFinish (tests).
func ExecutorWriteFinish(ctx context.Context, e *Executor, runID int64, f db.RunFinish, c *db.RunCommit) error {
	return e.writeFinish(ctx, runID, f, c)
}

// ExecutorReadyWaits is how many ready waits wait for a running slot (tests).
func ExecutorReadyWaits(e *Executor) int64 { return e.readyWaits.Load() }

// SetSchedulerProtected replaces the scheduler's privacy-protected folder
// predicate (tests).
func SetSchedulerProtected(s *Scheduler, protected func(string) bool) { s.protected = protected }

// SetIndexerProbe installs a recorder called with every path the indexer is
// about to touch on disk for the scheduler (tests).
func SetIndexerProbe(ix *Indexer, probe func(path string)) { ix.probe = probe }

// SessionReady is one check of a fresh session() wait on step stepID of
// run runID (tests drive it without the executor's poll).
func SessionReady(d *db.DB, runID, stepID int64) (bool, error) {
	w := &sessionWait{db: d, runID: runID, stepID: stepID}
	return w.ready(context.Background())
}

// SetBusBeforeMerge installs a hook run between Flush's enqueue and its merge
// into the coalesced run (tests claim the run there).
func SetBusBeforeMerge(b *Bus, hook func(runID int64)) { b.beforeMerge = hook }

// CheckTemplateParamForTest exposes checkTemplateParam to the external tests.
var CheckTemplateParamForTest = checkTemplateParam

// RegistryErrorForTest exposes registryError to the external tests.
var RegistryErrorForTest = registryError

// ExecutorMarkInterrupted runs the executor's start sweep (Run's first step)
// without its poll loop.
func ExecutorMarkInterrupted(ctx context.Context, e *Executor) bool { return e.markInterrupted(ctx) }

// OnAbandonedRunEnd calls f each time an abandoned script goroutine ends
// (tests); the returned func removes it.
func OnAbandonedRunEnd(f func()) (remove func()) {
	abandonedRunEnded.Store(&f)
	return func() { abandonedRunEnded.Store(nil) }
}

// SetLiveCadenceZone pins the slack:live schedule check's zone for the
// test.
func SetLiveCadenceZone(t interface{ Cleanup(func()) }, zone *time.Location) {
	old := liveCadenceZone
	liveCadenceZone = func() *time.Location { return zone }
	t.Cleanup(func() { liveCadenceZone = old })
}

// ShellEnv exposes shellEnv to the external tests.
var ShellEnv = shellEnv

// SetExecutorOthersUnswept marks the journalled runs unswept, as a start
// without the writer lease leaves them (tests).
func SetExecutorOthersUnswept(e *Executor) { e.othersUnswept.Store(true) }

// ForgetProcessLive drops d's live runs from the process-wide set, as a new
// process starts with none: a test's "crashed" executor still has its hung
// run tracked.
func ForgetProcessLive(d *db.DB) {
	processLive.mu.Lock()
	defer processLive.mu.Unlock()
	delete(processLive.runs, d)
}

// SettleRetryGap is settleRetryGap.
const SettleRetryGap = settleRetryGap
