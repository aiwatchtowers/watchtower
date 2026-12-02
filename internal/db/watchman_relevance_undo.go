package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// UndoWatchmanRelevanceTx is the journal's Undo on relevance item itemID
// (the Desktop sends it as the tower command watchman.undo_relevance): the
// leaf Watchman closed goes back to the status it held right before the
// close (the from_status of the history row the close wrote; todo when it
// has none) as the owner's own write, with its progress and its ancestors'
// recomputed (SetTargetStatusOwnerTx); watchman_relevance.owner_kept = 1 so
// Watchman never closes it again; the item is marked owner_done_at (not
// feedback: its CHECK takes only ok/corrected and learning reads feedback
// as a precedent). All in tx.
//
// applied is false, nothing written, unless the close still stands: the
// item is a finished relevance close on a target, neither overridden nor
// undone; the leaf still has the status Watchman closed it with; owner_kept
// is 0; and the leaf's newest status history row is the very row the close
// wrote (closed_history_id > 0), so nobody (agent, owner or sync) moved it
// since. The Desktop's undo_ok read (WatchmanFeedbackQueries.undoEligibleSQL)
// is the same test. rolledUp are the ancestors whose status the rollup moved.
func UndoWatchmanRelevanceTx(tx *sql.Tx, itemID int64, now time.Time) (applied bool, rolledUp []int64, err error) {
	var leaf, closedHistory int64
	err = tx.QueryRow(`SELECT i.ref_id, r.closed_history_id
		FROM watchman_items i
		JOIN watchman_relevance r ON r.target_id = i.ref_id
		JOIN targets t ON t.id = r.target_id
		WHERE i.id = ? AND i.kind = 'relevance' AND i.ref_kind = 'target' AND i.state = 'done'
		  AND i.outcome != 'overridden' AND i.owner_done_at IS NULL
		  AND r.owner_kept = 0 AND r.closed_status != '' AND r.closed_history_id > 0
		  AND t.status = r.closed_status
		  AND (SELECT MAX(h.id) FROM target_status_history h WHERE h.target_id = t.id) = r.closed_history_id`,
		itemID).Scan(&leaf, &closedHistory)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("reading relevance item %d for its undo: %w", itemID, err)
	}
	var previous sql.NullString
	if err := tx.QueryRow(`SELECT from_status FROM target_status_history WHERE id = ?`, closedHistory).Scan(&previous); err != nil {
		return false, nil, fmt.Errorf("reading the status target %d held before its close: %w", leaf, err)
	}
	status := previous.String
	if status == "" {
		status = "todo"
	}
	rolledUp, err = SetTargetStatusOwnerTx(tx, leaf, status)
	if err != nil {
		return false, nil, fmt.Errorf("reopening target %d: %w", leaf, err)
	}
	if _, err := tx.Exec(`UPDATE watchman_relevance SET owner_kept = 1 WHERE target_id = ?`, leaf); err != nil {
		return false, nil, fmt.Errorf("keeping target %d open for the owner: %w", leaf, err)
	}
	if _, err := tx.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE id = ?`, wmTime(now), itemID); err != nil {
		return false, nil, fmt.Errorf("marking relevance item %d undone: %w", itemID, err)
	}
	return true, rolledUp, nil
}
