package db

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// aohTables are the tables the AOH run's first migration creates.
// aohShipVersion is the newest AOH version (00010_aoh_owner_presses.sql, #3277; 9 is the agent action origin).
const aohShipVersion = 10

var aohTables = []string{"handback_log", "handback_applying", "handback_applied", "handback_account_map", "handback_row_order"}

func requireAOHTables(t *testing.T, d *DB) {
	t.Helper()
	for _, name := range aohTables {
		var n int
		require.NoError(t, d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n))
		require.Equal(t, 1, n, "table %s", name)
	}
	for _, tc := range []struct{ table, column string }{
		{"pipeline_runs", "host"}, {"pipeline_runs", "origin_id"},
		{"automation_runs", "host"}, {"automation_runs", "origin_id"},
		{"llm_calls", "host"},
		{"targets", "host"}, {"targets", "origin_id"},
		{"automation_outputs", "host"}, {"automation_outputs", "origin_id"},
		{"pipeline_steps", "host"}, {"pipeline_steps", "origin_id"},
		{"agent_actions", "host"}, {"agent_actions", "origin_id"},
	} {
		var n int
		require.NoError(t, d.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, tc.table, tc.column).Scan(&n))
		require.Equal(t, 1, n, "%s.%s", tc.table, tc.column)
	}
}

// newestMainVersion is the newest version of main's own run in this binary.
func newestMainVersion(t *testing.T) int64 {
	t.Helper()
	migs, err := loadMigrations()
	require.NoError(t, err)
	newest := int64(-1)
	for _, m := range migs {
		if !m.aoh {
			newest = max(newest, m.version)
		}
	}
	require.Positive(t, newest)
	return newest
}

// TestAOHMigrationOrderWithUpstream: an upstream migration that lands after
// the AOH run's (a later public merge) applies on a file both runs already
// migrated — no out-of-order refusal, the AOH run stays current, and the
// file shows no schema drift.
func TestAOHMigrationOrderWithUpstream(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := Open(dbPath)
	require.NoError(t, err)
	defer d.Close()
	requireAOHTables(t, d)

	later := newestMainVersion(t) + 1
	upstream := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	require.NoError(t, err)
	for _, e := range entries {
		raw, err := fs.ReadFile(migrationsFS, path.Join("migrations", e.Name()))
		require.NoError(t, err)
		upstream[path.Join("migrations", e.Name())] = &fstest.MapFile{Data: raw}
	}
	upstream[path.Join("migrations", fmt.Sprintf("%05d_upstream_later.sql", later))] = &fstest.MapFile{Data: []byte(
		"-- +goose Up\nCREATE TABLE upstream_later (id INTEGER PRIMARY KEY);\n-- +goose Down\nDROP TABLE upstream_later;\n")}

	func() {
		gooseMu.Lock()
		defer gooseMu.Unlock()
		goose.SetBaseFS(upstream)
		defer goose.SetBaseFS(migrationsFS)
		require.NoError(t, goose.Up(d.DB, "migrations"))
	}()

	v, err := goose.GetDBVersion(d.DB)
	require.NoError(t, err)
	require.Equal(t, later, v)
	require.NoError(t, d.migrateAOH(context.Background()), "the AOH run after an upstream migration")
	current, err := d.aohCurrent()
	require.NoError(t, err)
	require.True(t, current)
	var aohVersion int64
	require.NoError(t, d.QueryRow(`SELECT max(version_id) FROM aoh_goose_db_version`).Scan(&aohVersion))
	require.Equal(t, int64(aohShipVersion), aohVersion, "main's run never writes the AOH version table")
	// (CheckSchemaDrift is moot here: the file is past this binary's main
	// run, so it returns early; missingTables is the real check.)
	missing, err := d.missingTables()
	require.NoError(t, err)
	require.Empty(t, missing)
}

// TestAOHMigrationsLeaveMainReadersAlone: after both runs, every reader of
// goose_db_version (goose.GetDBVersion, migratedPastBinary; the diagnostics
// schema line has its own test) sees main's newest version, never an AOH one.
func TestAOHMigrationsLeaveMainReadersAlone(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()

	want := newestMainVersion(t)
	v, err := goose.GetDBVersion(d.DB)
	require.NoError(t, err)
	require.Equal(t, want, v)

	migs, err := loadMigrations()
	require.NoError(t, err)
	past, err := d.migratedPastBinary(migs)
	require.NoError(t, err)
	require.False(t, past)
	require.True(t, d.schemaCurrent())

	// A creator is known for every AOH table, under the AOH directory.
	creators := map[string]string{}
	for _, m := range migs {
		for _, name := range m.creates {
			creators[name] = m.file
		}
	}
	for _, name := range aohTables {
		require.Equal(t, "aoh_migrations/00001_aoh_journal.sql", creators[name], name)
	}
}

// TestAOHMigrationResumesAfterCrashBetweenRuns: a process that died after
// main's Up and before the AOH Up leaves main current and the AOH run
// pending. The file is then not current, so the next Open takes the migrate
// lock (it waits while another process holds it) and applies the AOH run.
func TestAOHMigrationResumesAfterCrashBetweenRuns(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := Open(dbPath)
	require.NoError(t, err)
	p, err := d.aohProvider()
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 0)
	require.NoError(t, err)
	_, err = d.Exec(`DROP TABLE aoh_goose_db_version`)
	require.NoError(t, err)
	current, err := d.schemaCurrentErr()
	require.NoError(t, err)
	require.False(t, current, "main current, AOH pending: not current")
	require.NoError(t, d.Close())

	holdMigrateLock(t, dbPath)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		d, err := Open(dbPath)
		if d != nil {
			_ = d.Close()
		}
		require.ErrorIs(t, err, ErrMigrationInProgress, "the AOH run waits for the migrate lock")
		require.GreaterOrEqual(t, time.Since(start), migrateLockWait)
	})
}

// TestAOHMigrationResumesAfterCrashBetweenRunsApplies: the same crash, with
// the lock free: Open applies the AOH run and the file is current.
func TestAOHMigrationResumesAfterCrashBetweenRunsApplies(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := Open(dbPath)
	require.NoError(t, err)
	p, err := d.aohProvider()
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 0)
	require.NoError(t, err)
	_, err = d.Exec(`DROP TABLE aoh_goose_db_version`)
	require.NoError(t, err)
	require.NoError(t, d.Close())

	d, err = Open(dbPath)
	require.NoError(t, err)
	defer d.Close()
	requireAOHTables(t, d)
	require.True(t, d.schemaCurrent())
}

// aohMainBaseline is main's newest version when the AOH run's first
// migration was written: main's migrations up to it run before any AOH one
// on every file. A later main migration runs after the AOH run on an
// existing file but before it on a new one.
const aohMainBaseline = 212

// TestAOHAlteredTablesNotRebuiltUpstream: a main migration newer than the
// AOH baseline that rebuilds or drops a table the AOH run altered would drop
// the AOH columns on every existing file (its copy names only main's
// columns and their values) while a new file keeps them. Re-adding the
// columns afterwards brings back empty ones: every peer row would turn local.
// Such a migration must carry the AOH columns through its rebuild (its
// copy keeps host/origin_id, with their indexes) and then move the
// baseline. It also flags a main
// migration that takes an AOH name (a handback_* table, an AOH column or
// index), which would fail the AOH run's CREATE/ALTER on every file.
// A Go migration shows only the tables it declares (goMigrationTouches), not
// its statements, so any that touches an altered table must be named here
// with the test that proves it carries the AOH columns.
func TestAOHAlteredTablesNotRebuiltUpstream(t *testing.T) {
	migs, err := loadMigrations()
	require.NoError(t, err)
	alterRe := regexp.MustCompile(`(?i)ALTER\s+TABLE\s+"?([A-Za-z_][A-Za-z0-9_]*)"?\s+ADD`)
	altered := map[string]bool{}
	for _, m := range migs {
		if m.aoh {
			for _, sm := range alterRe.FindAllStringSubmatch(m.up, -1) {
				altered[sm[1]] = true
			}
		}
	}
	require.ElementsMatch(t, []string{"agent_actions", "automation_outputs", "automation_runs", "llm_calls", "pipeline_runs", "pipeline_steps", "targets"}, slices.Collect(maps.Keys(altered)))
	aohNames := aohOwnedNamesRe()
	carriesAOH := map[int64]bool{
		250: true, // TestAOHTriggersSurviveAutomationRunsRebuild and the TestMigration00250 tests
	}
	for _, m := range migs {
		if m.aoh || m.version <= aohMainBaseline {
			continue
		}
		for _, name := range goMigrationTouches[m.version] {
			require.False(t, altered[name] && !carriesAOH[m.version],
				"Go migration %s touches %s, which the AOH run altered: prove it carries the AOH columns, then name it in carriesAOH", m.file, name)
		}
		require.False(t, aohNames.MatchString(m.up), "main migration %s uses a name the AOH run owns: %v", m.file, aohNames.FindString(m.up))
		for name := range altered {
			rebuild := regexp.MustCompile(`(?i)(DROP\s+TABLE\s+(IF\s+EXISTS\s+)?"?` + name + `"?\b|ALTER\s+TABLE\s+"?` + name + `"?\s+RENAME\s+TO|RENAME\s+TO\s+"?` + name + `"?\b)`)
			require.False(t, rebuild.MatchString(m.up),
				"main migration %s rebuilds %s, which the AOH run altered: write a tolerant AOH migration re-adding its AOH columns", m.file, name)
		}
	}
}

// aohOwnedNamesRe matches a statement that takes a name the AOH run owns:
// a handback_* table, an AOH index, or one of the AOH columns added to its
// table (ADD or ADD COLUMN).
func aohOwnedNamesRe() *regexp.Regexp {
	alts := []string{`\bhandback_[a-z_]+\b`, `\bidx_handback_log_[a-z_]+\b`, `\bowner_actions\b`}
	for _, ix := range slices.Concat(aohRunIndexes, aohHostOriginIndexes, aohActionOriginIndexes) {
		alts = append(alts, `\b`+ix.name+`\b`)
	}
	for _, c := range slices.Concat(aohRunColumns, aohHostOriginColumns, aohActionOriginColumns) {
		alts = append(alts, `ALTER\s+TABLE\s+"?`+c.table+`"?\s+ADD\s+(COLUMN\s+)?"?`+c.column+`\b`)
	}
	return regexp.MustCompile(`(?i)(` + strings.Join(alts, "|") + `)`)
}

func TestAOHOwnedNamesRe(t *testing.T) {
	re := aohOwnedNamesRe()
	for _, hit := range []string{
		"ALTER TABLE llm_calls ADD host TEXT",
		"alter table pipeline_runs add column origin_id INTEGER",
		`ALTER TABLE "automation_runs" ADD COLUMN "host" TEXT`,
		"CREATE TABLE handback_extra (id INTEGER)",
		"CREATE INDEX idx_automation_runs_host_origin ON automation_runs(id)",
	} {
		require.True(t, re.MatchString(hit), hit)
	}
	for _, miss := range []string{
		"ALTER TABLE email_accounts ADD COLUMN host TEXT",
		"ALTER TABLE llm_calls ADD COLUMN hostname TEXT",
		"ALTER TABLE pipeline_runs ADD COLUMN origin TEXT",
	} {
		require.False(t, re.MatchString(miss), miss)
	}
}

// TestAOHMigrationToleratesDrift: a file whose main run is recorded but which
// lost a table the AOH run alters (schema drift) still opens and records the
// whole AOH run — the journal tables are made, so a purge's AOH steps work —
// and a repair from schema.sql (the table back with its AOH columns) opens
// again without a duplicate-column failure.
func TestAOHMigrationToleratesDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, aohDownAll(d.DB))
	_, err = d.Exec(`DROP TABLE llm_calls`)
	require.NoError(t, err)
	require.NoError(t, d.Close())

	d, err = Open(path)
	require.NoError(t, err, "a missing AOH prerequisite must not fail Open")
	current, err := d.aohCurrent()
	require.NoError(t, err)
	require.True(t, current)
	for _, name := range aohTables {
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name), name)
	}
	require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM pragma_table_info('pipeline_runs') WHERE name = 'host'`))
	_, err = d.Exec(`INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) VALUES ('t', 'upsert', 'k', 7, 'slack')`)
	require.NoError(t, err)
	steps, err := d.PurgeSteps("slack", 7)
	require.NoError(t, err)
	for _, st := range steps {
		if st.Table == "handback_log" {
			_, err := d.RunPurgeStep(context.Background(), st, 500)
			require.NoError(t, err)
		}
	}
	require.Zero(t, countWhere(t, d, `SELECT count(*) FROM handback_log`))

	// The repair: llm_calls from schema.sql, which already has host.
	stmt := regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS llm_calls \(.*?\n\);`).FindString(Schema)
	require.NotEmpty(t, stmt)
	_, err = d.Exec(stmt)
	require.NoError(t, err)
	require.NoError(t, d.Close())
	d, err = Open(path)
	require.NoError(t, err, "reopen after the repair")
	defer d.Close()
	require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM pragma_table_info('llm_calls') WHERE name = 'host'`))

	// Version 2 pending over a table that already has an AOH column (a
	// repair made while it was pending) adds only what is absent.
	p, err := d.aohProvider()
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 1)
	require.NoError(t, err)
	_, err = d.Exec(`ALTER TABLE llm_calls ADD COLUMN host TEXT NOT NULL DEFAULT ''`)
	require.NoError(t, err)
	require.NoError(t, d.migrateAOH(context.Background()))
	current, err = d.aohCurrent()
	require.NoError(t, err)
	require.True(t, current)
	require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM pragma_table_info('pipeline_runs') WHERE name = 'origin_id'`))

	// Version 3 pending over a shipping table a repair from schema.sql
	// already made (with a row in it): it applies and keeps the row.
	_, err = p.DownTo(context.Background(), 2)
	require.NoError(t, err)
	stmt = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS handback_batches \(.*?\n\);`).FindString(Schema)
	require.NotEmpty(t, stmt)
	_, err = d.Exec(stmt)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO handback_batches (baseline_id, seq, epoch, host, tags) VALUES ('b', 1, 1, 'h', '[]')`)
	require.NoError(t, err)
	require.NoError(t, d.migrateAOH(context.Background()))
	current, err = d.aohCurrent()
	require.NoError(t, err)
	require.True(t, current)
	require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM handback_batches`))
	require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM sqlite_master WHERE name = 'handback_ship_state'`))

	// Version 4 pending over a table a repair already gave its host column
	// (targets from schema.sql): it adds only what is absent.
	_, err = p.DownTo(context.Background(), 3)
	require.NoError(t, err)
	_, err = d.Exec(`ALTER TABLE targets ADD COLUMN host TEXT NOT NULL DEFAULT ''`)
	require.NoError(t, err)
	require.NoError(t, d.migrateAOH(context.Background()))
	current, err = d.aohCurrent()
	require.NoError(t, err)
	require.True(t, current)
	for _, table := range []string{"targets", "automation_outputs", "pipeline_steps"} {
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM pragma_table_info(?) WHERE name = 'origin_id'`, table), table)
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, "idx_"+table+"_host_origin"), table)
	}
}

// TestAOHJournalTablesRepairable: a workspace whose AOH run is recorded but
// which lost a journal table (handback_applying, handback_account_map, v10's
// owner_presses) gets it back from the schema-drift repair — no later AOH
// migration may touch a table version 1 or 10 makes, or replayableMigrations
// stops replaying that version.
func TestAOHJournalTablesRepairable(t *testing.T) {
	migs, err := loadMigrations()
	require.NoError(t, err)
	replayable := replayableMigrations(migs)
	require.Contains(t, replayable, "aoh_migrations/00001_aoh_journal.sql")
	require.Contains(t, replayable, "aoh_migrations/00010_aoh_owner_presses.sql")

	path := filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	_, err = d.Exec(`DROP TABLE handback_applying; DROP TABLE handback_account_map; DROP TABLE owner_presses`)
	require.NoError(t, err)
	require.NoError(t, d.CheckSchemaDrift())
	defer d.Close()
	for _, name := range []string{"idx_owner_presses_press", "idx_owner_presses_origin", "idx_owner_presses_at"} {
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name), name)
	}
	for _, name := range []string{"handback_applying", "handback_account_map", "owner_presses"} {
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name), name)
	}
}

// TestAOHActionOriginSurvivesRestart (version 9): a file opened before the
// migration keeps its agent actions as local rows (no backfill), a restart
// finds the file current, and a version 9 left pending (the host closed
// between a repair that already added host and the version record) adds
// only what is absent on the next Open and keeps the rows.
func TestAOHActionOriginSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	p, err := d.aohProvider()
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), aohActionOriginVersion-1)
	require.NoError(t, err)
	require.Zero(t, countWhere(t, d, `SELECT count(*) FROM pragma_table_info('agent_actions') WHERE name = 'origin_id'`), "down removes the columns")
	_, err = d.Exec(`INSERT INTO agent_actions (id, tool, args_json) VALUES (7, 'create_target', '{}')`)
	require.NoError(t, err)
	_, err = d.Exec(`ALTER TABLE agent_actions ADD COLUMN host TEXT NOT NULL DEFAULT ''`) // a repair made while 9 was pending
	require.NoError(t, err)
	require.NoError(t, d.Close())

	for range 2 { // the migration's Open, then a plain restart
		d, err = Open(path)
		require.NoError(t, err)
		current, err := d.aohCurrent()
		require.NoError(t, err)
		require.True(t, current)
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM pragma_table_info('agent_actions') WHERE name = 'origin_id'`))
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_agent_actions_host_origin'`))
		require.Equal(t, 1, countWhere(t, d, `SELECT count(*) FROM agent_actions WHERE id = 7 AND host = '' AND origin_id IS NULL`), "an existing row becomes local")
		require.NoError(t, d.Close())
	}
}
