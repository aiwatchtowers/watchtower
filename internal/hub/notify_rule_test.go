package hub

import (
	"context"
	"strings"
	"testing"
	"time"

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
