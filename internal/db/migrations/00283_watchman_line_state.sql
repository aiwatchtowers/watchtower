-- +goose Up
-- session_messages.hold_reason (#3950): why a queued message is held now
-- (agent_busy, needs_approval, prompt_has_text, …); '' = nothing holds it.
-- Its only writer is the daemon's deliverer (internal/sessionmsg/delivery),
-- when the hold changes; the update that delivers or fails the row clears it.
ALTER TABLE session_messages ADD COLUMN hold_reason TEXT NOT NULL DEFAULT '';

-- session_messages.failed_at (#3950): when the row failed, set by the update
-- that fails it. NULL = it did not fail, or it failed before this migration.
ALTER TABLE session_messages ADD COLUMN failed_at TEXT;

-- The long call of a session Watchman was told about (#3950): one row per
-- session, its open tool call by start time. card_at = when the owner got a
-- card about that call; NULL = none. The daemon is its only writer.
CREATE TABLE watchman_long_calls (
    session_id      INTEGER PRIMARY KEY REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    call_started_at TEXT NOT NULL,
    card_at         TEXT
);

-- +goose Down
DROP TABLE watchman_long_calls;
ALTER TABLE session_messages DROP COLUMN failed_at;
ALTER TABLE session_messages DROP COLUMN hold_reason;
