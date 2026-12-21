package notify

import "time"

// Phone modes: when the phone gets its notifications. The away rule is applied
// by the hub after Resolve, not by Resolve.
const (
	PhoneModeAway   = "away"
	PhoneModeAlways = "always"
)

// Settings are the global notification rules (the notification_settings row).
type Settings struct {
	PausedMac       bool
	PausedPhone     bool
	QuietEnabled    bool
	QuietStartMin   int // minute of day, 0…1439, inclusive
	QuietEndMin     int // minute of day, 0…1439, exclusive
	PhoneMode       string
	ReminderMinutes int
	ImportedAt      *time.Time
	// QuietTZ is the Mac's IANA time zone, in which a hub reads the quiet
	// hours; "" until the Mac stamps it (the reader's local time).
	QuietTZ string
}

// DefaultSettings returns the settings of a store nobody has written yet.
func DefaultSettings() Settings {
	return Settings{
		QuietStartMin:   22 * 60,
		QuietEndMin:     8 * 60,
		PhoneMode:       PhoneModeAway,
		ReminderMinutes: 5,
	}
}

// Route is where one kind goes. Routes are stored as overrides only, keyed by
// kind id; a kind without one uses its catalog defaults.
type Route struct {
	Mac   bool
	Phone bool
}

// Reason says why Resolve delivered or refused.
type Reason string

const (
	ReasonOK         Reason = "ok"
	ReasonPaused     Reason = "paused"
	ReasonRouteOff   Reason = "route_off"
	ReasonQuiet      Reason = "quiet"
	ReasonNotCapable Reason = "not_capable"
)

// Decision is the answer of Resolve.
type Decision struct {
	Deliver bool
	Reason  Reason
}

func refuse(r Reason) Decision { return Decision{Reason: r} }

// Resolve decides whether a notification of kindID is delivered to d at now.
// The checks run in order: pause, capability, locked (Mac only), route, quiet
// hours. now is read in its own location (the Mac's local time), so callers
// pass a local time. An unknown kind is not_capable; a route row for an
// unknown kind is ignored.
func Resolve(kindID string, d Device, now time.Time, s Settings, routes map[string]Route) Decision {
	switch {
	case d == DeviceMac && s.PausedMac, d == DevicePhone && s.PausedPhone:
		return refuse(ReasonPaused)
	}
	k, ok := Lookup(kindID)
	if !ok || !k.Capable(d) {
		return refuse(ReasonNotCapable)
	}
	if d == DeviceMac && k.LockedMac {
		return Decision{Deliver: true, Reason: ReasonOK}
	}
	r := Effective(k, routes)
	if (d == DeviceMac && !r.Mac) || (d == DevicePhone && !r.Phone) {
		return refuse(ReasonRouteOff)
	}
	if s.QuietEnabled && InQuiet(now.Hour()*60+now.Minute(), s.QuietStartMin, s.QuietEndMin) {
		return refuse(ReasonQuiet)
	}
	return Decision{Deliver: true, Reason: ReasonOK}
}

// Effective returns the route of k: its override when routes has one, else
// its defaults. A device the kind cannot reach is always false.
func Effective(k Kind, routes map[string]Route) Route {
	r, ok := routes[k.ID]
	if !ok {
		r = Route{Mac: k.DefaultMac, Phone: k.DefaultPhone}
	}
	r.Mac = r.Mac && k.MacCapable
	r.Phone = r.Phone && k.PhoneCapable
	return r
}

// InQuiet reports whether minute falls in the window [start, end). The window
// wraps past midnight when start > end and is empty when start == end.
func InQuiet(minute, start, end int) bool {
	switch {
	case start == end:
		return false
	case start < end:
		return minute >= start && minute < end
	default:
		return minute >= start || minute < end
	}
}
