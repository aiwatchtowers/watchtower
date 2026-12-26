package db

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The harness migrations (00262 terminal_sessions_agent_neutral … 00265
// coach_destination_neutral) rebuild tables other work kept changing while
// they were unreleased. These tests hold them against the schema they really
// run on: 00261, with every column of every rebuilt table filled, so a column,
// index, trigger or foreign key a rebuild forgets fails here.

const (
	harnessRebuildsPrev = 261
	harnessRebuildsLast = 265
)

// fillRow inserts one row into table with a value in every column it has at
// this version: vals where given, otherwise one made from the column's type.
// A column a later migration adds is therefore filled too.
func fillRow(t *testing.T, raw *sql.DB, table string, n int, vals map[string]any) {
	t.Helper()
	var cols, marks []string
	var args []any
	used := 0
	for _, c := range dumpSQLRows(t, raw, `SELECT name, type FROM pragma_table_info('`+table+`') ORDER BY cid`) {
		name, typ, _ := strings.Cut(c, "|")
		v, ok := vals[name]
		switch {
		case ok:
			used++
		case strings.HasPrefix(typ, "INT"):
			v = n
		case typ == "REAL":
			v = float64(n) + 0.5
		default:
			v = fmt.Sprintf("%s-%d", name, n)
		}
		cols, marks, args = append(cols, name), append(marks, "?"), append(args, v)
	}
	require.NotEmpty(t, cols, table)
	require.Equal(t, len(vals), used, "%s: a named column is missing", table)
	_, err := raw.Exec(`INSERT INTO `+table+` (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(marks, ", ")+`)`, args...) //nolint:gosec // table and columns come from the test and the schema
	require.NoError(t, err, table)
}

// seedHarnessRebuilds fills the tables 00262-00265 rebuild and, at a version
// that has them, a row in every table that references terminal_sessions.
func seedHarnessRebuilds(t *testing.T, raw *sql.DB) {
	t.Helper()
	seedSessionsV261(t, raw)
	tcExec(t, raw, `INSERT INTO automations (id, slug, scope, path) VALUES (60, 'a', 'personal', '/tmp/a.md')`)
	tcExec(t, raw, `INSERT INTO automation_runs (id, automation_id, trigger) VALUES (61, 60, 'manual')`)
	tcExec(t, raw, `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (63, 'tuning', 1, 1)`)
	fillRow(t, raw, "workbench_folders", 62, map[string]any{"workbench_id": 1, "added_by": "owner"})
	fillRow(t, raw, "terminal_sessions", 14, map[string]any{
		"project_id": 1, "kind": "codex", "title_source": "user", "target_id": 20, "agent_state": "approval",
		"automation_run_id": 61, "agent_watch_issue": "permission", "workbench_folder_id": 62, "parent_session_id": 10,
	})
	for _, q := range []string{
		`INSERT INTO session_messages (id, workbench_id, from_session_id, to_session_id, kind, text) VALUES (1, 1, 14, 10, 'message', 'hi')`,
	} {
		tcExec(t, raw, q)
	}
	if tcObjectExists(t, raw, "table", "channel_posts") {
		fillRow(t, raw, "channel_posts", 70, map[string]any{"workbench_id": 1, "from_session_id": 14})
		fillRow(t, raw, "channel_cursors", 71, map[string]any{"session_id": 14})
		fillRow(t, raw, "session_claims", 72, map[string]any{"workbench_id": 1, "session_id": 14})
		fillRow(t, raw, "session_wakes", 73, map[string]any{"workbench_id": 1, "session_id": 14, "state": "waking"})
	}
	// Their keys clear or delete the row when the session's table goes: a
	// rebuild that left foreign keys on would lose them.
	if tcObjectExists(t, raw, "table", "watchman_lines") {
		fillRow(t, raw, "watchman_lines", 74, map[string]any{"session_id": 14, "target_id": 20})
	}
	if tcObjectExists(t, raw, "table", "watchman_stalls") {
		tcExec(t, raw, `INSERT INTO watchman_stalls (session_id, stopped_at) VALUES (14, '2026-12-01T10:00:00Z')`)
	}
	seedSlackLiveV262(t, raw)
	seedPlanUsageV263(t, raw)
	fillRow(t, raw, "coach_proposals", 1, coachFull(map[string]any{"destination": "claude_skill_user", "reverts_id": nil}))
	fillRow(t, raw, "coach_proposals", 2, coachFull(map[string]any{"destination": "session", "reverts_id": 1}))
	assertNoFKViolations(t, raw)
}

func coachFull(vals map[string]any) map[string]any {
	for k, v := range map[string]any{"kind": "add", "status": "accepted", "origin": "chat", "metric": "corrections",
		"workbench_id": 1, "verdict": "works", "conversation_id": 63} {
		vals[k] = v
	}
	return vals
}

// neutralName is a pre-00262 name or statement on the neutral table.
func neutralName(s string) string {
	return strings.ReplaceAll(s, "claude_session_id", "agent_session_id")
}

// dumpTable is the table's rows with the given columns by name, so a column
// that moved, or was left out of a rebuild's copy, shows.
func dumpTable(t *testing.T, raw *sql.DB, table string, cols []string) []string {
	t.Helper()
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = `'` + c + `=' || COALESCE(quote("` + c + `"), 'NULL')`
	}
	out := dumpSQLRows(t, raw, `SELECT `+strings.Join(parts, ", ")+` FROM "`+table+`"`)
	sort.Strings(out)
	return out
}

func tableColumnNames(t *testing.T, raw *sql.DB, table string) []string {
	t.Helper()
	return dumpSQLRows(t, raw, `SELECT name FROM pragma_table_info('`+table+`') ORDER BY cid`)
}

// plainTables is every ordinary table but goose's own and full-text ones.
func plainTables(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	return dumpSQLRows(t, raw, `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table'
		AND name NOT LIKE 'sqlite_%' AND name <> 'goose_db_version' ORDER BY name`)
}

func isPlanUsage(table string) bool { return strings.Contains(table, "plan_usage_") }

// schemaShape is every table's columns and foreign keys and every index and
// trigger, in the neutral spelling. The plan usage tables (00264 folds four
// into two) are left out; dumpPlanUsage* compares their rows.
func schemaShape(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	var out []string
	for _, table := range plainTables(t, raw) {
		if isPlanUsage(table) {
			continue
		}
		for _, c := range dumpSQLRows(t, raw, `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info('`+table+`')`) {
			out = append(out, "column "+table+" "+neutralName(c))
		}
		for _, f := range dumpSQLRows(t, raw, `SELECT "table", "from", "to", on_delete, on_update FROM pragma_foreign_key_list('`+table+`')`) {
			out = append(out, "fk "+table+" "+f)
		}
	}
	for _, o := range dumpSQLRows(t, raw, `SELECT type, name, tbl_name, sql FROM sqlite_master WHERE type IN ('index', 'trigger', 'view') AND sql IS NOT NULL`) {
		if !isPlanUsage(o) {
			out = append(out, strings.Join(strings.Fields(strings.ReplaceAll(neutralName(o), `"`, "")), " "))
		}
	}
	sort.Strings(out)
	return out
}

// TestHarnessRebuildsKeepTheSchemaTheyRunOn: from 00261, with every column of
// the rebuilt tables filled, 00262-00265 keep every row of every table, every
// column with its type and default, every index, trigger, view and foreign key.
// What they change is listed here and nowhere else.
func TestHarnessRebuildsKeepTheSchemaTheyRunOn(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, harnessRebuildsPrev)
	seedHarnessRebuilds(t, raw)

	full := dumpTable(t, raw, "terminal_sessions", tableColumnNames(t, raw, "terminal_sessions"))
	var filled string
	for _, r := range full {
		if strings.Contains(r, "id=14|") {
			filled = r
		}
	}
	require.NotEmpty(t, filled)
	require.NotContains(t, filled, "NULL", "the seed fills every column")
	require.Contains(t, filled, "launch_gen=14")

	tables := plainTables(t, raw)
	cols, rows := map[string][]string{}, map[string][]string{}
	for _, table := range tables {
		if isPlanUsage(table) {
			continue
		}
		cols[table] = tableColumnNames(t, raw, table)
		if table == "coach_proposals" {
			cols[table] = without(cols[table], "destination") // 00265 splits it: compared below
		}
		rows[table] = dumpTable(t, raw, table, cols[table])
	}
	shape := schemaShape(t, raw)
	plan := dumpPlanUsageOld(t, raw)
	coach := coachDumpOldRows(t, raw)
	seq := dumpSQLRows(t, raw, `SELECT name, seq FROM sqlite_sequence WHERE name <> 'goose_db_version' ORDER BY name`)

	require.NoError(t, gooseUpTo(raw, "migrations", harnessRebuildsLast))

	for _, table := range tables {
		if isPlanUsage(table) {
			continue
		}
		now := make([]string, len(cols[table]))
		for i, c := range cols[table] {
			now[i] = c
			if table == "terminal_sessions" {
				now[i] = neutralName(c)
			}
		}
		want := rows[table]
		if table == "terminal_sessions" {
			for i := range want {
				want[i] = strings.Replace(want[i], "claude_session_id=", "agent_session_id=", 1)
			}
		}
		assert.Equal(t, want, dumpTable(t, raw, table, now), table)
	}
	assert.Equal(t, plan, dumpPlanUsageNew(t, raw))
	assert.Equal(t, coach, coachDumpNew(t, raw))
	assert.Equal(t, seq, dumpSQLRows(t, raw, `SELECT name, seq FROM sqlite_sequence WHERE name <> 'goose_db_version' ORDER BY name`), "AUTOINCREMENT marks")
	assertNoFKViolations(t, raw)

	gone, added := diffLines(shape, schemaShape(t, raw))
	assert.Empty(t, gone, "a rebuild lost these")
	assert.Equal(t, []string{"column coach_proposals harness|TEXT|0|NULL|0"}, added)
}

// TestHarnessRebuildsFromBeforeTheClash: the same rows planted at 00231, the
// last version both sides of the renumbering share, survive the whole way up.
func TestHarnessRebuildsFromBeforeTheClash(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 231)
	require.False(t, tcHasColumn(t, raw, "terminal_sessions", "launch_gen"))
	seedHarnessRebuilds(t, raw)
	cols := tableColumnNames(t, raw, "terminal_sessions")
	rows := dumpTable(t, raw, "terminal_sessions", cols)
	plan, coach, slack := dumpPlanUsageOld(t, raw), coachDumpOldRows(t, raw), dumpSQLRows(t, raw, slackLiveDump)

	require.NoError(t, gooseUpTo(raw, "migrations", harnessRebuildsLast))

	for i := range cols {
		cols[i] = neutralName(cols[i])
	}
	for i := range rows {
		rows[i] = strings.Replace(rows[i], "claude_session_id=", "agent_session_id=", 1)
	}
	assert.Equal(t, rows, dumpTable(t, raw, "terminal_sessions", cols))
	assert.Equal(t, []string{"0"}, dumpSQLRows(t, raw, `SELECT DISTINCT launch_gen FROM terminal_sessions`))
	assert.Equal(t, plan, dumpPlanUsageNew(t, raw))
	assert.Equal(t, coach, coachDumpNew(t, raw))
	assert.Equal(t, slack, dumpSQLRows(t, raw, slackLiveDump))
	assertNoFKViolations(t, raw)
}

func without(in []string, drop string) []string {
	var out []string
	for _, s := range in {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

func diffLines(before, after []string) (gone, added []string) {
	count := map[string]int{}
	for _, s := range before {
		count[s]++
	}
	for _, s := range after {
		if count[s] > 0 {
			count[s]--
		} else {
			added = append(added, s)
		}
	}
	for _, s := range before {
		if count[s] > 0 {
			gone = append(gone, s)
			count[s]--
		}
	}
	return gone, added
}
