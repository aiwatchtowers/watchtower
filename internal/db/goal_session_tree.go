package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// GoalTreeSession is one agent session of a goal's session tree.
//
// State is read off terminal_sessions alone: finished (finished_at set),
// failed (a StopFailure the agent has not recovered from), starting (the
// hooks never reported a state) or running (any other). "stopped" is a
// process fact the database does not hold; the caller that knows the host
// overlays it.
type GoalTreeSession struct {
	ID, WorkbenchID, ParentSessionID, TargetID int64
	Title, State                               string
	LastTurnAt                                 sql.NullTime // agent_state_at: the last hook report
}

// goalSessionTreeCTE is the session tree of one goal (?1 = its target id):
// agent sessions carrying a target in the goal's subtree, finished or not,
// plus every agent descendant over parent_session_id. A shell never seeds or
// carries the tree. Rows being deleted stay in it, so the children of a
// parent being closed are still reached; the final selects drop the marked
// rows. UNION, not UNION ALL, so a cycle (of targets or of sessions) ends.
var goalSessionTreeCTE = `
	WITH RECURSIVE subtree(id) AS (
		SELECT ?1
		UNION
		SELECT t.id FROM targets t JOIN subtree ON t.parent_id = subtree.id
	),
	tree(id) AS (
		SELECT ts.id FROM terminal_sessions ts WHERE ts.target_id IN (SELECT id FROM subtree) AND ts.kind <> 'shell'
		UNION
		SELECT c.id FROM terminal_sessions c JOIN tree ON c.parent_session_id = tree.id WHERE c.kind <> 'shell'
	)`

// GoalSessionTreeTx lists the agent sessions of goal targetID's tree: live
// ones first, then finished ones, newest first within each.
func GoalSessionTreeTx(tx *sql.Tx, targetID int64) ([]GoalTreeSession, error) {
	rows, err := tx.Query(goalSessionTreeCTE+`
		SELECT ts.id, COALESCE(ts.project_id, 0), COALESCE(ts.parent_session_id, 0), COALESCE(ts.target_id, 0), ts.title,
		       CASE WHEN ts.finished_at IS NOT NULL THEN 'finished'
		            WHEN ts.agent_failed_at IS NOT NULL THEN 'failed'
		            WHEN ts.agent_state IS NULL THEN 'starting'
		            ELSE 'running' END,
		       ts.agent_state_at
		FROM tree JOIN terminal_sessions ts ON ts.id = tree.id
		WHERE ts.kind <> 'shell' AND ts.`+NotDeletingSQL+`
		ORDER BY ts.finished_at IS NOT NULL, ts.last_active_at DESC, ts.id DESC`, targetID)
	if err != nil {
		return nil, fmt.Errorf("listing the session tree of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []GoalTreeSession
	for rows.Next() {
		var s GoalTreeSession
		var at sql.NullString
		if err := rows.Scan(&s.ID, &s.WorkbenchID, &s.ParentSessionID, &s.TargetID, &s.Title, &s.State, &at); err != nil {
			return nil, fmt.Errorf("listing the session tree of target %d: %w", targetID, err)
		}
		if at.Valid { // a malformed agent_state_at leaves LastTurnAt invalid on purpose
			if t, perr := time.Parse(time.RFC3339Nano, at.String); perr == nil {
				s.LastTurnAt = sql.NullTime{Time: t, Valid: true}
			}
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the session tree of target %d: %w", targetID, err)
	}
	return out, nil
}

// GoalSessionTree is GoalSessionTreeTx in a read-only transaction.
func (db *DB) GoalSessionTree(ctx context.Context, targetID int64) ([]GoalTreeSession, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("listing the session tree of target %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	return GoalSessionTreeTx(tx, targetID)
}

// InGoalSessionTreeTx reports whether sessionID is in goal targetID's tree
// (the scope check of a session tool; the same rows GoalSessionTreeTx lists).
func InGoalSessionTreeTx(tx *sql.Tx, targetID, sessionID int64) (bool, error) {
	var n int
	err := tx.QueryRow(goalSessionTreeCTE+`
		SELECT COUNT(*) FROM tree JOIN terminal_sessions ts ON ts.id = tree.id
		WHERE ts.id = ?2 AND ts.kind <> 'shell' AND ts.`+NotDeletingSQL, targetID, sessionID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking session %d against the tree of target %d: %w", sessionID, targetID, err)
	}
	return n > 0, nil
}
