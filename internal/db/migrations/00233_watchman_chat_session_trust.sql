-- +goose Up
-- Watchman goal chat session control (#2986, spec
-- 2026-12-13-watchman-chat-session-control.md §4): the chat's session tools and
-- its three own tools (watchman_goal_set, watchman_instruction_set,
-- watchman_agent_line; ask #2543) run without a card. An owner's earlier row
-- for one of the names is kept (OR IGNORE). Data only: no schema change.
INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('message_session', 'watchman', 'execute'),
    ('stop_session', 'watchman', 'execute'),
    ('restart_session', 'watchman', 'execute'),
    ('start_project_session', 'watchman', 'execute'),
    ('answer_ask', 'watchman', 'execute'),
    ('close_session', 'watchman', 'execute'),
    ('watchman_goal_set', 'watchman', 'execute'),
    ('watchman_instruction_set', 'watchman', 'execute'),
    ('watchman_agent_line', 'watchman', 'execute');

-- +goose Down
-- Only the seeded value goes: an owner's 'ask' for one of the names stays.
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool IN (
    'message_session', 'stop_session', 'restart_session', 'start_project_session',
    'answer_ask', 'close_session',
    'watchman_goal_set', 'watchman_instruction_set', 'watchman_agent_line');
