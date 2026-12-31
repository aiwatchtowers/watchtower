-- +goose Up
-- target_inherited: where the session's target comes from (Watchman manager,
-- D16). 0 = never bound by inheritance (every row until now, and one launched
-- for a target); 1 = the target is the one of the session that started this
-- one, given by start_session without a target or by the Watchman pass;
-- 2 = the target was set or cleared on purpose. No backfill: a session bound
-- before this column was bound by a launch or by hand.
ALTER TABLE terminal_sessions ADD COLUMN target_inherited INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE terminal_sessions DROP COLUMN target_inherited;
