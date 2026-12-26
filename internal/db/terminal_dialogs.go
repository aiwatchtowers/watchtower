package db

import (
	"database/sql"
	"fmt"
	"time"
)

// A terminal dialog (#3700) is one Claude Code draws itself for a call and
// answers only by a key in the terminal: no PermissionRequest hook waits on
// it. Its permission_requests row carries the call's tool_use_id in
// terminal_call_id.
//
// Writers of these rows, every one a compare-and-set on status 'pending', so
// the first writer wins and none reopens a row:
//   - the PreToolUse state hook opens it (OpenTerminalDialog);
//   - the same call's PostToolUse or PostToolUseFailure state hook ends it
//     (EndTerminalDialog). The hooks are async and may run in either order: a
//     result that comes first leaves a closed row the late open finds;
//   - the turn's end closes it (CloseTerminalDialogs): Stop, StopFailure, a
//     prompt, the idle notice, an interrupted main-thread tool, SessionStart;
//   - the hub's expiry (hub/slices/sources expirePermissionRequests) closes
//     one whose session is not live, or that is older than a day.
//
// The permission-wait hook's newer request closes ordinary rows only, and no
// client answers one (askanswer.ClosePermission and the Desktop's
// SessionControl refuse it).

// dialogOpenSQL, closed by a ")" and perhaps more conditions, says whether the
// session row being updated has an open dialog.
const dialogOpenSQL = `id IN (SELECT terminal_session_id FROM permission_requests
	WHERE status = 'pending' AND terminal_call_id <> ''`

// TerminalDialog is one call whose dialog only the terminal answers. Summary
// is what the card shows (PermissionRequest.Summary).
type TerminalDialog struct {
	SessionRowID, WorkbenchID int64
	SessionID                 string // the conversation; a row on another one takes no dialog
	CallID, ToolName, Summary string
	SummaryClipped            bool
	At                        time.Time
}

// insertTerminalDialog inserts d's row with status when the session row is on
// d's conversation and the call has no row yet; decidedAt "" stores NULL.
func insertTerminalDialog(ex txExecer, d TerminalDialog, status, decidedAt, extraWhere string, extra ...any) (sql.Result, error) {
	args := append([]any{d.ToolName, d.Summary, d.SummaryClipped, status, AgentStateStamp(d.At),
		sql.NullString{String: decidedAt, Valid: decidedAt != ""}, d.CallID, d.SessionRowID, d.WorkbenchID, d.SessionID}, extra...)
	return ex.Exec(`INSERT INTO permission_requests
		(terminal_session_id, workbench_id, tool_name, summary, summary_clipped, status, created_at, decided_at, terminal_call_id)
		SELECT id, project_id, ?, ?, ?, ?, ?, ?, ? FROM terminal_sessions
		WHERE id = ? AND project_id = ? AND kind = 'claude' AND claude_session_id = ?`+extraWhere+`
		ON CONFLICT DO NOTHING`, args...)
}

// OpenTerminalDialog records d pending and returns its id; 0 when it is not
// opened: the row is gone or on another conversation, the call has a row
// (its result came first), or the turn that made the call is over (a later
// `waiting` or run mark is stored). It writes no state.
func (db *DB) OpenTerminalDialog(d TerminalDialog) (int64, error) {
	res, err := insertTerminalDialog(db, d, PermissionPending, "",
		` AND NOT (COALESCE(agent_state_at, '') > ? AND (agent_state IS NULL OR agent_state = 'waiting'))`, AgentStateStamp(d.At))
	if err != nil {
		return 0, fmt.Errorf("opening terminal dialog of session %d: %w", d.SessionRowID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	return res.LastInsertId()
}

// EndTerminalDialog closes the row of d's call at d.At, or leaves a closed
// one when there is none: the call's result ran before its start's hook.
func (db *DB) EndTerminalDialog(d TerminalDialog) error {
	stamp := AgentStateStamp(d.At)
	return db.WithTx(func(tx *sql.Tx) error {
		if _, err := insertTerminalDialog(tx, d, PermissionAnsweredOnMac, stamp, ""); err != nil {
			return fmt.Errorf("ending terminal dialog of session %d: %w", d.SessionRowID, err)
		}
		if _, err := tx.Exec(`UPDATE permission_requests SET status = ?, decided_at = ?
			WHERE terminal_session_id = ? AND terminal_call_id = ? AND status = ?`,
			PermissionAnsweredOnMac, stamp, d.SessionRowID, d.CallID, PermissionPending); err != nil {
			return fmt.Errorf("ending terminal dialog of session %d: %w", d.SessionRowID, err)
		}
		return nil
	})
}

// HasTerminalDialog reports whether a terminal dialog of the session is open.
func (db *DB) HasTerminalDialog(sessionRowID int64) (bool, error) {
	var open bool
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM permission_requests
		WHERE terminal_session_id = ? AND status = 'pending' AND terminal_call_id <> '')`, sessionRowID).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("reading terminal dialogs of session %d: %w", sessionRowID, err)
	}
	return open, nil
}

// CloseTerminalDialogs closes the session's open dialogs created at or before
// at: their turn is over. A dialog opened later stays.
func (db *DB) CloseTerminalDialogs(sessionRowID int64, at time.Time) error {
	stamp := AgentStateStamp(at)
	if _, err := db.Exec(`UPDATE permission_requests SET status = ?, decided_at = ?
		WHERE terminal_session_id = ? AND status = ? AND terminal_call_id <> '' AND created_at <= ?`,
		PermissionAnsweredOnMac, stamp, sessionRowID, PermissionPending, stamp); err != nil {
		return fmt.Errorf("closing terminal dialogs of session %d: %w", sessionRowID, err)
	}
	return nil
}

// ClosePromptsBehindDialog is for a tool result, its time in at, that an open
// dialog holds back from writing `working`: it still ends the session's ordinary prompts
// from before at, as that `working` would (the permission-wait hook reads the
// state for it). When it ended one, the approval's stamp moves to at, so the
// Workchat reads again and shows the dialog. Nothing without an open dialog.
func (db *DB) ClosePromptsBehindDialog(sessionRowID int64, at time.Time) error {
	stamp := AgentStateStamp(at)
	return db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE permission_requests SET status = ?, decided_at = ?
			WHERE terminal_session_id = ? AND status = ? AND terminal_call_id = '' AND created_at < ?
			  AND EXISTS (SELECT 1 FROM permission_requests d WHERE d.terminal_session_id = permission_requests.terminal_session_id
			              AND d.status = 'pending' AND d.terminal_call_id <> '')`,
			PermissionAnsweredOnMac, stamp, sessionRowID, PermissionPending, stamp)
		if err != nil {
			return fmt.Errorf("closing prompts of session %d: %w", sessionRowID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return bumpApprovalOverDialog(tx, sessionRowID, stamp)
	})
}

// bumpApprovalOverDialog moves a stored `approval`'s time to stamp while a
// dialog is open: which prompt the card shows changed, the state did not.
func bumpApprovalOverDialog(ex txExecer, sessionRowID int64, stamp string) error {
	if _, err := ex.Exec(`UPDATE terminal_sessions SET agent_state_at = ?
		WHERE id = ? AND agent_state = 'approval' AND agent_state_at < ? AND `+dialogOpenSQL+`)`,
		stamp, sessionRowID, stamp); err != nil {
		return fmt.Errorf("moving the approval time of session %d: %w", sessionRowID, err)
	}
	return nil
}
