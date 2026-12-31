package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Categories of the drive cards the start path writes (watchman_items.category).
//
// A cap card's ref is ('start', -<newest start id under its armed target>),
// or a fresh negative id when another card holds that one: ref_id is opaque
// (and negative) for category cap, so it never collides with a start-failure
// card, whose ref is the failing start's own id. The card of a refused agent
// (ParkWatchmanRefusal) is a start-failure card with a fresh negative ref of
// the same kind; its `delivery` column holds its key.
const (
	WatchmanCardCap         = "cap"          // a target at its daily start cap
	WatchmanCardStartFailed = "start_failed" // a start that failed MaxAttempts times
)

// watchmanStartArmedSQL counts the arming rows that let the twin start on
// target ?1: session ?2's own, and target ?1's or an ancestor's.
const watchmanStartArmedSQL = `WITH RECURSIVE up(id) AS (
		SELECT ?1 WHERE ?1 > 0
		UNION
		SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
	)
	SELECT COUNT(*) FROM watchman_arming
	WHERE (scope = 'session' AND ref_id = ?2) OR (scope = 'target' AND ref_id IN (SELECT id FROM up))`

// watchmanStartArmedTx is WatchmanStartArmed inside tx.
func watchmanStartArmedTx(ctx context.Context, tx *sql.Tx, sessionID, targetID int64) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, watchmanStartArmedSQL, targetID, sessionID).Scan(&n); err != nil {
		return false, fmt.Errorf("checking watchman start arming of session %d / target %d: %w", sessionID, targetID, err)
	}
	return n > 0, nil
}

// watchmanTargetArmedTx is WatchmanStartArmed(0, targetID) inside tx: the
// target or one of its ancestors is armed.
func watchmanTargetArmedTx(ctx context.Context, tx *sql.Tx, targetID int64) (bool, error) {
	return watchmanStartArmedTx(ctx, tx, 0, targetID)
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
	// RootID is the armed target whose cap the caller found reached
	// (ParkWatchmanCap only; 0 = TargetID).
	RootID int64
	// SessionID is a session whose own arming allows the start too
	// (ParkWatchmanCap only, a hand-over's; 0 = only a target's does).
	SessionID int64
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
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'superseded', lease_until = NULL, decided_at = ?, `+dropOwnerMerge+`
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
// counted under it: none left (and c.SessionID not armed itself) is
// WatchmanCapDisarmed, another one than c.RootID (0 = c.TargetID) WatchmanCapMoved, a count since `since` below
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
	root, err := watchmanArmedAncestorOn(ctx, tx, c.TargetID)
	if err != nil {
		return WatchmanCapMoved, err
	}
	if root == 0 && c.SessionID != 0 {
		own, err := watchmanStartArmedTx(ctx, tx, c.SessionID, c.TargetID)
		if err != nil {
			return WatchmanCapMoved, err
		}
		if own {
			root = c.TargetID
		}
	}
	if root == 0 {
		return WatchmanCapDisarmed, nil
	}
	if root != want {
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
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_items WHERE ref_kind = 'start' AND kind = 'drive' AND ref_id = ?)`,
		-latest).Scan(&taken); err != nil {
		return 0, fmt.Errorf("choosing the cap card ref of target %d: %w", root, err)
	}
	if !taken {
		return -latest, nil
	}
	return watchmanFreshStartRefTx(ctx, tx)
}

// watchmanFreshStartRefTx is a negative ref_id no start card holds: one below
// the lowest.
func watchmanFreshStartRefTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var ref int64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(COALESCE(MIN(ref_id), 0), 0) - 1 FROM watchman_items
		WHERE ref_kind = 'start' AND kind = 'drive'`).Scan(&ref); err != nil {
		return 0, fmt.Errorf("choosing a watchman start card ref: %w", err)
	}
	return ref, nil
}

// WatchmanRefusal is a start refused because nothing guards the agent it
// would run. Its card's key is (target, cause, item, Requested, Agent); one
// card per (target, cause, item, Requested) is open at a time.
type WatchmanRefusal struct {
	WorkbenchID, TargetID, ItemID int64
	Cause                         string
	// Requested is the agent the request named ("" = the default agent),
	// Agent the one that was refused.
	Requested, Agent string
	// ClaimID is the claim made before the refusal (0 = none): deleted, so a
	// refused start is no failed start and spends nothing of the cap.
	ClaimID int64
	// Reason is the card's text, or the item's park reason with ParkItem.
	Reason string
	// ParkItem parks ItemID instead of writing a card; KeepItem writes the
	// card and leaves ItemID open, for a caller that asks again.
	ParkItem, KeepItem bool
	// SessionID is a session whose own arming allows the start too (a
	// handover's; 0 = only the target's arming does).
	SessionID int64
	// ReturnStep puts the handover ItemID's claimed start back to owed, its
	// try unspent.
	ReturnStep bool
}

// WatchmanRefusedHandover is the refusal cause of a "Continue" handover's
// next session, which has no watchman_starts row.
const WatchmanRefusedHandover = "handover"

// watchmanRefusalKey is the key of a request's refusal cards, up to the
// refused agent's kind, which follows it.
func watchmanRefusalKey(cause string, itemID int64, requested string) string {
	return fmt.Sprintf("refused:%s:%d:%s:", cause, itemID, requested)
}

// ParkWatchmanRefusal settles a refused start in one transaction: the claim,
// if any, is deleted (or the claimed step put back, ReturnStep); then, while
// the start is still armed, the item is parked (ParkItem), or the owner's
// card is written once per key, the request's cards of other refused agents
// superseded with it, and the item superseded (left open with KeepItem). A
// card already there for the key is kept as it is, also one the owner closed
// or judged, until closeWatchmanRefusalCardsTx ends that refusal. A handover
// whose start is no longer owed (another pass started or ended it since the
// caller's reads) gets no card; one that is over (watchmanStartOverTx) ends
// here with its reason instead. carded says the owner has an open card now
// (or the item was parked now).
func (db *DB) ParkWatchmanRefusal(ctx context.Context, r WatchmanRefusal, now time.Time) (carded bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("parking the refused start on target %d: %w", r.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if r.ClaimID != 0 {
		if err := dropWatchmanStart(ctx, tx, r.ClaimID); err != nil {
			return false, err
		}
	}
	if r.ReturnStep {
		if err := returnWatchmanHandoverStart(ctx, tx, r.ItemID); err != nil {
			return false, err
		}
	}
	wanted, err := watchmanStartArmedTx(ctx, tx, r.SessionID, r.TargetID)
	var over WatchmanStartOver
	if err == nil && wanted && r.Cause == WatchmanRefusedHandover {
		if wanted, err = watchmanStartPendingTx(ctx, tx, r.ItemID); err == nil && wanted {
			over, _, err = watchmanStartOverTx(ctx, tx, r.ItemID)
		}
	}
	if err != nil {
		return false, err
	}
	switch {
	case !wanted:
	case over != "":
		err = endOverWatchmanStartTx(ctx, tx, r.ItemID, r.TargetID, over, now)
	case r.ParkItem:
		carded, err = parkWatchmanItemTx(ctx, tx, r.ItemID, r.Reason, now)
	default:
		if carded, err = writeWatchmanRefusalCardTx(ctx, tx, r, now); err == nil && !r.KeepItem {
			err = supersedeWatchmanItemTx(ctx, tx, r.ItemID, now)
		}
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("parking the refused start on target %d: %w", r.TargetID, err)
	}
	return carded, nil
}

// watchmanExec is a write on the database or inside a transaction.
type watchmanExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// DropWatchmanStart deletes the claim of a start that was refused and never
// made: it is no failed start and spends nothing of the cap.
func (db *DB) DropWatchmanStart(ctx context.Context, id int64) error {
	return dropWatchmanStart(ctx, db, id)
}

// DropWatchmanStartSession is DropWatchmanStart for a start refused at its last
// look, with its session's row, which never ran an agent. The row stays when
// somebody launched it since (launch_gen) or deletes it already. An owner's line
// that its unsent prompt still held waits for the next session.
func (db *DB) DropWatchmanStartSession(ctx context.Context, id, sessionID int64) error {
	fail := func(err error) error {
		return fmt.Errorf("dropping the unused session %d of watchman start %d: %w", sessionID, id, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	lines, err := openedLinesOf(ctx, tx, sessionID) // the delete unties them from the row
	if err != nil {
		return fail(err)
	}
	var held string
	var target int64
	err = tx.QueryRowContext(ctx, `DELETE FROM terminal_sessions WHERE id = ? AND launch_gen = 0 AND `+NotDeletingSQL+`
		RETURNING COALESCE(held_prompt, ''), COALESCE(target_id, 0)`, sessionID).Scan(&held, &target)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fail(err)
	}
	if err == nil {
		if err := reopenHeldLines(ctx, tx, lines, held, target); err != nil {
			return fail(err)
		}
	}
	if err := dropWatchmanStart(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return nil
}

func dropWatchmanStart(ctx context.Context, q watchmanExec, id int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM watchman_starts WHERE id = ? AND ok = 0`, id); err != nil {
		return fmt.Errorf("dropping the refused watchman start %d: %w", id, err)
	}
	return nil
}

// ReturnWatchmanHandoverStart puts handover item id's claimed start
// (ClaimWatchmanItemStep) back to owed, its try unspent.
func (db *DB) ReturnWatchmanHandoverStart(ctx context.Context, id int64) error {
	return returnWatchmanHandoverStart(ctx, db, id)
}

func returnWatchmanHandoverStart(ctx context.Context, q watchmanExec, id int64) error {
	if _, err := q.ExecContext(ctx, `UPDATE watchman_items SET error = ?, attempts = MAX(attempts - 1, 0)
		WHERE id = ? AND state = 'done' AND error = ?`, WatchmanStartPending, id, WatchmanStartClaimed); err != nil {
		return fmt.Errorf("putting watchman item %d's start back: %w", id, err)
	}
	return nil
}

// watchmanStartPendingTx reports whether handover item id still owes a start
// nobody has claimed.
func watchmanStartPendingTx(ctx context.Context, tx *sql.Tx, id int64) (owed bool, err error) {
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_items
		WHERE id = ? AND kind = 'handover' AND state = 'done' AND error = ?)`, id, WatchmanStartPending).Scan(&owed); err != nil {
		return false, fmt.Errorf("reading watchman item %d's start: %w", id, err)
	}
	return owed, nil
}

// WatchmanStartOver is why a handover's owed start is not to be made any more
// ("" = it still is): the reason its item ends with.
type WatchmanStartOver string

const (
	WatchmanOverHandoverGone WatchmanStartOver = "Next session not started: its handover was deleted"
	WatchmanOverTargetGone   WatchmanStartOver = "Next session not started: its target is gone from the workbench"
	WatchmanOverTargetClosed WatchmanStartOver = "Next session not started: its target is closed"
	WatchmanOverCardClosed   WatchmanStartOver = "Next session not started: its card was marked done"
	WatchmanOverOtherSession WatchmanStartOver = "Next session not started: a session was started on the target"
)

// watchmanStartOverTx reads whether handover item id was ever refused for an
// unguarded agent (it has a refusal card, open or not) and why its start is
// over: its ask deleted; or, which counts only for a refused one, a refusal
// card of it marked done by the owner (whatever else holds); its target closed
// (an archived one is always closed, PROJ-15), deleted or moved off the
// workbench; or an agent session, not the handover's own, created on the
// target itself since it was decided. That session counts running, starting or finished, but not while
// it is being deleted, nor as the row of a launch that failed (the last
// report is the failure and no hook ever reported a folder or a transcript):
// the handover's own failed tries leave such rows.
func watchmanStartOverTx(ctx context.Context, tx *sql.Tx, id int64) (over WatchmanStartOver, refused bool, err error) {
	var target int64
	var status sql.NullString
	var asked, closed, started bool
	// Whole seconds: a session made in the very second of the decision counts
	// as made after it (accepted, its reason is on the item).
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(wi.target_id, 0), t.status,
			EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = wi.ref_id),
			EXISTS (SELECT 1 FROM watchman_items c WHERE c.ref_kind = 'start' AND c.kind = 'drive'
				AND substr(c.delivery, 1, length(?2)) = ?2),
			EXISTS (SELECT 1 FROM watchman_items c WHERE c.ref_kind = 'start' AND c.kind = 'drive'
				AND substr(c.delivery, 1, length(?2)) = ?2 AND c.owner_done_at IS NOT NULL),
			EXISTS (SELECT 1 FROM terminal_sessions ts
				WHERE ts.target_id = wi.target_id AND ts.id <> COALESCE(wi.session_id, 0) AND ts.kind <> 'shell'
				AND ts.`+NotDeletingSQL+` AND unixepoch(ts.created_at) >= unixepoch(COALESCE(wi.decided_at, wi.created_at))
				AND NOT (`+watchmanLaunchFailedSQL+`))
		FROM watchman_items wi LEFT JOIN targets t ON t.id = wi.target_id AND t.project_id = wi.workbench_id
		WHERE wi.id = ?1`, id, watchmanRefusalKey(WatchmanRefusedHandover, id, "")).
		Scan(&target, &status, &asked, &refused, &closed, &started)
	switch {
	case err != nil:
		return "", false, fmt.Errorf("reading whether watchman item %d's start is over: %w", id, err)
	case closed:
		over = WatchmanOverCardClosed
	case !asked:
		over = WatchmanOverHandoverGone
	case target == 0:
	case !status.Valid:
		over = WatchmanOverTargetGone
	case status.String == "done" || status.String == "dismissed":
		over = WatchmanOverTargetClosed
	case started:
		over = WatchmanOverOtherSession
	}
	return over, refused, nil
}

// EndWatchmanStartIfOver ends handover item id's owed start, its refusal
// cards with it, when it is over (watchmanStartOverTx) and either was refused
// for an unguarded agent or lost its ask, without which nothing could start
// it: read and written in one transaction, the reason left as the item's
// error. over is "" when nothing was ended.
func (db *DB) EndWatchmanStartIfOver(ctx context.Context, id, targetID int64, now time.Time) (over WatchmanStartOver, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("reading whether watchman item %d's start is over: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if owed, err := watchmanStartPendingTx(ctx, tx, id); err != nil || !owed {
		return "", err
	}
	over, refused, err := watchmanStartOverTx(ctx, tx, id)
	if err != nil || over == "" || (!refused && over != WatchmanOverHandoverGone) {
		return "", err
	}
	if err := endOverWatchmanStartTx(ctx, tx, id, targetID, over, now); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("ending watchman item %d's start: %w", id, err)
	}
	return over, nil
}

// endOverWatchmanStartTx ends handover item id's owed start with over as its
// reason. After the owner marked its card done the item is marked done too: it
// does not come back under Waiting for you.
func endOverWatchmanStartTx(ctx context.Context, tx *sql.Tx, id, targetID int64, over WatchmanStartOver, now time.Time) error {
	ended, err := endWatchmanHandoverStartTx(ctx, tx, id, targetID, WatchmanStartPending, string(over))
	if err != nil || !ended || over != WatchmanOverCardClosed {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET owner_done_at = ? WHERE id = ?`, wmTime(now), id); err != nil {
		return fmt.Errorf("ending watchman item %d's start: %w", id, err)
	}
	return nil
}

// EndWatchmanHandoverStart ends handover item id's owed start in one
// transaction: its error moves from was to errText ("" = started) and its
// refusal cards on targetID are superseded. Nothing is written when the error
// was no longer was.
func (db *DB) EndWatchmanHandoverStart(ctx context.Context, id, targetID int64, was, errText string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ending watchman item %d's start: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if ended, err := endWatchmanHandoverStartTx(ctx, tx, id, targetID, was, errText); err != nil || !ended {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("ending watchman item %d's start: %w", id, err)
	}
	return nil
}

func endWatchmanHandoverStartTx(ctx context.Context, tx *sql.Tx, id, targetID int64, was, errText string) (ended bool, err error) {
	res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET error = ? WHERE id = ? AND state = 'done' AND error = ?`, errText, id, was)
	if err != nil {
		return false, fmt.Errorf("ending watchman item %d's start: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	return true, closeWatchmanRefusalCardsTx(ctx, tx, targetID, WatchmanRefusedHandover, id, "")
}

// RestartWatchmanFixDeadline ends the refusals of a leased merge item's
// default-agent fix once another default agent is set: the cards are
// superseded and fix_requested_at is now, so its deadline counts from here.
// ok is false, and nothing written, when the lease is stale or no card is open
// any more (the owner marked it done meanwhile).
func (db *DB) RestartWatchmanFixDeadline(ctx context.Context, id, targetID int64, lease, now time.Time) (ok bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET fix_requested_at = ?2
			WHERE id = ?3 AND state = 'deciding' AND lease_until = ?4 AND `+watchmanFixRefusalOpenSQL,
			watchmanRefusalKey(WatchmanStartFix, id, ""), wmTime(now), id, wmTime(lease))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		ok = true
		return closeWatchmanRefusalCardsTx(ctx, tx, targetID, WatchmanStartFix, id, "")
	})
	if err != nil {
		return false, fmt.Errorf("restarting the fix deadline of watchman item %d: %w", id, err)
	}
	return ok, nil
}

// watchmanFixRefusalOpenSQL: a refusal card of the key ?1 is open and the
// owner has not closed it.
const watchmanFixRefusalOpenSQL = `EXISTS (SELECT 1 FROM watchman_items c
	WHERE c.ref_kind = 'start' AND c.kind = 'drive' AND c.outcome = 'parked' AND c.owner_done_at IS NULL
	  AND substr(c.delivery, 1, length(?1)) = ?1)`

// WatchmanFixRefusalOpen reports whether merge item id's fix waits for the
// owner to set another default agent: its refusal card is there and he has
// not closed it.
func (db *DB) WatchmanFixRefusalOpen(ctx context.Context, id int64) (open bool, err error) {
	if err := db.QueryRowContext(ctx, `SELECT `+watchmanFixRefusalOpenSQL, watchmanRefusalKey(WatchmanStartFix, id, "")).Scan(&open); err != nil {
		return false, fmt.Errorf("reading the refusal card of watchman item %d: %w", id, err)
	}
	return open, nil
}

// CloseEndedWatchmanFixCards supersedes the refusal cards of fixes nobody
// asks for any more: the merge item finished, whoever finished it, is gone,
// was left to the owner (owner_merge_since), or its target was taken back (no
// pass leases it any more). A card the owner marked done stays as it is: it
// keeps the same refusal from being told again until the item's next request
// cycle ends it (QueueWatchmanFinalMerge, NoteWatchmanOwnerMerge). It is run
// at every pass instead of by each writer that ends an item, so a card
// outlives its item by a pass at most, also over a restart.
func (db *DB) CloseEndedWatchmanFixCards(ctx context.Context) error {
	if _, err := db.ExecContext(ctx, `UPDATE watchman_items SET outcome = 'superseded'
		WHERE ref_kind = 'start' AND kind = 'drive' AND outcome = 'parked' AND owner_done_at IS NULL AND substr(delivery, 1, length(?1)) = ?1
		  AND (target_id NOT IN (`+watchmanArmedTargetsOn(watchmanArmingTable)+`)
			OR NOT EXISTS (SELECT 1 FROM watchman_items m WHERE m.state != 'done' AND m.owner_merge_since IS NULL
				AND m.id = CAST(substr(watchman_items.delivery, length(?1) + 1) AS INTEGER)))`,
		"refused:"+WatchmanStartFix+":"); err != nil {
		return fmt.Errorf("closing the refusal cards of ended fixes: %w", err)
	}
	return nil
}

// watchmanLaunchFailedSQL is a terminal_sessions row ts whose latest state is
// a failed launch's (setLaunchError) with no run behind it: a real run's
// failed turn left a cwd or a transcript.
const watchmanLaunchFailedSQL = `ts.agent_failed_at IS NOT NULL AND ts.agent_failed_at IS ts.agent_state_at
	AND ts.agent_cwd IS NULL AND ts.agent_transcript_path IS NULL`

// watchmanStartClaimKey carries a start's claim to the row it makes.
type watchmanStartClaimKey struct{}

// WithWatchmanStartClaim marks ctx with the claim (a watchman_starts id) of
// the session about to be started under it, for LinkWatchmanStartTx.
func WithWatchmanStartClaim(ctx context.Context, claimID int64) context.Context {
	return context.WithValue(ctx, watchmanStartClaimKey{}, claimID)
}

// WatchmanStartClaim is the claim ctx carries, 0 when none.
func WatchmanStartClaim(ctx context.Context) int64 {
	id, _ := ctx.Value(watchmanStartClaimKey{}).(int64)
	return id
}

// LinkWatchmanStartTx links the claim ctx carries, if any, to the session row
// just inserted in tx: the two are committed together, so a process that dies
// during the launch leaves a claim that names its session. It says nothing
// about the launch: ok or failed is recorded when it is over
// (MarkWatchmanStartMade, FailWatchmanStart).
//
// It refuses with ErrWatchmanStartMoved the drive's start on a target another
// session took after the claim (watchmanStartOvertakenTx).
func LinkWatchmanStartTx(ctx context.Context, tx *sql.Tx, sessionID int64) error {
	claim := WatchmanStartClaim(ctx)
	if claim == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_starts SET session_id = ? WHERE id = ? AND ok = 0 AND failed = 0`,
		sessionID, claim); err != nil {
		return fmt.Errorf("linking watchman start %d to session %d: %w", claim, sessionID, err)
	}
	return watchmanStartOvertakenTx(ctx, tx, claim, sessionID)
}

// ErrWatchmanStartMoved refuses the row of a Watchman start whose claim no
// longer fits; the caller rolls its insert back.
var ErrWatchmanStartMoved = errors.New("the start's target changed after it was claimed")

// watchmanStartOvertakenTx refuses the row sessionID of the drive's own start
// (a next task, a check-in's start, the umbrella's session: cause drive, no
// item) when another session works on its target since the claim, or on a group
// between that target and the goal (watchmanGroupTakenOn, as the claim: that
// session was told to work every leaf of the group). The writers
// are the owner's or an agent's start or bind and this insert, each in a write
// transaction: the first to commit wins. His row first: Watchman's is not
// written, and the caller drops the claim. Watchman's first: a later bind
// leaves both, as the owner asked for it then. A daemon that dies between the
// claim and this row leaves the claim, which holds the target for
// WatchmanStartInFlight as before; no second row comes of it.
//
// The claim of a leaf saw nobody on it, so any session that holds it now came
// later. A target armed itself may have old ones (helpers of its session, a
// session whose run is gone), so there only a main session bound since counts.
// The rule is chosen for the umbrella's session. Limit: a leaf armed in its own
// right gets it too, so a sub-session bound to it between the claim and this
// row is not seen, and both run.
// The other starts are not asked: a fix, a restart and a hand-over's next
// session start beside a session on purpose, or are held by its live run.
func watchmanStartOvertakenTx(ctx context.Context, tx *sql.Tx, claim, sessionID int64) error {
	var target int64
	var startedAt string
	err := tx.QueryRowContext(ctx, `SELECT target_id, started_at FROM watchman_starts WHERE id = ? AND cause = ? AND item_id = 0`,
		claim, WatchmanStartDrive).Scan(&target, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading watchman start %d: %w", claim, err)
	}
	at, err := time.Parse(time.RFC3339, startedAt)
	if err != nil {
		return fmt.Errorf("parsing watchman start time %q: %w", startedAt, err)
	}
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions ts
		WHERE ts.target_id = ?1 AND ts.id <> ?2 AND `+watchmanHoldsWorkSQL+` AND ts.`+NotDeletingSQL+`
		  AND (NOT EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = ?1)
		    OR (ts.parent_session_id IS NULL AND substr(COALESCE(ts.target_bound_at, ts.created_at), 1, 19) >= substr(?4, 1, 19))))`,
		target, sessionID, wmTime(at.Add(-WatchmanStartInFlight)), startedAt).Scan(&taken); err != nil {
		return fmt.Errorf("reading the sessions on target %d: %w", target, err)
	}
	if !taken {
		goal, err := watchmanOutermostArmedOn(ctx, tx, target)
		if err != nil {
			return err
		}
		if goal != 0 && goal != target { // 0: taken back since the claim
			if taken, err = watchmanGroupTakenOn(ctx, tx, goal, target, at); err != nil {
				return err
			}
		}
	}
	if taken {
		return fmt.Errorf("%w: another session works on target %d or its group", ErrWatchmanStartMoved, target)
	}
	return nil
}

// watchmanOutermostArmedOn is the topmost armed one of targetID and its
// ancestors, the goal whose drive covers it (WatchmanArmedTargets), read
// through q; 0 when none is, or the ancestry loops.
func watchmanOutermostArmedOn(ctx context.Context, q Querier, targetID int64) (goal int64, err error) {
	for at := targetID; at != 0; {
		near, err := watchmanArmedAncestorOn(ctx, q, at)
		if err != nil || near == 0 {
			return goal, err
		}
		goal = near
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(parent_id, 0) FROM targets WHERE id = ?`, near).Scan(&at); err != nil {
			return 0, fmt.Errorf("reading the parent of target %d: %w", near, err)
		}
	}
	return goal, nil
}

// MarkWatchmanStartMade records the session a claimed start made and ends the
// refusals of the request that started now (requested as in WatchmanRefusal),
// in one transaction.
func (db *DB) MarkWatchmanStartMade(ctx context.Context, id, sessionID int64, requested string) error {
	// The session runs: a stopping daemon still records it.
	ctx = context.WithoutCancel(ctx)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("marking watchman start %d made: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	var target, item int64
	var cause string
	err = tx.QueryRowContext(ctx, `UPDATE watchman_starts SET ok = 1, session_id = ? WHERE id = ?
		RETURNING target_id, cause, COALESCE(item_id, 0)`, sessionID, id).Scan(&target, &cause, &item)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the row went with its target
	}
	if err != nil {
		return fmt.Errorf("marking watchman start %d made: %w", id, err)
	}
	if err := closeWatchmanRefusalCardsTx(ctx, tx, target, cause, item, requested); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("marking watchman start %d made: %w", id, err)
	}
	return nil
}

// writeWatchmanRefusalCardTx writes r's card unless its key has one that was
// not ended yet; open says that card waits for the owner. A card written ends
// the request's cards of other refused agents, which it no longer runs.
func writeWatchmanRefusalCardTx(ctx context.Context, tx *sql.Tx, r WatchmanRefusal, now time.Time) (open bool, err error) {
	key := watchmanRefusalKey(r.Cause, r.ItemID, r.Requested) + r.Agent
	err = tx.QueryRowContext(ctx, `SELECT `+WatchmanWaitingClause+` FROM watchman_items
		WHERE ref_kind = 'start' AND kind = 'drive' AND target_id = ? AND delivery = ? AND outcome = 'parked'`,
		r.TargetID, key).Scan(&open)
	if err == nil {
		return open, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("reading the refusal card of target %d: %w", r.TargetID, err)
	}
	if err := closeWatchmanRefusalCardsTx(ctx, tx, r.TargetID, r.Cause, r.ItemID, r.Requested); err != nil {
		return false, err
	}
	ref, err := watchmanFreshStartRefTx(ctx, tx)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
			category, park_reason, delivery, created_at, decided_at)
		VALUES (?, ?, 'drive', 'start', ?, 'done', 'parked', ?, ?, ?, ?, ?)`,
		r.WorkbenchID, r.TargetID, ref, WatchmanCardStartFailed, r.Reason, key, wmTime(now), wmTime(now)); err != nil {
		return false, fmt.Errorf("writing the refusal card of target %d: %w", r.TargetID, err)
	}
	return true, nil
}

// closeWatchmanRefusalCardsTx ends the refusals of a request: its refusal
// cards, whatever agent they name and whether or not the owner closed or
// judged them, turn superseded, so a later refusal writes a new card.
func closeWatchmanRefusalCardsTx(ctx context.Context, tx *sql.Tx, targetID int64, cause string, itemID int64, requested string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET outcome = 'superseded'
		WHERE ref_kind = 'start' AND kind = 'drive' AND target_id = ?1 AND outcome = 'parked' AND substr(delivery, 1, length(?2)) = ?2`,
		targetID, watchmanRefusalKey(cause, itemID, requested)); err != nil {
		return fmt.Errorf("closing the refusal cards of target %d: %w", targetID, err)
	}
	return nil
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
	parked, err := parkWatchmanItemTx(ctx, tx, id, reason, now)
	if err != nil {
		return false, err
	}
	return parked, tx.Commit()
}

// WatchmanFixSession is an unfinished agent session as a fix start looks at
// it: where it works, and whether it may be a run of the start itself.
type WatchmanFixSession struct {
	ID     int64
	Folder string
	// AgentCwd is where the agent works, "" when unknown: reported before the
	// current run began, or with no readable run mark or stamp (PROJ-11's rule
	// for the Desktop). An owed restart keeps it whatever its age: the
	// replacement starts there (watchmanact.RestartPlace).
	AgentCwd string
	// Launching: the row is younger than WatchmanStartInFlight and its launch
	// is not known to have failed, so its run may still be coming. Never the
	// item's own session, whose run came long before its review.
	Launching bool
	// OwnStart: a fix start claimed for the item made the row
	// (LinkWatchmanStartTx) and never got its outcome — the process died.
	OwnStart bool
	// Restarting: its restart is owed (watchmanRestartOwedSQL), so the
	// replacement will work in its checkout, whether or not a run is there.
	Restarting bool
}

// WatchmanFixSessions are the unfinished agent sessions a fix start for item
// itemID on targetID may meet: of every workbench and target, sub-sessions
// included, for any of them may work in the fix's checkout.
func (db *DB) WatchmanFixSessions(ctx context.Context, targetID, itemID int64, now time.Time) ([]WatchmanFixSession, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts.id, ts.folder_path,
			COALESCE(ts.agent_cwd, ''), ts.agent_cwd_at, `+runStartExpr+`,
			ts.created_at > ?3 AND ts.created_at <= ?4
				AND NOT EXISTS (SELECT 1 FROM watchman_starts f WHERE f.session_id = ts.id AND f.failed = 1)
				AND NOT (`+watchmanLaunchFailedSQL+`)
				AND NOT EXISTS (SELECT 1 FROM watchman_items i WHERE i.id = ?2 AND i.session_id = ts.id),
			EXISTS (SELECT 1 FROM watchman_starts w WHERE w.target_id = ?1 AND w.item_id = ?2 AND w.item_id != 0 AND w.cause = 'fix'
				AND w.ok = 0 AND w.failed = 0 AND w.session_id = ts.id),
			`+watchmanRestartOwedSQL()+`
		FROM terminal_sessions ts
		WHERE ts.finished_at IS NULL AND ts.kind <> 'shell' AND ts.`+NotDeletingSQL+`
		ORDER BY ts.id`, targetID, itemID, wmTime(now.Add(-WatchmanStartInFlight)), wmTime(now))
	if err != nil {
		return nil, fmt.Errorf("reading the sessions a fix on target %d may meet: %w", targetID, err)
	}
	defer rows.Close()
	var out []WatchmanFixSession
	for rows.Next() {
		var s WatchmanFixSession
		var cwdAt, runStart sql.NullString
		if err := rows.Scan(&s.ID, &s.Folder, &s.AgentCwd, &cwdAt, &runStart, &s.Launching, &s.OwnStart, &s.Restarting); err != nil {
			return nil, fmt.Errorf("reading the sessions a fix on target %d may meet: %w", targetID, err)
		}
		// Parsed, not compared as text: a malformed stamp may sort after any mark.
		at, since := parsedStampOrZero(cwdAt), parsedStampOrZero(runStart)
		if !s.Restarting && (at.IsZero() || since.IsZero() || at.Before(since)) {
			s.AgentCwd = ""
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// parkWatchmanItemTx parks an open item with reason; false when it was
// already done.
func parkWatchmanItemTx(ctx context.Context, tx *sql.Tx, id int64, reason string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, lease_until = NULL, decided_at = ?, `+dropOwnerMerge+`
		WHERE id = ? AND state != 'done'`, reason, wmTime(now), id)
	if err != nil {
		return false, fmt.Errorf("parking watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
