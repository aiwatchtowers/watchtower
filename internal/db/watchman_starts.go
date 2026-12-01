package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Categories of the drive cards the start path writes (watchman_items.category).
const (
	WatchmanCardCap         = "cap"          // a target at its daily start cap
	WatchmanCardStartFailed = "start_failed" // a start that failed MaxAttempts times
)

// WatchmanCapParkSince reports whether a cap card (a parked drive item with
// category cap) was written for targetID at or after since: the cap card is
// once per target per day, a query rather than a key.
func (db *DB) WatchmanCapParkSince(targetID int64, since time.Time) (bool, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM watchman_items
		WHERE kind = 'drive' AND outcome = 'parked' AND category = ? AND target_id = ? AND created_at >= ?`,
		WatchmanCardCap, targetID, wmTime(since)).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading watchman cap cards of target %d: %w", targetID, err)
	}
	return n > 0, nil
}

// WatchmanFailedStarts counts the failed starts (claimed, never made) of one
// (target, cause, item) key since `since`, after its latest successful start,
// and returns when the newest failed. last is zero when there is none.
func (db *DB) WatchmanFailedStarts(targetID int64, cause string, itemID int64, since time.Time) (n int, last time.Time, err error) {
	var newest sql.NullString
	err = db.QueryRow(`SELECT COUNT(*), MAX(started_at) FROM watchman_starts
		WHERE target_id = ? AND cause = ? AND item_id = ? AND ok = 0 AND started_at >= ?
		  AND id > COALESCE((SELECT MAX(id) FROM watchman_starts WHERE target_id = ? AND cause = ? AND item_id = ? AND ok = 1), 0)`,
		targetID, cause, itemID, wmTime(since), targetID, cause, itemID).Scan(&n, &newest)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("counting failed watchman starts on target %d: %w", targetID, err)
	}
	if newest.Valid {
		if last, err = time.Parse(time.RFC3339, newest.String); err != nil {
			return 0, time.Time{}, fmt.Errorf("parsing watchman start time %q: %w", newest.String, err)
		}
	}
	return n, last, nil
}

// LatestWatchmanStartID is the newest start claimed on targetID (0 = none).
func (db *DB) LatestWatchmanStartID(targetID int64) (int64, error) {
	var id int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM watchman_starts WHERE target_id = ?`, targetID).Scan(&id); err != nil {
		return 0, fmt.Errorf("reading the newest watchman start of target %d: %w", targetID, err)
	}
	return id, nil
}

// WatchmanStartCard is a drive card the start path writes done and parked:
// one row of its own, ref ('start', RefID).
type WatchmanStartCard struct {
	WorkbenchID, TargetID, RefID int64
	Category, ParkReason         string
	// ItemID, when not 0, is the requesting item: finished superseded in the
	// same transaction.
	ItemID int64
}

// ParkWatchmanStartCard writes the card and, in the same transaction,
// finishes the requesting item superseded (when still open).
func (db *DB) ParkWatchmanStartCard(ctx context.Context, c WatchmanStartCard, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("parking watchman start card on target %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
			category, park_reason, created_at, decided_at)
		VALUES (?, ?, 'drive', 'start', ?, 'done', 'parked', ?, ?, ?, ?)`,
		c.WorkbenchID, wmNullID(c.TargetID), c.RefID, c.Category, c.ParkReason, wmTime(now), wmTime(now)); err != nil {
		return fmt.Errorf("writing watchman start card on target %d: %w", c.TargetID, err)
	}
	if c.ItemID != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'superseded', lease_until = NULL, decided_at = ?
			WHERE id = ? AND state != 'done'`, wmTime(now), c.ItemID); err != nil {
			return fmt.Errorf("superseding watchman item %d: %w", c.ItemID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("parking watchman start card on target %d: %w", c.TargetID, err)
	}
	return nil
}

// ParkWatchmanItemOpen finishes an open item parked with reason, whatever
// lease it holds (the start path owns the item's end when a start gives up);
// false when it was already done.
func (db *DB) ParkWatchmanItemOpen(ctx context.Context, id int64, reason string, now time.Time) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, lease_until = NULL, decided_at = ?
		WHERE id = ? AND state != 'done'`, reason, wmTime(now), id)
	if err != nil {
		return false, fmt.Errorf("parking watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ParkWatchmanItemSuperseded finishes an open item superseded (a cap card of
// the same day already tells the owner); false when it was already done.
func (db *DB) ParkWatchmanItemSuperseded(ctx context.Context, id int64, now time.Time) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'superseded', lease_until = NULL, decided_at = ?
		WHERE id = ? AND state != 'done'`, wmTime(now), id)
	if err != nil {
		return false, fmt.Errorf("superseding watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
