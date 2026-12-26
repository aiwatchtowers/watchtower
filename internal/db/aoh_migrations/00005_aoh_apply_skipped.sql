-- +goose Up
-- Always-on hub (AOH) apply, Phase 1 plan Task 14 (spec §6.3). Additive
-- and idempotent like versions 1 and 3, and it names no table an earlier
-- version makes, so the schema-drift repair can replay it.

-- handback_apply_skipped: a peer's row Apply did not write, kept countable:
-- a row the database refused ('row_error': a constraint it breaks, detail
-- the error), a row whose NOT NULL parent never came after a resend
-- ('orphan'), an owner recipe that waits for Task 21's local recipe file
-- ('task21'). One row per (writer_host, baseline_id, seq, tbl, nkey,
-- reason): a seq applies once (handback_applied), so it is written once.
-- account_source/account_id: the row's local account when it names one, so
-- an account purge takes these rows too.
CREATE TABLE IF NOT EXISTS handback_apply_skipped (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    writer_host    TEXT NOT NULL,
    baseline_id    TEXT NOT NULL,
    seq            INTEGER NOT NULL,
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    reason         TEXT NOT NULL CHECK (reason IN ('row_error', 'orphan', 'task21')),
    detail         TEXT NOT NULL DEFAULT '',
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_handback_apply_skipped_account ON handback_apply_skipped(account_source, account_id);
-- Apply looks a parent up by (tbl, nkey, reason) for each child of a skipped row.
CREATE INDEX IF NOT EXISTS idx_handback_apply_skipped_key ON handback_apply_skipped(tbl, nkey, reason);

-- handback_ship_saving: a seq of this host's own that Ship started saving
-- and has not marked shipped. Ship inserts it, in its own transaction,
-- before the seq's first save, and deletes it in the transaction that
-- marks the seq; a crash in between leaves it. While one names a seq still
-- unmarked in handback_batches, Apply merges no owner-state row
-- (WaitShipPending): that seq's changes may already carry a relay order
-- the peer compared against.
CREATE TABLE IF NOT EXISTS handback_ship_saving (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    PRIMARY KEY (baseline_id, seq)
);

-- handback_ship_replace: a record (seq, tag) of an unshipped seq that may
-- already be on the relay (a handback_ship_saving row names the seq) and
-- lost rows to a fence void since: the next Ship overwrites it with the
-- rows left instead of keeping the first copy. Inserted with the void,
-- deleted when Ship marks the seq.
CREATE TABLE IF NOT EXISTS handback_ship_replace (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    tag         TEXT NOT NULL,
    PRIMARY KEY (baseline_id, seq, tag)
);

-- handback_account_stall: a workspace account key (spec §5.1) a peer's
-- batch names that has no local account here (handback_account_map), or
-- "unkeyed:<source>:<writer id>" for an account the writer shipped no key
-- for: the batch waits (WaitUnmappedAccount) and the account shows as
-- stalled (accounts.StalledAccounts) until it is signed in and verified.
-- Written by Apply (upsert, on the wait), deleted by Apply when the
-- writer's next seq applies and by accounts.Verify for the key it maps. No
-- local account id: an unmapped account has none, so no purge step.
CREATE TABLE IF NOT EXISTS handback_account_stall (
    account_key    TEXT PRIMARY KEY,
    account_source TEXT NOT NULL,
    writer_host    TEXT NOT NULL,
    first_seen_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    last_seen_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- handback_batch_directory: the account directory of a packed seq
-- (journal.BatchAccount JSON: source, writer id, account key or gone), as
-- Pack's read snapshot saw the keys. Ship sends it (filtered to the
-- accounts the record's rows name) and never reads a key again, so a key
-- moved or unmapped between Pack and Ship cannot wedge Ship, and rows
-- packed under one key never go out under another. Writers: Pack inserts
-- it with the seq (handback_batches) in one write transaction; Prune
-- deletes it with the seq. No row for a seq whose rows name no account.
CREATE TABLE IF NOT EXISTS handback_batch_directory (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    accounts    TEXT NOT NULL,
    PRIMARY KEY (baseline_id, seq)
);

-- handback_account_seen: every account key this host ever mapped
-- (handback_account_map), as (source, HMAC-SHA256 of the key under this
-- host's secret, handback_host_secret) only: no local
-- account id, no plaintext key, so nothing in it is attributable to an
-- account a purge removed (PURGE-02 keeps no row of it). Apply reads it
-- (accounts.Mapper.Resolve): a key with no map row but a hash here was
-- mapped once and its account went (purged, or the key moved to another
-- row), so a peer's rows naming it are dropped (journal.AccountGone),
-- not waited on forever; a key never seen is unmapped and waits. Only
-- writer: accounts.Verify (inserts the key it maps). Never deleted: a
-- re-login maps the key again, and the map row wins over this table.
CREATE TABLE IF NOT EXISTS handback_account_seen (
    account_source TEXT NOT NULL,
    key_hash       TEXT NOT NULL,
    PRIMARY KEY (account_source, key_hash)
) WITHOUT ROWID;

-- handback_host_secret: this host's random secret (32 bytes) keying the
-- hashes in handback_account_seen, so a hash cannot be matched against a
-- guessed key (an email) without this database, and two hosts never store
-- the same value for one key. One row, never journalled (HostLocal), never
-- rotated (a new secret would orphan every seen hash). Only writer:
-- accounts.Verify creates it on its first map (INSERT OR IGNORE in its
-- write transaction, so two racing Verifies keep the first); Resolve only
-- reads it (none yet: nothing was seen).
CREATE TABLE IF NOT EXISTS handback_host_secret (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    secret BLOB NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS handback_host_secret;
DROP TABLE IF EXISTS handback_account_seen;
DROP TABLE IF EXISTS handback_batch_directory;
DROP TABLE IF EXISTS handback_account_stall;
DROP TABLE IF EXISTS handback_ship_replace;
DROP TABLE IF EXISTS handback_ship_saving;
DROP TABLE IF EXISTS handback_apply_skipped;
