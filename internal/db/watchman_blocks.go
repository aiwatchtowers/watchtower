package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The writes of Watchman's own pass over the blocked tasks
// (watchmanact.Twin.CheckBlocks, spec 2026-12-25-watchman-fewer-handoffs part
// 3, "Blocks end by themselves").

// guardReminded is the delivery of an owner's stop whose agent was reminded of
// the pass; a new pass empties it (AllowGuardStopTx).
const guardReminded = "reminded"

// HeldLeavesAfter lists at most limit workbench tasks behind the id after that
// something holds and that have no live sub-target, by id. A hold that came
// from a plan is left out: it asks nobody, and EndedPlanHolds finds its end.
func (db *DB) HeldLeavesAfter(ctx context.Context, after int64, limit int) ([]int64, error) {
	return db.idList(ctx, "the held tasks", `SELECT t.id FROM targets t WHERE t.id > ? AND t.project_id IS NOT NULL AND t.blocked_by_plan = 0 AND `+TargetHeldSQL("t")+`
		AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed') ORDER BY t.id LIMIT ?`, after, limit)
}

// TargetGoesOn reports that nothing holds targetID and it is not closed.
func (db *DB) TargetGoesOn(targetID int64) (goes bool, err error) {
	err = db.QueryRow(`SELECT EXISTS (SELECT 1 FROM targets t WHERE t.id = ? AND t.status NOT IN ('done', 'dismissed') AND NOT (`+TargetHeldSQL("t")+`))`, targetID).Scan(&goes)
	if err != nil {
		return false, fmt.Errorf("reading target %d: %w", targetID, err)
	}
	return goes, nil
}

func (db *DB) idList(ctx context.Context, what, query string, args ...any) (list []int64, err error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("listing %s: %w", what, err)
		}
		list = append(list, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing %s: %w", what, err)
	}
	return list, nil
}

// StampNeedsOwnerTx stores since when targetID needs the owner and the text he
// is told; a task stamped before keeps its stamp.
func (db *DB) StampNeedsOwnerTx(tx *sql.Tx, targetID int64, text string, now time.Time) error {
	if _, err := tx.Exec(`UPDATE targets SET needs_owner_at = ?, needs_owner_text = ? WHERE id = ? AND needs_owner_at IS NULL`, wmTime(now), text, targetID); err != nil {
		return fmt.Errorf("noting that target %d needs the owner: %w", targetID, err)
	}
	return nil
}

// UnaskTargetBlock takes back the question AskTargetBlockTx noted at asked: it
// reached nobody.
func (db *DB) UnaskTargetBlock(targetID int64, asked time.Time) error {
	if _, err := db.Exec(`UPDATE targets SET blocked_asked_at = NULL WHERE id = ? AND blocked_asked_at = ?`, targetID, wmTime(asked)); err != nil {
		return fmt.Errorf("taking back the question about target %d: %w", targetID, err)
	}
	return nil
}

// guardReturnAfter is how long after its end an unused pass still may be taken:
// the agent's hook reads its clock before it waits for the write lock, within
// its 5 seconds.
const guardReturnAfter = 10 * time.Second

// unusedPassSQL is an owner's pass that ran out unused by ?1, which is
// guardReturnAfter ago, and whose stop is still marked as answered.
var unusedPassSQL = `pass_by = '` + GuardByOwner + `' AND owner_done_at IS NOT NULL AND ` + GuardStopOpenSQL("?1")

// UnusedGuardPasses lists at most limit stops behind the id after whose
// owner's pass ran out unused and that ReturnGuardStopTx has not opened again.
func (db *DB) UnusedGuardPasses(ctx context.Context, after int64, now time.Time, limit int) ([]int64, error) {
	return db.idList(ctx, "the unused passes", `SELECT id FROM watchman_items WHERE id > ?2 AND `+unusedPassSQL+` ORDER BY id LIMIT ?3`,
		wmTime(now.Add(-guardReturnAfter)), after, limit)
}

// WaitingGuardPasses lists at most limit stops behind the id after whose
// owner's pass is unused for at least wait and still runs, for one reminder
// each. The line about the pass comes first: a stop whose line waits, or was
// typed less than wait ago, is left out, and one whose task was closed since.
func (db *DB) WaitingGuardPasses(ctx context.Context, after int64, wait time.Duration, now time.Time, limit int) ([]WatchmanItem, error) {
	return db.guardStops(ctx, `SELECT `+watchmanItemCols+` FROM watchman_items i WHERE kind = 'guard' AND pass_by = '`+GuardByOwner+`' AND pass_used_at IS NULL
		AND guard_text != '' AND delivery != '`+guardReminded+`' AND datetime(pass_until) > datetime(?1) AND datetime(pass_until) <= datetime(?2)
		AND NOT EXISTS (SELECT 1 FROM targets t WHERE t.id = i.guard_task AND t.status IN ('done', 'dismissed'))
		AND NOT EXISTS (SELECT 1 FROM watchman_lines l WHERE l.session_id = i.session_id AND l.line LIKE '`+WatchmanAllowedLine+`%'
			AND datetime(l.created_at, ?3) = datetime(i.pass_until) AND (l.delivered_at IS NULL OR datetime(l.delivered_at) > datetime(?4)))
		AND i.id > ?5 ORDER BY i.id LIMIT ?6`,
		wmTime(now), wmTime(now.Add(GuardPassFor-wait)), fmt.Sprintf("+%d seconds", int(GuardPassFor.Seconds())), wmTime(now.Add(-wait)), after, limit)
}

func (db *DB) guardStops(ctx context.Context, query string, args ...any) (out []WatchmanItem, err error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("reading the owner's passes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		if err != nil {
			return nil, fmt.Errorf("reading an owner's pass: %w", err)
		}
		out = append(out, *it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the owner's passes: %w", err)
	}
	return out, nil
}

// RemindGuardPassTx notes that the agent of stop itemID is reminded of its
// pass; false when it was before, or the pass was used or ran out.
func (db *DB) RemindGuardPassTx(tx *sql.Tx, itemID int64, now time.Time) (bool, error) {
	res, err := tx.Exec(`UPDATE watchman_items SET delivery = '`+guardReminded+`' WHERE id = ? AND pass_by = '`+GuardByOwner+`' AND pass_used_at IS NULL
		AND delivery != '`+guardReminded+`' AND datetime(pass_until) > datetime(?)`, itemID, wmTime(now))
	if err != nil {
		return false, fmt.Errorf("noting the reminder of stop %d: %w", itemID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UnremindGuardPass takes back a reminder that reached nobody.
func (db *DB) UnremindGuardPass(itemID int64) error {
	if _, err := db.Exec(`UPDATE watchman_items SET delivery = '' WHERE id = ? AND delivery = '`+guardReminded+`'`, itemID); err != nil {
		return fmt.Errorf("taking back the reminder of stop %d: %w", itemID, err)
	}
	return nil
}

// ReturnGuardStopTx opens the stop itemID again for the owner: his pass ran out
// unused. The task the pass set free is held again with step
// (holdTargetAgainTx), but only where Watchman may still act (WATCHMAN-04).
// Nothing is written for a stop that was used or answered meanwhile.
func (db *DB) ReturnGuardStopTx(tx *sql.Tx, itemID int64, step string, now time.Time) error {
	var session, task int64
	err := tx.QueryRow(`UPDATE watchman_items SET owner_done_at = NULL WHERE id = ?2 AND `+unusedPassSQL+`
		RETURNING COALESCE(session_id, 0), COALESCE(guard_task, 0)`, wmTime(now.Add(-guardReturnAfter)), itemID).Scan(&session, &task)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("opening the stop %d again: %w", itemID, err)
	}
	return db.holdStopsTaskTx(tx, session, task, step, now)
}

func (db *DB) holdStopsTaskTx(tx *sql.Tx, session, task int64, step string, now time.Time) error {
	if task == 0 {
		return nil
	}
	if armed, err := WatchmanItemCoveredTx(tx, session, task); err != nil || !armed {
		return err
	}
	return db.holdTargetAgainTx(tx, task, step, now)
}

// OpenMergePasses lists the owner's passes for a merge that are not used and
// still run, by id.
func (db *DB) OpenMergePasses(ctx context.Context, now time.Time) ([]WatchmanItem, error) {
	return db.guardStops(ctx, `SELECT `+watchmanItemCols+` FROM watchman_items WHERE kind = 'guard' AND pass_by = '`+GuardByOwner+`' AND pass_used_at IS NULL
		AND merge_pr != '' AND datetime(pass_until) > datetime(?) ORDER BY id`, wmTime(now))
}

// WithdrawMergePassTx takes back the owner's pass of the merge it, whose pull
// request is not what he allowed any more but fresh: the stop is open again and
// asks about that, and holds its task again as ReturnGuardStopTx does, with
// step's words. told is what the agent hears, once, when it may have read of
// the yes and its session is handed over still; a yes it surely has not read is
// not typed any more. withdrawn is false, and nothing is written, when the pass
// was used or answered meanwhile.
func (db *DB) WithdrawMergePassTx(tx *sql.Tx, it WatchmanItem, fresh GuardPR, step func() (string, error), told string, now time.Time) (withdrawn bool, err error) {
	if it.MergePR == nil || it.PassUntil == nil {
		return false, fmt.Errorf("stop %d has no pass for a merge", it.ID)
	}
	var session, task int64
	err = tx.QueryRow(`UPDATE watchman_items SET pass_by = '', pass_until = NULL, delivery = '', owner_done_at = NULL
		WHERE id = ? AND pass_by = '`+GuardByOwner+`' AND pass_used_at IS NULL AND pass_until = ?
		RETURNING COALESCE(session_id, 0), COALESCE(guard_task, 0)`, it.ID, wmTime(*it.PassUntil)).Scan(&session, &task)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("taking back the pass of stop %d: %w", it.ID, err)
	}
	if stored, err := db.StoreGuardPRTx(tx, it.ID, *it.MergePR, fresh); err != nil || !stored {
		return false, cmp.Or(err, fmt.Errorf("the pull request of stop %d changed meanwhile", it.ID))
	}
	words, err := step()
	if err != nil {
		return false, err
	}
	if err := db.holdStopsTaskTx(tx, session, task, words, now); err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE watchman_lines SET delivered_at = ?1, delivery = '`+WatchmanLineOver+`' WHERE delivered_at IS NULL AND item_id IS NULL AND session_id = ?2
		AND line LIKE '`+WatchmanAllowedLine+`%' AND datetime(created_at, ?3) = datetime(?4)`, wmTime(now), session, fmt.Sprintf("+%d seconds", int(GuardPassFor.Seconds())), wmTime(*it.PassUntil))
	if err != nil {
		return false, fmt.Errorf("ending the line about stop %d: %w", it.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err == nil, err
	}
	if armed, err := WatchmanItemCoveredTx(tx, session, 0); err != nil || !armed {
		return err == nil, err
	}
	_, err = db.AddWatchmanOwnLineTx(tx, session, it.ID, told, now)
	return err == nil, err
}

// holdTargetAgainTx holds targetID for the owner with step, as before his
// unused pass set it free: by the status, or by the step alone on a board where
// `blocked` is turned off. A task that is held already keeps what holds it and
// only loses its stamp, since the owner has a new question; a closed one, one
// with live sub-targets and one that is gone stay as they are. The step has no
// why: no agent gave one.
func (db *DB) holdTargetAgainTx(tx *sql.Tx, targetID int64, step string, now time.Time) error {
	var workbench int64
	var closed, held bool
	err := tx.QueryRow(`SELECT COALESCE(t.project_id, 0), `+TargetHeldSQL("t")+`,
			t.status IN ('done', 'dismissed') OR EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed')
		FROM targets t WHERE t.id = ?`, targetID).Scan(&workbench, &held, &closed)
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && closed:
		return nil
	case err != nil:
		return fmt.Errorf("reading target %d: %w", targetID, err)
	case held:
		if _, err := tx.Exec(`UPDATE targets SET needs_owner_at = NULL, needs_owner_text = '' WHERE id = ?`, targetID); err != nil {
			return fmt.Errorf("holding target %d again: %w", targetID, err)
		}
		return nil
	}
	board, err := getBoardColumnsOn(tx, workbench)
	if err != nil {
		return err
	}
	if !board.IsHidden("blocked") {
		if err := db.UpdateTargetStatusAsTx(tx, int(targetID), "blocked", ActorSystem); err != nil {
			return err
		}
	}
	return db.SetTargetBlockTx(tx, targetID, &TargetBlock{Who: "owner", Step: step, At: &now})
}
