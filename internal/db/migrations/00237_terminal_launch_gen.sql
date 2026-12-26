-- +goose Up
-- Launch generation (#2965): every launch of a terminal session row bumps it
-- in the statement or transaction that reads the conversation id it
-- launches; Start fresh's undo writes only while the row still holds the
-- generation Start fresh got, so a later launch always wins over the undo.
ALTER TABLE terminal_sessions ADD COLUMN launch_gen INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE terminal_sessions DROP COLUMN launch_gen;
