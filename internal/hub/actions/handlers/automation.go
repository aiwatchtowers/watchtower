package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
)

// AutomationRunHandler's messages, verbatim.
const (
	automationTimeoutMessage    = "Your tower did not finish this in time — check the automation there"
	automationUnreadableMessage = "Your tower could not read this automation — try again"
)

// automationRun is `automation_run` (ask #692; entity the automation id,
// params {workbench_id, confirmed, input}): runs a workbench automation now,
// as `automations run <id> [--input]` does, under the start-sessions grant.
// The row is read fresh: a recipe that is gone, not on this workbench or not
// runnable is refused with the reason; one without a start form already
// running is applied with that run, one with a form queues a new run with its
// values (D5). A button recipe with confirm: true runs only with confirmed
// (the owner pressed Run in the phone's confirmation or start form sheet,
// AUTO-06). applied carries {run_id, coalesced}.
func (h *Handlers) automationRun(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withLateOutcome(ctx, r, "automation_run", automationTimeoutMessage, func(context.Context) actions.Outcome {
		return h.applyAutomationRun(r)
	})
}

func (h *Handlers) applyAutomationRun(r actions.Request) actions.Outcome {
	automationID, okID := entityID(r)
	workbenchID, okWB := intParam(r, "workbench_id")
	if !okID || !okWB {
		return failed(reasonInvalidParams, "automation_run needs an automation id and a workbench_id")
	}
	confirmed := string(r.Action.Params["confirmed"]) == "true"
	device, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("automation_run: reading the device", err, grantsUnreadableMessage)
	}
	// HubSyncState.mayStartSessions: the owner's grant, typing and the
	// phone's own toggle.
	if !linked || !device.StartSessionsGranted || !device.TypingAllowed || !device.StartSessionsAllowed {
		return failed(reasonDeviceNotAllowed, h.startNotAllowed(automationNotAllowedLead, r.Device))
	}
	a, err := h.d.DB.GetAutomation(automationID)
	if errors.Is(err, db.ErrAutomationNotFound) || (err == nil && a.RemovedAt != nil) {
		return failed(reasonNotFound, "This automation no longer exists on your tower")
	}
	if err != nil {
		return writeFailed("automation_run: reading the automation", err, automationUnreadableMessage)
	}
	if a.Scope != "workbench" || a.ProjectID != workbenchID {
		return failed(reasonNotOnBoard, "That automation is not on this workbench")
	}
	// QuickRunCatalog.state: a parse error first, then an active run, then
	// runnable, a confirmed but switched-off recipe, else unconfirmed.
	schema, schemaErr := automations.ParseInputsJSON(a.InputsJSON)
	if a.ParseError != "" || schemaErr != nil {
		return failed(reasonConflict, "This automation can't be read on your tower")
	}
	input, hasInput := r.Action.Params["input"]
	if len(schema) == 0 && hasInput {
		return failed(reasonInvalidParams, a.Name+" has no start form")
	}
	// D5: a recipe with a start form queues each press with its own values,
	// never answering with the run already active.
	if len(schema) == 0 {
		active, err := h.activeRun(a.ID)
		if err != nil {
			return writeFailed("automation_run: reading its runs", err, automationUnreadableMessage)
		}
		if active != 0 {
			return applied(map[string]any{"run_id": active, "coalesced": true})
		}
	}
	confirmedHash := a.ConfirmedHash != "" && a.ConfirmedHash == a.ApprovalHash
	switch {
	case confirmedHash && !a.Enabled:
		return failed(reasonConflict, "This automation is turned off on your tower")
	case !confirmedHash:
		return failed(reasonConflict, "Confirm this automation on your tower first")
	case asksFirst(a) && !confirmed:
		return failed(reasonConflict, "This automation asks before it runs — confirm it on the phone")
	}
	inputJSON, refusal := runInput(a, schema, input)
	if refusal != nil {
		return *refusal
	}
	trigger := db.TriggerManual
	if a.TriggerKind == "button" {
		trigger = db.TriggerButton
	}
	runID, coalesced, err := h.d.DB.EnqueueAutomationRun(db.EnqueueRequest{
		AutomationID: a.ID, Trigger: trigger, Now: h.d.Clock(), InputJSON: inputJSON,
	})
	if err != nil {
		return writeFailed("automation_run: queueing the run", err, "Your tower could not start this automation — try again")
	}
	h.wake()
	return applied(map[string]any{"run_id": runID, "coalesced": coalesced})
}

// runInput is the input_json a run of a is queued with (nil for a recipe
// without a form), from the phone's `input` param (nil when absent), checked
// by the same validator as `automations run --input`. Values the form no
// longer takes (a phone that was offline while the recipe changed) are
// refused with the validator's message. No values at all on a form whose
// required field has no default means a phone that predates the form
// (D12): it is asked to update.
func runInput(a *db.Automation, schema []automations.InputField, input json.RawMessage) (*string, *actions.Outcome) {
	if len(schema) == 0 {
		return nil, nil
	}
	values, err := automations.ValidateInput(schema, input)
	var missing *automations.MissingInputError
	switch {
	case errors.As(err, &missing) && input == nil:
		out := failed(reasonConflict, automations.MsgStartFormNeededOnPhone)
		return nil, &out
	case errors.As(err, &missing):
		out := failed(reasonInvalidParams, a.Name+" "+err.Error())
		return nil, &out
	case err != nil:
		out := failed(reasonInvalidParams, err.Error())
		return nil, &out
	}
	s := automations.InputValuesJSON(values)
	return &s, nil
}

// activeRun is the automation's newest queued, running or waiting run; 0
// when none.
func (h *Handlers) activeRun(automationID int64) (int64, error) {
	var id sql.NullInt64
	err := h.d.DB.QueryRow(`SELECT MAX(id) FROM automation_runs
		WHERE automation_id = ? AND status IN ('queued','running','waiting')`, automationID).Scan(&id)
	return id.Int64, err
}

// asksFirst: a button recipe whose trigger says confirm: true.
func asksFirst(a *db.Automation) bool {
	if a.TriggerKind != "button" {
		return false
	}
	var spec struct {
		Button struct {
			Confirm bool `json:"confirm"`
		} `json:"button"`
	}
	return json.Unmarshal([]byte(a.TriggerSpec), &spec) == nil && spec.Button.Confirm
}
