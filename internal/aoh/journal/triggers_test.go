package journal

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// overrides pin the columns a table's Where (or the own-host filter) reads,
// so the generic row is one the triggers log.
var overrides = map[string]map[string]any{
	"automations":     {"scope": "personal", "builtin_id": nil, "slug": "acme-digest"},
	"automation_runs": {"host": "", "automation_id": 1},
	"pipeline_runs":   {"host": ""},
	"llm_calls":       {"host": "", "surface": "watchtower", "purpose": "briefing"},
	"media_items":     {"parent_kind": "slack"},
	"targets":         {"project_id": nil},
}

// parents are inserted first, so children's Where (a parent run of this
// host, a personal automation) holds.
var parents = []string{"automations", "automation_runs", "pipeline_runs", "targets"}

type colInfo struct {
	name, typ string
	notNull   bool
	hasDflt   bool
	pk        bool
}

func tableCols(t *testing.T, d *sql.DB, table string) []colInfo {
	t.Helper()
	rows, err := d.Query(fmt.Sprintf("PRAGMA table_info(%s)", quoteIdent(table)))
	require.NoError(t, err)
	defer rows.Close()
	var out []colInfo
	for rows.Next() {
		var (
			cid  int
			c    colInfo
			dflt sql.NullString
			pk   int
		)
		require.NoError(t, rows.Scan(&cid, &c.name, &c.typ, &c.notNull, &dflt, &pk))
		c.hasDflt, c.pk = dflt.Valid, pk > 0
		out = append(out, c)
	}
	require.NoError(t, rows.Err())
	return out
}

// insertGeneric inserts one row into table with a value for every column
// that needs one and returns its rowid.
func insertGeneric(t *testing.T, d *sql.DB, table string) int64 {
	t.Helper()
	return insertWith(t, d, table, nil)
}

// insertWith is insertGeneric with extra column values over the overrides.
func insertWith(t *testing.T, d *sql.DB, table string, extra map[string]any) int64 {
	t.Helper()
	var names, marks []string
	var args []any
	ov := map[string]any{}
	for k, v := range overrides[table] {
		ov[k] = v
	}
	for k, v := range extra {
		ov[k] = v
	}
	for _, c := range tableCols(t, d, table) {
		if v, ok := ov[c.name]; ok {
			names, marks, args = append(names, quoteIdent(c.name)), append(marks, "?"), append(args, v)
			continue
		}
		if !(c.pk || (c.notNull && !c.hasDflt)) {
			continue
		}
		var v any = "x"
		switch u := strings.ToUpper(c.typ); {
		case strings.Contains(u, "INT"):
			v = 1
		case strings.Contains(u, "REAL"), strings.Contains(u, "FLOA"), strings.Contains(u, "NUM"):
			v = 1.0
		}
		names, marks, args = append(names, quoteIdent(c.name)), append(marks, "?"), append(args, v)
	}
	res, err := d.Exec(fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdent(table), strings.Join(names, ", "), strings.Join(marks, ", ")), args...)
	require.NoError(t, err, table)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func openLooseDB(t *testing.T) *sql.DB {
	t.Helper()
	d := db.OpenTestDB(t).DB
	d.SetMaxOpenConns(1)
	_, err := d.Exec("PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	_, err = d.Exec("PRAGMA ignore_check_constraints = ON")
	require.NoError(t, err)
	return d
}

func logCount(t *testing.T, d *sql.DB, table, op string) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM handback_log WHERE tbl = ? AND op = ?`, table, op).Scan(&n))
	return n
}

func TestAOHTriggersLogEveryJournalledTable(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	n, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	tables := TriggeredTables(RolePrimary)
	require.Equal(t, 3*len(tables)+len(privacyTriggerSQL(RolePrimary)), n)

	rowids := map[string]int64{}
	for _, p := range parents {
		rowids[p] = insertGeneric(t, d, p)
	}
	for _, tbl := range tables {
		if _, ok := rowids[tbl]; !ok {
			rowids[tbl] = insertGeneric(t, d, tbl)
		}
	}
	for _, tbl := range tables {
		assert.GreaterOrEqual(t, logCount(t, d, tbl, "upsert"), 1, "%s insert not logged", tbl)
		_, err := d.Exec(fmt.Sprintf("UPDATE %s SET rowid = rowid WHERE rowid = ?", quoteIdent(tbl)), rowids[tbl])
		require.NoError(t, err, tbl)
		assert.GreaterOrEqual(t, logCount(t, d, tbl, "upsert"), 2, "%s update not logged", tbl)
	}
	// Children first, so their Where (a parent of this host) still holds.
	for i := len(tables) - 1; i >= 0; i-- {
		tbl := tables[i]
		if contains(parents, tbl) {
			continue
		}
		_, err := d.Exec(fmt.Sprintf("DELETE FROM %s WHERE rowid = ?", quoteIdent(tbl)), rowids[tbl])
		require.NoError(t, err, tbl)
		assert.Equal(t, 1, logCount(t, d, tbl, "delete"), "%s delete not logged", tbl)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestAOHTriggersNoJournalledTableWithoutRowid(t *testing.T) {
	d := db.OpenTestDB(t).DB
	for _, tbl := range TriggeredTables(RolePrimary) {
		var sqlText string
		require.NoError(t, d.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&sqlText), tbl)
		assert.NotContains(t, strings.ToUpper(sqlText), "WITHOUT ROWID", "%s: the triggers key the Where check by rowid", tbl)
	}
}

func TestAOHTriggersAOHRoleSkipsOneWay(t *testing.T) {
	for _, tbl := range TriggeredTables(RoleAOH) {
		assert.False(t, Tables[tbl].OneWay, tbl)
	}
	assert.Contains(t, TriggeredTables(RolePrimary), "meeting_recaps")
	assert.NotContains(t, TriggeredTables(RoleAOH), "meeting_recaps")
}

func TestAOHTriggersMarkerSilencesLogging(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	_, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO handback_applying (id) VALUES (1)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO custom_emojis (name, url) VALUES ('acme-a', 'https://example.com/a.png')`)
	require.NoError(t, err)
	assert.Equal(t, 0, logCount(t, d, "custom_emojis", "upsert"))

	// A marker left behind is cleared at startup, and logging resumes.
	n, err := ClearStaleMarker(ctx, d)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	_, err = d.Exec(`INSERT INTO custom_emojis (name, url) VALUES ('acme-b', 'https://example.com/b.png')`)
	require.NoError(t, err)
	assert.Equal(t, 1, logCount(t, d, "custom_emojis", "upsert"))
	n, err = ClearStaleMarker(ctx, d)
	require.NoError(t, err)
	assert.EqualValues(t, 0, n)
}

func TestAOHTriggersReinstallIsIdempotent(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	n1, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	n2, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	assert.Equal(t, n1, n2)
	var have int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name LIKE 'handback\_%' ESCAPE '\'`).Scan(&have))
	assert.Equal(t, n1, have)

	// Switching role drops the OneWay tables' triggers in the same tx.
	n3, err := InstallTriggers(ctx, d, RoleAOH)
	require.NoError(t, err)
	assert.Less(t, n3, n1)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name = ?`, TriggerName("meeting_recaps", "insert")).Scan(&have))
	assert.Zero(t, have)

	require.NoError(t, DropTriggers(ctx, d))
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name LIKE 'handback\_%' ESCAPE '\'`).Scan(&have))
	assert.Zero(t, have)
}

// A failed install (a table without a column its triggers read) leaves the
// old set, instead of a trigger that fails every later write to the table.
func TestAOHTriggersFailedInstallKeepsOldSet(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	n, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	// targets without project_id: its Where cannot resolve.
	_, err = d.Exec(`DROP TABLE targets`)
	require.NoError(t, err)
	_, err = d.Exec(`CREATE TABLE targets (id INTEGER PRIMARY KEY, title TEXT)`)
	require.NoError(t, err)
	_, err = InstallTriggers(ctx, d, RolePrimary)
	require.Error(t, err)
	var have int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name LIKE 'handback\_%' ESCAPE '\'`).Scan(&have))
	assert.Equal(t, n-3, have, "dropping targets took its own triggers; the rest stayed")
}

// Out-of-Where rows are not logged: a workbench target, a team automation.
func TestAOHTriggersHonourWhere(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	_, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	overrides["targets"]["project_id"] = 7
	t.Cleanup(func() { overrides["targets"]["project_id"] = nil })
	insertGeneric(t, d, "targets")
	assert.Zero(t, logCount(t, d, "targets", "upsert"))
}

func TestAOHHostColumnTablesHaveHost(t *testing.T) {
	d := db.OpenTestDB(t).DB
	for tbl := range hostColumnTables {
		found := false
		for _, c := range tableCols(t, d, tbl) {
			found = found || c.name == "host"
		}
		assert.True(t, found, tbl)
		// a run ledger is host-scoped; a table keyed by (host, origin_id)
		// (AOH migration v4) may be owner-edited too (targets, outputs)
		assert.True(t, Tables[tbl].Class == HostScoped || hostOrigin(Tables[tbl]), tbl)
	}
}

func TestFILES01_AOHJournalLogsNoRowText(t *testing.T) {
	// The triggers insert the key, op and account only: no column value
	// beyond the natural key reaches handback_log, and payload stays NULL.
	for _, s := range TriggerSQL(RolePrimary) {
		assert.NotContains(t, s, "payload", "a trigger writes row text into handback_log.payload")
	}
	ctx := context.Background()
	d := openLooseDB(t)
	_, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO custom_emojis (name, url, alias_for) VALUES ('acme', 'https://example.com/canary.png', 'canary-alias')`)
	require.NoError(t, err)
	var dump string
	require.NoError(t, d.QueryRow(`SELECT group_concat(tbl || op || nkey || COALESCE(payload, ''), '|') FROM handback_log`).Scan(&dump))
	assert.NotContains(t, dump, "canary")
}

// TestAOHTriggersLogAccount: the account a journal row logs, per kind of
// AccountRef — a purge deletes by it and Pack tags by it, so a wrong one
// ships an account's rows under another's key. A row that should name an
// account and does not logs UnresolvedSource (Pack keeps it back).
func TestAOHTriggersLogAccount(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	_, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-g", "account_id": 8})
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-ics", "account_id": nil})

	for _, tc := range []struct {
		name   string
		table  string
		cols   map[string]any
		source string
		id     any // int64 or nil
	}{
		{"ByKind gmail", "media_items", map[string]any{"parent_kind": "gmail", "gmail_account_id": 4, "slack_channel_id": nil}, "google", int64(4)},
		{"ByKind slack", "media_items", map[string]any{"parent_kind": "slack", "slack_channel_id": "3:C1"}, "slack", int64(3)},
		{"ByKind slack id without its account", "media_items", map[string]any{"parent_kind": "slack", "slack_channel_id": "C1"}, UnresolvedSource, nil},
		{"@source + IDColumn gmail", "history_backfill", map[string]any{"source_kind": "gmail", "account_id": 5}, "google", int64(5)},
		{"@source + IDColumn jira", "ideas_extraction_windows", map[string]any{"source": "jira", "account_id": 6, "window_key": "w"}, "jira", int64(6)},
		{"literal source + IDColumn", "jira_boards", map[string]any{"account_id": 7}, "jira", int64(7)},
		{"Slack table", "channels", map[string]any{"id": "2:C7"}, "slack", int64(2)},
		{"Slack table, id without its account", "channels", map[string]any{"id": "C8"}, UnresolvedSource, nil},
		{"inbox slack", "inbox_items", map[string]any{"trigger_type": "mention", "channel_id": "2:C9"}, "slack", int64(2)},
		{"inbox gmail", "inbox_items", map[string]any{"trigger_type": "email", "channel_id": "gmail:6:thread"}, "google", int64(6)},
		{"inbox imap", "inbox_items", map[string]any{"trigger_type": "email", "channel_id": "imap:9:1:INBOX"}, "imap", int64(9)},
		{"inbox briefing", "inbox_items", map[string]any{"trigger_type": "briefing_ready", "channel_id": "briefing"}, "", nil},
		{"inbox slack id without its account", "inbox_items", map[string]any{"trigger_type": "mention", "channel_id": "C9"}, UnresolvedSource, nil},
		{"inbox gmail without account", "inbox_items", map[string]any{"trigger_type": "email", "channel_id": "gmail:x:thread"}, UnresolvedSource, nil},
		{"calendar event of a Google calendar", "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-g"}, "google", int64(8)},
		{"calendar event of an ICS calendar", "calendar_events", map[string]any{"id": "e2", "calendar_id": "cal-ics"}, "", nil},
		{"calendar event of a missing calendar", "calendar_events", map[string]any{"id": "e3", "calendar_id": "cal-gone"}, UnresolvedSource, nil},
		{"learned rule channel", "inbox_learned_rules", map[string]any{"scope_key": "channel:3:C1"}, "slack", int64(3)},
		{"learned rule sender", "inbox_learned_rules", map[string]any{"scope_key": "sender:4:U1"}, "slack", int64(4)},
		{"learned rule pipeline-prefixed", "inbox_learned_rules", map[string]any{"scope_key": "digest:channel:5:C1"}, "slack", int64(5)},
		{"learned rule gmail", "inbox_learned_rules", map[string]any{"scope_key": "channel:gmail:6:thread"}, "google", int64(6)},
		{"learned rule mail sender", "inbox_learned_rules", map[string]any{"scope_key": "sender:bob@example.com"}, "", nil},
		{"learned rule slack id without its account", "inbox_learned_rules", map[string]any{"scope_key": "channel:C1"}, UnresolvedSource, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := d.Exec(fmt.Sprintf("DELETE FROM %s", quoteIdent(tc.table)))
			require.NoError(t, err)
			_, err = d.Exec(`DELETE FROM handback_log`)
			require.NoError(t, err)
			insertWith(t, d, tc.table, tc.cols)
			var src string
			var id sql.NullInt64
			require.NoError(t, d.QueryRow(`SELECT account_source, account_id FROM handback_log WHERE tbl = ? ORDER BY id DESC LIMIT 1`, tc.table).Scan(&src, &id))
			require.Equal(t, tc.source, src)
			if tc.id == nil {
				require.False(t, id.Valid, "account id %d", id.Int64)
			} else {
				require.Equal(t, tc.id, id.Int64)
			}
		})
	}
}

// An update that moves a row's natural key logs the old key too, so the
// peer drops the row under it: Pack finds the old key gone and ships its
// delete next to the new key's upsert.
func TestAOHTriggersUpdateMovingKeyLogsOldKey(t *testing.T) {
	d := journalDB(t)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('old', 'x')`)
	mustExec(t, d, `DELETE FROM handback_log`)
	mustExec(t, d, `UPDATE custom_emojis SET name = 'new' WHERE name = 'old'`)
	var keys []string
	rows, err := d.Query(`SELECT nkey FROM handback_log WHERE tbl = 'custom_emojis' ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		keys = append(keys, k)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{`["new"]`, `["old"]`}, keys)

	// An update keeping the key logs it once.
	mustExec(t, d, `DELETE FROM handback_log`)
	mustExec(t, d, `UPDATE custom_emojis SET url = 'y' WHERE name = 'new'`)
	assert.Equal(t, 1, logCount(t, d, "custom_emojis", "upsert"))

	mustExec(t, d, `DELETE FROM handback_log`)
	mustExec(t, d, `UPDATE custom_emojis SET name = 'newer' WHERE name = 'new'`)
	bs := pack(t, testWriter(d), 1)
	require.Len(t, bs, 1)
	require.Len(t, bs[0].Rows, 2)
	got := map[string]string{}
	for _, r := range bs[0].Rows {
		got[string(r.NKey)] = r.Op
	}
	assert.Equal(t, map[string]string{`["newer"]`: "upsert", `["new"]`: "delete"}, got)
}

// The purge capture trigger rides with the journal set: installed (once,
// on a reinstall too), uncounted, dropped by DropTriggers, and skipped
// without failing the install when its tables are missing.
func TestAOHPurgeCaptureTriggerLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	has := func() int {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name = ?`, PurgeCaptureTrigger).Scan(&n))
		return n
	}
	n, err := InstallTriggers(ctx, d, RoleAOH)
	require.NoError(t, err)
	require.Equal(t, 3*len(TriggeredTables(RoleAOH)), n, "not counted")
	_, err = InstallTriggers(ctx, d, RoleAOH)
	require.NoError(t, err)
	assert.Equal(t, 1, has())

	_, err = d.Exec(`INSERT INTO handback_account_map (account_key, account_source, account_id, generation, verified_at) VALUES ('google:alice@example.com', 'google', 1, 2, 'now')`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM handback_account_map`)
	require.NoError(t, err)
	var gen int
	require.NoError(t, d.QueryRow(`SELECT generation FROM handback_purge_pending WHERE account_key = 'google:alice@example.com'`).Scan(&gen))
	assert.Equal(t, 2, gen)

	require.NoError(t, DropTriggers(ctx, d))
	assert.Zero(t, has())

	_, err = d.Exec(`DROP TABLE handback_purge_pending`)
	require.NoError(t, err)
	_, err = InstallTriggers(ctx, d, RoleAOH)
	require.NoError(t, err, "a missing purge table never fails the journal install")
	assert.Zero(t, has())
	_, err = d.Exec(`DELETE FROM handback_account_map`)
	require.NoError(t, err, "the map stays writable")
}

// TestAOHProjectionTriggersLogWatermarkChanges: a shipped watermark moved
// after the seed is logged as the seed logs it (Task 33's gate found that
// only the seed did), a host-local column is not, an apply's own merge is
// not (no echo), and the triggers go with the journal's.
func TestAOHProjectionTriggersLogWatermarkChanges(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	n, err := InstallTriggers(ctx, d, RoleAOH)
	require.NoError(t, err)
	require.Equal(t, 3*len(TriggeredTables(RoleAOH)), n, "not counted")
	has := func() int {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name LIKE ? ESCAPE '\'`, `aoh\_projection\_%`).Scan(&n))
		return n
	}
	assert.Equal(t, len(Projections), has())

	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_id) VALUES (7, 'T1')`)
	assert.Zero(t, logCount(t, d, "workspace", "upsert"), "an insert carries no moved watermark")

	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100.5`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100.5`)
	mustExec(t, d, `UPDATE workspace SET synced_at = 'now', memory_last_extracted_ts = 9`)
	var nkey string
	var acct sql.NullInt64
	var src string
	require.NoError(t, d.QueryRow(`SELECT nkey, account_id, account_source FROM handback_log WHERE tbl = 'workspace'`).Scan(&nkey, &acct, &src))
	assert.Equal(t, "[]", nkey)
	assert.False(t, acct.Valid)
	assert.Empty(t, src)
	assert.Equal(t, 1, logCount(t, d, "workspace", "upsert"), "an unchanged value or a host-local column logs nothing")

	mustExec(t, d, `UPDATE slack_accounts SET search_last_date = '2026-12-01' WHERE id = 7`)
	require.NoError(t, d.QueryRow(`SELECT nkey, account_id, account_source FROM handback_log WHERE tbl = 'slack_accounts'`).Scan(&nkey, &acct, &src))
	assert.Equal(t, "[7]", nkey)
	assert.EqualValues(t, 7, acct.Int64)
	assert.Equal(t, "slack", src)

	mustExec(t, d, `INSERT INTO handback_applying (id) VALUES (1)`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 200`)
	mustExec(t, d, `DELETE FROM handback_applying`)
	assert.Equal(t, 1, logCount(t, d, "workspace", "upsert"), "an apply's merge is not logged back")

	require.NoError(t, DropTriggers(ctx, d))
	assert.Zero(t, has())
	_, err = InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	assert.Equal(t, len(Projections), has())
	require.NoError(t, Leave(ctx, d))
	assert.Zero(t, has())
}
