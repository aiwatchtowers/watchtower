package db

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The always-on hub's split of the automation run sweeps (AOH spec §6.1,
// P16): a workbench recipe's runs are local to the primary and never
// journalled, so a host without the writer lease still runs and sweeps
// them; every other run (personal recipes, built-ins) is a journalled row
// only the lease holder writes.

// workbenchRunSQL matches the runs of a workbench recipe.
const workbenchRunSQL = `automation_id IN (SELECT a.id FROM automations a WHERE a.scope = 'workbench')`

// runSweepScope is workbenchRunSQL, or its negation for workbench false.
func runSweepScope(workbench bool) string {
	if workbench {
		return `(` + workbenchRunSQL + `)`
	}
	return `NOT (` + workbenchRunSQL + `)`
}

// globalRunningSQL counts the running runs a claim's global bound holds
// against: every run, or (workbenchCap) the workbench recipes' runs only.
// A host without the writer lease runs only workbench runs, so the
// journalled runs a previous daemon left running (ended by the holder's
// first poll) hold none of its slots.
func globalRunningSQL(workbenchCap bool) string {
	if workbenchCap {
		return `(SELECT COUNT(*) FROM automation_runs WHERE status = 'running' AND ` + workbenchRunSQL + `)`
	}
	return `(SELECT COUNT(*) FROM automation_runs WHERE status = 'running')`
}

// ClaimWorkbenchAutomationRunWithin is ClaimAutomationRunWithin whose
// global bound counts only the workbench recipes' running runs: the claim
// of an executor without the writer lease (it claims workbench runs only).
func (db *DB) ClaimWorkbenchAutomationRunWithin(runID int64, recipeHash, recipeSnapshot string, budgetTokens, budgetMinutes, maxRunning int, now time.Time) (bool, error) {
	return db.claimAutomationRun(runID, recipeHash, recipeSnapshot, budgetTokens, budgetMinutes, maxRunning, true, now)
}

// ClaimResumeWorkbenchAutomationRun is ClaimResumeAutomationRun whose
// global bound counts only the workbench recipes' running runs.
func (db *DB) ClaimResumeWorkbenchAutomationRun(runID int64, maxRunning int) (bool, error) {
	return db.claimResumeAutomationRun(runID, maxRunning, true)
}

// ListActiveWorkbenchAutomationRuns is ListActiveAutomationRuns over the
// workbench recipes' runs only.
func (db *DB) ListActiveWorkbenchAutomationRuns() ([]AutomationRun, error) {
	return db.listAutomationRuns(`WHERE status IN ('running','waiting') AND `+runSweepScope(true)+` ORDER BY id`, 0)
}

// MarkInterruptedAutomationRunsScoped is MarkInterruptedAutomationRuns over
// the workbench recipes' runs only (workbench true), or over every other
// run (false); the two together are the whole sweep. The executor of a host
// without the writer lease sweeps the workbench runs at its start and the
// rest at its first poll holding the lease, before it claims any of them.
func (db *DB) MarkInterruptedAutomationRunsScoped(now time.Time, workbench bool) (int, error) {
	return db.MarkInterruptedAutomationRunsExcept(now, workbench, nil)
}

// MarkInterruptedAutomationRunsExcept is MarkInterruptedAutomationRunsScoped
// leaving the runs in live alone (the executor's own runs in flight): the
// sweep a host holding the writer lease under a new epoch runs over the
// journalled runs while some of its own may still be running (Task 21).
func (db *DB) MarkInterruptedAutomationRunsExcept(now time.Time, workbench bool, live []int64) (int, error) {
	scope := runSweepScope(workbench) + notInRunIDs(live)
	return db.endRunsInterruptedTx(now,
		interruptedRunSQL+` AND NOT (`+slotRunSQL+`) AND NOT (`+resumableRunSQL+`) AND `+scope,
		"interrupted by a daemon restart", "marking interrupted automation runs",
		func(tx *sql.Tx) error {
			//nolint:gosec // G202: resumableRunSQL and scope are the package's constant run predicates plus integer ids; nothing else is interpolated.
			if _, err := tx.Exec(`UPDATE automation_runs SET resume_pending = 1 WHERE ` + resumableRunSQL + ` AND ` + scope); err != nil {
				return fmt.Errorf("keeping resumable automation runs: %w", err)
			}
			return nil
		})
}

// notInRunIDs is " AND id NOT IN (…)" over ids ("" for none); the ids are
// integers formatted here, never caller text.
func notInRunIDs(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return " AND id NOT IN (" + strings.Join(parts, ",") + ")"
}

// MarkStaleWorkbenchDryRuns is MarkStaleDryRuns over the workbench recipes'
// runs only: the executor's poll on a host without the writer lease.
func (db *DB) MarkStaleWorkbenchDryRuns(now time.Time) (int, error) {
	if err := requireRunTime(now, "ending stale automation dry runs"); err != nil {
		return 0, err
	}
	pred := staleDryRunSQL + ` AND ` + runSweepScope(true)
	var found bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM automation_runs WHERE `+pred+`)`,
		formatAutomationTime(now)).Scan(&found); err != nil {
		return 0, fmt.Errorf("ending stale automation dry runs: %w", err)
	}
	if !found {
		return 0, nil
	}
	return db.endRunsInterrupted(now, pred, "the dry run's process stopped before it finished the run",
		"ending stale automation dry runs")
}
