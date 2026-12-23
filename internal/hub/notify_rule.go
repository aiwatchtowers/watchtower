package hub

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/platform"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/notify"
)

// notifyRule is the owner's notification rules for the phone
// (sources.NotifyRule): the routes and settings are read on every call (a
// Snapshot reads them once for a whole pass), so a change on the Mac or the
// phone applies to the next alert. An unreadable
// store answers the defaults (deliver as today, phone mode away) and logs
// once per run.
type notifyRule struct {
	db     *db.DB
	logged atomic.Bool
	zones  quietZones
}

func newNotifyRule(d *db.DB) *notifyRule { return &notifyRule{db: d} }

// quietZones loads the location quiet hours are read in: the Mac's quiet_tz
// when it is set and loads, else the hub's local time. A zone that does not
// load (a host without that tzdata entry) is logged once per value, without
// its name.
type quietZones struct {
	// local is the hub's own zone (nil = time.Local; tests set it).
	local  *time.Location
	mu     sync.Mutex
	loaded map[string]*time.Location
	failed map[string]bool
}

func (z *quietZones) hubLocal() *time.Location {
	if z.local != nil {
		return z.local
	}
	return time.Local
}

func (z *quietZones) location(tz string) *time.Location {
	if tz == "" {
		return z.hubLocal()
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	if loc, ok := z.loaded[tz]; ok {
		return loc
	}
	if z.failed[tz] {
		return z.hubLocal()
	}
	loc, err := time.LoadLocation(tz)
	if tz == "Local" || err != nil {
		if z.failed == nil {
			z.failed = map[string]bool{}
		}
		z.failed[tz] = true
		// The zone's name says where the owner is: not logged.
		log.Printf("hub: the Mac's quiet hours time zone does not load here (zone_unknown), the hub's local time used")
		return z.hubLocal()
	}
	if z.loaded == nil {
		z.loaded = map[string]*time.Location{}
	}
	z.loaded[tz] = loc
	return loc
}

// load reads the settings and routes, or the defaults when they are
// unreadable.
func (r *notifyRule) load(ctx context.Context) (notify.Settings, map[string]notify.Route) {
	s, routes, err := notify.Load(ctx, r.db)
	if err != nil {
		if r.logged.CompareAndSwap(false, true) {
			log.Printf("hub: notification settings unreadable (%s), defaults used", errClass(err))
		}
		return notify.DefaultSettings(), nil
	}
	// A good read ends the run of failures: the next outage logs again.
	r.logged.Store(false)
	return s, routes
}

// Phone is notify.Resolve of kindID for the phone at now, read in the Mac's
// time zone (quiet hours are the Mac's): quiet_tz, else the hub's local time.
func (r *notifyRule) Phone(ctx context.Context, kindID string, now time.Time) notify.Decision {
	s, routes := r.load(ctx)
	return notify.Resolve(kindID, notify.DevicePhone, now.In(r.zones.location(s.QuietTZ)), s, routes)
}

// Mode is the phone mode; anything but always reads as away.
func (r *notifyRule) Mode(ctx context.Context) string {
	s, _ := r.load(ctx)
	return phoneMode(s)
}

// Snapshot reads the settings and routes once: the work alert source's pass
// asks it for every candidate.
func (r *notifyRule) Snapshot(ctx context.Context) sources.NotifyRule {
	s, routes := r.load(ctx)
	return notifySnapshot{settings: s, routes: routes, loc: r.zones.location(s.QuietTZ)}
}

// phoneMode is s's phone mode; anything but always reads as away.
func phoneMode(s notify.Settings) string {
	if s.PhoneMode == notify.PhoneModeAlways {
		return notify.PhoneModeAlways
	}
	return notify.PhoneModeAway
}

// notifySnapshot is the notification rules as one load read them.
type notifySnapshot struct {
	settings notify.Settings
	routes   map[string]notify.Route
	loc      *time.Location // where quiet hours are read
}

func (n notifySnapshot) Phone(_ context.Context, kindID string, now time.Time) notify.Decision {
	return notify.Resolve(kindID, notify.DevicePhone, now.In(n.loc), n.settings, n.routes)
}

func (n notifySnapshot) Mode(context.Context) string { return phoneMode(n.settings) }

func (n notifySnapshot) Snapshot(context.Context) sources.NotifyRule { return n }

// modeAway is the owner-away input under the phone mode: always away while
// the mode is always (the phone gets every alert at the Mac too), else the
// inner input (nil = away). It is the pusher's Away, whose owner_back
// re-check it so skips, and the publisher's (Resignal).
type modeAway struct {
	inner platform.Away
	mode  func() string
}

func (a modeAway) Away() (bool, error) {
	if a.mode != nil && a.mode() == notify.PhoneModeAlways {
		return true, nil
	}
	if a.inner == nil {
		return true, nil
	}
	return a.inner.Away()
}
