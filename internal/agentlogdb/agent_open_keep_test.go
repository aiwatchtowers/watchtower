package agentlogdb

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func queryStrings(t *testing.T, d *sql.DB, q string) []string {
	t.Helper()
	rows, err := d.Query(q)
	require.NoError(t, err, q)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	sort.Strings(out)
	return out
}

// dumpAll is every row of every table by column name, the shape of every
// column, and every index and view.
func dumpAll(t *testing.T, d *sql.DB) []string {
	t.Helper()
	var out []string
	for _, table := range queryStrings(t, d, `SELECT name FROM sqlite_master WHERE type = 'table'
		AND name NOT LIKE 'sqlite_%' AND name <> 'goose_db_version'`) {
		cols := queryStrings(t, d, `SELECT name FROM pragma_table_info('`+table+`')`)
		parts := make([]string, len(cols))
		for i, c := range cols {
			parts[i] = `'` + c + `=' || quote("` + c + `")`
		}
		for _, r := range queryStrings(t, d, `SELECT `+strings.Join(parts, ` || ' ' || `)+` FROM `+table) {
			out = append(out, table+": "+r)
		}
		out = append(out, queryStrings(t, d, `SELECT '`+table+` column ' || name || ' ' || type || ' ' || "notnull" || ' ' ||
			COALESCE(dflt_value, '-') || ' ' || pk FROM pragma_table_info('`+table+`')`)...)
	}
	return append(out, queryStrings(t, d, `SELECT type || ' ' || name || ' ' || sql FROM sqlite_master
		WHERE type IN ('index', 'view', 'trigger') AND sql IS NOT NULL`)...)
}

// fillEvery puts one row in table with a value in every column it has.
func fillEvery(t *testing.T, d *sql.DB, table string, vals map[string]any) {
	t.Helper()
	var cols, marks []string
	var args []any
	for i, c := range queryStrings(t, d, `SELECT name || '|' || type FROM pragma_table_info('`+table+`')`) {
		name, typ, _ := strings.Cut(c, "|")
		v, ok := vals[name]
		if !ok {
			switch typ {
			case "INTEGER":
				v = i + 1
			case "REAL":
				v = float64(i) + 0.5
			default:
				v = fmt.Sprintf("%s-%d", name, i)
			}
		}
		cols, marks, args = append(cols, `"`+name+`"`), append(marks, "?"), append(args, v)
	}
	_, err := d.Exec(`INSERT INTO `+table+` (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(marks, ", ")+`)`, args...) //nolint:gosec // table and columns come from the test and the schema
	require.NoError(t, err, table)
}

// 00006 rebuilds the version-5 tables: every column 00004 and 00005 added
// (the carry, the inserts, the daily history and the disk snapshots) keeps
// its value, and the only thing that changes is the agent CHECK. The Down
// drops only another harness's rows, the daily history's included.
func TestMigration00006_KeepsWhat00004And00005Added(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	raw, err := db.OpenSidecar(path, migrationsUpTo(t, 5))
	require.NoError(t, err)
	fillEvery(t, raw, "agent_log_files", map[string]any{"agent": "codex"})
	fillEvery(t, raw, "agent_log_sessions", map[string]any{"agent": "codex", "session_uuid": "s1"})
	fillEvery(t, raw, "agent_log_events", map[string]any{"session_uuid": "s1", "kind": "api_call", "outcome": "ok"})
	fillEvery(t, raw, "agent_log_daily", map[string]any{"agent": "claude", "project_id": 7, "day": "2026-12-01"})
	fillEvery(t, raw, "agent_log_daily", map[string]any{"agent": "codex", "project_id": 7, "day": "2026-12-01"})
	fillEvery(t, raw, "agent_log_disk_snapshots", nil)
	before := dumpAll(t, raw)
	require.NotContains(t, strings.Join(before, "\n"), "=NULL", "the seed fills every column")
	require.Contains(t, strings.Join(before, "\n"), "idx_agent_log_events_kind_ts")
	require.NoError(t, raw.Close())

	raw, err = db.OpenSidecar(path, migrationsUpTo(t, 6)) // at 6: a later migration's columns are not this one's
	require.NoError(t, err)
	d := &DB{raw}
	t.Cleanup(func() { _ = d.Close() })
	assert.Equal(t, before, dumpAll(t, d.DB))

	fillEvery(t, d.DB, "agent_log_daily", map[string]any{"agent": "another-harness", "project_id": 7, "day": "2026-12-01"})
	p, err := goose.NewProvider(goose.DialectSQLite3, d.DB, migrationsUpTo(t, 6), goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 5)
	require.NoError(t, err)
	assert.Equal(t, before, dumpAll(t, d.DB))
	_, err = d.Exec(`UPDATE agent_log_daily SET agent = 'another-harness' WHERE agent = 'codex'`)
	require.ErrorContains(t, err, "CHECK constraint failed")
}
