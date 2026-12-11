-- +goose Up
-- Watchman orchestrator (#2731, spec 2026-12-09-watchman-orchestrator-design.md
-- §6.3, §6.4, §6.6, §10): the Now paragraph, the Undo copy of an owner's chat
-- action and the phone's turn keys, one orchestrator chat per workbench, and
-- the seeded trust of the chat's tools. 00223 is a deliberate gap.

-- The Now paragraph of a workbench; the one writer is BuildNow's upsert. No
-- foreign key: DeleteWorkbench and Merge handle the row by hand.
CREATE TABLE orchestrator_now (
    workbench_id INTEGER PRIMARY KEY,
    body         TEXT NOT NULL,
    trigger      TEXT NOT NULL,
    built_at     TEXT NOT NULL,
    error        TEXT,
    error_at     TEXT,
    finished_ids TEXT NOT NULL DEFAULT '[]' -- JSON array of the agent sessions finished when the last good build read; one not finished now was resumed
);

-- What Undo of an orchestrator action restores; one row per action.
CREATE TABLE orchestrator_undo (
    action_id   INTEGER PRIMARY KEY REFERENCES agent_actions(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL,
    before_json TEXT NOT NULL,
    after_json  TEXT NOT NULL,
    undone_at   TEXT
);

-- The phone's turn keys (turn id hub-<client_key>). Apart from the messages,
-- so a resend after a Clear still finds its turn. A Clear and a retention sweep
-- delete messages, not these rows; deleting the conversation deletes them.
-- owner_message_id is not a key: the message may be gone.
CREATE TABLE orchestrator_turns (
    turn_id           TEXT PRIMARY KEY,
    conversation_id   INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    owner_message_id  INTEGER NOT NULL,
    created_at        TEXT NOT NULL,
    -- The turn's access, read by its MCP child (never from env): origin
    -- (mac, phone or '' = reads only), grants (JSON), sent_at (RFC 3339, the
    -- phone's send time; a phone turn older than ten minutes reads only).
    origin            TEXT NOT NULL DEFAULT '',
    grants            TEXT NOT NULL DEFAULT '',
    sent_at           TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_orchestrator_turns_created ON orchestrator_turns(created_at);

-- One orchestrator chat per workbench (context_id = the workbench id).
CREATE UNIQUE INDEX idx_chat_conversations_orchestrator
    ON chat_conversations(context_id) WHERE context_type = 'orchestrator';

-- The chat's tools run without a card; an owner's earlier row for one of the
-- names is kept (OR IGNORE).
INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('start_project_session', 'orchestrator', 'execute'),
    ('stop_session', 'orchestrator', 'execute'),
    ('restart_session', 'orchestrator', 'execute'),
    ('message_session', 'orchestrator', 'execute'),
    ('hand_over', 'orchestrator', 'execute'),
    ('take_back', 'orchestrator', 'execute'),
    ('set_goal', 'orchestrator', 'execute'),
    ('move_target', 'orchestrator', 'execute'),
    ('set_instructions', 'orchestrator', 'execute'),
    ('set_board_columns', 'orchestrator', 'execute'),
    ('set_watchman_setting', 'orchestrator', 'execute'),
    ('add_hard_limit', 'orchestrator', 'execute'),
    ('set_project_goal', 'orchestrator', 'execute'),
    ('answer_ask', 'orchestrator', 'execute'),
    ('undo', 'orchestrator', 'execute');

-- +goose Down
-- Only the seeded value goes: an owner's 'ask' for one of the names stays, so
-- Up, Down and Up again keeps it.
DELETE FROM tool_trust WHERE surface = 'orchestrator' AND trust = 'execute' AND tool IN (
    'start_project_session', 'stop_session', 'restart_session', 'message_session',
    'hand_over', 'take_back', 'set_goal', 'move_target', 'set_instructions',
    'set_board_columns', 'set_watchman_setting', 'add_hard_limit', 'set_project_goal',
    'answer_ask', 'undo');
DROP INDEX IF EXISTS idx_chat_conversations_orchestrator;
DROP INDEX IF EXISTS idx_orchestrator_turns_created;
DROP TABLE IF EXISTS orchestrator_turns;
DROP TABLE IF EXISTS orchestrator_undo;
DROP TABLE IF EXISTS orchestrator_now;
