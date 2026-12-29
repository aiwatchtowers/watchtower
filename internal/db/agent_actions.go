package db

import (
	"context"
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
// inserts as approved). with runs in the same transaction, after the insert:
// its error leaves neither row, and the approval hook waits for the commit.
func (db *DB) InsertAgentAction(a AgentAction, with ...func(tx *sql.Tx, id int64) error) (int64, error) {
	if a.Status == "" {
		a.Status = "pending"
	}
	if a.TrustAtCreate == "" {
		a.TrustAtCreate = "ask"
	}
	var id int64
	insert := func(exec func(string, ...any) (sql.Result, error)) error {
		res, err := exec(`INSERT INTO agent_actions
		(tool, external, args_json, reason, surface, conversation_id, context_type, context_id,
		 turn_id, status, trust_at_create, session_token)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Tool, a.External, a.ArgsJSON, a.Reason, a.Surface, a.ConversationID, a.ContextType, a.ContextID,
			a.TurnID, a.Status, a.TrustAtCreate, a.SessionToken)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	}
	var err error
	if len(with) == 0 {
		err = insert(db.execW)
	} else {
		err = db.WithTx(func(tx *sql.Tx) error {
			if err := insert(tx.Exec); err != nil {
				return err
			}
			for _, fn := range with {
				if err := fn(tx, id); err != nil {
					return err
				}
			}
			return nil
		})
	}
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

// AgentActionsOfTurn returns the rows of a conversation's turn, oldest first.
// turn_id has no index: the conversation's does the work.
func (db *DB) AgentActionsOfTurn(ctx context.Context, conversationID int64, turnID string) ([]AgentAction, error) {
	return agentActionsOfTurn(ctx, db, conversationID, turnID)
}

// AgentActionsOfTurnTx is AgentActionsOfTurn read inside tx.
func AgentActionsOfTurnTx(ctx context.Context, tx *sql.Tx, conversationID int64, turnID string) ([]AgentAction, error) {
	return agentActionsOfTurn(ctx, tx, conversationID, turnID)
}

func agentActionsOfTurn(ctx context.Context, q Querier, conversationID int64, turnID string) ([]AgentAction, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+agentActionColumns+` FROM agent_actions
		WHERE conversation_id = ? AND turn_id = ? ORDER BY id`, conversationID, turnID)
	if err != nil {
		return nil, fmt.Errorf("listing agent actions of turn %s: %w", turnID, err)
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
	tail, args, err := transitionAgentActionArgs(id, from, to, resultJSON, errMsg)
	if err != nil {
		return false, err
	}
	res, err := db.execW(transitionAgentActionSQL+tail, args...)
	if err != nil {
		// A retry's claim of an Inbox button's older row while a newer
		// proposal of the button is open: typed, the UPDATE changed nothing.
		if open := db.openProposalAfterViolation(id, err); open != 0 {
			return false, &ErrButtonNewerProposalOpen{ID: open}
		}
		return false, fmt.Errorf("transitioning agent action %d to %s: %w", id, to, err)
	}
	return db.actionChangedIf(id, res, transitionNotifies(from, to))
}

// ClaimAgentAction is Apply's claim: it moves the row from one of `from` to
// `executing` only while its error is still seenError, the one the caller
// read and decided from (and keeps that error). A retry decides from the
// row's error whether an earlier attempt can have made its effect (AOH Task
// 20, tools.EffectNeverMadePrefix); the writers of a failed row's error —
// another Apply's claim and end, `actions apply --force`'s reclaim and the
// settle pass — all run between that read and this claim only by changing
// the error or the status, so a claim decided from a stale read loses.
func (db *DB) ClaimAgentAction(id int64, from []string, seenError string) (bool, error) {
	tail, args, err := transitionAgentActionArgs(id, from, "executing", "", seenError)
	if err != nil {
		return false, err
	}
	res, err := db.execW(transitionAgentActionSQL+tail+" AND error = ?", append(args, seenError)...)
	if err != nil {
		if open := db.openProposalAfterViolation(id, err); open != 0 {
			return false, &ErrButtonNewerProposalOpen{ID: open}
		}
		return false, fmt.Errorf("claiming agent action %d: %w", id, err)
	}
	return db.actionChangedIf(id, res, transitionNotifies(from, "executing"))
}

// TransitionAgentActionFenced is TransitionAgentAction with a fence asked
// inside the write's transaction, with the write lock held and before the
// UPDATE: an error ends it with nothing written, returned wrapped (the
// always-on hub's writer-lease fence on an automation run's result write,
// AOH Task 20: agent_actions ships whoever holds the lease, so a fenced
// run must not write it at all). fence must not touch the database. nil
// fence = TransitionAgentAction.
func (db *DB) TransitionAgentActionFenced(id int64, from []string, to, resultJSON, errMsg string, fence func() error) (bool, error) {
	if fence == nil {
		return db.TransitionAgentAction(id, from, to, resultJSON, errMsg)
	}
	tail, args, err := transitionAgentActionArgs(id, from, to, resultJSON, errMsg)
	if err != nil {
		return false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("transitioning agent action %d to %s: %w", id, to, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fence(); err != nil {
		return false, fmt.Errorf("transitioning agent action %d to %s: %w", id, to, err)
	}
	res, err := tx.Exec(transitionAgentActionSQL+tail, args...)
	if err != nil {
		return false, fmt.Errorf("transitioning agent action %d to %s: %w", id, to, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("transitioning agent action %d to %s: %w", id, to, err)
	}
	return db.actionChangedIf(id, res, transitionNotifies(from, to))
}

// transitionAgentActionSQL is the head of a transition's UPDATE; the
// status list of transitionAgentActionArgs closes it.
const transitionAgentActionSQL = `UPDATE agent_actions SET status = ?, result_json = ?, error = ?,
		decided_at = CASE WHEN ? != '' THEN ? ELSE decided_at END,
		applied_at = CASE WHEN ? != '' THEN ? ELSE applied_at END
		WHERE id = ? AND status IN (`

// transitionAgentActionArgs is the tail of transitionAgentActionSQL for
// from (its placeholders, then the settled-row guard: a dismissed failed
// row matches no transition) and the UPDATE's arguments.
func transitionAgentActionArgs(id int64, from []string, to, resultJSON, errMsg string) (string, []any, error) {
	if len(from) == 0 {
		return "", nil, fmt.Errorf("transition to %s: no source statuses", to)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	decided, applied := "", ""
	switch to {
	case "approved", "rejected":
		decided = now
	case "applied", "failed":
		applied = now
	}
	args := []any{to, resultJSON, errMsg, decided, decided, applied, applied, id}
	for _, s := range from {
		args = append(args, s)
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(from)), ",") +
		") AND NOT (status = 'failed' AND dismissed_at != '')", args, nil
}

// transitionNotifies: only a transition that can touch an open approval
// notifies — one whose source or target is pending/failed.
// approved→executing (Apply's claim) and executing→applied never do.
func transitionNotifies(from []string, to string) bool {
	notify := approvalStatus(to)
	for _, f := range from {
		notify = notify || approvalStatus(f)
	}
	return notify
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
	res, err := db.execW(`UPDATE agent_actions SET dismissed_at = ?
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
	res, err := db.execW(`UPDATE agent_actions SET status = 'approved', args_json = ?, decided_at = ?
		WHERE id = ? AND status = 'pending' AND args_json = ?`, newArgs, now, id, oldArgs)
	if err != nil {
		return false, fmt.Errorf("approving agent action %d with edits: %w", id, err)
	}
	return db.actionChanged(id, res)
}

// ClaimSessionAgentAction moves an approved session call to executing and
// keeps its result_json: a builtin_tool_call row carries the outcome of the
// owner's Allow always there (ApproveAgentActionWithRule), which the call's
// finish keeps beside its result. False means the row was not approved.
func (db *DB) ClaimSessionAgentAction(id int64) (bool, error) {
	res, err := db.Exec(`UPDATE agent_actions SET status = 'executing', error = ''
		WHERE id = ? AND status = 'approved'`, id)
	if err != nil {
		return false, fmt.Errorf("claiming agent action %d: %w", id, err)
	}
	// approved → executing touches no open approval (TransitionAgentAction).
	return db.actionChangedIf(id, res, false)
}

// ErrMalformedRule is the rule error of an Allow always card whose rule
// names no tool or no pattern.
var ErrMalformedRule = errors.New("the card's rule is malformed")

// ApproveAgentActionWithRule is ApproveAgentActionWithArgs for an Allow
// always press (#2595): in one transaction the row is approved (still
// pending, still holding oldArgs) and only then are the card's rules — one,
// or one per part of a compound Bash line (#2874) — added to
// chat_tool_rules and their outcome — outcome(nil) or outcome(the rules'
// error) — stored in the row's result_json. A refused approve (the row moved
// on, an edit landed) writes no rule. The rules are all or none: one that
// cannot be saved undoes the others; the call is still approved once, the
// error is returned as ruleErr and kept on the row. When the undo itself
// fails (the savepoint cannot be opened, rolled back to or released) the
// whole transaction is rolled back and returned as err. ok false means
// nothing was written.
func (db *DB) ApproveAgentActionWithRule(id int64, oldArgs, newArgs string, rules []ChatToolRule,
	outcome func(error) string) (ok bool, ruleErr error, err error) {
	tx, err := db.Begin()
	if err != nil {
		return false, nil, fmt.Errorf("approving agent action %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := db.askWriteFence(); err != nil {
		return false, nil, fmt.Errorf("approving agent action %d: %w", id, err)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	res, err := tx.Exec(`UPDATE agent_actions SET status = 'approved', args_json = ?, decided_at = ?
		WHERE id = ? AND status = 'pending' AND args_json = ?`, newArgs, now, id, oldArgs)
	if err != nil {
		return false, nil, fmt.Errorf("approving agent action %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, nil, err
	}
	ruleErr, err = addChatToolRulesTx(tx, rules)
	if err != nil {
		return false, nil, fmt.Errorf("approving agent action %d: %w", id, err)
	}
	if _, err := tx.Exec(`UPDATE agent_actions SET result_json = ? WHERE id = ?`, outcome(ruleErr), id); err != nil {
		return false, nil, fmt.Errorf("recording agent action %d's rule outcome: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return false, nil, fmt.Errorf("approving agent action %d: %w", id, err)
	}
	db.approvalChanged(ActionRef(id))
	return true, ruleErr, nil
}

// txExecer is the part of *sql.Tx addChatToolRulesTx uses.
type txExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// addChatToolRulesTx is AddChatToolRule for every rule inside tx, behind one
// savepoint. ruleErr is a rule that was not saved, with none of them kept:
// no rules, or any rule naming no tool or no pattern, is ErrMalformedRule
// with nothing inserted; a refused insert (an unknown tool) undoes the rules
// inserted before it. The transaction goes on after a ruleErr. err is a
// savepoint that could not be opened, rolled back to or released: the rules
// may be half written, so the caller must roll the whole transaction back.
// A rule already saved (the same key twice, another card's press) is a
// no-op.
func addChatToolRulesTx(tx txExecer, rules []ChatToolRule) (ruleErr, err error) {
	if len(rules) == 0 {
		return ErrMalformedRule, nil
	}
	for _, r := range rules {
		if strings.TrimSpace(r.Tool) == "" || strings.TrimSpace(r.Pattern) == "" {
			return ErrMalformedRule, nil
		}
	}
	if _, err := tx.Exec(`SAVEPOINT chat_tool_rule`); err != nil {
		return nil, fmt.Errorf("opening the chat tool rule savepoint: %w", err)
	}
	created := time.Now().UTC().Format(time.RFC3339)
	for _, r := range rules {
		if _, err := tx.Exec(`INSERT INTO chat_tool_rules (tool, pattern, created_at) VALUES (?, ?, ?)
			ON CONFLICT(tool, pattern) DO NOTHING`, r.Tool, r.Pattern, created); err != nil {
			ruleErr = fmt.Errorf("adding chat tool rule %s %q: %w", r.Tool, r.Pattern, err)
			if _, rbErr := tx.Exec(`ROLLBACK TO chat_tool_rule`); rbErr != nil {
				return nil, fmt.Errorf("undoing the chat tool rules after %w: %w", ruleErr, rbErr)
			}
			break
		}
	}
	if _, err := tx.Exec(`RELEASE chat_tool_rule`); err != nil {
		return nil, fmt.Errorf("releasing the chat tool rule savepoint: %w", err)
	}
	return ruleErr, nil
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

// CountOpenSessionActions counts the rows a session token left open
// (pending, approved or executing): its liveness lease file is removed only
// when there are none (cmd/chat_session_lease.go).
func (db *DB) CountOpenSessionActions(token string) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE session_token = ?
		AND status IN ('pending', 'approved', 'executing')`, token).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting open session actions: %w", err)
	}
	return n, nil
}

// keptRuleOutcomeSQL is a builtin_tool_call row's result_json after an
// expiry: its Allow always outcome (the rule/rule_error keys the approve
// stored) read from the row's current value inside the UPDATE itself, so
// an approve landing just before the expiry is never overwritten; the
// empty string for a row holding none.
const keptRuleOutcomeSQL = `CASE
		WHEN NOT json_valid(result_json) THEN ''
		WHEN json_type(result_json) != 'object' THEN ''
		WHEN json_type(result_json, '$.rule') IS NULL AND json_type(result_json, '$.rule_error') IS NULL THEN ''
		ELSE json_remove(result_json, '$.result') END`

// ExpireAgentActionKeepingRule fails a session call whose session will
// never run it (from one of from) with errMsg, keeping its Allow always
// outcome (keptRuleOutcomeSQL). False means the row was in another state.
func (db *DB) ExpireAgentActionKeepingRule(id int64, from []string, errMsg string) (bool, error) {
	if len(from) == 0 {
		return false, fmt.Errorf("expiring agent action %d: no source statuses", id)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{errMsg, now, id}
	for _, s := range from {
		args = append(args, s)
	}
	res, err := db.Exec(`UPDATE agent_actions SET status = 'failed', result_json = `+keptRuleOutcomeSQL+`,
		error = ?, applied_at = ? WHERE id = ? AND status IN (`+placeholders+`)`, args...)
	if err != nil {
		return false, fmt.Errorf("expiring agent action %d: %w", id, err)
	}
	return db.actionChanged(id, res)
}
