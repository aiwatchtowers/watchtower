package db

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// ApprovalMaxWait is how long a proposal waits on the owner before the
// daemon closes it (CloseStaleAgentActions): a pending row from its
// proposal, a failed one from its failure (board #1237; the owner's
// answer in ask #1128: 7 days).
const ApprovalMaxWait = 7 * 24 * time.Hour

// The error a row CloseStaleAgentActions closed carries: a pending row's
// whole error, appended to a failed row's own in parentheses.
const (
	ExpiredNoAnswer    = "closed automatically: no answer in 7 days"
	SlackWorkspaceGone = "closed automatically: nothing was sent, the Slack workspace is disabled or removed; ask for the message again"
)

// SlackSendTool is the Slack send tool's name (tools.SendSlackMessage).
const SlackSendTool = "send_slack_message"

// staleCloseLimit caps the rows one CloseStaleAgentActions statement closes,
// so a large backlog clears over a few cycles in short writes.
const staleCloseLimit = 500

// RejectAgentAction is the owner's Reject: row id moves to rejected while
// its status is one of from (pending, and failed for a row that waits on a
// Retry). A failed row keeps its error, the record of why it failed; a
// pending one carries none. A dismissed failed row is settled and never
// moves. False means the row was in another state (or is gone).
func (db *DB) RejectAgentAction(id int64, from []string) (bool, error) {
	if len(from) == 0 {
		return false, fmt.Errorf("rejecting agent action %d: no source statuses", id)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{now, id}
	for _, s := range from {
		args = append(args, s)
	}
	res, err := db.execW(`UPDATE agent_actions SET status = 'rejected', result_json = '',
		error = CASE WHEN status = 'failed' THEN error ELSE '' END, decided_at = ?
		WHERE id = ? AND status IN (`+placeholders+`) AND NOT (status = 'failed' AND dismissed_at != '')`, args...)
	if err != nil {
		return false, fmt.Errorf("rejecting agent action %d: %w", id, err)
	}
	return db.actionChanged(id, res)
}

// SettleAgentAction is SettleAgentActionsTx for one row in its own short
// transaction: id, still in one of from, lands failed with reason and
// dismissed_at stamped — a terminal failure that waits on nobody. The
// approval hook is called once it committed. False means the row was in
// another state (or is gone).
func (db *DB) SettleAgentAction(id int64, from []string, reason string) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("settling agent action %d: %w", id, err)
	}
	closed, notify, err := db.SettleAgentActionsTx(tx, []int64{id}, from, reason)
	if err != nil {
		_ = tx.Rollback()
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("settling agent action %d: %w", id, err)
	}
	notify()
	return len(closed) == 1, nil
}

// SessionAppliedTools are the tools whose rows only their chat session
// runs (tools.Tool.AppliedBySession): the session's own expiry settles them
// (ExpireSessionCalls), and a call whose outcome is unknown waits for the
// owner's Dismiss (AGENT-07, ask #342), so CloseStaleAgentActions never
// touches them. Pinned to the registry by internal/tools/testdata/
// session_applied_tools.json.
var SessionAppliedTools = []string{"builtin_tool_call", "claude_ai_connector_call"}

// notSessionApplied keeps SessionAppliedTools' rows out of the sweep.
var notSessionApplied = `tool NOT IN ('` + strings.Join(SessionAppliedTools, "','") + `')`

// staleAutomationWait keeps out a row an unfinished automation run waits on:
// the run resolves it (its own pause_timeout_hours), not the sweep.
const staleAutomationWait = `NOT (context_type = 'automation_run' AND EXISTS (
	SELECT 1 FROM automation_runs r WHERE r.id = CAST(agent_actions.context_id AS INTEGER)
	AND r.status IN ('queued','running','waiting')))`

// SlackWorkspaceGoneFailure matches the error of a failed Slack send that
// stopped at its gone workspace before anything was posted (tools'
// prepareSlackSend behind SlackNotSentPrefix). Only such a failed row is
// closed for its workspace: any other failure may have posted, and its
// Retry looks for the landed message first, so it waits (and expires).
const SlackWorkspaceGoneFailure = `(error LIKE 'nothing was sent: slack workspace % is disabled or removed;%'
	OR error LIKE 'nothing was sent: slack workspace #% is gone;%')`

// slackWorkspaceGoneClause is a Slack send pinned to a workspace no send can
// use again — disabled, removed, purged, or no longer there — still pending,
// or failed at that workspace (SlackWorkspaceGoneFailure).
const slackWorkspaceGoneClause = `tool = '` + SlackSendTool + `'
	AND (status = 'pending' OR ` + SlackWorkspaceGoneFailure + `)
	AND json_valid(args_json) AND json_extract(args_json, '$.target.account_id') IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM slack_accounts s WHERE s.id = json_extract(agent_actions.args_json, '$.target.account_id')
		AND s.enabled = 1 AND s.status NOT IN ('removed','purged'))`

// CloseStaleAgentActions is the daemon's sweep of what no longer waits on
// the owner (board #1237): every row of AwaitingOwnerClause that is a Slack
// send pinned to a gone workspace (slackWorkspaceGoneClause), and every one
// that waited ApprovalMaxWait or longer — a pending row since its proposal,
// a failed one since its failure. A row an unfinished automation run waits
// on is left to the run, and a session-applied call (SessionAppliedTools) to
// its session and the owner's Dismiss. Each lands as a settled failure: status failed,
// dismissed_at stamped (Apply refuses it, TransitionAgentAction never moves
// it, both apps offer it nothing); a pending row gets applied_at and the
// reason as its error, a failed row keeps its error with the reason
// appended (a gone workspace's failure already says so and is kept as is).
// Two short statements, each closing at most staleCloseLimit rows; the
// approval hook is called for each closed row once its statement is done
// (Fire merges a burst into one queued needs-approval run). When the second
// statement fails, the rows the first one closed still come back with the
// error.
func (db *DB) CloseStaleAgentActions(now time.Time) (StaleClosed, error) {
	stamp := now.UTC().Format("2006-01-02T15:04:05Z")
	cutoff := now.Add(-ApprovalMaxWait).UTC().Format("2006-01-02T15:04:05Z")
	var closed StaleClosed
	var err error
	if closed.Gone, err = db.closeStale(slackWorkspaceGoneClause, stamp, SlackWorkspaceGone, false); err != nil {
		return closed, err
	}
	closed.Expired, err = db.closeStale(`(CASE WHEN status = 'failed' AND applied_at != '' THEN applied_at ELSE created_at END) <= ?`,
		stamp, ExpiredNoAnswer, true, cutoff)
	return closed, err
}

// StaleClosed is what CloseStaleAgentActions closed, by reason.
type StaleClosed struct {
	Gone    []int64 // a Slack send to a gone workspace (SlackWorkspaceGone)
	Expired []int64 // waited ApprovalMaxWait or longer (ExpiredNoAnswer)
}

// IDs is every closed row, the gone ones first.
func (c StaleClosed) IDs() []int64 { return append(slices.Clone(c.Gone), c.Expired...) }

// closeStale closes the waiting rows matching where (with its args) as
// CloseStaleAgentActions describes; appendToFailed appends reason to a
// failed row's error.
func (db *DB) closeStale(where, stamp, reason string, appendToFailed bool, whereArgs ...any) ([]int64, error) {
	args := []any{appendToFailed, reason, appendToFailed, reason, stamp, stamp}
	args = append(args, whereArgs...)
	args = append(args, staleCloseLimit)
	// where is one of this file's constant clauses; every value is a bound arg.
	rows, err := db.Query(`UPDATE agent_actions SET
		error = CASE WHEN status = 'pending' OR (? AND error = '') THEN ?
			WHEN ? THEN error || ' (' || ? || ')'
			ELSE error END,
		applied_at = CASE WHEN status = 'pending' OR applied_at = '' THEN ? ELSE applied_at END,
		status = 'failed', dismissed_at = ?
		WHERE id IN (SELECT id FROM agent_actions WHERE `+AwaitingOwnerClause+` AND `+staleAutomationWait+`
			AND `+notSessionApplied+`
			AND `+where+` ORDER BY id LIMIT ?)
		RETURNING id`, args...)
	if err != nil {
		return nil, fmt.Errorf("closing stale agent actions: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("closing stale agent actions: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("closing stale agent actions: %w", err)
	}
	// Once the statement is done: each closed row is an approval that
	// changed (the needs-approval built-in coalesces them into one run).
	for _, id := range ids {
		db.approvalChanged(ActionRef(id))
	}
	return ids, nil
}
