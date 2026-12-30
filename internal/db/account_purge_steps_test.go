package db

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var purgeSources = []string{"slack", "google", "jira", "linear"}

// purgeKeptTables are account-scoped tables a purge deliberately leaves, with
// the reason. A table named here and in a step list fails the test too.
var purgeKeptTables = map[string]string{
	"imap_messages":   "IMAP is not a purge source (no revocation signal; spec, Sources)",
	"account_purges":  "the purge ledger itself",
	"account_secrets": "the runner deletes sign-ins through their stores, under the account lock, not in the chunked steps",
	"jira_user_map":   "an identity map keyed by the Atlassian user id, not by a Jira account row",
	"linear_user_map": "an identity map keyed by the Linear user id, not by a Linear account row",
}

// drainPurge runs every step of one account purge to completion.
func drainPurge(t *testing.T, d *DB, source string, id int64, limit int) int64 {
	t.Helper()
	steps, err := d.PurgeSteps(source, id)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, st := range steps {
		for {
			n, err := d.RunPurgeStep(context.Background(), st, limit)
			if err != nil {
				t.Fatalf("%s: %v", st.Name, err)
			}
			if n > int64(limit) {
				t.Fatalf("%s: one chunk affected %d rows, limit %d", st.Name, n, limit)
			}
			total += n
			if n == 0 {
				break
			}
		}
	}
	return total
}

func count(t *testing.T, d *DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func mustExecAll(t *testing.T, d *DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
}

// accountTableSources names the purge sources whose accounts own rows of an
// account-scoped table that has no foreign key to tell (an account_id
// column read together with a source/kind column). A new such table must be
// added here, or the guard fails.
var accountTableSources = map[string][]string{
	"history_backfill":            {"slack", "google", "jira"}, // source_kind slack | gmail | jira (imap is no purge source)
	"stream_digests":              {"google", "jira", "linear"},
	"ideas_extraction_windows":    {"google", "jira"},
	"inbox_fresh_seen":            {"google", "jira", "linear"}, // source google | imap | calendar | jira | linear (mail and calendar accounts are deleted, not purged)
	"history_backfill_considered": {"slack"},
	"history_backfill_daily":      {"slack"},
	"reaction_commands":           {"slack"},
	"reaction_events":             {"slack"},
	"reminders":                   {"slack"},
	"handback_log":                {"slack", "google", "jira", "linear"}, // AOH journal: account_source names the source
	"handback_account_map":        {"slack", "google", "jira", "linear"},
	"handback_batch_rows":         {"slack", "google", "jira", "linear"},
	"handback_skipped":            {"slack", "google", "jira", "linear"},
	"handback_apply_skipped":      {"slack", "google", "jira", "linear"},
	"handback_watermarks":         {"slack", "google", "jira", "linear"},
}

// slackNamespacedTables hold Slack rows keyed by "<account>:<raw id>"
// strings, not by an account column the schema scan can see; the Slack
// steps must cover each.
var slackNamespacedTables = []string{
	"messages", "reactions", "files", "inbox_items", "inbox_learned_rules", "digests", "tracks",
	"user_analyses", "people_cards", "user_interactions", "issue_slack_links", "sync_state",
	"watch_list", "channel_settings", "users", "channels", "kb_documents", "kb_dirty", "doc_links",
	"people_card_exclusions", "ai_local_state",
}

// purgeSourceOf maps an account table to its purge source.
var purgeSourceOf = map[string]string{
	"slack_accounts": "slack", "google_accounts": "google", "jira_accounts": "jira", "linear_accounts": "linear",
}

// TestPurge02_EveryAccountTableCovered is schema-driven: every table with a
// foreign key to an account table, or with an account_id column, is purged
// by a step of the source(s) that own it — the foreign key's account table,
// else accountTableSources — or named in purgeKeptTables. Slack's
// namespace-keyed tables are checked against the Slack steps. It fails when
// a later migration adds an account-scoped table and forgets the purge, or
// covers it only in another source's steps.
func TestPurge02_EveryAccountTableCovered(t *testing.T) {
	d := OpenTestDB(t)
	covered := map[string]map[string]bool{} // source -> table
	for _, src := range purgeSources {
		steps, err := d.PurgeSteps(src, 1)
		if err != nil {
			t.Fatal(err)
		}
		covered[src] = map[string]bool{}
		for _, st := range steps {
			covered[src][st.Table] = true
		}
	}
	coveredAny := func(table string) bool {
		for _, src := range purgeSources {
			if covered[src][table] {
				return true
			}
		}
		return false
	}
	rows, err := d.Query(`SELECT m.name, COALESCE((SELECT group_concat(p."table") FROM pragma_foreign_key_list(m.name) p
			WHERE p."table" LIKE '%\_accounts' ESCAPE '\'), '')
		FROM sqlite_master m
		WHERE m.type = 'table' AND m.name NOT IN ('slack_accounts','google_accounts','jira_accounts','linear_accounts','email_accounts')
		  AND (EXISTS (SELECT 1 FROM pragma_foreign_key_list(m.name) p WHERE p."table" LIKE '%\_accounts' ESCAPE '\')
		    OR EXISTS (SELECT 1 FROM pragma_table_info(m.name) c WHERE c.name IN ('account_id', 'jira_account_id')))
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type scoped struct{ name, fks string }
	var tables []scoped
	for rows.Next() {
		var s scoped
		if err := rows.Scan(&s.name, &s.fks); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) < 20 {
		t.Fatalf("schema scan found only %d account-scoped tables; the query is broken", len(tables))
	}
	for _, tb := range tables {
		if _, kept := purgeKeptTables[tb.name]; kept {
			if coveredAny(tb.name) {
				t.Errorf("%s is both purged and listed as kept", tb.name)
			}
			continue
		}
		var owners []string
		for _, fk := range strings.Split(tb.fks, ",") {
			if src, ok := purgeSourceOf[fk]; ok {
				owners = append(owners, src)
			}
		}
		if len(owners) == 0 {
			owners = accountTableSources[tb.name]
		}
		if len(owners) == 0 {
			t.Errorf("%s is account-scoped but its source is unknown; add it to accountTableSources or purgeKeptTables", tb.name)
			continue
		}
		for _, src := range owners {
			if !covered[src][tb.name] {
				t.Errorf("%s belongs to %s accounts but no %s purge step deletes it; add a step or a purgeKeptTables reason", tb.name, src, src)
			}
		}
	}
	for _, name := range slackNamespacedTables {
		if !covered["slack"][name] {
			t.Errorf("%s holds Slack namespaced rows but no Slack purge step deletes it", name)
		}
	}
	// The helpers of a chat answer name no account: a purge keeps them with
	// their chat, and they go with it through the cascade.
	helperTables := []string{"chat_turn_helpers", "chat_turn_helper_events"}
	mustExecAll(t, d,
		`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, '', 1, 1)`,
		`INSERT INTO chat_messages (id, conversation_id, role, text, created_at) VALUES (1, 1, 'assistant', 'x', 1)`,
		`INSERT INTO chat_turn_helpers (id, message_id, seq, tool_id, used_live_slack, started_at) VALUES (1, 1, 0, 'h1', 1, 1)`,
		`INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, text, started_at) VALUES (1, 0, 'k', 'text', 'x', 1)`)
	for _, src := range purgeSources {
		drainPurge(t, d, src, 1, 500)
	}
	for _, name := range append([]string{"chat_conversations", "chat_messages"}, helperTables...) {
		if coveredAny(name) || count(t, d, `SELECT COUNT(*) FROM `+name) != 1 {
			t.Errorf("%s must be kept by an account purge", name)
		}
	}
	mustExecAll(t, d, `DELETE FROM chat_conversations WHERE id = 1`)
	for _, name := range helperTables {
		if n := count(t, d, `SELECT COUNT(*) FROM `+name); n != 0 {
			t.Errorf("%s: %d rows outlive their chat", name, n)
		}
	}
}

// Every step of every source is valid SQL against the real schema.
func TestPurgeSteps_RunOnEmptyDB(t *testing.T) {
	d := OpenTestDB(t)
	for _, src := range purgeSources {
		if n := drainPurge(t, d, src, 1, 500); n != 0 {
			t.Errorf("%s: an empty database purged %d rows", src, n)
		}
	}
	if _, err := d.PurgeSteps("imap", 1); err == nil {
		t.Fatal("unknown source must error")
	}
}

// TestPurge02_ChunkedResumable: 1 200 messages of account 1 and 10 of
// account 2. Each chunk deletes at most 500, a purge stopped half-way
// completes on a restart, and account 2 is untouched (messages, FTS hits,
// knowledge documents).
func TestPurge02_ChunkedResumable(t *testing.T) {
	d := OpenTestDB(t)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1200; i++ {
		if _, err := tx.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', ?, '1:U1', 'purgeword one')`,
			fmt.Sprintf("%d.000100", 1700000000+i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		if _, err := tx.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('2:C1', ?, '2:U1', 'purgeword two')`,
			fmt.Sprintf("%d.000100", 1700000000+i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	mustExecAll(t, d,
		`INSERT INTO kb_documents (id, source) VALUES ('slack:thread:1:C1:1700000000.000100', 'slack'), ('slack:day:1:C1:2026-01-01', 'slack'),
			('slack:thread:2:C1:1700000000.000100', 'slack'), ('slack:thread:10:C1:1700000000.000100', 'slack')`,
		`INSERT INTO kb_chunks (doc_id, idx, body) VALUES ('slack:thread:1:C1:1700000000.000100', 0, 'kbword'), ('slack:thread:2:C1:1700000000.000100', 0, 'kbword')`,
	)

	steps, err := d.PurgeSteps("slack", 1)
	if err != nil {
		t.Fatal(err)
	}
	// A first run stops after one chunk of the messages step, the heaviest
	// raw step. Only the media items step runs before it (descriptions go
	// before their messages; there are none here).
	if steps[0].Table != "media_items" || steps[1].Table != "messages" {
		t.Fatalf("first steps = %s, %s; want media_items, messages", steps[0].Table, steps[1].Table)
	}
	if n, err := d.RunPurgeStep(context.Background(), steps[0], 500); err != nil || n != 0 {
		t.Fatalf("media items chunk = %d, %v", n, err)
	}
	n, err := d.RunPurgeStep(context.Background(), steps[1], 500)
	if err != nil || n != 500 {
		t.Fatalf("first messages chunk = %d, %v", n, err)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM messages WHERE channel_id = '1:C1'`); got != 700 {
		t.Fatalf("after one chunk %d messages left, want 700", got)
	}
	// The restart runs the whole list.
	drainPurge(t, d, "slack", 1, 500)

	if got := count(t, d, `SELECT COUNT(*) FROM messages WHERE channel_id = '1:C1'`); got != 0 {
		t.Errorf("account 1 messages left: %d", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM messages WHERE channel_id = '2:C1'`); got != 10 {
		t.Errorf("account 2 messages = %d, want 10", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'purgeword'`); got != 10 {
		t.Errorf("FTS hits = %d, want account 2's 10", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM kb_documents`); got != 2 {
		t.Errorf("kb documents = %d, want account 2's and account 10's", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM kb_chunks`); got != 1 {
		t.Errorf("kb chunks = %d, want 1", got)
	}
}

// TestPurge02_ScopeKeepsCrossAccount: a cross-channel digest, a track that
// spans two accounts and a transcript-linked calendar event survive; the
// account-only digest, track, people card, inbox item with its situation,
// and the other Google event are gone.
func TestPurge02_ScopeKeepsCrossAccount(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES
			(1, '1:C1', 0, 1, 'channel', 'only account 1'),
			(2, '', 0, 1, 'daily', 'cross-channel'),
			(3, '2:C1', 0, 1, 'channel', 'account 2')`,
		`INSERT INTO digest_topics (digest_id, idx, title, summary) VALUES (1, 0, 't', 's'), (2, 0, 't', 's')`,
		`INSERT INTO kb_documents (id, source) VALUES ('digest:1:0', 'digest'), ('digest:2:0', 'digest')`,
		`INSERT INTO feedback (entity_type, entity_id, rating) VALUES ('digest', '1', 1), ('decision', '1:0', 1), ('digest', '2', 1)`,
		`INSERT INTO tracks (id, text, channel_ids) VALUES (1, 'mine', '["1:C1","1:C2"]'), (2, 'both', '["1:C1","2:C1"]'), (3, 'none', '[]')`,
		`INSERT INTO people_cards (user_id, period_from, period_to) VALUES ('1:U1', 0, 1), ('2:U1', 0, 1)`,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type) VALUES
			(1, '1:C1', '1.0', '1:U1', 'mention'), (2, '2:C1', '1.0', '2:U1', 'mention'),
			(3, 'memory', '1.0', '', 'decision_made'), (4, '1:C1', '2.0', '1:U1', 'dm')`,
		`INSERT INTO situations (id, title) VALUES (1, 'only account 1'), (2, 'mixed')`,
		`INSERT INTO situation_signals (situation_id, inbox_item_id) VALUES (1, 1), (2, 4), (2, 2)`,
		`INSERT INTO feedback (entity_type, entity_id, rating) VALUES ('inbox', '1', 1), ('situation', '1', 1)`,
		`INSERT INTO google_accounts (id, email) VALUES (1, 'a@example.com'), (2, 'b@example.com')`,
		`INSERT INTO calendar_calendars (id, name, account_id) VALUES ('cal1', 'Work', 1), ('cal2', 'Other', 2)`,
		`INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES
			('ev-kept', 'cal1', '2026-01-01T10:00:00Z', '2026-01-01T11:00:00Z'),
			('ev-gone', 'cal1', '2026-01-02T10:00:00Z', '2026-01-02T11:00:00Z'),
			('ev-other', 'cal2', '2026-01-02T10:00:00Z', '2026-01-02T11:00:00Z')`,
		`INSERT INTO meeting_transcripts (title, transcript_text, event_id) VALUES ('standup', 'text', 'ev-kept')`,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type) VALUES
			(10, 'ev-gone', '1.0', '', 'calendar_invite'), (11, 'ev-other', '1.0', '', 'calendar_invite'),
			(12, 'gmail:1:t1', '1.0', '', 'email_received'), (13, 'gmail:10:t1', '1.0', '', 'email_received')`,
		`INSERT INTO kb_documents (id, source) VALUES ('calendar:ev-gone', 'calendar'), ('calendar:ev-kept', 'calendar'), ('gmail:1:t1', 'gmail'), ('gmail:10:t1', 'gmail')`,
	)
	drainPurge(t, d, "slack", 1, 2)
	drainPurge(t, d, "google", 1, 2)

	checks := []struct {
		q    string
		want int
	}{
		{`SELECT COUNT(*) FROM digests WHERE id = 1`, 0},
		{`SELECT COUNT(*) FROM digests WHERE id IN (2, 3)`, 2},
		{`SELECT COUNT(*) FROM kb_documents WHERE id = 'digest:1:0'`, 0},
		{`SELECT COUNT(*) FROM kb_documents WHERE id = 'digest:2:0'`, 1},
		{`SELECT COUNT(*) FROM feedback WHERE entity_type IN ('digest','decision') AND entity_id LIKE '1%'`, 0},
		{`SELECT COUNT(*) FROM feedback WHERE entity_type = 'digest' AND entity_id = '2'`, 1},
		{`SELECT COUNT(*) FROM tracks WHERE id = 1`, 0},
		{`SELECT COUNT(*) FROM tracks WHERE id IN (2, 3)`, 2},
		{`SELECT COUNT(*) FROM people_cards WHERE user_id = '1:U1'`, 0},
		{`SELECT COUNT(*) FROM people_cards WHERE user_id = '2:U1'`, 1},
		{`SELECT COUNT(*) FROM inbox_items WHERE id IN (1, 4, 10, 12)`, 0},
		{`SELECT COUNT(*) FROM inbox_items WHERE id IN (2, 3, 11, 13)`, 4},
		{`SELECT COUNT(*) FROM situations WHERE id = 1`, 0},
		{`SELECT COUNT(*) FROM situations WHERE id = 2`, 1},
		{`SELECT COUNT(*) FROM feedback WHERE entity_type IN ('inbox','situation')`, 0},
		{`SELECT COUNT(*) FROM calendar_events WHERE id = 'ev-kept'`, 1},
		{`SELECT COUNT(*) FROM calendar_events WHERE id IN ('ev-gone')`, 0},
		{`SELECT COUNT(*) FROM calendar_events WHERE id = 'ev-other'`, 1},
		{`SELECT COUNT(*) FROM calendar_calendars WHERE id = 'cal1' AND account_id IS NULL AND is_selected = 0`, 1},
		{`SELECT COUNT(*) FROM calendar_calendars WHERE id = 'cal2' AND account_id = 2`, 1},
		{`SELECT COUNT(*) FROM kb_documents WHERE id IN ('calendar:ev-gone', 'gmail:1:t1')`, 0},
		{`SELECT COUNT(*) FROM kb_documents WHERE id IN ('calendar:ev-kept', 'gmail:10:t1')`, 2},
		{`SELECT COUNT(*) FROM meeting_transcripts WHERE event_id = 'ev-kept'`, 1},
	}
	for _, c := range checks {
		if got := count(t, d, c.q); got != c.want {
			t.Errorf("%s = %d, want %d", c.q, got, c.want)
		}
	}
}

func TestPurge02_JiraAndLinearScope(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1'), (2, 'c2')`,
		`INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, created_at, updated_at, synced_at) VALUES
			(1, 'OPS-1', 'OPS', 's', 'Open', 'To Do', '2026-01-01', '2026-01-01', '2026-01-01'),
			(1, 'OPS-2', 'OPS', 's', 'Open', 'To Do', '2026-01-01', '2026-01-01', '2026-01-01'),
			(2, 'OPS-2', 'OPS', 's', 'Open', 'To Do', '2026-01-01', '2026-01-01', '2026-01-01')`,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type) VALUES
			(1, 'OPS-1', '1', '', 'jira_assigned'), (2, 'OPS-2', '1', '', 'jira_assigned')`,
		`INSERT INTO ext_sources (id, provider, jira_account_id, container_key) VALUES (5, 'confluence', 1, 'ENG'), (6, 'confluence', 2, 'ENG')`,
		`INSERT INTO ext_documents (source_id, ext_id, kind) VALUES (5, 'p1', 'page'), (6, 'p1', 'page')`,
		`INSERT INTO kb_documents (id, source) VALUES ('confluence:5:p1', 'confluence'), ('confluence:6:p1', 'confluence'),
			('jira:1:OPS-1', 'jira'), ('jira:2:OPS-2', 'jira')`,
		`INSERT INTO stream_digests (source, account_id, period_from, period_to) VALUES ('jira', 1, 'a', 'b'), ('jira', 2, 'a', 'b')`,
	)
	drainPurge(t, d, "jira", 1, 500)
	checks := []struct {
		q    string
		want int
	}{
		{`SELECT COUNT(*) FROM jira_issues WHERE account_id = 1`, 0},
		{`SELECT COUNT(*) FROM jira_issues WHERE account_id = 2`, 1},
		{`SELECT COUNT(*) FROM inbox_items WHERE id = 1`, 0},
		{`SELECT COUNT(*) FROM inbox_items WHERE id = 2`, 1}, // OPS-2 is also account 2's: not attributable
		{`SELECT COUNT(*) FROM ext_sources`, 1},
		{`SELECT COUNT(*) FROM ext_documents`, 1},
		{`SELECT COUNT(*) FROM kb_documents WHERE id IN ('confluence:6:p1', 'jira:2:OPS-2')`, 2},
		{`SELECT COUNT(*) FROM kb_documents`, 2},
		{`SELECT COUNT(*) FROM stream_digests`, 1},
		{`SELECT COUNT(*) FROM jira_accounts`, 2},
	}
	for _, c := range checks {
		if got := count(t, d, c.q); got != c.want {
			t.Errorf("%s = %d, want %d", c.q, got, c.want)
		}
	}
}

func TestFinishAccountPurge_MarksPurged(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO linear_accounts (id, org_id, status, error, moved_watermark) VALUES (1, 'o1', 'revoked', 'gone', 'w')`,
		`INSERT INTO account_purges (id, source, account_id, reason, due_at) VALUES (1, 'linear', 1, 'revoked', '2026-01-01T00:00:00Z')`,
	)
	if started, err := d.StartAccountPurge(1, time.Now(), false); err != nil || !started {
		t.Fatal(started, err)
	}
	if err := d.AddPurgeRows(1, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FailAccountPurge(1, "boom", 3); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListAccountPurges(true)
	if err != nil || len(rows) != 1 || rows[0].State != "running" || rows[0].Error != "boom" || rows[0].StartedAt == "" {
		t.Fatalf("after a failed chunk: %+v %v", rows, err)
	}
	if kept, err := d.FinishAccountPurge(1, "linear", 1); err != nil || kept {
		t.Fatal(kept, err)
	}
	all, err := d.ListAccountPurges(false)
	if err != nil || all[0].State != "done" || all[0].RowsDeleted != 7 || all[0].Error != "" || all[0].FinishedAt == "" {
		t.Fatalf("ledger after finish: %+v %v", all, err)
	}
	var status, errText, watermark string
	var enabled int
	if err := d.QueryRow(`SELECT status, error, enabled, moved_watermark FROM linear_accounts WHERE id = 1`).
		Scan(&status, &errText, &enabled, &watermark); err != nil {
		t.Fatal(err)
	}
	if status != "purged" || errText != "" || enabled != 0 || watermark != "" {
		t.Fatalf("account after finish: %s %q %d %q", status, errText, enabled, watermark)
	}
	if _, err := d.FinishAccountPurge(1, "imap", 1); err == nil {
		t.Fatal("unknown source must error")
	}
}

// PURGE-02 (review #601): no step scans the knowledge tables inside its
// write transaction. Every kb_documents, kb_dirty and doc_links delete is a
// key range (the ids it needs — the account's stream digests and Confluence
// spaces — are read before, outside any transaction). Checked with EXPLAIN
// QUERY PLAN on a database that has rows for every source.
func TestPurge02_KnowledgeStepsUseKeyRanges(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1')`,
		`INSERT INTO ext_sources (id, provider, jira_account_id, container_key) VALUES (5, 'confluence', 1, 'ENG')`,
		`INSERT INTO stream_digests (source, account_id, period_from, period_to) VALUES ('jira', 1, 'a', 'b'), ('gmail', 1, 'a', 'b'), ('linear', 1, 'a', 'b')`,
	)
	knowledge := map[string]bool{"kb_documents": true, "kb_dirty": true, "doc_links": true}
	for _, src := range purgeSources {
		steps, err := d.PurgeSteps(src, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range steps {
			if !knowledge[st.Table] {
				continue
			}
			plan := explainDetails(t, d, st.SQL, append(append([]any{}, st.Args...), 500)...)
			for _, detail := range strings.Split(plan, "\n") {
				for table := range knowledge {
					if strings.HasPrefix(detail, "SCAN "+table) {
						t.Errorf("%s step %q scans %s: %s", src, st.Name, table, detail)
					}
				}
			}
		}
	}
}

// TestStartAccountPurge_ZeroLeaseNeedsRemovedStill (#1769, A2): a removed
// Slack account's zero-lease row starts (cutoff now, requireRemoved) only
// while the account is still removed — an "add again" after the re-plan wins
// and leaves the row scheduled, nothing deleted.
func TestStartAccountPurge_ZeroLeaseNeedsRemovedStill(t *testing.T) {
	d := OpenTestDB(t)
	okAt := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	mustExecAll(t, d,
		`INSERT INTO slack_accounts (id, team_id, status, access_ok_at) VALUES (1, 'T1', 'removed', '`+okAt+`')`,
		`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1.0', '1:U1', 'hi')`,
		`INSERT INTO account_purges (id, source, account_id, reason, due_at) VALUES (1, 'slack', 1, 'lease', '2026-01-01T00:00:00Z')`,
		`UPDATE slack_accounts SET status = 'ok' WHERE id = 1`, // added again
	)
	if got, err := d.StartAccountPurge(1, time.Now(), true); err != nil || got {
		t.Fatalf("start after add again = %v, %v; want false", got, err)
	}
	if state, _, _, _ := ledgerState(t, d, 1); state != "scheduled" {
		t.Fatalf("state = %s, want scheduled", state)
	}
	if n := count(t, d, `SELECT count(*) FROM messages`); n != 1 {
		t.Fatalf("messages = %d, want 1", n)
	}
	mustExecAll(t, d, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
	if got, err := d.StartAccountPurge(1, time.Now(), true); err != nil || !got {
		t.Fatalf("start while removed = %v, %v; want true", got, err)
	}
}

// TestPurgeLeft_CountsWhatTheStepsMatch (#1769, A4): before a purge the count
// form names the account's tables, after a complete drain it is empty for
// every source, and another account's rows never count.
func TestPurgeLeft_CountsWhatTheStepsMatch(t *testing.T) {
	ctx := context.Background()
	left := func(d *DB, source string, id int64) map[string]int64 {
		t.Helper()
		steps, err := d.PurgeSteps(source, id)
		if err != nil {
			t.Fatal(err)
		}
		out, err := d.PurgeLeft(ctx, steps)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	d := OpenTestDB(t)
	seedSlackIsolation(t, d)
	mustExecAll(t, d,
		`INSERT INTO calendar_calendars (id, name, account_id) VALUES ('cal1', 'Work', 1)`,
		`INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES
			('ev-kept', 'cal1', '2026-01-01T10:00:00Z', '2026-01-01T11:00:00Z'),
			('ev-gone', 'cal1', '2026-01-02T10:00:00Z', '2026-01-02T11:00:00Z')`,
		`INSERT INTO meeting_transcripts (title, transcript_text, event_id) VALUES ('standup', 'text', 'ev-kept')`,
	)
	if got := left(d, "slack", 1); got["messages"] != 2 || got["users"] != 1 {
		t.Fatalf("before: %v; want messages=2, users=1", got)
	}
	trackers := OpenTestDB(t)
	seedTrackerIsolation(t, trackers)
	for _, c := range []struct {
		d      *DB
		source string
	}{{d, "slack"}, {d, "google"}, {trackers, "jira"}, {trackers, "linear"}} {
		// The list the purge ran, read before its deletes (stream digest
		// and Confluence space ids included).
		steps, err := c.d.PurgeSteps(c.source, 1)
		if err != nil {
			t.Fatal(err)
		}
		drainPurge(t, c.d, c.source, 1, 500)
		got, err := c.d.PurgeLeft(ctx, steps)
		if err != nil || len(got) != 0 {
			t.Fatalf("%s after drain: %v %v; want nothing left", c.source, got, err)
		}
	}
	if got := left(d, "slack", 10); got["messages"] != 2 {
		t.Fatalf("slack account 10: %v; want its messages counted", got)
	}
	if got := left(trackers, "jira", 10); got["jira_issues"] != 2 {
		t.Fatalf("jira account 10: %v; want its issues counted", got)
	}
	// A cancelled context stops the count.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	steps, err := d.PurgeSteps("slack", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.PurgeLeft(cancelled, steps); err == nil {
		t.Fatal("a cancelled context must stop the count")
	}
}

// A zero-lease row scheduled before the account's latest confirmed access
// (added back and removed again) does not start (#1769 fix round 1, F1).
func TestStartAccountPurge_ZeroLeaseStaleAfterReadd(t *testing.T) {
	d := OpenTestDB(t)
	now := time.Now().UTC()
	mustExecAll(t, d,
		`INSERT INTO slack_accounts (id, team_id, status, access_ok_at) VALUES (1, 'T1', 'removed', '`+now.Add(-time.Hour).Format(time.RFC3339)+`')`,
		`INSERT INTO account_purges (id, source, account_id, reason, due_at, scheduled_at) VALUES (1, 'slack', 1, 'lease', '2026-01-01T00:00:00Z', '`+
			now.Add(-2*time.Hour).Format(time.RFC3339)+`')`,
	)
	if got, err := d.StartAccountPurge(1, now, true); err != nil || got {
		t.Fatalf("start of a row older than the access = %v, %v; want false", got, err)
	}
	mustExecAll(t, d, `UPDATE account_purges SET scheduled_at = '`+now.Add(-30*time.Minute).Format(time.RFC3339)+`'`)
	if got, err := d.StartAccountPurge(1, now, true); err != nil || !got {
		t.Fatalf("start of a row newer than the access = %v, %v; want true", got, err)
	}
}

// Fix round 2 (R1): the stream digest and Confluence space steps delete a
// parent only while none of its knowledge rows is left (one statement, so
// the check and the delete cannot be split), through key ranges.
func TestPurgeSteps_ParentWaitsForItsKnowledge(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1')`,
		`INSERT INTO ext_sources (id, provider, jira_account_id, container_key) VALUES (5, 'confluence', 1, 'ENG'), (6, 'confluence', 1, 'OPS')`,
		`INSERT INTO stream_digests (id, source, account_id, period_from, period_to) VALUES (7, 'jira', 1, 'a', 'b'), (8, 'jira', 1, 'a', 'b')`,
	)
	steps, err := d.PurgeSteps("jira", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range steps {
		for {
			n, err := d.RunPurgeStep(context.Background(), st, 500)
			if err != nil {
				t.Fatalf("%s: %v", st.Name, err)
			}
			if n == 0 {
				break
			}
		}
		switch st.Name {
		case "stream digest documents":
			mustExecAll(t, d, `INSERT OR IGNORE INTO kb_documents (id, source) VALUES ('stream_digest:7:3', 'stream_digest')`)
		case "knowledge documents confluence:5:":
			mustExecAll(t, d, `INSERT OR IGNORE INTO kb_documents (id, source) VALUES ('confluence:5:p9', 'confluence')`)
		case "knowledge marks confluence:6:":
			mustExecAll(t, d, `INSERT OR IGNORE INTO kb_dirty (source, key) VALUES ('confluence', 'confluence:6:p9')`)
		}
	}
	if n := count(t, d, `SELECT count(*) FROM stream_digests`); n != 1 {
		t.Fatalf("stream digests left = %d; want digest 7 (a document left) only", n)
	}
	if n := count(t, d, `SELECT count(*) FROM stream_digests WHERE id = 7`); n != 1 {
		t.Fatal("digest 7 must stay")
	}
	if n := count(t, d, `SELECT count(*) FROM ext_sources`); n != 2 {
		t.Fatalf("spaces left = %d; want both (a document / a mark left)", n)
	}
	left, err := d.PurgeLeft(context.Background(), steps)
	if err != nil {
		t.Fatal(err)
	}
	if left["stream_digests"] != 1 || left["ext_sources"] != 2 || left["kb_documents"] != 2 || left["kb_dirty"] != 1 {
		t.Fatalf("left = %v", left)
	}
	// SQLite names a subquery's table by its alias in the plan: each guard
	// alias must be a SEARCH on its key range, never a SCAN.
	guards := map[string][]string{"stream_digests": {"k"}, "ext_sources": {"k", "m", "l"}}
	for _, st := range steps {
		aliases, ok := guards[st.Table]
		if !ok {
			continue
		}
		plan := explainDetails(t, d, st.SQL, append(append([]any{}, st.Args...), 500)...)
		lines := strings.Split(plan, "\n")
		for _, alias := range aliases {
			searched := false
			for _, detail := range lines {
				if strings.HasPrefix(detail, "SCAN "+alias+" ") || detail == "SCAN "+alias {
					t.Errorf("step %q scans %s: %s", st.Name, alias, detail)
				}
				searched = searched || strings.HasPrefix(detail, "SEARCH "+alias+" USING ")
			}
			if !searched {
				t.Errorf("step %q: guard %s is no index search:\n%s", st.Name, alias, plan)
			}
		}
		for _, detail := range lines {
			for _, table := range []string{"kb_documents", "kb_dirty", "doc_links"} {
				if strings.HasPrefix(detail, "SCAN "+table) {
					t.Errorf("step %q scans %s: %s", st.Name, table, detail)
				}
			}
		}
	}
}

// Fix round 2 (R2): access stamped in the second the zero-lease row was
// scheduled refuses the start.
func TestStartAccountPurge_ZeroLeaseSameSecondRefused(t *testing.T) {
	d := OpenTestDB(t)
	at := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	mustExecAll(t, d,
		`INSERT INTO slack_accounts (id, team_id, status, access_ok_at) VALUES (1, 'T1', 'removed', '`+at+`')`,
		`INSERT INTO account_purges (id, source, account_id, reason, due_at, scheduled_at) VALUES (1, 'slack', 1, 'lease', '2026-01-01T00:00:00Z', '`+at+`')`,
	)
	if got, err := d.StartAccountPurge(1, time.Now(), true); err != nil || got {
		t.Fatalf("start = %v, %v; want false on a tie", got, err)
	}
}

// Fix round 3: a stream digest's pending knowledge marks go before its
// documents, through a key range, and only its own.
func TestPurgeSteps_StreamDigestMarksGo(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1')`,
		`INSERT INTO stream_digests (id, source, account_id, period_from, period_to) VALUES (7, 'jira', 1, 'a', 'b'), (70, 'jira', 2, 'a', 'b')`,
		`INSERT INTO kb_dirty (source, key) VALUES ('stream_digest', 'stream_digest:7:0'), ('stream_digest', 'stream_digest:70:0')`,
	)
	steps, err := d.PurgeSteps("jira", 1)
	if err != nil {
		t.Fatal(err)
	}
	marks, docs := -1, -1
	for i, st := range steps {
		switch st.Name {
		case "stream digest marks":
			marks = i
		case "stream digest documents":
			docs = i
		}
	}
	if marks < 0 || docs < 0 || marks > docs {
		t.Fatalf("marks step %d must come before the documents step %d", marks, docs)
	}
	drainPurge(t, d, "jira", 1, 500)
	if n := count(t, d, `SELECT count(*) FROM kb_dirty WHERE key = 'stream_digest:7:0'`); n != 0 {
		t.Fatalf("digest 7's mark left: %d", n)
	}
	if n := count(t, d, `SELECT count(*) FROM kb_dirty WHERE key = 'stream_digest:70:0'`); n != 1 {
		t.Fatal("another account's mark must stay")
	}
	if n := count(t, d, `SELECT count(*) FROM stream_digests WHERE id = 7`); n != 0 {
		t.Fatal("digest 7 must go")
	}
}

// freshSeenRows lists inbox_fresh_seen as "source/account/kind/ref", sorted.
func freshSeenRows(t *testing.T, d *DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT source || '/' || account_id || '/' || kind || '/' || ref FROM inbox_fresh_seen ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPurge02_FreshSeenGoesWithItsAccount: what the fresh start remembered
// of an account goes with that account and with no other, on every path
// that removes an account's data: the purge of a Google, Jira or Linear
// account, and the delete of a Google, CalDAV, ICS or IMAP account. The row
// of a calendar that names no account, ('google', 0), belongs to no Google
// account: purging or deleting one leaves it.
func TestPurge02_FreshSeenGoesWithItsAccount(t *testing.T) {
	seed := func(t *testing.T) (d *DB, google, caldav, ics, imap [2]int64) {
		t.Helper()
		d = OpenTestDB(t)
		var err error
		for i := range 2 {
			if google[i], err = d.CreateGoogleAccount(GoogleAccount{Email: fmt.Sprintf("g%d@example.com", i)}); err != nil {
				t.Fatal(err)
			}
			if caldav[i], err = d.CreateCalendarAccount(CalendarAccount{Provider: "caldav", Username: "u", URL: fmt.Sprintf("https://dav%d.example.com/", i)}); err != nil {
				t.Fatal(err)
			}
			if ics[i], err = d.CreateCalendarAccount(CalendarAccount{Provider: "ics", LabelHint: fmt.Sprintf("feed%d.example.com", i)}); err != nil {
				t.Fatal(err)
			}
			if imap[i], err = d.CreateEmailAccount(EmailAccount{Provider: "imap", EmailAddress: fmt.Sprintf("m%d@example.com", i), Host: "imap.example.com", Security: "ssl"}); err != nil {
				t.Fatal(err)
			}
		}
		ins := func(source string, account int64, kind, ref string) {
			t.Helper()
			if _, err := d.Exec(`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES (?, ?, ?, ?, 'v')`,
				source, account, kind, ref); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 2 {
			ins("google", google[i], "mail", "m1")
			ins("google", google[i], "event", "ev1")
			ins("calendar", caldav[i], "event", fmt.Sprintf("caldav:%d:cal:ev1", caldav[i]))
			ins("calendar", ics[i], "event", fmt.Sprintf("ics:%d:ev1", ics[i]))
			ins("imap", imap[i], "mail", "7:INBOX:1")
			// Jira and Linear accounts 1 and 2, and the same ids under
			// every other source, so a predicate that forgets the source
			// shows.
			ins("jira", int64(i+1), "issue", "DEMO-1")
			ins("jira", int64(i+1), "comment", "10001")
			ins("linear", int64(i+1), "issue", "DEMO-2")
			ins("linear", int64(i+1), "comment", "c1")
		}
		ins("google", 0, "event", "ev-of-no-account")
		return d, google, caldav, ics, imap
	}
	const total = 2*9 + 1

	cases := []struct {
		name   string
		remove func(t *testing.T, d *DB, google, caldav, ics, imap [2]int64) (source string, account int64)
	}{
		{"google purge", func(t *testing.T, d *DB, google, _, _, _ [2]int64) (string, int64) {
			drainPurge(t, d, "google", google[0], 1)
			return "google", google[0]
		}},
		{"jira purge", func(t *testing.T, d *DB, _, _, _, _ [2]int64) (string, int64) {
			drainPurge(t, d, "jira", 1, 1)
			return "jira", 1
		}},
		{"linear purge", func(t *testing.T, d *DB, _, _, _, _ [2]int64) (string, int64) {
			drainPurge(t, d, "linear", 2, 1)
			return "linear", 2
		}},
		{"google delete", func(t *testing.T, d *DB, google, _, _, _ [2]int64) (string, int64) {
			if err := d.DeleteGoogleAccount(google[1]); err != nil {
				t.Fatal(err)
			}
			return "google", google[1]
		}},
		{"caldav delete", func(t *testing.T, d *DB, _, caldav, _, _ [2]int64) (string, int64) {
			if err := d.DeleteCalendarAccount(caldav[0]); err != nil {
				t.Fatal(err)
			}
			return "calendar", caldav[0]
		}},
		{"ics delete", func(t *testing.T, d *DB, _, _, ics, _ [2]int64) (string, int64) {
			if err := d.DeleteCalendarAccount(ics[1]); err != nil {
				t.Fatal(err)
			}
			return "calendar", ics[1]
		}},
		{"imap delete", func(t *testing.T, d *DB, _, _, _, imap [2]int64) (string, int64) {
			if err := d.DeleteEmailAccount(imap[0]); err != nil {
				t.Fatal(err)
			}
			return "imap", imap[0]
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, google, caldav, ics, imap := seed(t)
			before := freshSeenRows(t, d)
			if len(before) != total {
				t.Fatalf("seeded %d rows, want %d", len(before), total)
			}
			source, account := c.remove(t, d, google, caldav, ics, imap)
			prefix := fmt.Sprintf("%s/%d/", source, account)
			var want []string
			gone := 0
			for _, r := range before {
				if strings.HasPrefix(r, prefix) {
					gone++
					continue
				}
				want = append(want, r)
			}
			if gone == 0 {
				t.Fatalf("no seeded row of %s", prefix)
			}
			got := freshSeenRows(t, d)
			if !slices.Contains(got, "google/0/event/ev-of-no-account") {
				t.Errorf("removing %s account %d took the row of the calendar that names no account", source, account)
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("after removing %s account %d:\n got %v\nwant %v", source, account, got, want)
			}
		})
	}

	// A Slack purge has nothing to delete here: Slack rows are not
	// remembered one by one (spec §1.7).
	t.Run("slack purge", func(t *testing.T) {
		d, _, _, _, _ := seed(t)
		drainPurge(t, d, "slack", 1, 500)
		if got := len(freshSeenRows(t, d)); got != total {
			t.Errorf("a Slack purge left %d rows, want %d", got, total)
		}
	})
}

// TestPurge02_KeptEventStaysSeen: what the fresh start remembered of an event
// kept for a recording moves to account 0 when its Google account goes, by a
// purge or a delete; what it remembered of the deleted events and of the mail
// goes. A purge stopped after its first chunk goes on where it stopped.
func TestPurge02_KeptEventStaysSeen(t *testing.T) {
	seed := func(t *testing.T) (*DB, int64) {
		t.Helper()
		d := OpenTestDB(t)
		id, err := d.CreateGoogleAccount(GoogleAccount{Email: "g@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.UpsertCalendar(id, CalendarCalendar{ID: "team", Name: "Team", IsSelected: true}); err != nil {
			t.Fatal(err)
		}
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := d.Exec(q, args...); err != nil {
				t.Fatal(err)
			}
		}
		for _, ev := range []string{"kept1", "kept2", "kept3", "plain"} {
			if err := d.UpsertCalendarEvent(CalendarEvent{ID: ev, CalendarID: "team", StartTime: "2026-01-05T10:00:00Z",
				EndTime: "2026-01-05T11:00:00Z", Attendees: "[]", RawJSON: "{}"}); err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES ('google', ?, 'event', ?, 'v')`, id, ev)
			if ev != "plain" {
				exec(`INSERT INTO meeting_recaps (event_id, source_text, recap_json) VALUES (?, 'x', '{}')`, ev)
			}
		}
		// A mail whose id is an event's is not an event.
		exec(`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref) VALUES ('google', ?, 'mail', 'kept1')`, id)
		return d, id
	}
	want := "google/0/event/kept1 google/0/event/kept2 google/0/event/kept3"
	check := func(t *testing.T, d *DB) {
		t.Helper()
		if got := strings.Join(freshSeenRows(t, d), " "); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	t.Run("purge in chunks of one", func(t *testing.T) {
		d, id := seed(t)
		drainPurge(t, d, "google", id, 1)
		check(t, d)
		steps, err := d.PurgeSteps("google", id)
		if err != nil {
			t.Fatal(err)
		}
		left, err := d.PurgeLeft(context.Background(), steps)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 0 {
			t.Errorf("left: %v", left)
		}
	})
	t.Run("purge stopped after the first chunk", func(t *testing.T) {
		d, id := seed(t)
		steps, err := d.PurgeSteps("google", id)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range steps {
			if _, err := d.RunPurgeStep(context.Background(), st, 1); err != nil {
				t.Fatal(err)
			}
			if st.Name == "fresh start records of kept events" {
				break
			}
		}
		if n := count(t, d, `SELECT count(*) FROM inbox_fresh_seen WHERE account_id = 0`); n != 1 {
			t.Fatalf("the first chunk moved %d rows, want 1", n)
		}
		drainPurge(t, d, "google", id, 1)
		check(t, d)
	})
	t.Run("delete", func(t *testing.T) {
		d, id := seed(t)
		if err := d.DeleteGoogleAccount(id); err != nil {
			t.Fatal(err)
		}
		check(t, d)
	})
}
