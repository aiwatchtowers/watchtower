-- +goose Up
-- Per-day LLM spend kept for good (agent token report, spec
-- docs/superpowers/specs/2026-12-15-agent-token-report-design.md §4). The
-- daemon's phaseLLMLedger rolls every finished local day of llm_calls into it
-- before the 90-day prune deletes the raw rows. purpose = the call's purpose,
-- or 'process:<name>' when that is empty. Nothing deletes from it (AGENTLOG-08).
CREATE TABLE llm_daily (
  day TEXT NOT NULL, surface TEXT NOT NULL, purpose TEXT NOT NULL, calls INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL,
  output_tokens INTEGER NOT NULL, cost_usd REAL NOT NULL, written_at TEXT NOT NULL,
  PRIMARY KEY (day, surface, purpose));

-- +goose Down
DROP TABLE llm_daily;
