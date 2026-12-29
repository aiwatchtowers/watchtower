-- +goose Up
-- Watchman on the agent bus (#3950, spec 2026-12-29-watchman-manager §1.4): a
-- goal chat reads its goal's channels by its own cursor (channel_cursors is
-- keyed by a session, and a goal is none) and posts with no session
-- (from_watchman = 1, from_session_id NULL). Its post tool runs without a
-- card, as the goal chat's other writes do (00234); an owner's earlier row is
-- kept (OR IGNORE).
CREATE TABLE watchman_channel_cursors (
    goal_target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    channel        TEXT NOT NULL,
    last_id        INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (goal_target_id, channel)
);

ALTER TABLE channel_posts ADD COLUMN from_watchman INTEGER NOT NULL DEFAULT 0;

INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('watchman_channel_post', 'watchman', 'execute');

-- +goose Down
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool = 'watchman_channel_post';

ALTER TABLE channel_posts DROP COLUMN from_watchman;

DROP TABLE watchman_channel_cursors;
