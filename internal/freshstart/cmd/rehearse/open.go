package main

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
)

// readWait is how long a read waits for a lock. Nothing else opens the copy.
const readWait = 5 * time.Second

// schemaVersion is the newest migration of the copy.
func schemaVersion(ctx context.Context, d *db.DB) (int64, error) {
	var v int64
	err := d.QueryRowContext(ctx, `SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&v)
	return v, at("reading the schema version", err)
}

// readOnly runs f on a handle that cannot write.
func (r *rehearsal) readOnly(f func(*db.DB) error) error {
	d, err := db.OpenReadOnly(r.dbPath, readWait)
	if err != nil {
		return at("opening the copy to read", err)
	}
	return errors.Join(f(d), at("closing the copy", d.Close()))
}

// readMigrated is readOnly for a step that needs the tables of the fresh start.
func (r *rehearsal) readMigrated(ctx context.Context, f func(*db.DB) error) error {
	return r.readOnly(func(d *db.DB) error {
		if _, err := migratedVersion(ctx, d); err != nil {
			return err
		}
		return f(d)
	})
}

// migratedVersion is the schema version of a copy that has been migrated.
func migratedVersion(ctx context.Context, d *db.DB) (int64, error) {
	ok, err := d.HasColumns("inbox_fresh_seen", "ref")
	if err != nil {
		return 0, at("reading the schema", err)
	}
	if !ok {
		return 0, said("the copy is not migrated: run migrate first")
	}
	return schemaVersion(ctx, d)
}

// writeMigrated runs f on the handle the daemon opens. That open migrates,
// which must not happen inside a measured step: it is refused before, and an
// open that changed the version all the same is a failure.
func (r *rehearsal) writeMigrated(ctx context.Context, f func(*db.DB) error) error {
	var before int64
	if err := r.readOnly(func(d *db.DB) (err error) {
		before, err = migratedVersion(ctx, d)
		return err
	}); err != nil {
		return err
	}
	d, err := db.Open(r.dbPath)
	if err != nil {
		return at("opening the copy", err)
	}
	after, err := schemaVersion(ctx, d)
	if err == nil && after != before {
		err = said("the copy was not fully migrated: clone it again, run migrate, then this step")
	}
	if err == nil {
		err = f(d)
	}
	return errors.Join(err, at("closing the copy", d.Close()))
}

// probe opens the copy and reads its schema, nothing else.
func (r *rehearsal) probe(ctx context.Context) error {
	return r.readOnly(func(d *db.DB) error {
		var objects int
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&objects); err != nil {
			return at("reading the schema", err)
		}
		version, err := schemaVersion(ctx, d)
		if err != nil {
			return err
		}
		r.printf("encrypted: %t", d.Keyed())
		r.printf("schema objects: %d", objects)
		r.printf("schema version: %d", version)
		return nil
	})
}

// migrate opens the copy as the product does, which migrates it.
func (r *rehearsal) migrate(ctx context.Context) error {
	var before int64
	if err := r.readOnly(func(d *db.DB) (err error) {
		before, err = schemaVersion(ctx, d)
		return err
	}); err != nil {
		return err
	}
	start := time.Now()
	d, err := db.Open(r.dbPath)
	took := time.Since(start)
	if err != nil {
		r.printf("schema version before: %d", before)
		r.printf("took: %d ms", took.Milliseconds())
		return at("migrating", err)
	}
	after, err := schemaVersion(ctx, d)
	if err == nil {
		r.printf("schema version before: %d", before)
		r.printf("schema version after: %d", after)
		r.printf("took: %d ms", took.Milliseconds())
		// Open only logs a table that is missing.
		err = at("comparing the tables with the schema", d.CheckSchemaDrift())
	}
	return errors.Join(err, at("closing the copy", d.Close()))
}

// journalOn installs the triggers a Mac linked to an always-on host has, as
// cmd/aoh_runner.go does.
func (r *rehearsal) journalOn(ctx context.Context) error {
	return r.writeMigrated(ctx, func(d *db.DB) error {
		n, err := journal.InstallTriggers(ctx, d.DB, journal.RolePrimary)
		if err != nil {
			return at("installing the journal", err)
		}
		all := len(journal.TriggerSQL(journal.RolePrimary))
		r.printf("journal triggers: %d of %d", n, all)
		if n != all { // a table the journal logs is missing; the product only logs that
			return said("the journal is not whole")
		}
		return nil
	})
}
