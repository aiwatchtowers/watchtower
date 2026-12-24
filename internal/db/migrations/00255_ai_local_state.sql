-- +goose Up
-- Work kept for the local model ("On This Mac Only", spec
-- 2026-12-24-local-only-raw-data-design.md). One row per kind, AI call tag and
-- item:
--   waiting: the local model was unavailable; at = the earliest time it waited.
--   failing: the item itself failed; attempts counts the failures, at = the
--            last one.
--   skipped: the third failure turned the failing row into this one, and the
--            pipelines pass the item by; at = the time of the skip. The
--            item's waiting row goes with it. An item that cannot fit the
--            model is skipped at once, with attempts 0.
-- A success deletes the item's waiting and failing rows. Failing and skipped
-- rows are pruned 30 days after at; waiting rows never by age, they are a work
-- queue.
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
