package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/agentkind"
)

// MaxSessionWorktrees caps the terminal_session_worktrees rows of one
// session: a further new (root, branch) pair is not recorded.
const MaxSessionWorktrees = 64

// SessionWorktree is a terminal_session_worktrees row of one session: a
// worktree root and the branch an agent of the session worked on there
// (empty = detached HEAD or unreadable), first seen at FirstAt (agent_state_at
// format). The row's last_at (board #1018), its last sighting, is read by
// HasSessionWorktree and the Desktop, not carried here.
type SessionWorktree struct {
	Root, Branch, FirstAt string
}

// HasSessionWorktree reports whether session sessionID already recorded
// (root, branch); stale, whether that pair's last sighting (last_at, else
// first_at) is older than the session's run mark (agent_turns' since; never
// without a readable one), so this run has not seen it yet (board #1018);
// and whether the session is full — already at MaxSessionWorktrees rows, so
// a new pair would not be recorded. It is one read in a read-only
// transaction, so it works on a query_only handle and never takes the write
// lock: the hook learns a pair is known in this run, or the session full,
// without one.
func (db *DB) HasSessionWorktree(ctx context.Context, sessionID int64, root, branch string) (has, stale, full bool, err error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, false, false, fmt.Errorf("reading terminal session %d worktrees: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	var seen, since sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT
		(SELECT COALESCE(last_at, first_at) FROM terminal_session_worktrees
			WHERE session_id = ? AND root = ? AND branch = ?),
		(SELECT `+runStartExpr+` FROM terminal_sessions WHERE id = ?),
		(SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?)`,
		sessionID, root, branch, sessionID, sessionID).Scan(&seen, &since, &n)
	if err != nil {
		return false, false, false, fmt.Errorf("reading terminal session %d worktrees: %w", sessionID, err)
	}
	return seen.Valid, seen.Valid && seenBeforeRun(seen.String, since), n >= MaxSessionWorktrees, nil
}

// seenBeforeRun reports whether a ledger stamp is older than the run mark
// since. Both are agent_state_at stamps, so they compare as text; a mark
// that is NULL or not in that layout has no run to be stale against — false,
// so a reused worktree is then not touched and the Desktop counts it in the
// run it was first seen in, as before board #1018.
func seenBeforeRun(seen string, since sql.NullString) bool {
	if !since.Valid {
		return false
	}
	if _, err := time.Parse(agentStateAtLayout, since.String); err != nil {
		return false
	}
	return seen < since.String
}

// TouchSessionWorktree moves the last sighting (last_at) of session
// sessionID's recorded (root, branch) to at (agent_state_at format) when the
// stored one (last_at, else first_at) is older; first_at never changes.
// touched is false, with no error, when there is no such pair or it was seen
// at or after at already. last_at only moves forward; concurrent hooks of one
// run may both write it (the later stamp wins), which costs a write, not a
// wrong value.
func (db *DB) TouchSessionWorktree(ctx context.Context, sessionID int64, root, branch, at string) (touched bool, err error) {
	res, err := db.ExecContext(ctx, `UPDATE terminal_session_worktrees SET last_at = ?
		WHERE session_id = ? AND root = ? AND branch = ? AND COALESCE(last_at, first_at) < ?`,
		at, sessionID, root, branch, at)
	if err != nil {
		return false, fmt.Errorf("touching terminal session %d worktree: %w", sessionID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("touching terminal session %d worktree: %w", sessionID, err)
	}
	return n > 0, nil
}

// RecordSessionWorktree records (root, branch) for session sessionID at time
// `at` (agent_state_at format) inside tx, or in its own transaction when tx is
// nil. A pair already recorded is left as it is. recorded is false, with no
// error, when the pair was already there or the session already holds
// MaxSessionWorktrees rows.
func (db *DB) RecordSessionWorktree(ctx context.Context, tx *sql.Tx, sessionID int64, root, branch, at string) (recorded bool, err error) {
	if tx != nil {
		return recordSessionWorktree(ctx, tx, sessionID, root, branch, at)
	}
	own, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("recording terminal session %d worktree: %w", sessionID, err)
	}
	defer func() { _ = own.Rollback() }()
	recorded, err = recordSessionWorktree(ctx, own, sessionID, root, branch, at)
	if err != nil {
		return false, err
	}
	if err := own.Commit(); err != nil {
		return false, fmt.Errorf("recording terminal session %d worktree: %w", sessionID, err)
	}
	return recorded, nil
}

func recordSessionWorktree(ctx context.Context, tx *sql.Tx, sessionID int64, root, branch, at string) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`,
		sessionID).Scan(&n); err != nil {
		return false, fmt.Errorf("recording terminal session %d worktree: %w", sessionID, err)
	}
	if n >= MaxSessionWorktrees {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO terminal_session_worktrees (session_id, root, branch, first_at, last_at)
		VALUES (?, ?, ?, ?, ?)`, sessionID, root, branch, at, at)
	if err != nil {
		return false, fmt.Errorf("recording terminal session %d worktree: %w", sessionID, err)
	}
	added, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("recording terminal session %d worktree: %w", sessionID, err)
	}
	return added > 0, nil
}

// SessionWorktrees is session sessionID's recorded worktrees in first_at
// order; never nil.
func (db *DB) SessionWorktrees(ctx context.Context, sessionID int64) ([]SessionWorktree, error) {
	rows, err := db.QueryContext(ctx, `SELECT root, branch, first_at FROM terminal_session_worktrees
		WHERE session_id = ? ORDER BY first_at, root, branch`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading terminal session %d worktrees: %w", sessionID, err)
	}
	defer rows.Close()
	out := []SessionWorktree{}
	for rows.Next() {
		var w SessionWorktree
		if err := rows.Scan(&w.Root, &w.Branch, &w.FirstAt); err != nil {
			return nil, fmt.Errorf("reading terminal session %d worktrees: %w", sessionID, err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading terminal session %d worktrees: %w", sessionID, err)
	}
	return out, nil
}

// WorkbenchSessionWorktrees maps each worktree root any session of workbench
// workbenchID recorded to those sessions' ids, ascending; never nil. The
// sweep uses it for its owner hint.
func (db *DB) WorkbenchSessionWorktrees(ctx context.Context, workbenchID int64) (map[string][]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT w.root, w.session_id
		FROM terminal_session_worktrees w JOIN terminal_sessions s ON s.id = w.session_id
		WHERE s.project_id = ? ORDER BY w.root, w.session_id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading workbench %d session worktrees: %w", workbenchID, err)
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var root string
		var id int64
		if err := rows.Scan(&root, &id); err != nil {
			return nil, fmt.Errorf("reading workbench %d session worktrees: %w", workbenchID, err)
		}
		out[root] = append(out[root], id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading workbench %d session worktrees: %w", workbenchID, err)
	}
	return out, nil
}

// SessionWorktreeOwners maps each worktree root any session recorded, of
// any workbench, to those sessions' ids, ascending; never nil. The
// cleanup's repository pass reads it (#2402): a tree a session of another
// workbench, or of a folder that left its bench, saw lately is still that
// session's. Rows marked for deletion (delete_requested_at) are included
// on purpose: until such a row goes, what it recorded stays protected
// (fail closed).
func (db *DB) SessionWorktreeOwners(ctx context.Context) (map[string][]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT root, session_id
		FROM terminal_session_worktrees ORDER BY root, session_id`)
	if err != nil {
		return nil, fmt.Errorf("reading session worktree owners: %w", err)
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var root string
		var id int64
		if err := rows.Scan(&root, &id); err != nil {
			return nil, fmt.Errorf("reading session worktree owners: %w", err)
		}
		out[root] = append(out[root], id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading session worktree owners: %w", err)
	}
	return out, nil
}

// SessionWorktreeOwnersOf are the sessions, of any workbench, that
// recorded any of roots (spelled exactly as stored), ascending and
// distinct; nil for none. The repository pass reads it right before each
// removal and build delete (#2414): one indexed lookup
// (terminal_session_worktrees_root_idx) instead of the whole ledger.
// Rows marked for deletion count, as in SessionWorktreeOwners.
func (db *DB) SessionWorktreeOwnersOf(ctx context.Context, roots []string) ([]int64, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	args := make([]any, len(roots))
	for i, r := range roots {
		args[i] = r
	}
	q := `SELECT DISTINCT session_id FROM terminal_session_worktrees WHERE root IN (?` +
		strings.Repeat(", ?", len(roots)-1) + `) ORDER BY session_id`
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("reading the owners of %v: %w", roots, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the owners of %v: %w", roots, err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the owners of %v: %w", roots, err)
	}
	return out, nil
}

// SaveCleanupResult stores the JSON of session sessionID's last cleanup
// apply and its time at (agent_state_at format). Only that row changes;
// ErrTerminalSessionNotFound when there is none.
func (db *DB) SaveCleanupResult(ctx context.Context, sessionID int64, resultJSON, at string) error {
	res, err := db.ExecContext(ctx, `UPDATE terminal_sessions SET cleanup_result = ?, cleanup_at = ? WHERE id = ?`,
		resultJSON, at, sessionID)
	if err != nil {
		return fmt.Errorf("saving terminal session %d cleanup result: %w", sessionID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("saving terminal session %d cleanup result: %w", sessionID, err)
	}
	if n == 0 {
		return fmt.Errorf("saving terminal session %d cleanup result: %w", sessionID, ErrTerminalSessionNotFound)
	}
	return nil
}

// TerminalSessionStart is session sessionID's created_at.
// ErrTerminalSessionNotFound when there is no such row; a created_at that
// does not parse is an error, never a zero time (the cleanup's ownership
// rule compares against it, and a zero start would make everything young).
func (db *DB) TerminalSessionStart(ctx context.Context, sessionID int64) (time.Time, error) {
	var raw string
	err := db.QueryRowContext(ctx, `SELECT created_at FROM terminal_sessions WHERE id = ?`, sessionID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("reading terminal session %d start: %w", sessionID, ErrTerminalSessionNotFound)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("reading terminal session %d start: %w", sessionID, err)
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading terminal session %d start: created_at %q: %w", sessionID, raw, err)
	}
	return at, nil
}

// SessionTargetBranches is the trimmed, non-empty `branch` of every target
// session sessionID linked (terminal_session_targets, PROJ-14), each once,
// in name order; empty, never nil, when there is none.
func (db *DB) SessionTargetBranches(ctx context.Context, sessionID int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT TRIM(t.branch) FROM terminal_session_targets st
		JOIN targets t ON t.id = st.target_id
		WHERE st.session_id = ? AND TRIM(t.branch) != '' ORDER BY 1`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading terminal session %d target branches: %w", sessionID, err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, fmt.Errorf("reading terminal session %d target branches: %w", sessionID, err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading terminal session %d target branches: %w", sessionID, err)
	}
	return out, nil
}

// TerminalSessionActivity is one terminal_sessions row as the session
// cleanup's in-use and recent-owner catches read it. The stamps are as
// stored ("" = NULL): the caller decides what an unreadable one means.
type TerminalSessionActivity struct {
	ID           int64
	WorkbenchID  int64 // 0 = a standalone terminal
	Title        string
	AgentCwd     string // agent_cwd (board #565); "" = unknown
	AgentStateAt string // agent_state_at
	LastActiveAt string // last_active_at
	Finished     bool   // finished_at is set
	FinishedAt   string // finished_at
	// DeleteRequested is delete_requested_at set: the row is being deleted
	// (board #1716); the read stays unfiltered, the catches decide.
	DeleteRequested bool
	// Kind is the row's kind (claude, codex, shell) and Folder its
	// folder_path: a shell never reports AgentCwd, so where it was opened
	// is all the cleanup knows of it (#2402).
	Kind   string
	Folder string
}

// ListTerminalSessionActivity is every terminal session of every workbench
// and every standalone one, in id order, read in a read-only transaction.
func (db *DB) ListTerminalSessionActivity(ctx context.Context) ([]TerminalSessionActivity, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading terminal session activity: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(project_id, 0), title, COALESCE(agent_cwd, ''),
		COALESCE(agent_state_at, ''), last_active_at, finished_at IS NOT NULL,
		COALESCE(finished_at, ''), delete_requested_at IS NOT NULL, COALESCE(kind, ''), COALESCE(folder_path, '')
		FROM terminal_sessions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("reading terminal session activity: %w", err)
	}
	defer rows.Close()
	out := []TerminalSessionActivity{}
	for rows.Next() {
		var a TerminalSessionActivity
		if err := rows.Scan(&a.ID, &a.WorkbenchID, &a.Title, &a.AgentCwd, &a.AgentStateAt,
			&a.LastActiveAt, &a.Finished, &a.FinishedAt, &a.DeleteRequested, &a.Kind, &a.Folder); err != nil {
			return nil, fmt.Errorf("reading terminal session activity: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading terminal session activity: %w", err)
	}
	return out, nil
}

// TerminalSessionActivityOf is the activity row of one session (the columns
// ListTerminalSessionActivity reads); false when there is no such row.
func (db *DB) TerminalSessionActivityOf(ctx context.Context, id int64) (TerminalSessionActivity, bool, error) {
	var a TerminalSessionActivity
	err := db.QueryRowContext(ctx, `SELECT id, COALESCE(project_id, 0), title, COALESCE(agent_cwd, ''),
		COALESCE(agent_state_at, ''), last_active_at, finished_at IS NOT NULL,
		COALESCE(finished_at, ''), delete_requested_at IS NOT NULL, COALESCE(kind, ''), COALESCE(folder_path, '')
		FROM terminal_sessions WHERE id = ?`, id).Scan(&a.ID, &a.WorkbenchID, &a.Title, &a.AgentCwd,
		&a.AgentStateAt, &a.LastActiveAt, &a.Finished, &a.FinishedAt, &a.DeleteRequested, &a.Kind, &a.Folder)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, fmt.Errorf("reading terminal session %d activity: %w", id, err)
	}
	return a, true, nil
}

// FinishedSessionForCleanup is one session the automatic cleanup may apply
// (board #2131, #2402): its workbench, when it ended, whether it ended by
// going quiet rather than by finish_session, its finish (zero for a quiet
// row) and last cleanup (zero / "" = none). The name is kept from before
// quiet sessions counted; EndedAt is finished_at, else the last activity.
type FinishedSessionForCleanup struct {
	SessionID, WorkbenchID int64
	EndedAt                time.Time
	// Quiet: finished_at is NULL and the row has been idle since EndedAt.
	Quiet                 bool
	FinishedAt, CleanupAt time.Time
	CleanupResult         string
}

// EndedSessionsForCleanup is every agent session of a workbench that ended
// at or after since and is not being deleted (the Desktop's background
// cleanup owns those): finished (finish_session), or never finished but
// quiet — its newest of last_active_at, agent_state_at and closed_at is at
// or before quietBefore. The never-cleaned first, then by last cleanup,
// oldest first. The stamps have different layouts (last_active_at has
// whole seconds, agent_state_at milliseconds), so quietness is decided in
// Go, not by string order. SQL only drops the rows no stamp of which
// reaches since, comparing the first 19 characters (to the second, the
// layouts' common part; every writer stores UTC with a Z), so it never
// drops a row Go would keep, and a long-quiet history is not read. A stamp
// that does not parse skips its row (it is not known to have ended), an
// unreadable cleanup_at reads as never.
func (db *DB) EndedSessionsForCleanup(ctx context.Context, since, quietBefore time.Time) ([]FinishedSessionForCleanup, error) {
	sinceStamp := AgentStateStamp(since)
	rows, err := db.QueryContext(ctx, `SELECT id, project_id, COALESCE(finished_at, ''), COALESCE(last_active_at, ''),
		COALESCE(agent_state_at, ''), COALESCE(closed_at, ''), COALESCE(cleanup_at, ''), COALESCE(cleanup_result, '')
		FROM terminal_sessions
		WHERE project_id IS NOT NULL AND kind IN `+agentkind.SQLKinds()+`
		AND (finished_at IS NULL OR finished_at >= ?) AND `+NotDeletingSQL+`
		AND (finished_at IS NOT NULL OR substr(last_active_at, 1, 19) >= ?
			OR substr(agent_state_at, 1, 19) >= ? OR substr(closed_at, 1, 19) >= ?)
		ORDER BY cleanup_at IS NOT NULL, cleanup_at, id`, sinceStamp, sinceStamp[:19], sinceStamp[:19], sinceStamp[:19])
	if err != nil {
		return nil, fmt.Errorf("reading ended sessions: %w", err)
	}
	defer rows.Close()
	var out []FinishedSessionForCleanup
	for rows.Next() {
		var s FinishedSessionForCleanup
		var finished, active, state, closed, cleaned string
		if err := rows.Scan(&s.SessionID, &s.WorkbenchID, &finished, &active, &state, &closed, &cleaned, &s.CleanupResult); err != nil {
			return nil, fmt.Errorf("reading ended sessions: %w", err)
		}
		if finished != "" {
			at, ok := ParseAgentStateStamp(finished)
			if !ok {
				continue
			}
			s.FinishedAt, s.EndedAt = at, at
		} else {
			at, ok := lastActivity(active, state, closed)
			if !ok || at.After(quietBefore) || at.Before(since) {
				continue
			}
			s.EndedAt, s.Quiet = at, true
		}
		s.CleanupAt, _ = ParseAgentStateStamp(cleaned)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading ended sessions: %w", err)
	}
	return out, nil
}

// ParseActivityStamp reads one of the stamps that say a session was active
// (last_active_at: whole seconds; agent_state_at: milliseconds): RFC 3339
// with or without a fraction. The quiet-session listing and the cleanup's
// re-check both read their stamps through it, so they cannot disagree on
// which stamps parse; false when s is not one.
func ParseActivityStamp(s string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, s)
	return at, err == nil
}

// lastActivity is the newest of the given stamps (RFC 3339, whole seconds
// or fractions; "" = absent); false when none is present or one does not
// parse.
func lastActivity(stamps ...string) (time.Time, bool) {
	var newest time.Time
	for _, st := range stamps {
		if st == "" {
			continue
		}
		at, ok := ParseActivityStamp(st)
		if !ok {
			return time.Time{}, false
		}
		if at.After(newest) {
			newest = at
		}
	}
	return newest, !newest.IsZero()
}
