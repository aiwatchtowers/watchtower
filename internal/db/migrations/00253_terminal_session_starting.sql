-- +goose Up
-- terminal_sessions.starting_at (#3471): a row Go's start wrote (Begin,
-- Starting…) whose place and first launch (Finish, often in another process)
-- have not ended yet; RFC 3339 UTC, written with the row. Every other
-- launcher (the Desktop's open, Go's reopen and the agent bus's wake) reads
-- it and never launches such a row itself: the start launches it in its
-- place with its brief. Cleared when that start ends, launched or failed; a
-- value older than db.TerminalSessionStartingStale is a start that died and
-- counts as none. NULL = not starting.
ALTER TABLE terminal_sessions ADD COLUMN starting_at TEXT;

-- +goose Down
ALTER TABLE terminal_sessions DROP COLUMN starting_at;
