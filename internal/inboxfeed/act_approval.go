package inboxfeed

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower/api"
)

// The approval verb on a native approval card (a<agent_actions.id>): the
// owner's decision through the tools registry, pinned to the args the card
// drew (AGENT-07). Approve and retry decide in one short write of their own
// and run the tool afterwards, outside any transaction: over the socket the
// call waits for it up to ApproveWaitCap, over the hub Background runs it and
// the call answers after the decision.

// The ActResult.Status values.
const (
	statusApplying = "applying"
	statusApplied  = "applied"
	statusFailed   = "failed"
)

// interruptedApply is the error a stuck target row's reclaim records, as
// `actions apply --force` does.
const interruptedApply = "reclaimed after an interrupted apply"

func (a actor) approval(ctx context.Context, id int64) (api.ActResult, error) {
	reg := a.deps.Registry
	if reg == nil {
		return api.ActResult{}, a.refuse(api.CodeUnsupported, reasonNoService)
	}
	// Every decision write below, and Apply's claim, is fenced on the lease.
	reg = reg.Fenced(a.leaseFence())
	hub := a.c.Origin.Transport == "hub"
	switch v := a.req.Params.ApprovalVerb; v {
	case api.ApprovalApprove, api.ApprovalRetry, api.ApprovalDismiss, api.ApprovalApproveAll:
		// `actions approve|apply|dismiss` are AGENT-07 gestures; Approve
		// all is several approves.
		if err := a.ownerGesture(ctx); err != nil {
			return api.ActResult{}, err
		}
	default:
	}
	if a.req.Params.Always && a.req.Params.ApprovalVerb != api.ApprovalApprove {
		return api.ActResult{}, a.refuse(api.CodeUnsupported, reasonUnsupported)
	}
	if len(a.req.Params.Items) > 0 && a.req.Params.ApprovalVerb != api.ApprovalApproveAll {
		return api.ActResult{}, a.refuse(api.CodeUnsupported, reasonUnsupported)
	}
	if a.req.Params.Always && a.req.Params.ArgsSHA256 == "" {
		// A rule outlives the call: Allow always binds the args the owner
		// saw (AGENT-07), so it never goes without their digest.
		return api.ActResult{}, a.refuse(api.CodeChanged, reasonChanged)
	}
	switch v := a.req.Params.ApprovalVerb; v {
	case api.ApprovalApprove, api.ApprovalRetry:
		if hub && len(a.req.Params.Patch) > 0 {
			// The Mac's Edit… only: the phone approves what it drew.
			return api.ActResult{}, a.refuse(api.CodeNotPermitted, "")
		}
		if hub && a.deps.Background == nil {
			return api.ActResult{}, a.refuse(api.CodeUnsupported, reasonNoService)
		}
		lease, err := a.insertFence(reg, id)
		if err != nil {
			return api.ActResult{}, err
		}
		if lease != nil {
			// Asked first, before any write — a retry over the hub answers
			// before its tool runs — and again inside the decision's and
			// the claim's transactions.
			if err := lease(); err != nil {
				return api.ActResult{}, err
			}
			reg = reg.Fenced(lease)
		}
		if v == api.ApprovalApprove {
			return a.approve(ctx, reg, id, hub)
		}
		return a.retry(ctx, reg, id, hub)
	case api.ApprovalApproveAll:
		if len(a.req.Params.Patch) > 0 {
			return api.ActResult{}, a.refuse(api.CodeUnsupported, reasonUnsupported)
		}
		if hub && a.deps.Background == nil {
			return api.ActResult{}, a.refuse(api.CodeUnsupported, reasonNoService)
		}
		return a.approveAll(ctx, reg, id, hub)
	case api.ApprovalReject:
		return a.reject(ctx, reg, id)
	case api.ApprovalDismiss:
		return a.dismissCall(reg, id)
	}
	return api.ActResult{}, a.unsupported()
}

// insertFence is the writer-lease fence of an approve or retry of action
// id whose tool inserts a row the always-on hub journals under a bare id
// (tools.Tool.NeedsWriterLease: a track, an idea, a reminder): on a host
// that does not hold the lease (Ctx.Holds) it refuses not_holder, nothing
// written, so the row stays pending (a failed row stays failed) for a
// press once the lease is back (owner ask #2739). It holds for a row the
// hub never journals too, which ActLocal lets through and the Mac's own
// press over the socket never fences: the row is this host's alone, the id
// it would insert is not. leaseFence, when set, is asked first. nil for
// any other tool: such an approval stays as leaseFence has it (#2728).
func (a actor) insertFence(reg *tools.Registry, id int64) (func() error, error) {
	needs, err := reg.NeedsWriterLease(id)
	if err != nil || !needs {
		return nil, err
	}
	base := a.leaseFence()
	return func() error {
		if base != nil {
			if err := base(); err != nil {
				return err
			}
		}
		if a.c.Holds() {
			return nil
		}
		return a.refuse(api.CodeNotHolder, reasonWaitsForLease)
	}, nil
}

// row reads action id; not there is not_found.
func (a actor) row(id int64) (*db.AgentAction, error) {
	row, err := a.c.DB.GetAgentAction(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, a.refuse(api.CodeNotFound, "")
	}
	return row, nil
}

func (a actor) approve(ctx context.Context, reg *tools.Registry, id int64, hub bool) (api.ActResult, error) {
	p := a.req.Params
	row, res, run, err := a.decideApprove(ctx, reg, id, p.ArgsSHA256, p.Patch, p.Always)
	if err != nil || !run {
		return res, err
	}
	out := a.runTool(ctx, reg, row, hub)
	if out.Note == "" {
		out.Note = res.Note
	}
	return out, nil
}

// decideApprove is an approve's decision on row id, pinned to the args
// digest sha the card drew, with the Mac's Edit… patch and Allow always:
// run true when the caller applies the row now (res then carries only a
// rule note); else res is the answer — a row decided already, or a
// session-applied call its chat runs. A refusal writes nothing.
func (a actor) decideApprove(ctx context.Context, reg *tools.Registry, id int64, sha string,
	rawPatch json.RawMessage, always bool) (*db.AgentAction, api.ActResult, bool, error) {
	row, err := a.row(id)
	if err != nil {
		return nil, api.ActResult{}, false, err
	}
	if row.Status != "pending" {
		res, err := a.decided(row)
		return nil, res, false, err
	}
	var ok bool
	var ruleNote string
	patch, err := reg.OwnerPatch(id, rawPatch)
	if err != nil {
		return nil, api.ActResult{}, false, err
	}
	if always {
		// Allow always (#2595): the rule lands with the approval; one that
		// cannot be saved still allows the call once, its error on the row
		// (Approval.RuleError).
		var ruleErr error
		ok, ruleErr, err = reg.ApproveSeenAlways(ctx, id, patch, sha)
		if ruleErr != nil {
			log.Printf("inbox: action %d allowed once, its rule not saved: %v", id, ruleErr)
			ruleNote = ruleNotSavedNote(ruleErr)
		}
	} else {
		ok, err = reg.ApproveSeen(ctx, id, patch, sha)
	}
	var v *tools.ValidationError
	switch {
	case errors.Is(err, tools.ErrNoAlwaysRule):
		return nil, api.ActResult{}, false, a.refuse(api.CodeUnsupported, reasonUnsupported)
	case errors.Is(err, tools.ErrArgsChanged):
		return nil, api.ActResult{}, false, a.refuse(api.CodeArgsChanged, "")
	case errors.Is(err, tools.ErrNotFound):
		return nil, api.ActResult{}, false, a.refuse(api.CodeNotFound, "")
	case errors.As(err, &v):
		return nil, api.ActResult{}, false, a.refuse(api.CodeChanged, lowerFirst(v.Msg))
	case err != nil:
		return nil, api.ActResult{}, false, err
	case !ok:
		// Another decision got there first.
		if row, err = a.row(id); err != nil {
			return nil, api.ActResult{}, false, err
		}
		res, err := a.decided(row)
		return nil, res, false, err
	}
	if t, known := reg.Get(row.Tool); known && t.AppliedBySession {
		// Its chat session claims it (mayApplyHere): approved, run there.
		return nil, api.ActResult{Status: statusApplying, Note: ruleNote}, false, nil
	}
	return row, api.ActResult{Note: ruleNote}, true, nil
}

// ruleNotSavedNote is the partial success an Allow always answers when its
// rule could not be saved: the call was allowed once (#2595). The phone
// shows it as a notice, since its card leaves the list on the approve.
func ruleNotSavedNote(ruleErr error) string {
	return "Allowed once — the rule was not saved: " + ruleErr.Error()
}

// decided answers a decision on a row that is no longer pending: approved
// or run already (already, with its state), else rejected or dismissed
// under the card (changed).
func (a actor) decided(row *db.AgentAction) (api.ActResult, error) {
	switch row.Status {
	case "approved", "executing", "applied", "failed":
		return api.ActResult{Already: true, Status: actionStatus(row), Error: row.Error}, nil
	}
	return api.ActResult{}, a.refuse(api.CodeChanged, "")
}

// retry re-runs a failed (or approved) row; a stuck target row's executing
// claim is reclaimed first, as its Try again does on the Mac (actions apply
// --force). An older row of a button whose newer proposal is open is never
// retried (AGENT-05).
func (a actor) retry(ctx context.Context, reg *tools.Registry, id int64, hub bool) (api.ActResult, error) {
	row, res, run, err := RetryAction(a.c.DB.WithWriteFence(a.leaseFence()), reg, id, a.now())
	if err != nil {
		return api.ActResult{}, a.refusal(err)
	}
	if !run {
		return res, nil
	}
	return a.runTool(ctx, reg, row, hub), nil
}

// refusal maps a RetryAction or DismissAction refusal onto inbox.act's
// sentence; any other error passes through.
func (a actor) refusal(err error) error {
	var r *ActionRefusal
	if errors.As(err, &r) {
		return a.refuse(r.Code, r.Reason)
	}
	return err
}

// ActionRefusal is RetryAction's and DismissAction's refusal: the inbox.act
// refusal code and its narrower reason ("" = the code's own).
type ActionRefusal struct {
	Code   api.RefusalCode
	Reason string
}

func (r *ActionRefusal) Error() string { return string(r.Code) + ": " + r.Reason }

// reasonSessionOnly refuses a Retry of a session-applied call.
const reasonSessionOnly = "it runs only in its chat on the Mac."

// reasonNoRetry refuses a Retry of a failed row of a tools.Tool.NoRetry
// tool: only a fresh proposal moves it. reasonNoRetryWatchman is the same
// for a row of the Watchman goal chat, where the owner asks Watchman for it
// again. ChatAgentAction's askAgainNote says the same words on the card.
// reasonRetiredTool refuses a Retry of a failed row of a retired tool
// (tools.RetiredTools, the project console's, #3058): no chat proposes it
// again, so the card is only dismissed.
const (
	reasonNoRetry         = "ask Tune to propose it again."
	reasonNoRetryWatchman = "ask Watchman to do it again."
	reasonNoRetryArtifact = "ask the chat to edit the artifact again."
	reasonRetiredTool     = "this tool was removed; dismiss the card."
)

// noRetryReason names the chat that can do a failed row's change again: the
// row's surface decides, not the tool's (message_session is in two chats).
func noRetryReason(surface string) string {
	if surface == tools.SurfaceWatchman {
		return reasonNoRetryWatchman
	}
	return reasonNoRetry
}

// RetryAction is the one retry rule of an approval row for the owner,
// shared by inbox.act's approval retry and the hub's chat_action_answer
// retry (mobile Inbox spec §12.9): a failed or approved row is ready to run
// (run true: the caller applies it, Registry.Apply claims it, so two retries
// never both run the tool); a stuck Inbox target row's executing claim is
// reclaimed first; executing (not stuck) or applied is already, with its
// state; an older row of a button whose newer proposal is open, a rejected
// row, a session-applied call, a failed row of a NoRetry or retired tool
// (tools.Registry.NeverRetried) and a settled
// (dismissed) failed row are refused (*ActionRefusal). A missing
// row is refused not_found.
func RetryAction(d *db.DB, reg *tools.Registry, id int64, now time.Time) (*db.AgentAction, api.ActResult, bool, error) {
	row, err := d.GetAgentAction(id)
	if err != nil {
		return nil, api.ActResult{}, false, err
	}
	if row == nil {
		return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeNotFound}
	}
	newer, err := d.NewerOpenButtonProposal(row)
	if err != nil {
		return nil, api.ActResult{}, false, err
	}
	if newer != 0 {
		return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeChanged}
	}
	t, known := reg.Get(row.Tool)
	if known && t.AppliedBySession {
		return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeUnsupported, Reason: reasonSessionOnly}
	}
	if reg.NeverRetried(row.Tool) && row.Status == "failed" {
		reason := noRetryReason(row.Surface)
		if row.Tool == tools.ArtifactEditTool { // only its own chat can do it again
			reason = reasonNoRetryArtifact
		}
		if !known { // NeverRetried holds for an unregistered name only when it is retired
			reason = reasonRetiredTool
		}
		return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeUnsupported, Reason: reason}
	}
	// A dismissed failed row is settled (db.TransitionAgentAction never moves
	// it — a chat proposal a workbench merge closed): the state changed under
	// the press. Registry.Apply refuses it too, for a press that raced it.
	if row.Status == "failed" && row.DismissedAt != "" {
		return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeChanged}
	}
	switch row.Status {
	case "approved", "failed":
	case "executing":
		if !stuck(row, now) {
			return row, api.ActResult{Already: true, Status: statusApplying}, false, nil
		}
		ok, err := d.TransitionAgentAction(id, []string{"executing"}, "failed", "", interruptedApply)
		if err != nil {
			return nil, api.ActResult{}, false, err
		}
		if !ok {
			return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeChanged}
		}
	case "applied":
		return row, api.ActResult{Already: true, Status: statusApplied}, false, nil
	default:
		return nil, api.ActResult{}, false, &ActionRefusal{Code: api.CodeChanged}
	}
	return row, api.ActResult{}, true, nil
}

// stuck is an Inbox target button's row executing past targetStuckAfter
// since its decision: the state the card offers Try again for.
func stuck(row *db.AgentAction, now time.Time) bool {
	if row.ContextType != db.InboxButtonContextType {
		return false
	}
	decided, err := time.Parse(time.RFC3339Nano, row.DecidedAt)
	return err == nil && now.Sub(decided) >= targetStuckAfter
}

// runTool applies row id (Apply claims it, so two applies never both run
// it) outside any transaction. Over the hub it runs in Background and the
// call answers applying; over the socket the call waits up to
// ApproveWaitCap and answers the row's state, or applying when the tool
// is still running.
//
// An applied create_track's watch starts here only over the socket (the
// signed Desktop's press): from the hub the tool applies, and the answer's
// note says the watch starts from the Mac (ask #1349: turning automations on
// stays on the Mac).
func (a actor) runTool(ctx context.Context, reg *tools.Registry, row *db.AgentAction, hub bool) api.ActResult {
	id := row.ID
	// The tool outlives the call: its context is not the call's.
	runCtx := context.WithoutCancel(ctx)
	apply := func() api.ActResult { return a.applyRow(runCtx, reg, id, hub) }
	if hub {
		a.deps.Background(func() { logOutcome(id, apply(), "") })
		res := api.ActResult{Status: statusApplying}
		if row.Tool == "create_track" {
			res.Note = noteWatchOnMac
		}
		return res
	}
	done := make(chan api.ActResult, 1)
	run := func() { done <- apply() }
	if a.deps.Background != nil {
		// Tracked, so the daemon's stop waits for a tool still running after
		// the cap to write its row.
		a.deps.Background(run)
	} else {
		go run()
	}
	timer := time.NewTimer(ApproveWaitCap)
	defer timer.Stop()
	select {
	case res := <-done:
		return res
	case <-timer.C:
		// The answer has gone: the outcome is logged when it comes. The row
		// itself carries applied or failed with its error to the next feed;
		// a watch that did not start leaves its track unwatched, which the
		// Mac's track card shows with Start Watching.
		go func() { logOutcome(id, <-done, " after the 120 s wait") }()
		return api.ActResult{Status: statusApplying}
	}
}

// applyRow applies approved row id now (Apply claims it) and answers its
// state; over the socket an applied create_track's watch starts too.
func (a actor) applyRow(ctx context.Context, reg *tools.Registry, id int64, hub bool) api.ActResult {
	row, err := reg.Apply(ctx, id)
	if err != nil {
		log.Printf("inbox.act: applying action %d: %v", id, err)
		if row, err = a.c.DB.GetAgentAction(id); err != nil || row == nil {
			return api.ActResult{Status: statusApplying}
		}
	}
	res := api.ActResult{Status: actionStatus(row), Error: row.Error}
	if hub {
		return res
	}
	if err := a.startWatchingIfTrack(ctx, row); err != nil {
		res.Error = notWatchedPrefix + err.Error()
	}
	return res
}

// logOutcome logs an approve's outcome that no answer carries: a failure or
// a watch that did not start (its class, not its args).
func logOutcome(id int64, res api.ActResult, when string) {
	if res.Error != "" || res.Status == statusFailed {
		log.Printf("inbox.act: action %d finished%s: %s: %s", id, when, res.Status, res.Error)
	}
}

// notWatchedPrefix leads the error of an approved create_track whose watch
// did not start (AgentActionFeed.notWatchedPrefix).
const notWatchedPrefix = "Approved, but the track is not watched yet: "

// startWatchingIfTrack is AgentActionFeed.startWatchingIfTrack: an applied
// create_track's track is watched now (`tracks start`, the C3 ruling: the
// tool only creates the row), after the row's own commit and outside any
// transaction. Any other row, or one that did not apply, starts nothing.
func (a actor) startWatchingIfTrack(ctx context.Context, row *db.AgentAction) error {
	if a.deps.StartWatch == nil || row.Tool != "create_track" || row.Status != "applied" {
		return nil
	}
	trackID := resultTrackID(row.ResultJSON)
	if trackID <= 0 {
		return nil // no track id in the result: the Mac starts nothing either
	}
	return a.deps.StartWatch(ctx, trackID)
}

// resultTrackID is a create_track result's track_id (a number or a numeric
// string, as AgentActionDestination reads it); 0 when there is none.
func resultTrackID(resultJSON string) int64 {
	var result map[string]json.RawMessage
	if json.Unmarshal([]byte(resultJSON), &result) != nil {
		return 0
	}
	id, _ := strconv.ParseInt(strings.Trim(string(result["track_id"]), `"`), 10, 64)
	return id
}

// actionStatus is a row's ActResult.Status: applied, failed, else applying.
func actionStatus(row *db.AgentAction) string {
	switch row.Status {
	case "applied":
		return statusApplied
	case "failed":
		return statusFailed
	}
	return statusApplying
}

// reject declines a pending row; closing a failed one (board #1237) is an
// owner gesture (AGENT-07), as Dismiss is: only the signed Desktop or the
// hub's phone press, else RejectPending, which a failed row does not match.
func (a actor) reject(ctx context.Context, reg *tools.Registry, id int64) (api.ActResult, error) {
	row, err := a.row(id)
	if err != nil {
		return api.ActResult{}, err
	}
	rejectFn := reg.RejectPending
	if row.Status == "failed" {
		if err := a.ownerGesture(ctx); err != nil {
			return api.ActResult{}, err
		}
		rejectFn = reg.Reject
	}
	ok, err := rejectFn(id)
	if err != nil || ok {
		return api.ActResult{}, err
	}
	row, err = a.row(id)
	if err != nil {
		return api.ActResult{}, err
	}
	if row.Status == "rejected" {
		return already, nil
	}
	return api.ActResult{}, a.refuse(api.CodeChanged, "")
}

// dismissCall is Dismiss on a session call whose outcome is unknown or a
// failed row of a NoRetry tool (Registry.Dismiss); a row already dismissed
// is already.
func (a actor) dismissCall(reg *tools.Registry, id int64) (api.ActResult, error) {
	res, err := DismissAction(a.c.DB, reg, id)
	if err != nil {
		return api.ActResult{}, a.refusal(err)
	}
	return res, nil
}

// DismissAction is the one dismiss rule of an approval row for the owner,
// shared by inbox.act's approval dismiss and the hub's chat_action_answer
// dismiss (mobile Inbox spec §12.9): only a session call whose outcome is
// unknown or a failed row of a NoRetry tool (Registry.Dismiss); a row
// already dismissed answers
// already and writes nothing; any other row is refused changed, a missing
// one not_found (*ActionRefusal).
func DismissAction(d *db.DB, reg *tools.Registry, id int64) (api.ActResult, error) {
	row, err := d.GetAgentAction(id)
	if err != nil {
		return api.ActResult{}, err
	}
	if row == nil {
		return api.ActResult{}, &ActionRefusal{Code: api.CodeNotFound}
	}
	if row.DismissedAt != "" {
		return already, nil
	}
	stamped, err := reg.Dismiss(id)
	switch {
	case errors.Is(err, tools.ErrNotFound):
		return api.ActResult{}, &ActionRefusal{Code: api.CodeNotFound}
	case errors.Is(err, tools.ErrBadTransition):
		return api.ActResult{}, &ActionRefusal{Code: api.CodeChanged}
	case err != nil:
		return api.ActResult{}, err
	case stamped:
		return api.ActResult{}, nil
	}
	// Not stamped by this call: a concurrent Dismiss landed first (already),
	// the row is gone (not_found), or it moved on meanwhile (changed).
	if row, err = d.GetAgentAction(id); err != nil {
		return api.ActResult{}, err
	}
	switch {
	case row == nil:
		return api.ActResult{}, &ActionRefusal{Code: api.CodeNotFound}
	case row.DismissedAt != "":
		return already, nil
	}
	return api.ActResult{}, &ActionRefusal{Code: api.CodeChanged}
}
