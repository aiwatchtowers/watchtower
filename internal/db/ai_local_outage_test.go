package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func addLocalSent(t *testing.T, d *DB, tag string, at time.Time) {
	t.Helper()
	require.NoError(t, d.AddLocalSent(LocalSent{
		At: at, Tag: tag, Sources: []string{"slack"}, Provider: "claude",
		Outage: "2026-03-10T11:00:00Z", Reason: "server_down",
	}))
}

func localSentTags(t *testing.T, d *DB, since time.Time) []string {
	t.Helper()
	sent, err := d.ListLocalSent(since)
	require.NoError(t, err)
	tags := []string{}
	for _, s := range sent {
		tags = append(tags, s.Tag)
	}
	return tags
}

func TestLocalOutage_OneRowOnly(t *testing.T) {
	d := openTestDB(t)
	_, ok, err := d.LocalOutage()
	require.NoError(t, err)
	assert.False(t, ok)

	first := LocalOutage{Since: localStateNow, Seen: localStateNow, Server: "http://localhost:1", Model: "a"}
	require.NoError(t, d.SaveLocalOutage(first))
	second := LocalOutage{Since: localStateNow.Add(time.Hour), Seen: localStateNow.Add(2 * time.Hour), Server: "http://localhost:2", Model: "b"}
	require.NoError(t, d.SaveLocalOutage(second))
	got, ok, err := d.LocalOutage()
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, second, got)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM ai_local_outage`))

	_, err = d.Exec(`INSERT INTO ai_local_outage (id, since, seen) VALUES (2, '', '')`)
	assert.ErrorContains(t, err, "CHECK constraint failed")

	require.NoError(t, d.ClearLocalOutage(context.Background()))
	_, ok, err = d.LocalOutage()
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestLocalOutage_ExtendsOnlyTheRowItKnows(t *testing.T) {
	d := openTestDB(t)
	o := LocalOutage{Since: localStateNow, Seen: localStateNow.Add(time.Minute), Server: "http://localhost:1", Model: "a"}
	later := localStateNow.Add(2 * time.Minute)
	extend := func(o LocalOutage) bool {
		extended, err := d.ExtendLocalOutage(o, later)
		require.NoError(t, err)
		return extended
	}
	assert.False(t, extend(o), "no row")

	require.NoError(t, d.SaveLocalOutage(o))
	for name, change := range map[string]func(*LocalOutage){
		"since":  func(o *LocalOutage) { o.Since = o.Since.Add(time.Second) },
		"seen":   func(o *LocalOutage) { o.Seen = o.Seen.Add(time.Second) },
		"server": func(o *LocalOutage) { o.Server = "http://localhost:2" },
		"model":  func(o *LocalOutage) { o.Model = "b" },
	} {
		other := o
		change(&other)
		assert.False(t, extend(other), "another %s", name)
	}
	assert.True(t, extend(o))
	got, _, err := d.LocalOutage()
	require.NoError(t, err)
	o.Seen = later
	assert.Equal(t, o, got)
}

// The daemon's start waits for this, and its connection may be in use.
func TestLocalOutage_ClearEndsWithItsContext(t *testing.T) {
	d := openTestDB(t)
	d.SetMaxOpenConns(1)
	conn, err := d.Conn(context.Background())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, d.ClearLocalOutage(ctx), context.DeadlineExceeded)
}

// Nor does it wait out the 5 s busy_timeout behind another process's write.
func TestLocalOutage_ClearDoesNotWaitOutABusyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	defer func() { _ = d.Close() }()
	require.NoError(t, d.SaveLocalOutage(LocalOutage{Since: localStateNow, Seen: localStateNow}))
	other, err := Open(path)
	require.NoError(t, err)
	defer func() { _ = other.Close() }()
	tx, err := other.Begin() // takes the write lock
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	assert.Error(t, d.ClearLocalOutage(ctx))
	assert.Less(t, time.Since(began), 2*time.Second)

	require.NoError(t, tx.Rollback())
	assert.Equal(t, busyTimeoutMS, count(t, d, `PRAGMA busy_timeout`), "later writes wait as before")
	ctx, cancel = context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, d.ClearLocalOutage(ctx))
	assert.Equal(t, busyTimeoutMS, count(t, d, `PRAGMA busy_timeout`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM ai_local_outage`))
}

// The daemon clears after every look that finds the model: that must not take
// the write lock when there is no outage.
func TestLocalOutage_ClearWithoutARowWritesNothing(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.SetReadOnly())
	require.NoError(t, d.ClearLocalOutage(context.Background()))
}

func TestLocalOutage_UnreadableTimeIsAnError(t *testing.T) {
	for name, row := range map[string]string{
		"since": `('yesterday', '2026-03-10T12:00:00Z')`,
		"seen":  `('2026-03-10T12:00:00Z', '')`,
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			_, err := d.Exec(`INSERT INTO ai_local_outage (since, seen) VALUES ` + row)
			require.NoError(t, err)
			_, ok, err := d.LocalOutage()
			assert.ErrorContains(t, err, name)
			assert.False(t, ok)
		})
	}
}

// The owner travels: a time written in one zone reads back as the same moment.
func TestLocalOutage_TimesSurviveAZoneChange(t *testing.T) {
	d := openTestDB(t)
	east, west := time.FixedZone("east", 9*3600), time.FixedZone("west", -7*3600)
	require.NoError(t, d.SaveLocalOutage(LocalOutage{Since: localStateNow.In(east), Seen: localStateNow.Add(time.Minute).In(west)}))
	got, ok, err := d.LocalOutage()
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, LocalOutage{Since: localStateNow, Seen: localStateNow.Add(time.Minute)}, got)

	// Sorted and counted by moment, not by the zone's wall clock.
	addLocalSent(t, d, "earlier", localStateNow.In(east))
	addLocalSent(t, d, "later", localStateNow.Add(time.Minute).In(west))
	assert.Equal(t, []string{"later", "earlier"}, localSentTags(t, d, localStateNow.In(west)))
	n, err := d.CountLocalSent(localStateNow.Add(time.Minute).In(east))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestLocalSent_RoundTripNewestFirst(t *testing.T) {
	d := openTestDB(t)
	sent, err := d.ListLocalSent(time.Time{})
	require.NoError(t, err)
	assert.NotNil(t, sent)
	assert.Empty(t, sent)

	a := LocalSent{
		At: localStateNow, Tag: "briefing.daily", Sources: []string{"slack", "email"}, Provider: "claude",
		Outage: "2026-03-10T11:00:00Z", Reason: "server_down",
	}
	b := a
	b.Provider, b.Reason, b.Sources = "codex", "model_missing", nil
	require.NoError(t, d.AddLocalSent(a))
	require.NoError(t, d.AddLocalSent(b)) // the same second: the later entry is the newer one
	a.ID, b.ID, b.Sources = 1, 2, []string{}
	sent, err = d.ListLocalSent(localStateNow)
	require.NoError(t, err)
	assert.Equal(t, []LocalSent{b, a}, sent)
}

func TestLocalSent_InOutage(t *testing.T) {
	d := openTestDB(t)
	since := time.Date(2026, 3, 10, 11, 0, 0, 0, time.UTC) // addLocalSent's outage
	in := func(o LocalOutage) bool {
		sent, err := d.SentInOutage(o)
		require.NoError(t, err)
		return sent
	}
	assert.False(t, in(LocalOutage{Since: since}))
	addLocalSent(t, d, "digest.channel", localStateNow)
	assert.True(t, in(LocalOutage{Since: since.In(time.FixedZone("east", 9*3600))}))
	assert.False(t, in(LocalOutage{Since: since.Add(time.Second)}))
}

func TestLocalSent_ReasonIsChecked(t *testing.T) {
	d := openTestDB(t)
	err := d.AddLocalSent(LocalSent{At: localStateNow, Tag: "t", Provider: "claude", Reason: "other"})
	assert.ErrorContains(t, err, "CHECK constraint failed")
}

// A call whose entry cannot be written is not sent, so the failure must show.
func TestLocalSent_AddFailsOnAReadOnlyDatabase(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.SetReadOnly())
	err := d.AddLocalSent(LocalSent{At: localStateNow, Tag: "t", Provider: "claude", Reason: "server_down"})
	assert.ErrorContains(t, err, "readonly")
}

func TestLocalSent_PruneKeeps29Days(t *testing.T) {
	d := openTestDB(t)
	day := 24 * time.Hour
	addLocalSent(t, d, "31d", localStateNow.Add(-31*day))
	addLocalSent(t, d, "29d", localStateNow.Add(-29*day))
	require.NoError(t, d.PruneLocalSent(localStateNow.Add(-30*day)))
	assert.Equal(t, []string{"29d"}, localSentTags(t, d, time.Time{}))
}

func TestLocalSent_CountAtTheSevenDayEdge(t *testing.T) {
	d := openTestDB(t)
	week := localStateNow.Add(-7 * 24 * time.Hour)
	addLocalSent(t, d, "just outside", week.Add(-time.Second))
	addLocalSent(t, d, "on the edge", week)
	addLocalSent(t, d, "inside", week.Add(time.Second))
	n, err := d.CountLocalSent(week)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

// The tables name no account and no message, so a purge has nothing to delete.
func TestLocalOutage_AccountPurgeLeavesBothTables(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.SaveLocalOutage(LocalOutage{Since: localStateNow, Seen: localStateNow}))
	addLocalSent(t, d, "digest.channel", localStateNow)
	for _, src := range purgeSources {
		drainPurge(t, d, src, 1, 500)
	}
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM ai_local_outage`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM ai_local_sent`))
}
