-- +goose NO TRANSACTION
-- +goose Up
-- The analytics tables name no harness (spec 2026-12-13-harness-modules-design,
-- Database §4; plan 2026-12-13-harness-modules-phase0 Task 8, owner approved
-- in ask #2577): agent_log_files.agent, agent_log_sessions.agent and
-- agent_log_daily.agent (00005's, which the daily rollup fills from the
-- sessions' agent) drop their CHECK (agent IN ('claude','codex')) and keep
-- NOT NULL. Which agent's
-- transcripts are read is decided in Go, by the registered harness modules
-- (AGENTLOG-04), never by this file.
--
-- The rebuild is 00003's: foreign keys OFF around one BEGIN IMMEDIATE …
-- COMMIT goose statement (the DROPs fire no cascade; a failure part-way
-- rolls the whole rebuild back and the next open runs it again), the totals
-- view dropped and recreated verbatim. Every column 00004 and 00005 added
-- (carry among them) is copied.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

DROP VIEW agent_log_session_totals;

CREATE TABLE agent_log_files_new (
  path           TEXT PRIMARY KEY,
  agent          TEXT NOT NULL,
  size           INTEGER NOT NULL DEFAULT 0,
  mtime          TEXT NOT NULL DEFAULT '',
  read_offset    INTEGER NOT NULL DEFAULT 0,
  parser_version INTEGER NOT NULL DEFAULT 0,
  missing_at     TEXT,
  scanned_at     TEXT NOT NULL DEFAULT '',
  carry          TEXT NOT NULL DEFAULT ''
);
INSERT INTO agent_log_files_new (path, agent, size, mtime, read_offset, parser_version, missing_at, scanned_at, carry)
  SELECT path, agent, size, mtime, read_offset, parser_version, missing_at, scanned_at, carry FROM agent_log_files;
DROP TABLE agent_log_files;
ALTER TABLE agent_log_files_new RENAME TO agent_log_files;

CREATE TABLE agent_log_sessions_new (
  session_uuid        TEXT PRIMARY KEY,
  agent               TEXT NOT NULL,
  project_id          INTEGER,
  folder_path         TEXT NOT NULL,
  home_cwd            TEXT NOT NULL,
  terminal_session_id INTEGER,
  source_path         TEXT NOT NULL,
  git_branch          TEXT NOT NULL DEFAULT '',
  model               TEXT NOT NULL DEFAULT '',
  started_at          TEXT NOT NULL,
  ended_at            TEXT NOT NULL,
  reported_cost_usd   REAL
);
INSERT INTO agent_log_sessions_new (session_uuid, agent, project_id, folder_path, home_cwd, terminal_session_id,
    source_path, git_branch, model, started_at, ended_at, reported_cost_usd)
  SELECT session_uuid, agent, project_id, folder_path, home_cwd, terminal_session_id,
    source_path, git_branch, model, started_at, ended_at, reported_cost_usd FROM agent_log_sessions;
DROP TABLE agent_log_sessions;
ALTER TABLE agent_log_sessions_new RENAME TO agent_log_sessions;
CREATE INDEX idx_agent_log_sessions_project ON agent_log_sessions(project_id, started_at);

CREATE TABLE agent_log_daily_new (
  project_id INTEGER NOT NULL, day TEXT NOT NULL, agent TEXT NOT NULL,
  sessions INTEGER NOT NULL, calls INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  cost_usd REAL NOT NULL, cost_work REAL NOT NULL, cost_instructions REAL NOT NULL, cost_tooling REAL NOT NULL,
  cost_output REAL NOT NULL, cost_not_measured REAL NOT NULL, cost_wt_tools REAL NOT NULL, cost_wt_brief REAL NOT NULL,
  sig_calls INTEGER NOT NULL, sig_cost REAL NOT NULL,
  sig_input_tokens INTEGER NOT NULL, sig_cache_read_tokens INTEGER NOT NULL,
  sig_cache_write_tokens INTEGER NOT NULL, sig_output_tokens INTEGER NOT NULL, sig_sessions INTEGER NOT NULL,
  sig_parser INTEGER NOT NULL DEFAULT 0,
  sig_results INTEGER NOT NULL DEFAULT 0,
  written_at TEXT NOT NULL,
  PRIMARY KEY (project_id, day, agent));
INSERT INTO agent_log_daily_new (project_id, day, agent, sessions, calls, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, cost_usd, cost_work, cost_instructions,
    cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief, sig_calls,
    sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results, written_at)
  SELECT project_id, day, agent, sessions, calls, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, cost_usd, cost_work, cost_instructions,
    cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief, sig_calls,
    sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results, written_at FROM agent_log_daily;
DROP TABLE agent_log_daily;
ALTER TABLE agent_log_daily_new RENAME TO agent_log_daily;

CREATE VIEW agent_log_session_totals AS
SELECT session_uuid,
  SUM(CASE WHEN kind = 'api_call' THEN 1 ELSE 0 END)   AS api_calls,
  SUM(input_tokens) AS input_tokens, SUM(output_tokens) AS output_tokens,
  SUM(cache_read_tokens) AS cache_read_tokens,
  SUM(cache_write_5m_tokens) AS cache_write_5m_tokens,
  SUM(cache_write_1h_tokens) AS cache_write_1h_tokens,
  SUM(cost_usd) AS cost_usd,
  SUM(cost_estimated) AS cost_estimated_calls,
  SUM(CASE WHEN kind = 'owner_turn' AND trigger NOT IN ('notification','hook','interrupt') THEN 1 ELSE 0 END) AS owner_turns,
  SUM(CASE WHEN kind = 'owner_turn' AND trigger = 'interrupt' THEN 1 ELSE 0 END) AS owner_interrupts,
  SUM(CASE WHEN kind = 'tool' THEN 1 ELSE 0 END)       AS tool_calls,
  SUM(CASE WHEN kind = 'tool' AND outcome = 'error' THEN 1 ELSE 0 END)       AS tool_errors,
  SUM(CASE WHEN kind = 'tool' AND outcome = 'denied' THEN 1 ELSE 0 END)      AS tool_denials,
  SUM(CASE WHEN kind = 'tool' AND outcome = 'interrupted' THEN 1 ELSE 0 END) AS tool_interrupts,
  SUM(CASE WHEN kind = 'skill' THEN 1 ELSE 0 END)      AS skill_activations,
  SUM(CASE WHEN kind = 'compaction' THEN 1 ELSE 0 END) AS compactions,
  SUM(lines_added) AS lines_added, SUM(lines_removed) AS lines_removed
FROM agent_log_events GROUP BY session_uuid;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Rows of an agent the old CHECK refuses are dropped, child rows first
-- (foreign keys are off, so no cascade fires), inside the rebuild's
-- transaction: a Down that fails part-way loses no row.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

DELETE FROM agent_log_events WHERE session_uuid IN
  (SELECT session_uuid FROM agent_log_sessions WHERE agent NOT IN ('claude','codex'));
DELETE FROM agent_log_context_parts WHERE session_uuid IN
  (SELECT session_uuid FROM agent_log_sessions WHERE agent NOT IN ('claude','codex'));
DELETE FROM agent_log_skill_listing WHERE session_uuid IN
  (SELECT session_uuid FROM agent_log_sessions WHERE agent NOT IN ('claude','codex'));
DELETE FROM agent_log_subagents WHERE session_uuid IN
  (SELECT session_uuid FROM agent_log_sessions WHERE agent NOT IN ('claude','codex'));
DELETE FROM agent_log_sessions WHERE agent NOT IN ('claude','codex');
DELETE FROM agent_log_files WHERE agent NOT IN ('claude','codex');
DELETE FROM agent_log_daily WHERE agent NOT IN ('claude','codex');

DROP VIEW agent_log_session_totals;

CREATE TABLE agent_log_files_old (
  path           TEXT PRIMARY KEY,
  agent          TEXT NOT NULL CHECK (agent IN ('claude','codex')),
  size           INTEGER NOT NULL DEFAULT 0,
  mtime          TEXT NOT NULL DEFAULT '',
  read_offset    INTEGER NOT NULL DEFAULT 0,
  parser_version INTEGER NOT NULL DEFAULT 0,
  missing_at     TEXT,
  scanned_at     TEXT NOT NULL DEFAULT '',
  carry          TEXT NOT NULL DEFAULT ''
);
INSERT INTO agent_log_files_old (path, agent, size, mtime, read_offset, parser_version, missing_at, scanned_at, carry)
  SELECT path, agent, size, mtime, read_offset, parser_version, missing_at, scanned_at, carry FROM agent_log_files;
DROP TABLE agent_log_files;
ALTER TABLE agent_log_files_old RENAME TO agent_log_files;

CREATE TABLE agent_log_sessions_old (
  session_uuid        TEXT PRIMARY KEY,
  agent               TEXT NOT NULL CHECK (agent IN ('claude','codex')),
  project_id          INTEGER,
  folder_path         TEXT NOT NULL,
  home_cwd            TEXT NOT NULL,
  terminal_session_id INTEGER,
  source_path         TEXT NOT NULL,
  git_branch          TEXT NOT NULL DEFAULT '',
  model               TEXT NOT NULL DEFAULT '',
  started_at          TEXT NOT NULL,
  ended_at            TEXT NOT NULL,
  reported_cost_usd   REAL
);
INSERT INTO agent_log_sessions_old (session_uuid, agent, project_id, folder_path, home_cwd, terminal_session_id,
    source_path, git_branch, model, started_at, ended_at, reported_cost_usd)
  SELECT session_uuid, agent, project_id, folder_path, home_cwd, terminal_session_id,
    source_path, git_branch, model, started_at, ended_at, reported_cost_usd FROM agent_log_sessions;
DROP TABLE agent_log_sessions;
ALTER TABLE agent_log_sessions_old RENAME TO agent_log_sessions;
CREATE INDEX idx_agent_log_sessions_project ON agent_log_sessions(project_id, started_at);

CREATE TABLE agent_log_daily_old (
  project_id INTEGER NOT NULL, day TEXT NOT NULL, agent TEXT NOT NULL CHECK (agent IN ('claude','codex')),
  sessions INTEGER NOT NULL, calls INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  cost_usd REAL NOT NULL, cost_work REAL NOT NULL, cost_instructions REAL NOT NULL, cost_tooling REAL NOT NULL,
  cost_output REAL NOT NULL, cost_not_measured REAL NOT NULL, cost_wt_tools REAL NOT NULL, cost_wt_brief REAL NOT NULL,
  sig_calls INTEGER NOT NULL, sig_cost REAL NOT NULL,
  sig_input_tokens INTEGER NOT NULL, sig_cache_read_tokens INTEGER NOT NULL,
  sig_cache_write_tokens INTEGER NOT NULL, sig_output_tokens INTEGER NOT NULL, sig_sessions INTEGER NOT NULL,
  sig_parser INTEGER NOT NULL DEFAULT 0,
  sig_results INTEGER NOT NULL DEFAULT 0,
  written_at TEXT NOT NULL,
  PRIMARY KEY (project_id, day, agent));
INSERT INTO agent_log_daily_old (project_id, day, agent, sessions, calls, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, cost_usd, cost_work, cost_instructions,
    cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief, sig_calls,
    sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results, written_at)
  SELECT project_id, day, agent, sessions, calls, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, cost_usd, cost_work, cost_instructions,
    cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief, sig_calls,
    sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results, written_at FROM agent_log_daily;
DROP TABLE agent_log_daily;
ALTER TABLE agent_log_daily_old RENAME TO agent_log_daily;

CREATE VIEW agent_log_session_totals AS
SELECT session_uuid,
  SUM(CASE WHEN kind = 'api_call' THEN 1 ELSE 0 END)   AS api_calls,
  SUM(input_tokens) AS input_tokens, SUM(output_tokens) AS output_tokens,
  SUM(cache_read_tokens) AS cache_read_tokens,
  SUM(cache_write_5m_tokens) AS cache_write_5m_tokens,
  SUM(cache_write_1h_tokens) AS cache_write_1h_tokens,
  SUM(cost_usd) AS cost_usd,
  SUM(cost_estimated) AS cost_estimated_calls,
  SUM(CASE WHEN kind = 'owner_turn' AND trigger NOT IN ('notification','hook','interrupt') THEN 1 ELSE 0 END) AS owner_turns,
  SUM(CASE WHEN kind = 'owner_turn' AND trigger = 'interrupt' THEN 1 ELSE 0 END) AS owner_interrupts,
  SUM(CASE WHEN kind = 'tool' THEN 1 ELSE 0 END)       AS tool_calls,
  SUM(CASE WHEN kind = 'tool' AND outcome = 'error' THEN 1 ELSE 0 END)       AS tool_errors,
  SUM(CASE WHEN kind = 'tool' AND outcome = 'denied' THEN 1 ELSE 0 END)      AS tool_denials,
  SUM(CASE WHEN kind = 'tool' AND outcome = 'interrupted' THEN 1 ELSE 0 END) AS tool_interrupts,
  SUM(CASE WHEN kind = 'skill' THEN 1 ELSE 0 END)      AS skill_activations,
  SUM(CASE WHEN kind = 'compaction' THEN 1 ELSE 0 END) AS compactions,
  SUM(lines_added) AS lines_added, SUM(lines_removed) AS lines_removed
FROM agent_log_events GROUP BY session_uuid;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
