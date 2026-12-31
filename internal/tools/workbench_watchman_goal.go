package tools

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// A handed-over session keeps its work under its goal (spec
// 2026-12-29-watchman-live-handover §1.2, §1.3): create_targets nests its new
// top-level targets, set_session_target warns when it leaves the goal.

// sessionGoal is the target session sessionID is bound to and the goal that
// covers it; both 0 unless the session is armed and that goal is still open
// (a reached goal gave the session back, whatever armed target above still
// covers it — WATCHMAN-08). A session being deleted has no goal (PROJ-17).
func sessionGoal(ctx context.Context, q db.Querier, sessionID int64) (bound, goal int64, err error) {
	var target sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT target_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("reading the target of session %d: %w", sessionID, err)
	}
	if !target.Valid {
		return 0, 0, nil
	}
	armed, err := db.WatchmanSessionArmings(ctx, q)
	if err != nil {
		return 0, 0, err
	}
	// A sub-session covered only through its parent works on no goal: its tasks
	// and its target stay as they are for a session nobody handed over.
	if a, ok := armed[sessionID]; !ok || a.SessionID != 0 {
		return 0, 0, nil
	}
	goal, err = db.WatchmanGoalFor(ctx, q, target.Int64)
	if err != nil || goal == 0 {
		return 0, 0, err
	}
	var reached bool
	if err := q.QueryRowContext(ctx, `SELECT reached_at IS NOT NULL FROM watchman_goals WHERE target_id = ?`, goal).Scan(&reached); err != nil {
		return 0, 0, fmt.Errorf("reading the goal of target %d: %w", goal, err)
	}
	if reached {
		return 0, 0, nil
	}
	return target.Int64, goal, nil
}

// nestUnderGoal puts every input with no parent of its own under the target
// session is bound to, when a goal covers it (sessionGoal); it returns that
// goal, 0 when nothing was nested.
func nestUnderGoal(ctx context.Context, q db.Querier, session sql.NullInt64, inputs []db.WorkbenchTargetInput) (int64, error) {
	if !session.Valid {
		return 0, nil
	}
	bound, goal, err := sessionGoal(ctx, q, session.Int64)
	if err != nil || goal == 0 {
		return 0, err
	}
	var nestedUnder int64
	for i := range inputs {
		if !inputs[i].ParentID.Valid && inputs[i].BatchParent == 0 {
			inputs[i].ParentID = sql.NullInt64{Int64: bound, Valid: true}
			nestedUnder = goal
		}
	}
	return nestedUnder, nil
}

// nestedUnderGoalNote tells the agent where create_targets put its targets.
func nestedUnderGoalNote(goal int64) string {
	return fmt.Sprintf("nested under goal #%d; a target that is not part of this goal: update_target with parent_id 0", goal)
}

// outsideGoalWarning is the line for a session of workbench workbenchID that
// was under goal and is now bound to target (0 = none, which is outside too):
// "" when goal is 0, or target is the goal's own target or anywhere below it,
// a nearer goal in between or not.
func outsideGoalWarning(d *db.DB, workbenchID, goal, target int64) (string, error) {
	if goal == 0 {
		return "", nil
	}
	if target == 0 {
		return fmt.Sprintf("this session is handed to Watchman with goal #%[1]d; it now has no target, so Watchman's view "+
			"will not show this work — bind a target under #%[1]d (set_session_target) if the work belongs to the goal", goal), nil
	}
	inside, err := d.InTicketSubtree(workbenchID, goal, target)
	if err != nil || inside {
		return "", err
	}
	return fmt.Sprintf("this session is handed to Watchman with goal #%[1]d; target #%[2]d is outside it, so Watchman's view "+
		"will not show this work — move #%[2]d under #%[1]d (update_target parent_id) if it belongs to the goal", goal, target), nil
}
