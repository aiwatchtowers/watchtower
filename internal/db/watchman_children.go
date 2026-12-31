package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentkind"
)

// Values of terminal_sessions.target_inherited: where the session's target
// comes from (00287). Any other row holds 0, never bound by inheritance.
const (
	// targetInherited: start_session without a target, or BindArmedChildren,
	// gave the session its parent's target.
	targetInherited = 1
	// targetOnPurpose: SetSessionTargetTx set or cleared the target.
	targetOnPurpose = 2
)

// inheritableTargetsSQL selects the live agent sessions whose target a
// sub-session may take, with that target: one of their own workbench that is
// armed or lies under an armed target. A session armed only by its own row is
// not among them: its target would not cover the sub-session, which Watchman
// then has through its parent only (coveredCTE).
func inheritableTargetsSQL() string {
	return armedTargetsCTE(watchmanArmingTable) + `
	SELECT ts.id, ts.project_id, ts.target_id FROM terminal_sessions ts
	JOIN targets t ON t.id = ts.target_id AND t.project_id = ts.project_id
	WHERE ts.finished_at IS NULL AND ts.` + NotDeletingSQL + ` AND ts.kind <> 'shell'` + agentkind.SQLGuarded("ts.kind") + `
	  AND ts.target_id IN (SELECT id FROM sub)`
}

// InheritableTarget is the target a sub-session of session parent started
// without one gets, so that Watchman covers it (inheritableTargetsSQL); 0 =
// none.
func (db *DB) InheritableTarget(ctx context.Context, parent int64) (int64, error) {
	return inheritableTarget(ctx, db, parent)
}

func inheritableTarget(ctx context.Context, q Querier, parent int64) (int64, error) {
	var target int64
	err := q.QueryRowContext(ctx, `SELECT target_id FROM (`+inheritableTargetsSQL()+`) WHERE id = ?`, parent).Scan(&target)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the armed target of session %d: %w", parent, err)
	}
	return target, nil
}

// InheritedTargetAtStart is the target a sub-session of session parent takes
// from it now, for a start that read target as the parent's a moment ago; 0 =
// none. Read in the transaction that writes the row, so a parent whose target
// changed or was taken back in between passes on what it has, never the old
// one. A finished parent passes on only target itself, while that is still its
// target and armed: the start is then a restart of a sub-session it had.
func InheritedTargetAtStart(ctx context.Context, q Querier, parent, target int64) (int64, error) {
	now, err := inheritableTarget(ctx, q, parent)
	if err != nil || now != 0 {
		return now, err
	}
	err = q.QueryRowContext(ctx, armedTargetsCTE(watchmanArmingTable)+`
		SELECT target_id FROM terminal_sessions WHERE id = ? AND target_id = ? AND finished_at IS NOT NULL AND `+NotDeletingSQL+`
		  AND target_id IN (SELECT id FROM sub)`, parent, target).Scan(&now)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the target of session %d: %w", parent, err)
	}
	return now, nil
}

// BindArmedChildren gives live sub-sessions their parent's target when that
// target is armed or under an armed one, so Watchman covers the sub-session
// in its own right (spec 2026-12-29 §4.3, D16), and answers how many it wrote. It takes a
// sub-session without a target that nobody gave or took one (target_inherited
// 0), and one with an inherited target (1) whose parent has moved to another.
// start_session binds a new one at its start; this pass takes the ones that
// ran before, or whose parent was handed over later. It is one conditional
// UPDATE, so it may run any number of times; a sub-session of a sub-session
// follows on the next pass. Without it the child is covered through its
// parent only (coveredCTE): Watchman answers for it, but starts, merges and
// closes nothing of it.
//
// The other writers of terminal_sessions.target_id, and who wins a race:
//   - the launch insert (CreateTerminalSessionTx here,
//     TerminalSessionQueries.swift in the app) writes the row before this can
//     see it; a launch that names a target is never touched;
//   - SetSessionTargetTx (set_session_target, `workbench session-target`, a
//     hand-over of a session): what it sets always wins, a target and none
//     alike. It marks the row (2), so committed first this matches nothing;
//     committed after, it overwrites and stays. That holds for the owner
//     re-pointing or clearing the session as well;
//   - a deleted target sets the column to NULL (the foreign key), the
//     parent's with it: nothing is bound to a target that is gone. An
//     inherited row keeps its mark and takes the parent's next target.
//
// The parent's arming and target are read inside the statement: a take-back
// that commits first binds nothing, one that commits after leaves the child on
// the target, uncovered with its parent. No status link is written: a link
// means "this session touched the target".
func (db *DB) BindArmedChildren(ctx context.Context) (int, error) {
	res, err := db.ExecContext(ctx, `UPDATE terminal_sessions SET target_id = parent.target_id, target_bound_at = ?, target_inherited = ?2
		FROM (`+inheritableTargetsSQL()+`) parent
		WHERE parent.id = terminal_sessions.parent_session_id
		  AND parent.project_id = terminal_sessions.project_id
		  AND ((terminal_sessions.target_inherited = 0 AND terminal_sessions.target_id IS NULL)
		    OR (terminal_sessions.target_inherited = ?2 AND terminal_sessions.target_id IS NOT parent.target_id))
		  AND terminal_sessions.finished_at IS NULL AND terminal_sessions.`+NotDeletingSQL+`
		  AND terminal_sessions.kind <> 'shell'`+agentkind.SQLGuarded("terminal_sessions.kind"),
		time.Now().UTC().Format(time.RFC3339), targetInherited)
	if err != nil {
		return 0, fmt.Errorf("binding the sub-sessions of armed sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("binding the sub-sessions of armed sessions: %w", err)
	}
	return int(n), nil
}

// SessionTargetInherited reports whether session sessionID is a sub-session
// that got its target from its parent (target_inherited 1). The target's
// leaves are then the parent's to finish and to merge, never the
// sub-session's; a sub-session given a target by name, the parent's too, owns
// it. A parent deleted or being deleted counts as none.
func SessionTargetInherited(ctx context.Context, q Querier, sessionID int64) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM terminal_sessions c JOIN terminal_sessions p ON p.id = c.parent_session_id
		WHERE c.id = ? AND c.target_inherited = ? AND p.`+NotDeletingSQL, sessionID, targetInherited).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading whether session %d inherited its target: %w", sessionID, err)
	}
	return true, nil
}

// WatchmanStartAlone reports whether the next session of a hand-over of session
// sessionID starts only while no other session works on its target: the target
// came from its parent (target_inherited 1, the parent there or not), or the
// row is gone or being deleted, so nobody can say any more that it did not. The
// owed start outlives the row: watchman_items.session_id has no foreign key.
func WatchmanStartAlone(ctx context.Context, q Querier, sessionID int64) (bool, error) {
	var inherited sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT target_inherited FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, sessionID).Scan(&inherited)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading whether session %d inherited its target: %w", sessionID, err)
	}
	return inherited.Int64 == targetInherited, nil
}

// HelperLiveParent is the nearest session above sessionID that still works and
// that Watchman has in its own right (ownArmedSessionsFrom), going up while the
// target is inherited; a parent Watchman restarted counts as the session that
// replaced it. 0 for a session whose target is its own or with nobody such
// above: only a covered session's work is reviewed and merged by Watchman, so
// only then does the work the two do on one branch land with that session's.
func HelperLiveParent(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `WITH RECURSIVE up(id, parent, inherited, depth, hops) AS (
			SELECT id, parent_session_id, target_inherited, 0, 0 FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL+`
			UNION
			SELECT p.id, p.parent_session_id, p.target_inherited, up.depth + 1, up.hops + 1
			FROM up JOIN terminal_sessions p ON p.id = up.parent WHERE up.inherited = ? AND up.hops < 16
			UNION
			SELECT r.id, r.parent_session_id, r.target_inherited, up.depth, up.hops + 1
			FROM up JOIN watchman_starts s ON s.replaces_session_id = up.id AND s.session_id <> 0
			JOIN terminal_sessions r ON r.id = s.session_id WHERE up.depth > 0 AND up.hops < 16
		) SELECT id FROM up WHERE depth > 0 AND id IN (SELECT id FROM (`+ownArmedSessionsFrom()+`))
		ORDER BY depth, id DESC LIMIT 1`, sessionID, targetInherited).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the session above session %d: %w", sessionID, err)
	}
	return id, nil
}

// WatchmanWorkingSession is sessionID, or the session Watchman restarted it
// as, when that one is live and Watchman has it in its own right; 0 = neither is. A session
// already purged is still followed to its replacement.
func WatchmanWorkingSession(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `WITH RECURSIVE me(id, hops) AS (
			SELECT ?, 0
			UNION
			SELECT s.session_id, me.hops + 1 FROM me JOIN watchman_starts s ON s.replaces_session_id = me.id AND s.session_id <> 0
			WHERE me.hops < 16
		) SELECT id FROM me WHERE id IN (SELECT id FROM (`+ownArmedSessionsFrom()+`)) ORDER BY hops DESC LIMIT 1`, sessionID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading whether session %d still works: %w", sessionID, err)
	}
	return id, nil
}

// HelperTarget is the target sessionID has now when it inherited it, else was,
// the one an item of the session was queued with: BindArmedChildren may give
// the session a target, or another one, while the item waits.
func HelperTarget(ctx context.Context, q Querier, sessionID, was int64) (int64, error) {
	var target int64
	err := q.QueryRowContext(ctx, `SELECT target_id FROM terminal_sessions
		WHERE id = ? AND target_inherited = ? AND target_id IS NOT NULL AND `+NotDeletingSQL, sessionID, targetInherited).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return was, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the target of session %d: %w", sessionID, err)
	}
	return target, nil
}

// RetargetWatchmanItem moves a deciding item to target while the caller holds
// its lease; false when the lease is stale.
func (db *DB) RetargetWatchmanItem(id int64, lease time.Time, target int64) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET target_id = ? WHERE id = ? AND state = 'deciding' AND lease_until = ?`,
		wmNullID(target), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("moving watchman item %d to target %d: %w", id, target, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// The merge a helper's approved review still owes, kept in the error of its
// done review_code item. While a covered parent works on the helper's branch
// the merge waits for that parent (HelperMergeWaits); when the parent goes
// without landing the work the merge is queued and the mark says so
// (HelperMergeLeft). The mark carries the parent and the branch, so it reads
// the same after a restart and after either session is purged.
//
// Writers: the Approve writes the first with the outcome, in one transaction;
// QueueLeftHelperMerge swaps it for the second (so does ParkLeftBranch, with
// the owner's card), and a parent's approval that holds the work clears it
// (SetWatchmanItemError). All are compare-and-sets on the first, so one of
// them wins and the others write nothing. The held part has its own writers,
// see watchman_left_branch.go.
const (
	helperMergeWaits  = "the merge waits for session #"
	helperMergeLeft   = "the merge was left by session #"
	helperMergeVia    = " held by session #"
	helperMergeTarget = " on target #"
	helperMergeBranch = " on branch "
)

// HelperMergeMark is the mark of a merge that waits for session Parent on
// Branch.
type HelperMergeMark struct {
	Parent int64
	// Via is the session Watchman has the helper through and Target that one's
	// target, when it has it through its parent only; 0 = none.
	Via, Target int64
	Branch      string
}

func (m HelperMergeMark) String() string {
	held := ""
	if m.Via != 0 {
		held = helperMergeVia + strconv.FormatInt(m.Via, 10) + helperMergeTarget + strconv.FormatInt(m.Target, 10)
	}
	return helperMergeWaits + strconv.FormatInt(m.Parent, 10) + held + helperMergeBranch + m.Branch
}

// left is the mark of the same merge once its parent left it.
func (m HelperMergeMark) left() string {
	return helperMergeLeft + strconv.FormatInt(m.Parent, 10) + helperMergeBranch + m.Branch
}

// ReadHelperMergeWaits reads a HelperMergeMark back; ok false for another
// text.
func ReadHelperMergeWaits(mark string) (m HelperMergeMark, ok bool) {
	rest, ok := strings.CutPrefix(mark, helperMergeWaits)
	if !ok {
		return m, false
	}
	head, branch, ok := strings.Cut(rest, helperMergeBranch)
	if !ok {
		return m, false
	}
	parent, held, isHeld := strings.Cut(head, helperMergeVia)
	var errs [3]error
	m.Branch = branch
	m.Parent, errs[0] = strconv.ParseInt(parent, 10, 64)
	if isHeld {
		via, target, _ := strings.Cut(held, helperMergeTarget)
		m.Via, errs[1] = strconv.ParseInt(via, 10, 64)
		m.Target, errs[2] = strconv.ParseInt(target, 10, 64)
	}
	if errors.Join(errs[:]...) != nil {
		return HelperMergeMark{}, false
	}
	return m, true
}

// HelperMergeWaits is the mark of a merge that waits for session parent, which
// works on branch.
func HelperMergeWaits(parent int64, branch string) string {
	return HelperMergeMark{Parent: parent, Branch: branch}.String()
}

// ParseHelperMergeWaits reads HelperMergeWaits back; ok false for another text.
func ParseHelperMergeWaits(mark string) (parent int64, branch string, ok bool) {
	m, ok := ReadHelperMergeWaits(mark)
	return m.Parent, m.Branch, ok
}

// WaitingHelperMerges lists the approved reviews whose merge waits for the
// helper's parent (HelperMergeWaits), oldest first.
func (db *DB) WaitingHelperMerges(ctx context.Context) ([]WatchmanItem, error) {
	return db.watchmanItemsWhere(ctx, `kind = 'review_code' AND state = 'done' AND outcome = 'approved'
		AND substr(error, 1, ?) = ? ORDER BY id`, len(helperMergeWaits), helperMergeWaits)
}

// QueueLeftHelperMerge queues merge, the merge item of review's round, and
// turns review's waiting mark into the left one, in one transaction. queued is
// false, with nothing written, when the mark is no longer there, the item
// was taken back meanwhile (WATCHMAN-04), or Watchman has its session through
// the parent only by now, whatever target the item was queued with.
func (db *DB) QueueLeftHelperMerge(review, merge WatchmanItem) (queued bool, err error) {
	mark, ok := ReadHelperMergeWaits(review.Error)
	if !ok {
		return false, fmt.Errorf("releasing the merge of watchman item %d: unreadable mark %q", review.ID, review.Error)
	}
	left := mark.left()
	err = db.WithTx(func(tx *sql.Tx) error {
		armed, err := WatchmanItemArmedTx(tx, merge.SessionID, merge.TargetID)
		if err != nil || !armed {
			return err
		}
		if via, _, err := WatchmanHeldThrough(context.Background(), tx, merge.SessionID); err != nil || via != 0 {
			return err
		}
		res, err := tx.Exec(`UPDATE watchman_items SET error = ? WHERE id = ? AND state = 'done' AND error = ?`, left, review.ID, review.Error)
		if err != nil {
			return fmt.Errorf("releasing the merge of watchman item %d: %w", review.ID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		queued = true
		_, _, err = QueueWatchmanMergeTx(tx, merge)
		return err
	})
	return queued && err == nil, err
}

// HelperMergeWasLeft reports whether round is a helper's whose merge its
// parent left behind (QueueLeftHelperMerge).
func HelperMergeWasLeft(ctx context.Context, q Querier, round int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_items WHERE kind = 'review_code' AND state = 'done'
		AND round_id = ? AND substr(error, 1, ?) = ?`, round, len(helperMergeLeft), helperMergeLeft).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading who left the merge of round %d: %w", round, err)
	}
	return n > 0, nil
}

// OtherRoundMerges lists the merge items of approved rounds that other
// sessions of the workbench did on branch, newest first, without the
// superseded ones.
func (db *DB) OtherRoundMerges(ctx context.Context, workbenchID, sessionID int64, branch string) ([]WatchmanItem, error) {
	return db.watchmanItemsWhere(ctx, `kind = 'merge' AND ref_kind = 'round' AND workbench_id = ? AND COALESCE(session_id, 0) <> ?
		AND question = ? AND outcome <> 'superseded' ORDER BY id DESC`, workbenchID, sessionID, branch)
}

func (db *DB) watchmanItemsWhere(ctx context.Context, where string, args ...any) ([]WatchmanItem, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+watchmanItemCols+` FROM watchman_items WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("listing watchman items: %w", err)
	}
	defer rows.Close()
	var out []WatchmanItem
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}
