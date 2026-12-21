package db

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	watchtowerslack "watchtower/internal/slack"
)

func setupStatsTestData(t *testing.T, db *DB) {
	t.Helper()

	// Create channels
	require.NoError(t, db.UpsertChannel(Channel{
		ID: "C1", Name: "general", Type: "public", IsMember: true, NumMembers: 10,
	}))
	require.NoError(t, db.UpsertChannel(Channel{
		ID: "C2", Name: "bot-alerts", Type: "public", IsMember: true, NumMembers: 5,
	}))
	require.NoError(t, db.UpsertChannel(Channel{
		ID: "C3", Name: "old-project", Type: "public", IsMember: true, NumMembers: 3,
	}))
	require.NoError(t, db.UpsertChannel(Channel{
		ID: "C4", Name: "dm-channel", Type: "dm", IsMember: true,
		DMUserID: sql.NullString{String: "U2", Valid: true},
	}))

	// Create users
	_, err := db.Exec(`INSERT INTO users (id, name, is_bot) VALUES ('U1', 'alice', 0)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, name, is_bot) VALUES ('U2', 'bob', 0)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, name, is_bot) VALUES ('UBOT', 'alertbot', 1)`)
	require.NoError(t, err)

	// Messages in C1 (general): alice posts, bob posts, alice is mentioned
	for i := range 20 {
		userID := "U2"
		text := "hello from bob"
		if i < 5 {
			userID = "U1"
			text = "hello from alice"
		}
		if i == 10 {
			text = "hey <@U1> check this"
		}
		if i == 11 {
			text = "also <@U1> fyi"
		}
		ts := 1700000000.0 + float64(i)
		_, err := db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES (?, ?, ?, ?)`,
			"C1", tsStr(ts), userID, text)
		require.NoError(t, err)
	}

	// Messages in C2 (bot-alerts): all from bot
	for i := range 60 {
		ts := 1700000000.0 + float64(i)
		_, err := db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES (?, ?, ?, ?)`,
			"C2", tsStr(ts), "UBOT", "alert: something")
		require.NoError(t, err)
	}

	// Messages in C3 (old-project): some from bob, old activity
	for i := range 10 {
		ts := 1600000000.0 + float64(i) // old
		_, err := db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES (?, ?, ?, ?)`,
			"C3", tsStr(ts), "U2", "old msg")
		require.NoError(t, err)
	}

	// Add watch on C1
	_, err = db.Exec(`INSERT INTO watch_list (entity_type, entity_id, entity_name) VALUES ('channel', 'C1', 'general')`)
	require.NoError(t, err)
}

func tsStr(ts float64) string {
	sec := int64(ts)
	frac := int64((ts - float64(sec)) * 1e6)
	return fmt.Sprintf("%d.%06d", sec, frac)
}

func TestGetChannelStats(t *testing.T) {
	db := openTestDB(t)
	setupStatsTestData(t, db)

	stats, err := db.GetChannelStats("U1")
	require.NoError(t, err)
	require.NotEmpty(t, stats)

	// Find C1 (general)
	var c1 *ChannelStatRow
	for i := range stats {
		if stats[i].ChannelID == "C1" {
			c1 = &stats[i]
			break
		}
	}
	require.NotNil(t, c1, "C1 should be in stats")
	assert.Equal(t, "general", c1.ChannelName)
	assert.Equal(t, 20, c1.TotalMsgs)
	assert.Equal(t, 5, c1.UserMsgs)
	assert.Equal(t, 2, c1.Mentions)
	assert.True(t, c1.IsWatched)
	assert.False(t, c1.IsMuted)
	assert.Equal(t, 0, c1.BotMsgs)

	// Find C2 (bot-alerts)
	var c2 *ChannelStatRow
	for i := range stats {
		if stats[i].ChannelID == "C2" {
			c2 = &stats[i]
			break
		}
	}
	require.NotNil(t, c2, "C2 should be in stats")
	assert.Equal(t, 60, c2.TotalMsgs)
	assert.Equal(t, 60, c2.BotMsgs)
	assert.InDelta(t, 1.0, c2.BotRatio, 0.01)
	assert.Equal(t, 0, c2.UserMsgs)
}

// TestGetChannelStats_MentionCountNamespacedUserID pins the same
// reduce-before-LIKE fix as FindPendingMentions: currentUserID is namespaced
// ("1:U1") but messages.text carries Slack's raw mention markup ("<@U1>")
// untouched, since it is source data no migration rewrites. The channel is
// namespaced too (migration 00048 rewrote channel_id along with user_id),
// matching currentUserID's own account so the account-scoping fix (audit F2)
// does not suppress this mention.
func TestGetChannelStats_MentionCountNamespacedUserID(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "1:C1", Name: "general", Type: "public"}))

	_, err := db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1000.001', '1:U2', 'hey <@U1> check this')`)
	require.NoError(t, err)

	stats, err := db.GetChannelStats("1:U1")
	require.NoError(t, err)

	var c1 *ChannelStatRow
	for i := range stats {
		if stats[i].ChannelID == "1:C1" {
			c1 = &stats[i]
			break
		}
	}
	require.NotNil(t, c1, "1:C1 should be in stats")
	assert.Equal(t, 1, c1.Mentions)
}

// TestGetChannelStats_MentionCountScopedToAccount pins the account-scoping
// half of the fix (audit F2): a raw <@U…> mention markup carries no account
// discriminator, so a channel in a DIFFERENT connected account whose raw
// mention text happens to collide with this owner's raw id must not count
// toward this owner's mention total in that channel.
func TestGetChannelStats_MentionCountScopedToAccount(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "1:C1", Name: "acct1-general", Type: "public"}))
	require.NoError(t, db.UpsertChannel(Channel{ID: "2:C1", Name: "acct2-general", Type: "public"}))

	// A real mention of the account-1 owner in their own account.
	_, err := db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1000.001', '1:U2', 'hey <@U1> check this')`)
	require.NoError(t, err)
	// An account-2 message mentioning the same raw id in a DIFFERENT
	// account's channel — refers to a different person (2:U1), not the
	// account-1 owner.
	_, err = db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('2:C1', '1000.002', '2:U2', 'hey <@U1> different workspace')`)
	require.NoError(t, err)

	stats, err := db.GetChannelStats("1:U1")
	require.NoError(t, err)

	byID := map[string]*ChannelStatRow{}
	for i := range stats {
		byID[stats[i].ChannelID] = &stats[i]
	}
	require.NotNil(t, byID["1:C1"])
	require.NotNil(t, byID["2:C1"])
	assert.Equal(t, 1, byID["1:C1"].Mentions, "the owner's own-account mention counts")
	assert.Equal(t, 0, byID["2:C1"].Mentions, "the other account's colliding raw-id mention must not attribute to this owner")
}

// TestGetChannelStats_MentionCountPipeForm pins the pipe-form fix (audit F2):
// MentionPatterns returns two patterns — strict `<@U123>` and resolved
// `<@U123|Display Name>` — both must be counted, not just the strict one.
func TestGetChannelStats_MentionCountPipeForm(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "1:C1", Name: "general", Type: "public"}))

	_, err := db.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1000.001', '1:U2', 'hey <@U1|Owner Name> check this')`)
	require.NoError(t, err)

	stats, err := db.GetChannelStats("1:U1")
	require.NoError(t, err)

	var c1 *ChannelStatRow
	for i := range stats {
		if stats[i].ChannelID == "1:C1" {
			c1 = &stats[i]
			break
		}
	}
	require.NotNil(t, c1, "1:C1 should be in stats")
	assert.Equal(t, 1, c1.Mentions, "the pipe-form resolved mention must be counted too")
}

func TestGetChannelStats_EmptyUserID(t *testing.T) {
	db := openTestDB(t)
	_, err := db.GetChannelStats("")
	assert.Error(t, err)
}

func TestGetChannelStats_MutedAndFavorite(t *testing.T) {
	db := openTestDB(t)
	setupStatsTestData(t, db)

	require.NoError(t, db.SetMuteForLLM("C2", true))
	require.NoError(t, db.SetFavorite("C1", true))

	stats, err := db.GetChannelStats("U1")
	require.NoError(t, err)

	for _, s := range stats {
		switch s.ChannelID {
		case "C1":
			assert.True(t, s.IsFavorite)
			assert.False(t, s.IsMuted)
		case "C2":
			assert.True(t, s.IsMuted)
			assert.False(t, s.IsFavorite)
		}
	}
}

// A >= 90% bot channel is offered Stop syncing instead (ask #1359), so the
// mute candidate here is 80% bots.
func TestComputeRecommendations_MuteCandidate(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "bot-alerts", TotalMsgs: 60, UserMsgs: 0, Mentions: 0, BotRatio: 0.8},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	require.Len(t, recs, 1)
	assert.Equal(t, "mute", recs[0].Action)
	assert.Equal(t, "C1", recs[0].ChannelID)
}

func TestComputeRecommendations_MuteSkippedIfFavorite(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "bot-alerts", TotalMsgs: 60, UserMsgs: 0, BotRatio: 1.0, IsFavorite: true},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	// Should not suggest mute for a favorite channel
	for _, r := range recs {
		assert.NotEqual(t, "mute", r.Action)
	}
}

func TestComputeRecommendations_MuteSkippedIfAlreadyMuted(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "bot-alerts", TotalMsgs: 60, UserMsgs: 0, BotRatio: 1.0, IsMuted: true},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	for _, r := range recs {
		assert.NotEqual(t, "mute", r.Action)
	}
}

func TestComputeRecommendations_LeaveCandidate(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "old-project", ChannelType: "public", IsMember: true,
			TotalMsgs: 10, UserMsgs: 0, LastUserActivity: 1600000000},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	require.Len(t, recs, 1)
	assert.Equal(t, "leave", recs[0].Action)
}

func TestComputeRecommendations_LeaveSkippedForDM(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "dm", ChannelType: "dm", IsMember: true,
			TotalMsgs: 10, UserMsgs: 0},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	for _, r := range recs {
		assert.NotEqual(t, "leave", r.Action)
	}
}

// A channel already muted for the LLM gets no leave recommendation: the
// Desktop applies "leave" as a mute, and the old rule let it fire exactly when
// the mute rule stepped aside because the channel was already muted.
func TestComputeRecommendations_LeaveSkippedIfAlreadyMuted(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "muted", ChannelType: "public", IsMember: true,
			TotalMsgs: 10, UserMsgs: 0, IsMuted: true},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	for _, r := range recs {
		assert.NotEqual(t, "leave", r.Action)
	}
}

func TestComputeRecommendations_LeaveSkippedIfWatched(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "watched", ChannelType: "public", IsMember: true,
			TotalMsgs: 10, UserMsgs: 0, IsWatched: true},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	for _, r := range recs {
		assert.NotEqual(t, "leave", r.Action)
	}
}

func TestComputeRecommendations_FavoriteCandidate(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "team", TotalMsgs: 100, UserMsgs: 15, Mentions: 5},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	require.Len(t, recs, 1)
	assert.Equal(t, "favorite", recs[0].Action)
}

func TestComputeRecommendations_FavoriteForWatched(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "watched", TotalMsgs: 5, UserMsgs: 1, Mentions: 0, IsWatched: true},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	require.Len(t, recs, 1)
	assert.Equal(t, "favorite", recs[0].Action)
	assert.Equal(t, "watched channel", recs[0].Reason)
}

func TestComputeRecommendations_FavoriteSkippedIfAlreadyFavorite(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "team", TotalMsgs: 100, UserMsgs: 15, Mentions: 5, IsFavorite: true},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	for _, r := range recs {
		assert.NotEqual(t, "favorite", r.Action)
	}
}

func TestComputeRecommendations_HighVolumeNoParticipation(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "noisy", TotalMsgs: 50, UserMsgs: 0, Mentions: 0, BotRatio: 0.3},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	require.Len(t, recs, 1)
	assert.Equal(t, "mute", recs[0].Action)
	assert.Equal(t, "high volume with no participation", recs[0].Reason)
}

// --- Value Signals Tests ---

func TestGetChannelValueSignals_Empty(t *testing.T) {
	db := openTestDB(t)
	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	assert.Empty(t, signals)
}

func TestGetChannelValueSignals_Basic(t *testing.T) {
	db := openTestDB(t)

	// Setup: channel + workspace
	require.NoError(t, db.UpsertChannel(Channel{ID: "C1", Name: "general", Type: "public", IsMember: true}))
	_, err := db.Exec(`INSERT INTO workspace (id, name) VALUES ('T1', 'test')`)
	require.NoError(t, err)

	// Decision: insert digest + digest_topic with non-empty decisions
	_, err = db.Exec(`INSERT INTO digests (channel_id, period_from, period_to, type, summary, message_count) VALUES ('C1', ?, ?, 'channel', 'test', 5)`,
		float64(time.Now().Unix()-86400), float64(time.Now().Unix()))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO digest_topics (digest_id, idx, title, decisions) VALUES (1, 0, 'topic1', '[{"text":"do X"}]')`)
	require.NoError(t, err)

	// Track linked to C1
	_, err = db.Exec(`INSERT INTO tracks (text, channel_ids) VALUES ('track1', '["C1"]')`)
	require.NoError(t, err)

	// Task via digest
	_, err = db.Exec(`INSERT INTO targets (text, status, source_type, source_id, period_start, period_end) VALUES ('task1', 'todo', 'digest', '1', '2026-01-01', '2026-12-31')`)
	require.NoError(t, err)

	// Pending inbox
	_, err = db.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, status) VALUES ('C1', '1700000001.000100', 'U2', 'mention', 'pending')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	require.Contains(t, signals, "C1")

	vs := signals["C1"]
	assert.Equal(t, 1, vs.DecisionCount)
	assert.Equal(t, 1, vs.ActiveTrackCount)
	assert.Equal(t, 1, vs.TaskCount)
	assert.Equal(t, 1, vs.PendingInboxCount)
}

func TestGetChannelValueSignals_DecisionsOnly30Days(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "C1", Name: "general", Type: "public"}))

	// Old digest (60 days ago) — should NOT count
	_, err := db.Exec(`INSERT INTO digests (channel_id, period_from, period_to, type, summary, message_count) VALUES ('C1', ?, ?, 'channel', 'old', 5)`,
		float64(time.Now().Unix()-86400*60), float64(time.Now().Unix()-86400*31))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO digest_topics (digest_id, idx, title, decisions) VALUES (1, 0, 'old', '[{"text":"old decision"}]')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	assert.Empty(t, signals) // old digest should not count
}

func TestGetChannelValueSignals_TrackMultiChannel(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "C1", Name: "ch1", Type: "public"}))
	require.NoError(t, db.UpsertChannel(Channel{ID: "C2", Name: "ch2", Type: "public"}))

	_, err := db.Exec(`INSERT INTO tracks (text, channel_ids) VALUES ('cross-channel', '["C1","C2"]')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	require.Contains(t, signals, "C1")
	require.Contains(t, signals, "C2")
	assert.Equal(t, 1, signals["C1"].ActiveTrackCount)
	assert.Equal(t, 1, signals["C2"].ActiveTrackCount)
}

// TestGetChannelValueSignals_TrackNamespacedIDMatches pins the track_channels
// join (json_each(tracks.channel_ids) against channels.id): tracks.channel_ids
// is a JSON blob backfilled to the "1:<rawID>" shape by migration 00054, while
// channels.id is a scalar column that is always namespaced — the join only
// succeeds when both sides carry the same prefix.
func TestGetChannelValueSignals_TrackNamespacedIDMatches(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "1:C100", Name: "general", Type: "public"}))

	_, err := db.Exec(`INSERT INTO tracks (text, channel_ids) VALUES ('track1', '["1:C100"]')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	require.Contains(t, signals, "1:C100")
	assert.Equal(t, 1, signals["1:C100"].ActiveTrackCount)
}

// TestGetChannelValueSignals_TrackBareIDNeverJoins is the negative twin: a
// channel_ids blob that was never namespaced (still bare "C200") can never
// join the namespaced channels.id, so the channel silently loses its track
// count instead of erroring — the channel drops out of the signals map
// entirely rather than surfacing with a wrong or zero count. This must fail
// if the join ever becomes namespace-tolerant by accident.
func TestGetChannelValueSignals_TrackBareIDNeverJoins(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "1:C200", Name: "old-project", Type: "public"}))

	_, err := db.Exec(`INSERT INTO tracks (text, channel_ids) VALUES ('track2', '["C200"]')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	assert.NotContains(t, signals, "1:C200")
}

func TestGetChannelValueSignals_TaskViaDigest(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "C1", Name: "general", Type: "public"}))

	_, err := db.Exec(`INSERT INTO digests (channel_id, period_from, period_to, type, summary, message_count) VALUES ('C1', 1700000000, 1700086400, 'channel', 'test', 5)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO targets (text, status, source_type, source_id, period_start, period_end) VALUES ('do X', 'in_progress', 'digest', '1', '2026-01-01', '2026-12-31')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	require.Contains(t, signals, "C1")
	assert.Equal(t, 1, signals["C1"].TaskCount)
}

func TestGetChannelValueSignals_TaskViaInbox(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "C1", Name: "general", Type: "public"}))

	_, err := db.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, status) VALUES ('C1', '1700000001.000100', 'U2', 'mention', 'resolved')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO targets (text, status, source_type, source_id, period_start, period_end) VALUES ('reply', 'blocked', 'inbox', '1', '2026-01-01', '2026-12-31')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	require.Contains(t, signals, "C1")
	assert.Equal(t, 1, signals["C1"].TaskCount)
}

func TestGetChannelValueSignals_InboxOnlyPending(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, db.UpsertChannel(Channel{ID: "C1", Name: "general", Type: "public"}))

	_, err := db.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, status) VALUES ('C1', '1700000001.000100', 'U2', 'mention', 'pending')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, status) VALUES ('C1', '1700000002.000100', 'U3', 'mention', 'resolved')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, status) VALUES ('C1', '1700000003.000100', 'U4', 'mention', 'dismissed')`)
	require.NoError(t, err)

	signals, err := db.GetChannelValueSignals()
	require.NoError(t, err)
	require.Contains(t, signals, "C1")
	assert.Equal(t, 1, signals["C1"].PendingInboxCount) // only pending
}

// --- Recommendation with Value Signals Tests ---

func TestRecommendations_MuteBlockedByInbox(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "noisy", TotalMsgs: 60, UserMsgs: 0, Mentions: 0, BotRatio: 0.8},
	}
	signals := map[string]ChannelValueSignals{
		"C1": {PendingInboxCount: 1},
	}
	recs := ComputeRecommendations(stats, "U1", signals)
	for _, r := range recs {
		assert.NotEqual(t, "mute", r.Action, "mute should be blocked by pending inbox")
	}
}

func TestRecommendations_MuteBlockedByTask(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "noisy", TotalMsgs: 60, UserMsgs: 0, Mentions: 0, BotRatio: 0.8},
	}
	signals := map[string]ChannelValueSignals{
		"C1": {TaskCount: 2},
	}
	recs := ComputeRecommendations(stats, "U1", signals)
	for _, r := range recs {
		assert.NotEqual(t, "mute", r.Action, "mute should be blocked by active tasks")
	}
}

func TestRecommendations_LeaveBlockedByTrack(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "old", ChannelType: "public", IsMember: true, TotalMsgs: 10, UserMsgs: 0},
	}
	signals := map[string]ChannelValueSignals{
		"C1": {ActiveTrackCount: 1},
	}
	recs := ComputeRecommendations(stats, "U1", signals)
	for _, r := range recs {
		assert.NotEqual(t, "leave", r.Action, "leave should be blocked by active track")
	}
}

func TestRecommendations_LeaveBlockedByDecisions(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "old", ChannelType: "public", IsMember: true, TotalMsgs: 10, UserMsgs: 0},
	}
	signals := map[string]ChannelValueSignals{
		"C1": {DecisionCount: 3},
	}
	recs := ComputeRecommendations(stats, "U1", signals)
	for _, r := range recs {
		assert.NotEqual(t, "leave", r.Action, "leave should be blocked by >=3 decisions")
	}
}

func TestRecommendations_FavoriteBoostedByDecisions(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "valuable", TotalMsgs: 20, UserMsgs: 2, Mentions: 0},
	}
	signals := map[string]ChannelValueSignals{
		"C1": {DecisionCount: 5},
	}
	recs := ComputeRecommendations(stats, "U1", signals)
	require.Len(t, recs, 1)
	assert.Equal(t, "favorite", recs[0].Action)
	assert.Contains(t, recs[0].Reason, "high-value")
}

func TestRecommendations_FavoriteBoostedByTracks(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "tracked", TotalMsgs: 20, UserMsgs: 2, Mentions: 0},
	}
	signals := map[string]ChannelValueSignals{
		"C1": {ActiveTrackCount: 2},
	}
	recs := ComputeRecommendations(stats, "U1", signals)
	require.Len(t, recs, 1)
	assert.Equal(t, "favorite", recs[0].Action)
	assert.Contains(t, recs[0].Reason, "high-value")
}

func TestRecommendations_NilSignals(t *testing.T) {
	stats := []ChannelStatRow{
		{ChannelID: "C1", ChannelName: "bot-alerts", TotalMsgs: 60, UserMsgs: 0, Mentions: 0, BotRatio: 1.0},
	}
	recs := ComputeRecommendations(stats, "U1", nil)
	require.Len(t, recs, 1)
	// No signals at all count as none: a 100% bot channel is offered Stop
	// syncing directly, not Mute (ask #1359).
	assert.Equal(t, "exclude", recs[0].Action)
	assert.Equal(t, "100% bot messages, no value signals", recs[0].Reason)
}

// recommendationCaseStat is one stats row of channel_recommendation_cases.json,
// in the Swift ChannelStat's JSON keys.
type recommendationCaseStat struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	IsMember         bool     `json:"is_member"`
	TotalMessages    int      `json:"total_messages"`
	UserMessages     int      `json:"user_messages"`
	BotMessages      int      `json:"bot_messages"`
	BotRatio         float64  `json:"bot_ratio"`
	MentionCount     int      `json:"mention_count"`
	LastUserActivity float64  `json:"last_user_activity"`
	LastMention      float64  `json:"last_mention"`
	IsMutedForLLM    bool     `json:"is_muted_for_llm"`
	MutedAt          float64  `json:"muted_at"`
	IsSyncExcluded   bool     `json:"is_sync_excluded"`
	CatchupFrom      *float64 `json:"catchup_from"`
	IsFavorite       bool     `json:"is_favorite"`
	IsWatched        bool     `json:"is_watched"`
}

type recommendationCaseSignals struct {
	DecisionCount     int `json:"decision_count"`
	ActiveTrackCount  int `json:"active_track_count"`
	TaskCount         int `json:"task_count"`
	PendingInboxCount int `json:"pending_inbox_count"`
}

type recommendationCaseWant struct {
	ChannelID string `json:"channel_id"`
	Action    string `json:"action"`
	Reason    string `json:"reason"`
}

// TestComputeRecommendations_ExcludeCases pins the Stop syncing suggestion
// (and its interplay with mute, leave and favorite); the Swift twin reads
// the same cases.
func TestComputeRecommendations_ExcludeCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/channel_recommendation_cases.json")
	require.NoError(t, err)
	var file struct {
		Now   int64 `json:"now"`
		Cases []struct {
			Name    string                               `json:"name"`
			Stats   []recommendationCaseStat             `json:"stats"`
			Signals map[string]recommendationCaseSignals `json:"signals"`
			Want    []recommendationCaseWant             `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	require.NotEmpty(t, file.Cases)
	now := time.Unix(file.Now, 0)

	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			require.NotEmpty(t, c.Signals, "every case passes signals")
			var stats []ChannelStatRow
			for _, s := range c.Stats {
				stats = append(stats, ChannelStatRow{
					ChannelID: s.ID, ChannelName: s.Name, ChannelType: s.Type, IsMember: s.IsMember,
					TotalMsgs: s.TotalMessages, UserMsgs: s.UserMessages, BotMsgs: s.BotMessages, BotRatio: s.BotRatio,
					Mentions: s.MentionCount, LastUserActivity: s.LastUserActivity, LastMention: s.LastMention,
					IsMuted: s.IsMutedForLLM, MutedAt: s.MutedAt, IsSyncExcluded: s.IsSyncExcluded,
					CatchingUp: s.CatchupFrom != nil, IsFavorite: s.IsFavorite, IsWatched: s.IsWatched,
				})
			}
			signals := make(map[string]ChannelValueSignals, len(c.Signals))
			for id, v := range c.Signals {
				signals[id] = ChannelValueSignals(v)
			}
			got := []recommendationCaseWant{}
			for _, r := range computeRecommendationsAt(stats, signals, now) {
				got = append(got, recommendationCaseWant{ChannelID: r.ChannelID, Action: r.Action, Reason: r.Reason})
			}
			if c.Want == nil {
				c.Want = []recommendationCaseWant{}
			}
			assert.Equal(t, c.Want, got)
		})
	}
}

// TestGetChannelStats_SyncFields reads the Stop syncing inputs: the
// exclusion, the mute's start, a pending catch-up and the last mention.
func TestGetChannelStats_SyncFields(t *testing.T) {
	db := openTestDB(t)
	setupStatsTestData(t, db)
	require.NoError(t, db.SetSyncExcluded("C2", true, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)))
	_, err := db.Exec(`INSERT INTO channel_settings (channel_id, catchup_from, catchup_to) VALUES ('C3', 1600000000, 1600000500)`)
	require.NoError(t, err)

	stats, err := db.GetChannelStats("U1")
	require.NoError(t, err)
	byID := map[string]ChannelStatRow{}
	for _, s := range stats {
		byID[s.ChannelID] = s
	}
	assert.True(t, byID["C2"].IsSyncExcluded)
	assert.Equal(t, float64(time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC).Unix()), byID["C2"].MutedAt)
	assert.False(t, byID["C2"].CatchingUp)
	assert.True(t, byID["C3"].CatchingUp)
	assert.False(t, byID["C3"].IsSyncExcluded)
	assert.Zero(t, byID["C3"].MutedAt)
	assert.Equal(t, 1700000000.0+11, byID["C1"].LastMention, "the newest message mentioning U1")
	assert.Zero(t, byID["C2"].LastMention)
}

// referenceChannelStatsSQL is GetChannelStats's query before #1286, kept
// verbatim as the reference the rewrite must equal row for row.
const referenceChannelStatsSQL = `
		SELECT
			c.id,
			c.name,
			c.type,
			c.is_archived,
			c.is_member,
			c.num_members,
			COALESCE(ms.total_msgs, 0),
			COALESCE(ms.user_msgs, 0),
			COALESCE(ms.bot_msgs, 0),
			COALESCE(ms.mention_count, 0),
			ms.last_activity,
			ms.last_user_activity,
			ms.last_mention,
			COALESCE(cs.is_muted_for_llm, 0),
			CAST(strftime('%s', NULLIF(cs.muted_at, '')) AS REAL),
			COALESCE(cs.is_favorite, 0),
			CASE WHEN w.entity_id IS NOT NULL THEN 1 ELSE 0 END,
			COALESCE(cs.sync_excluded, 0),
			cs.catchup_from IS NOT NULL
		FROM channels c
		LEFT JOIN (
			SELECT
				m.channel_id,
				COUNT(*) AS total_msgs,
				SUM(CASE WHEN m.user_id = ? THEN 1 ELSE 0 END) AS user_msgs,
				SUM(CASE WHEN m.user_id = '' OR COALESCE(u.is_bot_override, u.is_bot) = 1 THEN 1 ELSE 0 END) AS bot_msgs,
				SUM(CASE WHEN m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?) THEN 1 ELSE 0 END) AS mention_count,
				MAX(m.ts_unix) AS last_activity,
				MAX(CASE WHEN m.user_id = ? THEN m.ts_unix END) AS last_user_activity,
				MAX(CASE WHEN m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?) THEN m.ts_unix END) AS last_mention
			FROM messages m
			LEFT JOIN users u ON u.id = m.user_id
			WHERE m.is_deleted = 0
			GROUP BY m.channel_id
		) ms ON ms.channel_id = c.id
		LEFT JOIN channel_settings cs ON cs.channel_id = c.id
		LEFT JOIN watch_list w ON w.entity_type = 'channel' AND w.entity_id = c.id
		ORDER BY COALESCE(ms.total_msgs, 0) DESC, c.name`

// referenceChannelStats runs referenceChannelStatsSQL with its own
// (pre-#1286) bindings, sorted by channel id.
func referenceChannelStats(t *testing.T, d *DB, owner string) []ChannelStatRow {
	t.Helper()
	strict, pipe := watchtowerslack.MentionPatterns(owner)
	prefix := accountPrefixOf(owner)
	rows, err := d.Query(referenceChannelStatsSQL, owner, prefix, strict, pipe, owner, prefix, strict, pipe)
	require.NoError(t, err)
	defer rows.Close()
	got, err := scanChannelStats(rows)
	require.NoError(t, err)
	return sortedStats(got)
}

func sortedStats(rows []ChannelStatRow) []ChannelStatRow {
	out := slices.Clone(rows)
	slices.SortFunc(out, func(a, b ChannelStatRow) int { return strings.Compare(a.ChannelID, b.ChannelID) })
	return out
}

// channelStatsFixture is testdata/channel_stats_cases.json: the database
// (users, channels, messages inserted in order, then updates applied in
// order so the search-index triggers run on edits, tombstones and heals) and
// the rows the reference query returns for owner. The Swift twin
// (ChannelStatsQueries.fetchAll) reads the same file.
type channelStatsFixture struct {
	Owner    string                `json:"owner"`
	Users    []channelStatsUser    `json:"users"`
	Channels []channelStatsChannel `json:"channels"`
	Messages []channelStatsMessage `json:"messages"`
	Updates  []channelStatsMessage `json:"updates"`
	Want     []channelStatsWant    `json:"want"`
}

type channelStatsUser struct {
	ID            string `json:"id"`
	IsBot         int    `json:"is_bot"`
	IsBotOverride *int   `json:"is_bot_override"`
}

type channelStatsChannel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// channelStatsMessage is a message row; as an update it sets text and
// is_deleted on the row with the same channel_id and ts (user_id unused).
type channelStatsMessage struct {
	ChannelID string `json:"channel_id"`
	TS        string `json:"ts"`
	UserID    string `json:"user_id,omitempty"`
	Text      string `json:"text"`
	IsDeleted int    `json:"is_deleted"`
}

// channelStatsWant is one expected row, by channel id; a time of 0 is none
// (SQL NULL).
type channelStatsWant struct {
	ChannelID        string  `json:"channel_id"`
	TotalMessages    int     `json:"total_messages"`
	UserMessages     int     `json:"user_messages"`
	BotMessages      int     `json:"bot_messages"`
	MentionCount     int     `json:"mention_count"`
	LastActivity     float64 `json:"last_activity"`
	LastUserActivity float64 `json:"last_user_activity"`
	LastMention      float64 `json:"last_mention"`
}

func wantFromStats(rows []ChannelStatRow) []channelStatsWant {
	out := make([]channelStatsWant, 0, len(rows))
	for _, s := range sortedStats(rows) {
		out = append(out, channelStatsWant{
			ChannelID: s.ChannelID, TotalMessages: s.TotalMsgs, UserMessages: s.UserMsgs,
			BotMessages: s.BotMsgs, MentionCount: s.Mentions, LastActivity: s.LastActivity,
			LastUserActivity: s.LastUserActivity, LastMention: s.LastMention,
		})
	}
	return out
}

// generateChannelStatsFixture builds a seeded random database: 30 channels
// over two accounts (one with no messages) plus a channel of odd ts strings
// and ids that porter stemming changes, Slack bots and humans with the
// override both ways, authors not in users and the empty author,
// tombstones, both mention forms, a lowercase mention, a prefix-colliding
// id, the owner's raw id as plain text, the raw id mentioned in the other
// account's channels, messages in a channel not in channels, and updates: an
// edit removing a mention, an edit adding one, a tombstone and a healed
// tombstone.
func generateChannelStatsFixture(seed uint64) channelStatsFixture {
	rng := rand.New(rand.NewPCG(seed, seed))
	one, two := 1, 0
	f := channelStatsFixture{
		Owner: "1:U0OWNER",
		Users: []channelStatsUser{
			{ID: "1:U0OWNER"},
			{ID: "1:U0OWNERX"},
			{ID: "1:UHUMAN1"},
			{ID: "1:UHUMAN2", IsBotOverride: &two},
			{ID: "1:UBOT1", IsBot: 1},
			{ID: "1:UBOT2", IsBot: 1, IsBotOverride: &two},
			{ID: "1:UHUMAN3", IsBotOverride: &one},
			{ID: "2:U0OWNER"},
			{ID: "2:UBOT3", IsBot: 1},
		},
	}
	types := []string{"public", "private", "dm", "group_dm"}
	for i := range 30 {
		acct := 1
		if i >= 20 {
			acct = 2
		}
		f.Channels = append(f.Channels, channelStatsChannel{
			ID: fmt.Sprintf("%d:C%02d", acct, i), Name: fmt.Sprintf("chan-%02d", i), Type: types[i%len(types)],
		})
	}
	authors := map[int][]string{
		1: {"1:U0OWNER", "1:U0OWNER", "1:U0OWNERX", "1:UHUMAN1", "1:UHUMAN2", "1:UBOT1", "1:UBOT2", "1:UHUMAN3", "1:UGHOST", ""},
		2: {"2:U0OWNER", "2:UBOT3", "2:UGHOST", ""},
	}
	texts := []string{
		"plain chatter",
		"hey <@U0OWNER> look at this",
		"cc <@U0OWNER|owner> thanks",
		"<@U0OWNERX> not the owner",
		"lowercase <@u0owner> still counts",
		"ping <@U0OWNER2|x> another id",
		"<@UHUMAN1> hi",
		"",
		"U0OWNER written as plain text",
		"mail U0OWNER@example.com",
		"<@U0OWNER>",
	}
	for n := range 600 {
		var ch string
		switch {
		case n%97 == 0:
			ch = "1:C99" // not in channels
		default:
			ch = f.Channels[rng.IntN(29)].ID // C29 (account 2) never gets a message
		}
		acct := 1
		if strings.HasPrefix(ch, "2:") {
			acct = 2
		}
		m := channelStatsMessage{
			ChannelID: ch,
			TS:        fmt.Sprintf("%d.%06d", 1700000000+rng.IntN(3_000_000), n),
			UserID:    authors[acct][rng.IntN(len(authors[acct]))],
			Text:      texts[rng.IntN(len(texts))],
		}
		switch r := rng.IntN(100); {
		case r < 5:
			m.IsDeleted, m.Text = 1, "" // a tombstone
		case r < 7:
			m.IsDeleted = 1 // a deleted row whose text was not blanked
		}
		f.Messages = append(f.Messages, m)
	}
	// A channel of odd ts strings (no fraction, short and long digit counts,
	// a leading zero: text order differs from numeric order), and ids that
	// porter stemming changes: U0OWNERS and U0OWNERED stem to the owner's
	// own stem (u0own), so they are search-index candidates the exact tests
	// reject; UREADINGS (an author) stems to uread.
	f.Channels = append(f.Channels, channelStatsChannel{ID: "1:C30", Name: "chan-30", Type: "public"})
	f.Users = append(f.Users, channelStatsUser{ID: "1:U0OWNERS"}, channelStatsUser{ID: "1:UREADINGS", IsBot: 1})
	f.Messages = append(f.Messages,
		channelStatsMessage{ChannelID: "1:C30", TS: "999.999999", UserID: "1:U0OWNER", Text: "<@U0OWNER> nine"},
		channelStatsMessage{ChannelID: "1:C30", TS: "1000", UserID: "1:U0OWNER", Text: "plain"},
		channelStatsMessage{ChannelID: "1:C30", TS: "100.5", UserID: "1:UREADINGS", Text: "<@U0OWNER|me> early"},
		channelStatsMessage{ChannelID: "1:C30", TS: "99", UserID: "1:U0OWNERS", Text: "<@U0OWNERS> stems like the owner"},
		channelStatsMessage{ChannelID: "1:C30", TS: "0010.2", UserID: "1:UREADINGS", Text: "<@U0OWNERED|x> stems too"},
		channelStatsMessage{ChannelID: "1:C30", TS: "5", UserID: "1:U0OWNERS", Text: "<@UREADINGS> hi"},
		channelStatsMessage{ChannelID: "1:C30", TS: "1000000000000", UserID: "1:U0OWNERS", Text: "a long ts, <@U0OWNERS>"},
	)
	// Updates, by position so the choice is deterministic.
	var editedOut, editedIn, tombstoned, healed bool
	for _, m := range f.Messages {
		if m.IsDeleted != 0 || !strings.HasPrefix(m.ChannelID, "1:") {
			continue
		}
		switch {
		case !editedOut && strings.Contains(m.Text, "<@U0OWNER>"):
			editedOut = true
			f.Updates = append(f.Updates, channelStatsMessage{ChannelID: m.ChannelID, TS: m.TS, Text: "edited, the mention removed"})
		case !editedIn && m.Text == "plain chatter":
			editedIn = true
			f.Updates = append(f.Updates, channelStatsMessage{ChannelID: m.ChannelID, TS: m.TS, Text: "edited to add <@U0OWNER>"})
		case !tombstoned && strings.Contains(m.Text, "<@U0OWNER|"):
			tombstoned = true
			f.Updates = append(f.Updates, channelStatsMessage{ChannelID: m.ChannelID, TS: m.TS, Text: "", IsDeleted: 1})
		case !healed && m.Text == "<@UHUMAN1> hi":
			healed = true
			f.Updates = append(f.Updates,
				channelStatsMessage{ChannelID: m.ChannelID, TS: m.TS, Text: "", IsDeleted: 1},
				channelStatsMessage{ChannelID: m.ChannelID, TS: m.TS, Text: "healed, <@U0OWNER|owner> back"})
		}
	}
	return f
}

// seed writes the fixture's database into d.
func (f channelStatsFixture) seed(t *testing.T, d *DB) {
	t.Helper()
	for _, u := range f.Users {
		_, err := d.Exec(`INSERT INTO users (id, name, is_bot, is_bot_override) VALUES (?, ?, ?, ?)`,
			u.ID, u.ID, u.IsBot, u.IsBotOverride)
		require.NoError(t, err)
	}
	for _, c := range f.Channels {
		_, err := d.Exec(`INSERT INTO channels (id, name, type) VALUES (?, ?, ?)`, c.ID, c.Name, c.Type)
		require.NoError(t, err)
	}
	for _, m := range f.Messages {
		_, err := d.Exec(`INSERT INTO messages (channel_id, ts, user_id, text, is_deleted) VALUES (?, ?, ?, ?, ?)`,
			m.ChannelID, m.TS, m.UserID, m.Text, m.IsDeleted)
		require.NoError(t, err)
	}
	for _, u := range f.Updates {
		res, err := d.Exec(`UPDATE messages SET text = ?, is_deleted = ? WHERE channel_id = ? AND ts = ?`,
			u.Text, u.IsDeleted, u.ChannelID, u.TS)
		require.NoError(t, err)
		n, err := res.RowsAffected()
		require.NoError(t, err)
		require.EqualValues(t, 1, n, "update %s/%s", u.ChannelID, u.TS)
	}
}

func seededStatsDB(t *testing.T) (*DB, channelStatsFixture) {
	t.Helper()
	d := openTestDB(t)
	f := generateChannelStatsFixture(1286)
	f.seed(t, d)
	return d, f
}

// requireStatsMatchReference runs channelStats and checks it against the
// reference row for row, and that it took the wanted mention path.
func requireStatsMatchReference(t *testing.T, d *DB, owner string, wantPrefilter bool) []ChannelStatRow {
	t.Helper()
	got, prefilter, err := d.channelStats(owner)
	require.NoError(t, err)
	assert.Equal(t, wantPrefilter, prefilter, "mention path (true = search-index prefilter)")
	want := referenceChannelStats(t, d, owner)
	require.Equal(t, want, sortedStats(got))
	return want
}

func TestGetChannelStats_RewriteEqualsReference(t *testing.T) {
	d, f := seededStatsDB(t)
	want := requireStatsMatchReference(t, d, f.Owner, true)

	// The fixture must exercise what it claims to.
	require.Len(t, want, 31)
	var mentions, bots, own int
	var noMessages bool
	for _, s := range want {
		mentions += s.Mentions
		bots += s.BotMsgs
		own += s.UserMsgs
		if s.ChannelID == "2:C29" {
			noMessages = s.TotalMsgs == 0
		}
		if s.ChannelID == "1:C30" {
			// Only the owner's two mentions; the stem-colliding ids are not.
			assert.Equal(t, 2, s.Mentions, "odd-ts channel mentions")
			assert.Equal(t, 999.0, s.LastMention)
			assert.Equal(t, 1e12, s.LastActivity)
			assert.Equal(t, 1000.0, s.LastUserActivity)
		}
		if strings.HasPrefix(s.ChannelID, "2:") {
			assert.Zero(t, s.Mentions, "another account's channel counts no mention")
		}
	}
	assert.Positive(t, mentions)
	assert.Positive(t, bots)
	assert.Positive(t, own)
	assert.True(t, noMessages, "a channel with no messages")

	// A bare owner id (no account) is unscoped, as before.
	requireStatsMatchReference(t, d, "U0OWNER", true)
}

func TestGetChannelStats_FallbackWhenFTSPending(t *testing.T) {
	d, f := seededStatsDB(t)
	_, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES (?, '1')`, maintFTSRebuildPending)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM messages_fts`)
	require.NoError(t, err)

	want := requireStatsMatchReference(t, d, f.Owner, false)
	assertPrefilterWouldMiss(t, d, f.Owner, want)
}

func TestGetChannelStats_FallbackWhenLegacyTablePresent(t *testing.T) {
	d, f := seededStatsDB(t)
	// The fill is not finished: the legacy table is still there and the
	// index holds only part of the rows.
	_, err := d.Exec(`CREATE TABLE messages_fts_legacy (x)`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM messages_fts WHERE rowid % 2 = 0`)
	require.NoError(t, err)

	want := requireStatsMatchReference(t, d, f.Owner, false)
	assertPrefilterWouldMiss(t, d, f.Owner, want)
}

// assertPrefilterWouldMiss shows the fallback matters: the prefilter form
// over the incomplete index counts fewer mentions than the reference.
func assertPrefilterWouldMiss(t *testing.T, d *DB, owner string, want []ChannelStatRow) {
	t.Helper()
	rows, err := d.Query(channelStatsSQL(true), channelStatsArgs(owner, true)...)
	require.NoError(t, err)
	defer rows.Close()
	got, err := scanChannelStats(rows)
	require.NoError(t, err)
	var gotN, wantN int
	for _, s := range got {
		gotN += s.Mentions
	}
	for _, s := range want {
		wantN += s.Mentions
	}
	assert.Less(t, gotN, wantN, "the prefilter over the incomplete index misses mentions")
}

func TestGetChannelStats_FallbackForNonAlnumID(t *testing.T) {
	d := openTestDB(t)
	owner := "1:U0.OWNER"
	require.NoError(t, d.UpsertChannel(Channel{ID: "1:C1", Name: "general", Type: "public"}))
	for i, text := range []string{"hey <@U0.OWNER> look", "cc <@U0.OWNER|me>", "<@U0> not me", "plain"} {
		_, err := d.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', ?, '1:U2', ?)`,
			fmt.Sprintf("1700000000.%06d", i), text)
		require.NoError(t, err)
	}
	assert.False(t, rawIDIsToken("U0.OWNER"))
	want := requireStatsMatchReference(t, d, owner, false)
	require.Len(t, want, 1)
	assert.Equal(t, 2, want[0].Mentions)

	// An empty raw id is no token either.
	ok, err := mentionPrefilterOK(d, "")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestGetChannelStats_BotOverrideTakesEffectAtOnce(t *testing.T) {
	d := openTestDB(t)
	setupStatsTestData(t, d)
	botMsgs := func() int {
		stats, err := d.GetChannelStats("U1")
		require.NoError(t, err)
		for _, s := range stats {
			if s.ChannelID == "C2" {
				return s.BotMsgs
			}
		}
		t.Fatal("C2 missing")
		return 0
	}
	require.Equal(t, 60, botMsgs())
	_, err := d.Exec(`UPDATE users SET is_bot_override = 0 WHERE id = 'UBOT'`)
	require.NoError(t, err)
	assert.Zero(t, botMsgs())
	_, err = d.Exec(`UPDATE users SET is_bot_override = 1 WHERE id = 'U2'`)
	require.NoError(t, err)
	assert.Equal(t, 15, func() int {
		stats, err := d.GetChannelStats("U1")
		require.NoError(t, err)
		for _, s := range stats {
			if s.ChannelID == "C1" {
				return s.BotMsgs
			}
		}
		return -1
	}())
}

// TestGetChannelStats_ReadsIndexNotTable pins the plan: counts from the
// partial covering index, mentions from messages_fts then messages by rowid,
// never a scan of the messages table.
func TestGetChannelStats_ReadsIndexNotTable(t *testing.T) {
	d, f := seededStatsDB(t)
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+channelStatsSQL(true), channelStatsArgs(f.Owner, true)...)
	require.NoError(t, err)
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
		details = append(details, detail)
	}
	require.NoError(t, rows.Err())
	plan := strings.Join(details, "\n")

	assert.Contains(t, plan, "SCAN messages USING COVERING INDEX idx_messages_channel_user_live", plan)
	assert.Regexp(t, `SCAN messages_fts VIRTUAL TABLE INDEX \d+:M`, plan)
	assert.Contains(t, plan, "SEARCH m USING INTEGER PRIMARY KEY", plan)
	for _, line := range details {
		if strings.HasPrefix(line, "SCAN m") && !strings.HasPrefix(line, "SCAN messages_fts") &&
			line != "SCAN messages USING COVERING INDEX idx_messages_channel_user_live" {
			t.Errorf("the plan scans the messages table: %q\n%s", line, plan)
		}
	}
}

// TestChannelStats_TSUnixExprIsTheDDL pins tsUnixExpr to the generated
// column's definition, so the latest time read over ts is ts_unix.
func TestChannelStats_TSUnixExprIsTheDDL(t *testing.T) {
	d := openTestDB(t)
	var ddl string
	require.NoError(t, d.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'messages'`).Scan(&ddl))
	assert.Contains(t, ddl, "ts_unix      REAL GENERATED ALWAYS AS ("+tsUnixExpr+") STORED")
}

// TestGetChannelStats_OddTimestamps: ts strings of different digit lengths,
// with and without a fractional part, where the text order differs from the
// numeric one; the latest times equal MAX(ts_unix).
func TestGetChannelStats_OddTimestamps(t *testing.T) {
	d := openTestDB(t)
	owner := "1:U0OWNER"
	require.NoError(t, d.UpsertChannel(Channel{ID: "1:C1", Name: "odd", Type: "public"}))
	require.NoError(t, d.UpsertChannel(Channel{ID: "1:C2", Name: "odd-2", Type: "public"}))
	for _, m := range []struct{ ch, ts, user, text string }{
		{"1:C1", "999.999999", owner, "<@U0OWNER> nine"},
		{"1:C1", "1000", owner, "plain"},
		{"1:C1", "100.5", "1:U2", "<@U0OWNER|me> early"},
		{"1:C1", "99", "1:U2", "plain"},
		{"1:C2", "5", owner, "<@U0OWNER>"},
		{"1:C2", "10.000001", owner, "plain"},
		{"1:C2", "9.9", "1:U2", "<@U0OWNER> nine"},
		{"1:C2", "0010.2", "1:U2", "plain"},
	} {
		_, err := d.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES (?, ?, ?, ?)`, m.ch, m.ts, m.user, m.text)
		require.NoError(t, err)
	}
	want := requireStatsMatchReference(t, d, owner, true)
	require.Len(t, want, 2)
	assert.Equal(t, 1000.0, want[0].LastActivity)
	assert.Equal(t, 1000.0, want[0].LastUserActivity)
	assert.Equal(t, 999.0, want[0].LastMention)
	assert.Equal(t, 10.0, want[1].LastActivity)
	assert.Equal(t, 10.0, want[1].LastUserActivity)
	assert.Equal(t, 9.0, want[1].LastMention)
}

func TestRawIDIsToken(t *testing.T) {
	for id, want := range map[string]bool{
		"U0OWNER": true, "u0owner": true, "123": true,
		"": false, "U0.OWNER": false, "U0 OWNER": false, `U0"X`: false, "Ü0": false, "U0_X": false,
	} {
		assert.Equal(t, want, rawIDIsToken(id), id)
	}
	assert.Equal(t, `text:"U0OWNER"`, mentionMatchTerm("U0OWNER"))
}

// TestChannelStatsCases_Golden pins channel_stats_cases.json (the shared
// fixture the Swift twin reads) against GetChannelStats on both mention
// paths; -update rewrites it from the reference query.
func TestChannelStatsCases_Golden(t *testing.T) {
	const path = "testdata/channel_stats_cases.json"
	if *updateGolden {
		f := generateChannelStatsFixture(1286)
		d := openTestDB(t)
		f.seed(t, d)
		f.Want = wantFromStats(referenceChannelStats(t, d, f.Owner))
		require.NoError(t, os.WriteFile(path, marshalChannelStatsFixture(t, f), 0o644))
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var f channelStatsFixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.NotEmpty(t, f.Want)

	d := openTestDB(t)
	f.seed(t, d)
	got, prefilter, err := d.channelStats(f.Owner)
	require.NoError(t, err)
	require.True(t, prefilter)
	assert.Equal(t, f.Want, wantFromStats(got), "search-index path")

	_, err = d.Exec(`INSERT INTO db_maintenance (key, value) VALUES (?, '1')`, maintFTSRebuildPending)
	require.NoError(t, err)
	got, prefilter, err = d.channelStats(f.Owner)
	require.NoError(t, err)
	require.False(t, prefilter)
	assert.Equal(t, f.Want, wantFromStats(got), "fallback path")
}

// marshalChannelStatsFixture writes the fixture one array element per line,
// so a diff of the file reads row by row.
func marshalChannelStatsFixture(t *testing.T, f channelStatsFixture) []byte {
	t.Helper()
	var b bytes.Buffer
	line := func(v any) string {
		j, err := json.Marshal(v)
		require.NoError(t, err)
		return string(j)
	}
	b.WriteString("{\n  \"owner\": " + line(f.Owner))
	section := func(name string, n int, at func(int) any) {
		b.WriteString(",\n  \"" + name + "\": [")
		for i := range n {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("\n    " + line(at(i)))
		}
		b.WriteString("\n  ]")
	}
	section("users", len(f.Users), func(i int) any { return f.Users[i] })
	section("channels", len(f.Channels), func(i int) any { return f.Channels[i] })
	section("messages", len(f.Messages), func(i int) any { return f.Messages[i] })
	section("updates", len(f.Updates), func(i int) any { return f.Updates[i] })
	section("want", len(f.Want), func(i int) any { return f.Want[i] })
	b.WriteString("\n}\n")
	return b.Bytes()
}

// TestDesktopChannelStatsSQL_RunsOnSchema: both forms of the Desktop's query
// (testdata/channel_stats_desktop*.sql, the app's strings byte for byte per
// the Swift testFetchAllSQLMatchesSharedFiles) prepare on the current schema
// and their message columns equal GetChannelStats on the shared fixture.
func TestDesktopChannelStatsSQL_RunsOnSchema(t *testing.T) {
	d, f := seededStatsDB(t)
	stats, err := d.GetChannelStats(f.Owner)
	require.NoError(t, err)
	want := wantFromStats(stats)
	for _, prefilter := range []bool{true, false} {
		q := DesktopChannelStatsSQLForBench(prefilter)
		require.NotEmpty(t, q, "prefilter %v: the file is not embedded", prefilter)
		got := desktopStatsWant(t, d, q, DesktopChannelStatsArgsForBench(f.Owner, prefilter))
		assert.Equal(t, want, got, "prefilter %v", prefilter)
	}
}

// desktopStatsWant runs a Desktop channel-stats query and reads its message
// columns, sorted by channel id.
func desktopStatsWant(t *testing.T, d *DB, q string, args []any) []channelStatsWant {
	t.Helper()
	rows, err := d.Query(q, args...)
	require.NoError(t, err)
	defer rows.Close()
	var got []channelStatsWant
	for rows.Next() {
		var w channelStatsWant
		var name, typ string
		var archived, member, members int
		var botRatio float64
		var rest [9]any // settings, watch and digest columns
		require.NoError(t, rows.Scan(&w.ChannelID, &name, &typ, &archived, &member, &members,
			&w.TotalMessages, &w.UserMessages, &w.BotMessages, &botRatio, &w.MentionCount,
			&w.LastActivity, &w.LastUserActivity, &w.LastMention,
			&rest[0], &rest[1], &rest[2], &rest[3], &rest[4], &rest[5], &rest[6], &rest[7], &rest[8]))
		got = append(got, w)
	}
	require.NoError(t, rows.Err())
	slices.SortFunc(got, func(a, b channelStatsWant) int { return strings.Compare(a.ChannelID, b.ChannelID) })
	return got
}
