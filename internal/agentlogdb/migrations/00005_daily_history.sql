-- +goose Up
-- Daily history kept for good (spec 2026-12-15-agent-token-report-design §4,
-- AGENTLOG-08): the daemon rolls every finished local day of a workbench's
-- api_call events into agent_log_daily, one row per day and agent, and
-- snapshots the workbench's CLAUDE.md and rules sizes once a day. Nothing
-- deletes from either table.
CREATE TABLE agent_log_daily (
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
CREATE TABLE agent_log_disk_snapshots (
  project_id INTEGER NOT NULL, day TEXT NOT NULL,
  claude_md_bytes INTEGER NOT NULL, claude_md_lines INTEGER NOT NULL, rules_bytes INTEGER NOT NULL,
  PRIMARY KEY (project_id, day));
-- The own-AI share's denominator (AgentCostAll) sums every workbench's
-- api_call cost over a time range: a range scan on (kind, ts) instead of
-- every api_call row.
CREATE INDEX IF NOT EXISTS idx_agent_log_events_kind_ts ON agent_log_events(kind, ts);

-- +goose Down
DROP INDEX IF EXISTS idx_agent_log_events_kind_ts;
DROP TABLE agent_log_disk_snapshots;
DROP TABLE agent_log_daily;
