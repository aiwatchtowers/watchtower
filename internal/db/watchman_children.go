package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/agentkind"
)

// Values of terminal_sessions.target_inherited: where the session's target
// comes from (00286). Any other row holds 0, never bound by inheritance.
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
// not among them: its target would not cover the sub-session (arming never
// passes from parent to child).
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
	var target int64
	err := db.QueryRowContext(ctx, `SELECT target_id FROM (`+inheritableTargetsSQL()+`) WHERE id = ?`, parent).Scan(&target)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the armed target of session %d: %w", parent, err)
	}
	return target, nil
}

// BindArmedChildren gives live sub-sessions their parent's target when that
// target is armed or under an armed one, so Watchman covers the sub-session
// too (spec 2026-12-29 §4.3, D16), and answers how many it wrote. It takes a
// sub-session without a target that nobody gave or took one (target_inherited
// 0), and one with an inherited target (1) whose parent has moved to another.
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

// HelperLiveParent is the nearest session above sessionID that still works
// (not finished, not being deleted), going up while the target is inherited;
// 0 for a session whose target is its own or with nobody left above. Work the
// two do on one branch lands with that session's.
func HelperLiveParent(ctx context.Context, q Querier, sessionID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `WITH RECURSIVE up(id, parent, inherited, live, depth) AS (
			SELECT id, parent_session_id, target_inherited, 0, 0 FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL+`
			UNION ALL
			SELECT p.id, p.parent_session_id, p.target_inherited, p.finished_at IS NULL AND p.`+NotDeletingSQL+`, up.depth + 1
			FROM up JOIN terminal_sessions p ON p.id = up.parent WHERE up.inherited = ? AND up.depth < 16
		) SELECT id FROM up WHERE live ORDER BY depth LIMIT 1`, sessionID, targetInherited).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the session above session %d: %w", sessionID, err)
	}
	return id, nil
}
