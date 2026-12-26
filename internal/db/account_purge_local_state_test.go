package db

import "testing"

// The local model's counts name a channel or a reaction by its namespaced id:
// they go with their account, whatever their kind, and nothing else does.
func TestPurge02_LocalModelStateGoesWithItsAccount(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES
		('failing', 'digest.channel', '1:C1@0', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '1:C2@1700000000', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '1:C2@backfill:1700000000', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '10:C1@backfill:1700000000', 3, '2026-01-01T00:00:00Z'),
		('failing', 'reactioncmd.command', '1:C1@1700000000.000100:ticket', 2, '2026-01-01T00:00:00Z'),
		('skipped', 'reactioncmd.command', '1:C1@1700000001.000100:ticket', 3, '2026-01-01T00:00:00Z'),
		('failing', 'digest.channel', '2:C1@0', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '10:C1@0', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'reactioncmd.command', '10:C1@1700000000.000100:ticket', 3, '2026-01-01T00:00:00Z'),
		('waiting', 'digest.channel', '', 0, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.digest_email', '1:thread', 3, '2026-01-01T00:00:00Z')`)
	drainPurge(t, d, "google", 1, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 11 {
		t.Errorf("a Google purge left %d rows, want 11", got)
	}
	drainPurge(t, d, "slack", 1, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state WHERE item LIKE '1:C%'`); got != 0 {
		t.Errorf("%d rows outlive account 1", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 6 {
		t.Errorf("%d rows left, want the 6 that are not account 1's", got)
	}
}

// Mail threads are counted under "<google account id>:<thread>@<message>". A
// Slack account with the same id, and account 10, keep theirs.
func TestPurge02_LocalMailStateGoesWithItsAccount(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES
		('failing', 'memory.extract_email_episodes', '1:18c0a@18c0b', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'memory.extract_email_episodes', '1:18c1a@18c1b', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'memory.extract_email_episodes', '10:18c0a@18c0b', 3, '2026-01-01T00:00:00Z'),
		('failing', 'memory.extract_email_episodes', '2:18c0a@18c0b', 1, '2026-01-01T00:00:00Z'),
		('waiting', 'memory.extract_email_episodes', '', 0, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '1:C1@0', 3, '2026-01-01T00:00:00Z')`)
	drainPurge(t, d, "google", 1, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state WHERE tag LIKE 'memory%' AND item LIKE '1:%'`); got != 0 {
		t.Errorf("%d rows outlive account 1", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 4 {
		t.Errorf("%d rows left, want the 4 that are not account 1's mail", got)
	}
	drainPurge(t, d, "slack", 2, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 4 {
		t.Errorf("a Slack purge left %d rows, want 4", got)
	}
}

// Ideas count a mail thread under its ref tag and a consolidation unit under its
// row id. Both go with their account; an IMAP mailbox with the same id, account
// 10 and the units of no account stay.
func TestPurge02_LocalIdeasStateGoesWithItsAccount(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO stream_digests (id, source, account_id, period_from, period_to) VALUES
		(1, 'gmail', 1, 'a', 'b'), (2, 'imap', 1, 'a', 'b'), (10, 'gmail', 10, 'a', 'b'), (11, 'jira', 1, 'a', 'b'),
		(12, 'linear', 1, 'a', 'b')`,
		`INSERT INTO digests (id, channel_id, type, period_from, period_to, summary) VALUES
		(1, '1:C1', 'channel', 1, 2, 's'), (2, '10:C1', 'channel', 1, 2, 's')`,
		`INSERT INTO digest_topics (id, digest_id, title) VALUES (1, 1, 't'), (2, 2, 't')`,
		`INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES
		('failing', 'ideas.digest_email', 'gmail:1:18c0a@18c0b', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.digest_email', 'gmail:1:18c1a@18c1b', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.digest_email', 'gmail:10:18c0a@18c0b', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.digest_email', 'imap:1:1-7@1-7', 3, '2026-01-01T00:00:00Z'),
		('waiting', 'ideas.digest_email', '', 0, '2026-01-01T00:00:00Z'),
		('failing', 'ideas.consolidate', 'stream digest 1', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'stream digest 2', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'stream digest 10', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'stream digest 11', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'stream digest 12', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'digest topic 1', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'digest topic 2', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.consolidate', 'transcript 1', 3, '2026-01-01T00:00:00Z')`)
	for _, purge := range []struct {
		source, gone string
		left         int
	}{
		{"google", `item LIKE 'gmail:1:%' OR item = 'stream digest 1'`, 10},
		{"jira", `item = 'stream digest 11'`, 9},
		{"linear", `item = 'stream digest 12'`, 8},
		{"slack", `item = 'digest topic 1'`, 7},
	} {
		drainPurge(t, d, purge.source, 1, 1)
		if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state WHERE `+purge.gone); got != 0 {
			t.Errorf("%s: %d rows outlive the account", purge.source, got)
		}
		if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != purge.left {
			t.Errorf("%s: %d rows left, want %d", purge.source, got, purge.left)
		}
	}
}

// An IMAP or Outlook mailbox has no purge: its removal deletes its mail, and
// these rows with it.
func TestPurge02_LocalIdeasStateGoesWithARemovedMailbox(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO email_accounts (id, provider) VALUES (1, 'outlook'), (10, 'imap')`,
		`INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES
		('skipped', 'ideas.digest_email', 'imap:1:1-7@1-7', 3, '2026-01-01T00:00:00Z'),
		('failing', 'ideas.digest_email', 'imap:10:1-7@1-7', 1, '2026-01-01T00:00:00Z'),
		('failing', 'ideas.digest_email', 'gmail:1:18c0a@18c0b', 1, '2026-01-01T00:00:00Z')`)
	if err := d.DeleteEmailAccount(1); err != nil {
		t.Fatal(err)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state WHERE item LIKE 'imap:1:%'`); got != 0 {
		t.Errorf("%d rows outlive the mailbox", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 2 {
		t.Errorf("%d rows left, want 2", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM email_accounts`); got != 1 {
		t.Errorf("%d mailboxes left, want 1", got)
	}
}
