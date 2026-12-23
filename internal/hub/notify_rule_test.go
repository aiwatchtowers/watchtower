package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logcanary"
	"watchtower/internal/notify"
)

func TestModeAway_AlwaysReadsAway(t *testing.T) {
	atMac := &fixedAwayInput{away: false}
	mode := notify.PhoneModeAlways
	a := modeAway{inner: atMac, mode: func() string { return mode }}
	if away, err := a.Away(); err != nil || !away {
		t.Fatalf("always mode at the Mac: away %v, %v; want true", away, err)
	}
	mode = notify.PhoneModeAway
	if away, err := a.Away(); err != nil || away {
		t.Fatalf("away mode at the Mac: away %v, %v; want the inner false", away, err)
	}
	atMac.away = true
	if away, _ := a.Away(); !away {
		t.Fatal("away mode away from the Mac reads at the Mac")
	}
}

func TestNotifyRule_ReadsTheStore(t *testing.T) {
	d, _ := fileDB(t)
	ctx := context.Background()
	now := time.Now()
	always := notify.PhoneModeAlways
	if err := notify.ApplySettings(ctx, d, notify.SettingsPatch{PhoneMode: &always}, now); err != nil {
		t.Fatal(err)
	}
	if err := notify.SetRoute(ctx, d, "agent.ask", notify.DevicePhone, false, now); err != nil {
		t.Fatal(err)
	}
	r := newNotifyRule(d)
	if m := r.Mode(ctx); m != notify.PhoneModeAlways {
		t.Fatalf("Mode = %q, want always", m)
	}
	if dec := r.Phone(ctx, "agent.ask", now); dec.Deliver || dec.Reason != notify.ReasonRouteOff {
		t.Fatalf("agent.ask with its phone route off: %+v", dec)
	}
	if dec := r.Phone(ctx, "agent.permission", now); !dec.Deliver {
		t.Fatalf("agent.permission: %+v", dec)
	}
}

// A snapshot answers from its one read: a write after it applies to the
// next snapshot only.
func TestNotifyRule_SnapshotReadsOnce(t *testing.T) {
	d, _ := fileDB(t)
	ctx := context.Background()
	now := time.Now()
	r := newNotifyRule(d)
	snap := r.Snapshot(ctx)
	always := notify.PhoneModeAlways
	if err := notify.ApplySettings(ctx, d, notify.SettingsPatch{PhoneMode: &always}, now); err != nil {
		t.Fatal(err)
	}
	if err := notify.SetRoute(ctx, d, "agent.ask", notify.DevicePhone, false, now); err != nil {
		t.Fatal(err)
	}
	if m := snap.Mode(ctx); m != notify.PhoneModeAway {
		t.Fatalf("snapshot Mode = %q after a later write, want away", m)
	}
	if dec := snap.Phone(ctx, "agent.ask", now); !dec.Deliver {
		t.Fatalf("snapshot agent.ask after a later write: %+v", dec)
	}
	next := r.Snapshot(ctx)
	if m := next.Mode(ctx); m != notify.PhoneModeAlways {
		t.Fatalf("next snapshot Mode = %q, want always", m)
	}
	if dec := next.Phone(ctx, "agent.ask", now); dec.Deliver || dec.Reason != notify.ReasonRouteOff {
		t.Fatalf("next snapshot agent.ask: %+v", dec)
	}
}

func TestNotifyRule_UnreadableFailsOpenLogsOnce(t *testing.T) {
	d, _ := fileDB(t)
	logs := logcanary.Capture(t)
	for _, table := range []string{"notification_settings", "notification_routes"} {
		if _, err := d.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatal(err)
		}
	}
	r := newNotifyRule(d)
	ctx := context.Background()
	for range 2 {
		if dec := r.Phone(ctx, "agent.ask", time.Now()); !dec.Deliver {
			t.Fatalf("agent.ask on unreadable settings: %+v, want the default deliver", dec)
		}
	}
	if m := r.Mode(ctx); m != notify.PhoneModeAway {
		t.Fatalf("Mode on unreadable settings = %q, want away", m)
	}
	if n := strings.Count(logs.String(), "hub: notification settings unreadable"); n != 1 {
		t.Fatalf("%d log lines, want 1:\n%s", n, logs.String())
	}
}

// quietSettings turns quiet hours 22:00–08:00 on and stores tz as quiet_tz
// as it is (no validation, so a zone this host cannot load is stored too).
func quietSettings(t *testing.T, d *db.DB, tz string) {
	t.Helper()
	on := true
	if err := notify.ApplySettings(context.Background(), d, notify.SettingsPatch{QuietEnabled: &on}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE notification_settings SET quiet_tz = ? WHERE id = 1`, tz); err != nil {
		t.Fatal(err)
	}
}

// Quiet hours are the Mac's: a hub in UTC reads them in quiet_tz. 21:00 UTC
// is 23:00 in Kyiv (UTC+2 in December), inside 22:00–08:00 there and
// outside it in UTC.
func TestNotifyRule_QuietHoursInTheMacsZone(t *testing.T) {
	d, _ := fileDB(t)
	quietSettings(t, d, "Europe/Kyiv")
	r := newNotifyRule(d)
	r.zones.local = time.UTC
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
	if dec := r.Phone(ctx, "agent.ask", now); dec.Deliver || dec.Reason != notify.ReasonQuiet {
		t.Fatalf("23:00 in Kyiv: %+v, want quiet", dec)
	}
	if dec := r.Snapshot(ctx).Phone(ctx, "agent.ask", now); dec.Deliver || dec.Reason != notify.ReasonQuiet {
		t.Fatalf("snapshot at 23:00 in Kyiv: %+v, want quiet", dec)
	}
	// 07:00 UTC is 09:00 in Kyiv: past the window there, inside it in UTC.
	morning := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	if dec := r.Phone(ctx, "agent.ask", morning); !dec.Deliver {
		t.Fatalf("09:00 in Kyiv: %+v, want deliver", dec)
	}
}

// A zone the host cannot load (or "Local") falls back to the hub's local
// time, logged once per value and without the zone's name.
func TestNotifyRule_UnloadableZoneFallsBackToLocal(t *testing.T) {
	for _, tz := range []string{"Acme/Nowhere", "Local"} {
		t.Run(tz, func(t *testing.T) {
			d, _ := fileDB(t)
			logs := logcanary.Capture(t)
			quietSettings(t, d, tz)
			r := newNotifyRule(d)
			r.zones.local = time.UTC
			ctx := context.Background()
			late := time.Date(2026, 12, 20, 23, 0, 0, 0, time.UTC)
			early := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
			for range 2 {
				if dec := r.Phone(ctx, "agent.ask", late); dec.Reason != notify.ReasonQuiet {
					t.Fatalf("23:00 local: %+v, want quiet", dec)
				}
				if dec := r.Snapshot(ctx).Phone(ctx, "agent.ask", early); !dec.Deliver {
					t.Fatalf("21:00 local: %+v, want deliver", dec)
				}
			}
			if n := strings.Count(logs.String(), "quiet hours time zone does not load here"); n != 1 {
				t.Fatalf("%d log lines, want 1:\n%s", n, logs.String())
			}
			if strings.Contains(logs.String(), tz+" ") || strings.Contains(logs.String(), "Acme") {
				t.Fatalf("the zone's name was logged:\n%s", logs.String())
			}
		})
	}
}

// Each run of failures logs once: a good read in between lets the next
// outage log again.
func TestNotifyRule_EachOutageLogsOnce(t *testing.T) {
	d, _ := fileDB(t)
	logs := logcanary.Capture(t)
	r := newNotifyRule(d)
	ctx := context.Background()
	rename := func(from, to string) {
		t.Helper()
		if _, err := d.Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
			t.Fatal(err)
		}
	}
	const line = "hub: notification settings unreadable"
	for outage := 1; outage <= 2; outage++ {
		rename("notification_routes", "notification_routes_away")
		for range 3 {
			r.Mode(ctx)
		}
		if n := strings.Count(logs.String(), line); n != outage {
			t.Fatalf("outage %d: %d log lines, want %d:\n%s", outage, n, outage, logs.String())
		}
		rename("notification_routes_away", "notification_routes")
		r.Mode(ctx) // a good read
	}
}
