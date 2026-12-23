package notify

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// permissionsGrant is the hub grant every settings write needs from a phone:
// the routes and rules are the owner's shared settings, as Watchman's are.
const permissionsGrant = "permissions"

// ChangeTables are the tables the settings live in: notifications.get and
// notifications.watch re-read on them, and the settings writes report them.
var ChangeTables = []string{"notification_routes", "notification_settings"}

// outboxTables is what notifications.emit changes.
var outboxTables = []string{"notification_events"}

const (
	sentenceNotAllowed  = "Couldn't change the notification settings: this iPhone is not allowed to change them."
	sentenceNotDesktop  = "Couldn't change the notification settings: the owner changes them in Watchtower Desktop."
	sentenceMacDelivery = "Couldn't change this notification: Mac delivery is set on the Mac."
	sentenceMacSetting  = "Couldn't change the notification settings: this one is set on the Mac."
	sentenceLockedMac   = "Couldn't change this notification: it is always on for the Mac."
	sentenceNoDevice    = "Couldn't change this notification: it can't go to that device."
	sentenceNoCategory  = "Couldn't change these notifications: there is no such category."
	sentenceEmitNoKey   = "Couldn't send this notice: it has no key."
	sentenceQuietEmpty  = "Couldn't save quiet hours: the start and end are the same."
	sentenceQuietTZ     = "Couldn't save quiet hours: the Mac's time zone is not one this tower knows."
	sentenceEmitOrigin  = "Couldn't send this notice: only Watchtower on the Mac sends notices."
)

// The longest fields notifications.emit takes. The key (twice: the record's
// id ask_alert-ntc-<key> and the payload's ntc-<key>) and the deeplink go into
// a push unclipped, so their caps count the bytes as the push encodes them
// (wire.Marshal: "/", `"` and `\` take two, a control character up to six):
// with them at their caps the push still fits its 1 KiB frame
// (TestNoticePush_MaxEmitFieldsFit in the ask_alert source). The title and
// body are clipped for the push, and their caps only keep the outbox row
// bounded.
const (
	MaxEmitKeyBytes      = 160
	MaxEmitDeeplinkBytes = 200
	MaxEmitTitleRunes    = 512
	MaxEmitBodyRunes     = 4096
)

// commands are the handlers' call-time dependencies.
type commands struct {
	linkedPhones    func() (int, bool)
	limitedToAgents func() bool
}

// RegisterCommands registers notifications.get, notifications.watch, the
// settings writes and notifications.emit. linkedPhones counts the phones
// linked to the hub (and says whether the count is known) and limited reports
// whether the phone gets only agent kinds (MobileSync workbench_only); both
// are read at each call, and nil reads as a known 0 and false (the hub is
// off).
func RegisterCommands(r *tower.Registry, linkedPhones func() (int, bool), limited func() bool) {
	c := commands{linkedPhones: linkedPhones, limitedToAgents: limited}
	tower.Register(r, "notifications.get", c.get, tower.Spec{Read: true, ChangeTables: ChangeTables})
	tower.Register(r, "notifications.watch", func(context.Context, *tower.Ctx, api.WatchRequest) (api.WatchResponse, error) {
		return api.WatchResponse{}, nil
	}, tower.Spec{Watch: true, ChangeTables: ChangeTables})
	write := tower.Spec{Idempotent: true, Grant: permissionsGrant, ChangeTables: ChangeTables}
	tower.Register(r, "notifications.set_route", c.setRoute, write)
	tower.Register(r, "notifications.set_category", c.setCategory, write)
	tower.Register(r, "notifications.set_settings", c.setSettings, write)
	tower.Register(r, "notifications.reset", c.reset, write)
	tower.Register(r, "notifications.emit", c.emit, tower.Spec{Idempotent: true, ChangeTables: outboxTables})
}

// State reads the catalog with every kind's effective route and the settings.
// A nil linkedPhones (the count failed) leaves linked_phones out of the reply.
func State(ctx context.Context, q db.Querier, linkedPhones *int, limitedToAgents bool) (api.NotificationsState, error) {
	s, routes, err := Load(ctx, q)
	if err != nil {
		return api.NotificationsState{}, err
	}
	st := api.NotificationsState{
		Categories:           make([]api.NotificationCategory, 0, len(categories)),
		Kinds:                make([]api.NotificationKindState, 0, len(kinds)),
		LinkedPhones:         linkedPhones,
		PhoneLimitedToAgents: limitedToAgents,
		Settings: api.NotificationSettings{
			PausedMac: s.PausedMac, PausedPhone: s.PausedPhone, QuietEnabled: s.QuietEnabled,
			QuietStartMin: s.QuietStartMin, QuietEndMin: s.QuietEndMin,
			PhoneMode: s.PhoneMode, ReminderMinutes: s.ReminderMinutes,
		},
	}
	if s.ImportedAt != nil {
		at := formatTime(*s.ImportedAt)
		st.Settings.ImportedAt = &at
	}
	if s.QuietTZ != "" {
		tz := s.QuietTZ
		st.Settings.QuietTZ = &tz
	}
	for _, c := range categories {
		st.Categories = append(st.Categories, api.NotificationCategory{ID: c.ID, Title: c.Title})
	}
	for _, k := range kinds {
		r := Effective(k, routes)
		st.Kinds = append(st.Kinds, api.NotificationKindState{
			ID: k.ID, Category: k.Category, Title: k.Title, Caption: k.Caption,
			MacCapable: k.MacCapable, PhoneCapable: k.PhoneCapable, LockedMac: k.LockedMac, HubNative: k.HubNative,
			DefaultMac: k.DefaultMac, DefaultPhone: k.DefaultPhone, Mac: r.Mac, Phone: r.Phone,
		})
	}
	return st, nil
}

// phones is the phone facts for a reply: the linked phones (nil when the
// count failed) and the agents-only scope.
func (c commands) phones() (*int, bool) {
	n, ok := 0, true
	if c.linkedPhones != nil {
		n, ok = c.linkedPhones()
	}
	var count *int
	if ok {
		count = &n
	}
	limited := false
	if c.limitedToAgents != nil {
		limited = c.limitedToAgents()
	}
	return count, limited
}

func (c commands) state(ctx context.Context, q db.Querier) (api.NotificationsState, error) {
	n, limited := c.phones()
	return State(ctx, q, n, limited)
}

func (c commands) get(ctx context.Context, tc *tower.Ctx, _ api.NotificationsGetRequest) (api.NotificationsState, error) {
	return c.state(ctx, tc.DB)
}

// write runs fn and reads the state after it in one write transaction.
func (c commands) write(ctx context.Context, tc *tower.Ctx, fn func(tx *sql.Tx) error) (api.NotificationsWriteResult, error) {
	// Counted before the transaction: the hub's count is not a database read
	// to hold the write lock for.
	n, limited := c.phones()
	res, err := tc.Write(ctx, func(tx *sql.Tx) (any, error) {
		if err := fn(tx); err != nil {
			return nil, err
		}
		st, err := State(ctx, tx, n, limited)
		if err != nil {
			return nil, err
		}
		return api.NotificationsWriteResult{State: st}, nil
	})
	if err != nil {
		return api.NotificationsWriteResult{}, err
	}
	return res.(api.NotificationsWriteResult), nil
}

// fromHub reports whether the caller is a phone through the hub.
func fromHub(o tower.Origin) bool { return o.Transport == "hub" }

// fromDesktop reports whether the caller is the signed Watchtower Desktop on
// the socket (Origin.Desktop, the peer's code-signature check).
func fromDesktop(ctx context.Context, o tower.Origin) bool {
	return !fromHub(o) && o.Desktop != nil && o.Desktop(ctx) == nil
}

// ownerAllowed admits the owner: his phone with the permissions grant, or the
// signed Desktop on the socket. Any other socket caller (an agent's process)
// is refused, so it cannot silence the alerts about itself.
func ownerAllowed(ctx context.Context, o tower.Origin) error {
	if fromHub(o) {
		if slices.Contains(o.Grants, permissionsGrant) {
			return nil
		}
		return tower.Refuse(api.CodeNotPermitted, sentenceNotAllowed)
	}
	if fromDesktop(ctx, o) {
		return nil
	}
	return tower.Refuse(api.CodeNotPermitted, sentenceNotDesktop)
}

// routeTarget checks who may change device's routes: a phone needs the grant
// and sets the phone only. An unknown device is unsupported.
func routeTarget(ctx context.Context, o tower.Origin, device string) (Device, error) {
	if err := ownerAllowed(ctx, o); err != nil {
		return "", err
	}
	d := Device(device)
	if d != DeviceMac && d != DevicePhone {
		return "", tower.Refuse(api.CodeUnsupported, sentenceNoDevice)
	}
	if fromHub(o) && d == DeviceMac {
		return "", tower.Refuse(api.CodeNotPermitted, sentenceMacDelivery)
	}
	return d, nil
}

func (c commands) setRoute(ctx context.Context, tc *tower.Ctx, req api.NotificationsSetRouteRequest) (api.NotificationsWriteResult, error) {
	d, err := routeTarget(ctx, tc.Origin, req.Device)
	if err != nil {
		return api.NotificationsWriteResult{}, err
	}
	k, ok := Lookup(req.KindID)
	switch {
	case ok && d == DeviceMac && k.LockedMac:
		// The store writes it; the screens never offer it.
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeUnsupported, sentenceLockedMac)
	case !ok || !k.Capable(d):
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeUnsupported, sentenceNoDevice)
	}
	return c.write(ctx, tc, func(tx *sql.Tx) error {
		return setRoute(ctx, tx, k, d, req.On, tc.Now())
	})
}

func (c commands) setCategory(ctx context.Context, tc *tower.Ctx, req api.NotificationsSetCategoryRequest) (api.NotificationsWriteResult, error) {
	d, err := routeTarget(ctx, tc.Origin, req.Device)
	if err != nil {
		return api.NotificationsWriteResult{}, err
	}
	if !knownCategory(req.Category) {
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeUnsupported, sentenceNoCategory)
	}
	return c.write(ctx, tc, func(tx *sql.Tx) error {
		return SetCategory(ctx, tx, req.Category, d, req.On, tc.Now())
	})
}

func (c commands) setSettings(ctx context.Context, tc *tower.Ctx, req api.NotificationsSetSettingsRequest) (api.NotificationsWriteResult, error) {
	if err := ownerAllowed(ctx, tc.Origin); err != nil {
		return api.NotificationsWriteResult{}, err
	}
	if fromHub(tc.Origin) && (req.ReminderMinutes != nil || req.QuietTZ != nil || req.MarkImported) {
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeNotPermitted, sentenceMacSetting)
	}
	p := SettingsPatch{
		PausedMac: req.PausedMac, PausedPhone: req.PausedPhone, QuietEnabled: req.QuietEnabled,
		QuietStartMin: req.QuietStartMin, QuietEndMin: req.QuietEndMin, PhoneMode: req.PhoneMode,
		ReminderMinutes: req.ReminderMinutes, QuietTZ: req.QuietTZ, MarkImported: req.MarkImported,
	}
	return c.write(ctx, tc, func(tx *sql.Tx) error {
		err := ApplySettings(ctx, tx, p, tc.Now())
		var outOfRange ErrOutOfRange
		switch {
		case errors.Is(err, ErrQuietEmpty):
			return tower.Refuse(api.CodeUnsupported, sentenceQuietEmpty)
		case errors.As(err, &outOfRange) && outOfRange.Field == "quiet_tz":
			return tower.Refuse(api.CodeUnsupported, sentenceQuietTZ)
		case errors.As(err, &outOfRange):
			return tower.Refuse(api.CodeUnsupported,
				"Couldn't save the notification settings: "+outOfRange.Field+" is out of range.")
		}
		return err
	})
}

func (c commands) reset(ctx context.Context, tc *tower.Ctx, _ api.NotificationsResetRequest) (api.NotificationsWriteResult, error) {
	if err := ownerAllowed(ctx, tc.Origin); err != nil {
		return api.NotificationsWriteResult{}, err
	}
	return c.write(ctx, tc, func(tx *sql.Tx) error { return Reset(ctx, tx) })
}

// emit adds a notice of the Mac's to the outbox. Only the signed Desktop on
// the socket emits; a hub-native kind is the hub's own, so emitting it would
// push it twice.
func (c commands) emit(ctx context.Context, tc *tower.Ctx, req api.NotificationsEmitRequest) (api.NotificationsWriteResult, error) {
	if !fromDesktop(ctx, tc.Origin) {
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeNotPermitted, sentenceEmitOrigin)
	}
	if k, ok := Lookup(req.KindID); !ok || !k.PhoneCapable || k.HubNative {
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeUnsupported,
			"Couldn't send this notice: "+req.KindID+" can't be sent to the iPhone.")
	}
	if req.Key == "" {
		return api.NotificationsWriteResult{}, tower.Refuse(api.CodeUnsupported, sentenceEmitNoKey)
	}
	if err := emitFieldsFit(req); err != nil {
		return api.NotificationsWriteResult{}, err
	}
	return c.write(ctx, tc, func(tx *sql.Tx) error {
		err := Emit(ctx, tx, Event{Key: req.Key, KindID: req.KindID, Title: req.Title, Body: req.Body, Deeplink: req.Deeplink}, tc.Now())
		if errors.Is(err, ErrEmptyKey) {
			return tower.Refuse(api.CodeUnsupported, sentenceEmitNoKey)
		}
		return err
	})
}

// emitFieldsFit refuses a field over its cap, naming the field.
func emitFieldsFit(req api.NotificationsEmitRequest) error {
	key, err := EncodedLen(req.Key)
	if err != nil {
		return err
	}
	deeplink, err := EncodedLen(req.Deeplink)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name  string
		n, at int
		unit  string
	}{
		{"key", key, MaxEmitKeyBytes, "encoded bytes"},
		{"title", utf8.RuneCountInString(req.Title), MaxEmitTitleRunes, "characters"},
		{"body", utf8.RuneCountInString(req.Body), MaxEmitBodyRunes, "characters"},
		{"deeplink", deeplink, MaxEmitDeeplinkBytes, "encoded bytes"},
	} {
		if f.n > f.at {
			return tower.Refuse(api.CodeUnsupported, "Couldn't send this notice: its "+f.name+
				" is longer than "+strconv.Itoa(f.at)+" "+f.unit+".")
		}
	}
	return nil
}

// EncodedLen is s's length in bytes as a push writes it (wire.Marshal), the
// quotes left out: what MaxEmitKeyBytes and MaxEmitDeeplinkBytes cap.
func EncodedLen(s string) (int, error) {
	b, err := wire.Marshal(s)
	if err != nil {
		return 0, err
	}
	return len(b) - 2, nil
}
