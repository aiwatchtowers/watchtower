-- +goose Up
-- Watchman check-in (#3048, spec 2026-12-14-watchman-checkin-design.md §1):
-- the schedule of a goal's periodic progress report in its chat. Separate
-- columns from judge_due_at, so the judge's due tests stay untouched.
ALTER TABLE watchman_goals ADD COLUMN checkin_due_at TEXT;
ALTER TABLE watchman_goals ADD COLUMN checkin_slot TEXT;
ALTER TABLE watchman_goals ADD COLUMN checkin_failures INTEGER NOT NULL DEFAULT 0;
ALTER TABLE watchman_goals ADD COLUMN checkin_at TEXT;
ALTER TABLE watchman_goals ADD COLUMN checkin_ask_id INTEGER;
ALTER TABLE watchman_goals ADD COLUMN checkin_reply_id INTEGER;
ALTER TABLE watchman_goals ADD COLUMN checkin_armed_at TEXT;

-- +goose Down
ALTER TABLE watchman_goals DROP COLUMN checkin_armed_at;
ALTER TABLE watchman_goals DROP COLUMN checkin_reply_id;
ALTER TABLE watchman_goals DROP COLUMN checkin_ask_id;
ALTER TABLE watchman_goals DROP COLUMN checkin_at;
ALTER TABLE watchman_goals DROP COLUMN checkin_failures;
ALTER TABLE watchman_goals DROP COLUMN checkin_slot;
ALTER TABLE watchman_goals DROP COLUMN checkin_due_at;
