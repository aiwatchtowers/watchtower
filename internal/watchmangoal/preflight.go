package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"watchtower/internal/db"
)

// PreflightRequest is a hand-over of a session that does not exist yet; the
// fields are HandOverRequest's.
type PreflightRequest struct {
	WorkbenchID, TargetID int64 // TargetID 0: no target
	Goal                  string
	Criteria              []string
	Revision              int
	AutoMerge             *string
	Reviews               map[string]string
}

// Preflight says whether a new session could be handed over now. It writes nothing.
//
// The refusals are HandOver's own, by the same checks, and two of a start:
// ErrWatchmanWorking and ErrGoalReached. A workbench or target that is
// missing, or a target on another board, is sql.ErrNoRows (wrapped).
func Preflight(ctx context.Context, d *db.DB, r PreflightRequest) error {
	h := HandOverRequest{TargetID: r.TargetID, Goal: r.Goal, Criteria: r.Criteria, Revision: r.Revision,
		AutoMerge: r.AutoMerge, Reviews: r.Reviews, Origin: "owner_phone"}
	if err := h.Validate(); err != nil {
		return err
	}
	reviews, err := h.reviewsByKey()
	if err != nil {
		return err
	}
	_, criteria, err := normalize(r.Goal, r.Criteria)
	if err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("checking a start with Watchman: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := onBoard(tx, r.WorkbenchID, r.TargetID); err != nil {
		return err
	}
	covered := false
	if r.TargetID == 0 {
		// HandOver makes a new target, which has no goal yet.
		if r.Revision != 0 {
			return ErrStale
		}
	} else {
		if err := atRevision(tx, r.TargetID, r.Revision); err != nil {
			return err
		}
		if err := notWorking(ctx, tx, r.TargetID); err != nil {
			return err
		}
		if err := notReached(ctx, tx, r.TargetID, criteria); err != nil {
			return err
		}
		// No session yet (0): only an armed target at or above this one.
		if covered, err = db.WatchmanItemArmedTx(tx, 0, r.TargetID); err != nil {
			return err //nolint:wrapcheck // wrapped in db
		}
	}
	if covered {
		return nil // Watchman's from its start: HandOver asks for no choices
	}
	if err := mergeChosen(tx, r.WorkbenchID, r.AutoMerge); err != nil {
		return err
	}
	_, err = db.CheckWatchmanReviews(tx, r.WorkbenchID, reviews)
	return err //nolint:wrapcheck // wrapped in db
}

// onBoard is sql.ErrNoRows (wrapped) unless workbench exists and targetID
// (0 = none) is on its board.
func onBoard(q Querier, workbench, targetID int64) error {
	var one int
	if err := q.QueryRow(`SELECT 1 FROM projects WHERE id = ?`, workbench).Scan(&one); err != nil {
		return fmt.Errorf("reading workbench %d: %w", workbench, err)
	}
	if targetID == 0 {
		return nil
	}
	if err := q.QueryRow(`SELECT 1 FROM targets WHERE id = ? AND project_id = ?`, targetID, workbench).Scan(&one); err != nil {
		return fmt.Errorf("reading target %d of workbench %d: %w", targetID, workbench, err)
	}
	return nil
}

// notWorking is ErrWatchmanWorking when Watchman has an unfinished session of
// targetID, armed itself or through a target.
func notWorking(ctx context.Context, q db.Querier, targetID int64) error {
	armed, err := db.WatchmanSessionArmings(ctx, q)
	if err != nil {
		return err //nolint:wrapcheck // wrapped in db
	}
	rows, err := q.QueryContext(ctx, `SELECT id FROM terminal_sessions WHERE target_id = ? AND `+db.NotDeletingSQL, targetID)
	if err != nil {
		return fmt.Errorf("reading the sessions of target %d: %w", targetID, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("reading the sessions of target %d: %w", targetID, err)
		}
		if _, ok := armed[id]; ok {
			return ErrWatchmanWorking
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading the sessions of target %d: %w", targetID, err)
	}
	return nil
}

// notReached is ErrGoalReached when every one of criteria (normalized) is
// stored on targetID as met: an unchanged text keeps its verdict, so the goal
// would be reached at once.
func notReached(ctx context.Context, tx *sql.Tx, targetID int64, criteria []string) error {
	g, err := GetTx(ctx, tx, targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, text := range criteria {
		if !slices.ContainsFunc(g.Criteria, func(c Criterion) bool { return c.Text == text && c.Verdict == "met" }) {
			return nil
		}
	}
	return ErrGoalReached
}
