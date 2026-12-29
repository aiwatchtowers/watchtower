package inbox

import (
	"context"
	"fmt"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
)

const (
	rulesMe      = "1:U_ME1"
	rulesA       = "1:U_ANNA"
	rulesB       = "1:U_BORIS"
	rulesChannel = "1:C1"
)

func saveInboxRules(t *testing.T, d *db.DB, rules ...inboxrules.Rule) {
	t.Helper()
	ctx := context.Background()
	setup, _, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	_, err = d.SaveInboxSetup(ctx, "rules", "", setup.Revision, rules)
	require.NoError(t, err)
}

func foldSenders(key string, ids ...string) inboxrules.Rule {
	return inboxrules.Rule{Key: key, Action: inboxrules.ActionFold, Origin: "words", Senders: ids}
}

func candidate(ts float64, threadTS, sender, trigger, text string) db.InboxCandidate {
	return db.InboxCandidate{
		ChannelID: rulesChannel, MessageTS: fmt.Sprintf("%.1f", ts), ThreadTS: threadTS,
		SenderUserID: sender, Text: text, TriggerType: trigger, TSUnix: ts,
	}
}

// pendingRuleRows reads the result and the unlisted pairs of every pending
// item, oldest first.
func pendingRuleRows(t *testing.T, d *db.DB) (results, unlisted []string) {
	t.Helper()
	rows, err := d.Query(`SELECT rule_action || ':' || rule_key, unlisted_messages FROM inbox_items WHERE status = 'pending' ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var r, u string
		require.NoError(t, rows.Scan(&r, &u))
		results, unlisted = append(results, r), append(unlisted, u)
	}
	require.NoError(t, rows.Err())
	return results, unlisted
}

// TestRules_ThreadKeepsEarlierSenders (P2a), through the detector's own
// path: Boris mentions the owner in a thread and Anna, whom a rule folds,
// answers there. A thread item shows only the last message, and the thread
// stays visible all the same, in one cycle and in two.
func TestRules_ThreadKeepsEarlierSenders(t *testing.T) {
	boris := candidate(101, "100.0", rulesB, "mention", "<@U_ME1> can you look at the plan?")
	anna := candidate(102, "100.0", rulesA, "thread_reply", "I think the plan needs one more day")
	annaAgain := candidate(103, "100.0", rulesA, "thread_reply", "and a second reviewer")
	bothPairs := `[{"sender":"1:U_BORIS","kind":"mention"},{"sender":"1:U_ANNA","kind":"thread_reply"}]`

	t.Run("one cycle", func(t *testing.T) {
		d := newTestDB(t)
		seedWorkspaceAndUser(t, d, rulesMe)
		saveInboxRules(t, d, foldSenders("quiet-anna", rulesA))
		p := New(d, testConfig(), nil, log.Default())

		created, err := p.createItemsFromCandidates([]db.InboxCandidate{anna, boris}, rulesMe)
		require.NoError(t, err)
		require.Equal(t, 1, created)
		results, unlisted := pendingRuleRows(t, d)
		require.Len(t, results, 1)
		assert.Equal(t, ":", results[0], "Boris's message is not folded because of Anna's")
		assert.JSONEq(t, bothPairs, unlisted[0], "every message of the group, not only the last one")
	})
	t.Run("two cycles", func(t *testing.T) {
		d := newTestDB(t)
		seedWorkspaceAndUser(t, d, rulesMe)
		saveInboxRules(t, d, foldSenders("quiet-anna", rulesA))
		p := New(d, testConfig(), nil, log.Default())

		_, err := p.createItemsFromCandidates([]db.InboxCandidate{boris}, rulesMe)
		require.NoError(t, err)
		created, err := p.createItemsFromCandidates([]db.InboxCandidate{anna, annaAgain}, rulesMe)
		require.NoError(t, err)
		require.Zero(t, created, "folded into the thread's item")
		results, unlisted := pendingRuleRows(t, d)
		require.Len(t, results, 1)
		assert.Equal(t, ":", results[0])
		assert.JSONEq(t, bothPairs, unlisted[0])

		// With Boris on top the thread stays at the top.
		saveInboxRules(t, d, foldSenders("quiet-anna", rulesA),
			inboxrules.Rule{Key: "top-boris", Action: inboxrules.ActionTop, Origin: "words", Senders: []string{rulesB}})
		results, _ = pendingRuleRows(t, d)
		assert.Equal(t, "top:top-boris", results[0])
	})
	t.Run("a thread only Anna writes in is folded", func(t *testing.T) {
		d := newTestDB(t)
		seedWorkspaceAndUser(t, d, rulesMe)
		saveInboxRules(t, d, foldSenders("quiet-anna", rulesA))
		p := New(d, testConfig(), nil, log.Default())

		_, err := p.createItemsFromCandidates([]db.InboxCandidate{anna}, rulesMe)
		require.NoError(t, err)
		_, err = p.createItemsFromCandidates([]db.InboxCandidate{annaAgain}, rulesMe)
		require.NoError(t, err)
		results, _ := pendingRuleRows(t, d)
		assert.Equal(t, []string{"fold:quiet-anna"}, results)
	})
}

// TestRules_BusyChannelIsFolded (P2a), through the detector's own path: a
// channel item lists its 20 newest messages, and the ones that do not fit
// still count for the rules.
func TestRules_BusyChannelIsFolded(t *testing.T) {
	busy := func(first db.InboxCandidate) []db.InboxCandidate {
		out := []db.InboxCandidate{first}
		for i := 1; i < 25; i++ {
			out = append(out, candidate(float64(100+i), "", rulesA, "mention", fmt.Sprintf("<@U_ME1> build %d is red", i)))
		}
		return out
	}
	for _, c := range []struct {
		name     string
		first    db.InboxCandidate
		want     string
		unlisted string
	}{
		{"25 messages by Anna", candidate(100, "", rulesA, "mention", "<@U_ME1> build 0 is red"),
			"fold:quiet-anna", `[{"sender":"1:U_ANNA","kind":"mention"}]`},
		{"one by Boris among those that do not fit", candidate(100, "", rulesB, "mention", "<@U_ME1> who owns the build?"),
			":", `[{"sender":"1:U_BORIS","kind":"mention"},{"sender":"1:U_ANNA","kind":"mention"}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newTestDB(t)
			seedWorkspaceAndUser(t, d, rulesMe)
			saveInboxRules(t, d, foldSenders("quiet-anna", rulesA))
			p := New(d, testConfig(), nil, log.Default())

			created, err := p.createItemsFromCandidates(busy(c.first), rulesMe)
			require.NoError(t, err)
			require.Equal(t, 1, created)
			items, lists := pendingMentionItems(t, d)
			require.Len(t, items, 1)
			require.Len(t, lists[0], db.InboxMentionsKeep)
			assert.Equal(t, 5, items[0].MentionsEarlier)
			results, unlisted := pendingRuleRows(t, d)
			assert.Equal(t, []string{c.want}, results)
			assert.JSONEq(t, c.unlisted, unlisted[0])
		})
	}
}

// TestRules_DirectMentionIsNotFoldedByKind: groupCandidates keeps a direct
// message that @mentions the owner as a mention; it stays a direct message for
// the rules.
func TestRules_DirectMentionIsNotFoldedByKind(t *testing.T) {
	d := newTestDB(t)
	seedWorkspaceAndUser(t, d, rulesMe)
	saveInboxRules(t, d, inboxrules.Rule{Key: "quiet", Action: inboxrules.ActionFold, Origin: "words", Kinds: []string{"mention"}})
	p := New(d, testConfig(), nil, log.Default())

	direct := candidate(100, "", rulesB, "mention", "<@U_ME1> are you there?")
	direct.ChannelID = "1:D1"
	alsoDM := direct
	alsoDM.TriggerType = "dm"
	_, err := p.createItemsFromCandidates([]db.InboxCandidate{direct, alsoDM}, rulesMe)
	require.NoError(t, err)
	_, err = p.createItemsFromCandidates([]db.InboxCandidate{candidate(100, "", rulesB, "mention", "<@U_ME1> the build is red")}, rulesMe)
	require.NoError(t, err)

	results, _ := pendingRuleRows(t, d)
	assert.Equal(t, []string{":", "fold:quiet"}, results, "the direct message stays, the channel is folded")
}

// TestRules_LateOldMessageUnfoldsTheItem (P2a): Boris's message is stored
// late and is older than everything a full list still holds. The detector
// finds it, it counts among the earlier ones, and the item is no longer
// folded. Anna's own old messages were counted and are not news.
func TestRules_LateOldMessageUnfoldsTheItem(t *testing.T) {
	d := newTestDB(t)
	seedWorkspaceAndUser(t, d, rulesMe)
	saveInboxRules(t, d, foldSenders("quiet-anna", rulesA))
	p := New(d, testConfig(), nil, log.Default())
	var busy []db.InboxCandidate
	for i := range 25 {
		busy = append(busy, candidate(float64(100+i), "", rulesA, "mention", fmt.Sprintf("<@U_ME1> build %d is red", i)))
	}
	_, err := p.createItemsFromCandidates(busy, rulesMe)
	require.NoError(t, err)
	results, _ := pendingRuleRows(t, d)
	require.Equal(t, []string{"fold:quiet-anna"}, results)

	for _, m := range []struct{ ts, user string }{{"50.0", rulesB}, {"51.0", rulesA}} {
		require.NoError(t, d.UpsertMessage(db.Message{ChannelID: rulesChannel, TS: m.ts, UserID: m.user, Text: "<@U_ME1> who owns the build?"}))
	}
	found, err := d.FindPendingMentions(1, rulesMe, 0)
	require.NoError(t, err)
	require.Len(t, found, 1, "only the message whose sender the item does not know")
	assert.Equal(t, rulesB, found[0].SenderUserID)

	created, err := p.createItemsFromCandidates(found, rulesMe)
	require.NoError(t, err)
	assert.Zero(t, created)
	results, unlisted := pendingRuleRows(t, d)
	assert.Equal(t, []string{":"}, results)
	assert.JSONEq(t, `[{"sender":"1:U_ANNA","kind":"mention"},{"sender":"1:U_BORIS","kind":"mention"}]`, unlisted[0])
	items, lists := pendingMentionItems(t, d)
	assert.Len(t, lists[0], db.InboxMentionsKeep)
	assert.Equal(t, 6, items[0].MentionsEarlier)

	found, err = d.FindPendingMentions(1, rulesMe, 0)
	require.NoError(t, err)
	assert.Empty(t, found, "counted once")

	// A resolved item brings none of its old messages back.
	_, err = d.Exec(`UPDATE inbox_items SET status = 'resolved', unlisted_messages = '[]'`)
	require.NoError(t, err)
	found, err = d.FindPendingMentions(1, rulesMe, 0)
	require.NoError(t, err)
	assert.Empty(t, found)
}

// TestRules_CountedDirectMentionsAreNotNews: direct messages that @mention the
// owner are found by two detectors and counted once, as mentions. A second
// scan of the same window changes nothing, the read mark included.
func TestRules_CountedDirectMentionsAreNotNews(t *testing.T) {
	d := newTestDB(t)
	seedWorkspaceAndUser(t, d, rulesMe)
	require.NoError(t, d.UpsertChannel(db.Channel{ID: "1:D1", Name: "boris", Type: "dm"}))
	p := New(d, testConfig(), nil, log.Default())
	for i := range 25 {
		require.NoError(t, d.UpsertMessage(db.Message{ChannelID: "1:D1", TS: fmt.Sprintf("%d.0", 100+i), UserID: rulesB, Text: fmt.Sprintf("<@U_ME1> question %d", i)}))
	}
	scan := func() []db.InboxCandidate {
		found, err := d.FindPendingMentions(1, rulesMe, 0)
		require.NoError(t, err)
		dms, err := d.FindPendingDMs(1, rulesMe, 0)
		require.NoError(t, err)
		return append(found, dms...)
	}
	first := scan()
	require.Len(t, first, 50, "both detectors find every message")
	_, err := p.createItemsFromCandidates(first, rulesMe)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE inbox_items SET read_at = '2026-01-01T00:00:00Z'`)
	require.NoError(t, err)

	assert.Empty(t, scan())
	_, err = p.createItemsFromCandidates(first, rulesMe)
	require.NoError(t, err)
	items, _ := pendingMentionItems(t, d)
	require.Len(t, items, 1)
	assert.Equal(t, 5, items[0].MentionsEarlier)
	assert.NotEmpty(t, items[0].ReadAt)
	_, unlisted := pendingRuleRows(t, d)
	assert.JSONEq(t, `[{"sender":"1:U_BORIS","kind":"mention"}]`, unlisted[0])
}
