-- +goose Up
-- How far the conversations of an agent that keeps no transcript file (the
-- harness modules with agentlog.AnalyticsPuller: OpenCode) are imported, one
-- row per conversation, a subagent's own conversation included, and workbench
-- folder whose scan reads it: a folder that does not own the conversation never
-- moves its owner's cursor. Written only
-- by agentlogdb.ApplyPulledBatch (compare-and-set, in the transaction of the
-- imported rows; it writes every column) and TouchAgentLogCursor (a failed
-- attempt: imported_at, waiting_at and revision).
--   session_id       the conversation; '<parent>/<child>' instead says only
--                    that parent names child but did not start it
--   folder_path      the workbench folder of the scan
--   last_message_id  the newest message whose rows, and those of every
--                    subagent it names, are stored; '' = none yet
--   imported_at      the last read or attempt (UTC, ms): the least recently
--                    tried conversation is read first
--   idle_at          the end of work that was imported (UTC, ms): the
--                    agent_state_at of the idle, not the time of the import,
--                    so an idle that lands while an export runs is read next;
--                    '' = never read to the end
--   waiting_at       the end of work a read was made for that brought all there
--                    was but a subagent still at work (UTC, ms): it is read
--                    again when there is a newer one, when the program ends, or
--                    after an interval; '' = not held for that reason
--   revision         1 for the first write, one more for each next: what the
--                    compare-and-set compares, so a write that moved nothing
--                    else still makes a second writer lose
CREATE TABLE agent_log_cursors (
  agent           TEXT NOT NULL,
  session_id      TEXT NOT NULL,
  folder_path     TEXT NOT NULL,
  last_message_id TEXT NOT NULL,
  imported_at     TEXT NOT NULL,
  idle_at         TEXT NOT NULL,
  waiting_at      TEXT NOT NULL,
  revision        INTEGER NOT NULL,
  PRIMARY KEY (agent, session_id, folder_path)
);

-- +goose Down
DROP TABLE agent_log_cursors;
