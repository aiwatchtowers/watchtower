-- +goose Up
-- Always-on hub (AOH) journal shipping, Phase 1 plan Task 13 (spec §6.3).
-- Additive and idempotent like version 1, and it names no table version 1
-- makes, so the schema-drift repair can still replay version 1
-- (replayableMigrations).

-- handback_ship_state: per baseline, the highest batch seq ever packed
-- (reserved_seq — never reused, even when every row behind it is gone) and
-- the highest seq whose records were all saved (shipped_seq).
CREATE TABLE IF NOT EXISTS handback_ship_state (
    baseline_id  TEXT PRIMARY KEY,
    reserved_seq INTEGER NOT NULL DEFAULT 0,
    shipped_seq  INTEGER NOT NULL DEFAULT 0
);

-- handback_batches: a packed seq, immutable once written. tags is the JSON
-- list of its records, fixed at pack time: each ships, empty if its rows are
-- withheld later. shipped = 1 once every record was saved.
CREATE TABLE IF NOT EXISTS handback_batches (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    epoch       INTEGER NOT NULL,
    host        TEXT NOT NULL,
    tags        TEXT NOT NULL,
    shipped     INTEGER NOT NULL DEFAULT 0 CHECK (shipped IN (0, 1)),
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (baseline_id, seq)
);

-- handback_batch_rows: the rows of a packed seq exactly as they ship (row,
-- the JSON of one journal row), with what a re-check before each save needs:
-- the journal rows behind it (log_ids), the logged key, the account (a purge
-- deletes by account_source/account_id), whether a lost lease withholds it
-- (fenced) and the newest change behind it (written_at). A row is only ever
-- deleted from a seq, never added.
CREATE TABLE IF NOT EXISTS handback_batch_rows (
    baseline_id    TEXT NOT NULL,
    seq            INTEGER NOT NULL,
    ord            INTEGER NOT NULL,
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    acct_tag       TEXT NOT NULL,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    fenced         INTEGER NOT NULL DEFAULT 0 CHECK (fenced IN (0, 1)),
    written_at     TEXT NOT NULL,
    log_ids        TEXT NOT NULL,
    row            TEXT NOT NULL,
    PRIMARY KEY (baseline_id, seq, ord)
);
CREATE INDEX IF NOT EXISTS idx_handback_batch_rows_account ON handback_batch_rows(account_source, account_id);

-- handback_skipped: a journalled change that never ships, kept countable: a
-- row too large for one record ('oversize', bytes = its encoded size), a key
-- changed after a lost lease ('fenced_void'), a row whose account cannot be
-- read ('unresolved_account': one row per key while it waits, log_id the
-- latest log row and checked_at the time Pack last read it, cleared when it
-- ships), a delete of such a row,
-- which never ships ('unresolved_delete_dropped'). 'unresolved_account' is
-- one row per key; 'fenced_void' and 'unresolved_delete_dropped' one per key
-- and occurrence (the void's cut-off, the dropped delete's latest log id).
CREATE TABLE IF NOT EXISTS handback_skipped (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    reason         TEXT NOT NULL CHECK (reason IN ('oversize', 'fenced_void', 'unresolved_account', 'unresolved_delete_dropped')),
    bytes          INTEGER NOT NULL DEFAULT 0,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    log_id         INTEGER NOT NULL DEFAULT 0,
    occurrence     TEXT NOT NULL DEFAULT '',
    checked_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_handback_skipped_account ON handback_skipped(account_source, account_id);
CREATE INDEX IF NOT EXISTS idx_handback_skipped_key ON handback_skipped(tbl, nkey, reason);

-- +goose Down
DROP TABLE IF EXISTS handback_skipped;
DROP TABLE IF EXISTS handback_batch_rows;
DROP TABLE IF EXISTS handback_batches;
DROP TABLE IF EXISTS handback_ship_state;
