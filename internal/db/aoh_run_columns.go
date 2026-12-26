package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/pressly/goose/v3"
)

// AOH version 2: the host-scoped run ledgers (P16 (a), P18 (a)). host = the
// writer host's id ('' = this host's own row), origin_id = the row's id on
// its writer host; (host, origin_id) is unique, and local rows have
// origin_id NULL, which SQLite never counts as equal. llm_calls are keyed by
// call_id already; host names the writer host.
//
// A Go migration, as 00125 is in main's run, because it must be tolerant: it
// adds a column only when absent and touches only tables that exist. A file
// whose main schema lost one of these tables (drift) still opens and records
// the version — CheckSchemaDrift reports the table, and its repair from
// schema.sql brings the table back with these columns already in it.

const aohRunColumnsVersion = 2

// aohRunColumnsFile names version 2 in the drift check's migration list.
const aohRunColumnsFile = "aoh_migrations/00002_aoh_run_columns.go"

type aohColumn struct{ table, column, decl string }

type aohIndex struct{ table, name, sql string }

var aohRunColumns = []aohColumn{
	{"pipeline_runs", "host", "TEXT NOT NULL DEFAULT ''"},
	{"pipeline_runs", "origin_id", "INTEGER"},
	{"automation_runs", "host", "TEXT NOT NULL DEFAULT ''"},
	{"automation_runs", "origin_id", "INTEGER"},
	{"llm_calls", "host", "TEXT NOT NULL DEFAULT ''"},
}

var aohRunIndexes = []aohIndex{
	{"pipeline_runs", "idx_pipeline_runs_host_origin", "CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_runs_host_origin ON pipeline_runs(host, origin_id)"},
	{"automation_runs", "idx_automation_runs_host_origin", "CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_host_origin ON automation_runs(host, origin_id)"},
}

// aohRunColumnsSQL is version 2's effect written as SQL, for the drift check
// (laterMigrationTouches: the main migrations creating these tables are not
// replayable) and for TestAOHAlteredTablesNotRebuiltUpstream.
func aohRunColumnsSQL() string { return aohColumnsSQL(aohRunColumns, aohRunIndexes) }

// aohColumnsSQL writes a tolerant AOH column migration's effect as SQL.
func aohColumnsSQL(cols []aohColumn, idx []aohIndex) string {
	var b strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&b, "ALTER TABLE %s ADD COLUMN %s %s;\n", c.table, c.column, c.decl)
	}
	for _, ix := range idx {
		b.WriteString(ix.sql + ";\n")
	}
	return b.String()
}

func aohRunColumnsMigration() *goose.Migration {
	return aohColumnsMigration(aohRunColumnsVersion, aohRunColumns, aohRunIndexes)
}

// aohColumnsMigration is a tolerant Go migration adding cols, then idx, each
// only when absent and only to a table that exists; its Down drops them.
func aohColumnsMigration(version int64, cols []aohColumn, idx []aohIndex) *goose.Migration {
	return goose.NewGoMigration(version,
		&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error { return aohColumnsUp(ctx, tx, cols, idx) }},
		&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error { return aohColumnsDown(ctx, tx, cols, idx) }})
}

func aohColumnsUp(ctx context.Context, tx *sql.Tx, cols []aohColumn, idx []aohIndex) error {
	for _, c := range cols {
		exists, has, err := aohColumnState(ctx, tx, c.table, c.column)
		if err != nil {
			return err
		}
		if !exists || has {
			continue
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.column, c.decl)); err != nil {
			return fmt.Errorf("adding %s.%s: %w", c.table, c.column, err)
		}
	}
	for _, ix := range idx {
		exists, _, err := aohColumnState(ctx, tx, ix.table, "")
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, err := tx.ExecContext(ctx, ix.sql); err != nil {
			return fmt.Errorf("creating %s: %w", ix.name, err)
		}
	}
	return nil
}

func aohColumnsDown(ctx context.Context, tx *sql.Tx, cols []aohColumn, idx []aohIndex) error {
	for _, ix := range idx {
		if _, err := tx.ExecContext(ctx, "DROP INDEX IF EXISTS "+ix.name); err != nil {
			return fmt.Errorf("dropping %s: %w", ix.name, err)
		}
	}
	for i := len(cols) - 1; i >= 0; i-- {
		c := cols[i]
		_, has, err := aohColumnState(ctx, tx, c.table, c.column)
		if err != nil {
			return err
		}
		if !has {
			continue
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", c.table, c.column)); err != nil {
			return fmt.Errorf("dropping %s.%s: %w", c.table, c.column, err)
		}
	}
	return nil
}

// aohColumnState reports whether table exists and, when column is not
// empty, whether it has that column.
func aohColumnState(ctx context.Context, tx *sql.Tx, table, column string) (exists, has bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, false, fmt.Errorf("reading %s columns: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		exists = true
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, false, fmt.Errorf("reading %s columns: %w", table, err)
		}
		if column != "" && strings.EqualFold(name, column) {
			has = true
		}
	}
	return exists, has, rows.Err()
}
