package hub

import (
	"context"
	"log"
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
}

func newNotifyRule(d *db.DB) *notifyRule { return &notifyRule{db: d} }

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
	return s, routes
}

// Phone is notify.Resolve of kindID for the phone at now, read in the Mac's
// local time (quiet hours are the Mac's).
func (r *notifyRule) Phone(ctx context.Context, kindID string, now time.Time) notify.Decision {
	s, routes := r.load(ctx)
	return notify.Resolve(kindID, notify.DevicePhone, now.Local(), s, routes)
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
	return notifySnapshot{settings: s, routes: routes}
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
}

func (n notifySnapshot) Phone(_ context.Context, kindID string, now time.Time) notify.Decision {
	return notify.Resolve(kindID, notify.DevicePhone, now.Local(), n.settings, n.routes)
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
