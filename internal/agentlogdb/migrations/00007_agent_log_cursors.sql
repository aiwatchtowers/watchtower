-- +goose Up
-- How far the conversations of an agent that keeps no transcript file (the
-- harness modules with agentlog.AnalyticsPuller: OpenCode) are imported, one
-- row per conversation, a subagent's own conversation included. Written only
-- by agentlogdb.ApplyPulledBatch (compare-and-set, in the transaction of the
-- imported rows) and TouchAgentLogCursor.
--   last_message_id  the newest message whose rows, and those of every
--                    subagent it names, are stored; '' = none yet
--   imported_at      the last read or attempt (UTC, ms): the least recently
--                    tried conversation is read first
--   idle_at          the end of work that was imported (UTC, ms): the
--                    agent_state_at of the idle, not the time of the import,
--                    so an idle that lands while an export runs is read next;
--                    '' = never read to the end
CREATE TABLE agent_log_cursors (
  agent           TEXT NOT NULL,
  session_id      TEXT NOT NULL,
  last_message_id TEXT NOT NULL,
  imported_at     TEXT NOT NULL,
  idle_at         TEXT NOT NULL,
  PRIMARY KEY (agent, session_id)
);

-- +goose Down
DROP TABLE agent_log_cursors;
