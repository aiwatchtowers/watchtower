-- +goose Up
-- The session a running action started, once it is known (watchman_start): a
-- hub that finds the row at its start answers outcome_unknown with this id.
-- NULL = no session yet, or another kind.
ALTER TABLE running_actions ADD COLUMN session_id INTEGER;

-- +goose Down
ALTER TABLE running_actions DROP COLUMN session_id;
