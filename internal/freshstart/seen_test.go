package freshstart

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func remember(t *testing.T, d *db.DB, r Record) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES (?, ?, ?, ?, ?)`,
		r.Source, r.AccountID, string(r.Kind), r.Ref, r.Version)
	require.NoError(t, err)
}

func loadAt(t *testing.T, d *db.DB, at int64) *Snapshot {
	t.Helper()
	_, err := d.Exec(`UPDATE inbox_setup SET fresh_start_at = ?`, at)
	require.NoError(t, err)
	s, err := Load(context.Background(), d)
	require.NoError(t, err)
	require.Equal(t, at, s.T)
	return s
}

func seen(t *testing.T, s *Snapshot, r Record) bool {
	t.Helper()
	got, err := s.Seen(context.Background(), r)
	require.NoError(t, err)
	return got
}

// Before a fresh start nothing is ever seen, whatever the table holds.
func TestSnapshot_NoFreshStart(t *testing.T) {
	d := db.OpenTestDB(t)
	mail := Record{Source: SourceGoogle, AccountID: 1, Kind: KindMail, Ref: "m1"}
	remember(t, d, mail)
	s, err := Load(context.Background(), d)
	require.NoError(t, err)
	assert.False(t, seen(t, s, mail))
	assert.False(t, s.MessageSeen(0, 100))
	assert.False(t, s.MessageSeen(200, 100))
	assert.False(t, s.MovedSince("2026-12-01T00:00:00Z"))

	_, err = d.Exec(`DELETE FROM inbox_setup`)
	require.NoError(t, err)
	s, err = Load(context.Background(), d)
	require.NoError(t, err, "no row is no fresh start")
	assert.Zero(t, s.T)
}

func TestSnapshot_SeenByKeyAndVersion(t *testing.T) {
	d := db.OpenTestDB(t)
	s := loadAt(t, d, 1000)
	mail := Record{Source: SourceImap, AccountID: 2, Kind: KindMail, Ref: ImapRef(7, "INBOX", 41)}
	assert.Equal(t, "7:INBOX:41", mail.Ref)
	issue := Record{Source: SourceJira, AccountID: 3, Kind: KindIssue, Ref: "DEMO-1", Version: "v1"}
	comment := Record{Source: SourceLinear, AccountID: 4, Kind: KindComment, Ref: "c1"}
	for _, r := range []Record{mail, issue, comment} {
		assert.False(t, seen(t, s, r), "%+v", r)
		remember(t, d, r)
		assert.True(t, seen(t, s, r), "%+v", r)
		other := r
		other.AccountID++
		assert.False(t, seen(t, s, other), "another account: %+v", other)
	}
	issue.Version = "v2"
	assert.False(t, seen(t, s, issue), "a changed issue is news")
	comment.Version = "edited"
	assert.True(t, seen(t, s, comment), "a comment is seen for good")
}

// A Google event is found under any connected Google account and under 0; an
// event of a CalDAV calendar only under its own.
func TestSnapshot_GoogleEventUnderAnyAccount(t *testing.T) {
	d := db.OpenTestDB(t)
	s := loadAt(t, d, 1000)
	first, err := d.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com"})
	require.NoError(t, err)
	second, err := d.CreateGoogleAccount(db.GoogleAccount{Email: "b@example.com"})
	require.NoError(t, err)
	remember(t, d, Record{SourceGoogle, first, KindEvent, "ev1", "1|2|confirmed|yes"})
	remember(t, d, Record{SourceGoogle, 0, KindEvent, "ev2", "1|2|confirmed|unknown"})
	remember(t, d, Record{SourceCalendar, 7, KindEvent, "caldav:7:ev", "1|2|confirmed|yes"})

	assert.True(t, seen(t, s, Record{SourceGoogle, second, KindEvent, "ev1", "1|2|confirmed|yes"}))
	assert.True(t, seen(t, s, Record{SourceGoogle, 0, KindEvent, "ev1", "1|2|confirmed|yes"}))
	assert.False(t, seen(t, s, Record{SourceGoogle, first, KindEvent, "ev1", "1|3|confirmed|yes"}))
	assert.True(t, seen(t, s, Record{SourceGoogle, second, KindEvent, "ev2", "1|2|confirmed|yes"}), "unknown owner matches anything")
	assert.False(t, seen(t, s, Record{SourceGoogle, second, KindEvent, "ev2", "1|3|confirmed|yes"}), "the rest still counts")
	assert.False(t, seen(t, s, Record{SourceCalendar, 8, KindEvent, "caldav:7:ev", "1|2|confirmed|yes"}))
}

func queryPlan(t *testing.T, d *db.DB, query string, args ...any) string {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	return strings.Join(plan, "\n")
}

// Both lookups bind all four key columns: with fewer, a Google event would
// walk every remembered mail of the account.
func TestSeen_UsesThePrimaryKey(t *testing.T) {
	d := db.OpenTestDB(t)
	for name, c := range map[string]struct {
		query string
		args  []any
	}{
		"record":       {seenSQL, []any{"imap", 1, "mail", "x"}},
		"google event": {seenGoogleEventSQL, []any{"x"}},
	} {
		joined := queryPlan(t, d, c.query, c.args...)
		assert.Contains(t, joined, "(source=? AND account_id=? AND kind=? AND ref=?)", name)
		assert.NotContains(t, joined, "SCAN inbox_fresh_seen", name)
	}
}

func TestSnapshot_ReadErrorIsNotUnseen(t *testing.T) {
	d := db.OpenTestDB(t)
	s := loadAt(t, d, 1000)
	_, err := d.Exec(`ALTER TABLE inbox_fresh_seen RENAME TO inbox_fresh_seen_hidden`)
	require.NoError(t, err)
	_, err = s.Seen(context.Background(), Record{Source: SourceImap, AccountID: 1, Kind: KindMail, Ref: "x"})
	assert.Error(t, err)
	_, err = d.Exec(`ALTER TABLE inbox_setup RENAME TO inbox_setup_hidden`)
	require.NoError(t, err)
	_, err = Load(context.Background(), d)
	assert.Error(t, err)
}

func TestSnapshot_MessageSeen(t *testing.T) {
	s := &Snapshot{T: 1000}
	for _, c := range []struct {
		name             string
		syncedAt, tsUnix float64
		want             bool
	}{
		{"stored before", 999, 900, true},
		{"stored in the second of T", 1000, 900, false},
		{"stored after", 1001, 900, false},
		{"storing time not known", 900, 900, false},
		{"from before the column existed", 0, 900, true},
		{"unstamped, posted at T", 0, 1000, false},
	} {
		assert.Equal(t, c.want, s.MessageSeen(c.syncedAt, c.tsUnix), c.name)
	}
}

func TestSnapshot_MovedSince(t *testing.T) {
	s := &Snapshot{T: 1767225600} // 2026-01-01T00:00:00Z
	assert.False(t, s.MovedSince(""))
	assert.False(t, s.MovedSince("2025-12-31T23:59:59Z"))
	assert.True(t, s.MovedSince("2026-01-01T00:00:00Z"), "the second of T counts as new")
	assert.True(t, s.MovedSince("2026-01-01T02:30:00+02:00"))
	assert.False(t, s.MovedSince("2026-01-01T01:30:00+02:00"), "compared as moments")
	assert.True(t, s.MovedSince("not a time"))
}

func TestEventVersion_SameMomentOtherZone(t *testing.T) {
	me := []string{"me@example.com"}
	a := Event{Start: "2026-01-05T10:00:00Z", End: "2026-01-05T11:00:00Z", Status: "confirmed", Attendees: []string{"Me@Example.com"}}
	b := a
	b.Start, b.End = "2026-01-05T12:00:00+02:00", "2026-01-05T13:00:00+02:00"
	assert.Equal(t, "1767607200|1767610800|confirmed|yes", EventVersion(a, me))
	assert.Equal(t, EventVersion(a, me), EventVersion(b, me))

	b.Attendees = []string{"other@example.com"}
	assert.Equal(t, "1767607200|1767610800|confirmed|no", EventVersion(b, me))
	assert.Equal(t, "1767607200|1767610800|confirmed|unknown", EventVersion(b, nil))
	assert.Equal(t, "1767607200|1767610800|confirmed|unknown", EventVersion(b, []string{""}))
}

func TestEventVersion_AllDayIgnoresZone(t *testing.T) {
	a := Event{Start: "2026-01-05T00:00:00Z", End: "2026-01-06T00:00:00Z", Status: "confirmed", AllDay: true}
	b := a
	b.Start, b.End = "2026-01-05T00:00:00+02:00", "2026-01-06T00:00:00+02:00"
	assert.Equal(t, "2026-01-05|2026-01-06|confirmed|unknown", EventVersion(a, nil))
	assert.Equal(t, EventVersion(a, nil), EventVersion(b, nil))
}

func TestEventAccount(t *testing.T) {
	five := int64(5)
	for _, c := range []struct {
		calendar string
		account  *int64
		source   string
		want     int64
	}{
		{"caldav:7", nil, SourceCalendar, 7},
		{"ics:9", nil, SourceCalendar, 9},
		{"team@example.com", &five, SourceGoogle, 5},
		{"team@example.com", nil, SourceGoogle, 0},
	} {
		source, account := EventAccount(c.calendar, c.account)
		assert.Equal(t, c.source, source, c.calendar)
		assert.Equal(t, c.want, account, c.calendar)
	}
}
