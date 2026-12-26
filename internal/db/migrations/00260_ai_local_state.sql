-- +goose Up
-- Work kept for the local model ("On This Mac Only", spec
-- 2026-12-24-local-only-raw-data-design.md). One row per kind, AI call tag and
-- item:
--   waiting: the local model was unavailable; at = the earliest time it waited.
--   failing: the item itself failed; attempts counts the failures, at = the
--            last one. attempts 0: a recap or chapters tried without a
--            failure that counts (the local model ran out of time).
--   skipped: the third failure turned the failing row into this one, and the
--            pipelines pass the item by; at = the time of the skip. The
--            item's waiting row goes with it. A recap or chapters get one try
--            of the local model and three timeouts of the cloud model;
--            attempts 0 = too long, 1 = failed, 3 = no answer in time.
-- A success deletes the item's waiting and failing rows. Failing and skipped
-- rows are pruned 30 days after at; waiting rows never by age, they are a work
-- queue.
--
-- reason and reason_at belong to waiting rows: why the last call did not run
-- (the code of a localonly.Reason) and when that was, in UTC with milliseconds.
-- at is the earliest wait and does not say which call was the last. '' = not
-- noted, or the last call reached the model.
--
-- The table holds ids, codes and counts, never text of messages.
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
    reason    TEXT NOT NULL DEFAULT '',
    reason_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (kind, tag, item)
);

-- +goose Down
DROP TABLE IF EXISTS ai_local_state;
