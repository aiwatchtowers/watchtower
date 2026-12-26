package sources

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	hubslices "watchtower/internal/hub/slices"
	notifyrules "watchtower/internal/notify"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// notifyTower is a tower over d with the notification commands, two linked
// phones and the phone scope limited.
func notifyTower(t *testing.T, limited bool) *tower.Tower {
	t.Helper()
	var r tower.Registry
	notifyrules.RegisterCommands(&r, func() (int, bool) { return 2, true }, func() bool { return limited })
	return tower.New(openDB(t), tower.Options{Registry: &r})
}

func TestNotificationSettingsSource_OneRecordFromTower(t *testing.T) {
	src := NotificationSettings(NotificationSettingsFromTower(notifyTower(t, true)))
	if src.Kind() != hubslices.KindNotificationSettings {
		t.Fatalf("kind %s", src.Kind())
	}
	items, err := src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "tower" {
		t.Fatalf("items %+v, want one record tower", items)
	}
	var st api.NotificationsState
	if err := json.Unmarshal(items[0].Payload, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Kinds) != 23 || len(st.Categories) != 6 {
		t.Fatalf("%d kinds, %d categories; want 23 and 6", len(st.Kinds), len(st.Categories))
	}
	if st.LinkedPhones == nil || *st.LinkedPhones != 2 || !st.PhoneLimitedToAgents {
		t.Fatalf("linked_phones %v, phone_limited_to_agents %v", st.LinkedPhones, st.PhoneLimitedToAgents)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(items[0].Payload, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"categories", "kinds", "settings", "linked_phones", "phone_limited_to_agents"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("payload has no %s", key)
		}
	}
}

// A changed setting shows on the next Items: no rebuild gap.
func TestNotificationSettingsSource_ReadsEveryTime(t *testing.T) {
	d := openDB(t)
	var r tower.Registry
	notifyrules.RegisterCommands(&r, nil, nil)
	src := NotificationSettings(NotificationSettingsFromTower(tower.New(d, tower.Options{Registry: &r})))
	first, err := src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := notifyrules.SetRoute(context.Background(), d, "briefing.ready", notifyrules.DevicePhone, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	second, err := src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(first[0].Payload) == string(second[0].Payload) {
		t.Fatal("the route change is not in the next record")
	}
}

// A failed read is the cycle's error (the last published record stays), and
// no tower means no source.
func TestNotificationSettingsSource_ReadFailureIsAnError(t *testing.T) {
	boom := errors.New("boom")
	src := NotificationSettings(func(context.Context) (api.NotificationsState, error) { return api.NotificationsState{}, boom })
	if items, err := src.Items(context.Background()); !errors.Is(err, boom) || items != nil {
		t.Fatalf("items %v, err %v", items, err)
	}
	var r tower.Registry // no notifications.get registered
	read := NotificationSettingsFromTower(tower.New(openDB(t), tower.Options{Registry: &r}))
	if _, err := read(context.Background()); err == nil {
		t.Fatal("an unknown command must fail the read")
	}
	if NotificationSettingsFromTower(nil) != nil {
		t.Fatal("no tower must read as no source")
	}
}
