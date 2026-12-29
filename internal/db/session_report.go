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

// PRState is a workbench_pr_states row: the cached state of a PR or branch a
// session report names, per workbench folder (00209). Go is its only reader
// and writer.
type PRState struct {
	WorkbenchID int64
	FolderID    int64         // the workbench folder whose repository Ref is of
	Ref         string        // pr:<number> | branch:<name>
	State       string        // merged | open | closed | none | unknown
	PRNumber    sql.NullInt64 // set for a pr ref, and for a branch whose PR gh found
	Title       string
	Additions   sql.NullInt64
	Deletions   sql.NullInt64
	MergedAt    string
	CheckedAt   string
}

// PRCacheRef is the workbench_pr_states key of a target's pr value (a
// number, #number or a pull request URL) and the number, when one can be
// read: "pr:<n>" with n canonical (#0042 keys as pr:42). A value that holds
// no number keys by its text, number not Valid. The session report's writer
// and every reader key by it.
func PRCacheRef(raw string) (string, sql.NullInt64) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	digits := s
	if i := strings.LastIndex(s, "/pull/"); i >= 0 {
		digits = s[i+len("/pull/"):]
		if j := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); j >= 0 {
			digits = digits[:j]
		}
	}
	if n, err := strconv.ParseInt(digits, 10, 64); err == nil && n > 0 {
		return "pr:" + strconv.FormatInt(n, 10), sql.NullInt64{Int64: n, Valid: true}
	}
	return "pr:" + s, sql.NullInt64{}
}

// BranchCacheRef is the workbench_pr_states key of a branch.
func BranchCacheRef(branch string) string { return "branch:" + branch }

// LinkSessionTarget records that terminal session sessionID's agent wrote to
// target targetID: first_at is set on the first link and kept, last_at moves
// to now on every link.
func (db *DB) LinkSessionTarget(sessionID, targetID int64) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := db.Exec(`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (session_id, target_id) DO UPDATE SET last_at = excluded.last_at`,
		sessionID, targetID, now, now)
	if err != nil {
		return fmt.Errorf("linking terminal session %d to target %d: %w", sessionID, targetID, err)
	}
	return nil
}

// LinkSessionTargetStatus is LinkSessionTarget for a status write: last_at and
// status_at both move to now, first_at is kept.
func (db *DB) LinkSessionTargetStatus(sessionID, targetID int64) error {
	now := time.Now().UTC().Format(time.RFC3339)
	return upsertStatusLink(db, sessionID, targetID, now)
}

type execer interface {
	Exec(string, ...any) (sql.Result, error)
}

func upsertStatusLink(q execer, sessionID, targetID int64, now string) error {
	_, err := q.Exec(`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (session_id, target_id) DO UPDATE SET last_at = excluded.last_at, status_at = excluded.status_at`,
		sessionID, targetID, now, now, now)
	if err != nil {
		return fmt.Errorf("linking terminal session %d to target %d: %w", sessionID, targetID, err)
	}
	return nil
}

// LeafStamp is the latest status stamp of a target: the session that wrote
// it and when (RFC 3339 UTC).
type LeafStamp struct {
	SessionID int64
	At        string
}

// SessionLeafOwners maps target id to the latest link status stamp among the
// claude/codex sessions of workbench workbenchID: the latest status_at, a tie
// going to the higher session id. A link with NULL status_at owns nothing.
// Binding stamps (SessionBindings) are folded in by the session report.
func (db *DB) SessionLeafOwners(ctx context.Context, workbenchID int64) (map[int64]LeafStamp, error) {
	rows, err := db.QueryContext(ctx, `SELECT target_id, session_id, status_at FROM (
			SELECT l.target_id, l.session_id, l.status_at,
				ROW_NUMBER() OVER (PARTITION BY l.target_id ORDER BY l.status_at DESC, l.session_id DESC) AS rn
			FROM terminal_session_targets l
			JOIN terminal_sessions s ON s.id = l.session_id
			WHERE s.project_id = ? AND s.kind IN `+agentkind.SQLKinds()+` AND l.status_at IS NOT NULL
		) WHERE rn = 1`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading leaf owners of workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	out := map[int64]LeafStamp{}
	for rows.Next() {
		var target int64
		var st LeafStamp
		if err := rows.Scan(&target, &st.SessionID, &st.At); err != nil {
			return nil, fmt.Errorf("reading leaf owners of workbench %d: %w", workbenchID, err)
		}
		out[target] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading leaf owners of workbench %d: %w", workbenchID, err)
	}
	return out, nil
}

// SessionBinding is a claude/codex session's bound target and its binding
// stamp: target_bound_at when Go re-bound it after launch, else created_at
// (the launch target counts as a binding at launch).
type SessionBinding struct {
	SessionID int64
	TargetID  int64
	At        string
}

// SessionBindings is the binding of every claude/codex session of workbench
// workbenchID that has a target, in session id order.
func (db *DB) SessionBindings(ctx context.Context, workbenchID int64) ([]SessionBinding, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, target_id, COALESCE(target_bound_at, created_at) FROM terminal_sessions
		WHERE project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND target_id IS NOT NULL ORDER BY id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading session bindings of workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	var out []SessionBinding
	for rows.Next() {
		var b SessionBinding
		if err := rows.Scan(&b.SessionID, &b.TargetID, &b.At); err != nil {
			return nil, fmt.Errorf("reading session bindings of workbench %d: %w", workbenchID, err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading session bindings of workbench %d: %w", workbenchID, err)
	}
	return out, nil
}

// SetSessionTarget binds session sessionID to targetID (invalid = clear; links
// stay) in one transaction: target_id plus target_bound_at = now (NULL when
// cleared) and, for a valid target, one status-stamped link of the target
// itself. It writes no link row per leaf: the binding stamp on the session is
// what takes the subtree's leaves for the progress count.
func (db *DB) SetSessionTarget(sessionID int64, targetID sql.NullInt64) error {
	return db.WithTx(func(tx *sql.Tx) error { return SetSessionTargetTx(tx, sessionID, targetID) })
}

// SetSessionTargetTx is SetSessionTarget inside the caller's transaction. It
// marks the target, or its absence, as set on purpose (target_inherited), so
// BindArmedChildren leaves the session alone from here on.
func SetSessionTargetTx(tx *sql.Tx, sessionID int64, targetID sql.NullInt64) error {
	now := time.Now().UTC().Format(time.RFC3339)
	boundAt := sql.NullString{String: now, Valid: targetID.Valid}
	if _, err := tx.Exec(`UPDATE terminal_sessions SET target_id = ?, target_bound_at = ?, target_inherited = ? WHERE id = ?`,
		targetID, boundAt, targetOnPurpose, sessionID); err != nil {
		return fmt.Errorf("binding terminal session %d: %w", sessionID, err)
	}
	if !targetID.Valid {
		return nil
	}
	return upsertStatusLink(tx, sessionID, targetID.Int64, now)
}

// SessionAdoptableTargetsTx is the ids, in id order, of workbench
// workbenchID's targets that a hand-over of session sessionID to Watchman
// moves under the goal's new target: top-level and open, with a status written
// by this session, and, on them and anywhere below, no goal, no other session
// bound and no status written by another session (one being deleted does not
// count). A target moves with its whole subtree, so another session's work in
// it would land under this goal.
func SessionAdoptableTargetsTx(tx *sql.Tx, sessionID, workbenchID int64) ([]int64, error) {
	// taken is every target with a goal or another session's work on it or below it.
	rows, err := tx.Query(`WITH RECURSIVE taken(id) AS (
			SELECT target_id FROM watchman_goals
			UNION
			SELECT target_id FROM terminal_sessions
			WHERE target_id IS NOT NULL AND id != ?1 AND `+NotDeletingSQL+`
			UNION
			SELECT o.target_id FROM terminal_session_targets o JOIN terminal_sessions s ON s.id = o.session_id
			WHERE o.session_id != ?1 AND o.status_at IS NOT NULL AND s.`+NotDeletingSQL+`
			UNION
			SELECT t.parent_id FROM targets t JOIN taken ON t.id = taken.id WHERE t.parent_id IS NOT NULL
		)
		SELECT t.id FROM targets t
		JOIN terminal_session_targets l ON l.target_id = t.id AND l.session_id = ?1 AND l.status_at IS NOT NULL
		WHERE t.project_id = ?2 AND t.parent_id IS NULL
			AND t.status IN ('todo', 'in_progress', 'in_review', 'blocked')
			AND t.id NOT IN (SELECT id FROM taken)
		ORDER BY t.id`, sessionID, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading the own targets of session %d: %w", sessionID, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the own targets of session %d: %w", sessionID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the own targets of session %d: %w", sessionID, err)
	}
	return ids, nil
}

// SessionLinkedTargets is the ids of the targets session sessionID's agent
// wrote to, in id order.
func (db *DB) SessionLinkedTargets(sessionID int64) ([]int64, error) {
	return db.SessionLinkedTargetsContext(context.Background(), sessionID)
}

// SessionLinkedTargetsContext is SessionLinkedTargets under ctx.
func (db *DB) SessionLinkedTargetsContext(ctx context.Context, sessionID int64) ([]int64, error) {
	return sessionLinkedTargets(ctx, db, sessionID)
}

// SessionLinkedTargetsTx is SessionLinkedTargets inside the caller's
// transaction.
func (db *DB) SessionLinkedTargetsTx(tx *sql.Tx, sessionID int64) ([]int64, error) {
	return sessionLinkedTargets(context.Background(), tx, sessionID)
}

func sessionLinkedTargets(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT target_id FROM terminal_session_targets WHERE session_id = ? ORDER BY target_id`,
		sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading terminal session %d targets: %w", sessionID, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading terminal session %d targets: %w", sessionID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading terminal session %d targets: %w", sessionID, err)
	}
	return ids, nil
}

// FinishTerminalSession marks session sessionID finished with summary, at
// time at (finish_session). A repeat call overwrites both, so the newest summary
// wins; only a `working` state write clears finished_at again.
func (db *DB) FinishTerminalSession(sessionID int64, summary string, at time.Time) error {
	_, err := db.FinishTerminalSessionSettling(sessionID, summary, at, 0)
	return err
}

// TerminalSessionFinished reports whether session sessionID has finished_at
// set (its agent called finish_session). A missing row is not finished.
func (db *DB) TerminalSessionFinished(sessionID int64) (bool, error) {
	var finished bool
	err := db.QueryRow(`SELECT finished_at IS NOT NULL FROM terminal_sessions WHERE id = ?`, sessionID).Scan(&finished)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading terminal session %d finish: %w", sessionID, err)
	}
	return finished, nil
}

// FinishTerminalSessionSettling is FinishTerminalSession and, in the same
// write transaction, the settling of the session's held Watchman handovers
// (SettleWatchmanHandoversTx): the one of handoverAskID released, the rest
// closed. A finish that fails leaves every hold as it was.
func (db *DB) FinishTerminalSessionSettling(sessionID int64, summary string, at time.Time, handoverAskID int64) (released bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		released, err = db.finishTerminalSessionTx(tx, sessionID, summary, at, handoverAskID)
		return err
	})
	return released, err
}

// finishTerminalSessionTx is FinishTerminalSessionSettling inside tx.
func (db *DB) finishTerminalSessionTx(tx *sql.Tx, sessionID int64, summary string, at time.Time, handoverAskID int64) (released bool, err error) {
	res, err := tx.Exec(`UPDATE terminal_sessions SET finished_at = ?, finish_summary = ? WHERE id = ?`,
		at.UTC().Format(agentStateAtLayout), summary, sessionID)
	if err != nil {
		return false, fmt.Errorf("finishing terminal session %d: %w", sessionID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, fmt.Errorf("finishing terminal session %d: %w", sessionID, err)
	} else if n == 0 {
		return false, ErrTerminalSessionNotFound
	}
	return db.SettleWatchmanHandoversTx(tx, sessionID, handoverAskID, at)
}

// UpsertPRState stores s, replacing the cached row of the same workbench,
// folder and ref. A folder that is not the workbench's is ErrNotInWorkbench.
func (db *DB) UpsertPRState(s PRState) error {
	res, err := db.Exec(`INSERT INTO workbench_pr_states
		(project_id, workbench_folder_id, ref, state, pr_number, title, additions, deletions, merged_at, checked_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM workbench_folders WHERE id = ? AND workbench_id = ?)
		ON CONFLICT (project_id, workbench_folder_id, ref) DO UPDATE SET state = excluded.state, pr_number = excluded.pr_number,
			title = excluded.title, additions = excluded.additions, deletions = excluded.deletions,
			merged_at = excluded.merged_at, checked_at = excluded.checked_at`,
		s.WorkbenchID, s.FolderID, s.Ref, s.State, s.PRNumber, s.Title, s.Additions, s.Deletions, s.MergedAt, s.CheckedAt,
		s.FolderID, s.WorkbenchID)
	if err != nil {
		return fmt.Errorf("storing PR state %q of workbench %d: %w", s.Ref, s.WorkbenchID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("storing PR state %q of workbench %d: %w", s.Ref, s.WorkbenchID, err)
	}
	if n == 0 {
		return fmt.Errorf("storing PR state %q: folder %d of workbench %d: %w", s.Ref, s.FolderID, s.WorkbenchID, ErrNotInWorkbench)
	}
	return nil
}

// PRStates is the cached PR states by ref of folder folderID of workbench
// workbenchID.
func (db *DB) PRStates(workbenchID, folderID int64) (map[string]PRState, error) {
	return db.PRStatesContext(context.Background(), workbenchID, folderID)
}

// PRStatesContext is PRStates under ctx.
func (db *DB) PRStatesContext(ctx context.Context, workbenchID, folderID int64) (map[string]PRState, error) {
	rows, err := db.QueryContext(ctx, `SELECT project_id, workbench_folder_id, ref, state, pr_number, title, additions, deletions,
		merged_at, checked_at
		FROM workbench_pr_states WHERE project_id = ? AND workbench_folder_id = ?`, workbenchID, folderID)
	if err != nil {
		return nil, fmt.Errorf("reading PR states of workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	out := map[string]PRState{}
	for rows.Next() {
		var s PRState
		if err := rows.Scan(&s.WorkbenchID, &s.FolderID, &s.Ref, &s.State, &s.PRNumber, &s.Title, &s.Additions, &s.Deletions,
			&s.MergedAt, &s.CheckedAt); err != nil {
			return nil, fmt.Errorf("reading PR states of workbench %d: %w", workbenchID, err)
		}
		out[s.Ref] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading PR states of workbench %d: %w", workbenchID, err)
	}
	return out, nil
}
