-- +goose Up
-- Always-on hub (AOH) journal, spec §6.3 / §10a, Phase 1 plan Task 7. This
-- directory is the AOH's own goose run (P13 (c)): its versions live in
-- aoh_goose_db_version and it runs right after main's run under the same
-- migrate lock, so an upstream migration never shares a number with it.
-- Additive and idempotent (CREATE ... IF NOT EXISTS): goose runs it in one
-- transaction, and a drift repair from schema.sql that already made a table
-- does not fail it. The run-ledger columns are version 2
-- (aoh_run_columns.go).

-- handback_log: one row per change of a journalled table, written by the
-- journal triggers (Task 13). account_id/account_source name the local
-- account the row belongs to ('' = none); baseline_id and shipped_seq are set
-- when the row ships in a batch; payload is NULL until set aside (Task 17).
CREATE TABLE IF NOT EXISTS handback_log (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    tbl            TEXT NOT NULL,
    op             TEXT NOT NULL CHECK (op IN ('upsert','delete')),
    nkey           TEXT NOT NULL,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    baseline_id    TEXT NOT NULL DEFAULT '',
    shipped_seq    INTEGER,
    payload        TEXT,
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_handback_log_shipped_seq ON handback_log(shipped_seq);
CREATE INDEX IF NOT EXISTS idx_handback_log_account ON handback_log(account_source, account_id);
-- A key's latest unpacked log row (Pack) and its late rows (Ship's void check).
CREATE INDEX IF NOT EXISTS idx_handback_log_key ON handback_log(tbl, nkey, id);

-- handback_applying: the no-echo marker. A row exists only inside an apply
-- transaction, so the journal triggers skip the rows an apply writes.
CREATE TABLE IF NOT EXISTS handback_applying (
    id INTEGER PRIMARY KEY CHECK (id = 1)
);

-- handback_applied: the last batch seq applied per writer host and baseline.
CREATE TABLE IF NOT EXISTS handback_applied (
    writer_host TEXT NOT NULL,
    baseline_id TEXT NOT NULL,
    applied_seq INTEGER NOT NULL,
    PRIMARY KEY (writer_host, baseline_id)
);

-- handback_account_map: the peer's account key → this host's account row.
CREATE TABLE IF NOT EXISTS handback_account_map (
    account_key    TEXT PRIMARY KEY,
    account_source TEXT NOT NULL,
    account_id     INTEGER NOT NULL,
    generation     INTEGER NOT NULL DEFAULT 1,
    verified_at    TEXT NOT NULL
);

-- handback_row_order: the relay order (zone_seq, pos) of the change each
-- journal-owner row last took, for the later-in-relay-order merge (P17 (a)).
CREATE TABLE IF NOT EXISTS handback_row_order (
    tbl      TEXT NOT NULL,
    nkey     TEXT NOT NULL,
    zone_seq INTEGER NOT NULL,
    pos      INTEGER NOT NULL,
    PRIMARY KEY (tbl, nkey)
);

-- +goose Down
DROP TABLE IF EXISTS handback_row_order;
DROP TABLE IF EXISTS handback_account_map;
DROP TABLE IF EXISTS handback_applied;
DROP TABLE IF EXISTS handback_applying;
DROP TABLE IF EXISTS handback_log;
