-- +goose Up
-- Watchman on the agent bus (#3950, spec 2026-12-29-watchman-manager §1.4): a
-- goal chat reads its goal's channels by its own cursor (channel_cursors is
-- keyed by a session, and a goal is none) and posts with no session
-- (from_watchman = 1, from_session_id NULL). watchman_goal_id is the goal that
-- wrote the post: only that goal's own reads leave it out. A cursor counts
-- only on the workbench it was read on, so a goal that changes its workbench
-- starts the new bench channel anew. The post tool runs without a card, as the
-- goal chat's other writes do (00234); an owner's earlier row is kept (OR
-- IGNORE).
CREATE TABLE watchman_channel_cursors (
    goal_target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    channel        TEXT NOT NULL,
    workbench_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    last_id        INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (goal_target_id, channel)
);
CREATE INDEX idx_watchman_channel_cursors_workbench ON watchman_channel_cursors(workbench_id);

ALTER TABLE channel_posts ADD COLUMN from_watchman INTEGER NOT NULL DEFAULT 0;
ALTER TABLE channel_posts ADD COLUMN watchman_goal_id INTEGER REFERENCES targets(id) ON DELETE SET NULL;
CREATE INDEX idx_channel_posts_watchman_goal ON channel_posts(watchman_goal_id);

INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('watchman_channel_post', 'watchman', 'execute');

-- +goose Down
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool = 'watchman_channel_post';

DROP INDEX idx_channel_posts_watchman_goal;
ALTER TABLE channel_posts DROP COLUMN watchman_goal_id;
ALTER TABLE channel_posts DROP COLUMN from_watchman;

DROP INDEX idx_watchman_channel_cursors_workbench;
DROP TABLE watchman_channel_cursors;
