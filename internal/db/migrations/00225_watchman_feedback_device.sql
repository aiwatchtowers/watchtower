-- +goose Up
-- #2732 H3: the phone that judged a Watchman decision (its hub device id;
-- '' = the Mac's own journal). The Mac's courier types a phone's correction
-- into its live session only while that phone holds the typing grant.
-- Written with the judgement only (db.WatchmanItemFeedback's CAS), so the
-- first writer's device stands.
ALTER TABLE watchman_items ADD COLUMN feedback_device TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE watchman_items DROP COLUMN feedback_device;
