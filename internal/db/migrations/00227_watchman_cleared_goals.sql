-- +goose Up
-- The last revision of a target's goal that was taken away (#2731: the
-- project Watchman chat's undo of a first set_goal). A goal set again on
-- the target starts above it, so an editor or a judge that holds the
-- cleared goal's revision is stale instead of matching the new goal's 1.
CREATE TABLE watchman_cleared_goals (
    target_id INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    revision  INTEGER NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS watchman_cleared_goals;
