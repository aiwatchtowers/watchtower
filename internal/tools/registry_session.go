package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
)

// Session-applied rows (Tool.AppliedBySession, #737). The chat-session
// process that proposed the row is its only applier: it waits on the CLI's
// permission request, claims the row once the owner approved, answers the CLI
// with the approved input and records the call's outcome. The row carries
// that process's session token (Binding.SessionToken, written by
// ProposeSessionCall and never changed), and every per-row method below takes
// the token and refuses a row of another token — a respawned, resumed or
// replayed process of the same conversation never claims a call it did not
// hold. Every transition is the same conditional update Apply uses, so a row
// runs at most once (AGENT-05).

// agentActionTimeLayout is agent_actions.created_at's own layout
// (strftime('%Y-%m-%dT%H:%M:%SZ')), so a cutoff compares as a string.
const agentActionTimeLayout = "2006-01-02T15:04:05Z"

// Error texts of rows a dead session left behind (ExpireSessionCalls).
const (
	sessionEndedBeforeApproval = "session ended before approval"
	sessionEndedWhileRunning   = "session ended while the call ran; outcome unknown"
)

// ErrNotThisSession is a session method naming a row another session process
// proposed (its session token differs).
var ErrNotThisSession = errors.New("the call belongs to another chat session")

// sessionRow reads row id and checks it is a session-applied call of the
// session holding token: these methods never move a row Apply owns, nor one
// of another session. The token is written once at propose time, so the
// check stays true for the conditional update that follows.
func (r *Registry) sessionRow(id int64, token string) (*db.AgentAction, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrNotFound
	}
	if !r.sessionApplied(row.Tool) {
		return nil, fmt.Errorf("%w: #%d (%s) is not a session-applied call", ErrBadTransition, id, row.Tool)
	}
	if token == "" || row.SessionToken != token {
		return nil, fmt.Errorf("#%d: %w", id, ErrNotThisSession)
	}
	return row, nil
}

// ClaimSessionCall takes an approved session call for running:
// `approved → executing` in one conditional update, so of two claims only one
// wins. On success the returned row carries the approved args (the owner's
// edits included). False (no error) means the row was not approved; the row
// returned then is the one read just before the claim, so the caller can
// tell "still pending, keep waiting" from a row that will never run here
// (rejected, expired, claimed) — and re-reads when it read "approved"
// (another claim won in between). A row of another session token is
// ErrNotThisSession.
func (r *Registry) ClaimSessionCall(id int64, token string) (*db.AgentAction, bool, error) {
	before, err := r.sessionRow(id, token)
	if err != nil {
		return nil, false, err
	}
	// The claim keeps result_json: a builtin_tool_call row carries its
	// Allow always outcome there (FinishSessionCall keeps it).
	ok, err := r.db.ClaimSessionAgentAction(id)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return before, false, nil
	}
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, false, err
	}
	if row == nil {
		return nil, false, ErrNotFound
	}
	return row, true, nil
}

// FinishSessionCall records a claimed call's outcome: `executing → applied`
// when callErr is empty, else `failed` with callErr — so the caller passes a
// non-empty callErr for every error result, a fixed text when the connector
// gave none. A result that is not JSON (a tool result's text) is stored as a
// JSON string, so result_json always decodes. A row no longer executing
// (expired meanwhile) is ErrBadTransition, and the error carries the outcome
// the row could not record, for the caller to log. A builtin_tool_call row
// that carries the outcome of an Allow always press keeps it: the stored
// result is {"rule"|"rule_error": …, "result": <call result>}. Nothing else
// writes result_json while the row is executing, so the row read here is
// the one the conditional update below lands on.
func (r *Registry) FinishSessionCall(id int64, token, resultJSON, callErr string) error {
	row, err := r.sessionRow(id, token)
	if err != nil {
		return err
	}
	if resultJSON != "" && !json.Valid([]byte(resultJSON)) {
		quoted, _ := json.Marshal(resultJSON) // a Go string always marshals
		resultJSON = string(quoted)
	}
	if row.Tool == BuiltinToolCallTool {
		if merged := withRuleOutcome(row.ResultJSON, resultJSON); merged != "" {
			resultJSON = merged
		}
	}
	to := "applied"
	if callErr != "" {
		to = "failed"
	}
	if _, err := r.finishTransition(id, []string{"executing"}, to, resultJSON, callErr, nil); err != nil {
		return fmt.Errorf("recording the %s outcome (result %s, call error %q): %w", to, resultJSON, callErr, err)
	}
	return nil
}

// CancelSessionCall withdraws a call the owner has not approved —
// `pending → rejected` with reason as its error (the approval timeout, Stop).
// It never takes an approved row: an Approve that lands just before the
// timeout wins, and false comes back with the row as it now stands, so the
// caller sees "approved" and goes on to ClaimSessionCall. False with another
// status means the row is settled (rejected by the owner, expired, claimed).
// Withdrawing an approved row that will not be claimed (Close, Stop of a
// session that will not answer) is the explicit ExpireSessionCall.
func (r *Registry) CancelSessionCall(id int64, token, reason string) (*db.AgentAction, bool, error) {
	if _, err := r.sessionRow(id, token); err != nil {
		return nil, false, err
	}
	ok, err := r.db.TransitionAgentAction(id, []string{"pending"}, "rejected", "", reason)
	if err != nil {
		return nil, false, err
	}
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, ok, err
	}
	if row == nil {
		return nil, ok, ErrNotFound
	}
	return row, ok, nil
}

// ExpireSessionCall lands one unclaimed call of this session `failed` with
// reason — from pending or approved — when the session will never run it
// (Close, or Stop after the owner approved). Unlike CancelSessionCall it takes
// an approved row: the owner's Approve stands in the audit trail, the error
// says why it did not run. False means the row was already claimed or settled.
func (r *Registry) ExpireSessionCall(id int64, token, reason string) (bool, error) {
	row, err := r.sessionRow(id, token)
	if err != nil {
		return false, err
	}
	return r.expireSessionRow(row, []string{"pending", "approved"}, reason)
}

// expireSessionRow fails row (from one of from) with msg. A
// builtin_tool_call row keeps its Allow always outcome, read inside the
// UPDATE (an approve landing just before is kept); any other row's
// result_json is cleared, as before.
func (r *Registry) expireSessionRow(row *db.AgentAction, from []string, msg string) (bool, error) {
	if row.Tool == BuiltinToolCallTool {
		return r.db.ExpireAgentActionKeepingRule(row.ID, from, msg)
	}
	return r.db.TransitionAgentAction(row.ID, from, "failed", "", msg)
}

// SessionState is what a session token's liveness lease says about the
// process that proposed a row (SessionLiveness).
type SessionState int

const (
	// SessionUnknown: no lease to ask (a row of a build without leases,
	// a token whose lease file is gone): the age and conversation rules
	// decide.
	SessionUnknown SessionState = iota
	// SessionLive: the lease is held — the process runs; its rows are
	// never swept.
	SessionLive
	// SessionDead: the lease is free — the process is gone (the kernel
	// dropped its lock); its rows are swept whatever their age.
	SessionDead
)

// SessionLiveness reports a session token's state.
type SessionLiveness func(token string) SessionState

// ExpireSessionCalls fails every open session call whose session is gone.
// With live, a row whose token's lease is held is left alone (a concurrent
// run of the same conversation included) and one whose lease is free is
// swept whatever its age. A row live cannot vouch for (SessionUnknown, or
// live nil) falls back to the age rules: the rows of conversationID (its
// session is starting anew, so the old one is dead) whatever their age, and
// the rows of any other conversation created before staleBefore (no live
// session waits that long). A pending or approved
// row lands `failed` with "session ended before approval"; an executing one
// with "session ended while the call ran; outcome unknown" — a
// builtin_tool_call with "interrupted" (a command cut off mid-run; NoRetry,
// so it is never run again). Such a row can
// never run again: Apply refuses it and only a live CLI request could. Each
// row moves by its own conditional update, so a row a live session claims
// meanwhile is left alone. Returns how many rows it failed.
func (r *Registry) ExpireSessionCalls(conversationID int64, staleBefore time.Time, live SessionLiveness) (int, error) {
	cutoff := staleBefore.UTC().Format(agentActionTimeLayout)
	n := 0
	for _, status := range []string{"pending", "approved", "executing"} {
		rows, err := r.db.ListAgentActions(db.AgentActionFilter{Status: status})
		if err != nil {
			return n, err
		}
		for _, row := range rows {
			if !r.sessionApplied(row.Tool) {
				continue
			}
			msg := sessionEndedBeforeApproval
			switch {
			case status == "executing" && row.Tool == BuiltinToolCallTool:
				msg = builtinCallInterrupted
			case status == "executing":
				msg = sessionEndedWhileRunning
			}
			state := SessionUnknown
			if live != nil && row.SessionToken != "" {
				state = live(row.SessionToken)
			}
			own := conversationID != 0 && row.ConversationID == conversationID
			switch {
			case state == SessionLive:
				continue
			case state == SessionUnknown && !own && row.CreatedAt >= cutoff:
				continue
			}
			ok, err := r.expireSessionRow(&row, []string{status}, msg)
			if err != nil {
				return n, err
			}
			if ok {
				n++
			}
		}
	}
	return n, nil
}

// DismissSessionCall is the owner's acknowledgement of a session call whose
// session ended while it ran ("outcome unknown"): such a row waits on the
// owner (the Desktop's Inbox badge, owner decision in ask #342) until this
// stamps its dismissed_at. The status stays `failed` — nothing ever moves a
// failed session call — so a dismiss is a label, not a transition. A row
// already dismissed is a no-op; any other row (another tool or reason, one
// still open) is ErrBadTransition, ErrNotFound when it is gone.
func (r *Registry) DismissSessionCall(id int64) error {
	_, err := r.dismissSessionCall(id)
	return err
}

// dismissSessionCall is DismissSessionCall, true when this call stamped
// dismissed_at (false: it was already stamped, by another call too).
func (r *Registry) dismissSessionCall(id int64) (bool, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return false, fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return false, ErrNotFound
	}
	if !r.sessionApplied(row.Tool) || row.Status != "failed" || row.Error != sessionEndedWhileRunning {
		return false, fmt.Errorf("%w: #%d is not a chat-session call whose outcome is unknown", ErrBadTransition, id)
	}
	stamped, err := r.wdb().DismissAgentAction(id, sessionEndedWhileRunning)
	if err != nil {
		return false, fmt.Errorf("dismissing action #%d: %w", id, err)
	}
	return stamped, nil
}

// DismissFailed is the owner's acknowledgement of a failed row of a NoRetry
// tool (propose_inbox_route) or of a retired one (RetiredTools, whose
// leftover rows Apply refuses): nothing runs such a row again, so this stamps
// its dismissed_at and it leaves what waits on the owner. The status and
// error stay. A row already dismissed is a no-op; any other row (a tool
// that retries, a row not failed) is ErrBadTransition, ErrNotFound when it
// is gone.
func (r *Registry) DismissFailed(id int64) error {
	_, err := r.dismissFailed(id)
	return err
}

// dismissFailed is DismissFailed, true when this call stamped dismissed_at
// (false: it was already stamped, by another call too).
func (r *Registry) dismissFailed(id int64) (bool, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return false, fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return false, ErrNotFound
	}
	if !r.NeverRetried(row.Tool) || row.Status != "failed" {
		return false, fmt.Errorf("%w: #%d is not a failed row of a tool that is never retried", ErrBadTransition, id)
	}
	if row.DismissedAt != "" {
		return false, nil
	}
	stamped, err := r.wdb().DismissAgentAction(id, row.Error)
	if err != nil {
		return false, fmt.Errorf("dismissing action #%d: %w", id, err)
	}
	return stamped, nil
}

// Dismiss is the owner's one Dismiss of an approval row: a failed NoRetry
// or retired tool's row (DismissFailed), else a session call whose outcome is unknown
// (DismissSessionCall), which refuses any other row. True when this call
// stamped dismissed_at; false when it was already dismissed (a concurrent
// Dismiss included, or a row that moved on meanwhile: the caller re-reads).
func (r *Registry) Dismiss(id int64) (bool, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return false, fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return false, ErrNotFound
	}
	if r.NeverRetried(row.Tool) {
		return r.dismissFailed(id)
	}
	return r.dismissSessionCall(id)
}

// retiredTools are the project console's tools, removed in #3058. They stay
// in the NoRetry contract (testdata/no_retry_tools.json and the Swift sets
// that read it) so an old failed row still shows Dismiss, not a Retry that
// Apply refuses. They are never registered and nothing can call them;
// cmd's TestBuildToolRegistry_RetiredToolsStayUnregistered pins that.
var retiredTools = []string{
	"add_hard_limit", "hand_over", "move_target", "set_board_columns",
	"set_goal", "set_instructions", "set_project_goal",
	"set_watchman_setting", "take_back", "undo",
}

// RetiredTools returns the retired tool names (a copy), which the NoRetry
// contract lists next to the registered NoRetry tools.
func RetiredTools() []string { return slices.Clone(retiredTools) }

// NeverRetried reports whether a failed row of name is never run again: a
// registered NoRetry tool, or a retired one. Any other unregistered name is
// not, and Dismiss fails closed on it. Apply, Dismiss and inboxfeed's
// RetryAction all ask this one check.
func (r *Registry) NeverRetried(name string) bool {
	if t, ok := r.Get(name); ok {
		return t.NoRetry
	}
	return slices.Contains(retiredTools, name)
}

// sessionApplied reports whether name is a registered AppliedBySession tool.
func (r *Registry) sessionApplied(name string) bool {
	t, ok := r.Get(name)
	return ok && t.AppliedBySession
}
