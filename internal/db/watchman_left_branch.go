package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The approved branch of a sub-session Watchman has through its parent only
// (spec 4.3a). The Approve queues no merge: it leaves a HelperMergeMark with
// the parent's id, and the parent takes the branch. The mark ends when the
// parent has the work (SetWatchmanItemError), when the sub-session is covered
// in its own right by then (QueueLeftHelperMerge), or when the parent is gone
// without it (ParkLeftBranch). The three are compare-and-sets on the mark, so
// one of them wins and the others write nothing. The owner's hand-over of the
// sub-session itself wins over the card: ParkLeftBranch then writes nothing.
//
// The mark also says through which session Watchman has the sub-session. A
// deleted parent takes parent_session_id with it, and with that the cover;
// its arming stays until the upkeep, which leaves the row while a mark names
// it (watchmanSessionArmingPrunedSQL). So a pass still tells a deleted parent
// (HelperMergeHeld: one card) from one taken back, whose row the Take back
// removed (nothing is written). Three more write the held part, all by
// compare-and-set: the pass, when the cover moved (SetWatchmanItemError), a
// Take back of the sub-session itself (ReleaseHeldMergesTx), which drops it,
// and the start of a review (NoteHeldReview), before there is an approval:
// the parent may go while the twin decides, and the Approve then still knows
// whose the branch was. That note has no branch and ends with the review's
// outcome, which overwrites it. It keeps the arming row only while the
// review's lease runs (helperMergeHoldsSQL): a review whose process died and
// whose session finished is never leased again, and its note would keep the
// row for ever.

// helperMergeOwedSQL is true for a watchman_items row (alias wi) that is an
// approved review whose merge still waits.
const helperMergeOwedSQL = `wi.kind = 'review_code' AND wi.state = 'done' AND wi.outcome = 'approved' AND wi.error LIKE '` + helperMergeWaits + `%'`

// heldThroughMarkSQL is true when a mark that marked selects
// (helperMergeNotedSQL or helperMergeHoldsSQL) names session, an SQL
// expression, as the one Watchman has its sub-session through.
func heldThroughMarkSQL(marked, session string) string {
	return `EXISTS (SELECT 1 FROM watchman_items wi WHERE (` + marked + `)
		AND wi.error LIKE '%` + helperMergeVia + `' || ` + session + ` || '` + helperMergeTarget + `%')`
}

// helperMergeNotedSQL is helperMergeOwedSQL or a review being decided with
// NoteHeldReview's note.
const helperMergeNotedSQL = `(` + helperMergeOwedSQL + `)
	OR (wi.kind = 'review_code' AND wi.state = 'deciding' AND wi.error LIKE '` + helperMergeWaits + `%')`

// helperMergeHoldsSQL is helperMergeNotedSQL with the review's lease still
// running. It binds one positional ?: the time now (wmTime). A lease is over
// from the second LeaseArmedWatchmanItem may take the item again.
const helperMergeHoldsSQL = `(` + helperMergeNotedSQL + `) AND (wi.state <> 'deciding' OR wi.lease_until >= ?)`

// NoteHeldReview writes on a leased review through which session Watchman has
// its sub-session, when it has it through the parent only, and clears the note
// of an attempt that died when it no longer does. covered is whether Watchman
// has the session at all. The arming row the note names stays while the
// review's lease runs (watchmanSessionArmingPrunedSQL). With the lease lost nothing is
// written.
func (db *DB) NoteHeldReview(ctx context.Context, it WatchmanItem) (covered bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		if covered, err = WatchmanItemCoveredTx(tx, it.SessionID, it.TargetID); err != nil || !covered {
			return err
		}
		via, target, err := WatchmanHeldThrough(ctx, tx, it.SessionID)
		if err != nil {
			return err
		}
		note := ""
		if via != 0 {
			parent, err := ParentSessionID(ctx, tx, it.SessionID)
			if err != nil {
				return err
			}
			note = HelperMergeMark{Parent: parent, Via: via, Target: target}.String()
		} else if _, stale := ReadHelperMergeWaits(it.Error); !stale {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET error = ? WHERE id = ? AND state = 'deciding' AND lease_until = ?`,
			note, it.ID, wmTime(*it.LeaseUntil)); err != nil {
			return fmt.Errorf("noting what covers watchman item %d: %w", it.ID, err)
		}
		return nil
	})
	return covered && err == nil, err
}

// HeldReviewNoteTx is what NoteHeldReview wrote on item id; ok false = nothing.
func HeldReviewNoteTx(ctx context.Context, tx *sql.Tx, id int64) (m HelperMergeMark, ok bool, err error) {
	var note string
	if err := tx.QueryRowContext(ctx, `SELECT error FROM watchman_items WHERE id = ?`, id).Scan(&note); err != nil {
		return m, false, fmt.Errorf("reading what covered watchman item %d: %w", id, err)
	}
	m, ok = ReadHelperMergeWaits(note)
	return m, ok, nil
}

// WatchmanHeldThrough is the session Watchman has sessionID (finished or not)
// through and that one's target now, when it has it through its parent only;
// via 0 = covered in its own right, or not at all. An item's own target does
// not count: the session may have left it.
func WatchmanHeldThrough(ctx context.Context, q Querier, sessionID int64) (via, target int64, err error) {
	err = q.QueryRowContext(ctx, armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+`
		SELECT covered.via, COALESCE(ts.target_id, 0) FROM covered JOIN terminal_sessions ts ON ts.id = covered.via
		WHERE covered.id = ? AND covered.via <> covered.id AND ts.`+NotDeletingSQL+` LIMIT 1`, sessionID).Scan(&via, &target)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, fmt.Errorf("reading what covers session %d: %w", sessionID, err)
	}
	return via, target, nil
}

// HelperMergeHeld reports whether the session m names as the cover still has
// Watchman's arming, though the sub-session is no longer below it: a session
// between them, or that one, was deleted. One no longer listed counts with
// the target it had, unless that is deleted too; its own row and that
// target's go only with a Take back or a reached goal.
func HelperMergeHeld(ctx context.Context, q Querier, m HelperMergeMark) (bool, error) {
	if m.Via == 0 {
		return false, nil
	}
	var listed, targetGone bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL+`),
		NOT EXISTS (SELECT 1 FROM targets WHERE id = ?)`, m.Via, m.Target).Scan(&listed, &targetGone); err != nil {
		return false, fmt.Errorf("reading session %d: %w", m.Via, err)
	}
	target := m.Target
	if listed || targetGone {
		target = 0 // the one it has now; its own row counts either way
	}
	return watchmanItemArmed(func(query string, args ...any) *sql.Row { return q.QueryRowContext(ctx, query, args...) }, m.Via, target)
}

// ReleaseHeldMergesTx is the part of a Take back of sessions in their
// approved branches: a branch still held through another session is noted so,
// and any other is held by none, so a parent deleted earlier leaves no card
// after it.
func ReleaseHeldMergesTx(ctx context.Context, tx *sql.Tx, sessions []int64) error {
	for _, id := range sessions {
		via, target, err := WatchmanHeldThrough(ctx, tx, id)
		if err != nil {
			return err
		}
		marks, err := waitingMarksTx(tx, id)
		if err != nil {
			return err
		}
		for item, mark := range marks {
			m, ok := ReadHelperMergeWaits(mark)
			if !ok {
				continue
			}
			m.Via, m.Target = via, target
			if _, err := tx.Exec(`UPDATE watchman_items SET error = ? WHERE id = ? AND error = ?`, m.String(), item, mark); err != nil {
				return fmt.Errorf("releasing the approved branch of session %d: %w", id, err)
			}
		}
	}
	return nil
}

// waitingMarksTx maps sessionID's approved reviews whose merge waits, and its
// review being decided, to their marks.
func waitingMarksTx(tx *sql.Tx, sessionID int64) (map[int64]string, error) {
	rows, err := tx.Query(`SELECT wi.id, wi.error FROM watchman_items wi WHERE wi.session_id = ? AND (`+helperMergeNotedSQL+`)`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading the approved branches of session %d: %w", sessionID, err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var mark string
		if err := rows.Scan(&id, &mark); err != nil {
			return nil, fmt.Errorf("reading the approved branches of session %d: %w", sessionID, err)
		}
		out[id] = mark
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the approved branches of session %d: %w", sessionID, err)
	}
	return out, nil
}

// ParentSessionID is the parent of sessionID, 0 = none.
func ParentSessionID(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(parent_session_id, 0) FROM terminal_sessions WHERE id = ?`, sessionID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the parent of session %d: %w", sessionID, err)
	}
	return id, nil
}

// ReplacedSession is one session of a chain of restarts
// (SessionWithReplacements).
type ReplacedSession struct {
	ID int64
	// Live is a session that is listed and not finished, Leaving one that is
	// not finished and being deleted, which may still be undone. Both false:
	// it finished or its row is gone.
	Live, Leaving bool
}

// SessionWithReplacements is sessionID and every session that replaced it,
// directly or through others, in that order, handed over or not. It follows
// both links of a replacement: a stall restart's watchman_starts row and the
// row a check-in's restart leaves on the old session.
func SessionWithReplacements(ctx context.Context, q Querier, sessionID int64) ([]ReplacedSession, error) {
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE me(id, hops) AS (
			SELECT ?, 0
			UNION
			SELECT s.session_id, me.hops + 1 FROM me JOIN watchman_starts s ON s.replaces_session_id = me.id AND s.session_id <> 0
			WHERE me.hops < 16
			UNION
			SELECT a.replaced_by_session_id, me.hops + 1 FROM me JOIN watchman_arming a ON a.scope = 'session' AND a.ref_id = me.id
			WHERE a.replaced_by_session_id <> 0 AND me.hops < 16
		), chain(id, hops) AS (SELECT id, MAX(hops) FROM me GROUP BY id)
		SELECT chain.id,
			EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.id = chain.id AND ts.finished_at IS NULL AND ts.`+NotDeletingSQL+`),
			EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.id = chain.id AND ts.finished_at IS NULL AND NOT ts.`+NotDeletingSQL+`)
		FROM chain ORDER BY chain.hops, chain.id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading what replaced session %d: %w", sessionID, err)
	}
	defer rows.Close()
	var out []ReplacedSession
	for rows.Next() {
		var s ReplacedSession
		if err := rows.Scan(&s.ID, &s.Live, &s.Leaving); err != nil {
			return nil, fmt.Errorf("reading what replaced session %d: %w", sessionID, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading what replaced session %d: %w", sessionID, err)
	}
	return out, nil
}

// LiveSessionOrReplacement is sessionID, or the newest session that replaced
// it, when that one is live, handed over or not; 0 = none is.
func LiveSessionOrReplacement(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	chain, err := SessionWithReplacements(ctx, q, sessionID)
	if err != nil {
		return 0, err
	}
	for _, s := range slices.Backward(chain) {
		if s.Live {
			return s.ID, nil
		}
	}
	return 0, nil
}

// ApprovedHeads lists the head commits of sessionID's approved rounds, newest
// first. A deleted session's rounds no longer name it; the review items that
// approved them do.
func (db *DB) ApprovedHeads(ctx context.Context, sessionID int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT head_sha FROM review_rounds
		WHERE outcome = 'approved' AND head_sha <> '' AND (session_id = ?1 OR id IN (
			SELECT round_id FROM watchman_items WHERE session_id = ?1 AND kind = 'review_code' AND round_id IS NOT NULL))
		ORDER BY id DESC`, sessionID)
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
// no longer there, the work was taken back meanwhile (WATCHMAN-04), or the
// sub-session was handed over by itself: the mark then stays, and the next
// pass queues the merge (QueueLeftHelperMerge).
func (db *DB) ParkLeftBranch(review, merge WatchmanItem, reason string, now time.Time) (parked bool, err error) {
	mark, ok := ReadHelperMergeWaits(review.Error)
	if !ok {
		return false, fmt.Errorf("parking the branch of watchman item %d: unreadable mark %q", review.ID, review.Error)
	}
	merge.CreatedAt = now
	left := mark.left()
	err = db.WithTx(func(tx *sql.Tx) error {
		own, err := WatchmanItemArmedTx(tx, merge.SessionID, 0)
		if err != nil || own {
			return err
		}
		via, _, err := WatchmanHeldThrough(context.Background(), tx, merge.SessionID)
		if err != nil {
			return err
		}
		if via == 0 {
			if held, err := HelperMergeHeld(context.Background(), tx, mark); err != nil || !held {
				return err
			}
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
// Watchman leaves to the parent: it does not have the session in its own right,
// by the target the session has now; "" = none.
func (db *DB) BranchLeftToParent(ctx context.Context, sessionID int64) (string, error) {
	var mark string
	err := db.QueryRowContext(ctx, `SELECT wi.error FROM watchman_items wi WHERE wi.session_id = ? AND `+helperMergeOwedSQL+`
		ORDER BY wi.id DESC LIMIT 1`, sessionID).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the approved branch of session %d: %w", sessionID, err)
	}
	own, err := db.WatchmanItemArmed(sessionID, 0)
	if err != nil || own {
		return "", err
	}
	m, _ := ReadHelperMergeWaits(mark)
	return m.Branch, nil
}
