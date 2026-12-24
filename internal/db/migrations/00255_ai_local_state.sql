-- +goose Up
-- Work kept for the local model ("On This Mac Only", spec
-- 2026-12-24-local-only-raw-data-design.md). One row per kind, AI call tag and
-- item:
--   waiting: the local model was unavailable; at = the earliest time it waited.
--   failing: the item itself failed; attempts counts the failures.
--   skipped: the third failure turned the failing row into this one, and the
--            pipelines pass the item by; at = the time of the skip. Deleted
--            after 30 days. The only kind pruned by age.
-- A success deletes the item's waiting and failing rows.
--
-- The table holds ids and counts, never text of messages.
--
-- item is an id its pipeline chooses ('' = the whole tag), so there is no
-- account column and the purge guard cannot see the table: a pipeline that puts
-- an account's id into item must also delete its rows when that account is
-- purged (db.PurgeSteps, PURGE-02).
CREATE TABLE ai_local_state (
    kind     TEXT NOT NULL CHECK (kind IN ('waiting', 'failing', 'skipped')),
    tag      TEXT NOT NULL,
    item     TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    at       TEXT NOT NULL,
    PRIMARY KEY (kind, tag, item)
);

-- +goose Down
DROP TABLE IF EXISTS ai_local_state;
