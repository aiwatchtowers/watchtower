-- +goose Up
-- The sessions whose start was answered at their row and is still being
-- finished in the background (session_start with early): a hub that finds one
-- at its start, not started by this process, has the start of a stopped one.
-- started_at is in ms. Sidecar only.
CREATE TABLE early_starts (session_id INTEGER PRIMARY KEY, started_at INTEGER NOT NULL);

-- +goose Down
DROP TABLE early_starts;
