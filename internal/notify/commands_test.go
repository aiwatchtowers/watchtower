package notify

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

var (
	// macSocket is the signed Desktop on the socket.
	macSocket = tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
	// socketsNotDesktop are socket callers that are not the signed Desktop:
	// an agent's process on a tower that checks signatures, and one on a
	// tower that checks none.
	socketsNotDesktop = map[string]tower.Origin{
		"unsigned peer": {Transport: "socket", Desktop: func(context.Context) error { return errors.New("not the Desktop") }},
		"no check":      {Transport: "socket"},
	}
	phoneGranted = tower.Origin{Transport: "hub", Device: "phone", Grants: []string{"permissions"}}
	// phonesDenied are the hub callers without the permissions grant.
	phonesDenied = map[string]tower.Origin{
		"phone without grants":   {Transport: "hub", Device: "phone"},
		"phone with typing only": {Transport: "hub", Device: "phone", Grants: []string{"typing"}},
	}
)

const (
	wantNoGrant    = "Couldn't change the notification settings: this iPhone is not allowed to change them."
	wantMacOnMac   = "Couldn't change this notification: Mac delivery is set on the Mac."
	wantMacSetting = "Couldn't change the notification settings: this one is set on the Mac."
	wantLocked     = "Couldn't change this notification: it is always on for the Mac."
	wantNoDevice   = "Couldn't change this notification: it can't go to that device."
	wantQuietEmpty = "Couldn't save quiet hours: the start and end are the same."
	wantEmitOrigin = "Couldn't send this notice: only Watchtower on the Mac sends notices."
	wantNotDesktop = "Couldn't change the notification settings: the owner changes them in Watchtower Desktop."
	wantNoCategory = "Couldn't change these notifications: there is no such category."
	wantEmitNoKey  = "Couldn't send this notice: it has no key."
)

type commandsFixture struct {
	tw      *tower.Tower
	d       *db.DB
	mu      sync.Mutex
	changed [][]string
}

func (f *commandsFixture) changes() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.changed)
}

func newCommandsFixture(t *testing.T, linkedPhones func() (int, bool), limited func() bool) *commandsFixture {
	t.Helper()
	d := openStore(t)
	// The daemon's pool: a handler that used the DB inside its own
	// transaction would hang here.
	d.SetMaxOpenConns(1)
	f := &commandsFixture{d: d}
	r := &tower.Registry{}
	RegisterCommands(r, linkedPhones, limited)
	f.tw = tower.New(d, tower.Options{
		Registry: r,
		Now:      func() time.Time { return storeNow },
		Changed: func(tables []string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.changed = append(f.changed, slices.Clone(tables))
		},
	})
	return f
}

func (f *commandsFixture) call(t *testing.T, o tower.Origin, command string, params any) api.Response {
	t.Helper()
	raw, err := json.Marshal(params)
	require.NoError(t, err)
	return f.tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: command, Params: raw}, o)
}

func requireRefusal(t *testing.T, resp api.Response, code api.RefusalCode, sentence string) {
	t.Helper()
	require.Equal(t, api.StatusRefused, resp.Status, string(resp.Result))
	require.NotNil(t, resp.Refusal)
	assert.Equal(t, code, resp.Refusal.Code)
	assert.Equal(t, sentence, resp.Refusal.Sentence)
}

func requireState(t *testing.T, resp api.Response) api.NotificationsState {
	t.Helper()
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	var res api.NotificationsWriteResult
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	return res.State
}

func readState(t *testing.T, f *commandsFixture, o tower.Origin) api.NotificationsState {
	t.Helper()
	resp := f.call(t, o, "notifications.get", api.NotificationsGetRequest{})
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	var st api.NotificationsState
	require.NoError(t, json.Unmarshal(resp.Result, &st))
	return st
}

func kindState(t *testing.T, st api.NotificationsState, id string) api.NotificationKindState {
	t.Helper()
	for _, k := range st.Kinds {
		if k.ID == id {
			return k
		}
	}
	t.Fatalf("kind %s is not in the state", id)
	return api.NotificationKindState{}
}

func wp(id string) api.WriteParams { return api.WriteParams{RequestID: id} }

func routeParams(id, kind, device string, on bool) api.NotificationsSetRouteRequest {
	return api.NotificationsSetRouteRequest{WriteParams: wp(id), KindID: kind, Device: device, On: on}
}

func TestGet_ReturnsCatalogEffectiveRoutesSettingsAndPhones(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, func() (int, bool) { return 2, true }, nil)
	require.NoError(t, SetRoute(context.Background(), f.d, "briefing.decision", DevicePhone, true, storeNow))

	// Reads are open: a phone without grants reads.
	st := readState(t, f, tower.Origin{Transport: "hub", Device: "phone"})
	require.Len(t, st.Categories, 6)
	assert.Equal(t, api.NotificationCategory{ID: "agents", Title: "Agents & Workbench"}, st.Categories[0])
	require.Len(t, st.Kinds, 22)
	assert.Equal(t, "agent.ask", st.Kinds[0].ID, "catalog order")

	ready := kindState(t, st, "briefing.ready")
	assert.True(t, ready.Mac)
	assert.False(t, ready.Phone)
	assert.Equal(t, api.NotificationKindState{ID: "briefing.ready", Category: "briefing", Title: "Briefing ready",
		MacCapable: true, PhoneCapable: true, DefaultMac: true, Mac: true}, ready)
	assert.True(t, kindState(t, st, "briefing.decision").Phone, "the override is the effective route")
	assert.True(t, kindState(t, st, "meeting.still_recording").LockedMac)
	assert.True(t, kindState(t, st, "agent.ask").HubNative)

	require.NotNil(t, st.LinkedPhones)
	assert.Equal(t, 2, *st.LinkedPhones)
	assert.False(t, st.PhoneLimitedToAgents)
	assert.Equal(t, api.NotificationSettings{QuietStartMin: 1320, QuietEndMin: 480, PhoneMode: "away", ReminderMinutes: 5}, st.Settings)

	// No count wired: a known 0.
	none := readState(t, newCommandsFixture(t, nil, nil), macSocket).LinkedPhones
	require.NotNil(t, none)
	assert.Zero(t, *none)
}

// TestGet_FailedPhoneCountOmitsLinkedPhones: a count that failed is not a
// 0 — the reply leaves linked_phones out, so the screens say the count is
// unknown; the writes' state carries the same.
func TestGet_FailedPhoneCountOmitsLinkedPhones(t *testing.T) {
	t.Parallel()
	var p PhoneCounter
	p.Set(func() (int, error) { return 0, errors.New("sidecar gone") })
	f := newCommandsFixture(t, p.Count, nil)

	resp := f.call(t, macSocket, "notifications.get", api.NotificationsGetRequest{})
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(resp.Result, &raw))
	assert.NotContains(t, raw, "linked_phones")
	assert.Contains(t, raw, "phone_limited_to_agents")

	p.Set(func() (int, error) { return 0, nil })
	zero := readState(t, f, macSocket).LinkedPhones
	require.NotNil(t, zero, "a working count of 0 is sent")
	assert.Zero(t, *zero)
}

func TestGet_PhoneLimitedToAgentsUnderWorkbenchOnly(t *testing.T) {
	t.Parallel()
	var scope PhoneScope
	f := newCommandsFixture(t, nil, scope.LimitedToAgents)
	assert.False(t, readState(t, f, macSocket).PhoneLimitedToAgents, "unset: the hub is off")

	scope.Set(true) // the hub runs under MobileSync workbench_only
	assert.True(t, readState(t, f, macSocket).PhoneLimitedToAgents)
	resp := f.call(t, macSocket, "notifications.set_route", routeParams("r1", "briefing.ready", "mac", false))
	assert.True(t, requireState(t, resp).PhoneLimitedToAgents, "a write answers the same state")

	scope.Set(false)
	assert.False(t, readState(t, f, macSocket).PhoneLimitedToAgents)
}

func TestSetRoute_FromPhoneNeedsGrant(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	for name, o := range phonesDenied {
		t.Run(name, func(t *testing.T) {
			resp := f.call(t, o, "notifications.set_route", routeParams("r-"+name, "briefing.ready", "phone", true))
			requireRefusal(t, resp, api.CodeNotPermitted, wantNoGrant)
			assert.Zero(t, countRows(t, f.d, "notification_routes"))
		})
	}
	st := requireState(t, f.call(t, phoneGranted, "notifications.set_route", routeParams("r1", "briefing.ready", "phone", true)))
	assert.True(t, kindState(t, st, "briefing.ready").Phone)
	r, ok := routeRow(t, f.d, "briefing.ready")
	require.True(t, ok)
	assert.Equal(t, Route{Mac: true, Phone: true}, r)
}

func TestSetRoute_FromPhoneMacDeviceRefused(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	resp := f.call(t, phoneGranted, "notifications.set_route", routeParams("r1", "briefing.ready", "mac", false))
	requireRefusal(t, resp, api.CodeNotPermitted, wantMacOnMac)
	resp = f.call(t, phoneGranted, "notifications.set_category",
		api.NotificationsSetCategoryRequest{WriteParams: wp("r2"), Category: "briefing", Device: "mac"})
	requireRefusal(t, resp, api.CodeNotPermitted, wantMacOnMac)
	assert.Zero(t, countRows(t, f.d, "notification_routes"))
}

func TestSetRoute_LockedMacRefused(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	resp := f.call(t, macSocket, "notifications.set_route", routeParams("r1", "meeting.still_recording", "mac", false))
	requireRefusal(t, resp, api.CodeUnsupported, wantLocked)
	assert.Zero(t, countRows(t, f.d, "notification_routes"))

	// The phone route of a locked kind is the owner's to change.
	st := requireState(t, f.call(t, macSocket, "notifications.set_route", routeParams("r2", "meeting.still_recording", "phone", true)))
	k := kindState(t, st, "meeting.still_recording")
	assert.True(t, k.Mac)
	assert.True(t, k.Phone)
}

func TestSetRoute_IncapableRefused(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	for name, p := range map[string]api.NotificationsSetRouteRequest{
		"phone-only kind on the Mac": routeParams("r1", "agent.chat_answer", "mac", true),
		"Mac-only kind on the phone": routeParams("r2", "targets.extract", "phone", true),
		"unknown kind":               routeParams("r3", "acme.unknown", "phone", true),
		"unknown device":             routeParams("r4", "briefing.ready", "watch", true),
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusal(t, f.call(t, macSocket, "notifications.set_route", p), api.CodeUnsupported, wantNoDevice)
		})
	}
	requireRefusal(t, f.call(t, macSocket, "notifications.set_category",
		api.NotificationsSetCategoryRequest{WriteParams: wp("c1"), Category: "acme", Device: "phone"}),
		api.CodeUnsupported, wantNoCategory)
	requireRefusal(t, f.call(t, macSocket, "notifications.set_category",
		api.NotificationsSetCategoryRequest{WriteParams: wp("c2"), Category: "briefing", Device: "watch"}),
		api.CodeUnsupported, wantNoDevice)
	assert.Zero(t, countRows(t, f.d, "notification_routes"))
}

func TestSetSettings_PhoneMayNotSetReminderOrImport(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	for name, p := range map[string]api.NotificationsSetSettingsRequest{
		"reminder": {WriteParams: wp("r1"), ReminderMinutes: ptr(10)},
		"import":   {WriteParams: wp("r2"), MarkImported: true},
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusal(t, f.call(t, phoneGranted, "notifications.set_settings", p), api.CodeNotPermitted, wantMacSetting)
		})
	}
	for name, o := range phonesDenied {
		t.Run(name, func(t *testing.T) {
			p := api.NotificationsSetSettingsRequest{WriteParams: wp("d-" + name), PausedPhone: ptr(true)}
			requireRefusal(t, f.call(t, o, "notifications.set_settings", p), api.CodeNotPermitted, wantNoGrant)
		})
	}
	assert.Zero(t, countRows(t, f.d, "notification_settings"))

	// The phone's global rules.
	st := requireState(t, f.call(t, phoneGranted, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r3"), PausedPhone: ptr(true), PhoneMode: ptr("always")}))
	assert.True(t, st.Settings.PausedPhone)
	assert.Equal(t, "always", st.Settings.PhoneMode)

	// The Mac sets the reminder and marks the import.
	st = requireState(t, f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r4"), ReminderMinutes: ptr(10), MarkImported: true}))
	assert.Equal(t, 10, st.Settings.ReminderMinutes)
	require.NotNil(t, st.Settings.ImportedAt)
	assert.Equal(t, storeNow.Format(EventTimeLayout), *st.Settings.ImportedAt)
}

func TestSetSettings_QuietEmptyRefused(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	resp := f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r1"), QuietEnabled: ptr(true), QuietStartMin: ptr(600), QuietEndMin: ptr(600)})
	requireRefusal(t, resp, api.CodeUnsupported, wantQuietEmpty)

	resp = f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r2"), ReminderMinutes: ptr(61)})
	requireRefusal(t, resp, api.CodeUnsupported, "Couldn't save the notification settings: reminder_minutes is out of range.")

	resp = f.call(t, phoneGranted, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r3"), PhoneMode: ptr("never")})
	requireRefusal(t, resp, api.CodeUnsupported, "Couldn't save the notification settings: phone_mode is out of range.")
	assert.Zero(t, countRows(t, f.d, "notification_settings"))
}

func TestSetSettings_PartialKeepsOthers(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	requireState(t, f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r1"), PausedMac: ptr(true)}))
	st := requireState(t, f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("r2"), PhoneMode: ptr("always")}))
	assert.Equal(t, api.NotificationSettings{PausedMac: true, QuietStartMin: 1320, QuietEndMin: 480,
		PhoneMode: "always", ReminderMinutes: 5}, st.Settings)
}

func TestSetCategory_OneTransaction(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	// The second meetings kind fails to write: the first must not stay.
	_, err := f.d.Exec(`CREATE TRIGGER inject_failure BEFORE INSERT ON notification_routes
		WHEN NEW.kind_id = 'meeting.still_recording' BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	require.NoError(t, err)
	resp := f.call(t, macSocket, "notifications.set_category",
		api.NotificationsSetCategoryRequest{WriteParams: wp("r1"), Category: "meetings", Device: "phone", On: true})
	assert.NotEqual(t, api.StatusOK, resp.Status)
	assert.Zero(t, countRows(t, f.d, "notification_routes"), "meeting.reminder rolled back with the failure")
	assert.Empty(t, f.changes(), "no change reported for a rollback")

	_, err = f.d.Exec(`DROP TRIGGER inject_failure`)
	require.NoError(t, err)
	st := requireState(t, f.call(t, macSocket, "notifications.set_category",
		api.NotificationsSetCategoryRequest{WriteParams: wp("r2"), Category: "meetings", Device: "mac", On: false}))
	assert.False(t, kindState(t, st, "meeting.reminder").Mac)
	assert.False(t, kindState(t, st, "meeting.call_audio_silent").Mac)
	assert.True(t, kindState(t, st, "meeting.still_recording").Mac, "a locked kind stays on for the Mac")
}

func TestReset_KeepsSettings(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	ctx := context.Background()
	require.NoError(t, SetRoute(ctx, f.d, "briefing.ready", DevicePhone, true, storeNow))
	require.NoError(t, ApplySettings(ctx, f.d, SettingsPatch{PausedPhone: ptr(true)}, storeNow))

	for name, o := range phonesDenied {
		t.Run(name, func(t *testing.T) {
			resp := f.call(t, o, "notifications.reset", api.NotificationsResetRequest{WriteParams: wp("d-" + name)})
			requireRefusal(t, resp, api.CodeNotPermitted, wantNoGrant)
		})
	}
	assert.Equal(t, 1, countRows(t, f.d, "notification_routes"))

	st := requireState(t, f.call(t, macSocket, "notifications.reset", api.NotificationsResetRequest{WriteParams: wp("r1")}))
	assert.Zero(t, countRows(t, f.d, "notification_routes"))
	assert.False(t, kindState(t, st, "briefing.ready").Phone)
	assert.True(t, st.Settings.PausedPhone, "the settings stay")
}

func emitParams(id, key, kind string) api.NotificationsEmitRequest {
	return api.NotificationsEmitRequest{WriteParams: wp(id), Key: key, KindID: kind,
		Title: "Briefing ready", Body: "acme daily", Deeplink: "tab:home"}
}

func TestEmit_SocketOnlyIdempotentAndRefusesHubNative(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	resp := f.call(t, phoneGranted, "notifications.emit", emitParams("r0", "k1", "briefing.ready"))
	requireRefusal(t, resp, api.CodeNotPermitted, wantEmitOrigin)
	assert.Zero(t, countRows(t, f.d, "notification_events"))

	requireState(t, f.call(t, macSocket, "notifications.emit", emitParams("r1", "k1", "briefing.ready")))
	requireState(t, f.call(t, macSocket, "notifications.emit", emitParams("r2", "k1", "briefing.ready")))
	assert.Equal(t, 1, countRows(t, f.d, "notification_events"), "one row per key")

	for name, p := range map[string]api.NotificationsEmitRequest{
		"hub-native":  emitParams("r3", "k3", "agent.ask"),
		"Mac-only":    emitParams("r4", "k4", "meeting.call_audio_silent"),
		"unknown":     emitParams("r5", "k5", "acme.unknown"),
		"chat answer": emitParams("r7", "k7", "agent.chat_answer"),
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusal(t, f.call(t, macSocket, "notifications.emit", p), api.CodeUnsupported,
				"Couldn't send this notice: "+p.KindID+" can't be sent to the iPhone.")
		})
	}
	requireRefusal(t, f.call(t, macSocket, "notifications.emit", emitParams("r6", "", "briefing.ready")),
		api.CodeUnsupported, wantEmitNoKey)
	assert.Equal(t, 1, countRows(t, f.d, "notification_events"))
}

func TestWrites_ReportChangedTables(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	requireRefusal(t, f.call(t, phonesDenied["phone without grants"], "notifications.set_route",
		routeParams("r0", "briefing.ready", "phone", true)), api.CodeNotPermitted, wantNoGrant)
	requireRefusal(t, f.call(t, macSocket, "notifications.set_route",
		routeParams("r1", "meeting.still_recording", "mac", false)), api.CodeUnsupported, wantLocked)
	assert.Empty(t, f.changes(), "a refusal reports no change")

	requireState(t, f.call(t, macSocket, "notifications.set_route", routeParams("r2", "briefing.ready", "phone", true)))
	requireState(t, f.call(t, macSocket, "notifications.emit", emitParams("r3", "k1", "briefing.ready")))
	assert.Equal(t, [][]string{ChangeTables, {"notification_events"}}, f.changes())
}

// The store's sentinel for a keyless event, which emit maps to a refusal.
func TestEmit_EmptyKeyIsErrEmptyKey(t *testing.T) {
	t.Parallel()
	err := Emit(context.Background(), openStore(t), Event{KindID: "briefing.ready"}, storeNow)
	assert.True(t, errors.Is(err, ErrEmptyKey), "%v", err)
}

func TestPhoneCounter_UnsetCountsZeroFailingIsUnknown(t *testing.T) {
	t.Parallel()
	var p PhoneCounter
	count := func() []any { n, ok := p.Count(); return []any{n, ok} }
	assert.Equal(t, []any{0, true}, count(), "unset: a known 0")
	p.Set(func() (int, error) { return 3, nil })
	assert.Equal(t, []any{3, true}, count())
	p.Set(func() (int, error) { return 3, errors.New("sidecar gone") })
	assert.Equal(t, []any{0, false}, count(), "a failing count is unknown")
	p.Set(nil)
	assert.Equal(t, []any{0, true}, count(), "cleared")
}

// TestCommands_SocketCallerMustBeTheDesktop: over the socket only the signed
// Desktop changes the settings or emits; any other local process (an agent
// in a workbench session) is refused, so it can neither silence the alerts
// about itself nor push its own text to the phone. Reads stay open.
func TestCommands_SocketCallerMustBeTheDesktop(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	writes := []struct {
		command string
		params  any
	}{
		{"notifications.set_route", routeParams("w1", "agent.ask", "phone", false)},
		{"notifications.set_category", api.NotificationsSetCategoryRequest{WriteParams: wp("w2"), Category: "agents", Device: "phone"}},
		{"notifications.set_settings", api.NotificationsSetSettingsRequest{WriteParams: wp("w3"), PausedPhone: ptr(true)}},
		{"notifications.reset", api.NotificationsResetRequest{WriteParams: wp("w4")}},
	}
	for name, o := range socketsNotDesktop {
		t.Run(name, func(t *testing.T) {
			for _, w := range writes {
				requireRefusal(t, f.call(t, o, w.command, w.params), api.CodeNotPermitted, wantNotDesktop)
			}
			requireRefusal(t, f.call(t, o, "notifications.emit", emitParams("e-"+name, "k1", "briefing.ready")),
				api.CodeNotPermitted, wantEmitOrigin)
			readState(t, f, o)
		})
	}
	assert.Zero(t, countRows(t, f.d, "notification_routes"))
	assert.Zero(t, countRows(t, f.d, "notification_settings"))
	assert.Zero(t, countRows(t, f.d, "notification_events"))
	assert.Empty(t, f.changes())

	for _, w := range writes {
		requireState(t, f.call(t, macSocket, w.command, w.params))
	}
	requireState(t, f.call(t, macSocket, "notifications.emit", emitParams("e1", "k1", "briefing.ready")))
	assert.Equal(t, 1, countRows(t, f.d, "notification_events"))
}

// TestEmit_OverLongFieldsRefused: each field at its cap is taken, one past it
// is refused with a sentence naming the field. The key and deeplink count
// their encoded bytes: a slash-heavy one under the cap raw but over it
// encoded is refused, and one at the cap encoded is taken.
func TestEmit_OverLongFieldsRefused(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	full := emitParams("m1", strings.Repeat("k", MaxEmitKeyBytes), "briefing.ready")
	full.Title = strings.Repeat("т", MaxEmitTitleRunes)
	full.Body = strings.Repeat("т", MaxEmitBodyRunes)
	full.Deeplink = strings.Repeat("d", MaxEmitDeeplinkBytes)
	requireState(t, f.call(t, macSocket, "notifications.emit", full))

	escaped := full
	escaped.WriteParams = wp("m2")
	escaped.Key = strings.Repeat("/", MaxEmitKeyBytes/2)
	escaped.Deeplink = "watchtower:" + strings.Repeat("/", (MaxEmitDeeplinkBytes-len("watchtower:"))/2) + "x"
	for field, v := range map[string]string{"key": escaped.Key, "deeplink": escaped.Deeplink} {
		n, err := EncodedLen(v)
		require.NoError(t, err)
		require.Equal(t, map[string]int{"key": MaxEmitKeyBytes, "deeplink": MaxEmitDeeplinkBytes}[field], n, field)
	}
	requireState(t, f.call(t, macSocket, "notifications.emit", escaped))

	for name, tc := range map[string]struct {
		edit func(*api.NotificationsEmitRequest)
		want string
	}{
		"key":      {func(p *api.NotificationsEmitRequest) { p.Key += "k" }, "its key is longer than 160 encoded bytes"},
		"title":    {func(p *api.NotificationsEmitRequest) { p.Title += "t" }, "its title is longer than 512 characters"},
		"body":     {func(p *api.NotificationsEmitRequest) { p.Body += "b" }, "its body is longer than 4096 characters"},
		"deeplink": {func(p *api.NotificationsEmitRequest) { p.Deeplink += "d" }, "its deeplink is longer than 200 encoded bytes"},
		// Under the caps raw, over them encoded ("/" and a backslash take
		// two bytes, a control character six).
		"escaped key": {func(p *api.NotificationsEmitRequest) {
			p.Key = strings.Repeat("/", MaxEmitKeyBytes/2) + "\\"
		}, "its key is longer than 160 encoded bytes"},
		"control key": {func(p *api.NotificationsEmitRequest) {
			p.Key = strings.Repeat("\x01", MaxEmitKeyBytes/6+1)
		}, "its key is longer than 160 encoded bytes"},
		"escaped deeplink": {func(p *api.NotificationsEmitRequest) {
			p.Deeplink = "watchtower:" + strings.Repeat("/", MaxEmitDeeplinkBytes/2)
		}, "its deeplink is longer than 200 encoded bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			p := full
			p.WriteParams = wp("over-" + name)
			p.Key = strings.Repeat("o", MaxEmitKeyBytes)
			tc.edit(&p)
			requireRefusal(t, f.call(t, macSocket, "notifications.emit", p), api.CodeUnsupported,
				"Couldn't send this notice: "+tc.want+".")
		})
	}
	assert.Equal(t, 2, countRows(t, f.d, "notification_events"))
}

// TestSetSettings_QuietTZIsTheMacs: the Mac stamps its IANA zone, the get
// returns it and "" clears it; a phone may not set it, and a zone this host
// cannot load (or "Local", which names the reader's zone) is refused.
func TestSetSettings_QuietTZIsTheMacs(t *testing.T) {
	t.Parallel()
	f := newCommandsFixture(t, nil, nil)
	assert.Nil(t, readState(t, f, macSocket).Settings.QuietTZ, "not stamped yet")

	requireRefusal(t, f.call(t, phoneGranted, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("p1"), QuietTZ: ptr("Europe/Kyiv")}), api.CodeNotPermitted, wantMacSetting)
	for i, tz := range []string{"Acme/Nowhere", "Local", "../etc/passwd"} {
		requireRefusal(t, f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
			WriteParams: wp("bad" + strconv.Itoa(i)), QuietTZ: ptr(tz)}), api.CodeUnsupported,
			"Couldn't save quiet hours: the Mac's time zone is not one this tower knows.")
	}
	assert.Zero(t, countRows(t, f.d, "notification_settings"))

	st := requireState(t, f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("m1"), QuietTZ: ptr("Europe/Kyiv")}))
	require.NotNil(t, st.Settings.QuietTZ)
	assert.Equal(t, "Europe/Kyiv", *st.Settings.QuietTZ)
	require.NotNil(t, readState(t, f, phoneGranted).Settings.QuietTZ, "the phone reads it")
	s, _, err := Load(context.Background(), f.d)
	require.NoError(t, err)
	assert.Equal(t, "Europe/Kyiv", s.QuietTZ)

	st = requireState(t, f.call(t, macSocket, "notifications.set_settings", api.NotificationsSetSettingsRequest{
		WriteParams: wp("m2"), QuietTZ: ptr("")}))
	assert.Nil(t, st.Settings.QuietTZ, "cleared")
}
