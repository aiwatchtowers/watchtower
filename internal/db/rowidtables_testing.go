package db

import (
	"fmt"
	"strings"
)

// RowidTable is a table whose rowids saved cursors depend on, with its
// primary key columns and a row insert taking the row number as ?1.
type RowidTable struct {
	Table  string
	PK     string
	Insert string
}

// RowidTablesForTest are the tables whose rowids saved cursors depend on
// (the linkscan synced_at|rowid cursors, memory's rowid identities, the
// knowledge index). Every table with a rowid-based cursor must be listed
// here. TEST-ONLY: the compaction and the encryption tests check that a
// rewrite of the file keeps every rowid.
func RowidTablesForTest() []RowidTable {
	return []RowidTable{
		{"messages", "channel_id, ts",
			`INSERT INTO messages (channel_id, ts, text) VALUES ('acme:C' || (?1 % 4), ?1 || '.000100', 'm' || ?1)`},
		{"gmail_messages", "account_id, id",
			`INSERT INTO gmail_messages (account_id, id) VALUES (1, 'g' || ?1)`},
		{"imap_messages", "account_id, uidvalidity, uid",
			`INSERT INTO imap_messages (account_id, uidvalidity, uid) VALUES (1, 7, 1000 - ?1)`},
		{"jira_issues", "account_id, key",
			`INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, created_at, updated_at, synced_at)
			VALUES (1, 'ACME-' || ?1, 'ACME', 's', 'Open', 'new', '', '', '')`},
		{"jira_comments", "account_id, id",
			`INSERT INTO jira_comments (account_id, issue_key, id) VALUES (1, 'ACME-1', 'c' || ?1)`},
		{"user_interactions", "user_a, user_b, period_from, period_to",
			`INSERT INTO user_interactions (user_a, user_b, period_from, period_to) VALUES ('acme:U0', 'acme:U' || ?1, 0, 1)`},
		{"decision_reads", "digest_id, decision_idx",
			`INSERT INTO decision_reads (digest_id, decision_idx) VALUES (1, ?1)`},
		{"kb_chunks", "id",
			`INSERT INTO kb_chunks (doc_id, idx, body) VALUES ('doc-1', ?1, 'body ' || ?1)`},
	}
}

// SeedRowidTablesForTest inserts the parent rows the inserts reference, then
// 30 rows into every RowidTablesForTest table and deletes every third, so a
// rewrite that renumbers rowids shows. TEST-ONLY.
func SeedRowidTablesForTest(d *DB) error {
	for _, stmt := range []string{
		`INSERT INTO google_accounts (id) VALUES (1)`,
		`INSERT INTO email_accounts (id, provider) VALUES (1, 'imap')`,
		`INSERT INTO jira_accounts (id) VALUES (1)`,
		`INSERT INTO digests (id, period_from, period_to, type, summary) VALUES (1, 0, 1, 'daily', 's')`,
		`INSERT INTO kb_documents (id, source) VALUES ('doc-1', 'acme')`,
	} {
		if _, err := d.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	for _, tt := range RowidTablesForTest() {
		for i := 1; i <= 30; i++ {
			if _, err := d.Exec(tt.Insert, i); err != nil {
				return fmt.Errorf("seeding %s: %w", tt.Table, err)
			}
		}
		if _, err := d.Exec(`DELETE FROM ` + tt.Table + ` WHERE rowid % 3 = 0`); err != nil {
			return fmt.Errorf("deleting from %s: %w", tt.Table, err)
		}
	}
	return nil
}

// RowidSnapshotForTest reads "rowid|pk…" per row in rowid order for every
// RowidTablesForTest table, plus the rowids of kb_fts and messages_fts (keyed
// to messages.rowid since migration 00147). TEST-ONLY.
func RowidSnapshotForTest(d *DB) (map[string][]string, error) {
	queries := map[string]string{
		"kb_fts":       `SELECT rowid FROM kb_fts ORDER BY rowid`,
		"messages_fts": `SELECT rowid FROM messages_fts ORDER BY rowid`,
	}
	for _, tt := range RowidTablesForTest() {
		queries[tt.Table] = `SELECT rowid, ` + tt.PK + ` FROM ` + tt.Table + ` ORDER BY rowid`
	}
	out := map[string][]string{}
	for table, q := range queries {
		rows, err := rowidRows(d, q)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", table, err)
		}
		out[table] = rows
	}
	return out, nil
}

func rowidRows(d *DB, q string) ([]string, error) {
	rows, err := d.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	return out, rows.Err()
}
