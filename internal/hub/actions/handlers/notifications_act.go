package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"

	"watchtower/internal/hub/actions"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// notificationsActKind is the phone's route to the notification settings
// writes: its params are {command, params}, params being that command's
// generated request (the watchman_act pattern).
const notificationsActKind = "notifications_act"

// The notifications_act refusals the hub words itself (the tower words its
// own: Mac delivery, a Mac-only setting, an empty quiet window).
const (
	notificationsNotAllowedMsg = "This iPhone is not allowed to change notification settings"
	notificationsParamsMsg     = "This notification setting could not be read"
)

// notificationsCommands are the only tower commands notifications_act calls,
// each with the device grant it needs; all are idempotent (the tower's
// ledger answers a repeat). notifications.reset is the Mac's: the phone has
// no Reset.
var notificationsCommands = map[string]string{
	"notifications.set_route":    "permissions",
	"notifications.set_category": "permissions",
	"notifications.set_settings": "permissions",
}

// notificationsActOptions: the window is watchman_act's, so a change the
// phone queued while the Mac was away never overrides a newer one made on
// the Mac. A listed command is idempotent; anything else is not (it is
// refused before any write anyway).
func notificationsActOptions() actions.KindOptions {
	return actions.KindOptions{
		MaxAge: watchmanActMaxAge,
		Nudges: nudgeNames(notificationsActKind),
		NonIdempotentFor: func(params json.RawMessage) bool {
			var p struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(params, &p) != nil {
				return true
			}
			_, listed := notificationsCommands[p.Command]
			return !listed
		},
	}
}

// notificationsAct runs one listed command through the tower as the hub,
// with the grants the device row holds now. The tower checks the grant again
// and keeps the phone to its own routes and the global rules. An applied
// outcome carries no result: the notification_settings slice follows.
func (h *Handlers) notificationsAct(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withTimeout(ctx, notificationsActKind, watchmanUnknownMsg, func(ctx context.Context) actions.Outcome {
		return h.applyNotificationsAct(ctx, r)
	})
}

func (h *Handlers) applyNotificationsAct(ctx context.Context, r actions.Request) actions.Outcome {
	// The phone's own alerts: published under both modes.
	if h.d.Policy != nil && !slices.Contains([]string{policy.MobileAllowed, policy.MobileWorkbenchOnly}, h.d.Policy()) {
		return failed(reasonNotSupported, watchmanPolicyMsg)
	}
	if h.d.Tower == nil {
		return failed(reasonNotSupported, watchmanUpdateMsg)
	}
	var command string
	params := r.Action.Params["params"]
	if err := json.Unmarshal(r.Action.Params["command"], &command); err != nil || command == "" || !bytes.HasPrefix(params, []byte("{")) {
		return failed(reasonInvalidParams, notificationsParamsMsg)
	}
	grant, listed := notificationsCommands[command]
	if !listed {
		return failed(reasonNotSupported, watchmanUpdateMsg)
	}
	d, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("notifications_act: reading the device", err, grantsUnreadableMessage)
	}
	grants := watchmanGrants(d)
	if !linked || !slices.Contains(grants, grant) {
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(notificationsNotAllowedMsg, r.Device, grant))
	}
	resp := h.d.Tower.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: r.RecordName, Command: command, Params: params},
		tower.Origin{Transport: "hub", Device: r.Device.String(), Grants: grants})
	if resp.Status != api.StatusOK {
		return towerNotDone(resp, watchmanUnknownMsg)
	}
	return applied(nil)
}
