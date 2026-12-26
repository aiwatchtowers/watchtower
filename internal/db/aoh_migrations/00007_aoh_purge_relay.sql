-- +goose Up
-- Always-on hub (AOH) purge across hosts, Phase 1 plan Task 19 (spec §6.3
-- "The relay's copies of a purged account", decisions 51–52): a purge on a
-- linked host also removes the account's journal records from the relay.
-- Version 6 is Task 18's. Every statement is an idempotent CREATE of a new
-- table, so the drift repair can replay the file; it touches no table an
-- earlier version makes (which would stop that version's replay). The
-- trigger that fills handback_purge_pending is therefore not here: the
-- journal installs it with its own triggers (journal.InstallTriggers,
-- aoh_purge_capture), so a map table the drift repair recreated gets it
-- back at the runner's next start.

-- handback_purge_generation: the purge generation a key's next map row
-- starts from (accounts.Verify's floor), keyed like handback_account_seen
-- (source, HMAC of the key under the host secret; no plaintext key).
-- Written only by the purge runner (internal/aoh/purge): when it converts
-- a purge here, and when it handles the peer's purge record of a mapped
-- account; never lowered, never deleted.
CREATE TABLE IF NOT EXISTS handback_purge_generation (
    account_source TEXT NOT NULL,
    key_hash       TEXT NOT NULL,
    generation     INTEGER NOT NULL,
    PRIMARY KEY (account_source, key_hash)
) WITHOUT ROWID;

-- handback_purge_pending: an account whose map row a purge step deleted,
-- with its key and generation, one row per generation (a second purge of
-- the key before the runner's tick never hides the first one's tags),
-- until the purge runner's next tick turns it into opaque tags
-- (handback_purge_relay) and deletes it. The only row that holds a purged
-- account's key, until that tick. Writers: the aoh_purge_capture trigger
-- (inserts, in the purge step's own statement) and the purge runner
-- (deletes). accounts.Verify reads it for its generation floor.
CREATE TABLE IF NOT EXISTS handback_purge_pending (
    account_key    TEXT NOT NULL,
    account_source TEXT NOT NULL,
    generation     INTEGER NOT NULL,
    created_at     TEXT NOT NULL,
    PRIMARY KEY (account_key, generation)
) WITHOUT ROWID;

-- handback_map_rekey: a guard row accounts.Verify holds inside its write
-- transaction around its re-key delete (a row re-signed in as another
-- identity loses its old key): that delete is no purge and captures
-- nothing.
CREATE TABLE IF NOT EXISTS handback_map_rekey (
    one INTEGER PRIMARY KEY CHECK (one = 1)
);

-- handback_purge_relay: the relay-delete queue, opaque tags only (no key,
-- no account id). origin 'self': a purge here (one row per ring epoch's
-- acct_tag; the current epoch's row also saves the purge record
-- purge/<tag>/<self>, carrying id_tag under id_epoch and the purged
-- generation); 'peer': this host's
-- own tags of an account the peer's purge record named. record_saved: the
-- purge record is on the relay (or none is due); deleted: the relay
-- confirmed the delete-by-tag. Done rows are deleted, and a row past the
-- relay's 30-day retention (31 days) too, except a self row whose purge
-- record is not saved yet (the rotation request). Only writer: the purge
-- runner.
CREATE TABLE IF NOT EXISTS handback_purge_relay (
    tag          TEXT PRIMARY KEY,
    origin       TEXT NOT NULL CHECK (origin IN ('self', 'peer')),
    id_tag       TEXT NOT NULL DEFAULT '',
    id_epoch     INTEGER NOT NULL DEFAULT 0,
    generation   INTEGER NOT NULL DEFAULT 0,
    record_saved INTEGER NOT NULL DEFAULT 0 CHECK (record_saved IN (0, 1)),
    deleted      INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1)),
    created_at   TEXT NOT NULL
) WITHOUT ROWID;

-- handback_purge_peer: the peer's purge records (by name) this host
-- handled, so each is handled once; pruned after 31 days. Only writer: the
-- purge runner.
CREATE TABLE IF NOT EXISTS handback_purge_peer (
    name       TEXT PRIMARY KEY,
    handled_at TEXT NOT NULL
) WITHOUT ROWID;

-- +goose Down
DROP TABLE IF EXISTS handback_purge_peer;
DROP TABLE IF EXISTS handback_purge_relay;
DROP TABLE IF EXISTS handback_map_rekey;
DROP TABLE IF EXISTS handback_purge_pending;
DROP TABLE IF EXISTS handback_purge_generation;
