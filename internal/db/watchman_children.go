package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/agentkind"
)

// BindArmedChildren binds every live sub-session without a target to its
// parent's target when Watchman holds the parent, so the sub-session is
// covered too (spec 2026-12-29 §4.3, D16), and answers how many it bound.
// start_session binds a new one at its start; this pass takes the ones that
// ran before, or whose parent was handed over later. It is one conditional
// UPDATE, so it may run any number of times; a sub-session of a sub-session
// follows on the next pass. Arming itself never passes from parent to child:
// the child is covered only when the target it now has lies under an armed one.
//
// The other writers of terminal_sessions.target_id, and who wins a race:
//   - the launch insert (CreateTerminalSessionTx here,
//     TerminalSessionQueries.swift in the app) writes the row before this can
//     see it; a launch that names a target is never touched;
//   - SetSessionTargetTx (set_session_target, `workbench session-target`, a
//     hand-over of a session): the target it names always wins. Committed
//     first, target_id is no longer NULL and this matches nothing; committed
//     after, it overwrites. That holds for the owner re-pointing the session
//     as well. A target cleared to none is bound again on the next pass while
//     the parent stays handed over: to take the sub-session out, name another
//     target or take the parent back;
//   - a deleted target sets the column to NULL (the foreign key). The parent's
//     column goes with it, so nothing is bound to a target that is gone.
//
// The parent's arming and target are read inside the statement: a take-back
// that commits first binds nothing, one that commits after leaves the child on
// the target, uncovered with its parent. No status link is written: a link
// means "this session touched the target".
func (db *DB) BindArmedChildren(ctx context.Context) (int, error) {
	res, err := db.ExecContext(ctx, `UPDATE terminal_sessions SET target_id = parent.target_id, target_bound_at = ?
		FROM (`+armedSessionsFrom()+`) parent
		JOIN targets t ON t.id = parent.target_id AND t.project_id = parent.project_id
		WHERE parent.id = terminal_sessions.parent_session_id
		  AND parent.project_id = terminal_sessions.project_id
		  AND terminal_sessions.target_id IS NULL
		  AND terminal_sessions.finished_at IS NULL AND terminal_sessions.`+NotDeletingSQL+`
		  AND terminal_sessions.kind <> 'shell'`+agentkind.SQLGuarded("terminal_sessions.kind"),
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("binding the sub-sessions of armed sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("binding the sub-sessions of armed sessions: %w", err)
	}
	return int(n), nil
}

// SessionOnParentsTarget reports whether session sessionID is a sub-session
// bound to the same target as its parent. The target's leaves are then the
// parent's to finish and to merge, never the sub-session's. A parent being
// deleted counts as none; an unknown session is not one.
func SessionOnParentsTarget(ctx context.Context, q Querier, sessionID int64) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM terminal_sessions c
		JOIN terminal_sessions p ON p.id = c.parent_session_id AND p.target_id = c.target_id
		WHERE c.id = ? AND p.`+NotDeletingSQL, sessionID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading whether session %d is on its parent's target: %w", sessionID, err)
	}
	return true, nil
}
