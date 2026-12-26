package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// chatActionAnswer is `chat_action_answer` (params {action_id, decision
// approve|reject|retry|dismiss, args_sha256, always, answer}): the owner's decision on an action a chat
// proposed, from the phone. It needs the permissions grant as well as chat
// (D9: never implied by chat). approve goes through the registry's
// ApproveSeen bound to the args the phone showed: a hash that no longer
// matches is refused changed ("The action changed — look again") and the
// row stays pending. An approved action no chat session runs itself is then
// run after the answer, as `watchtower actions approve` runs it. reject goes
// through Registry.Reject: a pending row, or a failed one that waits on a
// Retry (board #1237: failed → rejected, its error kept). Any other row
// (decided on the Mac, failed by the chat's gate because its session died,
// a settled failure, a NoRetry tool's failure) answers not_pending with its
// status, the row's final state. An action of a chat that is not a main chat (a Discuss chat,
// spec §1) or of a deleted chat is not_found. retry and dismiss (mobile
// Inbox spec §12.9) follow inbox.act's own rules (inboxfeed.RetryAction,
// inboxfeed.DismissAction): a retried row is run after the answer as an
// approved one is; a repeated dismiss answers already and writes nothing.
// always (#2595, default false) is the card's Allow always on a chat's
// built-in call: the approve and the rule its card offers land in one write
// (Registry.ApproveSeenAlways); a rule that cannot be saved still approves
// once, its error on the row and in the result's rule_error. always on any
// other decision, or on a row whose card offers no rule, is refused before
// anything is written.
// answer goes only with approve of a browser_grant card: the option (and the
// edited sites) the owner picked, checked by agentbrowser.PhoneGrantAnswer
// and marked as the owner's here (tools.Registry.OwnerPatch, BROWSER-04) —
// the sender is the owner's linked phone with the permissions grant. A mark
// from the phone is refused. Without an answer (a phone from before it) the
// card refuses the approve and stays pending; browser_signin takes no answer,
// so a phone can only cancel it.
// Non-idempotent. Result {status} (plus already, rule_error).
func (h *Handlers) chatActionAnswer(ctx context.Context, r actions.Request) actions.Outcome {
	return h.chatAction(ctx, "chat_action_answer", r, true, func(ctx context.Context, c *ChatDeps) actions.Outcome {
		id, okID := intParam(r, "action_id")
		decision, okDec := stringParam(r, "decision")
		seen, _ := stringParam(r, "args_sha256")
		always, _ := boolParam(r, "always")
		if !okID || !okDec || !validChatDecision(decision) {
			return failed(reasonInvalidParams, "chat_action_answer needs an action_id and a decision (approve, reject, retry or dismiss)")
		}
		if always && decision != "approve" {
			return failed(reasonInvalidParams, "always goes only with approve")
		}
		if decision == "approve" && seen == "" {
			return failed(reasonInvalidParams, "approve needs the args_sha256 the phone showed")
		}
		for name := range r.Action.Params {
			if strings.EqualFold(name, "answered_by") {
				return failed(reasonInvalidParams, "the phone does not say who answered")
			}
		}
		answer, hasAnswer := r.Action.Params["answer"]
		if hasAnswer && (decision != "approve" || always) {
			return failed(reasonInvalidParams, "an answer goes only with a plain approve")
		}
		row, err := h.d.DB.GetAgentAction(id)
		if err != nil {
			log.Printf("hub chat: reading action %d failed (%s)", id, errClass(err))
			return failed(reasonWriteFailed, chatWriteFailedMessage)
		}
		if row == nil || row.ConversationID == 0 {
			return failed(reasonNotFound, chatActionGoneMessage)
		}
		// The phone answers only a main chat's actions (spec §1): a Discuss
		// chat's or a deleted chat's action is not found here.
		main, err := c.Engine.ConversationExists(ctx, row.ConversationID)
		if err != nil {
			log.Printf("hub chat: reading the chat of action %d failed (%s)", id, errClass(err))
			return failed(reasonWriteFailed, chatWriteFailedMessage)
		}
		if !main {
			return failed(reasonNotFound, chatActionGoneMessage)
		}
		var patch json.RawMessage
		if hasAnswer {
			if row.Tool != db.BrowserGrantCardTool {
				return failed(reasonInvalidParams, "this card takes no answer from the phone")
			}
			if patch, err = agentbrowser.PhoneGrantAnswer(answer); err != nil {
				return failed(reasonInvalidParams, err.Error())
			}
		}
		reg := c.Tools
		if reg == nil {
			reg = tools.New(h.d.DB)
		}
		// Every decision write below, and Apply's claim, asks the writer
		// lease inside its own transaction (always-on host: the phone's
		// answer may reach a host that lost the lease since it was routed)
		// — unless the always-on hub never journals the row: then no peer
		// holds it and this host decides it whatever the lease (ask #2728).
		fence, err := h.chatActionFence(ctx, id)
		if err != nil {
			log.Printf("hub chat: reading whether action %d ships failed (%s)", id, errClass(err))
			return failed(reasonWriteFailed, chatWriteFailedMessage)
		}
		if decision == "approve" || decision == "retry" {
			lease, err := h.insertFence(reg, id, fence)
			if err != nil {
				log.Printf("hub chat: reading the tool of action %d failed (%s)", id, errClass(err))
				return failed(reasonWriteFailed, chatWriteFailedMessage)
			}
			if lease != nil {
				// Asked first, before any write (a retry's run goes after
				// the answer), and again inside each write's transaction.
				if o, held := notHolderOutcome(lease()); held {
					return o
				}
				fence = lease
			}
		}
		reg = reg.Fenced(fence)
		switch decision {
		case "retry":
			return h.chatActionRetry(reg, h.d.DB.WithWriteFence(fence), id, h.d.Clock())
		case "dismiss":
			return chatActionDismiss(h.d.DB.WithWriteFence(fence), reg, id)
		}
		if decision == "reject" {
			ok, err := reg.Reject(id)
			if o, held := notHolderOutcome(err); held {
				return o
			}
			if err != nil {
				log.Printf("hub chat: rejecting action %d failed (%s)", id, errClass(err))
				return failed(reasonWriteFailed, chatWriteFailedMessage)
			}
			if !ok {
				return h.chatActionSettled(id)
			}
			return applied(map[string]any{"status": "rejected"})
		}
		if patch, err = reg.OwnerPatch(id, patch); err != nil {
			log.Printf("hub chat: marking the answer to action %d failed (%s)", id, errClass(err))
			return failed(reasonWriteFailed, chatWriteFailedMessage)
		}
		var ok bool
		var ruleErr error
		if always {
			ok, ruleErr, err = reg.ApproveSeenAlways(ctx, id, nil, seen)
		} else {
			ok, err = reg.ApproveSeen(ctx, id, patch, seen)
		}
		switch {
		case errors.Is(err, tools.ErrNoAlwaysRule):
			return failed(reasonInvalidParams, chatNoAlwaysRuleMessage)
		case errors.Is(err, tools.ErrBadTransition):
			return failed(reasonChanged, chatChangedMessage)
		case errors.Is(err, tools.ErrNotFound):
			return failed(reasonNotFound, chatActionGoneMessage)
		case err != nil:
			if o, held := notHolderOutcome(err); held {
				return o
			}
			var v *tools.ValidationError
			if errors.As(err, &v) {
				return failed(reasonConflict, v.Msg)
			}
			log.Printf("hub chat: approving action %d failed (%s)", id, errClass(err))
			return failed(reasonWriteFailed, chatWriteFailedMessage)
		case !ok:
			return h.chatActionSettled(id)
		}
		if t, known := reg.Get(row.Tool); !known || !t.AppliedBySession {
			if !h.chatApply(reg, id) {
				// The approval is on disk; `watchtower actions apply` or the
				// Mac's Retry runs it.
				log.Printf("hub chat: action %d approved while the hub stops: not run", id)
			}
		}
		res := map[string]any{"status": "approved"}
		if ruleErr != nil {
			// The call is allowed once; the rule's error is on the row too.
			log.Printf("hub chat: action %d allowed once, its rule not saved (%s)", id, errClass(ruleErr))
			res["rule_error"] = ruleErr.Error()
		}
		return applied(res)
	})
}

// chatNoAlwaysRuleMessage refuses an Allow always on a card that offers none.
const chatNoAlwaysRuleMessage = "This card offers no Allow always"

// validChatDecision is a decision chat_action_answer takes.
func validChatDecision(d string) bool {
	return d == "approve" || d == "reject" || d == "retry" || d == "dismiss"
}

// chatApply runs approved (or retried) action id after the answer: the run
// is the registry's (its outcome reaches the phone through the feed). False:
// the hub is stopping and nothing started.
func (h *Handlers) chatApply(reg *tools.Registry, id int64) bool {
	return h.chatAsync("chat_action_apply", func(ctx context.Context) {
		if _, err := reg.Apply(ctx, id); err != nil {
			if _, held := notHolderOutcome(err); held {
				// The answer was "approved"/"applying" before this claim: the
				// lease was lost in between. The row is untouched (still
				// approved or failed) for the holder's Retry; the phone sees
				// it unchanged in its feed. There is no other channel.
				log.Printf("hub chat: action %d not run: this host lost the writer lease before its claim", id)
				return
			}
			log.Printf("hub chat: action %d approved, its run failed (%s)", id, errClass(err))
		}
	})
}

// chatActionRetry is the retry decision: inbox.act's retry rule
// (inboxfeed.RetryAction), then the run after the answer, as approve does.
// Already running or applied answers not_pending with the row's state.
func (h *Handlers) chatActionRetry(reg *tools.Registry, d *db.DB, id int64, now time.Time) actions.Outcome {
	row, res, run, err := inboxfeed.RetryAction(d, reg, id, now)
	if err != nil {
		return chatActionRefusal("retrying", id, err)
	}
	if !run {
		o := failed(reasonNotPending, chatActionStatusMessage(row.Status))
		o.Result = map[string]any{"status": row.Status, "already": res.Already}
		return o
	}
	if !h.chatApply(reg, id) {
		// Unlike an approve, nothing is on disk: the row stays as it was, so
		// the phone may press Retry again once the hub is back.
		return failed(reasonNotSupported, chatHubStoppingMessage)
	}
	return applied(map[string]any{"status": "approved"})
}

// chatActionDismiss is the dismiss decision: inbox.act's dismiss rule
// (inboxfeed.DismissAction). A row already dismissed answers already, with
// its dismissed state, and writes nothing.
func chatActionDismiss(d *db.DB, reg *tools.Registry, id int64) actions.Outcome {
	res, err := inboxfeed.DismissAction(d, reg, id)
	if err != nil {
		return chatActionRefusal("dismissing", id, err)
	}
	return applied(map[string]any{"status": "failed", "dismissed": true, "already": res.Already})
}

// chatActionRefusal maps an inboxfeed refusal onto the chat's reasons and
// sentences; any other error is a write failure (its class logged).
func chatActionRefusal(verb string, id int64, err error) actions.Outcome {
	if o, ok := notHolderOutcome(err); ok {
		return o
	}
	var r *inboxfeed.ActionRefusal
	if !errors.As(err, &r) {
		log.Printf("hub chat: %s action %d failed (%s)", verb, id, errClass(err))
		return failed(reasonWriteFailed, chatWriteFailedMessage)
	}
	switch r.Code {
	case api.CodeNotFound:
		return failed(reasonNotFound, chatActionGoneMessage)
	case api.CodeUnsupported:
		return failed(reasonNotSupported, chatSessionOnlyMessage)
	default:
		return failed(reasonChanged, chatChangedMessage)
	}
}

// leaseFence is the writer-lease fence of this hub's chat action writes
// (tower.HubFence); nil without a tower, or one that never checks the lease.
func (h *Handlers) leaseFence() func() error {
	if h.d.Tower == nil {
		return nil
	}
	return h.d.Tower.HubFence()
}

// chatActionFence is the lease fence of the writes on action id: none for
// a row the always-on hub never journals (journal.AgentActionKeptLocal: a
// chat or workbench proposal, only this host's to write, as its Mac press
// would be), else leaseFence. A chat or workbench row's deciding columns
// (conversation_id, surface, context_type) are set at its insert, so the
// answer holds for the whole call; a recipe row's parent deleted mid-call
// only turns a fence on.
func (h *Handlers) chatActionFence(ctx context.Context, id int64) (func() error, error) {
	fence := h.leaseFence()
	if fence == nil {
		return nil, nil
	}
	local, err := journal.AgentActionKeptLocal(ctx, h.d.DB, id)
	if err != nil || local {
		return nil, err
	}
	return fence, nil
}

// insertFence is the fence of an approve or retry of action id whose tool
// inserts a row the always-on hub journals under a bare id
// (tools.Tool.NeedsWriterLease: a track, an idea, a reminder): fence
// first (nil for a row the hub never journals), then the writer lease
// itself, refused not_holder in plain words — nothing written, the row as
// it was, for a press once the lease is back (owner ask #2739). nil for
// any other tool, or on a host that never checks the lease.
func (h *Handlers) insertFence(reg *tools.Registry, id int64, fence func() error) (func() error, error) {
	hub := h.leaseFence()
	if hub == nil {
		return nil, nil
	}
	needs, err := reg.NeedsWriterLease(id)
	if err != nil || !needs {
		return nil, err
	}
	return func() error {
		if fence != nil {
			if err := fence(); err != nil {
				return err
			}
		}
		if hub() != nil {
			return &tower.RefusalError{Code: api.CodeNotHolder, Sentence: inboxfeed.SentenceWaitsForLease}
		}
		return nil
	}, nil
}

// notHolderOutcome is the answer for a write the lease fence refused: the
// tower's sentence with result.code not_holder, as inbox_act answers it;
// nothing was written.
func notHolderOutcome(err error) (actions.Outcome, bool) {
	var r *tower.RefusalError
	if !errors.As(err, &r) || r.Code != api.CodeNotHolder {
		return actions.Outcome{}, false
	}
	o := failed(reasonNotSupported, r.Sentence)
	o.Result = map[string]any{"code": string(r.Code)}
	return o, true
}

// chatActionSettled is the answer for a row that is no longer pending: its
// final state.
func (h *Handlers) chatActionSettled(id int64) actions.Outcome {
	var row *db.AgentAction
	row, err := h.d.DB.GetAgentAction(id)
	if err != nil || row == nil {
		return failed(reasonNotFound, chatActionGoneMessage)
	}
	o := failed(reasonNotPending, chatActionStatusMessage(row.Status))
	o.Result = map[string]any{"status": row.Status}
	return o
}

func chatActionStatusMessage(status string) string {
	switch status {
	case "approved", "executing", "applied":
		return "Already approved"
	case "rejected":
		return "Already declined"
	case "failed":
		return "This action ended without running here — its chat's answer may have ended"
	}
	return "This action is no longer waiting for an answer"
}
