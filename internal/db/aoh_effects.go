package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// The always-on hub's external effects (AOH spec §6.3, Task 20): a
// journalled automation run's External write is claimed executing, shipped,
// and only then made. A run that ended (or was swept interrupted) with such
// a row still executing made its effect or not — nobody knows — so the
// writer that holds the lease settles it once: the tool's own lookup where
// it has one (Slack: its message found → applied), else failed with
// OutcomeUnknownPrefix and one system Inbox card. Never retried.
//
// Writers of an executing row: the run's own Apply (only the process that
// claimed it), `actions apply` of the owner (a retry of a failed row, or
// `--force` of an executing one), and the settle here. Every one moves it
// out of executing by a compare-and-set, so the first wins and the others
// see nothing to do. The settle leaves a row that was ever finished
// (applied_at set: an owner's retry of a failed row) to its applier.

// OutcomeUnknownPrefix starts the error of an External write whose outcome
// is unknown: its run stopped (a crash, the lease moved) after the effect
// was begun and before its result was recorded.
const OutcomeUnknownPrefix = "outcome_unknown: "

// JournalRow names one row of a journalled table by its id: the begun
// record a ship barrier waits for.
type JournalRow struct {
	Table string
	ID    int64
}

// StrandedEffect is an External write of an ended journalled automation
// run that was left executing.
type StrandedEffect struct {
	Action       AgentAction
	RunID        int64
	AutomationID int64
}

// strandedEffectSQL selects the executing External rows a journalled
// (personal recipe) run left once it is no longer queued, running or
// waiting; the scope of the sweep that ended it (runSweepScope(false)). A
// row finished once before (applied_at set) is an owner's retry, whose
// applier may still be at work in another process: left alone.
const strandedEffectSQL = `status = 'executing' AND external = 1 AND context_type = 'automation_run'
	AND trust_at_create = 'execute' AND applied_at = ''
	AND CAST(context_id AS INTEGER) IN (SELECT id FROM automation_runs
		WHERE status NOT IN ('queued','running','waiting') AND `

// ListStrandedAutomationEffects lists the stranded effects of journalled
// runs, leaving the runs in live (the executor's own runs in flight) out.
func (db *DB) ListStrandedAutomationEffects(live []int64) ([]StrandedEffect, error) {
	rows, err := db.Query(`SELECT ` + agentActionColumns + ` FROM agent_actions WHERE ` +
		strandedEffectSQL + runSweepScope(false) + notInRunIDs(live) + `) ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing stranded automation effects: %w", err)
	}
	out, err := scanStrandedEffects(rows)
	if err != nil {
		return nil, fmt.Errorf("listing stranded automation effects: %w", err)
	}
	for i := range out {
		var runID int64
		if _, err := fmt.Sscan(out[i].Action.ContextID, &runID); err != nil {
			return nil, fmt.Errorf("stranded automation effect #%d: run id %q: %w", out[i].Action.ID, out[i].Action.ContextID, err)
		}
		out[i].RunID = runID
		if err := db.QueryRow(`SELECT automation_id FROM automation_runs WHERE id = ?`, runID).Scan(&out[i].AutomationID); err != nil {
			return nil, fmt.Errorf("stranded automation effect #%d: run %d: %w", out[i].Action.ID, runID, err)
		}
	}
	return out, nil
}

// scanStrandedEffects reads rows (agentActionColumns) and closes them.
func scanStrandedEffects(rows *sql.Rows) ([]StrandedEffect, error) {
	defer rows.Close()
	var out []StrandedEffect
	for rows.Next() {
		a, err := scanAgentAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, StrandedEffect{Action: *a})
	}
	return out, rows.Err()
}

// SettleStrandedEffectUnknown moves a stranded effect from executing to
// failed with OutcomeUnknownPrefix+reason and writes card, a system living
// card of its run (SystemOutputKeyPrefix), in the same transaction; false
// when the row was no longer executing or had finished before (another
// writer settled it first, or an owner's `actions apply --force` reclaimed
// it during the lookup: its applied_at is stamped), and then nothing is
// written. fence, when set, is asked inside the transaction before any
// write (the settling host's writer lease, as RunFinish.Fence): an error
// ends it with nothing written, returned wrapped.
func (db *DB) SettleStrandedEffectUnknown(now time.Time, s StrandedEffect, reason string, card AutomationOutput, fence func() error) (bool, error) {
	if err := requireRunTime(now, "settling a stranded automation effect"); err != nil {
		return false, err
	}
	if !strings.HasPrefix(card.OutputKey, SystemOutputKeyPrefix) {
		return false, fmt.Errorf("settling automation effect #%d: card key %q is not a system key", s.Action.ID, card.OutputKey)
	}
	if err := validateLivingCommit(s.RunID, &RunCommit{Outputs: []AutomationOutput{card}}); err != nil {
		return false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("settling automation effect #%d: %w", s.Action.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if fence != nil {
		if err := fence(); err != nil {
			return false, fmt.Errorf("settling automation effect #%d: %w", s.Action.ID, err)
		}
	}
	applied := now.UTC().Format("2006-01-02T15:04:05Z")
	res, err := tx.Exec(`UPDATE agent_actions SET status = 'failed', error = ?, applied_at = ?
		WHERE id = ? AND status = 'executing' AND applied_at = ''`, OutcomeUnknownPrefix+reason, applied, s.Action.ID)
	if err != nil {
		return false, fmt.Errorf("settling automation effect #%d: %w", s.Action.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	stamp := formatAutomationTime(now)
	if err := commitRunTx(tx, s.AutomationID, s.RunID, stamp, &RunCommit{Outputs: []AutomationOutput{card}}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("settling automation effect #%d: %w", s.Action.ID, err)
	}
	db.approvalChanged(ActionRef(s.Action.ID))
	return true, nil
}

// SettleStrandedEffectApplied settles a stranded effect whose lookup found
// it: executing → applied with resultJSON, by compare-and-set on the
// claim the list saw (executing, never finished before). False when
// another writer moved the row first — an owner's `actions apply --force`
// reclaimed it during the lookup (applied_at stamped), or the run's own
// Apply finished it — and then nothing is written. executing → applied
// touches no open approval: no hook (as TransitionAgentAction). fence, when
// set, is asked inside the transaction before the write, as in
// SettleStrandedEffectUnknown.
func (db *DB) SettleStrandedEffectApplied(id int64, resultJSON string, fence func() error) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("settling automation effect #%d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if fence != nil {
		if err := fence(); err != nil {
			return false, fmt.Errorf("settling automation effect #%d: %w", id, err)
		}
	}
	applied := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	res, err := tx.Exec(`UPDATE agent_actions SET status = 'applied', result_json = ?, error = '', applied_at = ?
		WHERE id = ? AND status = 'executing' AND applied_at = ''`, resultJSON, applied, id)
	if err != nil {
		return false, fmt.Errorf("settling automation effect #%d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("settling automation effect #%d: %w", id, err)
	}
	return db.actionChangedIf(id, res, false)
}

// HandbackSkipMark is the highest handback_skipped id (0 when none): a run
// samples it before its claim, and the ship barrier before its External
// effects counts a 'fenced_void' skip only above it (host.Host.ShipThrough),
// so a void of this run's changes refuses the effect and an earlier
// attempt's does not.
func (db *DB) HandbackSkipMark() (int64, error) {
	var mark int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM handback_skipped`).Scan(&mark); err != nil {
		return 0, fmt.Errorf("reading the hand-back skip mark: %w", err)
	}
	return mark, nil
}
