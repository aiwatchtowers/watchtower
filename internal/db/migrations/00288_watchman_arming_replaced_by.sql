-- +goose Up
-- Watchman manager, D34: one Take back releases the sessions a session
-- replaced too. replaced_by_session_id: the session a check-in restarted this
-- one as, on the arming row this one kept (0 = none); a stall restart keeps
-- its link in watchman_starts.replaces_session_id. replaced: the arming rows
-- of replaced sessions that Take back removed, for its Undo, a JSON array of
-- {"session_id", "armed_by", "replaced_by_session_id"}.
ALTER TABLE watchman_arming ADD COLUMN replaced_by_session_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE watchman_takebacks ADD COLUMN replaced TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE watchman_takebacks DROP COLUMN replaced;
ALTER TABLE watchman_arming DROP COLUMN replaced_by_session_id;
