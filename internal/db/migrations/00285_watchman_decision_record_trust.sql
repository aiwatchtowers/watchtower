-- +goose Up
-- A decision the owner states in the Watchman chat is recorded without a card
-- (#3950, spec 2026-12-29-watchman-manager §5.7), as the goal chat's other
-- writes are (00234): it adds one journal row and changes nothing else. An
-- owner's earlier row is kept (OR IGNORE).
INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('watchman_decision_record', 'watchman', 'execute');

-- +goose Down
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool = 'watchman_decision_record';
