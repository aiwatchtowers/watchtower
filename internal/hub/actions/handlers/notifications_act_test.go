package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	notifyrules "watchtower/internal/notify"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

const (
	notificationsRequest1 = "00000000-0000-4000-8000-000000000301"
	notificationsRequest2 = "00000000-0000-4000-8000-000000000302"
)

// newNotificationsEnv is an env over the real notification commands.
func newNotificationsEnv(t *testing.T) *env {
	t.Helper()
	return newInboxEnv(t, func(_ *db.DB, r *tower.Registry) { notifyrules.RegisterCommands(r, nil, nil) })
}

func (e *env) notificationsAct(params map[string]any) actions.Outcome {
	e.t.Helper()
	return e.h.notificationsAct(context.Background(), e.request(notificationsActKind, nil, params))
}

// phoneRoute is the notifications_act params of a set_route of kindID on
// device.
func phoneRoute(requestID, kindID, device string, on bool) map[string]any {
	return map[string]any{"command": "notifications.set_route", "params": api.NotificationsSetRouteRequest{
		WriteParams: api.WriteParams{RequestID: requestID}, KindID: kindID, Device: device, On: on,
	}}
}

// route reads kindID's stored override; ok is false without one.
func (e *env) route(kindID string) (mac, phone, ok bool) {
	e.t.Helper()
	err := e.db.QueryRow(`SELECT mac, phone FROM notification_routes WHERE kind_id = ?`, kindID).Scan(&mac, &phone)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return mac, phone, true
}

// wantNoNotificationWrite checks that nothing reached the settings or the
// tower's ledger.
func (e *env) wantNoNotificationWrite() {
	e.t.Helper()
	if n := e.count(`SELECT COUNT(*) FROM notification_routes`) + e.count(`SELECT COUNT(*) FROM notification_settings`); n != 0 {
		e.t.Fatalf("%d settings rows written, want none", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM tower_requests`); n != 0 {
		e.t.Fatalf("%d tower requests, want none", n)
	}
}

func TestNotificationsAct_SetRouteWithGrant(t *testing.T) {
	e := newNotificationsEnv(t)
	e.linkGrants(false, true)
	out := e.notificationsAct(phoneRoute(notificationsRequest1, "briefing.ready", "phone", true))
	wantOutcome(t, out, wire.StatusApplied, "")
	if len(out.Result) != 0 {
		t.Fatalf("result %v, want none", out.Result)
	}
	if mac, phone, ok := e.route("briefing.ready"); !ok || !phone || !mac {
		t.Fatalf("briefing.ready route mac=%v phone=%v (stored %v), want the phone on and the Mac's default kept", mac, phone, ok)
	}

	// The global rules go through the same kind.
	paused := true
	out = e.notificationsAct(map[string]any{"command": "notifications.set_settings", "params": api.NotificationsSetSettingsRequest{
		WriteParams: api.WriteParams{RequestID: notificationsRequest2}, PausedPhone: &paused,
	}})
	wantOutcome(t, out, wire.StatusApplied, "")
	s, _, err := notifyrules.Load(context.Background(), e.db)
	if err != nil {
		t.Fatal(err)
	}
	if !s.PausedPhone {
		t.Fatal("the phone's pause was not stored")
	}
}

func TestNotificationsAct_NoGrantRefused(t *testing.T) {
	for _, tc := range []struct {
		name         string
		link, server bool
	}{{"not allowed", true, false}, {"not linked", false, false}, {"server hub", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newNotificationsEnv(t)
			e.h.d.ServerHost = tc.server
			if tc.link {
				e.linkGrants(true, false)
			}
			out := e.notificationsAct(phoneRoute(notificationsRequest1, "briefing.ready", "phone", true))
			wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
			want := "This iPhone is not allowed to change notification settings"
			if tc.server {
				want += serverAllowSteps(e.device, "permissions")
			}
			wantMessage(t, out, want)
			e.wantNoNotificationWrite()
		})
	}
}

// notifications.reset is the Mac's (the phone has no Reset): the hub does not
// list it, nor any other command, and answers before reading the device.
func TestNotificationsAct_ResetNotListed(t *testing.T) {
	for _, command := range []string{"notifications.reset", "notifications.emit", "notifications.get", "watchman.settings_set"} {
		t.Run(command, func(t *testing.T) {
			e := newNotificationsEnv(t)
			e.linkGrants(true, true)
			out := e.notificationsAct(map[string]any{"command": command, "params": map[string]any{"request_id": notificationsRequest1}})
			wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
			wantMessage(t, out, "Update Watchtower on your tower to do this from the phone")
			e.wantNoNotificationWrite()
		})
	}
}

// The tower words the refusals that are its own: the phone may not change
// Mac delivery, nor the Mac-only settings.
func TestNotificationsAct_MacDeviceRefusedByTower(t *testing.T) {
	e := newNotificationsEnv(t)
	e.linkGrants(false, true)
	out := e.notificationsAct(phoneRoute(notificationsRequest1, "briefing.ready", "mac", false))
	wantOutcome(t, out, wire.StatusFailed, refusalReason(api.CodeNotPermitted))
	wantMessage(t, out, "Couldn't change this notification: Mac delivery is set on the Mac.")
	if out.Result["code"] != string(api.CodeNotPermitted) {
		t.Fatalf("result %v", out.Result)
	}
	if _, _, ok := e.route("briefing.ready"); ok {
		t.Fatal("a Mac route was written from the phone")
	}

	minutes := 10
	out = e.notificationsAct(map[string]any{"command": "notifications.set_settings", "params": api.NotificationsSetSettingsRequest{
		WriteParams: api.WriteParams{RequestID: notificationsRequest2}, ReminderMinutes: &minutes,
	}})
	wantOutcome(t, out, wire.StatusFailed, refusalReason(api.CodeNotPermitted))
	wantMessage(t, out, "Couldn't change the notification settings: this one is set on the Mac.")
}

// Unreadable params and a policy that is off are the hub's own refusals; the
// listed commands are idempotent and the kind nudges the settings slice.
func TestNotificationsAct_ParamsPolicyAndOptions(t *testing.T) {
	e := newNotificationsEnv(t)
	e.linkGrants(false, true)
	for _, params := range []map[string]any{
		{"command": "notifications.set_route"},
		{"command": "", "params": map[string]any{}},
		{"command": "notifications.set_route", "params": "on"},
	} {
		out := e.notificationsAct(params)
		wantOutcome(t, out, wire.StatusFailed, reasonInvalidParams)
	}
	e.h.d.Policy = func() string { return policy.MobileOff }
	out := e.notificationsAct(phoneRoute(notificationsRequest1, "briefing.ready", "phone", true))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	e.wantNoNotificationWrite()
	e.h.d.Policy = func() string { return policy.MobileWorkbenchOnly }
	out = e.notificationsAct(phoneRoute(notificationsRequest1, "briefing.ready", "phone", true))
	wantOutcome(t, out, wire.StatusApplied, "")

	o := notificationsActOptions()
	if o.MaxAge != watchmanActMaxAge {
		t.Fatalf("max age %s", o.MaxAge)
	}
	for _, command := range []string{"notifications.set_route", "notifications.set_category", "notifications.set_settings"} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		if o.NonIdempotentFor(raw) {
			t.Errorf("%s is not idempotent", command)
		}
	}
	if len(NudgeTable[notificationsActKind]) != 1 || NudgeTable[notificationsActKind][0] != slices.KindNotificationSettings {
		t.Fatalf("nudge %v", NudgeTable[notificationsActKind])
	}
}
