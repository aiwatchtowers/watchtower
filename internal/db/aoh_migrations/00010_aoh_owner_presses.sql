-- +goose Up
-- Always-on hub (AOH) shared press key (#3277, spec
-- 2026-12-22-shared-press-key-design.md §3.1). CREATE only and idempotent
-- like versions 1, 3, 5 and 6, and it names no table an earlier version
-- makes, so the schema-drift repair can replay it.

-- owner_presses: each host's record of the phone Inbox presses its tower
-- took, keyed by the press id the phone mints once per tap and sends with
-- every delivery of it, so a press rerouted to the other host (a not_holder
-- resend, a Retry) is answered from the record instead of applied twice.
-- Journalled HostScoped, keyed by (host, origin_id): a host's own rows carry
-- host '' and origin_id NULL; a peer's row carries the peer's host id and
-- its id there. A host-scoped row ships with or without the writer lease and
-- is never voided, so a record written under the lease still reaches the
-- peer after the lease is gone. Writers: the tower ledger (callWrite,
-- Ctx.Write, runOnce) writes this host's rows (insert, or upsert from
-- 'void'; begun -> done, begun -> void); the journal's Apply upserts the
-- peer's rows; the tower's prune deletes rows of both hosts older than the
-- hub ledger window under the no-echo marker. UNIQUE (host, press_id) keeps
-- one row per press per host.
CREATE TABLE IF NOT EXISTS owner_presses (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    host        TEXT NOT NULL DEFAULT '',
    origin_id   INTEGER,
    press_id    TEXT NOT NULL,
    command     TEXT NOT NULL,
    target      TEXT NOT NULL,
    verb        TEXT NOT NULL,
    state       TEXT NOT NULL CHECK (state IN ('begun','done','void')),
    result_json TEXT NOT NULL DEFAULT '',
    request_id  TEXT NOT NULL,
    at          TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_owner_presses_press ON owner_presses(host, press_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_owner_presses_origin ON owner_presses(host, origin_id);
CREATE INDEX IF NOT EXISTS idx_owner_presses_at ON owner_presses(at);

-- +goose Down
DROP TABLE IF EXISTS owner_presses;
