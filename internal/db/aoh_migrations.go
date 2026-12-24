package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/pressly/goose/v3"
)

// The always-on hub's own goose run (AOH Phase 1 plan Task 7, P13 (c)): the
// SQL files in aoh_migrations/ and the Go migrations in aoh_run_columns.go,
// aoh_host_origin.go and aoh_action_origin.go, numbered from 1, recorded in
// their own version table. Main's run (goose_db_version) never sees these versions, so
// an upstream migration added after an AOH one is neither refused as out of
// order nor given the same number. migrate runs this right after main's Up,
// under the same gooseMu and <db>.migrate.lock.

// aohVersionTable is the AOH run's goose version table.
const aohVersionTable = "aoh_goose_db_version"

//go:embed aoh_migrations/*.sql
var aohMigrationsRoot embed.FS

// aohMigrationsFS is the AOH run's migration files at their root, as a goose
// Provider reads them. A variable so a test can give it another directory.
var aohMigrationsFS = mustSub(aohMigrationsRoot, "aoh_migrations")

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(fmt.Sprintf("aoh migrations: %v", err))
	}
	return sub
}

// aohProvider is a goose Provider over the AOH files and version table. It
// never touches goose's global state (main's run) nor its global Go
// migration registry (00125 is main's).
func (db *DB) aohProvider() (*goose.Provider, error) {
	p, err := goose.NewProvider(goose.DialectSQLite3, db.DB, aohMigrationsFS,
		goose.WithTableName(aohVersionTable),
		goose.WithDisableGlobalRegistry(true),
		goose.WithGoMigrations(aohRunColumnsMigration(), aohHostOriginMigration(), aohActionOriginMigration()))
	if err != nil {
		return nil, fmt.Errorf("loading aoh migrations: %w", err)
	}
	return p, nil
}

// migrateAOH applies the pending AOH migrations. Each runs in its own
// transaction; a crash mid-way leaves the earlier ones recorded and the next
// Open applies the rest. Both are tolerant (IF NOT EXISTS, version 2 adds a
// column only when absent and only to a table that exists), so a drifted
// file still opens.
func (db *DB) migrateAOH(ctx context.Context) error {
	p, err := db.aohProvider()
	if err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("aoh migrations: %w", err)
	}
	return nil
}

// aohDownAll rolls the AOH run back to nothing. Anything that takes main
// below the AOH run (test hooks, test helpers) calls it first: a main Down
// that rebuilds or drops an AOH-altered table would otherwise strip the AOH
// columns while aoh_goose_db_version still claims them, and the next migrate
// would not re-add them.
func (db *DB) aohDownAll(ctx context.Context) error {
	p, err := db.aohProvider()
	if err != nil {
		return err
	}
	if _, err := p.DownTo(ctx, 0); err != nil {
		return fmt.Errorf("rolling the aoh run back: %w", err)
	}
	return nil
}

// aohMigrationVersions is the version of every AOH migration in this binary,
// read once from the embedded directory (as embeddedMigrationVersions is).
var aohMigrationVersions = sync.OnceValues(aohMigrationVersionsUncached)

func aohMigrationVersionsUncached() ([]int64, error) {
	migs, err := loadAOHMigrations()
	if err != nil {
		return nil, err
	}
	out := make([]int64, len(migs))
	for i, m := range migs {
		out[i] = m.version
	}
	return out, nil
}

// aohCurrent reports, by reads only, whether the file records every AOH
// migration of this binary as applied in aoh_goose_db_version. A file
// without that table (new, or current for main but never through the AOH
// run, e.g. a crash between the two runs) is not current and not an error.
func (db *DB) aohCurrent() (bool, error) {
	want, err := aohMigrationVersions()
	if err != nil {
		return false, err
	}
	var hasTable bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, aohVersionTable).Scan(&hasTable); err != nil {
		return false, fmt.Errorf("looking up %s: %w", aohVersionTable, err)
	}
	if !hasTable {
		return len(want) == 0, nil
	}
	rows, err := db.Query(`SELECT version_id FROM ` + aohVersionTable + ` WHERE is_applied = 1`)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", aohVersionTable, err)
	}
	defer rows.Close()
	applied := map[int64]bool{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return false, fmt.Errorf("reading %s: %w", aohVersionTable, err)
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("reading %s: %w", aohVersionTable, err)
	}
	for _, v := range want {
		if !applied[v] {
			return false, nil
		}
	}
	return true, nil
}

// loadAOHMigrations reads the AOH run's files for the schema-drift check, in
// version order, so a table the AOH run creates has a known creator. Their
// file names carry the directory: an AOH file never shadows a main one of
// the same number.
func loadAOHMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(aohMigrationsFS, ".")
	if err != nil {
		return nil, fmt.Errorf("reading aoh migrations: %w", err)
	}
	var out []migration
	for _, e := range entries {
		if path.Ext(e.Name()) != ".sql" {
			continue
		}
		prefix, _, _ := strings.Cut(e.Name(), "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("aoh migration %s has no version prefix: %w", e.Name(), err)
		}
		raw, err := fs.ReadFile(aohMigrationsFS, e.Name())
		if err != nil {
			return nil, fmt.Errorf("reading aoh migration %s: %w", e.Name(), err)
		}
		rawUp, _, _ := strings.Cut(string(raw), "-- +goose Down")
		up := lineCommentRe.ReplaceAllString(rawUp, "")
		out = append(out, migration{
			file:    "aoh_migrations/" + e.Name(),
			version: version,
			up:      up,
			creates: createdTables(up),
			blocks:  strings.Contains(rawUp, "+goose StatementBegin"),
			aoh:     true,
		})
	}
	for _, g := range []struct {
		file    string
		version int64
		up      string
	}{
		{aohRunColumnsFile, aohRunColumnsVersion, aohRunColumnsSQL()},
		{aohHostOriginFile, aohHostOriginVersion, aohHostOriginSQL()},
		{aohActionOriginFile, aohActionOriginVersion, aohActionOriginSQL()},
	} {
		out = append(out, migration{
			file:    g.file,
			version: g.version,
			up:      g.up,
			blocks:  true, // a Go migration: never replayed
			aoh:     true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}
