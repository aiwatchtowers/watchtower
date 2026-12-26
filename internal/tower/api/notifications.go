package api

// The notification settings (internal/notify/commands.go): one read, a watch,
// the owner's writes and the Mac's emit into the notification outbox.

// NotificationsGetRequest reads the notification settings
// (notifications.get).
type NotificationsGetRequest struct{}

// NotificationsState is the catalog with every kind's effective route, the
// global rules and what the phone side looks like now.
type NotificationsState struct {
	Categories []NotificationCategory  `json:"categories"`
	Kinds      []NotificationKindState `json:"kinds"`
	Settings   NotificationSettings    `json:"settings"`
	// LinkedPhones is the number of phones linked to the hub; 0 when the hub
	// is off, absent when the hub could not count them.
	LinkedPhones *int `json:"linked_phones,omitempty"`
	// PhoneLimitedToAgents is true while MobileSync is workbench_only: the
	// phone gets only kinds of category agents. False when the hub is off.
	PhoneLimitedToAgents bool `json:"phone_limited_to_agents"`
}

// NotificationCategory groups kinds on the settings screens.
type NotificationCategory struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// NotificationKindState is one kind of the catalog and its effective route
// (Mac, Phone): its override when there is one, else its defaults.
type NotificationKindState struct {
	ID           string `json:"id"`
	Category     string `json:"category"`
	Title        string `json:"title"`
	Caption      string `json:"caption"`
	MacCapable   bool   `json:"mac_capable"`
	PhoneCapable bool   `json:"phone_capable"`
	// LockedMac kinds always post on the Mac; only the Mac's pause silences
	// them.
	LockedMac bool `json:"locked_mac"`
	// HubNative kinds are raised by the hub itself, never emitted by the Mac.
	HubNative    bool `json:"hub_native"`
	DefaultMac   bool `json:"default_mac"`
	DefaultPhone bool `json:"default_phone"`
	Mac          bool `json:"mac"`
	Phone        bool `json:"phone"`
}

// NotificationSettings are the global notification rules.
type NotificationSettings struct {
	PausedMac    bool `json:"paused_mac"`
	PausedPhone  bool `json:"paused_phone"`
	QuietEnabled bool `json:"quiet_enabled"`
	// QuietStartMin and QuietEndMin are minutes of the Mac's local day,
	// 0…1439; the window is [start, end) and wraps past midnight.
	QuietStartMin int `json:"quiet_start_min"`
	QuietEndMin   int `json:"quiet_end_min"`
	// PhoneMode is "away" or "always".
	PhoneMode       string `json:"phone_mode"`
	ReminderMinutes int    `json:"reminder_minutes"`
	// ImportedAt is when the Mac imported its pre-module preferences (UTC,
	// millisecond precision); missing until then.
	ImportedAt *string `json:"imported_at,omitempty"`
	// QuietTZ is the Mac's IANA time zone the hub reads the quiet hours in;
	// missing until the Mac stamps it (the hub's local time).
	QuietTZ *string `json:"quiet_tz,omitempty"`
}

// NotificationsSetRouteRequest turns one kind on or off for one device
// (notifications.set_route). Device is "mac" or "phone".
type NotificationsSetRouteRequest struct {
	WriteParams
	KindID string `json:"kind_id"`
	Device string `json:"device"`
	On     bool   `json:"on"`
}

// NotificationsSetCategoryRequest turns every capable, unlocked kind of a
// category on or off for one device, in one transaction
// (notifications.set_category).
type NotificationsSetCategoryRequest struct {
	WriteParams
	Category string `json:"category"`
	Device   string `json:"device"`
	On       bool   `json:"on"`
}

// NotificationsSetSettingsRequest changes the global rules
// (notifications.set_settings); a missing field is left as it is.
// ReminderMinutes, QuietTZ and MarkImported are the Mac's only.
type NotificationsSetSettingsRequest struct {
	WriteParams
	PausedMac       *bool   `json:"paused_mac,omitempty"`
	PausedPhone     *bool   `json:"paused_phone,omitempty"`
	QuietEnabled    *bool   `json:"quiet_enabled,omitempty"`
	QuietStartMin   *int    `json:"quiet_start_min,omitempty"`
	QuietEndMin     *int    `json:"quiet_end_min,omitempty"`
	PhoneMode       *string `json:"phone_mode,omitempty"`
	ReminderMinutes *int    `json:"reminder_minutes,omitempty"`
	// QuietTZ stamps the Mac's IANA time zone for quiet hours ("" clears
	// it). The Mac's only.
	QuietTZ *string `json:"quiet_tz,omitempty"`
	// MarkImported records that the Mac imported its pre-module
	// preferences.
	MarkImported bool `json:"mark_imported,omitempty"`
}

// NotificationsResetRequest deletes every route override; the settings stay
// (notifications.reset).
type NotificationsResetRequest struct {
	WriteParams
}

// NotificationsEmitRequest adds a notice to the outbox the hub pushes from
// (notifications.emit, the Mac's socket only). Key is the notice's
// idempotency key: a repeat of it is a no-op.
type NotificationsEmitRequest struct {
	WriteParams
	Key      string `json:"key"`
	KindID   string `json:"kind_id"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Deeplink string `json:"deeplink"`
}

// NotificationsWriteResult answers every notifications.* write with the state
// after it.
type NotificationsWriteResult struct {
	State NotificationsState `json:"state"`
}
