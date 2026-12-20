-- +goose Up
-- The helpers (short sub-agents) of a chat answer, spec
-- 2026-12-19-chat-finish-spec.md §6: one row per helper, one per event of its
-- feed. tool_id is the answer's Agent call that started the helper. Written
-- by the chat engine only (internal/chatstore/turn_helpers.go).
CREATE TABLE chat_turn_helpers (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  message_id INTEGER NOT NULL REFERENCES chat_messages(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  tool_id TEXT NOT NULL,
  agent_id TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT 'Helper',
  description TEXT NOT NULL DEFAULT '',
  task TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'running' CHECK(status IN ('running','done','failed','stopped')),
  result TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  dropped INTEGER NOT NULL DEFAULT 0,
  extra_sources_json TEXT NOT NULL DEFAULT '[]',   -- sources of steps past the limit, no repeats, at most 200
  used_live_slack INTEGER NOT NULL DEFAULT 0,
  started_at REAL NOT NULL,
  ended_at REAL,
  UNIQUE(message_id, tool_id)
);
CREATE TABLE chat_turn_helper_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  helper_id INTEGER NOT NULL REFERENCES chat_turn_helpers(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  event_key TEXT NOT NULL,          -- "<line uuid>:<block>" or the tool call's id
  kind TEXT NOT NULL CHECK(kind IN ('text','tool')),
  text TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  args_json TEXT NOT NULL DEFAULT '{}',
  ok INTEGER,
  waiting INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  sources_json TEXT NOT NULL DEFAULT '[]',
  started_at REAL NOT NULL,
  ended_at REAL,
  UNIQUE(helper_id, event_key)
);

-- +goose Down
DROP TABLE chat_turn_helper_events;
DROP TABLE chat_turn_helpers;
