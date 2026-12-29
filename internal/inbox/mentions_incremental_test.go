package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// These tests pin that Slack mention detection, run cycle by cycle with the
// inbox watermark advancing as Run advances it (INBOX-09, by stored time),
// surfaces the same messages as one run from the lookback start over the
// final data — and pin the two places where it deliberately does not.

const incrementalOwner = "1:U0OWNER"

// incrementalClock is the fixture's timeline: three daemon cycles an hour
// apart, the last one an hour ago. Batch k is stored ten minutes before
// cycle k's sync starts.
type incrementalClock struct{ now time.Time }

func (c incrementalClock) syncStart(k int) time.Time {
	return c.now.Add(-time.Duration(4-k) * time.Hour)
}

func (c incrementalClock) stored(k int) time.Time {
	return c.syncStart(k).Add(-10 * time.Minute)
}

// slackMessage is one fixture message: posted at posted, first stored at stored.
type slackMessage struct {
	channel, user, text, threadTS string
	posted, stored                time.Time
}

func (m slackMessage) ts() string {
	return fmt.Sprintf("%d.000100", m.posted.Unix())
}

func upsertSlack(t *testing.T, d *db.DB, msgs ...slackMessage) {
	t.Helper()
	for _, m := range msgs {
		require.NoError(t, d.UpsertMessage(db.Message{
			ChannelID: m.channel, TS: m.ts(), UserID: m.user, Text: m.text,
			ThreadTS: sql.NullString{String: m.threadTS, Valid: m.threadTS != ""},
			SyncedAt: float64(m.stored.Unix()),
		}))
	}
}

func tombstoneSlack(t *testing.T, d *db.DB, msgs ...slackMessage) {
	t.Helper()
	for _, m := range msgs {
		n, err := d.TombstoneSlackMessages([]db.SlackMessageKey{{ChannelID: m.channel, TS: m.ts()}})
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
}

// newIncrementalDB opens a database with Slack account 1 (the owner,
// U0OWNER) and account 2 (another identity), and their channels.
func newIncrementalDB(t *testing.T) (*db.DB, *Pipeline) {
	t.Helper()
	d := testDB(t)
	seedWorkspaceAndUser(t, d, incrementalOwner)
	_, err := d.CreateSlackAccount(db.SlackAccount{CurrentUserID: "2:U0ALT"})
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO channels (id, name, type) VALUES
		('1:C1', 'general', 'public'), ('1:C2', 'eng', 'public'), ('2:C9', 'other', 'public')`)
	require.NoError(t, err)
	return d, New(d, testConfig(), nil, log.New(io.Discard, "", 0))
}

// slackCycle runs one daemon cycle's Slack detection: the window from the
// stored watermark (the lookback start on a fresh file), then the clean-pass
// advance to syncStart − 30 min, exactly as Run does.
func slackCycle(t *testing.T, p *Pipeline, syncStart time.Time) {
	t.Helper()
	lastTS, _ := p.resolveWatermarkWindow("test")
	_, err := p.detectSlackAccounts(context.Background(), lastTS)
	require.NoError(t, err)
	ts, ok := decideWatermark(nil, syncStart)
	require.True(t, ok)
	p.advanceWatermark(ts, lastTS)
}

// surfacedMessages lists every message the inbox surfaced as
// "channel|ts|trigger", sorted: a thread item's own message, and every entry
// of a channel item's mentions list (the item's message is its newest entry).
func surfacedMessages(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT channel_id, message_ts, thread_ts, trigger_type, mentions, mentions_earlier FROM inbox_items`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var channel, ts, thread, trigger, mentions string
		var earlier int
		require.NoError(t, rows.Scan(&channel, &ts, &thread, &trigger, &mentions, &earlier))
		require.Zero(t, earlier, "fixtures stay under the mentions list cap")
		if thread != "" {
			out = append(out, channel+"|"+ts+"|"+trigger)
			continue
		}
		var list []db.InboxMention
		require.NoError(t, json.Unmarshal([]byte(mentions), &list))
		for _, m := range list {
			out = append(out, channel+"|"+m.TS+"|"+m.Trigger)
		}
	}
	require.NoError(t, rows.Err())
	sort.Strings(out)
	return out
}

func surfacedMention(m slackMessage) string {
	return m.channel + "|" + m.ts() + "|mention"
}

// TestInboxMentions_IncrementalEqualsOnePass seeds three batches stored an
// hour apart, runs a cycle after each, and compares the surfaced messages
// with one cycle over the final data on a fresh file.
func TestInboxMentions_IncrementalEqualsOnePass(t *testing.T) {
	clock := incrementalClock{now: time.Now()}
	at := func(k, i int) (time.Time, time.Time) { // post time, stored time of batch k's i-th message
		return clock.stored(k).Add(time.Duration(i-60) * time.Second), clock.stored(k)
	}
	msg := func(k, i int, channel, user, text, thread string) slackMessage {
		posted, stored := at(k, i)
		return slackMessage{channel: channel, user: user, text: text, threadTS: thread, posted: posted, stored: stored}
	}

	parent := msg(1, 0, "1:C1", "1:U0A", "thread start", "")
	parent.threadTS = parent.ts()
	strict1 := msg(1, 1, "1:C1", "1:U0A", "hi <@U0OWNER> please look", "")
	piped1 := msg(1, 2, "1:C1", "1:U0A", "<@U0OWNER|Owner> thoughts?", parent.ts())
	prefixOnly := msg(1, 3, "1:C2", "1:U0A", "ping <@U0OWNERX> and <@U0OWNERX|X>", "")
	otherAccount := msg(1, 4, "2:C9", "2:U0B", "<@U0OWNER> in another workspace", "")
	ownMessage := msg(1, 5, "1:C1", incrementalOwner, "note to self <@U0OWNER>", "")
	batch1 := []slackMessage{parent, strict1, piped1, prefixOnly, otherAccount, ownMessage}

	strict2 := msg(2, 1, "1:C1", "1:U0A", "second <@U0OWNER>", "")
	threadReply := msg(2, 2, "1:C1", "1:U0B", "<@U0OWNER> follow-up", parent.ts())
	collidingAndReal := msg(2, 3, "1:C2", "1:U0A", "<@U0OWNERX|X> and <@U0OWNER>", "")
	tombstoned := msg(2, 4, "1:C2", "1:U0A", "<@U0OWNER> deleted before any cycle", "")
	batch2 := []slackMessage{strict2, threadReply, collidingAndReal, tombstoned}

	// Stored in batch 3 but posted two days ago: found by its stored time.
	lateStored := slackMessage{channel: "1:C2", user: "1:U0B", text: "<@U0OWNER> from two days ago",
		posted: clock.now.Add(-48 * time.Hour), stored: clock.stored(3)}
	piped3 := msg(3, 1, "1:C1", "1:U0A", "<@U0OWNER|Owner> last one", "")
	batch3 := []slackMessage{lateStored, piped3}

	seed := func(d *db.DB, k int) {
		switch k {
		case 1:
			upsertSlack(t, d, batch1...)
		case 2:
			upsertSlack(t, d, batch2...)
			tombstoneSlack(t, d, tombstoned)
		case 3:
			upsertSlack(t, d, batch3...)
		}
	}

	incDB, inc := newIncrementalDB(t)
	for k := 1; k <= 3; k++ {
		seed(incDB, k)
		slackCycle(t, inc, clock.syncStart(k))
	}

	oneDB, one := newIncrementalDB(t)
	for k := 1; k <= 3; k++ {
		seed(oneDB, k)
	}
	slackCycle(t, one, clock.syncStart(3))

	want := []string{
		surfacedMention(strict1), surfacedMention(strict2), surfacedMention(piped3), // the #general channel item
		surfacedMention(threadReply),                                   // the thread item, at its latest reply
		surfacedMention(collidingAndReal), surfacedMention(lateStored), // the #eng channel item
	}
	sort.Strings(want)
	got := surfacedMessages(t, incDB)
	assert.Equal(t, want, got)
	assert.Equal(t, surfacedMessages(t, oneDB), got)
}

// A message detected and then tombstoned keeps its item (blanked by the
// tombstone, SRCDEL) through later cycles, whether it was found by the
// first of several cycles or by a single pass. A pass started only after
// the tombstone would not find it: neither scan reads a tombstone.
func TestInboxMentions_TombstoneAfterDetectionKeepsItem(t *testing.T) {
	clock := incrementalClock{now: time.Now()}
	m := slackMessage{channel: "1:C1", user: "1:U0A", text: "<@U0OWNER> can you check",
		posted: clock.stored(1).Add(-time.Minute), stored: clock.stored(1)}

	keptItem := func(d *db.DB) {
		t.Helper()
		assert.Equal(t, []string{surfacedMention(m)}, surfacedMessages(t, d))
		var snippet string
		require.NoError(t, d.QueryRow(`SELECT snippet FROM inbox_items WHERE channel_id = ? AND message_ts = ?`,
			m.channel, m.ts()).Scan(&snippet))
		assert.Empty(t, snippet, "the tombstone blanks the item's copy of the text")
	}

	incDB, inc := newIncrementalDB(t)
	upsertSlack(t, incDB, m)
	slackCycle(t, inc, clock.syncStart(1))
	tombstoneSlack(t, incDB, m)
	slackCycle(t, inc, clock.syncStart(2))
	slackCycle(t, inc, clock.syncStart(3))
	keptItem(incDB)

	oneDB, one := newIncrementalDB(t)
	upsertSlack(t, oneDB, m)
	slackCycle(t, one, clock.syncStart(2))
	tombstoneSlack(t, oneDB, m)
	slackCycle(t, one, clock.syncStart(3))
	keptItem(oneDB)

	lateDB, late := newIncrementalDB(t)
	upsertSlack(t, lateDB, m)
	tombstoneSlack(t, lateDB, m)
	slackCycle(t, late, clock.syncStart(3))
	assert.Empty(t, surfacedMessages(t, lateDB))
}

// An edit that adds the owner's mention to a message the watermark has
// already passed creates no item: the watermark is the message's first
// stored time, which an upsert never moves. This pins today's behaviour so
// a change to it is deliberate; only a pass from the lookback start (a fresh
// watermark) finds the edited message.
func TestInboxMentions_EditAddingMentionAfterWatermarkIsNotDetected(t *testing.T) {
	clock := incrementalClock{now: time.Now()}
	m := slackMessage{channel: "1:C1", user: "1:U0A", text: "draft, will tag someone",
		posted: clock.stored(1).Add(-time.Minute), stored: clock.stored(1)}

	d, p := newIncrementalDB(t)
	upsertSlack(t, d, m)
	slackCycle(t, p, clock.syncStart(1))
	slackCycle(t, p, clock.syncStart(2))
	lastTS, err := d.GetInboxLastProcessedTS()
	require.NoError(t, err)
	require.Greater(t, lastTS, float64(m.stored.Unix()), "the watermark has passed the message")

	m.text = "<@U0OWNER> this one is yours"
	m.stored = clock.now // an upsert keeps the first synced_at whatever it is handed
	upsertSlack(t, d, m)
	var synced float64
	require.NoError(t, d.QueryRow(`SELECT synced_at FROM messages WHERE channel_id = ? AND ts = ?`, m.channel, m.ts()).Scan(&synced))
	require.InDelta(t, float64(clock.stored(1).Unix()), synced, 0)

	slackCycle(t, p, clock.syncStart(3))
	assert.Empty(t, surfacedMessages(t, d), "the edit lands behind the watermark")

	require.NoError(t, d.SetInboxLastProcessedTS(0))
	slackCycle(t, p, clock.syncStart(3))
	assert.Equal(t, []string{surfacedMention(m)}, surfacedMessages(t, d), "a pass from the lookback start finds it")
}
