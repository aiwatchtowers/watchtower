package db

import (
	"database/sql"
	"errors"
	"fmt"
)

// SetWorkbenchAgentAnalytics turns analytics on or off for a workbench.
func (db *DB) SetWorkbenchAgentAnalytics(id int64, on bool) error {
	res, err := db.Exec(`UPDATE projects SET agent_analytics = ? WHERE id = ?`, on, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)
	}
	return nil
}

func (db *DB) WorkbenchAgentAnalytics(id int64) (bool, error) {
	var on bool
	err := db.QueryRow(`SELECT agent_analytics FROM projects WHERE id = ?`, id).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)
	}
	return on, err
}

func (db *DB) AgentAnalyticsWorkbenchIDs() ([]int64, error) {
	rows, err := db.Query(`SELECT id FROM projects WHERE agent_analytics = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ClaudeTerminalSessionIDs maps each of uuids that a Claude terminal session
// recorded as its agent_session_id to that session's id; a uuid without one
// is absent. A plain read, no transaction: agent analytics resolve
// agent_log_sessions.terminal_session_id with it outside agentlog.db's write.
func (db *DB) ClaudeTerminalSessionIDs(uuids []string) (map[string]int64, error) {
	return db.terminalSessionIDs(`SELECT id FROM terminal_sessions WHERE agent_session_id = ? AND kind = 'claude' ORDER BY id LIMIT 1`, uuids)
}

// CodexTerminalSessionIDs is ClaudeTerminalSessionIDs for codex rows (ask
// #507, decision D), through the agent session ledger
// (terminal_session_agent_sessions): a codex tab keeps the conversations it
// had before a /clear or a resume switched its current id.
func (db *DB) CodexTerminalSessionIDs(uuids []string) (map[string]int64, error) {
	return db.terminalSessionIDs(`SELECT ts.id FROM terminal_session_agent_sessions a
		JOIN terminal_sessions ts ON ts.id = a.terminal_session_id
		WHERE a.agent_session_id = ? AND ts.kind = 'codex' ORDER BY ts.id LIMIT 1`, uuids)
}

// terminalSessionIDs maps each uuid to the terminal session id query
// returns for it (its placeholders: the uuid, then args).
func (db *DB) terminalSessionIDs(query string, uuids []string, args ...any) (map[string]int64, error) {
	out := map[string]int64{}
	for _, u := range uuids {
		var id int64
		err := db.QueryRow(query, append([]any{u}, args...)...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("resolving terminal session of %s: %w", u, err)
		}
		out[u] = id
	}
	return out, nil
}

// CodexAnalyticsRow is one codex session of a workbench: the oldest terminal
// session row that runs it, its codex session id and the rollout path a
// SessionStart stored ("" = none).
// It is AgentAnalyticsRow.
type CodexAnalyticsRow = AgentAnalyticsRow

// WorkbenchCodexSessions lists the workbench's codex sessions: every
// conversation id its codex tabs have had (the agent session ledger, so one
// a /clear or a resume replaced still counts), one per id, oldest row first:
// the only codex sessions agent analytics reads rollouts for (AGENTLOG-04).
// TranscriptPath is the stored path of a row whose current id it is (it
// belongs to that conversation only). A plain read, no transaction.
func (db *DB) WorkbenchCodexSessions(workbenchID int64) ([]CodexAnalyticsRow, error) {
	rows, err := db.Query(`SELECT MIN(ts.id), a.agent_session_id,
			COALESCE(MIN(CASE WHEN ts.agent_session_id = a.agent_session_id THEN ts.agent_transcript_path END), '')
		FROM terminal_session_agent_sessions a JOIN terminal_sessions ts ON ts.id = a.terminal_session_id
		WHERE ts.project_id = ? AND ts.kind = 'codex' AND a.agent_session_id <> ''
		GROUP BY a.agent_session_id ORDER BY MIN(ts.id), a.agent_session_id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing codex sessions of workbench %d: %w", workbenchID, err)
	}
	return scanAgentAnalyticsRows(rows)
}

// AgentTerminalSessionIDs is CodexTerminalSessionIDs for the terminal
// sessions of kind: agent analytics resolve the sessions of an agent whose
// module imports its own logs with it.
func (db *DB) AgentTerminalSessionIDs(kind string, uuids []string) (map[string]int64, error) {
	return db.terminalSessionIDs(`SELECT ts.id FROM terminal_session_agent_sessions a
		JOIN terminal_sessions ts ON ts.id = a.terminal_session_id
		WHERE a.agent_session_id = ? AND ts.kind = ? ORDER BY ts.id LIMIT 1`, uuids, kind)
}

// AgentAnalyticsRow is one agent session of a workbench: the oldest terminal
// session row that runs it, its agent session id and the log path the row
// stored ("" = none).
type AgentAnalyticsRow struct {
	ID             int64
	SessionID      string
	TranscriptPath string
}

// WorkbenchAgentSessions is WorkbenchCodexSessions for the terminal sessions
// of kind: the only sessions of that agent whose logs agent analytics read
// (AGENTLOG-04), one per agent session id, oldest row first. A plain read,
// no transaction.
func (db *DB) WorkbenchAgentSessions(workbenchID int64, kind string) ([]AgentAnalyticsRow, error) {
	rows, err := db.Query(`SELECT MIN(ts.id), a.agent_session_id,
			COALESCE(MIN(CASE WHEN ts.agent_session_id = a.agent_session_id THEN ts.agent_transcript_path END), '')
		FROM terminal_session_agent_sessions a JOIN terminal_sessions ts ON ts.id = a.terminal_session_id
		WHERE ts.project_id = ? AND ts.kind = ? AND a.agent_session_id <> ''
		GROUP BY a.agent_session_id ORDER BY MIN(ts.id), a.agent_session_id`, workbenchID, kind)
	if err != nil {
		return nil, fmt.Errorf("listing %s sessions of workbench %d: %w", kind, workbenchID, err)
	}
	return scanAgentAnalyticsRows(rows)
}

// scanAgentAnalyticsRows reads the (id, session id, path) rows of a
// workbench's agent sessions query and closes them.
func scanAgentAnalyticsRows(rows *sql.Rows) ([]AgentAnalyticsRow, error) {
	defer rows.Close()
	var out []AgentAnalyticsRow
	for rows.Next() {
		var r AgentAnalyticsRow
		if err := rows.Scan(&r.ID, &r.SessionID, &r.TranscriptPath); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
