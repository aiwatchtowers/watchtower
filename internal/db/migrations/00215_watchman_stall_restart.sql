-- +goose Up
-- Watchman autofinish: the session a stall restart replaced (a stall row keeps
-- it so a restarted agent's own stall counts from its predecessor). Its own
-- migration, run in a goose transaction: 00214 is NO TRANSACTION and replays
-- after a crash, which an ALTER there would break.
ALTER TABLE watchman_stalls ADD COLUMN restarted_from INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE watchman_stalls DROP COLUMN restarted_from;
