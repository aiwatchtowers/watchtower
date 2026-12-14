-- +goose Up
-- A session's watchman items, read by session (#2731: the project Watchman
-- chat's first-goal undo reads, inside its write transaction, whether a
-- finished session still has a hand-over or a merge open; without this it
-- walked every item of the state through idx_watchman_items_queue).
CREATE INDEX IF NOT EXISTS idx_watchman_items_session ON watchman_items(session_id, state);

-- +goose Down
DROP INDEX IF EXISTS idx_watchman_items_session;
