-- +goose Up
-- Watchman goal chat session control (#2986, spec
-- 2026-12-13-watchman-chat-session-control.md §4): the chat's session tools and
-- its three own tools (watchman_goal_set, watchman_instruction_set,
-- watchman_agent_line; ask #2543) run without a card. An owner's earlier row
-- for one of the names is kept (OR IGNORE).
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

-- A line a goal chat queues names its goal: the deliverer types it only while
-- the session is still the goal's (handed over, goal_armed = 1, for
-- watchman_agent_line; in the goal's session tree for the session tools).
-- NULL: any other sender, checked as before. No foreign key: a deleted target
-- must fail the line, not turn it into an unscoped one.
ALTER TABLE session_messages ADD COLUMN goal_target_id INTEGER;
ALTER TABLE session_messages ADD COLUMN goal_armed INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE session_messages DROP COLUMN goal_armed;
ALTER TABLE session_messages DROP COLUMN goal_target_id;
-- Only the seeded value goes: an owner's 'ask' for one of the names stays.
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool IN (
    'message_session', 'stop_session', 'restart_session', 'start_project_session',
    'answer_ask', 'close_session',
    'watchman_goal_set', 'watchman_instruction_set', 'watchman_agent_line');
