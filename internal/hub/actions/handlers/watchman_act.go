package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// watchmanActKind is the phone's one route to Watchman's tower commands: its
// params are {command, params}, params being that command's generated request.
const watchmanActKind = "watchman_act"

// watchmanActMaxAge is the kind's window: a save the phone queued while the
// Mac was away must not override a newer choice made on the Mac. The phone
// stops waiting after the same time (Kit WatchmanSettingsModel.answerWindow).
const watchmanActMaxAge = 10 * time.Minute

// The watchman_act refusals the hub words itself (the tower words its own).
const (
	watchmanNotAllowedMsg = "This phone is not allowed to decide for Watchman"
	watchmanPolicyMsg     = "Your organization turned iPhone sync off"
	watchmanUpdateMsg     = "Update Watchtower on your tower to do this from the phone"
	watchmanParamsMsg     = "This Watchman action could not be read"
	watchmanUnknownMsg    = "Your tower did not confirm this — check on the Mac"
	// consoleRemovedMsg answers an older phone's project console taps and
	// turns: the console is gone (#3058), Watchman is talked to in a
	// session's goal chat.
	consoleRemovedMsg = "The project console was removed — talk to Watchman in a session's goal chat on your Mac"
)

// watchmanCommand is the device grant a command needs (a watchmanGrants name)
// and whether it may run again when the hub stopped before its outcome was
// stored (the tower's ledger answers the repeat).
type watchmanCommand struct {
	grant      string
	idempotent bool
}

// watchmanCommands are the only tower commands watchman_act calls.
var watchmanCommands = map[string]watchmanCommand{
	"watchman.settings_set": {grant: "permissions", idempotent: true},
	"watchman.merged":       {grant: "permissions", idempotent: true},
}

// consoleCommands are the project console's taps an older phone still sends
// (#3058): the tower no longer has them, so each answers unsupported with
// consoleRemovedMsg before any read or write.
var consoleCommands = []string{"orchestrator.undo", "orchestrator.confirm", "orchestrator.clear", "orchestrator.now_refresh"}

func watchmanActOptions() actions.KindOptions {
	return actions.KindOptions{
		MaxAge: watchmanActMaxAge,
		Nudges: nudgeNames(watchmanActKind),
		NonIdempotentFor: func(params json.RawMessage) bool {
			var p struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(params, &p) != nil {
				return true
			}
			// A console tap writes nothing: its repeat answers the same refusal.
			return !watchmanCommands[p.Command].idempotent && !slices.Contains(consoleCommands, p.Command)
		},
	}
}

// watchmanAct runs one listed command through the tower as the hub, with the
// grants the device row holds now. An applied outcome carries no result: the
// processor repeats a stored outcome without asking the handler, so a grant
// revoked since would not keep project data in it from the phone.
func (h *Handlers) watchmanAct(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withTimeout(ctx, watchmanActKind, watchmanUnknownMsg, func(ctx context.Context) actions.Outcome {
		return h.applyWatchmanAct(ctx, r)
	})
}

func (h *Handlers) applyWatchmanAct(ctx context.Context, r actions.Request) actions.Outcome {
	// Watchman is part of the workbench, which workbench_only keeps.
	if h.d.Policy != nil && !slices.Contains([]string{policy.MobileAllowed, policy.MobileWorkbenchOnly}, h.d.Policy()) {
		return failed(reasonNotSupported, watchmanPolicyMsg)
	}
	if h.d.Tower == nil {
		return failed(reasonNotSupported, watchmanUpdateMsg)
	}
	var command string
	params := r.Action.Params["params"]
	if err := json.Unmarshal(r.Action.Params["command"], &command); err != nil || command == "" || !bytes.HasPrefix(params, []byte("{")) {
		return failed(reasonInvalidParams, watchmanParamsMsg)
	}
	if slices.Contains(consoleCommands, command) {
		return failed(reasonNotSupported, consoleRemovedMsg)
	}
	row, listed := watchmanCommands[command]
	if !listed {
		return failed(reasonNotSupported, watchmanUpdateMsg)
	}
	d, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("watchman_act: reading the device", err, grantsUnreadableMessage)
	}
	grants := watchmanGrants(d)
	if !linked || !slices.Contains(grants, row.grant) {
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(watchmanNotAllowedMsg, r.Device, row.grant))
	}
	resp := h.d.Tower.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: r.RecordName, Command: command, Params: params},
		tower.Origin{Transport: "hub", Device: r.Device.String(), Grants: grants})
	if resp.Status != api.StatusOK {
		return towerNotDone(resp, watchmanUnknownMsg)
	}
	return applied(nil)
}

// watchmanGrants are d's grants a watchman_act command can need.
func watchmanGrants(d state.Device) []string {
	var grants []string
	if d.PermissionsAllowed {
		grants = append(grants, "permissions")
	}
	if d.ChatAllowed {
		grants = append(grants, "chat")
	}
	return grants
}
