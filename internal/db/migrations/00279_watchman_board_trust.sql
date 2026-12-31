-- +goose Up
-- Watchman's own board writes (#3950, spec 2026-12-29-watchman-manager §3.4):
-- in a goal chat create_targets and update_target run without a card, as its
-- other writes do (00234); their scope holds them to the goal's subtree. An
-- owner's earlier row is kept (OR IGNORE).
INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('create_targets', 'watchman', 'execute'),
    ('update_target', 'watchman', 'execute');

-- +goose Down
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool IN ('create_targets', 'update_target');
