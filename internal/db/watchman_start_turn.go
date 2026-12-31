package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The start turn (spec 2026-12-29-watchman-manager §3.2, D20): the first
// check-in of a goal, the one that learns the tasks and may rewrite the goal.
// watchman_goals.start_done_at is empty until its reply is taken in; a row
// from before migration 00281 has the migration's time. start_tasks_state then
// follows a goal that still has no task: empty, reminded, closed.
//
// Writers. start_done_at: MarkWatchmanStartDoneTx only, under the claim of the
// slot, so of two runs the one that holds the lease writes it. Nothing empties
// it: a goal handed over again keeps it. start_tasks_state:
// MoveWatchmanStartTasksTx only, a compare-and-set on the state left, so the
// first of two callers wins and the other learns it lost; the reminders are
// queued in the transaction that writes reminded. start_wrote_at:
// watchmangoal.SetTx only, for the start turn's own rewrite and in its
// transaction; the first time stays, and no owner write, take back or new
// hand-over empties it. checkin_due_at: the
// claim pass and the claim's end (watchman_checkin.go), and
// PullWatchmanFirstCheckin, which never touches a claimed slot; after a pull
// the claim pass reads the earlier time, and a claim committed first makes
// the pull change nothing.

// The values of watchman_goals.start_tasks_state.
const (
	WatchmanStartTasksOpen     = ""
	WatchmanStartTasksReminded = "reminded"
	WatchmanStartTasksClosed   = "closed"
)

// WatchmanStartPending reports whether targetID's goal still waits for its
// start turn; false for a target with no goal row.
func (db *DB) WatchmanStartPending(ctx context.Context, targetID int64) (bool, error) {
	return watchmanStartPending(ctx, db, targetID)
}

func watchmanStartPending(ctx context.Context, q Querier, targetID int64) (bool, error) {
	var doneAt string
	err := q.QueryRowContext(ctx, `SELECT start_done_at FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&doneAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading whether goal %d had its start turn: %w", targetID, err)
	}
	return doneAt == "", nil
}

// WatchmanStartMayWriteGoal reports whether the start turn may still write
// targetID's goal at once: it is pending and no start turn wrote it before.
// The second half matters for a slot that was given up after its write: the
// next slot is a start turn again, but the goal is rewritten once, whatever the
// owner changed since.
func WatchmanStartMayWriteGoal(ctx context.Context, q Querier, targetID int64) (bool, error) {
	var may bool
	err := q.QueryRowContext(ctx, `SELECT start_done_at = '' AND start_wrote_at = '' FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&may)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading whether the start turn wrote goal %d: %w", targetID, err)
	}
	return may, nil
}

// MarkWatchmanStartDoneTx ends the start turn of claim c's goal at now, in the
// transaction that takes the turn's reply in. A goal already marked keeps its
// time. ErrWatchmanCheckinLeaseLost when c no longer holds its slot: the
// caller rolls back, and the run that took the slot over marks it.
func MarkWatchmanStartDoneTx(tx *sql.Tx, c WatchmanCheckinClaim, now time.Time) error {
	res, err := tx.Exec(`UPDATE watchman_goals SET start_done_at = CASE start_done_at WHEN '' THEN ? ELSE start_done_at END
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`,
		wmTime(now), c.TargetID, wmTime(c.Slot), wmTime(c.Lease))
	if err != nil {
		return fmt.Errorf("ending the start turn of goal %d: %w", c.TargetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("ending the start turn of goal %d: %w", c.TargetID, err)
	}
	if n != 1 {
		return ErrWatchmanCheckinLeaseLost
	}
	return nil
}

// PullWatchmanFirstCheckin makes the first check-in due at now for each goal
// over targetID, that one included, which still waits for its start turn: the
// session answered the hand-over and stopped. A claimed slot is left alone,
// and so is a due time further off than the first check-in ever is: that is a
// slot given up after its failures, whose next one waits its interval.
func (db *DB) PullWatchmanFirstCheckin(ctx context.Context, targetID int64, now time.Time) error {
	if _, err := db.ExecContext(ctx, watchmanUpCTE+` UPDATE watchman_goals SET checkin_due_at = ?2
		WHERE target_id IN (SELECT id FROM up) AND start_done_at = '' AND reached_at IS NULL
		  AND checkin_slot IS NULL AND checkin_due_at > ?2 AND checkin_due_at <= ?3`,
		targetID, wmTime(now), wmTime(now.Add(watchmanFirstCheckin))); err != nil {
		return fmt.Errorf("pulling the first check-in over target %d: %w", targetID, err)
	}
	return nil
}

// WatchmanStopEndsInterview reports whether session sessionID, stopped since
// stoppedAt on targetID, stopped after it read a hand-over whose goal still
// waits for its start turn: the hand-over line of that goal reached its agent
// before the stop (handoverRead), and none is still on its way. line is the
// text of a goal's hand-over line. A session idle since before the hand-over
// has not answered it. Only then is PullWatchmanFirstCheckin due, so an idle
// session takes no write lock.
func (db *DB) WatchmanStopEndsInterview(ctx context.Context, sessionID, targetID int64, stoppedAt time.Time, line func(goal int64) string) (bool, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("reading the hand-over line of session %d: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	goals, err := watchmanInterviewGoals(ctx, tx, targetID)
	if err != nil {
		return false, err
	}
	answered := false
	for _, goal := range goals {
		at, waiting, err := handoverRead(ctx, tx, goal, sessionID, line(goal))
		if err != nil {
			return false, err
		}
		switch {
		case waiting:
			return false, nil
		case at.IsZero(): // not told, or its line never reached the agent
		case !stoppedAt.After(at):
			return false, nil
		default:
			answered = true
		}
	}
	return answered, nil
}

// watchmanInterviewGoals are the goals over targetID, that one included, that
// wait for their start turn with no slot claimed.
func watchmanInterviewGoals(ctx context.Context, tx *sql.Tx, targetID int64) (goals []int64, err error) {
	rows, err := tx.QueryContext(ctx, watchmanUpCTE+` SELECT target_id FROM watchman_goals WHERE target_id IN (SELECT id FROM up)
		AND start_done_at = '' AND reached_at IS NULL AND checkin_slot IS NULL ORDER BY target_id`, targetID)
	if err != nil {
		return nil, fmt.Errorf("reading the goals over target %d: %w", targetID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var goal int64
		if err := rows.Scan(&goal); err != nil {
			return nil, fmt.Errorf("reading the goals over target %d: %w", targetID, err)
		}
		goals = append(goals, goal)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the goals over target %d: %w", targetID, err)
	}
	return goals, nil
}

// WatchmanStartTasks is what the tasks of a goal whose start turn is done
// come to: its state, whether a task under it is still open, and whether it
// has one at all, done ones included.
type WatchmanStartTasks struct {
	State         string
	Open, HasTask bool
}

// WatchmanStartTasksState is start_tasks_state alone, for a caller that only
// wants to know whether there is something left to do: closed also for a goal
// whose start turn is not done, or that has no row.
func (db *DB) WatchmanStartTasksState(ctx context.Context, targetID int64) (string, error) {
	var state string
	err := db.QueryRowContext(ctx, `SELECT CASE start_done_at WHEN '' THEN 'closed' ELSE start_tasks_state END
		FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return WatchmanStartTasksClosed, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the tasks state of goal %d: %w", targetID, err)
	}
	return state, nil
}

// WatchmanStartTasksTx reads targetID's WatchmanStartTasks in the transaction
// that moves its state on.
func WatchmanStartTasksTx(ctx context.Context, tx *sql.Tx, targetID int64) (WatchmanStartTasks, error) {
	var s WatchmanStartTasks
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE down(id) AS (
			SELECT ?1
			UNION
			SELECT t.id FROM targets t JOIN down ON t.parent_id = down.id
		)
		SELECT (SELECT CASE start_done_at WHEN '' THEN 'closed' ELSE start_tasks_state END FROM watchman_goals WHERE target_id = ?1),
			EXISTS (SELECT 1 FROM targets WHERE id IN (SELECT id FROM down) AND id <> ?1
				AND status NOT IN ('done', 'dismissed') AND `+watchmanLeafSQL+`),
			EXISTS (SELECT 1 FROM targets WHERE id IN (SELECT id FROM down) AND id <> ?1 AND status <> 'dismissed')`,
		targetID).Scan(&s.State, &s.Open, &s.HasTask)
	if err != nil {
		return s, fmt.Errorf("reading the tasks under goal %d: %w", targetID, err)
	}
	return s, nil
}

// MoveWatchmanStartTasksTx moves targetID's start_tasks_state from one state
// to the next; false when it is no longer from: another caller moved it.
func MoveWatchmanStartTasksTx(ctx context.Context, tx *sql.Tx, targetID int64, from, to string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET start_tasks_state = ?
		WHERE target_id = ? AND start_tasks_state = ? AND start_done_at <> ''`, to, targetID, from)
	if err != nil {
		return false, fmt.Errorf("moving the tasks state of goal %d: %w", targetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("moving the tasks state of goal %d: %w", targetID, err)
	}
	return n == 1, nil
}

// WatchmanInterviewSessions are the armed sessions of targetID's goal that no
// other session started, by id, at most limit: those the start turn talks to.
func WatchmanInterviewSessions(ctx context.Context, tx *sql.Tx, targetID int64, limit int) ([]WatchmanGoalSession, error) {
	all, err := WatchmanGoalSessionsTx(tx, targetID)
	if err != nil {
		return nil, err
	}
	var out []WatchmanGoalSession
	for _, s := range all {
		if len(out) == limit {
			break
		}
		var root bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions
			WHERE id = ? AND parent_session_id IS NULL AND `+NotDeletingSQL+`)`, s.ID).Scan(&root); err != nil {
			return nil, fmt.Errorf("reading the parent of session %d: %w", s.ID, err)
		}
		if root {
			out = append(out, s)
		}
	}
	return out, nil
}

// WatchmanStartEndedSince reports whether goal targetID's start turn ended at
// or after since: for the time of a claimed slot, in that slot.
func (db *DB) WatchmanStartEndedSince(ctx context.Context, targetID int64, since time.Time) (bool, error) {
	var ended bool
	err := db.QueryRowContext(ctx, `SELECT start_done_at >= ? FROM watchman_goals WHERE target_id = ?`, wmTime(since), targetID).Scan(&ended)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading when the start turn of goal %d ended: %w", targetID, err)
	}
	return ended, nil
}

// WatchmanInterviewedSession is a session that read a goal's hand-over at At.
type WatchmanInterviewedSession struct {
	SessionID int64
	At        time.Time
}

// WatchmanInterviewed are those of targetID's WatchmanInterviewSessions (at
// most limit) that read line, the goal's hand-over line, since its hand-over
// (handoverRead), with the time: what they wrote before it answers nothing.
func (db *DB) WatchmanInterviewed(ctx context.Context, targetID int64, limit int, line string) ([]WatchmanInterviewedSession, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading who was asked about goal %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	sessions, err := WatchmanInterviewSessions(ctx, tx, targetID, limit)
	if err != nil {
		return nil, err
	}
	var out []WatchmanInterviewedSession
	for _, s := range sessions {
		at, _, err := handoverRead(ctx, tx, targetID, s.ID, line)
		if err != nil {
			return nil, err
		}
		if !at.IsZero() {
			out = append(out, WatchmanInterviewedSession{SessionID: s.ID, At: at})
		}
	}
	return out, nil
}

// handoverRead is when line, goal's hand-over line to session, reached its
// agent: of the rows queued since the goal's hand-over, the first delivered with
// no reason. at is zero when none was: the line failed, was typed and never
// sent (SessionMessageTypedNotSubmitted: whether the owner sent it later is
// not known), or was never queued. waiting: one is still on its way. Another
// line of the goal never counts.
func handoverRead(ctx context.Context, tx *sql.Tx, goal, session int64, line string) (at time.Time, waiting bool, err error) {
	fail := func(err error) error {
		return fmt.Errorf("reading the hand-over line of goal %d to session %d: %w", goal, session, err)
	}
	since, err := WatchmanCheckinHandover(ctx, tx, goal)
	if err != nil {
		return time.Time{}, false, err
	}
	since = since.Truncate(time.Second) // created_at has whole seconds
	rows, err := tx.QueryContext(ctx, `SELECT state, created_at, COALESCE(delivered_at, '') FROM session_messages
		WHERE to_session_id = ? AND goal_target_id = ? AND text = ?
		  AND (state IN ('queued', 'delivering') OR (state = 'delivered' AND COALESCE(reason, '') = '')) ORDER BY id`, session, goal, line)
	if err != nil {
		return time.Time{}, false, fail(err)
	}
	defer rows.Close()
	for rows.Next() {
		var state, createdAt, deliveredAt string
		if err := rows.Scan(&state, &createdAt, &deliveredAt); err != nil {
			return time.Time{}, false, fail(err)
		}
		created, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return time.Time{}, false, fail(err)
		}
		if created.Before(since) {
			continue
		}
		if state != "delivered" {
			waiting = true
			continue
		}
		if !at.IsZero() {
			continue
		}
		if at, err = time.Parse(time.RFC3339Nano, deliveredAt); err != nil {
			return time.Time{}, false, fail(err)
		}
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, false, fail(err)
	}
	return at, waiting, nil
}

// WatchmanLineUnansweredTx reports whether a line of goal targetID with text
// in it may still be answered: it is on its way, or it reached its session after
// since. One typed and not sent waits while it sits in the session's input,
// and counts from when it left it; the deliverer notes that also when the
// session's run ends. A failed line is not waited for.
func WatchmanLineUnansweredTx(ctx context.Context, tx *sql.Tx, targetID int64, text string, since time.Time) (bool, error) {
	var waits bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM session_messages
		WHERE goal_target_id = ?1 AND instr(text, ?2) > 0 AND (state IN ('queued', 'delivering') OR (state = 'delivered'
			AND CASE COALESCE(reason, '') WHEN ?4 THEN prompt_cleared_at IS NULL OR prompt_cleared_at > ?3 ELSE delivered_at > ?3 END)))`,
		targetID, text, wmTime(since), SessionMessageTypedNotSubmitted).Scan(&waits); err != nil {
		return false, fmt.Errorf("reading the lines of goal %d: %w", targetID, err)
	}
	return waits, nil
}
