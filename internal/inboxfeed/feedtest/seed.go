// Package feedtest seeds an Inbox of the size the speed gates are measured
// on (plan Global Constraints: 2 000 outputs, 200 approvals, 500 open
// items, 30 folders), for BenchmarkInboxFeedBuild and the socket
// round-trip benchmark. Test-only: nothing outside tests imports it.
package feedtest

import (
	"database/sql"
	"fmt"
	"time"

	"watchtower/internal/db"
)

// The gate fixture's size.
const (
	Outputs   = 2000
	Approvals = 200
	OpenItems = 500
	Folders   = 30
)

// SeedBrief's size: what the short brief reads besides the gate fixture.
const (
	Events  = 2000
	Issues  = 5000
	Targets = 500
	Threads = 200
	Benches = 20
	Asks    = 400
	// ClosedItems are old answered messages: they are never deleted, so an
	// install gathers them for years.
	ClosedItems = 100_000
)

// SeedBrief writes what today's short brief reads into d (after SeedGate),
// in one transaction: an owner known on Slack, Google and Jira, today's
// briefing, Events meetings over 200 days, Issues tickets (every fifth one
// the owner's, half of them open), Targets personal targets, Threads active
// threads and Asks asks (every fourth one open) over Benches workbenches. Beside
// them ClosedItems answered messages, which no read of the feed may walk.
func SeedBrief(d *db.DB, now time.Time) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := seedBrief(tx, now.UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

func seedBrief(tx *sql.Tx, now time.Time) error {
	day := func(n int) string { return now.AddDate(0, 0, n).Format("2006-01-02") }
	// n counts from 0 to the statement's first argument, exclusive.
	const rows = `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?) `
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO slack_accounts (id, current_user_id) VALUES (1, '1:U1')`, nil},
		{`INSERT INTO google_accounts (id, email, calendar_enabled) VALUES (1, 'owner@example.com', 1)`, nil},
		{`INSERT INTO jira_accounts (id, site_url, owner_account_id) VALUES (1, 'https://acme.example.com', 'j-owner')`, nil},
		{`INSERT INTO calendar_calendars (id, name, account_id) VALUES ('c1', 'Work', 1)`, nil},
		{rows + `INSERT INTO calendar_events (id, calendar_id, title, start_time, end_time, organizer_email, attendees, ical_uid)
			SELECT 'e' || i, 'c1', 'Meeting ' || i, strftime('%Y-%m-%dT%H:%M:%SZ', ?, (i % 200 - 100) || ' days', (i % 12) || ' hours'),
				strftime('%Y-%m-%dT%H:%M:%SZ', ?, (i % 200 - 100) || ' days', (i % 12 + 1) || ' hours'),
				CASE i % 3 WHEN 0 THEN 'owner@example.com' ELSE 'a@example.com' END,
				'[{"email":"owner@example.com"},{"email":"a@example.com"}]', 'u' || i FROM n`,
			[]any{Events, now.Format(time.RFC3339), now.Format(time.RFC3339)}},
		{rows + `INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, assignee_account_id,
				due_date, created_at, updated_at, synced_at)
			SELECT 1, 'DEMO-' || i, 'DEMO', 'Ticket ' || i, 'Open', CASE (i / 5) % 2 WHEN 0 THEN 'done' ELSE 'todo' END,
				CASE i % 5 WHEN 0 THEN 'j-owner' ELSE 'j-' || i END, date(?, (i % 60 - 30) || ' days'), ?, ?, ? FROM n`,
			[]any{Issues, day(0), day(-90), day(-1), day(0)}},
		{rows + `INSERT INTO targets (text, intent, period_start, period_end, status, due_date)
			SELECT 'Target ' || i, 'Why it matters', ?, ?, CASE i % 2 WHEN 0 THEN 'done' ELSE 'todo' END,
				CASE i % 4 WHEN 1 THEN date(?, (i % 60 - 30) || ' days') ELSE '' END FROM n`,
			[]any{Targets, day(0), day(0), day(0)}},
		{rows + `INSERT INTO tracks (text, ball_on, updated_at)
			SELECT 'Thread ' || i, CASE i % 4 WHEN 0 THEN '1:U1' ELSE '1:U2' END, ? FROM n`, []any{Threads, now.Format(time.RFC3339)}},
		{rows + `INSERT INTO projects (id, name, folder_path) SELECT i + 1, 'Workbench ' || i, '/work/' || i FROM n`, []any{Benches}},
		{rows + `INSERT INTO owner_asks (project_id, kind, title, status, answer)
			SELECT i % ? + 1, 'question', 'Ask ' || i, CASE i % 4 WHEN 0 THEN 'open' ELSE 'answered' END,
				CASE i % 4 WHEN 0 THEN '' ELSE '{}' END FROM n`, []any{Asks, Benches}},
		{rows + `INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, status, raw_text, created_at)
			SELECT 'C' || (i % 50), 'old-' || i, 'U1', 'mention', 'resolved', hex(zeroblob(400)), ? FROM n`,
			[]any{ClosedItems, now.AddDate(-1, 0, 0).Format(time.RFC3339)}},
		{`INSERT INTO briefings (user_id, date, attention, your_day, created_at) VALUES ('1:U1', ?,
			'[{"text":"Answer the review","source_type":"inbox","source_id":"1","priority":"high","reason":"They asked yesterday"},
			  {"text":"An outage","source_type":"digest","source_id":"4","priority":"high","reason":"It is still open"}]',
			'[{"text":"Finish the draft","target_id":2,"priority":"high","status":"todo","ownership":"mine"}]', ?)`,
			[]any{day(0), now.Format(time.RFC3339)}},
	} {
		if _, err := tx.Exec(s.sql, s.args...); err != nil {
			return fmt.Errorf("feedtest: %s: %w", s.sql, err)
		}
	}
	return nil
}

// SeedGate writes the gate fixture into d in one transaction: Folders owner
// folders (ten top-level, each with two levels below), Outputs open inbox
// outputs over five automations (every fourth one a living card whose block
// document's rows point at open items), Approvals pending proposals and
// OpenItems open messages. now dates the rows.
func SeedGate(d *db.DB, now time.Time) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := seed(tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

func seed(tx *sql.Tx, now time.Time) error {
	at := func(minutes int) string {
		return now.Add(-time.Duration(minutes) * time.Minute).UTC().Format(time.RFC3339)
	}
	exec := func(q string, args ...any) error {
		if _, err := tx.Exec(q, args...); err != nil {
			return fmt.Errorf("feedtest: %s: %w", q, err)
		}
		return nil
	}
	var folders []int64
	for i := range Folders {
		parent := "(SELECT id FROM inbox_folders WHERE kind = 'root')"
		if i%3 != 0 {
			parent = fmt.Sprintf("%d", folders[len(folders)-1])
		}
		res, err := tx.Exec(fmt.Sprintf(`INSERT INTO inbox_folders (kind, parent_id, slug, title, position)
			VALUES ('owner', %s, ?, ?, ?)`, parent), fmt.Sprintf("folder-%d", i), fmt.Sprintf("Folder %d", i), i)
		if err != nil {
			return fmt.Errorf("feedtest: folder %d: %w", i, err)
		}
		id, _ := res.LastInsertId()
		folders = append(folders, id)
	}
	for a := 1; a <= 5; a++ {
		if err := exec(`INSERT INTO automations (id, slug, scope, path, name, enabled) VALUES (?, ?, 'personal', ?, ?, 1)`,
			a, fmt.Sprintf("auto-%d", a), fmt.Sprintf("/recipes/auto-%d.md", a), fmt.Sprintf("Automation %d", a)); err != nil {
			return err
		}
		if err := exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (?, ?, 'manual', 'succeeded')`, a, a); err != nil {
			return err
		}
	}
	for i := 1; i <= OpenItems; i++ {
		if err := exec(`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, created_at)
			VALUES (?, 'C1', ?, 'U1', 'mention', ?)`, i, fmt.Sprintf("%d.0", i), at(i)); err != nil {
			return err
		}
	}
	for i := 1; i <= Outputs; i++ {
		automation := i%5 + 1
		var folder any
		if i%2 == 0 {
			folder = folders[i%Folders]
		}
		blocks, key := "", any(nil)
		if i%4 == 0 {
			item := i%OpenItems + 1
			blocks = fmt.Sprintf(`{"v":1,"blocks":[{"type":"list","rows":[{"title":"Item %d","ref":{"kind":"inbox_item","id":%d}}]}]}`, item, item)
			key = fmt.Sprintf("key-%d", i)
		}
		if err := exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, created_at,
				blocks_json, output_key, written_at, changed_at, folder_id)
			VALUES (?, ?, 'inbox', ?, ?, ?, ?, ?, ?, ?, ?)`,
			automation, automation, fmt.Sprintf("Card %d", i),
			fmt.Sprintf("Card %d: **something** happened in the [project](https://example.com/%d).", i, i),
			at(i), blocks, key, at(i), at(i), folder); err != nil {
			return err
		}
	}
	for i := 1; i <= Approvals; i++ {
		if err := exec(`INSERT INTO agent_actions (tool, args_json, reason, status, created_at)
			VALUES ('create_target', '{"text":"Follow up"}', 'Follow up', 'pending', ?)`, at(i)); err != nil {
			return err
		}
	}
	return nil
}
