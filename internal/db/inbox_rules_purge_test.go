package db

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/inboxrules"
)

// rawRule inserts a rule as the table stores it, lists as given.
func rawRule(t *testing.T, d *DB, key, action, senders, channels, projects, kinds, label string, position int) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO inbox_rules (rule_key, action, senders, channels, projects, kinds, label, origin, position)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'words', ?)`, key, action, senders, channels, projects, kinds, label, position)
	require.NoError(t, err)
}

// storedRules reads every rule as the table stores it: key → "senders |
// channels | projects | kinds | label".
func storedRules(t *testing.T, d *DB) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT rule_key, senders || ' | ' || channels || ' | ' || projects || ' | ' || kinds || ' | ' || label FROM inbox_rules`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		require.NoError(t, rows.Scan(&k, &v))
		out[k] = v
	}
	require.NoError(t, rows.Err())
	return out
}

func setupRevision(t *testing.T, d *DB) int64 {
	t.Helper()
	setup, _, err := d.InboxSetup(context.Background())
	require.NoError(t, err)
	return setup.Revision
}

func purgeRules(t *testing.T, d *DB, source string, id int64) int {
	t.Helper()
	n, err := d.PurgeInboxRules(context.Background(), source, id)
	require.NoError(t, err)
	return n
}

func execEach(t *testing.T, d *DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		_, err := d.Exec(q)
		require.NoError(t, err, q)
	}
}

// TestPurge02_InboxRulesLoseTheAccount (PURGE-02, promise P3a): when an
// account's data is wiped, its people and channels leave the owner's Inbox
// rules, and no rule grows wider by it.
func TestPurge02_InboxRulesLoseTheAccount(t *testing.T) {
	// BEHAVIOR PURGE-02 — see docs/inventory/account-purge.md
	// Do not weaken or remove without explicit owner approval.
	ctx := context.Background()

	t.Run("slack accounts 1 and 11", func(t *testing.T) {
		d := openTestDB(t)
		execEach(t, d,
			`INSERT INTO users (id, name, display_name) VALUES ('1:UA', 'a', 'Colleague A'), ('11:UB', 'b', 'Colleague B'), ('11:UC', 'c', '')`,
			`INSERT INTO channels (id, name, type) VALUES ('1:C1', 'release', 'public'), ('11:C2', 'ops', 'private'), ('11:D3', 'D3', 'dm')`)
		rawRule(t, d, "only-1", "fold", `["1:UA"]`, `[]`, `[]`, `[]`, "Messages from Colleague A", 0)
		rawRule(t, d, "shared", "fold", `["1:UA","11:UB"]`, `["1:C1","11:C2","11:C9"]`, `[]`, `["mention"]`, "Mentions from Colleague A and Colleague B", 1)
		rawRule(t, d, "no-names", "top", `[]`, `[]`, `["jira:DEMO"]`, `["assigned"]`, "Tickets assigned to you", 2)
		rawRule(t, d, "broken", "fold", `["1:UA"`, `[]`, `[]`, `[]`, "Broken", 3)
		rawRule(t, d, "not-strings", "fold", `["1:UA", 5]`, `["1:C1"]`, `[]`, `[]`, "Not strings", 4)
		rawRule(t, d, "channel-of-1", "fold", `["11:UB"]`, `["1:C1"]`, `[]`, `[]`, "Colleague B in #release", 5)
		rawRule(t, d, "of-11", "top", `[]`, `["11:C2","11:D3"]`, `[]`, `["reaction","thread_reply"]`, "Ops", 6)
		rawRule(t, d, "unnamed-left", "top", `["1:UA","11:UC","11:UX","lead@example.com"]`, `["1:C1","11:D3","11:C2"]`, `["linear:ENG"]`, `[]`, "Old", 7)
		before := storedRules(t, d)

		byB := channelItem(t, d, "11:C2", InboxMention{TS: "1.0", SenderID: "11:UB", Trigger: "mention", Text: "b"})
		byA := channelItem(t, d, "11:C9", InboxMention{TS: "1.0", SenderID: "1:UA", Trigger: "mention", Text: "a"})
		rematch(t, d)
		require.Equal(t, "fold:shared", ruleResult(t, d, byB))
		require.Equal(t, "fold:only-1", ruleResult(t, d, byA))
		shown := setupRevision(t, d)

		// Another source changes nothing at all.
		for _, source := range []string{"jira", "linear", "calendar", ""} {
			assert.Zero(t, purgeRules(t, d, source, 1), source)
		}
		assert.Equal(t, before, storedRules(t, d))
		assert.Equal(t, shown, setupRevision(t, d), "not even the revision")
		// Nor does an account no rule names, except for the revision.
		assert.Zero(t, purgeRules(t, d, "slack", 2))
		assert.Equal(t, before, storedRules(t, d))
		assert.Equal(t, shown+1, setupRevision(t, d))

		assert.Equal(t, 4, purgeRules(t, d, "slack", 1))
		after := storedRules(t, d)
		assert.NotContains(t, after, "only-1", "a rule only of account 1 is deleted")
		assert.NotContains(t, after, "channel-of-1", "a rule whose channels became empty is deleted: it would match every channel")
		assert.Equal(t, `["11:UB"] | ["11:C2","11:C9"] | [] | ["mention"] | Mentions from Colleague B in #ops and 1 other channel`, after["shared"],
			"a shared rule keeps the rest and gets a new label; 1: is not 11:")
		assert.Equal(t, `["11:UC","11:UX","lead@example.com"] | ["11:D3","11:C2"] | ["linear:ENG"] | [] | Messages from c, lead@example.com and 1 other person in #ops, 1 other channel and ENG`,
			after["unnamed-left"], "a person is shown by a name, an id with none is counted, never shown")
		for _, key := range []string{"no-names", "broken", "not-strings", "of-11"} {
			assert.Equal(t, before[key], after[key], "%s stays as it is", key)
		}
		assert.Equal(t, shown+2, setupRevision(t, d))
		assert.Equal(t, "fold:shared", ruleResult(t, d, byB), "the items are matched again")
		assert.Equal(t, "", ruleResult(t, d, byA), "no rule names account 1's person any more")

		// A save from a screen opened before the wipe is refused.
		_, err := d.SaveInboxSetup(ctx, "rules", "", shown, []inboxrules.Rule{foldRule("stale", bySenders("1:UA"))})
		var conflict *ErrInboxRevisionConflict
		require.ErrorAs(t, err, &conflict)
		assert.Equal(t, after, storedRules(t, d))

		// A second run changes no rule, and moves the revision on again.
		assert.Zero(t, purgeRules(t, d, "slack", 1))
		assert.Equal(t, after, storedRules(t, d))
		assert.Equal(t, shown+3, setupRevision(t, d))
	})

	t.Run("no saved rules", func(t *testing.T) {
		d := openTestDB(t)
		shown := setupRevision(t, d)
		for i, source := range []string{"slack", "google", "imap"} {
			assert.Zero(t, purgeRules(t, d, source, 1))
			assert.Equal(t, shown+int64(i)+1, setupRevision(t, d), source)
		}
		// The screen opened before may hold the account's people in a list
		// not saved yet.
		_, err := d.SaveInboxSetup(ctx, "rules", "", shown, []inboxrules.Rule{foldRule("stale", bySenders("1:UA"))})
		var conflict *ErrInboxRevisionConflict
		require.ErrorAs(t, err, &conflict)
		assert.Empty(t, storedRules(t, d))
		setup, _, err := d.InboxSetup(ctx)
		require.NoError(t, err)
		assert.Equal(t, "new", setup.State, "the state stays")
	})

	// mailboxes: Google accounts 1 and 2, mail account 3.
	mailboxes := func(t *testing.T) *DB {
		d := openTestDB(t)
		execEach(t, d,
			`INSERT INTO google_accounts (id, email, status) VALUES (1, 'me@example.com', 'ok'), (2, 'me2@example.com', 'ok')`,
			`INSERT INTO email_accounts (id, provider, email_address, host, security) VALUES (3, 'imap', 'me3@example.com', 'imap.example.com', 'ssl')`,
			`INSERT INTO gmail_messages (account_id, id, from_email) VALUES
				(1, 'm1', 'only1@example.com'), (1, 'm2', 'both@example.com'), (1, 'm3', 'imap-too@example.com'),
				(2, 'm4', 'Both@Example.com')`,
			`INSERT INTO imap_messages (account_id, uid, uidvalidity, from_email) VALUES (3, 1, 7, 'IMAP-too@example.com'), (3, 2, 7, 'only3@example.com')`)
		rawRule(t, d, "only-1", "fold", `["only1@example.com"]`, `[]`, `[]`, `[]`, "Old", 0)
		rawRule(t, d, "two-boxes", "fold", `["BOTH@example.com","only1@example.com"]`, `[]`, `[]`, `["email"]`, "Old", 1)
		rawRule(t, d, "mixed", "top", `["imap-too@example.com","nobody@example.com","only3@example.com","1:UA"]`, `[]`, `[]`, `[]`, "Old", 2)
		rawRule(t, d, "threads", "fold", `[]`, `["gmail:1:thr","gmail:2:thr","imap:1:7:INBOX","imap:3:7:INBOX","1:C1"]`, `[]`, `["email"]`, "Old", 3)
		rawRule(t, d, "thread-of-1", "fold", `[]`, `["gmail:1:thr"]`, `[]`, `[]`, "Old", 4)
		rawRule(t, d, "broken", "fold", `["only1@example.com"`, `["gmail:1:thr"]`, `[]`, `[]`, "Broken", 5)
		return d
	}

	t.Run("a Google account", func(t *testing.T) {
		d := mailboxes(t)
		before := storedRules(t, d)
		shown := setupRevision(t, d)
		check := func(t *testing.T) map[string]string {
			after := storedRules(t, d)
			assert.NotContains(t, after, "only-1", "an address no other mailbox has goes, and its rule with it")
			assert.NotContains(t, after, "thread-of-1")
			assert.Equal(t, `["BOTH@example.com"] | [] | [] | ["email"] | Mail from BOTH@example.com`, after["two-boxes"],
				"an address another mailbox has stays, in any letter case")
			assert.Equal(t, `["imap-too@example.com","only3@example.com","1:UA"] | [] | [] | [] | Messages from imap-too@example.com, only3@example.com and 1 other person`,
				after["mixed"], "an address no mailbox knows goes too; a Slack id is not this account's")
			assert.Equal(t, `[] | ["gmail:2:thr","imap:1:7:INBOX","imap:3:7:INBOX","1:C1"] | [] | ["email"] | Mail in 4 channels`, after["threads"],
				"Google account 1 is not mail account 1, nor Slack account 1")
			assert.Equal(t, before["broken"], after["broken"])
			return after
		}
		assert.Equal(t, 5, purgeRules(t, d, "google", 1))
		after := check(t)
		assert.Equal(t, shown+1, setupRevision(t, d))

		// The wipe goes on and deletes the account's messages; a setup
		// screen opened after the first pass saves a rule with the address.
		execEach(t, d, `DELETE FROM gmail_messages WHERE account_id = 1`)
		saveRulesKeeping(t, d, foldRule("saved-between", bySenders("only1@example.com", "both@example.com")),
			foldRule("saved-between-thread", byChannels("gmail:1:other")))
		assert.Equal(t, 2, purgeRules(t, d, "google", 1), "the second pass, with the messages already deleted")
		got := storedRules(t, d)
		assert.Equal(t, `["both@example.com"] | [] | [] | [] | Messages from both@example.com`, got["saved-between"])
		assert.NotContains(t, got, "saved-between-thread")
		delete(got, "saved-between")
		delete(after, "broken") // a screen cannot save a rule it cannot read, so its save dropped that one
		assert.Equal(t, after, got, "the rules of the first pass are as it left them")
		assert.Zero(t, purgeRules(t, d, "google", 1), "a third run changes no rule")
	})

	t.Run("the same answer before and after the messages are deleted", func(t *testing.T) {
		d := mailboxes(t)
		execEach(t, d, `DELETE FROM gmail_messages WHERE account_id = 1`) // an interrupted wipe goes on later
		assert.Equal(t, 5, purgeRules(t, d, "google", 1))
		after := storedRules(t, d)
		assert.Equal(t, `["BOTH@example.com"] | [] | [] | ["email"] | Mail from BOTH@example.com`, after["two-boxes"])
		assert.Equal(t, `["imap-too@example.com","only3@example.com","1:UA"] | [] | [] | [] | Messages from imap-too@example.com, only3@example.com and 1 other person`, after["mixed"])
	})

	t.Run("a mail account", func(t *testing.T) {
		d := mailboxes(t)
		assert.Equal(t, 2, purgeRules(t, d, "imap", 3))
		after := storedRules(t, d)
		assert.Equal(t, `["imap-too@example.com","1:UA"] | [] | [] | [] | Messages from imap-too@example.com and 1 other person`, after["mixed"],
			"Google account 1 holds a message from imap-too; nobody else holds one from only3 or nobody")
		assert.Equal(t, `[] | ["gmail:1:thr","gmail:2:thr","imap:1:7:INBOX","1:C1"] | [] | ["email"] | Mail in 4 channels`, after["threads"])
		assert.Contains(t, after, "only-1", "Google account 1 still holds its messages")
		assert.Contains(t, after, "two-boxes")
	})

	t.Run("removing the account does the same in its own transaction", func(t *testing.T) {
		d := mailboxes(t)
		shown := setupRevision(t, d)
		require.NoError(t, d.DeleteGoogleAccount(1))
		after := storedRules(t, d)
		assert.NotContains(t, after, "only-1")
		assert.NotContains(t, after, "thread-of-1")
		assert.Equal(t, `["BOTH@example.com"] | [] | [] | ["email"] | Mail from BOTH@example.com`, after["two-boxes"])
		assert.Equal(t, shown+1, setupRevision(t, d))

		require.NoError(t, d.DeleteEmailAccount(3))
		after = storedRules(t, d)
		assert.Equal(t, `["1:UA"] | [] | [] | [] | Messages from 1 person`, after["mixed"], "with both mailboxes gone nobody holds imap-too")
		assert.Equal(t, `[] | ["gmail:2:thr","imap:1:7:INBOX","1:C1"] | [] | ["email"] | Mail in 3 channels`, after["threads"])
		assert.Equal(t, shown+2, setupRevision(t, d))
	})

	t.Run("undoing a failed sign-in leaves the rules alone", func(t *testing.T) {
		d := mailboxes(t)
		shown, before := setupRevision(t, d), storedRules(t, d)
		google, err := d.CreateGoogleAccount(GoogleAccount{})
		require.NoError(t, err)
		mail, err := d.CreateEmailAccount(EmailAccount{Provider: "imap", EmailAddress: "new@example.com", Host: "h", Port: 1, Security: "none", Folder: "INBOX"})
		require.NoError(t, err)
		require.NoError(t, d.UndoNewGoogleAccount(google))
		require.NoError(t, d.UndoNewEmailAccount(mail))
		assert.Equal(t, before, storedRules(t, d))
		assert.Equal(t, shown, setupRevision(t, d), "an open setup screen can still save")
		_, err = d.GetEmailAccount(mail)
		assert.Error(t, err, "the account itself is gone")
	})

	t.Run("a failure rolls the step back", func(t *testing.T) {
		d := mailboxes(t)
		id := mustCreateInboxItem(t, d, InboxItem{ChannelID: "gmail:1:thr", MessageTS: "m1", SenderUserID: "x@example.com", TriggerType: "email_received"})
		rematch(t, d)
		require.Equal(t, "fold:threads", ruleResult(t, d, id))
		before, shown := storedRules(t, d), setupRevision(t, d)
		t.Cleanup(func() { faultAfter = nil })

		// A seam after each of the five rules, after the revision and after
		// the re-match.
		const seams = 5 + 1 + 1
		for failAt := 1; failAt <= seams; failAt++ {
			calls := 0
			faultAfter = func(step string) error {
				if step != "inbox_rules.purge" {
					return nil
				}
				if calls++; calls == failAt {
					return errInjected
				}
				return nil
			}
			_, err := d.PurgeInboxRules(ctx, "google", 1)
			require.ErrorIs(t, err, errInjected, "seam %d", failAt)
			assert.Equal(t, before, storedRules(t, d), "seam %d left a partial write", failAt)
			assert.Equal(t, shown, setupRevision(t, d), "seam %d", failAt)
			assert.Equal(t, "fold:threads", ruleResult(t, d, id))
		}
		calls := 0
		faultAfter = func(step string) error {
			if step == "inbox_rules.purge" {
				calls++
			}
			return nil
		}
		assert.Equal(t, 5, purgeRules(t, d, "google", 1))
		assert.Equal(t, seams, calls, "every statement of the step has its seam")
		assert.Equal(t, "", ruleResult(t, d, id), "the thread of account 1 left the rule")

		// A failed removal of the account leaves the rules too.
		before = storedRules(t, d)
		faultAfter = func(step string) error {
			if step == "inbox_rules.purge" {
				return errInjected
			}
			return nil
		}
		require.ErrorIs(t, d.DeleteEmailAccount(3), errInjected)
		assert.Equal(t, before, storedRules(t, d))
		var accounts int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM email_accounts WHERE id = 3`).Scan(&accounts))
		assert.Equal(t, 1, accounts)
	})
}

// saveRulesKeeping saves rules beside the ones stored, as a setup screen
// opened now would.
func saveRulesKeeping(t *testing.T, d *DB, add ...inboxrules.Rule) {
	t.Helper()
	ctx := context.Background()
	setup, rules, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	var keep []inboxrules.Rule
	for _, r := range rules {
		if inboxrules.Validate([]inboxrules.Rule{r}) == nil { // a rule that cannot be read cannot be saved again
			keep = append(keep, r)
		}
	}
	_, err = d.SaveInboxSetup(ctx, setup.State, setup.Words, setup.Revision, append(keep, add...))
	require.NoError(t, err)
}

// TestInboxRuleLabel: the line Go writes for a rule that lost something.
func TestInboxRuleLabel(t *testing.T) {
	d := openTestDB(t)
	execEach(t, d,
		`INSERT INTO users (id, name, real_name, display_name) VALUES ('1:UA', 'a', '', 'Colleague A'), ('1:UB', 'b', 'Colleague B', ''), ('1:UC', 'colleague-c', '', '')`,
		`INSERT INTO channels (id, name, type) VALUES ('1:C1', 'release', 'public'), ('1:C2', 'ops', 'private'), ('1:D1', '1:UA', 'dm')`)
	for _, c := range []struct {
		rule inboxrules.Rule
		want string
	}{
		{inboxrules.Rule{Senders: []string{"1:UA", "1:UB"}}, "Messages from Colleague A and Colleague B"},
		{inboxrules.Rule{Kinds: []string{"thread_reply", "reaction"}, Channels: []string{"1:C1"}}, "Thread replies and reactions in #release"},
		{inboxrules.Rule{Kinds: []string{"mention"}, Senders: []string{"1:UB"}, Channels: []string{"1:C1"}}, "Mentions from Colleague B in #release"},
		{inboxrules.Rule{Kinds: []string{"assigned"}}, "Assigned tickets"},
		{inboxrules.Rule{Kinds: []string{"assigned", "comment"}, Projects: []string{"jira:DEMO", "linear:ENG"}}, "Assigned tickets and ticket comments in DEMO and ENG"},
		{inboxrules.Rule{Kinds: []string{"dm", "mention", "email"}, Senders: []string{"1:UA", "1:UB", "1:UC"}}, "Direct messages, mentions and mail from Colleague A, Colleague B and colleague-c"},
		{inboxrules.Rule{Senders: []string{"1:UX"}}, "Messages from 1 person"},
		{inboxrules.Rule{Senders: []string{"1:UX", "2:UY"}, Channels: []string{"9:C9", "1:D1"}}, "Messages from 2 people in 2 channels"},
		{inboxrules.Rule{Senders: []string{"Lead@Example.com", "1:UX"}, Channels: []string{"1:C2", "gmail:5:thr"}}, "Messages from Lead@Example.com and 1 other person in #ops and 1 other channel"},
		{inboxrules.Rule{Kinds: []string{"unknown-kind"}, Channels: []string{"1:C1", "1:C2"}}, "Messages in #release and #ops"},
	} {
		got, err := inboxRuleLabel(context.Background(), d, c.rule)
		require.NoError(t, err)
		assert.Equal(t, c.want, got)
		for _, raw := range append(append([]string{}, c.rule.Senders...), c.rule.Channels...) {
			if !isMailAddress(raw) {
				assert.NotContains(t, got, raw, "a raw id is never shown")
			}
		}
	}
}

// The fingerprint changes with the rules and with nothing else, and a
// re-match returns the one of the rules it used.
func TestInboxRulesFingerprint(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	empty, err := d.InboxRulesFingerprint(ctx)
	require.NoError(t, err)
	saveRules(t, d, foldRule("a", bySenders(ruleA)), topRule("b", bySenders(ruleB)))
	two, err := d.InboxRulesFingerprint(ctx)
	require.NoError(t, err)
	assert.NotEqual(t, empty, two)

	changed, used, err := d.RematchOpenInboxItemsFor(ctx)
	require.NoError(t, err)
	assert.Zero(t, changed)
	assert.Equal(t, two, used)

	// The same rules saved again, a new label, other words: the same.
	_, rules, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	rules[0].Label = "another line"
	_, err = d.SaveInboxSetup(ctx, "rules", "other words", setupRevision(t, d), rules)
	require.NoError(t, err)
	same, err := d.InboxRulesFingerprint(ctx)
	require.NoError(t, err)
	assert.Equal(t, two, same)

	for name, change := range map[string]string{
		"a list":     `UPDATE inbox_rules SET senders = '["1:UX"]' WHERE rule_key = 'a'`,
		"the action": `UPDATE inbox_rules SET action = 'top' WHERE rule_key = 'a'`,
		"the order":  `UPDATE inbox_rules SET position = 1 - position`,
		"a rule":     `DELETE FROM inbox_rules WHERE rule_key = 'b'`,
	} {
		before, err := d.InboxRulesFingerprint(ctx)
		require.NoError(t, err)
		execEach(t, d, change)
		after, err := d.InboxRulesFingerprint(ctx)
		require.NoError(t, err)
		assert.NotEqual(t, before, after, fmt.Sprintf("%s changed", name))
	}
}
