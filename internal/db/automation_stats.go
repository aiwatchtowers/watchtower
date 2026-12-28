package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrAutomationActive is wrapped when DeleteIdleAutomation finds a running
// or waiting run of the automation.
var ErrAutomationActive = errors.New("automation has an active run")

// DeleteIdleAutomation deletes automation id with its runs' asks and, by FK
// cascade, its runs, steps, state and outputs, in one transaction that holds
// only while no run of it is running or waiting — a run claimed between a
// check and the delete cannot lose its rows. The same transaction queues the
// push of a workbench recipe's deletion from base. An active run →
// ErrAutomationActive naming it; a missing row → ErrAutomationNotFound.
func (db *DB) DeleteIdleAutomation(id int64, base PushBase, now time.Time) error {
	return db.deleteIdleAutomation(id, nil, base, now)
}

// DeleteShownAutomation is DeleteIdleAutomation of the text the owner was
// shown: a workbench recipe that holds another one by now, brought by a pull,
// is not deleted here and then on main → ErrHashMismatch.
func (db *DB) DeleteShownAutomation(id int64, contentHash string, base PushBase, now time.Time) error {
	return db.deleteIdleAutomation(id, &contentHash, base, now)
}

func (db *DB) deleteIdleAutomation(id int64, shown *string, base PushBase, now time.Time) error {
	const idle = `NOT EXISTS (SELECT 1 FROM automation_runs WHERE automation_id = ? AND status IN ('running','waiting'))`
	var n int64
	err := db.WithTx(func(tx *sql.Tx) error {
		if shown != nil {
			if err := checkShownRecipe(tx, id, *shown); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(deleteRunAsksSQL+` AND `+idle, id, id); err != nil {
			return fmt.Errorf("deleting the asks of automation %d: %w", id, err)
		}
		if _, err := enqueueAutomationPush(tx, id, PushOpDelete, true, base, now, idle, id); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM automations WHERE id = ? AND `+idle, id, id)
		if err != nil {
			return fmt.Errorf("deleting automation %d: %w", id, err)
		}
		if n, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("deleting automation %d: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	if _, err := db.GetAutomation(id); err != nil {
		return err
	}
	var runID int64
	err = db.QueryRow(`SELECT id FROM automation_runs WHERE automation_id = ? AND status IN ('running','waiting')
		ORDER BY id LIMIT 1`, id).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("automation %d: %w (it ended meanwhile; try again)", id, ErrAutomationActive)
	}
	if err != nil {
		return fmt.Errorf("deleting automation %d: %w", id, err)
	}
	return fmt.Errorf("automation %d: %w: run %d", id, ErrAutomationActive, runID)
}

// checkShownRecipe refuses a workbench recipe whose text is not shown's.
func checkShownRecipe(tx *sql.Tx, id int64, shown string) error {
	var other bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM automations WHERE id = ? AND scope = 'workbench' AND content_hash <> ?)`,
		id, shown).Scan(&other); err != nil {
		return fmt.Errorf("reading the recipe of automation %d: %w", id, err)
	}
	if other {
		return fmt.Errorf("automation %d: %w", id, ErrHashMismatch)
	}
	return nil
}

// AutomationRunStats is what `automations list` shows of one automation's
// runs: the status of its newest run ("" when it never ran) and the tokens
// its runs started since a moment used.
type AutomationRunStats struct {
	LastStatus  string
	TokensSince int64
}

// AutomationRunStatsSince returns, per automation that has a run, the status
// of its newest run (highest id) and the input+output tokens of its runs
// whose started_at is at or after since. Automations without a run are not
// in the map.
func (db *DB) AutomationRunStatsSince(since time.Time) (map[int64]AutomationRunStats, error) {
	rows, err := db.Query(`SELECT r.automation_id,
			(SELECT l.status FROM automation_runs l WHERE l.automation_id = r.automation_id ORDER BY l.id DESC LIMIT 1),
			COALESCE(SUM(CASE WHEN r.started_at >= ? THEN r.input_tokens + r.output_tokens ELSE 0 END), 0)
		FROM automation_runs r GROUP BY r.automation_id`, formatAutomationTime(since))
	if err != nil {
		return nil, fmt.Errorf("reading automation run stats: %w", err)
	}
	defer rows.Close()
	out := map[int64]AutomationRunStats{}
	for rows.Next() {
		var (
			id int64
			s  AutomationRunStats
		)
		if err := rows.Scan(&id, &s.LastStatus, &s.TokensSince); err != nil {
			return nil, fmt.Errorf("reading automation run stats: %w", err)
		}
		out[id] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading automation run stats: %w", err)
	}
	return out, nil
}
