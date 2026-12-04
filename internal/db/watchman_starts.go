package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Categories of the drive cards the start path writes (watchman_items.category).
//
// A cap card's ref is ('start', -<newest start id>): ref_id is opaque (and
// negative) for category cap, so it never collides with a start-failure
// card, whose ref is the failing start's own id.
const (
	WatchmanCardCap         = "cap"          // a target at its daily start cap
	WatchmanCardStartFailed = "start_failed" // a start that failed MaxAttempts times
)

// watchmanTargetArmedTx is WatchmanStartArmed(0, targetID) inside tx: the
// target or one of its ancestors is armed.
func watchmanTargetArmedTx(ctx context.Context, tx *sql.Tx, targetID int64) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id) AS (
			SELECT ? WHERE ? > 0
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT COUNT(*) FROM watchman_arming WHERE scope = 'target' AND ref_id IN (SELECT id FROM up)`,
		targetID, targetID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking watchman arming of target %d: %w", targetID, err)
	}
	return n > 0, nil
}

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
// (target, cause, item) key after its latest successful start, and returns
// when and under which id the newest failed. A key naming an item counts over
// its whole life; a key with no item (itemID 0) has no request to end it, so
// only failures since `since` count. last is zero and lastID 0 when none.
func (db *DB) WatchmanFailedStarts(targetID int64, cause string, itemID int64, since time.Time) (n int, last time.Time, lastID int64, err error) {
	if itemID != 0 {
		since = time.Unix(0, 0)
	}
	var newest sql.NullString
	var newestID sql.NullInt64
	err = db.QueryRow(`SELECT COUNT(*), MAX(started_at), MAX(id) FROM watchman_starts
		WHERE target_id = ? AND cause = ? AND item_id = ? AND ok = 0 AND started_at >= ?
		  AND id > COALESCE((SELECT MAX(id) FROM watchman_starts WHERE target_id = ? AND cause = ? AND item_id = ? AND ok = 1), 0)`,
		targetID, cause, itemID, wmTime(since), targetID, cause, itemID).Scan(&n, &newest, &newestID)
	if err != nil {
		return 0, time.Time{}, 0, fmt.Errorf("counting failed watchman starts on target %d: %w", targetID, err)
	}
	if newest.Valid {
		if last, err = time.Parse(time.RFC3339, newest.String); err != nil {
			return 0, time.Time{}, 0, fmt.Errorf("parsing watchman start time %q: %w", newest.String, err)
		}
	}
	return n, last, newestID.Int64, nil
}

// WatchmanStartCard is a drive card the start path writes done and parked:
// one row of its own, ref ('start', RefID).
type WatchmanStartCard struct {
	WorkbenchID, TargetID, RefID int64
	Category, ParkReason         string
	// ItemID, when not 0, is the requesting item: finished superseded in the
	// same transaction, whatever lease it holds (no lease check: a caller
	// whose own finish then reports a stale lease treats it as finished).
	ItemID int64
}

func insertWatchmanStartCardTx(ctx context.Context, tx *sql.Tx, c WatchmanStartCard, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
			category, park_reason, created_at, decided_at)
		VALUES (?, ?, 'drive', 'start', ?, 'done', 'parked', ?, ?, ?, ?)
		ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		c.WorkbenchID, wmNullID(c.TargetID), c.RefID, c.Category, c.ParkReason, wmTime(now), wmTime(now)); err != nil {
		return fmt.Errorf("writing watchman start card on target %d: %w", c.TargetID, err)
	}
	return nil
}

func supersedeWatchmanItemTx(ctx context.Context, tx *sql.Tx, id int64, now time.Time) error {
	if id == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'superseded', lease_until = NULL, decided_at = ?
		WHERE id = ? AND state != 'done'`, wmTime(now), id); err != nil {
		return fmt.Errorf("superseding watchman item %d: %w", id, err)
	}
	return nil
}

// ParkWatchmanStartCard writes the card (once per ref: a card already there
// is kept) and, in the same transaction, finishes the requesting item
// superseded when still open — unless the target is no longer armed (the
// arming is re-read in the transaction): then nothing is written and the item
// is left as it is.
func (db *DB) ParkWatchmanStartCard(ctx context.Context, c WatchmanStartCard, now time.Time) (carded bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("parking watchman start card on target %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if armed, err := watchmanTargetArmedTx(ctx, tx, c.TargetID); err != nil || !armed {
		return false, err
	}
	if err := insertWatchmanStartCardTx(ctx, tx, c, now); err != nil {
		return false, err
	}
	if err := supersedeWatchmanItemTx(ctx, tx, c.ItemID, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("parking watchman start card on target %d: %w", c.TargetID, err)
	}
	return true, nil
}

// ParkWatchmanCap settles a cap hit in one write transaction. The cap is the
// armed target's (the nearest armed ancestor of c.TargetID, read in the
// transaction): unless none is left (a disarm meanwhile: nothing is written,
// the item stays), it writes the cap card on that armed target when none was
// written there since `since` (ref ('start', -newest start id in its
// subtree), read in the same transaction) and finishes the requesting item
// superseded. Concurrent cap hits, from any leaf under it, yield exactly one
// card and every requester is settled.
func (db *DB) ParkWatchmanCap(ctx context.Context, c WatchmanStartCard, since, now time.Time) (carded bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("parking watchman cap on target %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	root, err := watchmanArmedAncestorOn(ctx, tx, c.TargetID)
	if err != nil || root == 0 {
		return false, err
	}
	var cards int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_items
		WHERE kind = 'drive' AND outcome = 'parked' AND category = ? AND target_id = ? AND created_at >= ?`,
		WatchmanCardCap, root, wmTime(since)).Scan(&cards); err != nil {
		return false, fmt.Errorf("reading watchman cap cards of target %d: %w", root, err)
	}
	if cards == 0 {
		var latest int64
		if err := tx.QueryRowContext(ctx, watchmanStartsUnderCTE+`
			SELECT COALESCE(MAX(id), 0) FROM watchman_starts WHERE target_id IN (SELECT id FROM down)`, root).Scan(&latest); err != nil {
			return false, fmt.Errorf("reading the newest watchman start under target %d: %w", root, err)
		}
		c.TargetID, c.RefID, c.Category = root, -latest, WatchmanCardCap
		if err := insertWatchmanStartCardTx(ctx, tx, c, now); err != nil {
			return false, err
		}
	}
	if err := supersedeWatchmanItemTx(ctx, tx, c.ItemID, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("parking watchman cap on target %d: %w", c.TargetID, err)
	}
	return true, nil
}

// ParkWatchmanItemOpen finishes an open item parked with reason, whatever
// lease it holds (the start path owns the item's end when a start gives up),
// while targetID is still armed (re-read in the same transaction); false when
// it was already done or the target was taken back (the item is untouched).
func (db *DB) ParkWatchmanItemOpen(ctx context.Context, id, targetID int64, reason string, now time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("parking watchman item %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if armed, err := watchmanTargetArmedTx(ctx, tx, targetID); err != nil || !armed {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, lease_until = NULL, decided_at = ?
		WHERE id = ? AND state != 'done'`, reason, wmTime(now), id)
	if err != nil {
		return false, fmt.Errorf("parking watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}
