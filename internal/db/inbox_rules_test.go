package db

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/inboxrules"
)

// Neutral people and places of the rule tests: Colleague A and Colleague B
// in one Slack account, the same person as A in a second account.
const (
	ruleA    = "1:UA"
	ruleB    = "1:UB"
	ruleChan = "1:C1"
)

func foldRule(key string, set func(*inboxrules.Rule)) inboxrules.Rule {
	r := inboxrules.Rule{Key: key, Action: inboxrules.ActionFold, Origin: "words", Label: key}
	set(&r)
	return r
}

func topRule(key string, set func(*inboxrules.Rule)) inboxrules.Rule {
	r := inboxrules.Rule{Key: key, Action: inboxrules.ActionTop, Origin: "words", Label: key}
	set(&r)
	return r
}

func bySenders(ids ...string) func(*inboxrules.Rule) {
	return func(r *inboxrules.Rule) { r.Senders = ids }
}

func byKinds(kinds ...string) func(*inboxrules.Rule) {
	return func(r *inboxrules.Rule) { r.Kinds = kinds }
}

func byChannels(ids ...string) func(*inboxrules.Rule) {
	return func(r *inboxrules.Rule) { r.Channels = ids }
}

// saveRules saves rules over whatever the database holds and returns the new
// revision.
func saveRules(t *testing.T, d *DB, rules ...inboxrules.Rule) int64 {
	t.Helper()
	ctx := context.Background()
	setup, _, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	rev, err := d.SaveInboxSetup(ctx, "rules", setup.Words, setup.Revision, rules)
	require.NoError(t, err)
	return rev
}

// ruleResult reads what the rules decided for an item.
func ruleResult(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var action, key string
	require.NoError(t, d.QueryRow(`SELECT rule_action, rule_key FROM inbox_items WHERE id = ?`, id).Scan(&action, &key))
	if action == "" {
		require.Empty(t, key, "an item no rule decides names no rule")
		return ""
	}
	return action + ":" + key
}

func unlistedOf(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var raw string
	require.NoError(t, d.QueryRow(`SELECT unlisted_messages FROM inbox_items WHERE id = ?`, id).Scan(&raw))
	return raw
}

func rematch(t *testing.T, d *DB) int {
	t.Helper()
	n, err := d.RematchOpenInboxItems(context.Background())
	require.NoError(t, err)
	return n
}

func mentionBy(ts, sender string) InboxMention {
	return InboxMention{TS: ts, SenderID: sender, Trigger: "mention", Text: "text " + ts}
}

// channelItem creates a channel-level Slack item the way the detector does:
// its mentions packed, the ones that do not fit in unlisted_messages.
func channelItem(t *testing.T, d *DB, channel string, mentions ...InboxMention) int64 {
	t.Helper()
	latest := mentions[len(mentions)-1]
	packed, earlier, fell := PackInboxMentions(mentions)
	return mustCreateInboxItem(t, d, InboxItem{
		ChannelID: channel, MessageTS: latest.TS, SenderUserID: latest.SenderID, TriggerType: latest.Trigger,
		Snippet: latest.Text, Mentions: packed, MentionsEarlier: earlier, UnlistedMessages: PackUnlistedMessages(fell),
	})
}

func appendMentions(t *testing.T, d *DB, id int64, add ...InboxMention) {
	t.Helper()
	latest := add[len(add)-1]
	grew, err := d.AppendInboxMentions(int(id), InboxItem{MessageTS: latest.TS, SenderUserID: latest.SenderID, Snippet: latest.Text}, add)
	require.NoError(t, err)
	require.True(t, grew)
}

// threadItem creates a Slack thread item whose group is the given messages;
// the last one is the message it shows.
func threadItem(t *testing.T, d *DB, threadTS string, group ...InboxMention) int64 {
	t.Helper()
	latest := group[len(group)-1]
	return mustCreateInboxItem(t, d, InboxItem{
		ChannelID: ruleChan, MessageTS: latest.TS, ThreadTS: threadTS, SenderUserID: latest.SenderID,
		TriggerType: latest.Trigger, Snippet: latest.Text, UnlistedMessages: PackUnlistedMessages(group),
	})
}

func foldThreadReply(t *testing.T, d *DB, id int64, group ...InboxMention) {
	t.Helper()
	latest := group[len(group)-1]
	require.NoError(t, d.UpdateInboxItemSnippet(int(id), latest.TS, latest.SenderID, latest.Text, "", latest.Text, "", group))
}

// The triggers rules match are the triggers of the Inbox feed, no more and
// no fewer: a rule never touches a row the feed does not draw.
func TestRules_MatchedTriggersAreTheFeedTriggers(t *testing.T) {
	want := slices.Clone(InboxFeedTriggers)
	slices.Sort(want)
	assert.Equal(t, want, inboxrules.Triggers())
}

// TestRules_SaveThenDetector (P2): the save commits first, so the item a
// detector stores next is decided by the new rules in its own transaction.
func TestRules_SaveThenDetector(t *testing.T) {
	d := openTestDB(t)
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)), topRule("lead", bySenders("lead@example.com")))

	byA := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	byB := channelItem(t, d, "1:C2", mentionBy("100.0", ruleB))
	mail := mustCreateInboxItem(t, d, InboxItem{ChannelID: "gmail:5:thr", MessageTS: "m1", SenderUserID: "Lead@Example.com", TriggerType: "email_received"})
	jira := mustCreateInboxItem(t, d, InboxItem{ChannelID: "DEMO-12", MessageTS: "2026-01-01", SenderUserID: "DEMO-12", TriggerType: "jira_assigned"})
	due := mustCreateInboxItem(t, d, InboxItem{ChannelID: ruleChan, MessageTS: "due-1", SenderUserID: ruleA, TriggerType: "target_due"})

	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, byA))
	assert.Equal(t, "", ruleResult(t, d, byB))
	assert.Equal(t, "top:lead", ruleResult(t, d, mail), "a mail address matches in any letter case")
	assert.Equal(t, "", ruleResult(t, d, jira))
	assert.Equal(t, "", ruleResult(t, d, due), "target_due is not a feed trigger")

	assert.Equal(t, "[]", unlistedOf(t, d, byA), "a new item starts with [] or its pairs")
	assert.Equal(t, "[]", unlistedOf(t, d, mail))
}

// TestRules_DetectorThenSave (P2): the detector commits first, and the save
// matches the stored item again in its own transaction. Open means pending
// or snoozed, and not archived; a closed item is left alone.
func TestRules_DetectorThenSave(t *testing.T) {
	d := openTestDB(t)
	pending := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	other := channelItem(t, d, "1:C2", mentionBy("100.0", ruleB))
	snoozed := channelItem(t, d, "1:C3", mentionBy("100.0", ruleA))
	resolved := channelItem(t, d, "1:C4", mentionBy("100.0", ruleA))
	archived := channelItem(t, d, "1:C5", mentionBy("100.0", ruleA))
	jira := mustCreateInboxItem(t, d, InboxItem{ChannelID: "DEMO-12", MessageTS: "2026-01-01", SenderUserID: "DEMO-12", TriggerType: "jira_comment_mention"})
	linear := mustCreateInboxItem(t, d, InboxItem{ChannelID: "DEMO-12", MessageTS: "2026-01-02", SenderUserID: "DEMO-12", TriggerType: "linear_assigned"})
	require.NoError(t, d.SnoozeInboxItem(int(snoozed), "2999-01-01"))
	require.NoError(t, d.ResolveInboxItem(int(resolved), "done"))
	_, err := d.Exec(`UPDATE inbox_items SET archived_at = '2026-01-01T00:00:00Z' WHERE id = ?`, archived)
	require.NoError(t, err)

	saveRules(t, d,
		foldRule("quiet-a", bySenders(ruleA)),
		foldRule("demo", func(r *inboxrules.Rule) { r.Projects = []string{"jira:DEMO"} }),
		// A person-only rule never matches a ticket, whose "sender" column
		// holds its issue key.
		topRule("key-as-person", bySenders("DEMO-12")))

	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, pending))
	assert.Equal(t, "", ruleResult(t, d, other))
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, snoozed), "a snoozed item is open")
	assert.Equal(t, "", ruleResult(t, d, resolved), "a closed item is not matched again")
	assert.Equal(t, "", ruleResult(t, d, archived), "an archived item is not matched again")
	assert.Equal(t, "fold:demo", ruleResult(t, d, jira))
	assert.Equal(t, "", ruleResult(t, d, linear), "jira:DEMO is not Linear's DEMO")

	// Removing the last rule unfolds everything.
	saveRules(t, d)
	assert.Equal(t, "", ruleResult(t, d, pending))
	assert.Equal(t, "", ruleResult(t, d, snoozed))
	assert.Equal(t, "", ruleResult(t, d, jira))
}

// TestRules_MergeChangesResult (P2a): a folded person's channel item takes a
// message of somebody else, in the same transaction it stops being folded.
func TestRules_MergeChangesResult(t *testing.T) {
	d := openTestDB(t)
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
	id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	require.Equal(t, "fold:quiet-a", ruleResult(t, d, id))

	appendMentions(t, d, id, mentionBy("200.0", ruleA))
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id), "one more message by A")

	appendMentions(t, d, id, mentionBy("300.0", ruleB))
	assert.Equal(t, "", ruleResult(t, d, id), "B's message is not folded because of A's")

	// With A on top instead, the item goes to the top as soon as A writes.
	saveRules(t, d, topRule("top-a", bySenders(ruleA)))
	assert.Equal(t, "top:top-a", ruleResult(t, d, id))
	byB := channelItem(t, d, "1:C2", mentionBy("100.0", ruleB))
	require.Equal(t, "", ruleResult(t, d, byB))
	appendMentions(t, d, byB, mentionBy("200.0", ruleA))
	assert.Equal(t, "top:top-a", ruleResult(t, d, byB))
}

// TestRules_DeletedMessageRematches: a message deleted at its source no
// longer counts, and the item is matched again in the transaction that
// blanks it. When every message is deleted the item matches as before.
func TestRules_DeletedMessageRematches(t *testing.T) {
	d := openTestDB(t)
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
	insertMessage(t, d, ruleChan, "100.0", ruleA, "text 100.0")
	insertMessage(t, d, ruleChan, "200.0", ruleB, "text 200.0")
	id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA), mentionBy("200.0", ruleB))
	require.Equal(t, "", ruleResult(t, d, id))
	var updatedAt string
	require.NoError(t, d.QueryRow(`UPDATE inbox_items SET updated_at = '2026-01-01T00:00:00Z', read_at = '2026-01-02T00:00:00Z' WHERE id = ? RETURNING updated_at`, id).Scan(&updatedAt))

	n, err := d.TombstoneSlackMessages([]SlackMessageKey{{ChannelID: ruleChan, TS: "200.0"}})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id), "with B's message gone only A's are left")
	var gotUpdated, gotRead string
	require.NoError(t, d.QueryRow(`SELECT updated_at, read_at FROM inbox_items WHERE id = ?`, id).Scan(&gotUpdated, &gotRead))
	assert.Equal(t, []string{updatedAt, "2026-01-02T00:00:00Z"}, []string{gotUpdated, gotRead}, "matching again makes nothing unread or younger")

	n, err = d.TombstoneSlackMessages([]SlackMessageKey{{ChannelID: ruleChan, TS: "100.0"}})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	assert.Equal(t, "", ruleResult(t, d, id), "every message deleted: both count, as before the deletions")

	// A closed item that lists the message is blanked and not matched again.
	insertMessage(t, d, "1:C2", "100.0", ruleA, "text 100.0")
	insertMessage(t, d, "1:C2", "200.0", ruleB, "text 200.0")
	closed := channelItem(t, d, "1:C2", mentionBy("100.0", ruleA), mentionBy("200.0", ruleB))
	require.NoError(t, d.ResolveInboxItem(int(closed), "done"))
	_, err = d.TombstoneSlackMessages([]SlackMessageKey{{ChannelID: "1:C2", TS: "200.0"}})
	require.NoError(t, err)
	assert.Equal(t, "", ruleResult(t, d, closed))
}

// A tombstone batch that blanks no listed message reads no rule: with the
// rules table gone such a batch still works, and one that does blank a
// listed message fails on the read.
func TestRules_TombstoneReadsRulesOnlyForAListedMessage(t *testing.T) {
	d := openTestDB(t)
	insertMessage(t, d, ruleChan, "100.0", ruleA, "listed")
	insertMessage(t, d, ruleChan, "200.0", ruleB, "in no item")
	insertMessage(t, d, ruleChan, "300.0", ruleB, "a thread item's own message")
	channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	threadItem(t, d, "250.0", InboxMention{TS: "300.0", SenderID: ruleB, Trigger: "thread_reply", Text: "t"})
	_, err := d.Exec(`DROP TABLE inbox_rules`)
	require.NoError(t, err)

	n, err := d.TombstoneSlackMessages([]SlackMessageKey{{ChannelID: ruleChan, TS: "200.0"}, {ChannelID: ruleChan, TS: "300.0"}})
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	_, err = d.TombstoneSlackMessages([]SlackMessageKey{{ChannelID: ruleChan, TS: "100.0"}})
	require.Error(t, err, "blanking a listed message matches its item again, which reads the rules")
	var deleted int
	require.NoError(t, d.QueryRow(`SELECT is_deleted FROM messages WHERE channel_id = ? AND ts = '100.0'`, ruleChan).Scan(&deleted))
	assert.Zero(t, deleted, "a failed match rolls the batch back")
}

// TestRules_ThreadKeepsEarlierSenders (P2a, the plan's review focus): B
// mentions the owner in a thread and A, whom a rule folds, answers there.
// The thread item shows only A's reply, and still it is not folded, whether
// both messages arrive in one detector cycle or in two.
func TestRules_ThreadKeepsEarlierSenders(t *testing.T) {
	bMention := InboxMention{TS: "101.0", SenderID: ruleB, Trigger: "mention", Text: "b"}
	aReply := InboxMention{TS: "102.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a"}
	aAgain := InboxMention{TS: "103.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a2"}

	for _, c := range []struct {
		name  string
		rules []inboxrules.Rule
		want  string
	}{
		{"fold A", []inboxrules.Rule{foldRule("quiet-a", bySenders(ruleA))}, ""},
		{"fold replies", []inboxrules.Rule{foldRule("replies", byKinds("thread_reply"))}, ""},
		{"top B", []inboxrules.Rule{topRule("top-b", bySenders(ruleB)), foldRule("quiet-a", bySenders(ruleA))}, "top:top-b"},
		{"fold A and B", []inboxrules.Rule{foldRule("both", bySenders(ruleA, ruleB))}, "fold:both"},
	} {
		t.Run(c.name+", one cycle", func(t *testing.T) {
			d := openTestDB(t)
			saveRules(t, d, c.rules...)
			id := threadItem(t, d, "100.0", bMention, aReply)
			assert.Equal(t, c.want, ruleResult(t, d, id))
		})
		t.Run(c.name+", two cycles", func(t *testing.T) {
			d := openTestDB(t)
			saveRules(t, d, c.rules...)
			id := threadItem(t, d, "100.0", bMention)
			foldThreadReply(t, d, id, aReply)
			assert.Equal(t, c.want, ruleResult(t, d, id))
			foldThreadReply(t, d, id, aAgain)
			assert.Equal(t, c.want, ruleResult(t, d, id), "a third message by A changes nothing")
			assert.JSONEq(t, `[{"sender":"1:UB","kind":"mention"},{"sender":"1:UA","kind":"thread_reply"}]`, unlistedOf(t, d, id), "each pair once")
		})
	}

	t.Run("a thread only by A is folded", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
		id := threadItem(t, d, "100.0", aReply)
		foldThreadReply(t, d, id, aAgain)
		assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id))
	})
	t.Run("a thread item created without its pairs gets its own", func(t *testing.T) {
		// backfill-mentions creates one item per message and knows no group.
		d := openTestDB(t)
		saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
		id := mustCreateInboxItem(t, d, InboxItem{ChannelID: ruleChan, MessageTS: "101.0", ThreadTS: "100.0", SenderUserID: ruleB, TriggerType: "mention"})
		assert.JSONEq(t, `[{"sender":"1:UB","kind":"mention"}]`, unlistedOf(t, d, id))
		// A caller that names no group adds the one message it gives.
		require.NoError(t, d.UpdateInboxItemSnippet(int(id), "102.0", ruleA, "a", "", "a", "", nil))
		assert.JSONEq(t, `[{"sender":"1:UB","kind":"mention"},{"sender":"1:UA","kind":"mention"}]`, unlistedOf(t, d, id))
		assert.Equal(t, "", ruleResult(t, d, id))
	})
}

// TestRules_ThreadDuplicatesKeepTheirSenders (P2a): two pending items of one
// thread, by B and then by A whom a rule folds. The clean-up closes the older
// one; the one that stays takes over its messages in the same transaction.
func TestRules_ThreadDuplicatesKeepTheirSenders(t *testing.T) {
	bMention := InboxMention{TS: "101.0", SenderID: ruleB, Trigger: "mention", Text: "b"}
	aMention := InboxMention{TS: "102.0", SenderID: ruleA, Trigger: "mention", Text: "a"}
	foldA := []inboxrules.Rule{foldRule("quiet-a", bySenders(ruleA))}
	topB := []inboxrules.Rule{topRule("top-b", bySenders(ruleB)), foldRule("quiet-a", bySenders(ruleA))}

	// seed leaves B's item and, after it, A's, both pending in one thread.
	seeds := map[string]func(t *testing.T, d *DB) (older, newer int64){
		"two pending items": func(t *testing.T, d *DB) (int64, int64) {
			older := threadItem(t, d, "100.0", bMention)
			// The detector would fold A's message into B's item; two items
			// come from backfill-mentions, one per message.
			return older, threadItem(t, d, "100.0", aMention)
		},
		"B's item is from before the update and comes back from a snooze": func(t *testing.T, d *DB) (int64, int64) {
			older := threadItem(t, d, "100.0", bMention)
			_, err := d.Exec(`UPDATE inbox_items SET unlisted_messages = '', status = 'snoozed', snooze_until = '2000-01-01' WHERE id = ?`, older)
			require.NoError(t, err)
			newer := threadItem(t, d, "100.0", aMention) // no pending item of the thread: a new one
			n, err := d.UnsnoozeExpiredInboxItems()
			require.NoError(t, err)
			require.Equal(t, 1, n)
			return older, newer
		},
	}
	for name, seed := range seeds {
		for _, c := range []struct {
			name  string
			rules []inboxrules.Rule
			want  string
		}{{"fold A", foldA, ""}, {"top B", topB, "top:top-b"}} {
			t.Run(name+", "+c.name, func(t *testing.T) {
				d := openTestDB(t)
				saveRules(t, d, c.rules...)
				older, newer := seed(t, d)
				require.Equal(t, "fold:quiet-a", ruleResult(t, d, newer), "by itself A's item is folded")
				var updatedAt string
				require.NoError(t, d.QueryRow(`UPDATE inbox_items SET updated_at = '2026-01-01T00:00:00Z' WHERE id = ? RETURNING updated_at`, newer).Scan(&updatedAt))

				n, err := d.DeduplicateThreadInboxItems()
				require.NoError(t, err)
				require.Equal(t, 1, n)

				var status, reason string
				require.NoError(t, d.QueryRow(`SELECT status, resolved_reason FROM inbox_items WHERE id = ?`, older).Scan(&status, &reason))
				assert.Equal(t, []string{"resolved", "Merged duplicate"}, []string{status, reason})
				assert.Equal(t, c.want, ruleResult(t, d, newer), "the item that stays holds B's message too")
				assert.Contains(t, unlistedOf(t, d, newer), `{"sender":"1:UB","kind":"mention"}`)
				var gotUpdated string
				require.NoError(t, d.QueryRow(`SELECT updated_at FROM inbox_items WHERE id = ?`, newer).Scan(&gotUpdated))
				assert.Equal(t, updatedAt, gotUpdated, "the merge does not make the item younger")

				// A second run finds nothing to merge and changes nothing.
				n, err = d.DeduplicateThreadInboxItems()
				require.NoError(t, err)
				assert.Zero(t, n)
				assert.Equal(t, c.want, ruleResult(t, d, newer))
			})
		}
	}

	t.Run("a mention and a reply are not duplicates", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldA...)
		threadItem(t, d, "100.0", bMention)
		reply := threadItem(t, d, "100.0", InboxMention{TS: "102.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a"})
		n, err := d.DeduplicateThreadInboxItems()
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Equal(t, "fold:quiet-a", ruleResult(t, d, reply))
	})
}

// TestRules_BrokenLists (P2a): when mentions or unlisted_messages is not
// valid JSON, some messages of the item are not known. A fold rule by sender
// then leaves it visible, a top rule still works by the senders that are
// known, and both hold after the next message and after a merge.
func TestRules_BrokenLists(t *testing.T) {
	foldA := []inboxrules.Rule{foldRule("quiet-a", bySenders(ruleA))}
	topA := []inboxrules.Rule{topRule("top-a", bySenders(ruleA))}
	broken := `[{"sender":"1:UA"`

	t.Run("mentions of a channel item", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			rules []inboxrules.Rule
			want  string
		}{{"fold A", foldA, ""}, {"top A", topA, "top:top-a"}} {
			t.Run(c.name, func(t *testing.T) {
				d := openTestDB(t)
				saveRules(t, d, c.rules...)
				id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
				_, err := d.Exec(`UPDATE inbox_items SET mentions = ? WHERE id = ?`, broken, id)
				require.NoError(t, err)
				rematch(t, d)
				assert.Equal(t, c.want, ruleResult(t, d, id))

				appendMentions(t, d, id, mentionBy("200.0", ruleA))
				assert.Equal(t, c.want, ruleResult(t, d, id), "after the next message")
				assert.Contains(t, unlistedOf(t, d, id), `{"sender":"","kind":""}`, "the list was made again, and the unknown stays")
				mustMentions(t, func() string {
					it, err := d.GetInboxItemByID(int(id))
					require.NoError(t, err)
					return it.Mentions
				}())
				appendMentions(t, d, id, mentionBy("300.0", ruleA))
				assert.Equal(t, c.want, ruleResult(t, d, id), "the unknown is never taken out")
			})
		}
	})

	t.Run("unlisted_messages of a thread item", func(t *testing.T) {
		aReply := InboxMention{TS: "102.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a"}
		for _, c := range []struct {
			name  string
			rules []inboxrules.Rule
			want  string
		}{{"fold A", foldA, ""}, {"top A", topA, "top:top-a"}} {
			t.Run(c.name, func(t *testing.T) {
				d := openTestDB(t)
				saveRules(t, d, c.rules...)
				id := threadItem(t, d, "100.0", aReply)
				_, err := d.Exec(`UPDATE inbox_items SET unlisted_messages = ? WHERE id = ?`, broken, id)
				require.NoError(t, err)
				rematch(t, d)
				assert.Equal(t, c.want, ruleResult(t, d, id), "the thread's own sender is known, the others are not")

				foldThreadReply(t, d, id, InboxMention{TS: "103.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a2"})
				assert.Equal(t, c.want, ruleResult(t, d, id), "after the next message")
				assert.JSONEq(t, `[{"sender":"1:UA","kind":"thread_reply"},{"sender":"","kind":""}]`, unlistedOf(t, d, id))

				// Merged into a newer item of the thread, the unknown goes along.
				newer := threadItem(t, d, "100.0", InboxMention{TS: "104.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a3"})
				n, err := d.DeduplicateThreadInboxItems()
				require.NoError(t, err)
				require.Equal(t, 1, n)
				assert.Equal(t, c.want, ruleResult(t, d, newer), "after a merge")
				assert.Contains(t, unlistedOf(t, d, newer), `{"sender":"","kind":""}`)
			})
		}
	})

	t.Run("unlisted_messages of a channel item", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldA...)
		id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
		_, err := d.Exec(`UPDATE inbox_items SET unlisted_messages = 'null' WHERE id = ?`, id)
		require.NoError(t, err)
		rematch(t, d)
		assert.Equal(t, "", ruleResult(t, d, id))
		appendMentions(t, d, id, mentionBy("200.0", ruleA))
		assert.Equal(t, "", ruleResult(t, d, id))
		assert.JSONEq(t, `[{"sender":"","kind":""}]`, unlistedOf(t, d, id))

		// A rule that names only the channel still folds it.
		saveRules(t, d, foldRule("channel", byChannels(ruleChan)))
		assert.Equal(t, "fold:channel", ruleResult(t, d, id))
	})
}

// TestRules_OldThreadItemIsNotFolded (P2a): a thread item from before the
// update does not say who else wrote in the thread, so a rule that folds its
// last sender leaves it visible, also after a new reply by that sender.
func TestRules_OldThreadItemIsNotFolded(t *testing.T) {
	d := openTestDB(t)
	aReply := InboxMention{TS: "102.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a"}
	id := threadItem(t, d, "100.0", aReply)
	old := mustCreateInboxItem(t, d, InboxItem{ChannelID: "gmail:5:thr", MessageTS: "m1", SenderUserID: "a@example.com", TriggerType: "email_received"})
	plain := channelItem(t, d, "1:C2", mentionBy("100.0", ruleA))
	_, err := d.Exec(`UPDATE inbox_items SET unlisted_messages = ''`)
	require.NoError(t, err)

	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA, "a@example.com")))
	assert.Equal(t, "", ruleResult(t, d, id))
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, old), "an old item that holds one message is complete")
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, plain), "an old channel item that dropped nothing is complete")

	foldThreadReply(t, d, id, InboxMention{TS: "103.0", SenderID: ruleA, Trigger: "thread_reply", Text: "a2"})
	assert.Equal(t, "", ruleResult(t, d, id), "still not folded after a new reply by A")
	assert.JSONEq(t, `[{"sender":"1:UA","kind":"thread_reply"},{"sender":"","kind":""}]`, unlistedOf(t, d, id))

	// A top rule works by the sender that is known.
	saveRules(t, d, topRule("top-a", bySenders(ruleA)))
	assert.Equal(t, "top:top-a", ruleResult(t, d, id))

	// An old channel item that had dropped messages is incomplete too.
	_, err = d.Exec(`UPDATE inbox_items SET unlisted_messages = '', mentions_earlier = 3 WHERE id = ?`, plain)
	require.NoError(t, err)
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
	assert.Equal(t, "", ruleResult(t, d, plain))
	appendMentions(t, d, plain, mentionBy("200.0", ruleA))
	assert.Equal(t, "", ruleResult(t, d, plain))
	assert.JSONEq(t, `[{"sender":"","kind":""}]`, unlistedOf(t, d, plain), "A is listed in mentions; the unknown is what mentions does not list")
}

// TestRules_BusyChannelIsFolded (P2a): a channel item lists its 20 newest
// messages. The ones that fell off still count, so a busy channel is folded
// like a quiet one, and one message by somebody else among those that fell
// off keeps it visible.
func TestRules_BusyChannelIsFolded(t *testing.T) {
	many := func(from, n int, sender string) []InboxMention {
		out := make([]InboxMention, 0, n)
		for i := range n {
			out = append(out, mentionBy(fmt.Sprintf("%d.0", from+i), sender))
		}
		return out
	}
	earlierOf := func(t *testing.T, d *DB, id int64) int {
		it, err := d.GetInboxItemByID(int(id))
		require.NoError(t, err)
		require.Len(t, mustMentions(t, it.Mentions), InboxMentionsKeep)
		return it.MentionsEarlier
	}

	t.Run("25 messages by A in one cycle", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
		id := channelItem(t, d, ruleChan, many(100, 25, ruleA)...)
		assert.Equal(t, 5, earlierOf(t, d, id))
		assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id))
		assert.JSONEq(t, `[{"sender":"1:UA","kind":"mention"}]`, unlistedOf(t, d, id), "each pair once")
	})
	t.Run("25 messages by A, one at a time", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
		msgs := many(100, 25, ruleA)
		id := channelItem(t, d, ruleChan, msgs[0])
		for _, m := range msgs[1:] {
			appendMentions(t, d, id, m)
		}
		assert.Equal(t, 5, earlierOf(t, d, id))
		assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id))
	})
	t.Run("one by B among those that fell off", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
		id := channelItem(t, d, ruleChan, mentionBy("50.0", ruleB))
		for _, m := range many(100, 24, ruleA) {
			appendMentions(t, d, id, m)
		}
		assert.Equal(t, 5, earlierOf(t, d, id))
		assert.NotContains(t, func() string { it, _ := d.GetInboxItemByID(int(id)); return it.Mentions }(), ruleB, "B's message is no longer listed")
		assert.Equal(t, "", ruleResult(t, d, id), "and still it keeps the item visible")
		assert.JSONEq(t, `[{"sender":"1:UB","kind":"mention"},{"sender":"1:UA","kind":"mention"}]`, unlistedOf(t, d, id))
	})
	t.Run("one by B among those that fell off, in one cycle", func(t *testing.T) {
		d := openTestDB(t)
		saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
		id := channelItem(t, d, ruleChan, append([]InboxMention{mentionBy("50.0", ruleB)}, many(100, 24, ruleA)...)...)
		assert.Equal(t, "", ruleResult(t, d, id))
	})
}

// TestRules_UnreadableRuleMatchesNothing: a rule one of whose lists cannot be
// read matches nothing. An unreadable list is never taken for an empty one,
// which would mean "any".
func TestRules_UnreadableRuleMatchesNothing(t *testing.T) {
	for name, senders := range map[string]string{
		"not JSON": `["1:UA"`, "null": `null`, "an object": `{"1:UA":true}`, "not strings": `[1, 2]`, "empty text": ``,
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			// With senders read as "any" this rule would fold every mention.
			_, err := d.Exec(`INSERT INTO inbox_rules (rule_key, action, senders, kinds, label, origin, position)
				VALUES ('broken', 'fold', ?, '["mention"]', 'Broken', 'words', 0),
				       ('broken-top', 'top', '[]', ?, 'Broken too', 'words', 1),
				       ('fine', 'fold', '["1:UB"]', '[]', 'Fine', 'words', 2)`, senders, senders)
			require.NoError(t, err)

			byA := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
			byB := channelItem(t, d, "1:C2", mentionBy("100.0", ruleB))
			assert.Equal(t, "", ruleResult(t, d, byA), "a new item")
			assert.Equal(t, "fold:fine", ruleResult(t, d, byB), "a readable rule beside it still works")
			assert.Zero(t, rematch(t, d), "and a re-match agrees")
			assert.Equal(t, "", ruleResult(t, d, byA))

			_, rules, err := d.InboxSetup(context.Background())
			require.NoError(t, err)
			require.Len(t, rules, 3, "the rule is still listed, so the owner can remove it")
			assert.Equal(t, inboxrules.Rule{Key: "broken", Action: "fold", Label: "Broken", Origin: "words", Position: 0}, rules[0], "with no list at all")
			assert.Equal(t, []string{ruleB}, rules[2].Senders)
		})
	}
}

// TestSnoozeEnds_FollowsCurrentRules (the plan's review focus): an item is
// snoozed, the rules change, then the snooze ends. It follows the rules of
// now, not the ones of when it was snoozed.
func TestSnoozeEnds_FollowsCurrentRules(t *testing.T) {
	d := openTestDB(t)
	unfoldedThen := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	require.NoError(t, d.SnoozeInboxItem(int(unfoldedThen), "2000-01-01"))

	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
	foldedThen := channelItem(t, d, "1:C2", mentionBy("100.0", ruleA))
	require.Equal(t, "fold:quiet-a", ruleResult(t, d, foldedThen))
	require.NoError(t, d.SnoozeInboxItem(int(foldedThen), "2000-01-01"))
	saveRules(t, d, foldRule("quiet-b", bySenders(ruleB)), topRule("top-c2", byChannels("1:C2")))

	n, err := d.UnsnoozeExpiredInboxItems()
	require.NoError(t, err)
	require.Equal(t, 2, n)
	var status string
	require.NoError(t, d.QueryRow(`SELECT status FROM inbox_items WHERE id = ?`, unfoldedThen).Scan(&status))
	require.Equal(t, "pending", status)
	assert.Equal(t, "", ruleResult(t, d, unfoldedThen), "the rule that folded A is gone")
	assert.Equal(t, "top:top-c2", ruleResult(t, d, foldedThen))
}

type rulesSnapshot struct {
	Setup InboxSetup
	Rules []inboxrules.Rule
	Items string
}

// snapshotRules reads everything a save writes: the setup row, the rules
// with their age, and each item's result.
func snapshotRules(t *testing.T, d *DB) rulesSnapshot {
	t.Helper()
	setup, rules, err := d.InboxSetup(context.Background())
	require.NoError(t, err)
	var items, stored string
	require.NoError(t, d.QueryRow(`SELECT COALESCE(group_concat(id || '=' || rule_action || ':' || rule_key || '@' || updated_at || '/' || COALESCE(read_at, '-'), ' '), '')
		FROM (SELECT * FROM inbox_items ORDER BY id)`).Scan(&items))
	require.NoError(t, d.QueryRow(`SELECT COALESCE(group_concat(rule_key || '@' || created_at || '#' || position, ' '), '')
		FROM (SELECT * FROM inbox_rules ORDER BY rule_key)`).Scan(&stored))
	return rulesSnapshot{Setup: setup, Rules: rules, Items: items + " | " + stored}
}

// TestRules_StaleSaveWritesNothing (P3): two windows save with the revision
// both were shown. The second is refused and writes nothing: rules, state,
// words and every item stay as the first save left them.
func TestRules_StaleSaveWritesNothing(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	other := channelItem(t, d, "1:C2", mentionBy("100.0", ruleB))

	shown, _, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	require.Equal(t, InboxSetup{State: "new", FreshStart: "pending"}.State, shown.State)
	require.Zero(t, shown.Revision)

	rev, err := d.SaveInboxSetup(ctx, "rules", "quiet A please", shown.Revision, []inboxrules.Rule{foldRule("quiet-a", bySenders(ruleA))})
	require.NoError(t, err)
	require.Equal(t, int64(1), rev)
	before := snapshotRules(t, d)
	require.Equal(t, "rules", before.Setup.State)
	require.Equal(t, "quiet A please", before.Setup.Words)
	require.Equal(t, "fold:quiet-a", ruleResult(t, d, id))

	_, err = d.SaveInboxSetup(ctx, "skipped", "other words", shown.Revision, []inboxrules.Rule{foldRule("quiet-b", bySenders(ruleB))})
	var conflict *ErrInboxRevisionConflict
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, ErrInboxRevisionConflict{Now: 1, Given: 0}, *conflict)
	assert.Equal(t, before, snapshotRules(t, d))
	assert.Equal(t, "", ruleResult(t, d, other))

	// A revision from the future is refused the same way.
	_, err = d.SaveInboxSetup(ctx, "rules", "", 7, nil)
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, before, snapshotRules(t, d))

	// With the current revision the second window's save goes through.
	rev, err = d.SaveInboxSetup(ctx, "rules", "other words", 1, []inboxrules.Rule{foldRule("quiet-b", bySenders(ruleB))})
	require.NoError(t, err)
	assert.Equal(t, int64(2), rev)
	assert.Equal(t, "", ruleResult(t, d, id))
	assert.Equal(t, "fold:quiet-b", ruleResult(t, d, other))
}

// TestRules_SaveStoresTheList: the list is stored in its order, a rule
// without a key gets a random one, a rule that stays keeps its age, and a
// list the owner cannot save is refused before anything is written.
func TestRules_SaveStoresTheList(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	first := inboxrules.Rule{Action: "top", Origin: "guess", Label: "Lead first", Senders: []string{"lead@example.com"}, Position: 9}
	second := inboxrules.Rule{Action: "fold", Origin: "words", Label: "Quiet #release", Channels: []string{ruleChan}, Kinds: []string{"mention", "reaction"}}
	third := inboxrules.Rule{Key: "tickets", Action: "fold", Origin: "words", Label: "DEMO tickets", Projects: []string{"jira:DEMO", "linear:ENG"}}
	rev, err := d.SaveInboxSetup(ctx, "rules", "words", 0, []inboxrules.Rule{first, second, third})
	require.NoError(t, err)
	require.Equal(t, int64(1), rev)

	setup, rules, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	assert.Equal(t, "rules", setup.State)
	assert.Equal(t, "words", setup.Words)
	assert.Equal(t, int64(1), setup.Revision)
	require.Len(t, rules, 3)
	assert.Len(t, rules[0].Key, 16, "a random key")
	assert.NotEqual(t, rules[0].Key, rules[1].Key)
	for i, want := range []inboxrules.Rule{first, second, third} {
		got := rules[i]
		assert.Equal(t, i, got.Position, "the position is the place in the list")
		if want.Key != "" {
			assert.Equal(t, want.Key, got.Key)
		}
		got.Key, got.Position, want.Key, want.Position = "", 0, "", 0
		for _, list := range []*[]string{&want.Senders, &want.Channels, &want.Projects, &want.Kinds} {
			if *list == nil {
				*list = []string{}
			}
		}
		assert.Equal(t, want, got)
	}

	// The second rule goes, the others swap places and keep key and age.
	_, err = d.Exec(`UPDATE inbox_rules SET created_at = '2026-01-01T00:00:00Z'`)
	require.NoError(t, err)
	_, err = d.SaveInboxSetup(ctx, "rules", "words", 1, []inboxrules.Rule{rules[2], rules[0]})
	require.NoError(t, err)
	_, after, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	require.Len(t, after, 2)
	assert.Equal(t, []string{"tickets", rules[0].Key}, []string{after[0].Key, after[1].Key})
	var ages int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM inbox_rules WHERE created_at = '2026-01-01T00:00:00Z'`).Scan(&ages))
	assert.Equal(t, 2, ages, "a rule that stays keeps its created_at")

	// Refused lists write nothing.
	before := snapshotRules(t, d)
	many := make([]inboxrules.Rule, inboxrules.MaxRules+1)
	for i := range many {
		many[i] = foldRule(fmt.Sprintf("r%d", i), bySenders(ruleA))
	}
	_, err = d.SaveInboxSetup(ctx, "rules", "", 2, many)
	require.ErrorIs(t, err, inboxrules.ErrTooManyRules)
	_, err = d.SaveInboxSetup(ctx, "rules", "", 2, []inboxrules.Rule{{Key: "empty", Action: "fold", Origin: "words"}})
	require.ErrorIs(t, err, inboxrules.ErrEmptyRule)
	for name, bad := range map[string][]inboxrules.Rule{
		"an unknown action": {{Key: "x", Action: "hide", Origin: "words", Senders: []string{ruleA}}},
		"an unknown origin": {{Key: "x", Action: "fold", Origin: "model", Senders: []string{ruleA}}},
		"a key used twice":  {foldRule("x", bySenders(ruleA)), foldRule("x", bySenders(ruleB))},
	} {
		_, err = d.SaveInboxSetup(ctx, "rules", "", 2, bad)
		require.Error(t, err, name)
	}
	_, err = d.SaveInboxSetup(ctx, "done", "", 2, nil)
	require.Error(t, err, "an unknown state")
	assert.Equal(t, before, snapshotRules(t, d))

	// MaxRules rules are fine, and no rule at all leaves the setup set up.
	_, err = d.SaveInboxSetup(ctx, "rules", "", 2, many[:inboxrules.MaxRules])
	require.NoError(t, err)
	rev, err = d.SaveInboxSetup(ctx, "rules", "", 3, nil)
	require.NoError(t, err)
	setup, rules, err = d.InboxSetup(ctx)
	require.NoError(t, err)
	assert.Empty(t, rules)
	assert.Equal(t, InboxSetup{State: "rules", Revision: rev, FreshStart: setup.FreshStart}, setup)
}

// A database whose setup row is missing reads as new and takes a save.
func TestRules_MissingSetupRow(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	_, err := d.Exec(`DELETE FROM inbox_setup`)
	require.NoError(t, err)
	setup, rules, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	assert.Equal(t, InboxSetup{State: "new", FreshStart: "none"}, setup)
	assert.Empty(t, rules)
	rev, err := d.SaveInboxSetup(ctx, "skipped", "", 0, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(1), rev)
	setup, _, err = d.InboxSetup(ctx)
	require.NoError(t, err)
	assert.Equal(t, InboxSetup{State: "skipped", Revision: 1, FreshStart: "none"}, setup)
}

// TestRules_FaultRollsBack: a failure after any statement of the save leaves
// the rules, the setup row and every item as they were.
func TestRules_FaultRollsBack(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)), foldRule("stays", bySenders("x@example.com")))
	before := snapshotRules(t, d)
	next := []inboxrules.Rule{foldRule("stays", bySenders("y@example.com")), topRule("top-a", bySenders(ruleA)), foldRule("new", byKinds("reaction"))}
	t.Cleanup(func() { faultAfter = nil })

	// One seam after the removal, one after each rule, one after the setup
	// row and one after the re-match.
	const seams = 1 + 3 + 1 + 1
	for failAt := 1; failAt <= seams; failAt++ {
		calls := 0
		faultAfter = func(step string) error {
			if step != "inbox_setup.save" {
				return nil
			}
			if calls++; calls == failAt {
				return errInjected
			}
			return nil
		}
		_, err := d.SaveInboxSetup(ctx, "skipped", "new words", before.Setup.Revision, next)
		require.ErrorIs(t, err, errInjected, "seam %d", failAt)
		require.Equal(t, failAt, calls, "the save stops at the seam that failed")
		assert.Equal(t, before, snapshotRules(t, d), "seam %d left a partial write", failAt)
		assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id))
	}

	calls := 0
	faultAfter = func(step string) error {
		if step == "inbox_setup.save" {
			calls++
		}
		return nil
	}
	_, err := d.SaveInboxSetup(ctx, "skipped", "new words", before.Setup.Revision, next)
	require.NoError(t, err)
	assert.Equal(t, seams, calls, "every statement of the save has its seam")
	assert.Equal(t, "top:top-a", ruleResult(t, d, id))
}

// TestRematch_RepairsAndIsQuiet (P2, P2b): a row whose result is stale is
// fixed, nothing else of it changes, and a second call changes no row.
func TestRematch_RepairsAndIsQuiet(t *testing.T) {
	d := openTestDB(t)
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)), topRule("top-b", bySenders(ruleB)))
	byA := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	byB := channelItem(t, d, "1:C2", mentionBy("100.0", ruleB))
	plain := channelItem(t, d, "1:C3", mentionBy("100.0", "1:UC"))
	due := mustCreateInboxItem(t, d, InboxItem{ChannelID: ruleChan, MessageTS: "due-1", SenderUserID: ruleA, TriggerType: "target_due"})
	closed := channelItem(t, d, "1:C4", mentionBy("100.0", ruleA))
	require.NoError(t, d.DismissInboxItem(int(closed)))
	assert.Zero(t, rematch(t, d), "everything was decided when it was written")

	// Stale results, as a row from the other host or an older build brings.
	_, err := d.Exec(`UPDATE inbox_items SET updated_at = '2026-01-01T00:00:00Z', read_at = '2026-01-02T00:00:00Z', mentioned_at = '2026-01-03T00:00:00Z'`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE inbox_items SET rule_action = '', rule_key = '' WHERE id = ?`, byA)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE inbox_items SET rule_action = 'fold', rule_key = 'gone' WHERE id IN (?, ?, ?, ?)`, byB, plain, due, closed)
	require.NoError(t, err)
	rowOf := func(id int64) string {
		var row string
		require.NoError(t, d.QueryRow(`SELECT status || '|' || updated_at || '|' || COALESCE(read_at, '-') || '|' || mentioned_at || '|' || mentions || '|' || unlisted_messages || '|' || snippet
			FROM inbox_items WHERE id = ?`, id).Scan(&row))
		return row
	}
	before := map[int64]string{}
	for _, id := range []int64{byA, byB, plain, due, closed} {
		before[id] = rowOf(id)
	}

	assert.Equal(t, 4, rematch(t, d))
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, byA))
	assert.Equal(t, "top:top-b", ruleResult(t, d, byB))
	assert.Equal(t, "", ruleResult(t, d, plain))
	assert.Equal(t, "", ruleResult(t, d, due), "a row outside the feed loses a result it should not have")
	assert.Equal(t, "fold:gone", ruleResult(t, d, closed), "a closed item is not touched")
	for id, row := range before {
		assert.Equal(t, row, rowOf(id), "item %d: only the result may change", id)
	}
	assert.Zero(t, rematch(t, d), "a second call changes no row")

	// With no rule left, one statement clears what is there.
	_, err = d.Exec(`DELETE FROM inbox_rules`)
	require.NoError(t, err)
	assert.Equal(t, 2, rematch(t, d))
	assert.Equal(t, "", ruleResult(t, d, byA))
	assert.Zero(t, rematch(t, d))
	for id, row := range before {
		assert.Equal(t, row, rowOf(id), "item %d: only the result may change", id)
	}
}

// TestItemMessages: what an item's lists say about its messages, case by
// case (the plan's Task 2).
func TestItemMessages(t *testing.T) {
	pair := func(sender, kind string) inboxrules.Message {
		return inboxrules.Message{Sender: sender, Kind: kind}
	}
	unknown := inboxrules.Message{}
	twoListed := `[{"ts":"1.0","sender":"1:UA","trigger":"mention","text":"a"},{"ts":"2.0","sender":"1:UB","trigger":"reaction","text":"b"}]`
	oneDeleted := `[{"ts":"1.0","sender":"1:UA","trigger":"mention","text":"a"},{"ts":"2.0","sender":"1:UB","trigger":"mention","text":""}]`
	allDeleted := `[{"ts":"1.0","sender":"1:UA","trigger":"mention","text":""},{"ts":"2.0","sender":"1:UB","trigger":"mention","text":""}]`
	channel := ruleItem{channel: ruleChan, sender: ruleB, trigger: "mention", mentions: "[]", unlisted: "[]"}
	thread := ruleItem{channel: ruleChan, threadTS: "100.0", sender: ruleA, trigger: "thread_reply", mentions: "[]", unlisted: "[]"}
	with := func(it ruleItem, set func(*ruleItem)) ruleItem {
		set(&it)
		return it
	}

	cases := []struct {
		name string
		item ruleItem
		want []inboxrules.Message
	}{
		{"both lists empty: the row's own sender and trigger", channel, []inboxrules.Message{pair(ruleB, "mention")}},
		{"the entries of mentions", with(channel, func(it *ruleItem) { it.mentions = twoListed }),
			[]inboxrules.Message{pair(ruleA, "mention"), pair(ruleB, "reaction")}},
		{"plus the pairs of unlisted_messages, each once", with(channel, func(it *ruleItem) {
			it.mentions = twoListed
			it.unlisted = `[{"sender":"1:UC","kind":"dm"},{"sender":"1:UA","kind":"mention"}]`
		}), []inboxrules.Message{pair(ruleA, "mention"), pair(ruleB, "reaction"), pair("1:UC", "dm")}},
		{"a deleted message is left out", with(channel, func(it *ruleItem) { it.mentions = oneDeleted }),
			[]inboxrules.Message{pair(ruleA, "mention")}},
		{"unless all are deleted", with(channel, func(it *ruleItem) { it.mentions = allDeleted }),
			[]inboxrules.Message{pair(ruleA, "mention"), pair(ruleB, "mention")}},
		{"all listed deleted beside unlisted ones: those count", with(channel, func(it *ruleItem) {
			it.mentions = allDeleted
			it.unlisted = `[{"sender":"1:UC","kind":"mention"}]`
		}), []inboxrules.Message{pair("1:UC", "mention")}},
		{"a thread item: its pairs", with(thread, func(it *ruleItem) {
			it.unlisted = `[{"sender":"1:UB","kind":"mention"},{"sender":"1:UA","kind":"thread_reply"}]`
		}), []inboxrules.Message{pair(ruleB, "mention"), pair(ruleA, "thread_reply")}},

		{"written before the update, one message: complete", with(channel, func(it *ruleItem) { it.unlisted = "" }),
			[]inboxrules.Message{pair(ruleB, "mention")}},
		{"written before the update, a list that dropped nothing: complete", with(channel, func(it *ruleItem) {
			it.unlisted, it.mentions = "", twoListed
		}), []inboxrules.Message{pair(ruleA, "mention"), pair(ruleB, "reaction")}},
		{"written before the update, a thread: own and unknown", with(thread, func(it *ruleItem) { it.unlisted = "" }),
			[]inboxrules.Message{pair(ruleA, "thread_reply"), unknown}},
		{"written before the update, messages dropped: own and unknown", with(channel, func(it *ruleItem) {
			it.unlisted, it.mentions, it.earlier = "", twoListed, 4
		}), []inboxrules.Message{pair(ruleA, "mention"), pair(ruleB, "reaction"), pair(ruleB, "mention"), unknown}},

		{"unlisted_messages broken, a channel item: unknown", with(channel, func(it *ruleItem) {
			it.unlisted, it.mentions = `[{"sender"`, twoListed
		}), []inboxrules.Message{pair(ruleA, "mention"), pair(ruleB, "reaction"), unknown}},
		{"unlisted_messages broken, a thread: own and unknown", with(thread, func(it *ruleItem) { it.unlisted = `{}` }),
			[]inboxrules.Message{pair(ruleA, "thread_reply"), unknown}},
		{"mentions broken: own and unknown, beside the stored pairs", with(channel, func(it *ruleItem) {
			it.mentions, it.unlisted = `[{"ts"`, `[{"sender":"1:UC","kind":"dm"}]`
		}), []inboxrules.Message{pair("1:UC", "dm"), pair(ruleB, "mention"), unknown}},

		{"a ticket has no sender", ruleItem{channel: "DEMO-12", sender: "DEMO-12", trigger: "jira_comment_mention", mentions: "[]", unlisted: "[]"},
			[]inboxrules.Message{pair("", "comment")}},
		{"mail", ruleItem{channel: "gmail:5:thr", sender: "lead@example.com", trigger: "email_received", mentions: "[]", unlisted: "[]"},
			[]inboxrules.Message{pair("lead@example.com", "email")}},
		{"a mail thread written before the update is complete", ruleItem{channel: "gmail:5:thr", threadTS: "thr", sender: "lead@example.com", trigger: "email_received", mentions: "[]"},
			[]inboxrules.Message{pair("lead@example.com", "email")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, itemMessages(c.item))
		})
	}

	assert.Equal(t, "jira:DEMO-12", ruleItem{channel: "DEMO-12", trigger: "jira_assigned"}.project())
	assert.Equal(t, "linear:ENG-7", ruleItem{channel: "ENG-7", trigger: "linear_comment_mention"}.project())
	assert.Equal(t, "", channel.project())
}

// BenchmarkRematchOpenInboxItems: the write lock a full re-match holds over
// 5,000 open items and 20 rules when every result changes, on a database in
// memory and on a file opened as the app opens it (Open: WAL, synchronous
// NORMAL). Either must stay under the 200 ms at which the lock log counts a
// transaction as slow (spec §1.3); run it with
//
//	go test ./internal/db/ -run '^$' -bench RematchOpenInboxItems -benchtime 10x
func BenchmarkRematchOpenInboxItems(b *testing.B) {
	b.Run("memory", func(b *testing.B) { benchmarkRematch(b, ":memory:") })
	b.Run("file", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "watchtower.db")
		benchmarkRematch(b, path)
		d, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}
		defer d.Close()
		var mode string
		if err := d.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
			b.Fatalf("the file database is not in WAL mode: %q, %v", mode, err)
		}
	})
}

func benchmarkRematch(b *testing.B, path string) {
	const items = 5000
	d, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer d.Close()
	seedRematchBenchmark(b, d, items)

	// Two lists of 20 rules that decide every item, each the other way
	// round, so every run changes every row.
	lists := [2][]string{rematchBenchRules("a", "fold", "top"), rematchBenchRules("b", "top", "fold")}
	ctx := context.Background()
	b.ResetTimer()
	for i := range b.N {
		b.StopTimer()
		if _, err := d.Exec(`DELETE FROM inbox_rules`); err != nil {
			b.Fatal(err)
		}
		for _, q := range lists[i%2] {
			if _, err := d.Exec(q); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		changed, err := d.RematchOpenInboxItems(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if changed != items {
			b.Fatalf("changed %d rows, want all %d", changed, items)
		}
	}
	b.StopTimer()
}

// rematchBenchRules is 20 inserts: 18 rules that match nothing (each still
// compared with every item), one that decides the items of the even
// channels and one that decides the others.
func rematchBenchRules(prefix, even, odd string) []string {
	var out []string
	for i := range 18 {
		out = append(out, fmt.Sprintf(`INSERT INTO inbox_rules (rule_key, action, senders, kinds, origin, position)
			VALUES ('%s-miss-%d', 'fold', '["9:U%d","nobody%d@example.com"]', '["mention","dm"]', 'words', %d)`, prefix, i, i, i, i))
	}
	for i, half := range []struct{ action, name string }{{even, "even"}, {odd, "odd"}} {
		out = append(out, fmt.Sprintf(`INSERT INTO inbox_rules (rule_key, action, channels, kinds, origin, position)
			VALUES ('%s-%s', '%s', '%s', '["mention","thread_reply"]', 'words', %d)`,
			prefix, half.name, half.action, rematchBenchChannelList(i), 18+i))
	}
	return out
}

// rematchBenchChannels is how many channels the benchmark's items spread
// over.
const rematchBenchChannels = 40

// rematchBenchChannelList is the JSON list of the even (parity 0) or odd
// (parity 1) channels.
func rematchBenchChannelList(parity int) string {
	var ids []string
	for c := parity; c < rematchBenchChannels; c += 2 {
		ids = append(ids, fmt.Sprintf(`"1:C%d"`, c))
	}
	return "[" + strings.Join(ids, ",") + "]"
}

// seedRematchBenchmark stores n open items of every shape: channel items
// with a full list of 20 messages and dropped ones, channel items with a few
// messages, thread items, and single-message items.
func seedRematchBenchmark(tb testing.TB, d *DB, n int) {
	tb.Helper()
	text := strings.Repeat("a message of ordinary length. ", 5)
	listOf := func(k int) string {
		var list []InboxMention
		for j := range k {
			list = append(list, InboxMention{TS: fmt.Sprintf("%d.0", 1000+j), SenderID: fmt.Sprintf("1:U%d", j%4), Trigger: "mention", Text: text, Permalink: "https://example.com/archives/C1/p1000"})
		}
		packed, _, _ := PackInboxMentions(list)
		return packed
	}
	full, few := listOf(InboxMentionsKeep), listOf(3)
	tx, err := d.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO inbox_items (channel_id, message_ts, thread_ts, sender_user_id, trigger_type, snippet, status, mentions, mentions_earlier, unlisted_messages)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		tb.Fatal(err)
	}
	defer stmt.Close()
	for i := range n {
		// Even items sit in even channels, so the two deciding rules split
		// the items in half.
		channel := fmt.Sprintf("1:C%d", (i%(rematchBenchChannels/2))*2+i%2)
		ts, sender := fmt.Sprintf("%d.0", i), fmt.Sprintf("1:U%d", i%7)
		status := "pending"
		if i%10 == 9 {
			status = "snoozed"
		}
		var args []any
		switch i % 4 {
		case 0:
			args = []any{channel, ts, "", sender, "mention", text, status, full, 12, `[{"sender":"1:U5","kind":"mention"},{"sender":"1:U6","kind":"mention"}]`}
		case 1:
			args = []any{channel, ts, "", sender, "mention", text, status, few, 0, `[]`}
		case 2:
			args = []any{channel, ts, "900.0", sender, "thread_reply", text, status, `[]`, 0, `[{"sender":"1:U1","kind":"mention"},{"sender":"1:U2","kind":"thread_reply"},{"sender":"1:U3","kind":"thread_reply"}]`}
		default:
			args = []any{channel, ts, "", sender, "mention", text, status, `[]`, 0, `[]`}
		}
		if _, err := stmt.Exec(args...); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
}

// The benchmark's fixture does what its doc says: every item is decided by
// one list of rules and differently by the other.
func TestRematchBenchmarkFixture(t *testing.T) {
	d := openTestDB(t)
	const items = 200
	seedRematchBenchmark(t, d, items)
	for round, list := range [][]string{rematchBenchRules("a", "fold", "top"), rematchBenchRules("b", "top", "fold"), rematchBenchRules("a", "fold", "top")} {
		_, err := d.Exec(`DELETE FROM inbox_rules`)
		require.NoError(t, err)
		for _, q := range list {
			_, err := d.Exec(q)
			require.NoError(t, err)
		}
		assert.Equal(t, items, rematch(t, d), "round %d", round)
		var folded int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE rule_action = 'fold'`).Scan(&folded))
		assert.Equal(t, items/2, folded, "round %d", round)
	}
}

// A failed match rolls the item back: the detector's write and the rule
// result are one transaction, so the item is found again later.
func TestRules_FailedMatchRollsTheItemBack(t *testing.T) {
	d := openTestDB(t)
	id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	thread := threadItem(t, d, "100.0", InboxMention{TS: "101.0", SenderID: ruleB, Trigger: "mention", Text: "b"})
	dupe := threadItem(t, d, "100.0", InboxMention{TS: "102.0", SenderID: ruleA, Trigger: "mention", Text: "a"})
	_, err := d.Exec(`DROP TABLE inbox_rules`)
	require.NoError(t, err)

	_, err = d.CreateInboxItem(InboxItem{ChannelID: "1:C9", MessageTS: "1.0", SenderUserID: ruleA, TriggerType: "mention"})
	require.Error(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE channel_id = '1:C9'`).Scan(&n))
	assert.Zero(t, n, "CreateInboxItem")

	_, err = d.AppendInboxMentions(int(id), InboxItem{MessageTS: "200.0", SenderUserID: ruleB}, []InboxMention{mentionBy("200.0", ruleB)})
	require.Error(t, err)
	it, err := d.GetInboxItemByID(int(id))
	require.NoError(t, err)
	assert.Len(t, mustMentions(t, it.Mentions), 1, "AppendInboxMentions")

	require.Error(t, d.UpdateInboxItemSnippet(int(thread), "103.0", ruleA, "new", "", "new", "", nil))
	it, err = d.GetInboxItemByID(int(thread))
	require.NoError(t, err)
	assert.Equal(t, "101.0", it.MessageTS, "UpdateInboxItemSnippet")

	_, err = d.DeduplicateThreadInboxItems()
	require.Error(t, err)
	var status string
	require.NoError(t, d.QueryRow(`SELECT status FROM inbox_items WHERE id = ?`, thread).Scan(&status))
	assert.Equal(t, "pending", status, "DeduplicateThreadInboxItems")
	_ = dupe
}

// errors.Is must still see a UNIQUE conflict through CreateInboxItem's
// transaction: the detectors read it as "already surfaced" by its text.
func TestRules_CreateStillReportsTheUniqueConflict(t *testing.T) {
	d := openTestDB(t)
	it := InboxItem{ChannelID: ruleChan, MessageTS: "100.0", SenderUserID: ruleA, TriggerType: "mention"}
	mustCreateInboxItem(t, d, it)
	_, err := d.CreateInboxItem(it)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UNIQUE")
	assert.False(t, errors.Is(err, context.Canceled))
}

// TestRules_DeletedMessageThatFallsOffIsForgotten: every listed message is
// deleted, so the item still matches by them; once a live message pushes the
// oldest one off the list, its sender does not count any more.
func TestRules_DeletedMessageThatFallsOffIsForgotten(t *testing.T) {
	d := openTestDB(t)
	saveRules(t, d, foldRule("quiet-a", bySenders(ruleA)))
	list := []InboxMention{{TS: "1.0", SenderID: ruleB, Trigger: "mention"}}
	for i := 2; i <= InboxMentionsKeep; i++ {
		list = append(list, InboxMention{TS: fmt.Sprintf("%d.0", i), SenderID: ruleA, Trigger: "mention"})
	}
	raw, _, _ := PackInboxMentions(list)
	id := mustCreateInboxItem(t, d, InboxItem{ChannelID: ruleChan, MessageTS: "20.0", SenderUserID: ruleA, TriggerType: "mention", Mentions: raw})
	require.Equal(t, "", ruleResult(t, d, id))

	grew, err := d.AppendInboxMentions(int(id), InboxItem{MessageTS: "21.0", SenderUserID: ruleA}, []InboxMention{mentionBy("21.0", ruleA)})
	require.NoError(t, err)
	require.True(t, grew)
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id))
}

// TestRules_SaveKeepsAnUnreadableRule (spec C25): a save that sends a stored
// rule that cannot be read back by its key, with no list, leaves its row as
// it is and only moves it. The exception covers no other rule.
func TestRules_SaveKeepsAnUnreadableRule(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	_, err := d.Exec(`INSERT INTO inbox_rules (rule_key, action, senders, kinds, label, origin, position, created_at)
		VALUES ('broken', 'fold', '["1:UA"', '["mention"]', 'Broken', 'words', 0, '2026-01-01T00:00:00Z')`)
	require.NoError(t, err)
	row := func() (r string) {
		require.NoError(t, d.QueryRow(`SELECT action || senders || kinds || label || origin || created_at || '#' || position
			FROM inbox_rules WHERE rule_key = 'broken'`).Scan(&r))
		return r
	}
	require.Contains(t, row(), "#0")
	id := channelItem(t, d, ruleChan, mentionBy("100.0", ruleA))
	kept := inboxrules.Rule{Key: "broken", Action: "top", Label: "Other words"}

	_, err = d.SaveInboxSetup(ctx, "rules", "", 0, []inboxrules.Rule{foldRule("quiet-a", bySenders(ruleA)), kept})
	require.NoError(t, err)
	assert.Equal(t, `fold["1:UA"["mention"]Brokenwords2026-01-01T00:00:00Z#1`, row())
	assert.Equal(t, "fold:quiet-a", ruleResult(t, d, id))

	before := snapshotRules(t, d)
	_, err = d.SaveInboxSetup(ctx, "rules", "", 1, []inboxrules.Rule{kept, kept})
	require.Error(t, err, "the same key twice")
	_, err = d.SaveInboxSetup(ctx, "rules", "", 1, []inboxrules.Rule{kept, {Key: "quiet-a", Action: "fold", Origin: "words"}})
	require.ErrorIs(t, err, inboxrules.ErrEmptyRule, "a readable rule sent with no list")
	many := []inboxrules.Rule{kept}
	for i := range inboxrules.MaxRules {
		many = append(many, foldRule(fmt.Sprintf("r%d", i), bySenders(ruleA)))
	}
	_, err = d.SaveInboxSetup(ctx, "rules", "", 1, many)
	require.ErrorIs(t, err, inboxrules.ErrTooManyRules, "it counts like any other")
	assert.Equal(t, before, snapshotRules(t, d))

	// Given lists, it is a rule like any other again.
	_, err = d.SaveInboxSetup(ctx, "rules", "", 1, []inboxrules.Rule{foldRule("broken", bySenders(ruleB))})
	require.NoError(t, err)
	assert.Contains(t, row(), `["1:UB"]`)
}
