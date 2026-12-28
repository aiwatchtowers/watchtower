// Package notify owns the catalog of notification kinds and the rule that
// decides whether a kind is delivered to a device. The Mac app and the hub
// both evaluate the same rule; the Swift port is pinned to it by the shared
// vectors in testdata/resolve_vectors.json and testdata/catalog.json.
package notify

// Device is a place a notification can be delivered.
type Device string

const (
	DeviceMac   Device = "mac"
	DevicePhone Device = "phone"
)

// Category groups kinds on the settings screens.
type Category struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Kind is one kind of notification and its routing defaults.
type Kind struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Title    string `json:"title"`
	Caption  string `json:"caption"`

	MacCapable   bool `json:"mac_capable"`
	PhoneCapable bool `json:"phone_capable"`
	DefaultMac   bool `json:"default_mac"`
	DefaultPhone bool `json:"default_phone"`
	// LockedMac kinds always post on the Mac; only the Mac's pause silences them.
	LockedMac bool `json:"locked_mac"`
	// HubNative kinds are raised by the hub itself; the Mac never emits them
	// to the phone, so they are never pushed twice.
	HubNative bool `json:"hub_native"`
}

// Capable reports whether the kind can reach d at all.
func (k Kind) Capable(d Device) bool {
	switch d {
	case DeviceMac:
		return k.MacCapable
	case DevicePhone:
		return k.PhoneCapable
	}
	return false
}

// Default reports whether the kind goes to d when no route overrides it.
func (k Kind) Default(d Device) bool {
	switch d {
	case DeviceMac:
		return k.DefaultMac
	case DevicePhone:
		return k.DefaultPhone
	}
	return false
}

var categories = []Category{
	{ID: "agents", Title: "Agents & Workbench"},
	{ID: "meetings", Title: "Meetings"},
	{ID: "briefing", Title: "Briefing & Decisions"},
	{ID: "automations", Title: "Automations"},
	{ID: "targets", Title: "Targets"},
	{ID: "account", Title: "Account & System"},
}

// both: capable on the Mac and the phone, on for the Mac, off for the phone.
func both(id, cat, title, caption string) Kind {
	return Kind{ID: id, Category: cat, Title: title, Caption: caption,
		MacCapable: true, PhoneCapable: true, DefaultMac: true}
}

// macOnly: capable on the Mac only, on by default.
func macOnly(id, cat, title, caption string) Kind {
	return Kind{ID: id, Category: cat, Title: title, Caption: caption,
		MacCapable: true, DefaultMac: true}
}

// hub: raised by the hub; on for both devices, as before the module.
func hub(id, title, caption string) Kind {
	k := both(id, "agents", title, caption)
	k.DefaultPhone, k.HubNative = true, true
	return k
}

func locked(k Kind) Kind {
	k.LockedMac = true
	return k
}

var kinds = []Kind{
	hub("agent.ask", "Agent asks a question or opens an ask", ""),
	hub("agent.permission", "Permission needed", ""),
	hub("agent.session_stopped", "Session stopped or finished", "Stopped, finished, a goal reached or a check-in."),
	hub("agent.session_failed", "Session failed", ""),
	both("agent.target_done", "agents", "Target done", ""),
	both("agent.task_needs_you", "agents", "Task needs you", ""),
	both("agent.action_approval", "agents", "Action awaits approval", ""),
	{ID: "agent.chat_answer", Category: "agents", Title: "Chat answer ready",
		PhoneCapable: true, DefaultPhone: true, HubNative: true},
	both("meeting.reminder", "meetings", "Meeting reminder", ""),
	locked(both("meeting.still_recording", "meetings", "Meeting ended — still recording", "")),
	macOnly("meeting.call_audio_silent", "meetings", "Call audio silent", "Withdrawn when the call's audio comes back."),
	both("meeting.transcript", "meetings", "Transcript ready / failed", ""),
	both("meeting.voices_to_label", "meetings", "Voices to label", "Also needs Voice recognition in Settings → Meetings."),
	both("briefing.ready", "briefing", "Briefing ready", ""),
	both("briefing.decision", "briefing", "New decision", ""),
	both("automation.run", "automations", "Run finished", ""),
	both("automation.disabled", "automations", "Automation turned off", ""),
	both("automation.not_pushed", "automations", "Automation not pushed", ""),
	macOnly("targets.extract", "targets", "Extraction ready or failed", ""),
	both("account.plan_limit", "account", "Plan limits", ""),
	locked(both("account.purge", "account", "Data removal after revoked access", "")),
	macOnly("account.update", "account", "Update available", ""),
	macOnly("account.phone_typing", "account", "A phone asks to type on this Mac", ""),
	macOnly("account.board_config", "account", "Jira board settings changed", ""),
	macOnly("account.local_sent", "account", "Ticked data is being sent", ""),
}

var kindIndex = func() map[string]int {
	m := make(map[string]int, len(kinds))
	for i, k := range kinds {
		m[k.ID] = i
	}
	return m
}()

// Categories returns the categories in screen order. The slice is a copy.
func Categories() []Category {
	return append([]Category(nil), categories...)
}

// Kinds returns every kind in catalog order. The slice is a copy.
func Kinds() []Kind {
	return append([]Kind(nil), kinds...)
}

// Lookup returns the kind with the given id.
func Lookup(id string) (Kind, bool) {
	i, ok := kindIndex[id]
	if !ok {
		return Kind{}, false
	}
	return kinds[i], true
}
