-- +goose Up
-- A session's billed AI units as its agent's log reports them (spec
-- 2026-12-13-copilot-harness-design, Decision B: "tokens and credits:
-- imported" when the log carries them; Copilot writes a running total in
-- nano-AIU in session.usage_checkpoint). The latest total is stored, never
-- summed and never converted to USD; NULL = the log reported none.
ALTER TABLE agent_log_sessions ADD COLUMN reported_nano_aiu INTEGER;

-- +goose Down
ALTER TABLE agent_log_sessions DROP COLUMN reported_nano_aiu;
