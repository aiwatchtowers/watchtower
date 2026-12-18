package db

import (
	"database/sql"
	"fmt"

	"watchtower/internal/db/lockmetrics"
)

// legacySchemaTip is the last PRAGMA user_version written by the legacy
// migration engine. The goose baseline (00001_init.sql) squashes the legacy
// schema at exactly this version, so only a DB at the tip may be baselined
// as goose v1; anything else must first be migrated by the previous release.
const legacySchemaTip = 73

// beforeUpgradeBegin runs once the transition is due, right before its write
// transaction begins, with the transition's handle; a variable so a test
// can see the handle's busy timeout and release a lock it holds only once
// the transition is about to wait for it.
var beforeUpgradeBegin = func(*sql.DB) {}

// RunSchemaUpgrade is the one-shot transition from the legacy migration
// engine (PRAGMA user_version + manual switch in migrate()) to goose.
//
// It opens dbPath directly (no schema-version checks during Open) and:
//
//   - returns nil immediately if the DB has already been transitioned
//     (goose_db_version table exists) — fully idempotent
//   - returns nil if PRAGMA user_version == 0 (fresh DB, goose handles it)
//   - errors if PRAGMA user_version != legacySchemaTip — a DB stranded on an
//     older legacy version must be migrated by the previous release first
//   - otherwise creates goose_db_version and marks the baseline as applied
//
// PRAGMA user_version is preserved on the legacy value: the Swift Desktop
// app uses it as a "is the schema usable" guard (requires >= 3) and
// resetting it would lock the Desktop out of an otherwise-fine database.
//
// Caller is responsible for invoking this once per startup before any
// db.Open() call when config.DB.SchemaFormat < CurrentSchemaFormat.
func RunSchemaUpgrade(dbPath string) error {
	// Open's DSN shape plus its busy_timeout as a per-connection pragma:
	// without the timeout the transition tx fails at once with SQLITE_BUSY
	// whenever another process (the daemon, the Desktop) holds the write
	// lock; BEGIN IMMEDIATE makes the tx take that lock before its re-check
	// read, so the read sees what a concurrent upgrader committed.
	// It never creates a key: an absent file opens as before.
	key, err := keyFor(dbPath, false)
	if err != nil {
		return fmt.Errorf("opening db for schema upgrade: %w", err)
	}
	raw := sql.OpenDB(metricsConnector(sqliteDSN(dbPath, fmt.Sprintf("%s&_busy_timeout=%d", immediateTxDSN, busyTimeoutMS)), dbPath, key))
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	// Only an open that worked points the lock-metrics sink at its file.
	if err := raw.Ping(); err != nil {
		return fmt.Errorf("opening db for schema upgrade: %w", err)
	}
	lockmetrics.Configure(dbPath)

	var hasGoose int
	if err := raw.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='goose_db_version')`,
	).Scan(&hasGoose); err != nil {
		return fmt.Errorf("checking goose_db_version: %w", err)
	}
	if hasGoose == 1 {
		return nil
	}

	var userVersion int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil {
		return fmt.Errorf("reading user_version: %w", err)
	}
	if userVersion == 0 {
		return nil
	}
	if userVersion != legacySchemaTip {
		return fmt.Errorf(
			"database is at legacy schema version %d, but this release can only take over from version %d: run the previous release binary once to bring the database up to version %d, then retry",
			userVersion, legacySchemaTip, legacySchemaTip)
	}

	beforeUpgradeBegin(raw)
	tx, err := raw.Begin()
	if err != nil {
		return fmt.Errorf("beginning transition tx: %w", err)
	}
	defer tx.Rollback()

	// Re-check under the write lock: with busy_timeout a second process
	// running this same transition waits for the first instead of failing,
	// and must then find the table the first one created and stop here.
	if err := tx.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='goose_db_version')`,
	).Scan(&hasGoose); err != nil {
		return fmt.Errorf("re-checking goose_db_version: %w", err)
	}
	if hasGoose == 1 {
		return nil
	}

	if _, err := tx.Exec(`CREATE TABLE goose_db_version (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		version_id  INTEGER NOT NULL,
		is_applied  INTEGER NOT NULL,
		tstamp      TIMESTAMP DEFAULT (datetime('now'))
	)`); err != nil {
		return fmt.Errorf("creating goose_db_version: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1)`); err != nil {
		return fmt.Errorf("seeding goose_db_version baseline: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (1, 1)`); err != nil {
		return fmt.Errorf("marking baseline applied: %w", err)
	}
	// Note: PRAGMA user_version is NOT reset — Swift Desktop uses it as a
	// schema-version sanity check (requires >= 3) and zeroing it locks
	// the desktop out. Goose tracks state in goose_db_version instead.
	return tx.Commit()
}
