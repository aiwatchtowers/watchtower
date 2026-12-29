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

		created, err := p.createItemsFromCandidates([]db.InboxCandidate{anna, boris}, rulesMe, false)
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

		_, err := p.createItemsFromCandidates([]db.InboxCandidate{boris}, rulesMe, false)
		require.NoError(t, err)
		created, err := p.createItemsFromCandidates([]db.InboxCandidate{anna, annaAgain}, rulesMe, false)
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

		_, err := p.createItemsFromCandidates([]db.InboxCandidate{anna}, rulesMe, false)
		require.NoError(t, err)
		_, err = p.createItemsFromCandidates([]db.InboxCandidate{annaAgain}, rulesMe, false)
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

			created, err := p.createItemsFromCandidates(busy(c.first), rulesMe, false)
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
