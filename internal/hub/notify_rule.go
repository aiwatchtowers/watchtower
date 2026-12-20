package hub

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/platform"
	"watchtower/internal/notify"
)

// notifyRule is the owner's notification rules for the phone
// (sources.NotifyRule): the routes and settings are read on every call, so
// a change on the Mac or the phone applies to the next alert. An unreadable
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
	if s, _ := r.load(ctx); s.PhoneMode == notify.PhoneModeAlways {
		return notify.PhoneModeAlways
	}
	return notify.PhoneModeAway
}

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
