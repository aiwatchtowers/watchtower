package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The goal judge's reads and triggers (watchman mode spec §5). The verdicts
// themselves are written only by internal/watchmanact/judge.go (WATCHMAN-07);
// here is when a run is due, what it covers and what reaching a goal disarms.

// WatchmanJudgeDelay lets a burst of changes settle into one judge run.
const WatchmanJudgeDelay = 2 * time.Minute

// watchmanGoalOwnCTE is goal ?1's target and its descendants, except the
// subtree of a descendant with a goal of its own (that one answers to its own
// goal).
const watchmanGoalOwnCTE = `WITH RECURSIVE own(id) AS (
		SELECT ?1
		UNION
		SELECT t.id FROM targets t JOIN own ON t.parent_id = own.id
		WHERE NOT EXISTS (SELECT 1 FROM watchman_goals g WHERE g.target_id = t.id)
	)`

// watchmanUpLimit is how many parent links watchmanUpCTE follows.
const watchmanUpLimit = "64"

// watchmanUpCTE is target ?1 and its ancestors; UNION ends the walk on a
// (id, depth) already seen and the depth bound ends a parent loop.
const watchmanUpCTE = `WITH RECURSIVE up(id, depth) AS (
		SELECT ?1, 0
		UNION
		SELECT t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id
		WHERE t.parent_id IS NOT NULL AND up.depth < ` + watchmanUpLimit + `
	)`

// markGoalsDueOn makes the judge due, WatchmanJudgeDelay after now, for the
// goal of targetID and of every target above it. A due time that is earlier
// stays; a reached goal is left alone. The Desktop's own moves make the same
// write: TargetQueries.markWatchmanGoalsDue (Swift), change them together.
func markGoalsDueOn(q sqlExecer, targetID int64, now time.Time) error {
	if _, err := q.Exec(watchmanUpCTE+` UPDATE watchman_goals SET judge_due_at = ?2
		WHERE target_id IN (SELECT id FROM up) AND reached_at IS NULL AND (judge_due_at IS NULL OR judge_due_at > ?2)`,
		targetID, wmTime(now.Add(WatchmanJudgeDelay))); err != nil {
		return fmt.Errorf("making the judge due over target %d: %w", targetID, err)
	}
	return nil
}

// markGoalsDueOnParents is the task list's trigger (spec 5.5): a task was
// created under parents, moved from one to another, or deleted from under one.
// It makes the judge due for the goals over each of them; a top-level place
// (not Valid) has none.
// The caller's transaction is the one that writes the task.
func markGoalsDueOnParents(q sqlExecer, parents ...sql.NullInt64) error {
	now := time.Now()
	for _, p := range parents {
		if !p.Valid {
			continue
		}
		if err := markGoalsDueOn(q, p.Int64, now); err != nil {
			return err
		}
	}
	return nil
}

// judgeWorthy reports whether a target's move from one status to another can
// change a goal's verdicts: a task is done or dismissed, or its review ended.
func judgeWorthy(from, to string) bool {
	return from != to && (to == "done" || to == "dismissed" || from == "in_review")
}

// MarkWatchmanGoalsDueAtIdle makes the judge due for the goals over targetID
// when its agent stopped at stoppedAt. Each goal is checked over its own plan
// (WatchmanGoalTasks): with a task left to do there (todo, in progress,
// blocked or snoozed, or in review and held by a step), the agent's own one included, it waits. A goal without
// tasks has only the agent's stop to go by. One stop gives one run: a goal
// that is already due, or was judged after the stop, is left alone.
func (db *DB) MarkWatchmanGoalsDueAtIdle(ctx context.Context, targetID int64, stoppedAt, now time.Time) error {
	if _, err := db.ExecContext(ctx, watchmanUpCTE+`, tree(root, id) AS (
			SELECT target_id, target_id FROM watchman_goals WHERE target_id IN (SELECT id FROM up)
			UNION
			SELECT tree.root, t.id FROM targets t JOIN tree ON t.parent_id = tree.id
		)
		UPDATE watchman_goals SET judge_due_at = ?2
		WHERE target_id IN (SELECT id FROM up) AND reached_at IS NULL AND judge_due_at IS NULL
		  AND (judged_at IS NULL OR judged_at <= ?3)
		  AND NOT EXISTS (SELECT 1 FROM tree JOIN targets ON targets.id = tree.id
			WHERE tree.root = watchman_goals.target_id AND tree.id <> tree.root
			  AND (targets.status IN ('todo', 'in_progress', 'blocked', 'snoozed') OR `+TargetHeldSQL("targets")+`) AND `+watchmanLeafSQL+`)`,
		targetID, wmTime(now.Add(WatchmanJudgeDelay)), wmTime(stoppedAt)); err != nil {
		return fmt.Errorf("making the judge due for the idle session of target %d: %w", targetID, err)
	}
	return nil
}

// CatchUpWatchmanGoalsDue makes the judge due for every goal something moved
// under since its last run and no trigger saw: a task's status written past
// setTargetStatusOn (the Desktop), a merge of Watchman's that moved no task
// (the umbrella landed), or a review round that ended and left its task in
// review (a round of a session on the tree, or of a branch of the tree).
func (db *DB) CatchUpWatchmanGoalsDue(ctx context.Context, now time.Time) error {
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE tree(root, id) AS (
			SELECT target_id, target_id FROM watchman_goals WHERE judge_due_at IS NULL AND reached_at IS NULL AND judged_at IS NOT NULL
			UNION
			SELECT tree.root, t.id FROM targets t JOIN tree ON t.parent_id = tree.id
		)
		UPDATE watchman_goals SET judge_due_at = ?1
		WHERE judge_due_at IS NULL AND reached_at IS NULL AND (
			EXISTS (SELECT 1 FROM tree JOIN target_status_history h ON h.target_id = tree.id
				WHERE tree.root = watchman_goals.target_id AND h.changed_at >= watchman_goals.judged_at
				  AND (h.to_status IN ('done', 'dismissed') OR h.from_status = 'in_review') AND h.to_status IS NOT h.from_status)
			OR EXISTS (SELECT 1 FROM tree JOIN watchman_items i ON i.target_id = tree.id
				WHERE tree.root = watchman_goals.target_id AND i.kind = 'merge' AND i.outcome = 'merged'
				  AND i.decided_at >= watchman_goals.judged_at)
			OR EXISTS (SELECT 1 FROM review_rounds r WHERE r.status IN ('sent', 'delivered') AND r.sent_at >= watchman_goals.judged_at
				  AND (r.session_id IN (SELECT id FROM terminal_sessions WHERE `+NotDeletingSQL+` AND target_id IN (
						SELECT id FROM tree WHERE tree.root = watchman_goals.target_id))
					OR (r.branch <> '' AND EXISTS (SELECT 1 FROM tree JOIN targets t ON t.id = tree.id
						WHERE tree.root = watchman_goals.target_id AND t.project_id = r.project_id AND t.branch = r.branch)))))`,
		wmTime(now.Add(WatchmanJudgeDelay))); err != nil {
		return fmt.Errorf("catching up on the goals to judge: %w", err)
	}
	return nil
}

// WatchmanDueGoals lists the targets whose goal is due for the judge at now
// and handed to Watchman: a session on the target or under it is armed, or
// the target or one above it is. The longest due first.
func (db *DB) WatchmanDueGoals(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT target_id FROM watchman_goals
		WHERE judge_due_at IS NOT NULL AND judge_due_at <= ? AND reached_at IS NULL ORDER BY judge_due_at, target_id`, wmTime(now))
	if err != nil {
		return nil, fmt.Errorf("listing the goals to judge: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("listing the goals to judge: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the goals to judge: %w", err)
	}
	var out []int64
	for _, id := range ids {
		armed, err := WatchmanGoalArmed(ctx, db, id)
		if err != nil {
			return nil, err
		}
		if armed {
			out = append(out, id)
		}
	}
	return out, nil
}

// WatchmanGoalArmed reports whether work of targetID's goal is handed to
// Watchman: one of WatchmanGoalArming's rows, or a target above it.
func WatchmanGoalArmed(ctx context.Context, q Querier, targetID int64) (bool, error) {
	rows, err := WatchmanGoalArming(ctx, q, targetID)
	if err != nil || len(rows) > 0 {
		return len(rows) > 0, err
	}
	above, err := watchmanArmedAncestorOn(ctx, q, targetID)
	return above != 0, err
}

// WatchmanGoalCovered reports whether anything of targetID's goal is handed
// to Watchman by the cover rule of every Watchman path (armedSessionsOn): it
// is armed (WatchmanGoalArmed), or a live session on one of its targets is
// covered, which also counts a session handed over only through a parent
// session outside the goal. A message of the goal's chat waits and runs only
// while it is true.
func WatchmanGoalCovered(ctx context.Context, q Querier, targetID int64) (bool, error) {
	armed, err := WatchmanGoalArmed(ctx, q, targetID)
	if err != nil || armed {
		return armed, err
	}
	var covered bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (`+armedSessionsFrom()+`) AS s
		WHERE s.target_id IN (SELECT id FROM (`+watchmanGoalOwnCTE+` SELECT id FROM own)))`, targetID).Scan(&covered); err != nil {
		return false, fmt.Errorf("reading the sessions handed over for target %d: %w", targetID, err)
	}
	return covered, nil
}

// WatchmanGoalArming is the arming rows reaching targetID's goal deletes:
// its own, its tasks' and those of the sessions bound to any of them. A task
// with a goal of its own keeps its rows, and so does a target above.
func WatchmanGoalArming(ctx context.Context, q Querier, targetID int64) ([]WatchmanArming, error) {
	rows, err := q.QueryContext(ctx, watchmanGoalOwnCTE+` SELECT scope, ref_id, armed_at, armed_by FROM watchman_arming
		WHERE (scope = 'target' AND ref_id IN (SELECT id FROM own))
		   OR (scope = 'session' AND ref_id IN (SELECT id FROM terminal_sessions WHERE target_id IN (SELECT id FROM own) AND `+NotDeletingSQL+`))
		ORDER BY id`, targetID)
	if err != nil {
		return nil, fmt.Errorf("reading the arming of the goal of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []WatchmanArming
	for rows.Next() {
		var a WatchmanArming
		var at string
		if err := rows.Scan(&a.Scope, &a.RefID, &at, &a.ArmedBy); err != nil {
			return nil, fmt.Errorf("reading the arming of the goal of target %d: %w", targetID, err)
		}
		if a.ArmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("reading the arming of the goal of target %d: %w", targetID, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DisarmWatchmanIfTx deletes a's row only while it is the one the caller
// read (the same armed_at): a row the owner armed again since stays.
func DisarmWatchmanIfTx(tx *sql.Tx, a WatchmanArming) (bool, error) {
	res, err := tx.Exec(`DELETE FROM watchman_arming WHERE scope = ? AND ref_id = ? AND armed_at = ?`, a.Scope, a.RefID, wmArmTime(a.ArmedAt))
	if err != nil {
		return false, fmt.Errorf("disarming watchman %s %d: %w", a.Scope, a.RefID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanGoalTasks is targetID's plan: the leaves under it, targetID itself
// not included, dismissed ones left out.
func WatchmanGoalTasks(ctx context.Context, q Querier, targetID int64) ([]Target, error) {
	rows, err := q.QueryContext(ctx, watchmanTreeCTE+` SELECT `+targetSelectCols+` FROM targets
		WHERE id IN (SELECT id FROM down) AND id != ?1 AND status != 'dismissed' AND `+watchmanLeafSQL+` ORDER BY id`, targetID)
	if err != nil {
		return nil, fmt.Errorf("reading the tasks of target %d: %w", targetID, err)
	}
	return scanTargetRows(rows)
}

// WatchmanGoalWorker is a session that worked on a goal, armed or not.
type WatchmanGoalWorker struct {
	ID            int64
	TargetID      int64
	FinishSummary string
	Branch        string        // its worktree's branch; "" = none
	FolderID      sql.NullInt64 // its workbench folder; NULL = the home folder
	FolderPath    string        // the checkout it was started in, which may be gone
}

// WatchmanGoalWorkers lists the agent sessions bound to targetID or under
// it, finished ones included, the newest activity last; at most limit (the
// newest ones), a negative limit = all.
func (db *DB) WatchmanGoalWorkers(ctx context.Context, targetID int64, limit int) ([]WatchmanGoalWorker, error) {
	rows, err := db.QueryContext(ctx, watchmanTreeCTE+` SELECT id, target_id, finish_summary, branch, folder, folder_path FROM (
			SELECT id, target_id, COALESCE(finish_summary, '') AS finish_summary, COALESCE(worktree_branch, '') AS branch,
				workbench_folder_id AS folder, folder_path, last_active_at FROM terminal_sessions
			WHERE target_id IN (SELECT id FROM down) AND kind <> 'shell' AND `+NotDeletingSQL+`
			ORDER BY last_active_at DESC, id DESC LIMIT ?2) ORDER BY last_active_at, id`, targetID, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the sessions of the goal of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []WatchmanGoalWorker
	for rows.Next() {
		var s WatchmanGoalWorker
		if err := rows.Scan(&s.ID, &s.TargetID, &s.FinishSummary, &s.Branch, &s.FolderID, &s.FolderPath); err != nil {
			return nil, fmt.Errorf("reading the sessions of the goal of target %d: %w", targetID, err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// WatchmanGoalRounds lists the ended review rounds of the sessions bound to
// targetID or under it, the newest last; at most limit (the newest ones).
func (db *DB) WatchmanGoalRounds(ctx context.Context, targetID int64, limit int) ([]ReviewRound, error) {
	rows, err := db.QueryContext(ctx, watchmanTreeCTE+` SELECT * FROM (SELECT `+reviewRoundCols+` FROM review_rounds
			WHERE status IN ('sent', 'delivered') AND session_id IN (
				SELECT id FROM terminal_sessions WHERE target_id IN (SELECT id FROM down) AND `+NotDeletingSQL+`)
			ORDER BY id DESC LIMIT ?2) ORDER BY id`, targetID, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the review rounds of the goal of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []ReviewRound
	for rows.Next() {
		r, err := scanReviewRound(rows)
		if err != nil {
			return nil, fmt.Errorf("reading the review rounds of the goal of target %d: %w", targetID, err)
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// WatchmanGoalFor is the target whose goal covers targetID: its own, else
// the nearest one above it; 0 when there is none.
func WatchmanGoalFor(ctx context.Context, q Querier, targetID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, watchmanUpCTE+` SELECT up.id FROM up JOIN watchman_goals g ON g.target_id = up.id ORDER BY up.depth LIMIT 1`,
		targetID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("finding the goal over target %d: %w", targetID, err)
	}
	return id, nil
}

// WatchmanItemByID is journal item id; sql.ErrNoRows (wrapped) when gone.
func (db *DB) WatchmanItemByID(ctx context.Context, id int64) (WatchmanItem, error) {
	it, err := scanWatchmanItem(db.QueryRowContext(ctx, `SELECT `+watchmanItemCols+` FROM watchman_items WHERE id = ?`, id))
	if err != nil {
		return WatchmanItem{}, fmt.Errorf("reading watchman item %d: %w", id, err)
	}
	return *it, nil
}

// WatchmanChatKeyPrefix starts the chat_messages.client_key of every note
// Watchman writes into a goal's chat outside a turn (a decision line, a
// goal-reached report). Such a row is no turn's answer: the chat's history
// for the model and its newest-reply check leave it out
// (NotWatchmanNoteSQL).
const WatchmanChatKeyPrefix = "watchman:"

// NotWatchmanNoteSQL keeps the chat_messages rows (alias m) that are not such
// notes.
const NotWatchmanNoteSQL = `(m.client_key IS NULL OR m.client_key NOT LIKE '` + WatchmanChatKeyPrefix + `%')`

// WatchmanItemChatKey is the client_key of journal item itemID's decision
// line.
func WatchmanItemChatKey(itemID int64) string {
	return fmt.Sprintf("%sitem:%d", WatchmanChatKeyPrefix, itemID)
}

// WatchmanLineChatKey is the client_key of the goal chat's note that queued
// line messageID (session_messages) reached stage: "held:<hold>", "failed",
// "typed" or "delivered".
func WatchmanLineChatKey(messageID int64, stage string) string {
	return fmt.Sprintf("%s%d:%s", WatchmanLineChatKeyPrefix, messageID, stage)
}

// WatchmanLineChatKeyPrefix starts every WatchmanLineChatKey.
const WatchmanLineChatKeyPrefix = WatchmanChatKeyPrefix + "line:"

// CheckinTriggerText is the text of a Watchman check-in's trigger row: the
// owner message the check-in's reply answers (#3048 §3).
const CheckinTriggerText = "Плановая проверка"

// CheckinTriggerKey is the client_key of the trigger row of goal goalID's
// check-in for slot: one per slot (the key is unique per conversation), and a
// Watchman note, so no replay reads it as the owner's words.
func CheckinTriggerKey(goalID int64, slot time.Time) string {
	return fmt.Sprintf("%s%d:%s", CheckinTriggerKeyPrefix, goalID, slot.UTC().Format(time.RFC3339))
}

// CheckinTriggerKeyPrefix starts every check-in trigger's client_key.
const CheckinTriggerKeyPrefix = WatchmanChatKeyPrefix + "checkin:"

// ParseCheckinTriggerKey reads the goal and the slot back from a check-in
// trigger's key (CheckinTriggerKey); ok is false for any other key.
func ParseCheckinTriggerKey(key string) (goalID int64, slot time.Time, ok bool) {
	rest, found := strings.CutPrefix(key, CheckinTriggerKeyPrefix)
	if !found {
		return 0, time.Time{}, false
	}
	goal, at, found := strings.Cut(rest, ":")
	if !found {
		return 0, time.Time{}, false
	}
	id, err := strconv.ParseInt(goal, 10, 64)
	if err != nil || id <= 0 {
		return 0, time.Time{}, false
	}
	if slot, err = time.Parse(time.RFC3339, at); err != nil {
		return 0, time.Time{}, false
	}
	return id, slot.UTC(), true
}

// roundFolderSQL is the workbench folder of round alias's session (0 = the
// home folder); NULL when the session is gone.
func roundFolderSQL(alias string) string {
	return `(SELECT COALESCE(workbench_folder_id, 0) FROM terminal_sessions WHERE id = ` + alias + `.session_id AND ` + NotDeletingSQL + `)`
}

// WatchmanReviewConverged reports whether the review of head converged on
// the workbench: a round (or a merge Watchman queued from one) approved that
// head, and the same work has no newer round, open ones included. The same
// work is the same branch (a namesake in another folder of the workbench is
// not), the same folder for two folder rounds, the same session unless it
// went on to another branch, or the same head on any branch.
func WatchmanReviewConverged(ctx context.Context, q Querier, workbenchID int64, head string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM review_rounds r
		WHERE r.project_id = ?1 AND r.status IN ('sent', 'delivered') AND r.outcome = 'approved'
		  AND (r.head_sha = ?2 OR EXISTS (SELECT 1 FROM watchman_items i
			WHERE i.kind = 'merge' AND i.ref_kind = 'round' AND i.ref_id = r.id AND i.approved_head = ?2))
		  AND NOT EXISTS (SELECT 1 FROM review_rounds n WHERE n.project_id = r.project_id AND n.id > r.id AND (n.head_sha = ?2 OR
			(n.branch = r.branch AND r.branch <> '' AND (`+roundFolderSQL("n")+` <> `+roundFolderSQL("r")+`) IS NOT TRUE)
			OR (n.branch = '' AND r.branch = '' AND n.folder_root = r.folder_root)
			OR (n.session_id = r.session_id AND (n.branch = r.branch OR n.branch = '' OR r.branch = '')))))`,
		workbenchID, head).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("reading the review of %s: %w", head, err)
	}
	return ok, nil
}
