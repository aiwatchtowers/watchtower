package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The approved branch of a sub-session Watchman has through its parent only
// (spec 4.3a). The Approve queues no merge: it leaves HelperMergeWaits with
// the parent's id, and the parent takes the branch. The mark ends when the
// parent has the work (SetWatchmanItemError), when the sub-session is covered
// in its own right by then (QueueLeftHelperMerge), or when the parent is gone
// without it (ParkLeftBranch). The three are compare-and-sets on the mark, so
// one of them wins and the others write nothing.

// helperMergeOwedSQL is true for a watchman_items row (alias wi) that is an
// approved review whose merge still waits.
const helperMergeOwedSQL = `wi.kind = 'review_code' AND wi.state = 'done' AND wi.outcome = 'approved' AND wi.error LIKE '` + helperMergeWaits + `%'`

// ParentSessionID is the parent of sessionID, 0 = none.
func ParentSessionID(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(parent_session_id, 0) FROM terminal_sessions WHERE id = ?`, sessionID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the parent of session %d: %w", sessionID, err)
	}
	return id, nil
}

// LiveSessionOrReplacement is sessionID, or the newest session that replaced
// it, when that one is live, handed over or not; 0 = none is. It follows both
// links of a replacement: a stall restart's watchman_starts row and the row a
// check-in's restart leaves on the old session.
func LiveSessionOrReplacement(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `WITH RECURSIVE me(id, hops) AS (
			SELECT ?, 0
			UNION
			SELECT s.session_id, me.hops + 1 FROM me JOIN watchman_starts s ON s.replaces_session_id = me.id AND s.session_id <> 0
			WHERE me.hops < 16
			UNION
			SELECT a.replaced_by_session_id, me.hops + 1 FROM me JOIN watchman_arming a ON a.scope = 'session' AND a.ref_id = me.id
			WHERE a.replaced_by_session_id <> 0 AND me.hops < 16
		) SELECT me.id FROM me JOIN terminal_sessions ts ON ts.id = me.id
		WHERE ts.finished_at IS NULL AND ts.`+NotDeletingSQL+` ORDER BY me.hops DESC LIMIT 1`, sessionID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading whether session %d still works: %w", sessionID, err)
	}
	return id, nil
}

// ApprovedHeads lists the head commits of sessionID's approved rounds, newest
// first.
func (db *DB) ApprovedHeads(ctx context.Context, sessionID int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT head_sha FROM review_rounds
		WHERE session_id = ? AND outcome = 'approved' AND head_sha <> '' ORDER BY id DESC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("listing the approved commits of session %d: %w", sessionID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, fmt.Errorf("listing the approved commits of session %d: %w", sessionID, err)
		}
		out = append(out, sha)
	}
	return out, rows.Err()
}

// ParkLeftBranch tells the owner that nobody takes review's approved branch:
// merge, the merge item of its round, is written already parked with reason,
// so no pass ever leases it, and review's waiting mark becomes the left one,
// in one transaction. parked is false, with nothing written, when the mark is
// no longer there or the work was taken back meanwhile (WATCHMAN-04).
func (db *DB) ParkLeftBranch(review, merge WatchmanItem, reason string, now time.Time) (parked bool, err error) {
	merge.CreatedAt = now
	left := helperMergeLeft + strings.TrimPrefix(review.Error, helperMergeWaits)
	err = db.WithTx(func(tx *sql.Tx) error {
		covered, err := WatchmanItemCoveredTx(tx, merge.SessionID, merge.TargetID)
		if err != nil || !covered {
			return err
		}
		res, err := tx.Exec(`UPDATE watchman_items SET error = ? WHERE id = ? AND state = 'done' AND error = ?`, left, review.ID, review.Error)
		if err != nil {
			return fmt.Errorf("parking the branch of watchman item %d: %w", review.ID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		id, inserted, err := QueueWatchmanMergeTx(tx, merge)
		if err != nil || !inserted {
			return err
		}
		if _, err := tx.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, decided_at = ? WHERE id = ?`,
			reason, wmTime(now), id); err != nil {
			return fmt.Errorf("parking the branch of watchman item %d: %w", review.ID, err)
		}
		parked = true
		return nil
	})
	return parked && err == nil, err
}

// BranchLeftToParent is the branch of sessionID's newest approved review that
// Watchman leaves to the parent, because it has the session through its parent
// only; "" = none.
func (db *DB) BranchLeftToParent(ctx context.Context, sessionID, targetID int64) (string, error) {
	var mark string
	err := db.QueryRowContext(ctx, `SELECT wi.error FROM watchman_items wi WHERE wi.session_id = ? AND `+helperMergeOwedSQL+`
		ORDER BY wi.id DESC LIMIT 1`, sessionID).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the approved branch of session %d: %w", sessionID, err)
	}
	own, err := db.WatchmanItemArmed(sessionID, targetID)
	if err != nil || own {
		return "", err
	}
	_, branch, _ := ParseHelperMergeWaits(mark)
	return branch, nil
}
