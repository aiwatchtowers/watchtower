package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"watchtower/internal/db"
)

// EventTimeLayout is the text form of every notification timestamp in the
// database: UTC, millisecond precision, fixed width, so the text order of
// notification_events.created_at is its time order.
const EventTimeLayout = "2006-01-02T15:04:05.000Z"

// OutboxRetention is how long a notification_events row is kept; every Emit
// prunes the older rows.
const OutboxRetention = 7 * 24 * time.Hour

var (
	// ErrUnknownKind: the kind id is not in the catalog.
	ErrUnknownKind = errors.New("notify: unknown notification kind")
	// ErrUnknownCategory: the category id is not in the catalog.
	ErrUnknownCategory = errors.New("notify: unknown notification category")
	// ErrNotCapable: the kind cannot be delivered to that device.
	ErrNotCapable = errors.New("notify: kind cannot reach that device")
	// ErrQuietEmpty: the quiet hours would start and end at the same minute.
	ErrQuietEmpty = errors.New("notify: quiet hours start and end at the same minute")
	// ErrEmptyKey: an outbox event has no idempotency key.
	ErrEmptyKey = errors.New("notify: an event needs a key")
)

// ErrOutOfRange names the settings field whose value is outside its range.
type ErrOutOfRange struct {
	Field string
}

func (e ErrOutOfRange) Error() string {
	return "notify: " + e.Field + " is out of range"
}

func formatTime(t time.Time) string { return t.UTC().Format(EventTimeLayout) }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Load reads the settings and the route overrides. A store without a settings
// row reads as DefaultSettings(). Rows for kinds this build does not know are
// returned too; Resolve ignores them.
func Load(ctx context.Context, q db.Querier) (Settings, map[string]Route, error) {
	s, err := loadSettings(ctx, q)
	if err != nil {
		return Settings{}, nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT kind_id, mac, phone FROM notification_routes`)
	if err != nil {
		return Settings{}, nil, fmt.Errorf("reading notification routes: %w", err)
	}
	defer rows.Close()
	routes := map[string]Route{}
	for rows.Next() {
		var id string
		var mac, phone int
		if err := rows.Scan(&id, &mac, &phone); err != nil {
			return Settings{}, nil, fmt.Errorf("reading notification routes: %w", err)
		}
		routes[id] = Route{Mac: mac == 1, Phone: phone == 1}
	}
	if err := rows.Err(); err != nil {
		return Settings{}, nil, fmt.Errorf("reading notification routes: %w", err)
	}
	return s, routes, nil
}

func loadSettings(ctx context.Context, q db.Querier) (Settings, error) {
	var (
		s                               Settings
		pausedMac, pausedPhone, quietOn int
		importedAt                      sql.NullString
	)
	err := q.QueryRowContext(ctx, `SELECT paused_mac, paused_phone, quiet_enabled, quiet_start_min,
		quiet_end_min, phone_mode, reminder_minutes, imported_at, quiet_tz
		FROM notification_settings WHERE id = 1`).Scan(&pausedMac, &pausedPhone, &quietOn,
		&s.QuietStartMin, &s.QuietEndMin, &s.PhoneMode, &s.ReminderMinutes, &importedAt, &s.QuietTZ)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("reading notification settings: %w", err)
	}
	s.PausedMac, s.PausedPhone, s.QuietEnabled = pausedMac == 1, pausedPhone == 1, quietOn == 1
	if importedAt.Valid {
		// Only "imported or not" carries meaning; an unreadable time still
		// counts as imported, so the old preferences are never applied twice.
		t, perr := time.Parse(EventTimeLayout, importedAt.String)
		if perr != nil {
			t = time.Time{}
		}
		s.ImportedAt = &t
	}
	return s, nil
}

// SetRoute turns kindID on or off for d. The kind's row is upserted; a new row
// takes the kind's defaults for the other device, an existing row keeps its
// other column. One statement, so it is atomic outside a transaction too.
func SetRoute(ctx context.Context, q db.Querier, kindID string, d Device, on bool, now time.Time) error {
	k, ok := Lookup(kindID)
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownKind, kindID)
	}
	return setRoute(ctx, q, k, d, on, now)
}

func setRoute(ctx context.Context, q db.Querier, k Kind, d Device, on bool, now time.Time) error {
	if !k.Capable(d) {
		return fmt.Errorf("%w: %s on %s", ErrNotCapable, k.ID, d)
	}
	r := Effective(k, nil)
	column := "mac"
	if d == DeviceMac {
		r.Mac = on
	} else {
		r.Phone = on
		column = "phone"
	}
	// column is one of two constants, never input.
	_, err := q.ExecContext(ctx, `INSERT INTO notification_routes(kind_id, mac, phone, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(kind_id) DO UPDATE SET `+column+` = excluded.`+column+`, updated_at = excluded.updated_at`,
		k.ID, boolInt(r.Mac), boolInt(r.Phone), formatTime(now))
	if err != nil {
		return fmt.Errorf("writing notification route %s: %w", k.ID, err)
	}
	return nil
}

// SetCategory turns every kind of category that can reach d on or off for d.
// Kinds locked on the Mac are skipped for the Mac: they always post there.
// Run it inside a transaction for all-or-nothing.
func SetCategory(ctx context.Context, q db.Querier, category string, d Device, on bool, now time.Time) error {
	if !knownCategory(category) {
		return fmt.Errorf("%w: %q", ErrUnknownCategory, category)
	}
	for _, k := range kinds {
		if k.Category != category || !k.Capable(d) || (d == DeviceMac && k.LockedMac) {
			continue
		}
		if err := setRoute(ctx, q, k, d, on, now); err != nil {
			return err
		}
	}
	return nil
}

func knownCategory(id string) bool {
	for _, c := range categories {
		if c.ID == id {
			return true
		}
	}
	return false
}

// Reset deletes every route override, known kinds or not; the settings row
// stays.
func Reset(ctx context.Context, q db.Querier) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM notification_routes`); err != nil {
		return fmt.Errorf("resetting notification routes: %w", err)
	}
	return nil
}

// SettingsPatch changes the global rules; a nil field is left as it is.
// MarkImported records that the Mac's pre-module preferences were imported.
type SettingsPatch struct {
	PausedMac, PausedPhone, QuietEnabled *bool
	QuietStartMin, QuietEndMin           *int
	PhoneMode                            *string
	ReminderMinutes                      *int
	// QuietTZ is the Mac's IANA time zone ("" clears it).
	QuietTZ      *string
	MarkImported bool
}

// ValidatePatch checks p against the current settings: every value in range,
// and a quiet window that is not empty when quiet hours are on or the patch
// moves them.
func ValidatePatch(cur Settings, p SettingsPatch) error {
	for _, f := range []struct {
		name     string
		v        *int
		min, max int
	}{
		{"quiet_start_min", p.QuietStartMin, 0, 1439},
		{"quiet_end_min", p.QuietEndMin, 0, 1439},
		{"reminder_minutes", p.ReminderMinutes, 0, 60},
	} {
		if f.v != nil && (*f.v < f.min || *f.v > f.max) {
			return ErrOutOfRange{Field: f.name}
		}
	}
	if p.PhoneMode != nil && *p.PhoneMode != PhoneModeAway && *p.PhoneMode != PhoneModeAlways {
		return ErrOutOfRange{Field: "phone_mode"}
	}
	if p.QuietTZ != nil && !ValidQuietTZ(*p.QuietTZ) {
		return ErrOutOfRange{Field: "quiet_tz"}
	}
	next := patched(cur, p)
	if next.QuietStartMin == next.QuietEndMin &&
		(next.QuietEnabled || p.QuietStartMin != nil || p.QuietEndMin != nil) {
		return ErrQuietEmpty
	}
	return nil
}

func patched(s Settings, p SettingsPatch) Settings {
	setBool := func(dst *bool, v *bool) {
		if v != nil {
			*dst = *v
		}
	}
	setInt := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	setBool(&s.PausedMac, p.PausedMac)
	setBool(&s.PausedPhone, p.PausedPhone)
	setBool(&s.QuietEnabled, p.QuietEnabled)
	setInt(&s.QuietStartMin, p.QuietStartMin)
	setInt(&s.QuietEndMin, p.QuietEndMin)
	setInt(&s.ReminderMinutes, p.ReminderMinutes)
	if p.PhoneMode != nil {
		s.PhoneMode = *p.PhoneMode
	}
	if p.QuietTZ != nil {
		s.QuietTZ = *p.QuietTZ
	}
	return s
}

// ValidQuietTZ reports whether tz may be stored as quiet_tz: "" (not
// stamped) or an IANA zone this host can load. "Local" is refused: it names
// whichever host reads it, not the Mac.
func ValidQuietTZ(tz string) bool {
	if tz == "" {
		return true
	}
	if tz == "Local" || len(tz) > 64 {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

// ApplySettings validates p against the stored settings and writes it,
// inserting the row (id = 1, defaults) first when it is missing. Run it inside
// a write transaction so the read and the write see the same row.
func ApplySettings(ctx context.Context, q db.Querier, p SettingsPatch, now time.Time) error {
	cur, err := loadSettings(ctx, q)
	if err != nil {
		return err
	}
	if err := ValidatePatch(cur, p); err != nil {
		return err
	}
	ts := formatTime(now)
	if _, err := q.ExecContext(ctx,
		`INSERT OR IGNORE INTO notification_settings(id, updated_at) VALUES (1, ?)`, ts); err != nil {
		return fmt.Errorf("creating notification settings: %w", err)
	}
	sets := []string{"updated_at = ?"}
	args := []any{ts}
	add := func(column string, v any) {
		sets = append(sets, column+" = ?")
		args = append(args, v)
	}
	for _, f := range []struct {
		column string
		v      *bool
	}{{"paused_mac", p.PausedMac}, {"paused_phone", p.PausedPhone}, {"quiet_enabled", p.QuietEnabled}} {
		if f.v != nil {
			add(f.column, boolInt(*f.v))
		}
	}
	for _, f := range []struct {
		column string
		v      *int
	}{{"quiet_start_min", p.QuietStartMin}, {"quiet_end_min", p.QuietEndMin}, {"reminder_minutes", p.ReminderMinutes}} {
		if f.v != nil {
			add(f.column, *f.v)
		}
	}
	if p.PhoneMode != nil {
		add("phone_mode", *p.PhoneMode)
	}
	if p.QuietTZ != nil {
		add("quiet_tz", *p.QuietTZ)
	}
	if p.MarkImported {
		add("imported_at", ts)
	}
	// Column names are constants above, never input.
	if _, err := q.ExecContext(ctx,
		`UPDATE notification_settings SET `+strings.Join(sets, ", ")+` WHERE id = 1`, args...); err != nil {
		return fmt.Errorf("writing notification settings: %w", err)
	}
	return nil
}

// Event is one row of the notification outbox.
type Event struct {
	Key, KindID, Title, Body, Deeplink string
	CreatedAt                          time.Time
}

// Emit adds e to the outbox at now (e.CreatedAt is not read) unless a row with
// its key exists, then prunes the rows older than OutboxRetention. Run it in
// one write transaction so the insert and the prune commit together.
func Emit(ctx context.Context, q db.Querier, e Event, now time.Time) error {
	if e.Key == "" {
		return ErrEmptyKey
	}
	if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO notification_events
		(key, kind_id, title, body, deeplink, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		e.Key, e.KindID, e.Title, e.Body, e.Deeplink, formatTime(now)); err != nil {
		return fmt.Errorf("writing notification event: %w", err)
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM notification_events WHERE created_at < ?`,
		formatTime(now.Add(-OutboxRetention))); err != nil {
		return fmt.Errorf("pruning notification events: %w", err)
	}
	return nil
}

// unreadableEventLogged keeps the unreadable-row line to one per process.
var unreadableEventLogged atomic.Bool

// EventsAfter returns at most limit outbox rows strictly after the position
// (afterAt, afterKey), ordered by (created_at, key). The zero time and an
// empty key read from the start. A limit of 0 or less means no limit. A row
// whose created_at does not parse is skipped (logged once per process, by
// code): one bad row never stops the outbox, and the limit counts only the
// rows returned.
func EventsAfter(ctx context.Context, q db.Querier, afterAt time.Time, afterKey string, limit int) ([]Event, error) {
	at := formatTime(afterAt)
	rows, err := q.QueryContext(ctx, `SELECT key, kind_id, title, body, deeplink, created_at
		FROM notification_events
		WHERE created_at > ? OR (created_at = ? AND key > ?)
		ORDER BY created_at, key`, at, at, afterKey)
	if err != nil {
		return nil, fmt.Errorf("reading notification events: %w", err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var created string
		if err := rows.Scan(&e.Key, &e.KindID, &e.Title, &e.Body, &e.Deeplink, &created); err != nil {
			return nil, fmt.Errorf("reading notification events: %w", err)
		}
		if e.CreatedAt, err = time.Parse(EventTimeLayout, created); err != nil {
			if unreadableEventLogged.CompareAndSwap(false, true) {
				log.Printf("notify: outbox row skipped (created_at_unreadable)")
			}
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading notification events: %w", err)
	}
	return out, nil
}
