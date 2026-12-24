-- +goose Up
-- Always-on hub (AOH) owner actions, Phase 1 plan Task 18 (spec P4 (a),
-- §6.5). Additive and idempotent like versions 1, 3 and 5, and it names no
-- table an earlier version makes, so the schema-drift repair can replay it.

-- owner_actions: the holder's ledger of the owner actions it applied (the
-- inserts a host without the writer lease sent as act/<sender>/<n> records
-- in the peer zone). Journalled (JournalOwner): a row ships in the same
-- batch as the row the action inserted, so the sender learns the result id
-- and a new holder, whose takeover gate waits for the old holder's batches,
-- never applies a shipped action again. Writers: the holder's runner
-- (actions.Applier) inserts one row per action, in the transaction that
-- applies it; the journal's Apply inserts the peer's rows. Two rows for
-- one (sender, n) only come from two holders applying it (a lease that
-- moved before the first holder shipped): the relay order merges them.
-- result_id is the inserted row's id (0 when refused); refusal says why
-- the holder did not apply it ('' when applied).
CREATE TABLE IF NOT EXISTS owner_actions (
    sender     TEXT NOT NULL,
    n          INTEGER NOT NULL,
    kind       TEXT NOT NULL,
    result_id  INTEGER NOT NULL DEFAULT 0,
    refusal    TEXT NOT NULL DEFAULT '',
    applied_by TEXT NOT NULL,
    applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (sender, n)
);

-- handback_action_outbox: this host's owner actions: n is the action's
-- number (act/<self>/<n>, never reused: AUTOINCREMENT), kind and payload
-- what the holder applies, local what only this host keeps (a chat idea's
-- conversation and message, which never leave it), saved whether the act
-- record is in the zone (saved_at when it was last put: an unanswered one
-- is put again before the relay's retention drops it), done with done_at,
-- result_id and refusal the holder's
-- answer (its owner_actions row, copied once it is here and the local part
-- ran). Never journalled (HostLocal). Writers: db.Submit*Tx inserts (in
-- the caller's write); the runner marks saved (its sender) and done (its
-- cleaner, in the transaction that runs the local part), and deletes rows
-- done a month ago.
CREATE TABLE IF NOT EXISTS handback_action_outbox (
    n          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL,
    payload    TEXT NOT NULL,
    local      TEXT NOT NULL DEFAULT '',
    saved      INTEGER NOT NULL DEFAULT 0,
    saved_at   TEXT NOT NULL DEFAULT '',
    done       INTEGER NOT NULL DEFAULT 0,
    done_at    TEXT NOT NULL DEFAULT '',
    result_id  INTEGER NOT NULL DEFAULT 0,
    refusal    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- +goose Down
DROP TABLE IF EXISTS handback_action_outbox;
DROP TABLE IF EXISTS owner_actions;
