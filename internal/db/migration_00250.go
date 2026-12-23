package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/pressly/goose/v3"
)

// Migration 00250 (automation start form, #2683; spec
// docs/superpowers/specs/2026-12-08-automation-hotkeys-and-start-form-design.md §2):
//
//  1. automation_runs.input_json: the values one manual run was started with
//     (a JSON object, NULL = no values were given).
//  2. automation_runs.error_kind gains 'input' (a run whose values are missing
//     or no longer fit the form ends failed before its script starts).
//  3. idx_automation_runs_queued_trigger gains AND input_json IS NULL: a run
//     with input is never coalesced, a run without input still coalesces only
//     with another queued run without input.
//
// automations.inputs_json is 00251, an ordinary SQL migration.
//
// SQLite cannot change a CHECK or an index predicate in place, so
// automation_runs is rebuilt with every row, its id and its AUTOINCREMENT
// high-water mark (sqlite_sequence carry). It is a Go migration, as 00125
// is, because the rebuild must be tolerant of the always-on hub's run
// (aoh_migrations.go): on a file the AOH run already migrated, automation_runs
// carries AOH version 2's host/origin_id columns, their unique index and the
// journal triggers, which a plain SQL copy could neither name on a new file
// (main's run goes first there, so the columns do not exist yet) nor drop on
// an existing one (aoh_goose_db_version would still claim them, and every
// shipped row would turn local — TestAOHAlteredTablesNotRebuiltUpstream).
// So the copy names the columns the table has, the AOH columns are kept when
// present (in the order a new file gets them, after input_json), and every
// other index and trigger on automation_runs is recreated verbatim.
//
// It is the parent of ON DELETE CASCADE / SET NULL children (steps, replay
// log, outputs, owner asks, terminal sessions, rerun_of), so foreign keys are
// OFF around the dance on one connection: the DROP must fire no cascade. The
// pragma cannot change inside a transaction, so it stays outside the one
// BEGIN IMMEDIATE transaction that makes the rebuild one unit.
//
// Rerun-safe: should the process die after COMMIT but before goose records
// this version, the next open runs it again over the already rebuilt table —
// the copy names the columns present, so it works.
func init() {
	goose.AddNamedMigrationNoTxContext("00250_automation_inputs.go", up00250, down00250)
}

// automationRunsBaseCols00250 are automation_runs' columns before 00250, as
// 00150 and 00188 left them, with their definitions.
var automationRunsBaseCols00250 = []struct{ name, def string }{
	{"id", "INTEGER PRIMARY KEY AUTOINCREMENT"},
	{"automation_id", "INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE"},
	{"trigger", "TEXT NOT NULL CHECK (trigger IN ('schedule','catch_up','button','event','manual','dry_run','reply','sync'))"},
	{"scheduled_for", "TEXT"},
	{"event_cycle", "TEXT"},
	{"event_json", "TEXT NOT NULL DEFAULT ''"},
	{"rerun_of", "INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL"},
	{"status", "TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','waiting','succeeded','failed','budget_exceeded','timed_out','cancelled','expired'))"},
	{"waiting_reason", "TEXT NOT NULL DEFAULT '' CHECK (waiting_reason IN ('','approval','ask','session','app'))"},
	{"recipe_hash", "TEXT NOT NULL DEFAULT ''"},
	{"recipe_snapshot", "TEXT NOT NULL DEFAULT ''"},
	{"budget_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"budget_minutes", "INTEGER NOT NULL DEFAULT 0"},
	{"input_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"output_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"tokens_estimated", "INTEGER NOT NULL DEFAULT 0"},
	{"reported_cost_usd", "REAL"},
	{"active_ms", "INTEGER NOT NULL DEFAULT 0"},
	{"error", "TEXT NOT NULL DEFAULT ''"},
	{"error_kind", "TEXT NOT NULL DEFAULT '' CHECK (error_kind IN (%s))"},
	{"summary", "TEXT NOT NULL DEFAULT ''"},
	{"queued_at", "TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))"},
	{"started_at", "TEXT"},
	{"finished_at", "TEXT"},
	{"resume_pending", "INTEGER NOT NULL DEFAULT 0 CHECK (resume_pending IN (0, 1))"},
	{"not_resumable", "INTEGER NOT NULL DEFAULT 0 CHECK (not_resumable IN (0, 1))"},
	{"random_seed", "INTEGER NOT NULL DEFAULT 0"},
	{"live_slack", "INTEGER NOT NULL DEFAULT 0"},
}

const errorKinds00250 = `'','script','permission','budget','daily_cap','timeout','interrupted','not_runnable','expired','cancelled','backend'`

// aohRunCols00250 are AOH version 2's automation_runs columns (aohRunColumns),
// kept when present.
var aohRunCols00250 = []struct{ name, def string }{
	{"host", "TEXT NOT NULL DEFAULT ''"},
	{"origin_id", "INTEGER"},
}

// ownObjects00250 are the indexes and the trigger 00250 (and its Down)
// writes itself; any other index or trigger on automation_runs is carried
// verbatim.
var ownObjects00250 = []string{
	"idx_automation_runs_automation_status",
	"idx_automation_runs_status_queued",
	"idx_automation_runs_event_cycle",
	"idx_automation_runs_queued_trigger",
	"idx_automation_runs_rerun_of",
	"idx_automation_runs_started_at",
	"automation_runs_replay_cleanup",
}

func up00250(ctx context.Context, db *sql.DB) error {
	return rebuildAutomationRuns00250(ctx, db, true)
}

// down00250 keeps every row; first the rows are made to fit the old
// constraints: an input failure reads as not_runnable, and of the queued
// runs of one (automation, trigger) other than reply runs only the oldest
// stays queued (the old index allows one, whatever its input), the others
// end cancelled. input_json is dropped.
func down00250(ctx context.Context, db *sql.DB) error {
	return rebuildAutomationRuns00250(ctx, db, false)
}

func rebuildAutomationRuns00250(ctx context.Context, db *sql.DB, up bool) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migration 00250: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("migration 00250: foreign keys off: %w", err)
	}
	defer func() {
		if _, ferr := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`); ferr != nil && err == nil {
			err = fmt.Errorf("migration 00250: foreign keys on: %w", ferr)
		}
	}()
	// The hub's journal triggers on the child tables name automation_runs in
	// their bodies. A plain RENAME checks every trigger while that table is
	// gone and fails; the legacy one leaves them, and they resolve again once
	// the new table carries the name.
	if _, err := conn.ExecContext(ctx, `PRAGMA legacy_alter_table = ON`); err != nil {
		return fmt.Errorf("migration 00250: legacy alter table on: %w", err)
	}
	defer func() {
		if _, lerr := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA legacy_alter_table = OFF`); lerr != nil && err == nil {
			err = fmt.Errorf("migration 00250: legacy alter table off: %w", lerr)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate)
	if err != nil {
		return fmt.Errorf("migration 00250: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	stmts, err := rebuildStatements00250(ctx, tx, up)
	if err != nil {
		return err
	}
	if err := execAll(ctx, tx, stmts...); err != nil {
		return fmt.Errorf("migration 00250: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration 00250: commit: %w", err)
	}
	return nil
}

// rebuildStatements00250 reads automation_runs' columns and its other
// indexes and triggers, and returns the rebuild for Up (up) or Down.
func rebuildStatements00250(ctx context.Context, tx *sql.Tx, up bool) ([]string, error) {
	have := map[string]bool{}
	names, err := queryStrings00250(ctx, tx, `SELECT name FROM pragma_table_info('automation_runs')`)
	if err != nil {
		return nil, fmt.Errorf("migration 00250: reading automation_runs columns: %w", err)
	}
	for _, n := range names {
		have[n] = true
	}
	if have["host"] != have["origin_id"] {
		return nil, fmt.Errorf("migration 00250: automation_runs has only one of host/origin_id")
	}

	kinds := errorKinds00250
	if up {
		kinds += `,'input'`
	}
	var defs, newCols []string
	for _, c := range automationRunsBaseCols00250 {
		def := c.def
		if c.name == "error_kind" {
			def = fmt.Sprintf(def, kinds)
		}
		defs = append(defs, "    "+c.name+" "+def)
		newCols = append(newCols, c.name)
	}
	if up {
		defs = append(defs, "    input_json TEXT")
		newCols = append(newCols, "input_json")
	}
	if have["host"] {
		for _, c := range aohRunCols00250 {
			defs = append(defs, "    "+c.name+" "+c.def)
			newCols = append(newCols, c.name)
		}
	}
	known := map[string]bool{"input_json": true}
	for _, c := range newCols {
		known[c] = true
	}
	for c := range have {
		if !known[c] {
			return nil, fmt.Errorf("migration 00250: automation_runs has an unknown column %q; refusing to drop it", c)
		}
	}
	var copyCols []string
	for _, c := range newCols {
		if have[c] {
			copyCols = append(copyCols, c)
		}
	}

	// Every other index and trigger on automation_runs (the AOH unique index,
	// the journal triggers) is recreated verbatim after the rename.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ownObjects00250)), ",")
	args := make([]any, len(ownObjects00250))
	for i, n := range ownObjects00250 {
		args[i] = n
	}
	// Only "?" placeholders are joined in; every value is a bound arg.
	carried, err := queryStrings00250(ctx, tx, `SELECT sql FROM sqlite_master
		WHERE tbl_name = 'automation_runs' AND type IN ('index','trigger') AND sql IS NOT NULL
		AND name NOT IN (`+placeholders+`) ORDER BY type, name`, args...)
	if err != nil {
		return nil, fmt.Errorf("migration 00250: reading automation_runs objects: %w", err)
	}

	var stmts []string
	if !up {
		stmts = append(stmts,
			`UPDATE automation_runs SET error_kind = 'not_runnable' WHERE error_kind = 'input'`,
			`UPDATE automation_runs
SET status = 'cancelled', error_kind = 'cancelled', finished_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
WHERE id IN (
    SELECT id FROM (
        SELECT id, ROW_NUMBER() OVER (PARTITION BY automation_id, trigger ORDER BY queued_at, id) AS n
        FROM automation_runs
        WHERE status = 'queued' AND trigger <> 'reply'
    ) WHERE n > 1
)`)
	}
	queuedPred := `WHERE status = 'queued' AND trigger <> 'reply'`
	if up {
		queuedPred += ` AND input_json IS NULL`
	}
	cols := strings.Join(copyCols, ", ")
	stmts = append(stmts,
		"CREATE TABLE automation_runs_rebuild (\n"+strings.Join(defs, ",\n")+"\n)",
		`INSERT INTO automation_runs_rebuild (`+cols+`) SELECT `+cols+` FROM automation_runs`,
		`DELETE FROM sqlite_sequence WHERE name = 'automation_runs_rebuild'`,
		`INSERT INTO sqlite_sequence (name, seq) SELECT 'automation_runs_rebuild', seq FROM sqlite_sequence WHERE name = 'automation_runs'`,
		`DROP TABLE automation_runs`,
		`ALTER TABLE automation_runs_rebuild RENAME TO automation_runs`,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_automation_status ON automation_runs(automation_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_status_queued ON automation_runs(status, queued_at)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_event_cycle ON automation_runs(automation_id, event_cycle)
    WHERE event_cycle IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_queued_trigger ON automation_runs(automation_id, trigger)
    `+queuedPred,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_rerun_of ON automation_runs(rerun_of)`,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_started_at ON automation_runs(started_at)`,
		`CREATE TRIGGER IF NOT EXISTS automation_runs_replay_cleanup AFTER UPDATE OF status ON automation_runs
WHEN NEW.status NOT IN ('queued','running','waiting')
BEGIN
    DELETE FROM automation_run_replay WHERE run_id = NEW.id;
    UPDATE automation_runs SET resume_pending = 0 WHERE id = NEW.id AND resume_pending = 1;
END`,
	)
	return append(stmts, carried...), nil
}

// queryStrings00250 returns the one text column a query selects.
func queryStrings00250(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
