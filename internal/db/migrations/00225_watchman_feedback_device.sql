-- +goose Up
-- #2732 H3: the phone that judged a Watchman decision (its hub device id;
-- '' = the Mac's own journal). The Mac's courier types a phone's correction
-- into its live session only while that phone holds the typing grant.
-- Written with the judgement only (db.WatchmanItemFeedback's CAS), so the
-- first writer's device stands.
ALTER TABLE watchman_items ADD COLUMN feedback_device TEXT NOT NULL DEFAULT '';
-- #2732 H7: why the Mac's courier did not send a phone's correction ('' =
-- not tried, or sent). The Mac writes it alone, only while
-- correction_sent_at is NULL; the phone shows it as "Not sent".
ALTER TABLE watchman_items ADD COLUMN correction_problem TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE watchman_items DROP COLUMN correction_problem;
ALTER TABLE watchman_items DROP COLUMN feedback_device;
