package handlers

import (
	"bytes"
	"context"
	"encoding/json"

	"watchtower/internal/hub/actions"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// inboxActKind is the phone Inbox's one action kind (mobile Inbox spec §6):
// its params are the generated inbox.act request, and it runs through the
// daemon's tower like the Mac's own call.
const inboxActKind = "inbox_act"

// The inbox_act refusals the hub words itself (the tower words its own).
const (
	inboxPermissionsNotAllowedMsg = "This phone is not allowed to decide on proposals"
	inboxTypingNotAllowedMsg      = "This phone is not allowed to send replies"
	inboxPolicyMsg                = "The Inbox stays on your Mac"
	inboxNoTowerMsg               = "Update Watchtower on your tower to use the Inbox from the phone"
	inboxParamsMsg                = "This Inbox action could not be read"
	inboxUnknownMsg               = "Your tower did not confirm this — check on the Mac"
)

// inboxActOptions are inbox_act's kind options: an approve, a retry, a press
// or a Run Now is claimed begun before the handler (outcome_unknown, never
// run again, when the hub stops mid-call); the guarded verbs are not, so a
// redelivery reaches the tower, whose ledger answers the stored result.
func inboxActOptions() actions.KindOptions {
	return actions.KindOptions{
		Nudges: nudgeNames(inboxActKind),
		NonIdempotentFor: func(params json.RawMessage) bool {
			ok, _ := inboxfeed.ActIdempotent(params)
			return !ok
		},
	}
}

// inboxAct runs one phone Inbox write: the grant its verb needs
// (inboxfeed.ActGrant: permissions or typing), then inbox.act through the
// tower as the hub (Origin.Transport "hub": the tower admits the owner's
// gestures by these grants and refuses what stays on the Mac). ok is
// applied with the act's result; refused is failed with the tower's sentence
// and its code in result.code; unknown is outcome_unknown.
func (h *Handlers) inboxAct(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withTimeout(ctx, inboxActKind, inboxUnknownMsg, func(ctx context.Context) actions.Outcome {
		return h.applyInboxAct(ctx, r)
	})
}

func (h *Handlers) applyInboxAct(ctx context.Context, r actions.Request) actions.Outcome {
	if h.d.Policy != nil && h.d.Policy() != policy.MobileAllowed {
		return failed(reasonNotSupported, inboxPolicyMsg)
	}
	if h.d.Tower == nil {
		return failed(reasonNotSupported, inboxNoTowerMsg)
	}
	params, err := marshalParams(r.Action.Params)
	if err != nil {
		return failed(reasonInvalidParams, inboxParamsMsg)
	}
	grant, err := inboxfeed.ActGrant(params)
	if err != nil {
		return failed(reasonInvalidParams, inboxParamsMsg)
	}
	if o, ok := h.inboxGrant(r, grant); !ok {
		return o
	}
	resp := h.d.Tower.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: r.RecordName, Command: "inbox.act", Params: params},
		tower.Origin{Transport: "hub", Device: r.Device.String()})
	if resp.Status != api.StatusOK {
		return towerNotDone(resp, inboxUnknownMsg)
	}
	var result map[string]any
	if len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			// The tower did it: unknown to the phone, never a refusal to retry.
			return failed(reasonOutcomeUnknown, inboxUnknownMsg)
		}
	}
	return applied(result)
}

// towerNotDone is the outcome of a tower answer that is not ok: a refusal
// with the tower's sentence and its code in result.code, else outcome_unknown
// with unknownMsg.
func towerNotDone(resp api.Response, unknownMsg string) actions.Outcome {
	if resp.Status != api.StatusRefused {
		return failed(reasonOutcomeUnknown, unknownMsg)
	}
	if resp.Refusal == nil {
		return failed(reasonNotSupported, actions.RefusedMessage)
	}
	sentence := resp.Refusal.Sentence
	if sentence == "" {
		sentence = actions.RefusedMessage
	}
	o := failed(refusalReason(resp.Refusal.Code), sentence)
	o.Result = map[string]any{"code": string(resp.Refusal.Code)}
	return o
}

// marshalParams is the action's params as the inbox.act request, without
// HTML escaping: json.Marshal would grow each & < > of a typed value (a
// start form's text) to six bytes before the tower's size limits read it.
func marshalParams(params map[string]json.RawMessage) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(params); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// inboxGrant checks the device's grant for an inbox_act that needs one: ok
// is false with the device_not_allowed outcome when it lacks it.
func (h *Handlers) inboxGrant(r actions.Request, grant string) (actions.Outcome, bool) {
	if grant == "" {
		return actions.Outcome{}, true
	}
	d, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("inbox_act: reading the device", err, grantsUnreadableMessage), false
	}
	switch {
	case grant == "permissions" && (!linked || !d.PermissionsAllowed):
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(inboxPermissionsNotAllowedMsg, r.Device, grant)), false
	case grant == "typing" && (!linked || !d.TypingAllowed):
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(inboxTypingNotAllowedMsg, r.Device, grant)), false
	case grant == "start_sessions" && (!linked || !d.StartSessionsGranted || !d.TypingAllowed || !d.StartSessionsAllowed):
		// A Run Now with start form values: automation_run's grants.
		return failed(reasonDeviceNotAllowed, h.startNotAllowed(automationNotAllowedLead, r.Device)), false
	case grant != "permissions" && grant != "typing" && grant != "start_sessions":
		// A grant this hub does not know is never given.
		return failed(reasonDeviceNotAllowed, inboxPermissionsNotAllowedMsg), false
	}
	return actions.Outcome{}, true
}

// refusalReason is the wire reason of a tower refusal (the code itself goes
// in result.code, which the phone reads).
func refusalReason(code api.RefusalCode) string {
	switch code {
	case api.CodeNotFound:
		return reasonNotFound
	case api.CodeChanged, api.CodeArgsChanged, api.CodeReplyWaiting:
		return reasonConflict
	default: // not_permitted, unsupported: the sentence says what to do
		return reasonNotSupported
	}
}
