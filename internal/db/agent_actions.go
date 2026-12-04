package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AgentAction is one row of agent_actions: a write-tool call the assistant
// made, recorded as a proposal and later decided/executed by the owner's
// Desktop through `watchtower actions …`. Rows are never deleted (audit).
type AgentAction struct {
	ID             int64
	Tool           string
	External       bool
	ArgsJSON       string
	Reason         string
	Surface        string
	ConversationID int64
	ContextType    string
	ContextID      string
	TurnID         string
	Status         string // pending | approved | rejected | executing | applied | failed
	TrustAtCreate  string // ask | execute
	ResultJSON     string
	Error          string
	CreatedAt      string
	DecidedAt      string
	AppliedAt      string
	// SessionToken is the chat-session process a session-applied row belongs
	// to (claude_ai_connector_call); "" for every other row.
	SessionToken string
	// DismissedAt is when the owner dismissed a session call whose outcome
	// is unknown (DismissAgentAction); "" otherwise.
	DismissedAt string
}

// AgentActionFilter narrows ListAgentActions; zero values mean "any".
type AgentActionFilter struct {
	Status         string
	ConversationID int64
	Limit          int
}

const agentActionColumns = `id, tool, external, args_json, reason, surface, conversation_id,
	context_type, context_id, turn_id, status, trust_at_create, result_json, error,
	created_at, decided_at, applied_at, session_token, dismissed_at`

// AgentActionColumns are the agent_actions columns ScanAgentAction reads,
// in its order, for a reader that runs its own query (internal/inboxfeed).
const AgentActionColumns = agentActionColumns

// ScanAgentAction scans one row of AgentActionColumns.
func ScanAgentAction(row interface{ Scan(dest ...any) error }) (*AgentAction, error) {
	return scanAgentAction(row)
}

func scanAgentAction(row interface{ Scan(dest ...any) error }) (*AgentAction, error) {
	var a AgentAction
	err := row.Scan(&a.ID, &a.Tool, &a.External, &a.ArgsJSON, &a.Reason, &a.Surface, &a.ConversationID,
		&a.ContextType, &a.ContextID, &a.TurnID, &a.Status, &a.TrustAtCreate, &a.ResultJSON, &a.Error,
		&a.CreatedAt, &a.DecidedAt, &a.AppliedAt, &a.SessionToken, &a.DismissedAt)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// InsertAgentAction records a proposal. Status defaults to pending and
// trust_at_create to ask unless the caller sets them (the execute path
// inserts as approved).
func (db *DB) InsertAgentAction(a AgentAction) (int64, error) {
	if a.Status == "" {
		a.Status = "pending"
	}
	if a.TrustAtCreate == "" {
		a.TrustAtCreate = "ask"
	}
	res, err := db.Exec(`INSERT INTO agent_actions
		(tool, external, args_json, reason, surface, conversation_id, context_type, context_id,
		 turn_id, status, trust_at_create, session_token)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Tool, a.External, a.ArgsJSON, a.Reason, a.Surface, a.ConversationID, a.ContextType, a.ContextID,
		a.TurnID, a.Status, a.TrustAtCreate, a.SessionToken)
	if err != nil {
		return 0, fmt.Errorf("inserting agent action: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("inserting agent action: %w", err)
	}
	if approvalStatus(a.Status) {
		db.approvalChanged(ActionRef(id))
	}
	return id, nil
}

// MaxAgentActionID returns the highest agent_actions id, 0 for an empty table.
func (db *DB) MaxAgentActionID() (int64, error) {
	var id int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM agent_actions`).Scan(&id); err != nil {
		return 0, fmt.Errorf("reading max agent action id: %w", err)
	}
	return id, nil
}

// AgentActionIDsAfter returns, ascending, the ids above afterID of the rows
// bound to (contextType, contextID) — the proposals an automation's agent()
// call made, read against a MaxAgentActionID floor taken before it.
func (db *DB) AgentActionIDsAfter(contextType, contextID string, afterID int64) ([]int64, error) {
	rows, err := db.Query(`SELECT id FROM agent_actions WHERE context_type = ? AND context_id = ? AND id > ? ORDER BY id`,
		contextType, contextID, afterID)
	if err != nil {
		return nil, fmt.Errorf("listing agent actions of %s %s: %w", contextType, contextID, err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning agent action id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// GetAgentAction returns the row or nil when it does not exist.
func (db *DB) GetAgentAction(id int64) (*AgentAction, error) {
	a, err := scanAgentAction(db.QueryRow(`SELECT `+agentActionColumns+` FROM agent_actions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting agent action %d: %w", id, err)
	}
	return a, nil
}

// ListAgentActions returns rows oldest-first, optionally filtered.
func (db *DB) ListAgentActions(f AgentActionFilter) ([]AgentAction, error) {
	var where []string
	var args []any
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.ConversationID != 0 {
		where = append(where, "conversation_id = ?")
		args = append(args, f.ConversationID)
	}
	q := `SELECT ` + agentActionColumns + ` FROM agent_actions`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at ASC, id ASC"
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing agent actions: %w", err)
	}
	defer rows.Close()
	var out []AgentAction
	for rows.Next() {
		a, err := scanAgentAction(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning agent action: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// TransitionAgentAction moves a row to `to` only when its current status is
// one of `from`; it returns false when the row was in another state (or does
// not exist), which is how callers detect a lost race or a bad transition.
// decided_at is stamped for approved/rejected, applied_at for applied/failed;
// `executing` (Apply's claim) stamps neither — it is a transient state whose
// only job is to be exclusive. A dismissed failed row is settled and never
// moves again (a NoRetry failure, a settled session call, a row
// SettleAgentActionsTx closed): it matches no transition.
func (db *DB) TransitionAgentAction(id int64, from []string, to, resultJSON, errMsg string) (bool, error) {
	if len(from) == 0 {
		return false, fmt.Errorf("transition to %s: no source statuses", to)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	decided, applied := "", ""
	switch to {
	case "approved", "rejected":
		decided = now
	case "applied", "failed":
		applied = now
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{to, resultJSON, errMsg, decided, decided, applied, applied, id}
	for _, s := range from {
		args = append(args, s)
	}
	res, err := db.Exec(`UPDATE agent_actions SET status = ?, result_json = ?, error = ?,
		decided_at = CASE WHEN ? != '' THEN ? ELSE decided_at END,
		applied_at = CASE WHEN ? != '' THEN ? ELSE applied_at END
		WHERE id = ? AND status IN (`+placeholders+`) AND NOT (status = 'failed' AND dismissed_at != '')`, args...)
	if err != nil {
		// A retry's claim of an Inbox button's older row while a newer
		// proposal of the button is open: typed, the UPDATE changed nothing.
		if open := db.openProposalAfterViolation(id, err); open != 0 {
			return false, &ErrButtonNewerProposalOpen{ID: open}
		}
		return false, fmt.Errorf("transitioning agent action %d to %s: %w", id, to, err)
	}
	// Only a transition that can touch an open approval notifies: one whose
	// source or target is pending/failed. approved→executing (Apply's
	// claim) and executing→applied never do.
	notify := approvalStatus(to)
	for _, f := range from {
		notify = notify || approvalStatus(f)
	}
	return db.actionChangedIf(id, res, notify)
}

// SettleAgentActionsTx closes, inside tx, each row of ids still in one of
// from as a terminal failure with reason: status failed with applied_at
// stamped (TransitionAgentAction's stamp for failed, so the conversation's
// next ACTIONS block reports it) and dismissed_at stamped, so it never waits
// on the owner (AwaitingOwnerClause), is offered no Retry and never moves
// again. It returns the ids it closed and notify, which calls the approval
// hook for each: the caller calls it once tx has committed (the hook runs
// outside any transaction), and not at all when tx rolls back.
func (db *DB) SettleAgentActionsTx(tx *sql.Tx, ids []int64, from []string, reason string) (closed []int64, notify func(), err error) {
	if len(from) == 0 {
		return nil, nil, errors.New("settling agent actions: no source statuses")
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	for _, id := range ids {
		args := []any{reason, now, now, id}
		for _, s := range from {
			args = append(args, s)
		}
		//nolint:gosec // G202: only "?" placeholders are joined in; every value is a bound arg.
		res, err := tx.Exec(`UPDATE agent_actions SET status = 'failed', result_json = '', error = ?,
			applied_at = ?, dismissed_at = ? WHERE id = ? AND status IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, nil, fmt.Errorf("settling agent action %d: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, nil, fmt.Errorf("settling agent action %d: %w", id, err)
		}
		if n > 0 {
			closed = append(closed, id)
		}
	}
	return closed, func() {
		for _, id := range closed {
			db.approvalChanged(ActionRef(id))
		}
	}, nil
}

// approvalStatus reports whether an agent_actions status can be an open
// approval (pending, or failed while it waits on the owner).
func approvalStatus(s string) bool { return s == "pending" || s == "failed" }

// DismissAgentAction stamps dismissed_at on row id while it is still `failed`
// with exactly errMsg and not yet dismissed — the owner's acknowledgement of
// a failed row that waits on them (the Desktop's Inbox badge reads the
// column). Status and every other column stay as they are. False means the
// row is not such a row (or is gone).
func (db *DB) DismissAgentAction(id int64, errMsg string) (bool, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	res, err := db.Exec(`UPDATE agent_actions SET dismissed_at = ?
		WHERE id = ? AND status = 'failed' AND error = ? AND dismissed_at = ''`, now, id, errMsg)
	if err != nil {
		return false, fmt.Errorf("dismissing agent action %d: %w", id, err)
	}
	return db.actionChanged(id, res)
}

// ApproveAgentActionWithArgs approves a pending row and replaces its args in
// one conditional UPDATE: it lands only while the row is still pending AND
// still holds oldArgs, so an owner edit can never overwrite a decision or
// another edit that landed first. False means the row moved on (or is gone).
func (db *DB) ApproveAgentActionWithArgs(id int64, oldArgs, newArgs string) (bool, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	res, err := db.Exec(`UPDATE agent_actions SET status = 'approved', args_json = ?, decided_at = ?
		WHERE id = ? AND status = 'pending' AND args_json = ?`, newArgs, now, id, oldArgs)
	if err != nil {
		return false, fmt.Errorf("approving agent action %d with edits: %w", id, err)
	}
	return db.actionChanged(id, res)
}

// SettleSaveAutomationFromDraft marks a pending save_automation row applied
// because the owner saved its recipe from the editor's draft (the proposal's
// Open Draft, ask #1985) instead of approving it: decided_at and applied_at
// are stamped, result_json says what was saved. One conditional UPDATE: it
// lands only while the row is still a pending save_automation AND automation
// automationID is still indexed, not removed, at path with exactly
// contentHash — so a decision that landed first (an Approve, a Reject, on
// any surface) wins, and a later save or rescan of the file is never
// credited, even one landing between the caller's checks and this write.
// False means one of these no longer holds (or the row is gone).
func (db *DB) SettleSaveAutomationFromDraft(id, automationID int64, path, contentHash, resultJSON string) (bool, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	res, err := db.Exec(`UPDATE agent_actions SET status = 'applied', result_json = ?, error = '',
		decided_at = ?, applied_at = ?
		WHERE id = ? AND tool = 'save_automation' AND status = 'pending'
		  AND EXISTS (SELECT 1 FROM automations WHERE id = ? AND path = ? AND content_hash = ?
		              AND removed_at IS NULL)`,
		resultJSON, now, now, id, automationID, path, contentHash)
	if err != nil {
		return false, fmt.Errorf("settling agent action %d from the draft: %w", id, err)
	}
	return db.actionChanged(id, res)
}

// actionChanged reads an autocommit agent_actions UPDATE's result: true when
// it changed a row, and then the approval hook is called with the row's ref.
func (db *DB) actionChanged(id int64, res sql.Result) (bool, error) {
	return db.actionChangedIf(id, res, true)
}

// actionChangedIf is actionChanged calling the hook only when notify.
func (db *DB) actionChangedIf(id int64, res sql.Result, notify bool) (bool, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("agent action %d: %w", id, err)
	}
	if n == 0 {
		return false, nil
	}
	if notify {
		db.approvalChanged(ActionRef(id))
	}
	return true, nil
}

// GetToolTrust returns the trust for tool on one chat surface; "ask" when
// no row exists. Trust is per (tool, surface) since migration 00112: an
// `execute` granted for the reaction path never covers the main chat.
func (db *DB) GetToolTrust(tool, surface string) (string, error) {
	var trust string
	err := db.QueryRow(`SELECT trust FROM tool_trust WHERE tool = ? AND surface = ?`, tool, surface).Scan(&trust)
	if errors.Is(err, sql.ErrNoRows) {
		return "ask", nil
	}
	if err != nil {
		return "", fmt.Errorf("getting trust for %s on %s: %w", tool, surface, err)
	}
	return trust, nil
}

// SetToolTrust upserts the trust level for tool on one surface. The
// registry, not this function, enforces the external-never-execute rule
// (AGENT-03) and that the surface is one the tool names.
func (db *DB) SetToolTrust(tool, surface, trust string) error {
	_, err := db.Exec(`INSERT INTO tool_trust (tool, surface, trust, updated_at)
		VALUES (?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ','now'))
		ON CONFLICT(tool, surface) DO UPDATE SET trust = excluded.trust, updated_at = excluded.updated_at`,
		tool, surface, trust)
	if err != nil {
		return fmt.Errorf("setting trust for %s on %s: %w", tool, surface, err)
	}
	return nil
}
