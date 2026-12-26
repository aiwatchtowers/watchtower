package journal

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
)

// emojiRow is a custom_emojis upsert; a nil url breaks url's NOT NULL.
func emojiRow(name string, url any, order int) Row {
	return Row{Table: "custom_emojis", Op: "upsert", NKey: json.RawMessage(`["` + name + `"]`),
		Cols: map[string]any{"name": name, "url": url}, AcctTag: peer.NoAccountTag, Order: order}
}

func TestAOHApplySkipsRowTheDatabaseRefuses(t *testing.T) {
	a := aohDB(t)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag},
		Rows: []Row{emojiRow("one", "u1", 0), emojiRow("bad", nil, 1), emojiRow("two", "u2", 2)}}
	res := apply(t, a, atAOH, b)
	assert.Equal(t, ApplyResult{Applied: true, Skipped: 1}, res, "the bad row never wedges the writer")
	assert.Equal(t, "one,two", str(t, a, `SELECT group_concat(name, ',') FROM (SELECT name FROM custom_emojis ORDER BY name)`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_applied WHERE applied_seq = 1`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped
		WHERE writer_host = ? AND baseline_id = ? AND seq = 1 AND tbl = 'custom_emojis' AND nkey = '["bad"]' AND reason = 'row_error' AND detail LIKE '%NOT NULL%'`,
		testHost, testBaseline))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log`), "neither the rows nor the skip record are journalled")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applying`))

	// A repeat is a no-op: no second skip record.
	assert.Equal(t, ApplyResult{Applied: true}, apply(t, a, atAOH, b))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped`))
}

// The orphan bound runs from the resend ask, in relay time: a seq saved
// long ago (a host back after days) still waits OrphanAfter once its resend
// is asked, so the resend has the time to land.
func TestAOHApplySkipsOrphansAnHourAfterTheResendAsk(t *testing.T) {
	a := aohDB(t)
	saved := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	asked := saved.Add(72 * time.Hour)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag}, SavedAt: saved,
		Rows: []Row{
			emojiRow("acme", "u", 0),
			{Table: "pipeline_steps", Op: "upsert", NKey: json.RawMessage(`["host-a",7]`), Cols: map[string]any{"run_id": json.RawMessage(`["host-a",9]`), "step": json.Number("1"), "total": json.Number("1")}, AcctTag: peer.NoAccountTag, Order: 1},
		}}
	for _, tc := range []struct {
		name  string
		now   time.Time
		asked time.Time
	}{
		{"old seq, resend just asked", asked.Add(time.Minute), asked},
		{"young wait since the ask", asked.Add(OrphanAfter), asked},
		{"old wait, no resend asked", asked.Add(2 * OrphanAfter), time.Time{}},
		{"resend asked, no relay time", time.Time{}, asked},
	} {
		b.RelayNow, b.ResendAskedAt = tc.now, tc.asked
		assert.Equal(t, ApplyResult{Waiting: WaitMissingParent}, apply(t, a, atAOH, b), tc.name)
		assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM custom_emojis`), tc.name)
	}

	b.RelayNow, b.ResendAskedAt = asked.Add(OrphanAfter+time.Second), asked
	assert.Equal(t, ApplyResult{Applied: true, Skipped: 1}, apply(t, a, atAOH, b), "an hour past the resend ask, the orphan is skipped")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM custom_emojis`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM pipeline_steps`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped WHERE tbl = 'pipeline_steps' AND nkey = '["host-a",7]' AND reason = 'orphan'`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_applied WHERE applied_seq = 1`))
}

// A FOREIGN KEY failure is a parent this host does not hold (a channel not
// synced here yet), not a refused row: the batch waits for it like any
// missing parent, and only past the orphan bound is the row skipped, as
// 'orphan'.
func TestAOHApplyForeignKeyFailureIsAMissingParent(t *testing.T) {
	a := aohDB(t)
	mustExec(t, a, `PRAGMA foreign_keys = ON`)
	asked := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag, tagOf("slack", 3)},
		Rows: []Row{
			emojiRow("acme", "u", 0),
			{Table: "channel_settings", Op: "upsert", NKey: json.RawMessage(`["3:C9"]`), Cols: map[string]any{"channel_id": "3:C9", "is_favorite": json.Number("1")}, AcctTag: tagOf("slack", 3), Order: 0},
		}}
	assert.Equal(t, ApplyResult{Waiting: WaitMissingParent}, apply(t, a, atAOH, b), "the channel may still come")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM custom_emojis`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped`), "no row_error")

	b.RelayNow, b.ResendAskedAt = asked.Add(OrphanAfter+time.Second), asked
	assert.Equal(t, ApplyResult{Applied: true, Skipped: 1}, apply(t, a, atAOH, b))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM custom_emojis`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM channel_settings`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped WHERE tbl = 'channel_settings' AND reason = 'orphan'`))
}

// A deletion refused by a FOREIGN KEY is no missing parent: local
// children hold the row (calendar_events.calendar_id has no ON DELETE),
// no later record brings them away, so it is skipped as row_error at once.
func TestAOHApplyForeignKeyFailureOnDeleteIsARowError(t *testing.T) {
	a := aohDB(t)
	unlogged(t, a, `INSERT INTO calendar_calendars (id, name, account_id) VALUES ('cal-a', 'A', 3)`)
	unlogged(t, a, `INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES ('ev-1', 'cal-a', '2026-12-02T10:00:00Z', '2026-12-02T11:00:00Z')`)
	mustExec(t, a, `PRAGMA foreign_keys = ON`)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{tagOf("google", 3)},
		Rows: []Row{{Table: "calendar_calendars", Op: "delete", NKey: json.RawMessage(`["cal-a"]`), AcctTag: tagOf("google", 3), Order: 0}}}
	assert.Equal(t, ApplyResult{Applied: true, Skipped: 1}, apply(t, a, atAOH, b), "no wait for a parent")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM calendar_calendars`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped WHERE tbl = 'calendar_calendars' AND reason = 'row_error'`))
}

// A deletion refused by a FOREIGN KEY is retried within the batch: the
// calendar's delete ordered before its events' deletes in one seq goes
// through once they are applied, never a row_error and never a wait.
func TestAOHApplyForeignKeyDeleteRetriedWithinBatch(t *testing.T) {
	a := aohDB(t)
	unlogged(t, a, `INSERT INTO calendar_calendars (id, name, account_id) VALUES ('cal-a', 'A', 3)`)
	unlogged(t, a, `INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES ('ev-1', 'cal-a', '2026-12-02T10:00:00Z', '2026-12-02T11:00:00Z')`)
	mustExec(t, a, `PRAGMA foreign_keys = ON`)
	tag := tagOf("google", 3)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{tag},
		Rows: []Row{
			{Table: "calendar_calendars", Op: "delete", NKey: json.RawMessage(`["cal-a"]`), AcctTag: tag, Order: 0},
			{Table: "calendar_events", Op: "delete", NKey: json.RawMessage(`["ev-1"]`), AcctTag: tag, Order: 1},
		}}
	assert.Equal(t, ApplyResult{Applied: true}, apply(t, a, atAOH, b))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM calendar_calendars`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM calendar_events`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped`))
}

func TestAOHApplyFailsOnErrorsThatAreNotTheRow(t *testing.T) {
	a := aohDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag},
		Rows: []Row{emojiRow("one", "u1", 0)}}
	_, err := Apply(ctx, a, atAOH, b, sameAccounts{})
	require.Error(t, err, "a closed host is no row error: nothing is skipped")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applied`))
}
