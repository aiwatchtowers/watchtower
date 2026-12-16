-- +goose Up
-- Context growth by kind (board #3171). Counts and enum names only
-- (AGENTLOG-01): no transcript text in any column.
--   thinking_kept: an api_call whose request keeps every earlier thinking
--     block in context (context_management clear_thinking keep "all"), so the
--     previous call's thinking is part of this call's growth.
--   inserts: what entered the lane's context since its previous call besides
--     tool results, as a JSON object of class name -> bytes
--     ({"notifications":1400,"agents":7600}); '' = none measured.
ALTER TABLE agent_log_events ADD COLUMN thinking_kept INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_log_events ADD COLUMN inserts TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE agent_log_events DROP COLUMN inserts;
ALTER TABLE agent_log_events DROP COLUMN thinking_kept;
