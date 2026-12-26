package db

import (
	"database/sql"
	"fmt"
)

// MaintCoachBaselinesPerAgent is the db_maintenance key set once every
// accepted, unjudged coach proposal's baseline was re-measured on the agent
// its destination serves (coach.RemeasureMixedBaselines, board #1517).
const MaintCoachBaselinesPerAgent = "coach_baselines_per_agent"

// MaintCoachBaselinesMeasured is the db_maintenance key set once the baselines
// of the signals some agents do not store were re-measured over the agents
// that do (coach.RemeasureMeasuredRates, board #3605).
const MaintCoachBaselinesMeasured = "coach_baselines_measured_agents"

// ListAcceptedUnjudgedCoachProposals returns the accepted proposals the judge
// may still give a verdict: no verdict yet or too_little_data (retried until
// the judge gives up), oldest first.
func (db *DB) ListAcceptedUnjudgedCoachProposals() ([]CoachProposal, error) {
	rows, err := db.Query(`SELECT ` + coachCols + ` FROM coach_proposals
		WHERE status = 'accepted' AND verdict IN ('', 'too_little_data') ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing unjudged coach proposals: %w", err)
	}
	defer rows.Close()
	var out []CoachProposal
	for rows.Next() {
		p, err := scanCoachProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CASCoachBaseline sets proposal id's baseline (nil = NULL) and its n only
// while it is still accepted with no verdict or too_little_data and its
// baseline is still old (the baseline stands for the pair: Accept writes both
// at once); false when another writer got there first.
func (db *DB) CASCoachBaseline(id int64, old, value *float64, n int) (bool, error) {
	return casCoachBaseline(db, CoachBaselineChange{ID: id, Old: old, Value: value, N: n})
}

func casCoachBaseline(x sqlExecer, c CoachBaselineChange) (bool, error) {
	id := c.ID
	res, err := x.Exec(`UPDATE coach_proposals SET baseline = ?, baseline_n = ?
		WHERE id = ? AND status = 'accepted' AND verdict IN ('', 'too_little_data') AND baseline IS ?`,
		coachBaselineArg(c.Value), c.N, id, coachBaselineArg(c.Old))
	if err != nil {
		return false, fmt.Errorf("updating coach proposal %d baseline: %w", id, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("updating coach proposal %d baseline: %w", id, err)
	}
	return changed == 1, nil
}

// CoachBaselineChange is one proposal's re-measured baseline (nil = NULL), to
// be written only over the Old it was measured against (CASCoachBaseline).
type CoachBaselineChange struct {
	ID         int64
	Old, Value *float64
	N          int
}

// ApplyCoachBaselinesMeasured writes the changes, each with CASCoachBaseline's
// compare-and-set, and MaintCoachBaselinesMeasured in one transaction: a crash
// leaves all of it or none. Nothing is written when the key is already there
// (another process finished first). The count is the rows changed.
func (db *DB) ApplyCoachBaselinesMeasured(changes []CoachBaselineChange) (int, error) {
	changed := 0
	err := db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO db_maintenance (key, value) VALUES (?, '1') ON CONFLICT(key) DO NOTHING`,
			MaintCoachBaselinesMeasured)
		if err != nil {
			return fmt.Errorf("writing db_maintenance %s: %w", MaintCoachBaselinesMeasured, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		for _, c := range changes {
			ok, err := casCoachBaseline(tx, c)
			if err != nil {
				return err
			}
			if ok {
				changed++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// CoachBaselinesMeasuredDone reports whether MaintCoachBaselinesMeasured is set.
func (db *DB) CoachBaselinesMeasuredDone() (bool, error) {
	_, ok, err := readMaintenance(db, MaintCoachBaselinesMeasured)
	return ok, err
}

// CoachBaselinesPerAgentDone reports whether MaintCoachBaselinesPerAgent is set.
func (db *DB) CoachBaselinesPerAgentDone() (bool, error) {
	_, ok, err := readMaintenance(db, MaintCoachBaselinesPerAgent)
	return ok, err
}

// MarkCoachBaselinesPerAgentDone sets MaintCoachBaselinesPerAgent.
func (db *DB) MarkCoachBaselinesPerAgentDone() error {
	_, err := db.Exec(`INSERT INTO db_maintenance (key, value) VALUES (?, '1')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MaintCoachBaselinesPerAgent)
	if err != nil {
		return fmt.Errorf("writing db_maintenance %s: %w", MaintCoachBaselinesPerAgent, err)
	}
	return nil
}

func coachBaselineArg(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
