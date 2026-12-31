package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"watchtower/internal/agentkind"
)

var ErrTerminalSessionNotFound = errors.New("terminal session not found")

// NotDeletingSQL is the one filter every list read of terminal_sessions
// carries (spec §4, board #1716): a row with delete_requested_at set is
// deleted as far as the owner is concerned, so it leaves every list, the
// phone and every session start. Lookups by id stay unfiltered; the guard
// TestProj17_DeletingRowsLeaveEveryList names them. Qualify it with the
// table alias when the query has one ("s." + NotDeletingSQL).
const NotDeletingSQL = "delete_requested_at IS NULL"

// agentStateAtLayout is agent_state_at's fixed-width UTC form: string order
// is time order, and the Desktop parses it pinned to UTC.
const agentStateAtLayout = "2006-01-02T15:04:05.000Z"

// AgentStateStamp is at the way agent_state_at and agent_background_at store
// it: compare-and-clear callers rebuild a stored stamp from its parsed time.
func AgentStateStamp(at time.Time) string { return at.UTC().Format(agentStateAtLayout) }

// ParseAgentStateStamp reads a stamp in agentStateAtLayout (agent_state_at,
// chat_question_at, owner_presence.seen_at); false when s is not one.
func ParseAgentStateStamp(s string) (time.Time, bool) {
	at, err := time.Parse(agentStateAtLayout, s)
	return at, err == nil
}

// agentStateAtGlob matches a stamp in agentStateAtLayout. A stored stamp that
// does not match never blocks a write: string order means nothing for it, and
// the next write replaces it with a valid one.
const agentStateAtGlob = "[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9]Z"

// TerminalSession is the slice of a terminal_sessions row Go reads; the
// Desktop owns every other column but the agent state, which only the
// workbench hooks write.
type TerminalSession struct {
	ID             int64
	WorkbenchID    sql.NullInt64
	Kind           string
	Title          string
	TitleSource    string
	FolderPath     string
	AgentSessionID sql.NullString // the agent's own session id (Claude Code or Codex); NULL on a codex row until its first SessionStart
	TranscriptPath sql.NullString // agent_transcript_path; GetTerminalSession leaves it unread (sessionagent.LoadSession, TerminalTranscriptPath)
	WorktreeBranch sql.NullString // worktree_branch: the wt/<slug> branch of the worktree Watchtower created for this row; NULL = none
	WorktreeBase   string         // worktree_base: the commit WorktreeBranch was cut from; "" with no worktree
	TargetID       int64          // target_id: the target the session works on; 0 = none
	AgentState     sql.NullString
	AgentStateAt   time.Time     // zero when never reported
	AgentFailure   *AgentFailure // nil when the stored state is no StopFailure
	Finished       bool          // finished_at is set (finish_session)
	TurnEnd        sql.NullInt64 // agent_turn_end: the transcript's size at the run's last Stop hook
	ToolRun        bool          // agent_tool_run: a main-thread PostToolUse wrote the stored state
	Background     sql.NullInt64 // agent_background: in-flight background subagents; NULL = none / unknown
	BackgroundAt   time.Time     // agent_background_at; zero when NULL or unreadable
	// BackgroundShells is agent_background_shells: in-flight background
	// shells the Stop counted beside Background (board #1712); NULL = none /
	// unknown.
	BackgroundShells sql.NullInt64
	ChatQuestionAt   string        // chat_question_at as stored; "" when there is no chat question
	AutomationRunID  sql.NullInt64 // automation_run_id (00122): the run that started the session; NULL = none. Read by the Desktop launch center (P5 part 2)
	// WorkbenchFolderID is the workbench folder the session was started for
	// (00209); NULL on a standalone terminal. ParentSessionID is the session
	// that started it as a sub-session; NULL = none. Both read as NULL on a
	// database not yet migrated past 00209.
	WorkbenchFolderID sql.NullInt64
	ParentSessionID   sql.NullInt64
}

// terminalFolderLinkCols selects workbench_folder_id and parent_session_id
// (00209), or two NULLs on a database not yet migrated past it: the readers
// that open a database without migrating it (`workbench asks`, the ask
// guard) read them as NULL rather than failing the row. The column check is
// cached per handle once found (the hooks' hot path).
func (db *DB) terminalFolderLinkCols() (string, error) {
	ok, err := db.hasColumnsCached(context.Background(), "terminal_sessions", "workbench_folder_id", "parent_session_id")
	if err != nil {
		return "", err
	}
	if !ok {
		return `NULL, NULL`, nil
	}
	return `workbench_folder_id, parent_session_id`, nil
}

// terminalBackgroundShells reads row id's agent_background_shells (00186)
// on its own, only for a row with a background count: a database not yet
// migrated past it (the readers that open without migrating, such as the
// Stop ask guard and `workbench asks`) reads as no shells rather than
// failing the row.
func (db *DB) terminalBackgroundShells(id int64) (sql.NullInt64, error) {
	ok, err := db.HasColumns("terminal_sessions", "agent_background_shells")
	if err != nil || !ok {
		return sql.NullInt64{}, err
	}
	var n sql.NullInt64
	if err := db.QueryRow(`SELECT agent_background_shells FROM terminal_sessions WHERE id = ?`, id).Scan(&n); err != nil {
		return sql.NullInt64{}, fmt.Errorf("reading terminal session %d background shells: %w", id, err)
	}
	return n, nil
}

// AgentFailure flags a stored `waiting` as a turn that ended on an error (a
// StopFailure hook). At is agent_failed_at, the agent_state_at of the write
// that set it or, when a counted Stop kept the error, of that write: a write
// stamps it with its own time, so At is read-only.
type AgentFailure struct {
	At    string
	Error string // the StopFailure error type, clipped by the hook; '' = unknown
}

func (db *DB) GetTerminalSession(id int64) (*TerminalSession, error) {
	var s TerminalSession
	var stateAt, failedAt, backgroundAt sql.NullString
	var agentError string
	links, err := db.terminalFolderLinkCols()
	if err != nil {
		return nil, err
	}
	err = db.QueryRow(`SELECT id, project_id, kind, title, title_source, folder_path, agent_session_id,
		agent_state, agent_state_at, agent_failed_at, agent_error, finished_at IS NOT NULL,
		agent_turn_end, agent_tool_run, agent_background, agent_background_at, worktree_branch,
		CASE WHEN chat_question IS NULL THEN '' ELSE COALESCE(chat_question_at, '') END,
		automation_run_id, COALESCE(worktree_base, ''), COALESCE(target_id, 0), `+links+`
		FROM terminal_sessions WHERE id = ?`, id).
		Scan(&s.ID, &s.WorkbenchID, &s.Kind, &s.Title, &s.TitleSource, &s.FolderPath, &s.AgentSessionID,
			&s.AgentState, &stateAt, &failedAt, &agentError, &s.Finished, &s.TurnEnd, &s.ToolRun,
			&s.Background, &backgroundAt, &s.WorktreeBranch, &s.ChatQuestionAt, &s.AutomationRunID,
			&s.WorktreeBase, &s.TargetID,
			&s.WorkbenchFolderID, &s.ParentSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTerminalSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading terminal session %d: %w", id, err)
	}
	// An unreadable stamp reads as never reported rather than failing the
	// row: the /clear id move and `terminal title` read it too, and the next
	// state write stores a valid stamp again.
	if stateAt.Valid {
		if at, perr := time.Parse(agentStateAtLayout, stateAt.String); perr == nil {
			s.AgentStateAt = at
		}
	}
	s.BackgroundAt = parsedStampOrZero(backgroundAt)
	if s.Background.Valid {
		if s.BackgroundShells, err = db.terminalBackgroundShells(id); err != nil {
			return nil, err
		}
	}
	if failedAt.Valid {
		s.AgentFailure = &AgentFailure{At: failedAt.String, Error: agentError}
	}
	return &s, nil
}

// TerminalTranscriptPath reads row id's agent_transcript_path, the path the
// agent's SessionStart reported. GetTerminalSession leaves it out: the
// column is 00109's, and the readers that open a database without migrating
// it (`workbench asks`, the Claude hooks) keep working on a 00108 database.
// The session adapter reads it for an agent that keeps the path
// (sessionagent.LoadSession), whose rows exist only once 00109 ran. A
// missing row is ErrTerminalSessionNotFound.
func (db *DB) TerminalTranscriptPath(id int64) (sql.NullString, error) {
	var path sql.NullString
	err := db.QueryRow(`SELECT agent_transcript_path FROM terminal_sessions WHERE id = ?`, id).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return path, ErrTerminalSessionNotFound
	}
	if err != nil {
		return path, fmt.Errorf("reading terminal session %d transcript path: %w", id, err)
	}
	return path, nil
}

// PlacedSession is a session row Watchtower started in a worktree it
// created (board #229): folder_path is the agent's cwd inside it.
type PlacedSession struct {
	ID         int64
	FolderPath string
	Branch     string
}

// PlacedSessions lists the workbench's placed session rows, by id.
func (db *DB) PlacedSessions(workbenchID int64) ([]PlacedSession, error) {
	rows, err := db.Query(`SELECT id, folder_path, worktree_branch FROM terminal_sessions
		WHERE project_id = ? AND worktree_branch IS NOT NULL ORDER BY id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing placed sessions: %w", err)
	}
	defer rows.Close()
	var out []PlacedSession
	for rows.Next() {
		var s PlacedSession
		if err := rows.Scan(&s.ID, &s.FolderPath, &s.Branch); err != nil {
			return nil, fmt.Errorf("listing placed sessions: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// HeldWorktreeBranches lists every worktree_branch a session row still
// holds, across all workbenches (one repository can back several), in one
// read-only transaction. `workbench worktree create` never hands out one
// of these names again, even after the worktree and branch were cleaned up.
func (db *DB) HeldWorktreeBranches(ctx context.Context) ([]string, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("listing held worktree branches: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT worktree_branch FROM terminal_sessions
		WHERE worktree_branch IS NOT NULL ORDER BY worktree_branch`)
	if err != nil {
		return nil, fmt.Errorf("listing held worktree branches: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, fmt.Errorf("listing held worktree branches: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing held worktree branches: %w", err)
	}
	return out, nil
}

// AgentCwd is what a claude row records of its main agent's working
// directory (board #566), with the start of the run it belongs to.
type AgentCwd struct {
	Path     string    // agent_cwd; "" when unknown
	At       time.Time // agent_cwd_at; zero when NULL or unreadable
	RunStart time.Time // the run mark's stamp (agent_turns' since); zero when none or unreadable
}

// WouldRecord says a hook's cwd, reported at the time at, changes the
// stored one under SetTerminalAgentCwd's guards: a different, non-empty
// path, reported after the stored one (an unreadable stamp never blocks)
// and not before the run mark (a late async hook of the previous run).
func (c AgentCwd) WouldRecord(cwd string, at time.Time) bool {
	return cwd != "" && cwd != c.Path && (c.At.IsZero() || at.After(c.At)) &&
		(c.RunStart.IsZero() || !at.Before(c.RunStart))
}

// TerminalAgentCwd reads row id's working directory and its run's start
// (zero AgentCwd when the row is gone). Only the hooks need it, on a
// migrated database; GetTerminalSession leaves the columns out, so the
// readers that open a database without migrating it (`workbench asks`, the
// ask guard) never depend on 00110.
func (db *DB) TerminalAgentCwd(id int64) (AgentCwd, error) {
	var cwd, cwdAt, runStart sql.NullString
	err := db.QueryRow(`SELECT agent_cwd, agent_cwd_at, `+runStartExpr+`
		FROM terminal_sessions WHERE id = ?`, id).Scan(&cwd, &cwdAt, &runStart)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentCwd{}, nil
	}
	if err != nil {
		return AgentCwd{}, fmt.Errorf("reading terminal session %d working directory: %w", id, err)
	}
	return AgentCwd{Path: cwd.String, At: parsedStampOrZero(cwdAt), RunStart: parsedStampOrZero(runStart)}, nil
}

// TerminalDeleteRequestedAt is row id's delete_requested_at (board #1716;
// read by the Desktop and by the hub's phone close, which re-reads its row
// after a DELETE that wrote nothing): the moment a delete took effect;
// "" when the row is not being deleted.
// ErrTerminalSessionNotFound when there is no such row.
func (db *DB) TerminalDeleteRequestedAt(ctx context.Context, id int64) (string, error) {
	var at sql.NullString
	err := db.QueryRowContext(ctx, `SELECT delete_requested_at FROM terminal_sessions WHERE id = ?`, id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrTerminalSessionNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reading terminal session %d delete request: %w", id, err)
	}
	return at.String, nil
}

// MarkTerminalDeleteRequested is the phone close's mark (phone session close
// spec §4.3 step 5, PROJ-17 amendment): row id's delete_requested_at becomes
// stamp only while no mark is set, so whoever marks first — the Desktop's
// delete or this close — wins. False when the row is missing or already
// marked. stamp is unique per close (RFC 3339 with nanoseconds): the clear
// and the DELETE below act only on it.
func (db *DB) MarkTerminalDeleteRequested(ctx context.Context, id int64, stamp string) (bool, error) {
	res, err := db.ExecContext(ctx,
		`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ? AND delete_requested_at IS NULL`, stamp, id)
	if err != nil {
		return false, fmt.Errorf("marking terminal session %d closing: %w", id, err)
	}
	return rowsChanged(res, fmt.Sprintf("marking terminal session %d closing", id))
}

// ClearTerminalDeleteRequested takes back the phone close's mark: only while
// row id still carries stamp, so a mark another writer put there stays.
func (db *DB) ClearTerminalDeleteRequested(ctx context.Context, id int64, stamp string) error {
	_, err := db.ExecContext(ctx,
		`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ? AND delete_requested_at = ?`, id, stamp)
	if err != nil {
		return fmt.Errorf("clearing the close mark of terminal session %d: %w", id, err)
	}
	return nil
}

// WorkbenchSessionIDs is every session row of workbench workbenchID, by id
// (the rows its delete takes with it).
func (db *DB) WorkbenchSessionIDs(ctx context.Context, workbenchID int64) ([]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM terminal_sessions WHERE project_id = ? ORDER BY id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions of workbench %d: %w", workbenchID, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("listing the sessions of workbench %d: %w", workbenchID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the sessions of workbench %d: %w", workbenchID, err)
	}
	return ids, nil
}

// DeleteMarkedTerminalSession deletes row id of a clean phone close, only
// while it still carries the close's stamp. False when the mark was cleared
// or replaced meanwhile (a Mac Resume), or the row is gone.
func (db *DB) DeleteMarkedTerminalSession(ctx context.Context, id int64, stamp string) (bool, error) {
	return db.deleteMarkedSession(ctx, id, `DELETE FROM terminal_sessions WHERE id = ? AND delete_requested_at = ?`, stamp, nil, nil)
}

// deleteMarkedSession runs del, which deletes row id while it carries stamp, and
// gives back the owner's lines in a first prompt that was never sent. check,
// when set, is asked first (checkLifted). with, when set, writes in the same
// transaction once the row is deleted. An error of either keeps the row.
func (db *DB) deleteMarkedSession(ctx context.Context, id int64, del, stamp string, check, with func(*sql.Tx) error) (gone bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("deleting closed terminal session %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if check != nil {
		if ours, err := checkLifted(ctx, tx, id, stamp, check); err != nil || !ours {
			return false, err
		}
	}
	lines, err := openedLinesOf(ctx, tx, id) // the delete unties them from the row
	if err != nil {
		return false, err
	}
	var held string
	var target int64
	err = tx.QueryRowContext(ctx, del+` RETURNING COALESCE(held_prompt, ''), COALESCE(target_id, 0)`, id, stamp).Scan(&held, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("deleting closed terminal session %d: %w", id, err)
	}
	if err := reopenHeldLines(ctx, tx, lines, held, target); err != nil {
		return false, err
	}
	if with != nil {
		if err := with(tx); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("deleting closed terminal session %d: %w", id, err)
	}
	return true, nil
}

// DeleteMarkedChildlessTerminalSession is DeleteMarkedTerminalSession for
// the Watchman's close_session: the row goes only while it still carries
// stamp and no agent row (a row being deleted included) names it as its
// parent, checked in the same statement, so a sub-session launched after the
// close's own check keeps the row (deleting it would set the child's parent
// to NULL and cut it off the tree). False when a child holds it, the mark
// was cleared or replaced, or the row is gone. The phone close keeps
// DeleteMarkedTerminalSession: its semantics do not change. check (nil = none)
// is asked first in the delete's own transaction (checkLifted), so a Take back
// that committed before it keeps the row. with (nil = none) writes in that
// transaction too, and only when this call deleted the row: what it says of the
// close is said once, whoever else tries.
func (db *DB) DeleteMarkedChildlessTerminalSession(ctx context.Context, id int64, stamp string, check, with func(*sql.Tx) error) (bool, error) {
	return db.deleteMarkedSession(ctx, id, `DELETE FROM terminal_sessions WHERE id = ? AND delete_requested_at = ?
		AND NOT EXISTS (SELECT 1 FROM terminal_sessions c WHERE c.parent_session_id = terminal_sessions.id AND c.kind <> 'shell')`, stamp, check, with)
}

// MarkTerminalClosing is MarkTerminalDeleteRequested with a say: with runs
// first in the mark's own transaction, so what it reads (is the session still
// Watchman's to close?) and what it writes stand or fall with the mark. Its
// error, returned as it is, marks nothing.
func (db *DB) MarkTerminalClosing(ctx context.Context, id int64, stamp string, with func(*sql.Tx) error) (marked bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("marking terminal session %d closing: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if with != nil {
		if err := with(tx); err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ? AND delete_requested_at IS NULL`, stamp, id)
	if err != nil {
		return false, fmt.Errorf("marking terminal session %d closing: %w", id, err)
	}
	if marked, err = rowsChanged(res, fmt.Sprintf("marking terminal session %d closing", id)); err != nil || !marked {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("marking terminal session %d closing: %w", id, err)
	}
	return true, nil
}

// ErrCloseMarkLost is CheckMarkedSession's for a row that no longer carries
// the close's mark: another writer cleared or replaced it, or deleted the row.
var ErrCloseMarkLost = errors.New("the session is no longer marked by this close")

// CheckMarkedSession asks check about a session this close marked with stamp,
// as if it were not marked; it changes nothing.
func (db *DB) CheckMarkedSession(ctx context.Context, id int64, stamp string, check func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("checking closed terminal session %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	ours, err := checkLifted(ctx, tx, id, stamp, check)
	if err == nil && !ours {
		return ErrCloseMarkLost
	}
	return err
}

// checkLifted runs check with row id's own close mark lifted (every list hides
// a marked row) and puts the mark back. False when the row does not carry
// stamp; an error of check is returned as it is, and the caller rolls back.
func checkLifted(ctx context.Context, tx *sql.Tx, id int64, stamp string, check func(*sql.Tx) error) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ? AND delete_requested_at = ?`, id, stamp)
	if err != nil {
		return false, fmt.Errorf("checking closed terminal session %d: %w", id, err)
	}
	if ours, err := rowsChanged(res, fmt.Sprintf("checking closed terminal session %d", id)); err != nil || !ours {
		return false, err
	}
	if err := check(tx); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, stamp, id); err != nil {
		return false, fmt.Errorf("checking closed terminal session %d: %w", id, err)
	}
	return true, nil
}

// runStartExpr is the row's run mark stamp, agent_turns' since; NULL when
// agent_turns is NULL or not JSON (json_extract would fail on it).
const runStartExpr = `CASE WHEN json_valid(agent_turns) THEN json_extract(agent_turns, '$.since') END`

// runMarkJSON is agent_turns with the run mark since (an SQL expression) and
// nothing else but the row's brief claim, which the same process keeps; NULL
// when it has neither. json_patch drops what is NULL.
func runMarkJSON(since string) string {
	return `NULLIF(json_patch('{}', json_object('since', ` + since + `, 'brief', ` + runBriefExpr + `,
		'brief_owed', json(CASE WHEN json_valid(agent_turns) THEN json_extract(agent_turns, '$.brief_owed') END))), '{}')`
}

// TerminalRanSQL is a terminal_sessions row's "its conversation had a run":
// the run's mark (agent_turns' since; its writers are listed at
// agentbus.ReasonNotStarted) or a transcript path. The one definition: a
// message's wake (agentbus) and a launch (TerminalConversationRan) read it.
// The JSON read sits under a CASE: SQLite does not promise to short-circuit
// AND, and json_type on a malformed agent_turns raises an error. A malformed
// value reads as no mark.
const TerminalRanSQL = `(agent_transcript_path IS NOT NULL
	OR CASE WHEN json_valid(agent_turns) THEN json_type(agent_turns, '$.since') END IS 'text')`

// TerminalConversationRan reports whether conversation sessionID of row id
// had a run (TerminalRanSQL). A row that is gone or being deleted, or holds
// another conversation, knows nothing about this one: ErrTerminalSessionNotFound.
func (db *DB) TerminalConversationRan(ctx context.Context, id int64, sessionID string) (bool, error) {
	var ran bool
	err := db.QueryRowContext(ctx, `SELECT `+TerminalRanSQL+` FROM terminal_sessions
		WHERE id = ? AND agent_session_id = ? AND `+NotDeletingSQL, id, sessionID).Scan(&ran)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrTerminalSessionNotFound
	}
	if err != nil {
		return false, fmt.Errorf("reading whether terminal session %d ran: %w", id, err)
	}
	return ran, nil
}

// parsedStampOrZero reads a nullable agentStateAtLayout column; zero when
// NULL or unreadable.
func parsedStampOrZero(stamp sql.NullString) time.Time {
	if !stamp.Valid {
		return time.Time{}
	}
	at, _ := ParseAgentStateStamp(stamp.String)
	return at
}

// SetTerminalSessionAITitle stores an AI title only over a provisional one:
// an owner rename ('user') and an earlier AI title ('ai') are kept.
func (db *DB) SetTerminalSessionAITitle(id int64, title string) (bool, error) {
	res, err := db.Exec(`UPDATE terminal_sessions SET title = ?, title_source = 'ai'
		WHERE id = ? AND title_source = 'auto'`, title, id)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d title: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d title: %w", id, err)
	}
	return n > 0, nil
}

// SwitchTerminalAgentSessionID points workbench workbenchID's agent row id at the
// conversation (Claude Code or Codex) it now runs — the SessionStart hook
// after /clear or a resume that switched conversations, so the Desktop's next relaunch
// resumes it. The same column write as the Desktop's
// `TerminalSessionQueries.replaceAgentSessionID` but for the run's mark
// (below); false when the row is not
// that project's agent row or already holds sessionID. The new conversation
// has its own transcript, so the turn order measured in the old one goes,
// and so do the background agent count (agent_background and
// agent_background_at) its Stop snapshotted, its agent turns (agent_turns),
// its chat question (chat_question, chat_question_at) and the old transcript's
// path (agent_transcript_path; the switch's SessionStart stores the new one).
// The working directory (agent_cwd, agent_cwd_at) and the run's mark
// (agent_turns' since) with the brief's claim, each when there, stay: the same process
// switched conversations, it did not move or start a new run (the agent bus
// reads the mark as "the row ran", agentbus.ReasonNotStarted). The Desktop's Start fresh drops
// the mark too: its conversation has not run yet. The plugin's mark
// (hook_plugin_at) stays here for the same reason, and goes there.
func (db *DB) SwitchTerminalAgentSessionID(id, workbenchID int64, sessionID string) (bool, error) {
	return switchAgentSessionIDOn(db, id, workbenchID, sessionID)
}

// switchAgentSessionIDOn is SwitchTerminalAgentSessionID on db, a handle or a transaction.
func switchAgentSessionIDOn(db txExecer, id, workbenchID int64, sessionID string) (bool, error) {
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = NULL,
		agent_turn_end = NULL, agent_tool_run = 0,
		agent_background = NULL, agent_background_at = NULL, agent_background_shells = NULL,
		chat_question = NULL, chat_question_at = NULL,
		agent_turns = `+runMarkJSON(runStartExpr)+`
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id IS NOT ?`,
		sessionID, id, workbenchID, sessionID)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d claude session id: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d claude session id: %w", id, err)
	}
	return n > 0, nil
}

// SetTerminalAgentSessionID stores the session id the first hook of an agent
// that mints its own id reported (Codex, spec 2026-10-12 §5): it writes only
// over a NULL id on workbench workbenchID's agent row id and never moves an id
// once set (that is SwitchTerminalAgentSessionID's switch path), so a row whose
// id the app gave at launch never changes. transcriptPath goes to
// agent_transcript_path ("" stores NULL). Like SwitchTerminalAgentSessionID it
// clears the turn order, the background agent count, the agent turns and
// the chat question. false when a guard held it back or sessionID is "".
func (db *DB) SetTerminalAgentSessionID(id, workbenchID int64, sessionID, transcriptPath string) (bool, error) {
	return setAgentSessionIDOn(db, id, workbenchID, sessionID, transcriptPath)
}

// setAgentSessionIDOn is SetTerminalAgentSessionID on db, a handle or a transaction.
func setAgentSessionIDOn(db txExecer, id, workbenchID int64, sessionID, transcriptPath string) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = NULLIF(?, ''),
		agent_turn_end = NULL, agent_tool_run = 0,
		agent_background = NULL, agent_background_at = NULL, agent_background_shells = NULL,
		chat_question = NULL, chat_question_at = NULL,
		agent_turns = NULL
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id IS NULL`,
		sessionID, transcriptPath, id, workbenchID)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d agent session id: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d agent session id: %w", id, err)
	}
	return n > 0, nil
}

// SetTerminalTranscriptPath stores path, the transcript path a SessionStart
// (or a Stop: harness.StopTranscriptReporter) of conversation sessionID
// reported, on workbench workbenchID's agent row id, of any agent kind. Its
// readers: the feed and the turn probe of an agent that keeps the path, the
// session host's watch, and TerminalRanSQL. The row must still run
// sessionID. false when path is "", nothing changed or a guard held it back.
func (db *DB) SetTerminalTranscriptPath(id, workbenchID int64, sessionID, path string) (bool, error) {
	return setTranscriptPathOn(db, id, workbenchID, sessionID, path)
}

// setTranscriptPathOn is SetTerminalTranscriptPath on db, a handle or a transaction.
func setTranscriptPathOn(db txExecer, id, workbenchID int64, sessionID, path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_transcript_path = ?
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_transcript_path IS NOT ?`,
		path, id, workbenchID, sessionID, path)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d transcript path: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d transcript path: %w", id, err)
	}
	return n > 0, nil
}

// MarkTerminalAgentRun starts a new process run of workbench workbenchID's
// agent row id — the SessionStart hook of a launch or a resume of
// conversation sessionID, stamped at — when the workbench's folder has the session
// state hooks: the previous run's state, error, turn order, background
// agent count (agent_background, agent_background_at), agent turns
// (agent_turns: its teammates and subagents died with the process; only the
// run's mark stays, so a late hook of the old run writes no turn back, and the
// brief's claim, which names its own run) and chat
// question (chat_question, chat_question_at) go, and
// agent_state_at becomes at even when nothing was stored. That stamp with no
// state is the run's mark: the hooks run, and the agent has not started a
// turn, so no permission dialog can be on screen (the Desktop's PROJ-12
// Return, board #396). It also keeps the new run's first state from being
// skipped as a repeat of the previous run's last one, and a late async hook
// of the previous run (stamped earlier) from landing. Same row guards as
// SetTerminalAgentState; false when a guard held it back or a newer stamp
// is stored. cwd is the new run's working directory (board #566), stored in
// agent_cwd stamped at; "" stores NULL in both cwd columns.
func (db *DB) MarkTerminalAgentRun(id, workbenchID int64, sessionID string, at time.Time, cwd string) (bool, error) {
	return markAgentRunOn(db, id, workbenchID, sessionID, at, cwd)
}

// markAgentRunOn is MarkTerminalAgentRun on db, a handle or a transaction.
func markAgentRunOn(db txExecer, id, workbenchID int64, sessionID string, at time.Time, cwd string) (bool, error) {
	stamp := at.UTC().Format(agentStateAtLayout)
	var cwdValue, cwdAt sql.NullString
	if cwd != "" {
		cwdValue = sql.NullString{String: cwd, Valid: true}
		cwdAt = sql.NullString{String: stamp, Valid: true}
	}
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = ?,
		agent_failed_at = NULL, agent_error = '', agent_turn_end = NULL, agent_tool_run = 0,
		agent_background = NULL, agent_background_at = NULL, agent_background_shells = NULL,
		chat_question = NULL, chat_question_at = NULL,
		agent_turns = `+runMarkJSON("?")+`, agent_cwd = ?, agent_cwd_at = ?
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND (agent_state_at IS NULL OR agent_state_at < ? OR agent_state_at NOT GLOB '`+agentStateAtGlob+`')`,
		stamp, stamp, cwdValue, cwdAt, id, workbenchID, sessionID, stamp)
	if err != nil {
		return false, fmt.Errorf("marking terminal session %d's new run: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("marking terminal session %d's new run: %w", id, err)
	}
	return n > 0, nil
}

// ClearTerminalAgentState starts a new process run of workbench workbenchID's
// agent row id with no agent state when the folder lacks the session state
// hooks (with them, MarkTerminalAgentRun): no hook of this run will report,
// so agent_state_at becomes NULL — a stamp of this run would read as the
// run's mark (MarkTerminalAgentRun) and vouch for a state nobody reports. A
// late async hook of the previous run may still land, stamped before the
// run, which the Desktop does not trust. A new run starts with no error, no
// background agent count (agent_background, agent_background_at), no agent
// turns (agent_turns), no chat question (chat_question, chat_question_at), no
// working directory (agent_cwd, agent_cwd_at: no hook will report one), no
// plugin mark (hook_plugin_at: no plugin will report) and
// no turn order either (the Desktop's Start fresh moves the id without
// resetting it, so a row with no state but a turn order, or with only a chat
// question or agent turns, is cleared too).
// Same row guards as SetTerminalAgentState; false when there was nothing to
// clear or a guard held it back.
func (db *DB) ClearTerminalAgentState(id, workbenchID int64, sessionID string) (bool, error) {
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL,
		agent_failed_at = NULL, agent_error = '', agent_turn_end = NULL, agent_tool_run = 0,
		agent_background = NULL, agent_background_at = NULL, agent_background_shells = NULL,
		chat_question = NULL, chat_question_at = NULL,
		agent_turns = NULL, agent_cwd = NULL, agent_cwd_at = NULL, hook_plugin_at = NULL
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND (agent_state IS NOT NULL OR agent_state_at IS NOT NULL OR agent_turn_end IS NOT NULL OR agent_tool_run != 0
		       OR chat_question IS NOT NULL OR agent_turns IS NOT NULL OR agent_cwd IS NOT NULL OR agent_cwd_at IS NOT NULL
		       OR hook_plugin_at IS NOT NULL)`,
		id, workbenchID, sessionID)
	if err != nil {
		return false, fmt.Errorf("clearing terminal session %d agent state: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clearing terminal session %d agent state: %w", id, err)
	}
	return n > 0, nil
}

const approvalTurnExpr = `CASE WHEN json_valid(agent_turns) THEN json_extract(agent_turns, '$.approval_turn') END`

// AgentOrder ties a state write to the turn it belongs to, for the two
// events whose hook start times can disagree with the turn order (board
// #368): a main-thread PostToolUse (async, so its process may start after
// the turn's sync Stop hook) and that Stop. The zero value is every other
// write.
type AgentOrder struct {
	// ApprovalTurnID binds a PermissionRequest to its actual Codex turn. It
	// lives with the run mark and is reset at every approval transition.
	ApprovalTurnID string
	// FailedApproval pins the watcher's failure write to the exact approval
	// snapshot whose turn it found completed in the session's own rollout.
	FailedApproval *CodexWatchRow
	// ToolRun marks a main-thread PostToolUse. Its write sets
	// agent_tool_run and lands only while agent_turn_end still is
	// SeenTurnEnd, the value the hook checked its tool call against: a Stop
	// since then ended the turn that ran the tool.
	ToolRun     bool
	SeenTurnEnd sql.NullInt64
	// Interrupt marks the `waiting` of a main-thread tool the owner
	// interrupted (board #1019; no Stop follows an interrupt). It lands under
	// the same SeenTurnEnd guard as ToolRun but stores agent_tool_run = 0,
	// and with TurnEnd valid the same UPDATE stores TurnEnd as agent_turn_end:
	// the interrupted turn ends there the way a Stop's turn does
	// (SetTerminalTurnEnd), so its later tool hooks write nothing. One
	// statement, so the state and the turn end never disagree. A turn end
	// that moves makes the write a change over a stored `waiting` too (a
	// turn that opened without a UserPromptSubmit and was interrupted
	// before any tool hook landed).
	Interrupt bool
	TurnEnd   sql.NullInt64
	// NotOverApproval holds the write back over a stored `approval`: a
	// main-thread tool start (PreToolUse) comes before the tool's
	// permission dialog and says nothing about it being answered (board
	// #988, ask #525).
	NotOverApproval bool
	// Dialog is the permission_requests row of the terminal dialog (#3700)
	// this `approval` shows, 0 for every other write. The write lands only
	// while that row is pending, whatever the stored time: it comes some
	// seconds after the time it carries (the dialog's own), and the pending
	// row, not the time order, says the dialog is still open.
	Dialog int64
	// OrFromApproval widens onlyFrom to a stored `approval` too, in the
	// same UPDATE: a pulled abort of an agent whose Esc in the permission
	// dialog fires no hook (Caps.PullEndsApproval) ends either state, with
	// no read-then-write window between them.
	OrFromApproval bool
	// Stop marks the sync Stop hook's write. It replaces a `working` a
	// main-thread PostToolUse wrote whatever that write's time: no main-thread
	// tool of a later turn runs before the Stop hook returns, so that
	// `working` is the ending turn's.
	Stop bool
	// Background is the Stop's snapshot of in-flight background subagents
	// (board #411), read only when Stop is set: when it or Shells is
	// positive it is stored in agent_background (0 when invalid) with
	// agent_background_at = the write's time; when neither is, NULL goes in
	// all three columns. Only this write raises agent_background from NULL;
	// every other write keeps, lowers (LowerTerminalBackground) or NULLs it.
	Background sql.NullInt64
	// Shells is the same Stop's snapshot of in-flight background shells
	// (board #1712), stored with Background in agent_background_shells as
	// given (NULL when invalid: an agent that reports no shells, Codex).
	Shells sql.NullInt64
	// KeepShells marks the idle notice's `waiting` (board #1712): Claude
	// Code holds idle_prompt back only for background agents, so it ends
	// the agent count (agent_background = 0) but keeps a stored shell count
	// and its agent_background_at; with no shells stored it NULLs all three
	// as before. A row whose agent count is already 0 next to shells is a
	// repeat for it.
	KeepShells bool
	// Cwd is the main agent's working directory the hook reported (board
	// #566); "" = none. It rides in the write's UPDATE — agent_cwd and
	// agent_cwd_at take it and the write's time — only when the stored
	// agent_cwd_at is NULL, unreadable or earlier and the write is not before
	// the run mark (cwdNewerClause), and never makes a repeat
	// a change: a cwd alone goes through SetTerminalAgentCwd.
	Cwd string
}

// SetTerminalAgentState records what workbench workbenchID's agent row id is
// doing, reported by a Claude Code hook of conversation sessionID at at.
// failure is a StopFailure's error (nil for every other event): the write
// stores agent_failed_at = at and its Error, or clears both. prompt says the
// event is a UserPromptSubmit. A write that changes the state into `working`
// clears finished_at (finish_summary is kept): a new prompt, or a tool run
// out of waiting or approval — a turn the agent started itself. A `working`
// over a stored `working` clears it only for a prompt, never for a tool run:
// that is the finish_session turn itself. It writes only when the row still
// runs that conversation (a nested `claude -p` that inherited the row's env
// has another id), the state changes, a failure lands on a plain state or on
// one with another error, or a prompt's `working` lands on a finished row (a
// repeat keeps the transition time; a plain `waiting` — idle_prompt, the
// Stop hook — over a failed one keeps the error until a real state change),
// at is later than the stored time (a late async hook never overwrites a
// newer state; order.Stop over a tool run's `working` is the one exception,
// and keeps the later stored time), with onlyFrom set the stored state is
// onlyFrom (or `approval` with order.OrFromApproval), with
// order.NotOverApproval the stored state is not `approval`, and order's turn
// guard holds; a `working` that is no prompt never replaces
// `approval` while a terminal dialog of the session is open (terminal_dialogs.go):
// another tool's result says nothing about it. A row whose hooks our plugin runs
// (agentkind.Descriptor.HookPlugin) also refuses a write stamped before its
// last launch: StartHookPluginRun left no stored time to lose to. The
// background agent count
// (board #411) follows the state: a `working` NULLs agent_background and
// agent_background_at (a main turn began, or a subagent's tool result
// outranks background); the Stop's `waiting` stores order.Background and order.Shells
// stamped at (on the order.Stop override of a tool run's `working`,
// agent_background_at is the Stop's own at while agent_state_at keeps the
// later stored time); any other `waiting` (StopFailure, idle_prompt) NULLs
// both; an `approval` keeps both. A `waiting` whose count differs from the stored
// one is a change, not a repeat, and advances agent_state_at; when only
// that let it through over a failed `waiting`, the error is kept as by
// any plain `waiting` and agent_failed_at moves to the new agent_state_at
// (Error outranks background: the Desktop reads a row as failed only while
// the two match). One guarded UPDATE, no transaction; false when a
// guard held it back. order.Cwd rides along (see AgentOrder.Cwd); it never
// changes another column or whether the write lands.
func (db *DB) SetTerminalAgentState(id, workbenchID int64, sessionID, state string, at time.Time, onlyFrom string,
	failure *AgentFailure, prompt bool, order AgentOrder) (bool, error) {
	stamp := at.UTC().Format(agentStateAtLayout)
	var failedAt sql.NullString
	agentError, failed, fromPrompt, toolRun, stop, notOverApproval, orFromApproval := "", 0, 0, 0, 0, 0, 0
	if prompt {
		fromPrompt = 1
	}
	if failure != nil {
		failedAt = sql.NullString{String: stamp, Valid: true}
		agentError, failed = failure.Error, 1
	}
	if order.ToolRun {
		toolRun = 1
	}
	seenTurn, turnEnd := toolRun, 0
	if order.Interrupt {
		seenTurn = 1
		if order.TurnEnd.Valid {
			turnEnd = 1
		}
	}
	if order.Stop {
		stop = 1
	}
	if order.NotOverApproval {
		notOverApproval = 1
	}
	if order.OrFromApproval {
		orFromApproval = 1
	}
	// keepBackground: an `approval` keeps the count; otherwise the write
	// stores background (NULL unless the Stop counted some) stamped at.
	// keepShells: an idle notice keeps a stored shell count (and its
	// stamp) and ends only the agent count (board #1712).
	keepBackground, keepShells := 0, 0
	var background, shells sql.NullInt64
	var backgroundAt sql.NullString
	switch {
	case state == "approval":
		keepBackground = 1
	case state == "waiting" && order.KeepShells:
		keepShells = 1
	case state == "waiting" && order.Stop && (countOf(order.Background) > 0 || countOf(order.Shells) > 0):
		background = sql.NullInt64{Int64: countOf(order.Background), Valid: true}
		if order.Shells.Valid {
			shells = sql.NullInt64{Int64: countOf(order.Shells), Valid: true}
		}
		backgroundAt = sql.NullString{String: stamp, Valid: true}
	}
	var expectedTurn, expectedStateAt, expectedPath string
	if seen := order.FailedApproval; seen != nil {
		expectedTurn, expectedStateAt, expectedPath = seen.ApprovalTurnID, AgentStateStamp(seen.StateAt), seen.TranscriptPath
		if expectedTurn == "" {
			return false, nil
		}
	}
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_state = ?,
		agent_turns = CASE WHEN ? != '' AND json_valid(agent_turns) THEN json_set(agent_turns, '$.approval_turn', ?)
		                   WHEN agent_state = 'approval' AND `+approvalTurnExpr+` IS NOT NULL THEN json_remove(agent_turns, '$.approval_turn')
		                   ELSE agent_turns END,
		agent_state_at = CASE WHEN agent_state_at GLOB '`+agentStateAtGlob+`' AND agent_state_at > ?
		                      THEN agent_state_at ELSE ? END,
		agent_failed_at = CASE WHEN ? = 0 AND ? = 'waiting' AND agent_state = 'waiting' AND agent_failed_at IS NOT NULL
		                       THEN CASE WHEN agent_state_at GLOB '`+agentStateAtGlob+`' AND agent_state_at > ?
		                                 THEN agent_state_at ELSE ? END
		                       ELSE ? END,
		agent_error = CASE WHEN ? = 0 AND ? = 'waiting' AND agent_state = 'waiting' AND agent_failed_at IS NOT NULL
		                   THEN agent_error ELSE ? END,
		agent_tool_run = ?,
		agent_turn_end = CASE WHEN ? = 1 THEN ? ELSE agent_turn_end END,
		agent_background = CASE WHEN ? = 1 THEN agent_background
		                        WHEN ? = 1 AND agent_background_shells > 0 THEN 0 ELSE ? END,
		agent_background_at = CASE WHEN ? = 1 OR (? = 1 AND agent_background_shells > 0)
		                           THEN agent_background_at ELSE ? END,
		agent_background_shells = CASE WHEN ? = 1 OR (? = 1 AND agent_background_shells > 0)
		                               THEN agent_background_shells ELSE ? END,
		finished_at = CASE WHEN ? = 'working' AND (agent_state IS NOT 'working' OR ? = 1)
		                   THEN NULL ELSE finished_at END,
		agent_cwd = CASE WHEN `+cwdNewerClause+` THEN ? ELSE agent_cwd END,
		agent_cwd_at = CASE WHEN `+cwdNewerClause+` THEN ? ELSE agent_cwd_at END
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND (agent_state IS NOT ? OR (? = 1 AND (agent_failed_at IS NULL OR agent_error IS NOT ?))
		       OR (? = 'working' AND ? = 1 AND finished_at IS NOT NULL)
		       OR (? = 'waiting' AND CASE WHEN ? = 1 AND agent_background_shells > 0 THEN agent_background IS NOT 0
		                                  ELSE (agent_background IS NOT ? OR agent_background_shells IS NOT ?) END)
		       OR (? = 1 AND agent_turn_end IS NOT ?)
		       OR (? = 'approval' AND COALESCE(`+approvalTurnExpr+`, '') != ?))
		  AND (agent_state_at IS NULL OR agent_state_at < ? OR agent_state_at NOT GLOB '`+agentStateAtGlob+`'
		       OR (? = 1 AND agent_state = 'working' AND agent_tool_run = 1) OR ? != 0)
		  AND (? = 0 OR `+dialogOpenSQL("id = ?")+`)
		  AND (? != 'working' OR ? = 1 OR agent_state IS NOT 'approval' OR NOT `+dialogOpenSQL("")+`)
		  AND (? = '' OR agent_state = ? OR (? = 1 AND agent_state = 'approval'))
		  AND (? = 0 OR agent_state IS NOT 'approval')
		  AND (? = 0 OR agent_turn_end IS ?)
		  AND (? = '' OR (agent_state = 'approval' AND finished_at IS NULL AND agent_failed_at IS NULL
		                  AND agent_state_at = ? AND agent_transcript_path = ? AND `+approvalTurnExpr+` = ?))
		  AND (kind NOT IN `+agentkind.SQLHookPlugins()+` OR COALESCE(`+runStartExpr+` <= ?, 1))`,
		state, order.ApprovalTurnID, order.ApprovalTurnID, stamp, stamp,
		failed, state, stamp, stamp, failedAt, failed, state, agentError,
		toolRun, turnEnd, order.TurnEnd, keepBackground, keepShells, background, keepBackground, keepShells, backgroundAt,
		keepBackground, keepShells, shells,
		state, fromPrompt,
		order.Cwd, stamp, stamp, order.Cwd, order.Cwd, stamp, stamp, stamp,
		id, workbenchID, sessionID, state, failed, agentError,
		state, fromPrompt, state, keepShells, background, shells, turnEnd, order.TurnEnd, state, order.ApprovalTurnID, stamp, stop,
		order.Dialog, order.Dialog, order.Dialog, state, fromPrompt, onlyFrom, onlyFrom, orFromApproval, notOverApproval, seenTurn, order.SeenTurnEnd, expectedTurn, expectedStateAt, expectedPath, expectedTurn, stamp)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d agent state: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d agent state: %w", id, err)
	}
	return n > 0, nil
}

// countOf is a snapshot count: 0 when invalid (none / unknown) or negative.
func countOf(n sql.NullInt64) int64 {
	if !n.Valid || n.Int64 < 0 {
		return 0
	}
	return n.Int64
}

// RestampCodexPromptTurn moves a working codex row's agent_state_at to at:
// a prompt over a turn that never ended (Codex fires no Stop on a failed
// turn, board #959), which SetTerminalAgentState treats as a repeat. The
// session probe records a failure only when its task_complete is later than
// agent_state_at, so a failed turn's error never lands on the next prompt's
// turn. Writes only on workbench workbenchID's codex row id running
// sessionID, reading working with an older (or unreadable) stamp and not
// finished (a prompt over a finished row is a state change that
// SetTerminalAgentState stamps itself); nothing else changes. False when a
// guard held it back.
func (db *DB) RestampCodexPromptTurn(id, workbenchID int64, sessionID string, at time.Time) (bool, error) {
	stamp := AgentStateStamp(at)
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_state_at = ?
		WHERE id = ? AND project_id = ? AND kind = ? AND agent_session_id = ? AND agent_state = 'working'
		  AND finished_at IS NULL
		  AND (agent_state_at IS NULL OR agent_state_at < ? OR agent_state_at NOT GLOB '`+agentStateAtGlob+`')`,
		stamp, id, workbenchID, string(agentkind.Codex), sessionID, stamp)
	if err != nil {
		return false, fmt.Errorf("restamping terminal session %d prompt: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("restamping terminal session %d prompt: %w", id, err)
	}
	return n > 0, nil
}

// cwdNewerClause holds when a cwd (the first parameter; empty = none) stamped
// with the second and third parameters may replace the stored one:
// agent_cwd_at is NULL, unreadable or earlier, and the stamp is not before
// the run mark (a late async hook of the previous run, when the run's
// SessionStart reported no cwd and left agent_cwd_at NULL).
const cwdNewerClause = `(? != '' AND (agent_cwd_at IS NULL OR agent_cwd_at < ? OR agent_cwd_at NOT GLOB '` +
	agentStateAtGlob + `') AND COALESCE(` + runStartExpr + ` <= ?, 1))`

// SetTerminalAgentCwd records the main agent's working directory cwd,
// reported by a hook of conversation sessionID at at, on workbench
// workbenchID's agent row id (board #566) when no state write carries it:
// it writes only when cwd differs from agent_cwd, at is later than
// agent_cwd_at (an unreadable stamp never blocks) and not before the run
// mark (AgentCwd.WouldRecord), with
// SetTerminalAgentState's row guards, and changes agent_cwd and
// agent_cwd_at only. An empty cwd writes nothing. false when nothing
// changed or a guard held it back.
func (db *DB) SetTerminalAgentCwd(id, workbenchID int64, sessionID, cwd string, at time.Time) (bool, error) {
	if cwd == "" {
		return false, nil
	}
	stamp := AgentStateStamp(at)
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_cwd = ?, agent_cwd_at = ?
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_cwd IS NOT ? AND `+cwdNewerClause,
		cwd, stamp, id, workbenchID, sessionID, cwd, cwd, stamp, stamp)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d working directory: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d working directory: %w", id, err)
	}
	return n > 0, nil
}

// LowerTerminalBackground records a later report about the background
// subagents and shells the Stop counted on workbench workbenchID's agent row
// id (board #411, #1712), from a hook of conversation sessionID at at: a
// subagent's tool result (count and shells nil, a heartbeat) or a
// SubagentStop (count = the subagents its snapshot still lists, shells = the
// shells it lists). It sets agent_background_at = at and, with count,
// agent_background = the lower of the stored count and *count, with shells
// agent_background_shells the same way — it never raises a count and never
// starts one. It writes only over a `waiting` with a positive count of
// either kind whose agent_background_at is earlier than at (an unreadable
// stamp never blocks), with SetTerminalAgentState's row guards; no other
// column changes. false when a guard held it back.
func (db *DB) LowerTerminalBackground(id, workbenchID int64, sessionID string, at time.Time, count, shells *int64) (bool, error) {
	stamp := at.UTC().Format(agentStateAtLayout)
	var lower, lowerShells sql.NullInt64
	if count != nil {
		lower = sql.NullInt64{Int64: *count, Valid: true}
	}
	if shells != nil {
		lowerShells = sql.NullInt64{Int64: *shells, Valid: true}
	}
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_background_at = ?,
		agent_background = CASE WHEN ? IS NULL THEN agent_background ELSE MIN(agent_background, ?) END,
		agent_background_shells = CASE WHEN ? IS NULL OR agent_background_shells IS NULL THEN agent_background_shells
		                               ELSE MIN(agent_background_shells, ?) END
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_state = 'waiting' AND (agent_background > 0 OR agent_background_shells > 0)
		  AND (agent_background_at IS NULL OR agent_background_at < ? OR agent_background_at NOT GLOB '`+agentStateAtGlob+`')`,
		stamp, lower, lower, lowerShells, lowerShells, id, workbenchID, sessionID, stamp)
	if err != nil {
		return false, fmt.Errorf("lowering terminal session %d background agents: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("lowering terminal session %d background agents: %w", id, err)
	}
	return n > 0, nil
}

// RaiseTerminalBackground records a SubagentStart's report about the
// background agents on workbench workbenchID's agent row id (board #1710),
// from a hook of conversation sessionID at at: agent_background_at = at and
// agent_background = the higher of the stored count and count. It writes
// only over a `waiting` whose count is set (0 included: only the Stop starts
// a count, NULL stays NULL) and whose agent_background_at is earlier than at
// (an unreadable stamp never blocks), with SetTerminalAgentState's row
// guards; no other column changes. false when a guard held it back.
func (db *DB) RaiseTerminalBackground(id, workbenchID int64, sessionID string, at time.Time, count int64) (bool, error) {
	stamp := at.UTC().Format(agentStateAtLayout)
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_background_at = ?,
		agent_background = MAX(agent_background, ?)
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_state = 'waiting' AND agent_background IS NOT NULL
		  AND (agent_background_at IS NULL OR agent_background_at < ? OR agent_background_at NOT GLOB '`+agentStateAtGlob+`')`,
		stamp, count, id, workbenchID, sessionID, stamp)
	if err != nil {
		return false, fmt.Errorf("raising terminal session %d background agents: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("raising terminal session %d background agents: %w", id, err)
	}
	return n > 0, nil
}

// EndTerminalBackground ends the background counts of workbench
// workbenchID's agent row id on the staleness probe's verdict (board #411):
// it NULLs agent_background, agent_background_shells and
// agent_background_at only while the row is a counted `waiting` of
// conversation sessionID still stamped seenAt, the agent_background_at the
// probe read — a report or Stop that landed since wins. No other column
// changes, so the row reads its stored state again. false when a guard held
// it back.
func (db *DB) EndTerminalBackground(id, workbenchID int64, sessionID, seenAt string) (bool, error) {
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_background = NULL, agent_background_at = NULL,
		agent_background_shells = NULL
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_state = 'waiting' AND agent_background IS NOT NULL AND agent_background_at = ?`,
		id, workbenchID, sessionID, seenAt)
	if err != nil {
		return false, fmt.Errorf("ending terminal session %d background agents: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("ending terminal session %d background agents: %w", id, err)
	}
	return n > 0, nil
}

// EndTerminalBackgroundAgents ends only the subagent count of workbench
// workbenchID's agent row id on the probe's `shell` verdict (board #1712):
// Claude Code's registry says only background shells run, so the subagents
// are over while the shells the Stop counted still run. It sets
// agent_background = 0 and keeps agent_background_shells and
// agent_background_at, with EndTerminalBackground's guards plus a positive
// count of each kind. false when a guard held it back.
func (db *DB) EndTerminalBackgroundAgents(id, workbenchID int64, sessionID, seenAt string) (bool, error) {
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_background = 0
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_state = 'waiting' AND agent_background > 0 AND agent_background_shells > 0
		  AND agent_background_at = ?`,
		id, workbenchID, sessionID, seenAt)
	if err != nil {
		return false, fmt.Errorf("ending terminal session %d background agents: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("ending terminal session %d background agents: %w", id, err)
	}
	return n > 0, nil
}

// SetTerminalTurnEnd records that the sync Stop hook of conversation
// sessionID let a turn end when its transcript was end bytes long, on
// workbench workbenchID's agent row id (same row guards as
// SetTerminalAgentState). A main-thread PostToolUse whose tool call sits
// before it belongs to an ended turn. Written before the Stop's state write,
// and also when that write is a repeat (a turn without a prompt over a stored
// `waiting`). false when nothing changed or a guard held it back.
func (db *DB) SetTerminalTurnEnd(id, workbenchID int64, sessionID string, end int64) (bool, error) {
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_turn_end = ?
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND agent_turn_end IS NOT ?`,
		end, id, workbenchID, sessionID, end)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d turn end: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d turn end: %w", id, err)
	}
	return n > 0, nil
}

// ErrChatQuestionNotRecorded is SetChatQuestion matching no row — the session is
// gone, runs another conversation, or holds a newer question.
var ErrChatQuestionNotRecorded = errors.New("chat question not recorded")

// chatQuestionStateTolerance bounds how long after the question the Stop's
// own `waiting` may be stamped and still be that turn end's (spec
// 2026-10-10-owner-asks-v2 Part 5.3, F9): the drift-check hook writes it in
// parallel with the ask guard's record. Its Swift twin is
// ChatQuestionEscalationPolicy.stateToleranceMillis (the Desktop's escalation
// decision): change both together.
const chatQuestionStateTolerance = 30 * time.Second

// ChatQuestion is a short question to the owner the Stop ask guard let
// through as terminal text (terminal_sessions.chat_question, JSON). Options
// holds 0 or 2-4 entries, already normalised by the guard.
type ChatQuestion struct {
	Question string `json:"question"`
	// Context is what the agent's message gives the owner to answer the
	// question (classifier v5): why it asks, what each answer changes, what
	// it recommends. The escalation puts it in the raised ask's summary. ""
	// (omitted) when the message gave nothing beyond the question.
	Context string               `json:"context,omitempty"`
	Options []ChatQuestionOption `json:"options"`
	// Level is "full" for a full request the soft ask guard recorded with
	// the message's own text (spec 2026-10-15 §7.1): the escalation raises it
	// as a Full ask whatever its shape. "" (omitted) for a chat question.
	Level string `json:"level,omitempty"`
}

// ChatQuestionOption is one option the agent's message itself named.
type ChatQuestionOption struct {
	Label       string `json:"label"`
	Recommended bool   `json:"recommended"`
}

// SetChatQuestion records q, asked at the Stop of conversation
// claudeSessionID at at, on workbench workbenchID's agent row id. A newer
// Stop's question replaces an older one; an older one never replaces a newer
// one (an unreadable stored stamp never blocks). A Stop older than the row's
// run or turn is stale and records nothing: a run mark (no state) or a
// `working` stamped after at means the owner or a new run moved on since —
// the question would outlive the clear that run or prompt already did. A
// `waiting` or `approval` stamped after at does not refuse it: the Stop's own
// async state hook may land just after the guard's stamp. Nor does a
// main-thread tool run's `working` (agent_tool_run): its async PostToolUse
// may land after the Stop's moment, as SetTerminalAgentState's one
// exception allows. Only the two chat
// question columns change (PROJ-11). ErrChatQuestionNotRecorded when no row
// took it.
func (db *DB) SetChatQuestion(id, workbenchID int64, claudeSessionID string, q ChatQuestion, at time.Time) error {
	if q.Options == nil {
		q.Options = []ChatQuestionOption{}
	}
	body, err := json.Marshal(q)
	if err != nil {
		return fmt.Errorf("encoding chat question: %w", err)
	}
	stamp := AgentStateStamp(at)
	res, err := db.Exec(`UPDATE terminal_sessions SET chat_question = ?, chat_question_at = ?
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?
		  AND (chat_question_at IS NULL OR chat_question_at < ? OR chat_question_at NOT GLOB '`+agentStateAtGlob+`')
		  AND (agent_state IN ('waiting', 'approval') OR (agent_state = 'working' AND agent_tool_run = 1)
		       OR agent_state_at IS NULL OR agent_state_at <= ? OR agent_state_at NOT GLOB '`+agentStateAtGlob+`')`,
		string(body), stamp, id, workbenchID, claudeSessionID, stamp, stamp)
	if err != nil {
		return fmt.Errorf("recording terminal session %d chat question: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("recording terminal session %d chat question: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("terminal session %d: %w", id, ErrChatQuestionNotRecorded)
	}
	return nil
}

// ClearChatQuestionBefore clears workbench workbenchID's agent row id's chat
// question when the row runs conversation claudeSessionID and the question
// was recorded before eventAt (a later Stop that records none, the owner's
// next prompt, a turn the agent started itself); a newer question stays. An unreadable
// stored stamp is cleared: it can never be raised. Only the two chat
// question columns change (PROJ-11); nothing to clear is no error.
func (db *DB) ClearChatQuestionBefore(id, workbenchID int64, claudeSessionID string, eventAt time.Time) error {
	stamp := AgentStateStamp(eventAt)
	if _, err := db.Exec(`UPDATE terminal_sessions SET chat_question = NULL, chat_question_at = NULL
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ? AND chat_question_at IS NOT NULL
		  AND (chat_question_at < ? OR chat_question_at NOT GLOB '`+agentStateAtGlob+`')`,
		id, workbenchID, claudeSessionID, stamp); err != nil {
		return fmt.Errorf("clearing terminal session %d chat question: %w", id, err)
	}
	return nil
}

// TakeChatQuestion is the escalation's compare-and-take inside the caller's
// write transaction (spec Part 5.3, F9): it returns workbench workbenchID's
// agent row id's chat question and clears it only while chat_question_at is
// still at (not cleared, not replaced), agent_state is `waiting` and
// agent_state_at is at most 30 s after the question — the Stop's own
// `waiting`, written by the parallel drift-check hook, may be stamped just
// after the guard's record. There is no lower bound: a `waiting` older than
// the question, with no later `working` or run mark, means the agent has not
// acted since (a repeated state keeps its first stamp, PROJ-11), so the
// question is still the live one. Otherwise nil and nothing written.
// ErrTerminalSessionNotFound for a missing row, ErrNotInWorkbench for a row
// of another workbench or a shell row (nothing written either).
func (db *DB) TakeChatQuestion(tx *sql.Tx, id, workbenchID int64, at string) (*ChatQuestion, error) {
	var body, questionAt, state, stateAt sql.NullString
	var mine bool
	err := tx.QueryRow(`SELECT chat_question, chat_question_at, agent_state, agent_state_at,
		project_id IS ? AND kind IN `+agentkind.SQLKinds()+`
		FROM terminal_sessions WHERE id = ?`, workbenchID, id).Scan(&body, &questionAt, &state, &stateAt, &mine)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTerminalSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading terminal session %d chat question: %w", id, err)
	}
	if !mine {
		return nil, fmt.Errorf("terminal session %d is not an agent session of workbench %d: %w", id, workbenchID, ErrNotInWorkbench)
	}
	if !body.Valid || questionAt.String != at || state.String != "waiting" || !stateAt.Valid {
		return nil, nil
	}
	asked, ok := ParseAgentStateStamp(questionAt.String)
	if !ok {
		return nil, nil
	}
	if stateTime, ok := ParseAgentStateStamp(stateAt.String); !ok || stateTime.After(asked.Add(chatQuestionStateTolerance)) {
		return nil, nil
	}
	var q ChatQuestion
	if err := json.Unmarshal([]byte(body.String), &q); err != nil {
		return nil, fmt.Errorf("decoding terminal session %d chat question: %w", id, err)
	}
	//nolint:gosec // G202: agentkind.SQLKinds() is a constant list; every value is a bound arg.
	res, err := tx.Exec(`UPDATE terminal_sessions SET chat_question = NULL, chat_question_at = NULL
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND chat_question_at = ?`, id, workbenchID, at)
	if err != nil {
		return nil, fmt.Errorf("taking terminal session %d chat question: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("taking terminal session %d chat question: %w", id, err)
	}
	if n != 1 {
		return nil, nil
	}
	return &q, nil
}

// NewTerminalSession is a row CreateTerminalSession inserts, the twin of the
// Desktop's TerminalSessionQueries.NewSession: WorkbenchID and TargetID 0 are
// NULL, as are an empty AgentSessionID, WorktreeBranch, WorktreeBase and an
// AutomationRunID, WorkbenchFolderID or ParentSessionID of 0.
type NewTerminalSession struct {
	WorkbenchID     int64
	Kind            string
	Title           string
	TargetID        int64
	FolderPath      string
	AgentSessionID  string
	WorktreeBranch  string
	WorktreeBase    string
	AutomationRunID int64
	// WorkbenchFolderID is the workbench folder the session starts for
	// (00209); ParentSessionID the session starting it as a sub-session.
	WorkbenchFolderID int64
	ParentSessionID   int64
	// TargetInherited: TargetID is the parent session's, not one the start
	// was given (target_inherited, 00287).
	TargetInherited bool
}

// CreateTerminalSession inserts a new session row with the same columns as
// TerminalSessionQueries.create (every other column keeps its default) and
// returns its id. The kind and the session id must pass the registered kind
// validator (RegisterKindValidator): with none registered the write is
// refused with ErrKindValidatorMissing, never let through unchecked. A row
// of an agent whose session id the app chooses needs it (an empty id is
// stored as NULL); the validator refuses one without it by the agent's
// capability (harness SessionCaps.AppSessionID), never this layer by name
// (LLMTRANSPORT-01).
func (db *DB) CreateTerminalSession(ctx context.Context, n NewTerminalSession) (int64, error) {
	return createTerminalSession(ctx, db, n)
}

// CreateTerminalSessionTx is CreateTerminalSession inside the caller's
// transaction (a start re-checks its folder and parent in the same one).
func CreateTerminalSessionTx(ctx context.Context, tx *sql.Tx, n NewTerminalSession) (int64, error) {
	return createTerminalSession(ctx, tx, n)
}

type contextExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// ErrKindValidatorMissing refuses a terminal session write made before any
// kind validator was registered: a process that never imported the harness
// registry (internal/harness/all) cannot tell an agent kind from a typo.
var ErrKindValidatorMissing = errors.New("terminal session kind validator not registered")

// kindValidator is the registered kind check; nil until RegisterKindValidator.
var kindValidator atomic.Pointer[func(kind, agentSessionID string) error]

// RegisterKindValidator installs the check every terminal session insert
// runs on its kind and its agent session id ("" = none yet) (spec
// 2026-12-13-harness-modules-design §5: the table names no agent, Go does;
// it also replaces 00231's CHECK that a claude row carries its id).
// internal/harness/all registers one backed by the harness registry plus
// "shell"; a test main of this package registers its own. The last
// registration wins; nil unregisters.
func RegisterKindValidator(v func(kind, agentSessionID string) error) {
	if v == nil {
		kindValidator.Store(nil)
		return
	}
	kindValidator.Store(&v)
}

// ValidateKind runs the registered kind validator on kind and
// agentSessionID: the check every terminal session insert makes
// (ErrKindValidatorMissing with none registered). LLMTRANSPORT-01's
// harness completeness guard asks it for every registered agent kind.
func ValidateKind(kind, agentSessionID string) error {
	v := kindValidator.Load()
	if v == nil {
		return ErrKindValidatorMissing
	}
	if err := (*v)(kind, agentSessionID); err != nil {
		return fmt.Errorf("terminal session kind %q: %w", kind, err)
	}
	return nil
}

func createTerminalSession(ctx context.Context, q contextExecer, n NewTerminalSession) (int64, error) {
	if err := ValidateKind(n.Kind, n.AgentSessionID); err != nil {
		return 0, fmt.Errorf("creating terminal session: %w", err)
	}
	inherited := 0
	if n.TargetInherited {
		inherited = targetInherited
	}
	res, err := q.ExecContext(ctx, `INSERT INTO terminal_sessions
		(project_id, kind, title, target_id, folder_path, agent_session_id,
		 worktree_branch, worktree_base, automation_run_id, workbench_folder_id, parent_session_id, target_inherited)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sessionNullID(n.WorkbenchID), n.Kind, n.Title, sessionNullID(n.TargetID), n.FolderPath, sessionNullText(n.AgentSessionID),
		sessionNullText(n.WorktreeBranch), sessionNullText(n.WorktreeBase), sessionNullID(n.AutomationRunID),
		sessionNullID(n.WorkbenchFolderID), sessionNullID(n.ParentSessionID), inherited)
	if err != nil {
		return 0, fmt.Errorf("creating terminal session: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("creating terminal session: %w", err)
	}
	return id, nil
}

// SetTerminalSessionStartNotice records the owner's line about a start's
// place on the row (start_notice, 00184); "" stores NULL (nothing to say).
// ErrTerminalSessionNotFound when the row is gone.
func (db *DB) SetTerminalSessionStartNotice(ctx context.Context, id int64, notice string) error {
	var v any
	if notice != "" {
		v = notice
	}
	res, err := db.ExecContext(ctx, `UPDATE terminal_sessions SET start_notice = ? WHERE id = ?`, v, id)
	if err != nil {
		return fmt.Errorf("recording the start notice of terminal session %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("recording the start notice of terminal session %d: %w", id, err)
	} else if n == 0 {
		return ErrTerminalSessionNotFound
	}
	return nil
}

// PlaceTerminalSession moves a new row, inserted in the workbench folder
// before its first launch, into the worktree its start made — the SQL of
// TerminalSessionQueries.place. created_at becomes now: a placed row owns its
// worktree and branch by record only when both were born no later than the
// row (PROJ-18). ErrTerminalSessionNotFound when the row is gone.
func (db *DB) PlaceTerminalSession(ctx context.Context, id int64, folderPath, worktreeBranch, worktreeBase string) error {
	res, err := db.ExecContext(ctx, `UPDATE terminal_sessions SET folder_path = ?, worktree_branch = ?, worktree_base = ?,
		created_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE id = ?`, folderPath, worktreeBranch, sessionNullText(worktreeBase), id)
	if err != nil {
		return fmt.Errorf("placing terminal session %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("placing terminal session %d: %w", id, err)
	} else if n == 0 {
		return ErrTerminalSessionNotFound
	}
	return nil
}

// launchErrorRunes is agent_error's clip (the StopFailure hook's 60 runes).
const launchErrorRunes = 60

// SetTerminalSessionLaunchError records a start whose launch never ran: the
// row leaves Starting… as a failed `waiting` (agent_failed_at equal to
// agent_state_at, which is how the Desktop and the hub read a turn that ended
// on an error) with reason, clipped to 60 runes, in agent_error. A hook of a
// later run writes over it as over any failure. ErrTerminalSessionNotFound
// when the row is gone.
func (db *DB) SetTerminalSessionLaunchError(ctx context.Context, id int64, reason string, at time.Time) error {
	return db.setLaunchError(ctx, id, reason, at, false, "")
}

// SetSessionStartFailure writes what SetTerminalSessionLaunchError does, only
// on a row that is still as the launch gen left it and whose agent state is
// unset, as the insert leaves it. Both are checked in the statement that
// writes, since its caller's look at the row and at the session host is not in
// a transaction with it. Writers of these columns meanwhile: another client's
// launch of the row (the Desktop's open and Start fresh, a Go reopen), which
// bumps launch_gen before its agent has said anything, the hooks of that
// launch's run, and a launch's own failure (SetSessionLaunchError). The newer
// launch wins: after any of them this write matches no row, and the state,
// the reason and finished_at stay that launch's. wrote is false then, and for
// a row that is gone: neither is written.
func (db *DB) SetSessionStartFailure(ctx context.Context, sessionID, gen int64, reason string, at time.Time) (wrote bool, err error) {
	err = db.setLaunchError(ctx, sessionID, reason, at, false, ` AND agent_state IS NULL AND launch_gen = ?`, gen)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return false, nil
	}
	return err == nil, err
}

// SessionLaunch names one launch of a row: the row's launch_gen and the
// conversation the launch opens ("" = none yet).
type SessionLaunch struct {
	Gen          int64
	Conversation string
}

// SetSessionLaunchError is SetTerminalSessionLaunchError for the launch l of
// the row only: a row launched again since (launch_gen), moved to another
// conversation, or gone keeps what it has, since the failure is not its own
// (nil then). keepFinished is for an automatic launch (the agent bus's wake):
// finished_at stays, so a finished sub-session whose wake failed is still
// finished and keeps the parent-only wake rule (agentbus.Wakeable).
func (db *DB) SetSessionLaunchError(ctx context.Context, id int64, l SessionLaunch, reason string, at time.Time, keepFinished bool) error {
	err := db.setLaunchError(ctx, id, reason, at, keepFinished, ` AND launch_gen = ? AND COALESCE(agent_session_id, '') = ?`, l.Gen, l.Conversation)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return nil
	}
	return err
}

// ClearSessionConversation forgets the conversation l of row id, whose
// transcript is gone, before the launch that starts a new one: its id, its
// transcript path and everything kept per conversation, the run mark included
// (the Desktop's resetAgentSession clears the same). false when the row was
// launched again since (launch_gen), holds another conversation or is gone:
// nothing is written then.
func (db *DB) ClearSessionConversation(ctx context.Context, id int64, l SessionLaunch) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE terminal_sessions SET agent_session_id = NULL, agent_transcript_path = NULL,
		agent_turn_end = NULL, agent_tool_run = 0,
		agent_background = NULL, agent_background_at = NULL, agent_background_shells = NULL,
		chat_question = NULL, chat_question_at = NULL, agent_turns = NULL
		WHERE id = ? AND launch_gen = ? AND agent_session_id = ?`, id, l.Gen, l.Conversation)
	if err != nil {
		return false, fmt.Errorf("clearing the conversation of terminal session %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clearing the conversation of terminal session %d: %w", id, err)
	}
	return n > 0, nil
}

// SessionRunMark reads row id's run mark: the stamp the row's last run wrote
// before its agent started (StartHookPluginRun; for another agent its
// SessionStart hook's), "" when there is none. Every other writer of
// agent_turns keeps the stamp or clears it, so a stamp that differs from the
// one read before a launch is a later run's. No write lock holds this read up.
// ErrTerminalSessionNotFound when the row is gone.
func (db *DB) SessionRunMark(ctx context.Context, id int64) (mark string, err error) {
	err = db.QueryRowContext(ctx, `SELECT COALESCE(`+runStartExpr+`, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrTerminalSessionNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reading the run mark of terminal session %d: %w", id, err)
	}
	return mark, nil
}

// setLaunchError is the launch error write; keepFinished leaves
// finished_at as it is (else it is cleared); only, with args, narrows the row.
func (db *DB) setLaunchError(ctx context.Context, id int64, reason string, at time.Time, keepFinished bool, only string, args ...any) error {
	if r := []rune(reason); len(r) > launchErrorRunes {
		reason = string(r[:launchErrorRunes])
	}
	stamp := AgentStateStamp(at)
	query := `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?,
		agent_failed_at = ?, agent_error = ?, finished_at = NULL
		WHERE id = ?`
	if keepFinished {
		query = `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?,
		agent_failed_at = ?, agent_error = ?
		WHERE id = ?`
	}
	res, err := db.ExecContext(ctx, query+only, append([]any{stamp, stamp, reason, id}, args...)...)
	if err != nil {
		return fmt.Errorf("recording the launch error of terminal session %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("recording the launch error of terminal session %d: %w", id, err)
	} else if n == 0 {
		return ErrTerminalSessionNotFound
	}
	return nil
}

// sessionNullID is 0 as NULL.
func sessionNullID(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// sessionNullText is "" as NULL.
func sessionNullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// RowAgentSessionIDs are the agent session ids of every terminal session row,
// closed, finished and delete-requested ones included: such a row can still
// be reopened (an Undo keeps a delete-requested one), so its per-session launch
// files are kept. So are those of its earlier conversations (the ledger's
// ids): the feed still reads them. For the launch-file cleanup only: any other reader of the
// table leaves deleting rows out (NotDeletingSQL).
func (db *DB) RowAgentSessionIDs() (map[string]bool, error) {
	rows, err := db.Query(`SELECT agent_session_id FROM terminal_sessions WHERE COALESCE(agent_session_id, '') <> ''
		UNION SELECT agent_session_id FROM terminal_session_agent_sessions`)
	if err != nil {
		return nil, fmt.Errorf("reading the agent session ids: %w", err)
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the agent session ids: %w", err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the agent session ids: %w", err)
	}
	return ids, nil
}
