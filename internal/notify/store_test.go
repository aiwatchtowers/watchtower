package notify

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func openStore(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// routeRow reads one notification_routes row; ok is false when there is none.
func routeRow(t *testing.T, d *db.DB, kindID string) (Route, bool) {
	t.Helper()
	var mac, phone int
	err := d.QueryRow(`SELECT mac, phone FROM notification_routes WHERE kind_id = ?`, kindID).Scan(&mac, &phone)
	if errors.Is(err, sql.ErrNoRows) {
		return Route{}, false
	}
	require.NoError(t, err)
	return Route{Mac: mac == 1, Phone: phone == 1}, true
}

func countRows(t *testing.T, d *db.DB, table string) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

var storeNow = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func TestLoad_EmptyIsDefaults(t *testing.T) {
	d := openStore(t)
	s, routes, err := Load(context.Background(), d)
	require.NoError(t, err)
	assert.Equal(t, DefaultSettings(), s)
	assert.Empty(t, routes)
}

func TestSetRoute_KeepsOtherColumn(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()

	require.NoError(t, SetRoute(ctx, d, "briefing.ready", DevicePhone, true, storeNow))
	r, ok := routeRow(t, d, "briefing.ready")
	require.True(t, ok)
	assert.Equal(t, Route{Mac: true, Phone: true}, r)

	require.NoError(t, SetRoute(ctx, d, "briefing.ready", DeviceMac, false, storeNow))
	r, _ = routeRow(t, d, "briefing.ready")
	assert.Equal(t, Route{Mac: false, Phone: true}, r)

	_, routes, err := Load(ctx, d)
	require.NoError(t, err)
	assert.Equal(t, Route{Mac: false, Phone: true}, routes["briefing.ready"])
}

func TestSetRoute_RefusesUnknownAndIncapable(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	assert.ErrorIs(t, SetRoute(ctx, d, "x.gone", DeviceMac, true, storeNow), ErrUnknownKind)
	assert.ErrorIs(t, SetRoute(ctx, d, "agent.chat_answer", DeviceMac, true, storeNow), ErrNotCapable)
	assert.ErrorIs(t, SetRoute(ctx, d, "account.update", DevicePhone, true, storeNow), ErrNotCapable)
	assert.Equal(t, 0, countRows(t, d, "notification_routes"))
}

func TestSetCategory_SkipsLockedAndIncapable(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()

	require.NoError(t, SetCategory(ctx, d, "meetings", DeviceMac, false, storeNow))
	_, ok := routeRow(t, d, "meeting.still_recording")
	assert.False(t, ok, "a locked Mac kind gets no row from a Mac category switch")
	for _, id := range []string{"meeting.reminder", "meeting.call_audio_silent", "meeting.transcript", "meeting.voices_to_label"} {
		r, ok := routeRow(t, d, id)
		require.True(t, ok, id)
		assert.False(t, r.Mac, id)
	}
	r, _ := routeRow(t, d, "meeting.call_audio_silent")
	assert.False(t, r.Phone, "an incapable column stays off")

	require.NoError(t, SetCategory(ctx, d, "agents", DevicePhone, true, storeNow))
	r, ok = routeRow(t, d, "agent.chat_answer")
	require.True(t, ok)
	assert.Equal(t, Route{Mac: false, Phone: true}, r)
	r, _ = routeRow(t, d, "agent.target_done")
	assert.Equal(t, Route{Mac: true, Phone: true}, r)

	assert.ErrorIs(t, SetCategory(ctx, d, "nope", DeviceMac, true, storeNow), ErrUnknownCategory)
}

func TestUnknownRouteRowIsKept(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	_, err := d.Exec(`INSERT INTO notification_routes(kind_id, mac, phone, updated_at) VALUES('x.gone', 1, 0, 'then')`)
	require.NoError(t, err)

	require.NoError(t, SetCategory(ctx, d, "agents", DeviceMac, false, storeNow))
	_, routes, err := Load(ctx, d)
	require.NoError(t, err)
	assert.Equal(t, Route{Mac: true}, routes["x.gone"], "Load returns the unknown row")
	require.NoError(t, SetRoute(ctx, d, "briefing.ready", DevicePhone, true, storeNow))

	r, ok := routeRow(t, d, "x.gone")
	require.True(t, ok)
	assert.Equal(t, Route{Mac: true}, r)
}

func TestReset_DeletesEveryRoute(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	require.NoError(t, SetCategory(ctx, d, "briefing", DevicePhone, true, storeNow))
	require.NoError(t, ApplySettings(ctx, d, SettingsPatch{PausedMac: ptr(true)}, storeNow))
	require.NoError(t, Reset(ctx, d))
	assert.Equal(t, 0, countRows(t, d, "notification_routes"))
	s, _, err := Load(ctx, d)
	require.NoError(t, err)
	assert.True(t, s.PausedMac, "Reset leaves the settings row")
}

func ptr[T any](v T) *T { return &v }

func TestApplySettings_InsertsAndPatches(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()

	require.NoError(t, ApplySettings(ctx, d, SettingsPatch{PausedPhone: ptr(true), ReminderMinutes: ptr(10)}, storeNow))
	s, _, err := Load(ctx, d)
	require.NoError(t, err)
	want := DefaultSettings()
	want.PausedPhone, want.ReminderMinutes = true, 10
	assert.Equal(t, want, s)

	later := storeNow.Add(time.Hour)
	require.NoError(t, ApplySettings(ctx, d, SettingsPatch{
		QuietEnabled: ptr(true), QuietStartMin: ptr(60), QuietEndMin: ptr(120),
		PhoneMode: ptr(PhoneModeAlways), MarkImported: true,
	}, later))
	s, _, err = Load(ctx, d)
	require.NoError(t, err)
	require.NotNil(t, s.ImportedAt)
	assert.True(t, s.ImportedAt.Equal(later))
	s.ImportedAt = nil
	want.QuietEnabled, want.QuietStartMin, want.QuietEndMin, want.PhoneMode = true, 60, 120, PhoneModeAlways
	assert.Equal(t, want, s)
	assert.Equal(t, 1, countRows(t, d, "notification_settings"))

	var oor ErrOutOfRange
	require.ErrorAs(t, ApplySettings(ctx, d, SettingsPatch{ReminderMinutes: ptr(61)}, later), &oor)
	assert.Equal(t, "reminder_minutes", oor.Field)
}

func TestValidatePatch(t *testing.T) {
	cur := DefaultSettings()
	on := cur
	on.QuietEnabled = true

	assert.NoError(t, ValidatePatch(cur, SettingsPatch{}))
	assert.ErrorIs(t, ValidatePatch(on, SettingsPatch{QuietStartMin: ptr(480)}), ErrQuietEmpty)
	assert.ErrorIs(t, ValidatePatch(cur, SettingsPatch{QuietStartMin: ptr(600), QuietEndMin: ptr(600)}), ErrQuietEmpty,
		"a quiet field in the patch is checked even with quiet off")
	assert.ErrorIs(t, ValidatePatch(cur, SettingsPatch{QuietEnabled: ptr(true), QuietEndMin: ptr(1320)}), ErrQuietEmpty)
	assert.NoError(t, ValidatePatch(cur, SettingsPatch{QuietEnabled: ptr(true)}))

	cases := []struct {
		p     SettingsPatch
		field string
	}{
		{SettingsPatch{QuietStartMin: ptr(1440)}, "quiet_start_min"},
		{SettingsPatch{QuietStartMin: ptr(-1)}, "quiet_start_min"},
		{SettingsPatch{QuietEndMin: ptr(1440)}, "quiet_end_min"},
		{SettingsPatch{ReminderMinutes: ptr(61)}, "reminder_minutes"},
		{SettingsPatch{ReminderMinutes: ptr(-1)}, "reminder_minutes"},
		{SettingsPatch{PhoneMode: ptr("never")}, "phone_mode"},
	}
	for _, c := range cases {
		err := ValidatePatch(cur, c.p)
		var oor ErrOutOfRange
		require.ErrorAs(t, err, &oor, c.field)
		assert.Equal(t, ErrOutOfRange{Field: c.field}, oor)
	}
	assert.NoError(t, ValidatePatch(cur, SettingsPatch{ReminderMinutes: ptr(0), QuietStartMin: ptr(1439), QuietEndMin: ptr(0)}))
	assert.NoError(t, ValidatePatch(cur, SettingsPatch{ReminderMinutes: ptr(60), PhoneMode: ptr(PhoneModeAlways)}))
}

func TestEmit_IdempotentAndPrunes(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	e := Event{Key: "k1", KindID: "briefing.ready", Title: "Briefing ready", Body: "acme", Deeplink: "watchtower://briefing"}

	require.NoError(t, Emit(ctx, d, e, storeNow))
	e2 := e
	e2.Title = "changed"
	require.NoError(t, Emit(ctx, d, e2, storeNow.Add(time.Minute)))
	assert.Equal(t, 1, countRows(t, d, "notification_events"))
	var title, createdAt string
	require.NoError(t, d.QueryRow(`SELECT title, created_at FROM notification_events WHERE key = 'k1'`).Scan(&title, &createdAt))
	assert.Equal(t, "Briefing ready", title, "the first emit wins")
	assert.Equal(t, "2026-03-10T12:00:00.000Z", createdAt)

	old := Event{Key: "old", KindID: "briefing.ready", Title: "t", Body: "b"}
	require.NoError(t, Emit(ctx, d, old, storeNow.Add(-8*24*time.Hour)))
	edge := Event{Key: "edge", KindID: "briefing.ready", Title: "t", Body: "b"}
	require.NoError(t, Emit(ctx, d, edge, storeNow.Add(time.Hour).Add(-OutboxRetention)))
	assert.Equal(t, 3, countRows(t, d, "notification_events"))

	require.NoError(t, Emit(ctx, d, Event{Key: "k2", KindID: "automation.run", Title: "t", Body: "b"}, storeNow))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM notification_events WHERE key = 'old'`).Scan(&n))
	assert.Equal(t, 0, n, "a row 8 days old is pruned")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM notification_events WHERE key = 'edge'`).Scan(&n))
	assert.Equal(t, 1, n, "a row inside the retention stays")

	assert.Error(t, Emit(ctx, d, Event{KindID: "briefing.ready"}, storeNow), "an empty key is refused")
}

func TestEventsAfter_OrderAndStrictness(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	at := storeNow
	for _, k := range []string{"b", "a"} {
		require.NoError(t, Emit(ctx, d, Event{Key: k, KindID: "briefing.ready", Title: "t", Body: "b"}, at))
	}
	require.NoError(t, Emit(ctx, d, Event{Key: "0", KindID: "briefing.ready", Title: "t", Body: "b"}, at.Add(time.Millisecond)))
	require.NoError(t, Emit(ctx, d, Event{Key: "z", KindID: "briefing.ready", Title: "t", Body: "b"}, at.Add(-time.Millisecond)))

	all, err := EventsAfter(ctx, d, time.Time{}, "", 10)
	require.NoError(t, err)
	keys := func(es []Event) []string {
		out := make([]string, 0, len(es))
		for _, e := range es {
			out = append(out, e.Key)
		}
		return out
	}
	assert.Equal(t, []string{"z", "a", "b", "0"}, keys(all))
	assert.True(t, all[1].CreatedAt.Equal(at))
	assert.Equal(t, "briefing.ready", all[1].KindID)

	got, err := EventsAfter(ctx, d, at, "a", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"b", "0"}, keys(got))

	got, err = EventsAfter(ctx, d, at, "a", 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, keys(got))

	got, err = EventsAfter(ctx, d, at.Add(time.Millisecond), "0", 10)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// A row whose created_at does not parse is skipped, not a failed read: the
// rows around it are returned and the limit counts only the rows returned.
func TestEventsAfter_SkipsUnreadableCreatedAt(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	require.NoError(t, Emit(ctx, d, Event{Key: "a", KindID: "briefing.ready", Title: "t", Body: "b"}, storeNow))
	require.NoError(t, Emit(ctx, d, Event{Key: "c", KindID: "briefing.ready", Title: "t", Body: "b"}, storeNow.Add(2*time.Millisecond)))
	// Sorts between the two good rows, but is no EventTimeLayout time.
	bad := formatTime(storeNow.Add(time.Millisecond)) + "x"
	_, err := d.Exec(`INSERT INTO notification_events (key, kind_id, title, body, deeplink, created_at)
		VALUES ('b', 'briefing.ready', 't', 'b', '', ?)`, bad)
	require.NoError(t, err)

	got, err := EventsAfter(ctx, d, time.Time{}, "", 10)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "a", got[0].Key)
	assert.Equal(t, "c", got[1].Key)

	got, err = EventsAfter(ctx, d, storeNow, "a", 1)
	require.NoError(t, err)
	require.Len(t, got, 1, "the skipped row does not use up the limit")
	assert.Equal(t, "c", got[0].Key)
}

func TestConcurrentSetRouteIsConsistent(t *testing.T) {
	d := openStore(t)
	ctx := context.Background()
	// Mac off first: the concurrent phone writes must leave it off.
	require.NoError(t, SetRoute(ctx, d, "briefing.ready", DeviceMac, false, storeNow))

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, on := range []bool{true, false} {
		wg.Add(1)
		go func(i int, on bool) {
			defer wg.Done()
			errs[i] = d.WithTx(func(tx *sql.Tx) error {
				return SetRoute(ctx, tx, "briefing.ready", DevicePhone, on, storeNow)
			})
		}(i, on)
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])

	r, ok := routeRow(t, d, "briefing.ready")
	require.True(t, ok)
	assert.False(t, r.Mac, "the other column is intact")
	assert.Equal(t, 1, countRows(t, d, "notification_routes"))
}
