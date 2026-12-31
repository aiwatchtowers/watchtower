package freshstart

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const ownerMail = "me@example.com"

// clearedAt is the moment of every clearing below, with a fraction to cut.
var clearedAt = time.Date(2026, 12, 31, 9, 30, 15, 400_000_000, time.Local)

func at(now time.Time) Options { return Options{Now: func() time.Time { return now }} }

func mustExec(t *testing.T, d *db.DB, query string, args ...any) {
	t.Helper()
	_, err := d.Exec(query, args...)
	require.NoError(t, err, query)
}

func scanOne[T any](t *testing.T, d *db.DB, query string, args ...any) T {
	t.Helper()
	var v T
	require.NoError(t, d.QueryRow(query, args...).Scan(&v), query)
	return v
}

func texts(t *testing.T, d *db.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(query, args...)
	require.NoError(t, err, query)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// seedOldInbox stores an old Inbox that waits to be cleared: items, cards,
// briefs, nested folders and a route, and one record of every source.
func seedOldInbox(t *testing.T, d *db.DB) {
	t.Helper()
	for _, q := range []string{
		`UPDATE inbox_setup SET state = 'rules', words = 'my words', revision = 7, fresh_start = 'pending', fresh_start_error = 'an old reason'`,
		`INSERT INTO inbox_rules (rule_key, action, senders, origin) VALUES ('r1', 'fold', '["bot@example.com"]', 'words')`,
		`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES ('inbox_setup.draft', 'half a rule', 1)`,

		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, permalink) VALUES
			(1, '1:C1', '1.1', '1:U1', 'mention', 'https://acme.example.com/p1'),
			(2, '1:C1', '2.1', '1:U1', 'mention', '')`,
		`INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'a', 'personal', 'a.star', 'A')`,
		`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')`,
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, done_at) VALUES
			(1, 1, 1, 'inbox', 'open', 'b', NULL), (2, 1, 1, 'inbox', 'closed', 'b', '2026-12-30T08:00:00Z'),
			(3, 1, 1, 'report', 'report', 'b', NULL), (4, 1, 1, 'briefing', 'briefing', 'b', NULL)`,
		`INSERT INTO briefings (id, user_id, date) VALUES (1, 'u', '2026-12-31'), (2, 'u', '2026-12-30')`,
		`INSERT INTO inbox_folders (id, kind, parent_id, slug, title)
			SELECT 11, 'owner', id, 'top', 'Top' FROM inbox_folders WHERE kind = 'root'`,
		`INSERT INTO inbox_folders (id, kind, parent_id, slug, title) VALUES (12, 'owner', 11, 'middle', 'Middle'), (13, 'owner', 12, 'leaf', 'Leaf')`,
		`INSERT INTO inbox_folder_routes (automation_id, folder_id) VALUES (1, 13)`,
		`UPDATE automation_outputs SET folder_id = 13 WHERE kind = 'report'`,

		`INSERT INTO google_accounts (id, email) VALUES (1, '` + ownerMail + `'), (2, 'second@example.com')`,
		`INSERT INTO email_accounts (id, provider, email_address, folder) VALUES (1, 'imap', '` + ownerMail + `', 'INBOX')`,
		`INSERT INTO jira_accounts (id, cloud_id, site_url) VALUES (1, 'c', 'https://acme.example.com')`,
		`INSERT INTO gmail_messages (account_id, id) VALUES (2, 'm3'), (1, 'm2'), (1, 'm1')`,
		`INSERT INTO imap_messages (account_id, uid, uidvalidity) VALUES (1, 41, 7), (1, 5, 7)`,
		`INSERT INTO calendar_calendars (id, name, account_id) VALUES ('team', 'Team', 1), ('caldav:4', 'Dav', NULL)`,
		`INSERT INTO calendar_events (id, calendar_id, start_time, end_time, attendees) VALUES
			('ev1', 'team', '2027-01-01T10:00:00Z', '2027-01-01T11:00:00Z', '[{"email":"ME@example.com"}]'),
			('caldav:4:ev', 'caldav:4', '2027-01-01T10:00:00Z', '2027-01-01T11:00:00Z', '[{"email":"bob@example.com"}]')`,
		`INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, created_at, updated_at, synced_at)
			VALUES (1, 'DEMO-1', 'DEMO', 's', 'Open', 'todo', '2026-12-01', '2026-12-02', '2026-12-02')`,
		`INSERT INTO jira_comments (account_id, issue_key, id) VALUES (1, 'DEMO-1', '10001')`,
	} {
		mustExec(t, d, q)
	}
}

// oldInbox is a database with seedOldInbox.
func oldInbox(t *testing.T) *db.DB {
	t.Helper()
	d := db.OpenTestDB(t)
	seedOldInbox(t, d)
	return d
}

// oldInboxFile is oldInbox in a file, for a second handle or process.
func oldInboxFile(t *testing.T) (*db.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	seedOldInbox(t, d)
	return d, path
}

// tables lists the tables that hold rows of their own: no index table of a
// virtual one.
func tables(t *testing.T, d *db.DB) []string {
	t.Helper()
	return texts(t, d, `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
}

// dump is every row of every table, as text.
func dump(t *testing.T, d *db.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range tables(t, d) {
		out[table] = tableRows(t, d, table)
	}
	return out
}

func tableRows(t *testing.T, d *db.DB, table string) []string {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM "` + table + `"`)
	require.NoError(t, err, table)
	defer rows.Close()
	cols, err := rows.Columns()
	require.NoError(t, err)
	list := []string{}
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...), table)
		var b strings.Builder
		for i, c := range cols {
			fmt.Fprintf(&b, "%s=%v ", c, vals[i])
		}
		list = append(list, b.String())
	}
	require.NoError(t, rows.Err(), table)
	slices.Sort(list)
	return list
}

// fillEmptyTables puts a row into every table that has none: 1 in each
// number and 'x' in each text of a key, of a foreign key and of a column that
// must have a value. A child row thus belongs to its parent's row 1, so a
// delete that reaches further than it should is seen.
func fillEmptyTables(t *testing.T, d *db.DB) {
	t.Helper()
	mustExec(t, d, `PRAGMA foreign_keys = OFF`)
	mustExec(t, d, `PRAGMA ignore_check_constraints = ON`)
	// The guards of single tables would refuse such rows.
	triggers := texts(t, d, `SELECT sql FROM sqlite_master WHERE type = 'trigger' ORDER BY rowid`)
	for _, name := range texts(t, d, `SELECT name FROM sqlite_master WHERE type = 'trigger'`) {
		mustExec(t, d, `DROP TRIGGER "`+name+`"`)
	}
	for _, table := range tables(t, d) {
		if scanOne[int](t, d, `SELECT count(*) FROM "`+table+`"`) > 0 {
			continue
		}
		cols := texts(t, d, `SELECT name FROM pragma_table_xinfo(?1) c WHERE hidden = 0
			AND (pk > 0 OR ("notnull" = 1 AND dflt_value IS NULL)
			     OR name IN (SELECT "from" FROM pragma_foreign_key_list(?1)))`, table)
		if len(cols) == 0 {
			mustExec(t, d, `INSERT INTO "`+table+`" DEFAULT VALUES`)
			continue
		}
		vals := make([]string, len(cols))
		for i, c := range cols {
			vals[i] = "'x'"
			typ := scanOne[string](t, d, `SELECT upper(type) FROM pragma_table_info(?) WHERE name = ?`, table, c)
			if strings.Contains(typ, "INT") || strings.Contains(typ, "REAL") || strings.Contains(typ, "NUM") || strings.Contains(typ, "BOOL") {
				vals[i] = "1"
			}
			cols[i] = `"` + c + `"`
		}
		mustExec(t, d, `INSERT INTO "`+table+`" (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(vals, ", ")+`)`)
	}
	for _, trigger := range triggers {
		mustExec(t, d, trigger)
	}
	mustExec(t, d, `PRAGMA ignore_check_constraints = OFF`)
	mustExec(t, d, `PRAGMA foreign_keys = ON`)
}

// setup is the inbox_setup row's fresh start.
func setup(t *testing.T, d *db.DB) (state string, clearedAt int64, reason string) {
	t.Helper()
	s, _, err := d.InboxSetup(context.Background())
	require.NoError(t, err)
	return s.FreshStart, s.FreshStartAt, s.FreshStartError
}

func requireDone(t *testing.T, d *db.DB, o Options) {
	t.Helper()
	done, err := Run(context.Background(), d, o)
	require.NoError(t, err)
	require.True(t, done)
}

// requireUntouched: the old Inbox is as it was, but for the stored reason.
func requireUntouched(t *testing.T, before map[string][]string, d *db.DB) {
	t.Helper()
	after := dump(t, d)
	delete(after, "inbox_setup")
	want := map[string][]string{}
	for k, v := range before {
		if k != "inbox_setup" {
			want[k] = v
		}
	}
	require.Equal(t, want, after)
	state, moment, _ := setup(t, d)
	require.Equal(t, "pending", state)
	require.Zero(t, moment)
}
