package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Categories of the drive cards the start path writes (watchman_items.category).
//
// A cap card's ref is ('start', -<newest start id under its armed target>),
// or a fresh negative id when another card holds that one: ref_id is opaque
// (and negative) for category cap, so it never collides with a start-failure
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
	// RootID is the armed target whose cap the caller found reached, OuterID
	// the outermost armed target its live check read (ParkWatchmanCap only;
	// 0 = TargetID and 0 = RootID).
	RootID, OuterID int64
}

// insertWatchmanStartCardTx writes c; false when a card with its ref was
// already there (nothing written).
func insertWatchmanStartCardTx(ctx context.Context, tx *sql.Tx, c WatchmanStartCard, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
			category, park_reason, created_at, decided_at)
		VALUES (?, ?, 'drive', 'start', ?, 'done', 'parked', ?, ?, ?, ?)
		ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		c.WorkbenchID, wmNullID(c.TargetID), c.RefID, c.Category, c.ParkReason, wmTime(now), wmTime(now))
	if err != nil {
		return false, fmt.Errorf("writing watchman start card on target %d: %w", c.TargetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("writing watchman start card on target %d: %w", c.TargetID, err)
	}
	return n > 0, nil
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
	if _, err := insertWatchmanStartCardTx(ctx, tx, c, now); err != nil {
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

// WatchmanCapPark is how a cap park ended.
type WatchmanCapPark int

const (
	WatchmanCapCarded   WatchmanCapPark = iota // the card is there (written now or earlier today), the item settled
	WatchmanCapDisarmed                        // no armed ancestor is left: nothing written
	WatchmanCapMoved                           // under another armed target now: nothing written, decide again next pass
	WatchmanCapBelowCap                        // the count is below the cap now: nothing written, decide again next pass
)

// String names a cap park outcome for logs.
func (r WatchmanCapPark) String() string {
	switch r {
	case WatchmanCapCarded:
		return "carded"
	case WatchmanCapDisarmed:
		return "disarmed"
	case WatchmanCapMoved:
		return "moved under another armed target"
	case WatchmanCapBelowCap:
		return "below the cap now"
	}
	return fmt.Sprintf("cap park outcome %d", int(r))
}

// ParkWatchmanCap settles a cap hit in one write transaction. It re-reads,
// in the transaction, the nearest armed ancestor of c.TargetID and the starts
// counted under it: none left is WatchmanCapDisarmed, another nearest one
// than c.RootID (0 = c.TargetID) or another outermost one than c.OuterID
// (0 = c.RootID) WatchmanCapMoved, a count since `since` below
// limit WatchmanCapBelowCap — nothing is written and the item stays open.
// An error writes nothing either (its outcome is WatchmanCapMoved).
// Else it writes the cap card on that armed target when none
// was written there since `since` and finishes the requesting item
// superseded. The card's ref is ('start', -newest start id under the armed
// target), or a fresh negative id when another card already holds that ref
// (a leaf moved between armed targets took its starts along), so every armed
// target gets its own card. Concurrent cap hits, from any leaf under it,
// yield exactly one card and every requester is settled.
func (db *DB) ParkWatchmanCap(ctx context.Context, c WatchmanStartCard, limit int, since, now time.Time) (res WatchmanCapPark, err error) {
	want := c.RootID
	if want == 0 {
		want = c.TargetID
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return WatchmanCapMoved, fmt.Errorf("parking watchman cap on target %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	root, outer, err := watchmanArmedAncestorsOn(ctx, tx, c.TargetID)
	if err != nil {
		return WatchmanCapMoved, err
	}
	if root == 0 {
		return WatchmanCapDisarmed, nil
	}
	wantOuter := c.OuterID
	if wantOuter == 0 {
		wantOuter = want
	}
	if root != want || outer != wantOuter {
		return WatchmanCapMoved, nil
	}
	n, err := countWatchmanStartsUnder(ctx, tx, root, since)
	if err != nil {
		return WatchmanCapMoved, err
	}
	if n < limit {
		return WatchmanCapBelowCap, nil
	}
	var cards int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_items
		WHERE kind = 'drive' AND outcome = 'parked' AND category = ? AND target_id = ? AND created_at >= ?`,
		WatchmanCardCap, root, wmTime(since)).Scan(&cards); err != nil {
		return WatchmanCapMoved, fmt.Errorf("reading watchman cap cards of target %d: %w", root, err)
	}
	if cards == 0 {
		ref, err := watchmanCapRefTx(ctx, tx, root)
		if err != nil {
			return WatchmanCapMoved, err
		}
		c.TargetID, c.RefID, c.Category = root, ref, WatchmanCardCap
		written, err := insertWatchmanStartCardTx(ctx, tx, c, now)
		if err != nil {
			return WatchmanCapMoved, err
		}
		if !written { // a ref taken in this very transaction cannot happen: never supersede without the card
			return WatchmanCapMoved, fmt.Errorf("parking watchman cap on target %d: cap card ref %d already taken", root, ref)
		}
	}
	if err := supersedeWatchmanItemTx(ctx, tx, c.ItemID, now); err != nil {
		return WatchmanCapMoved, err
	}
	if err := tx.Commit(); err != nil {
		return WatchmanCapMoved, fmt.Errorf("parking watchman cap on target %d: %w", c.TargetID, err)
	}
	return WatchmanCapCarded, nil
}

// watchmanCapRefTx is the ref_id of root's next cap card: minus the newest
// start counted under root, or, when another start card already holds that
// ref, one below the lowest start card ref (a fresh negative id).
func watchmanCapRefTx(ctx context.Context, tx *sql.Tx, root int64) (int64, error) {
	var latest int64
	if err := tx.QueryRowContext(ctx, watchmanOwnSubtreeCTE+`
		SELECT COALESCE(MAX(id), 0) FROM watchman_starts WHERE target_id IN (SELECT id FROM down)`, root).Scan(&latest); err != nil {
		return 0, fmt.Errorf("reading the newest watchman start under target %d: %w", root, err)
	}
	var ref int64
	if err := tx.QueryRowContext(ctx, `SELECT CASE
			WHEN EXISTS (SELECT 1 FROM watchman_items WHERE ref_kind = 'start' AND kind = 'drive' AND ref_id = ?1)
			THEN MIN(COALESCE((SELECT MIN(ref_id) FROM watchman_items WHERE ref_kind = 'start' AND kind = 'drive'), 0), 0) - 1
			ELSE ?1 END`, -latest).Scan(&ref); err != nil {
		return 0, fmt.Errorf("choosing the cap card ref of target %d: %w", root, err)
	}
	return ref, nil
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
