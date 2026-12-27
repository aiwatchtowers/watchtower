-- +goose Up
-- hook_plugin_at: when the plugin that runs a HookPlugin agent's hooks
-- (internal/agentkind) first reported in the session's current run, with its
-- pre-tool guard registered; agent_state_at's format. NULL = not in this run.
-- Until now agent_cwd_at stood for it, so a folder heard any other way read as
-- a loaded plugin. No backfill: a plugin that runs now reports again with its
-- next state hook, and a silent one must not read as loaded.
-- held_prompt: the first prompt a held start waits with; NULL = none.
-- Two plain ADD COLUMNs in goose's one transaction: a failure part-way leaves
-- the table as it was.
ALTER TABLE terminal_sessions ADD COLUMN hook_plugin_at TEXT;
ALTER TABLE terminal_sessions ADD COLUMN held_prompt TEXT;

-- +goose Down
ALTER TABLE terminal_sessions DROP COLUMN held_prompt;
ALTER TABLE terminal_sessions DROP COLUMN hook_plugin_at;
