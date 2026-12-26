package notify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// vectorSettings mirrors Settings with pointer fields, so an omitted field
// in the vectors file keeps its DefaultSettings value.
type vectorSettings struct {
	PausedMac       *bool   `json:"paused_mac"`
	PausedPhone     *bool   `json:"paused_phone"`
	QuietEnabled    *bool   `json:"quiet_enabled"`
	QuietStartMin   *int    `json:"quiet_start_min"`
	QuietEndMin     *int    `json:"quiet_end_min"`
	PhoneMode       *string `json:"phone_mode"`
	ReminderMinutes *int    `json:"reminder_minutes"`
}

func (v vectorSettings) apply(s Settings) Settings {
	if v.PausedMac != nil {
		s.PausedMac = *v.PausedMac
	}
	if v.PausedPhone != nil {
		s.PausedPhone = *v.PausedPhone
	}
	if v.QuietEnabled != nil {
		s.QuietEnabled = *v.QuietEnabled
	}
	if v.QuietStartMin != nil {
		s.QuietStartMin = *v.QuietStartMin
	}
	if v.QuietEndMin != nil {
		s.QuietEndMin = *v.QuietEndMin
	}
	if v.PhoneMode != nil {
		s.PhoneMode = *v.PhoneMode
	}
	if v.ReminderMinutes != nil {
		s.ReminderMinutes = *v.ReminderMinutes
	}
	return s
}

type vectorRoute struct {
	KindID string `json:"kind_id"`
	Mac    bool   `json:"mac"`
	Phone  bool   `json:"phone"`
}

type vectorCase struct {
	Name     string         `json:"name"`
	Kind     string         `json:"kind"`
	Device   Device         `json:"device"`
	Now      string         `json:"now"`
	Settings vectorSettings `json:"settings"`
	Routes   []vectorRoute  `json:"routes"`
	Want     struct {
		Deliver bool   `json:"deliver"`
		Reason  Reason `json:"reason"`
	} `json:"want"`
}

func loadVectors(t *testing.T) []vectorCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "resolve_vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var file struct {
		Cases []vectorCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode vectors: %v", err)
	}
	return file.Cases
}

func vectorNow(t *testing.T, hhmm string) time.Time {
	t.Helper()
	var h, m int
	if _, err := fmt.Sscanf(hhmm, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		t.Fatalf("bad now %q: %v", hhmm, err)
	}
	return time.Date(2026, 1, 15, h, m, 0, 0, time.Local)
}

func TestNotify04_ResolveMatchesEveryVector(t *testing.T) {
	cases := loadVectors(t)
	if len(cases) < 30 {
		t.Fatalf("want at least 30 vectors, got %d", len(cases))
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if c.Name == "" || seen[c.Name] {
			t.Fatalf("vector name empty or duplicated: %q", c.Name)
		}
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			routes := map[string]Route{}
			for _, r := range c.Routes {
				routes[r.KindID] = Route{Mac: r.Mac, Phone: r.Phone}
			}
			got := Resolve(c.Kind, c.Device, vectorNow(t, c.Now), c.Settings.apply(DefaultSettings()), routes)
			want := Decision{Deliver: c.Want.Deliver, Reason: c.Want.Reason}
			if got != want {
				t.Fatalf("Resolve(%s, %s, %s) = %+v, want %+v", c.Kind, c.Device, c.Now, got, want)
			}
		})
	}
}

func TestNotify01_DevicePauseSilencesEveryKind(t *testing.T) {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.Local)
	paused := Decision{Deliver: false, Reason: ReasonPaused}
	for _, d := range []Device{DeviceMac, DevicePhone} {
		s := DefaultSettings()
		if d == DeviceMac {
			s.PausedMac = true
		} else {
			s.PausedPhone = true
		}
		for _, k := range Kinds() {
			if got := Resolve(k.ID, d, now, s, nil); got != paused {
				t.Errorf("paused_%s: Resolve(%s) = %+v, want %+v", d, k.ID, got, paused)
			}
		}
	}

	s := DefaultSettings()
	s.PausedMac = true
	ok := Decision{Deliver: true, Reason: ReasonOK}
	for _, k := range Kinds() {
		if !k.DefaultPhone {
			continue
		}
		if got := Resolve(k.ID, DevicePhone, now, s, nil); got != ok {
			t.Errorf("paused_mac alone: phone Resolve(%s) = %+v, want %+v", k.ID, got, ok)
		}
	}
}

func TestNotify02_LockedKindPostsOnMacWhateverRouteOrQuiet(t *testing.T) {
	now := time.Date(2026, 1, 15, 23, 30, 0, 0, time.Local)
	s := DefaultSettings()
	s.QuietEnabled = true
	if !InQuiet(now.Hour()*60+now.Minute(), s.QuietStartMin, s.QuietEndMin) {
		t.Fatal("test setup: quiet hours must cover now")
	}
	for _, id := range []string{"meeting.still_recording", "account.purge"} {
		routes := map[string]Route{id: {Mac: false, Phone: false}}
		got := Resolve(id, DeviceMac, now, s, routes)
		if want := (Decision{Deliver: true, Reason: ReasonOK}); got != want {
			t.Errorf("Resolve(%s, mac) = %+v, want %+v", id, got, want)
		}
	}
}

func TestEffective(t *testing.T) {
	ask, _ := Lookup("agent.ask")
	if got := Effective(ask, nil); got != (Route{Mac: true, Phone: true}) {
		t.Errorf("agent.ask defaults = %+v", got)
	}
	if got := Effective(ask, map[string]Route{"agent.ask": {Mac: false, Phone: true}}); got != (Route{Mac: false, Phone: true}) {
		t.Errorf("agent.ask override = %+v", got)
	}
	chat, _ := Lookup("agent.chat_answer")
	if got := Effective(chat, map[string]Route{"agent.chat_answer": {Mac: true, Phone: true}}); got != (Route{Mac: false, Phone: true}) {
		t.Errorf("incapable Mac column must stay false, got %+v", got)
	}
	silent, _ := Lookup("meeting.call_audio_silent")
	if got := Effective(silent, map[string]Route{"meeting.call_audio_silent": {Mac: true, Phone: true}}); got != (Route{Mac: true, Phone: false}) {
		t.Errorf("incapable phone column must stay false, got %+v", got)
	}
}

func TestInQuiet(t *testing.T) {
	cases := []struct {
		minute, start, end int
		want               bool
	}{
		{1320, 1320, 480, true},
		{479, 1320, 480, true},
		{480, 1320, 480, false},
		{1319, 1320, 480, false},
		{0, 1320, 480, true},
		{1439, 1320, 480, true},
		{60, 60, 120, true},
		{119, 60, 120, true},
		{120, 60, 120, false},
		{59, 60, 120, false},
		{600, 600, 600, false},
		{0, 0, 0, false},
		{1439, 1439, 0, true},
		{0, 1439, 0, false},
	}
	for _, c := range cases {
		if got := InQuiet(c.minute, c.start, c.end); got != c.want {
			t.Errorf("InQuiet(%d, %d, %d) = %v, want %v", c.minute, c.start, c.end, got, c.want)
		}
	}
}

func TestResolve_ReadsNowInItsOwnLocation(t *testing.T) {
	// 23:30 in a fixed +03:00 zone is 20:30 UTC: the rule must read the
	// wall clock of the time it is given, not convert it.
	zone := time.FixedZone("plus3", 3*3600)
	now := time.Date(2026, 1, 15, 23, 30, 0, 0, zone)
	s := DefaultSettings()
	s.QuietEnabled = true
	if got := Resolve("agent.ask", DeviceMac, now, s, nil); got.Reason != ReasonQuiet {
		t.Errorf("Resolve at 23:30 +03:00 = %+v, want quiet", got)
	}
	if got := Resolve("agent.ask", DeviceMac, now.UTC(), s, nil); got.Reason != ReasonOK {
		t.Errorf("Resolve at 20:30 UTC = %+v, want ok", got)
	}
}
