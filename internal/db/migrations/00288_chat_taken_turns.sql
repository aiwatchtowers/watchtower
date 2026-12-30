-- +goose Up
-- The messages of a Watchman goal chat the Mac took from a phone and has not
-- started yet (#3950, spec 2026-12-29-watchman-manager 6.3). turn_id is
-- hub-<client_key>, as in orchestrator_turns; provider and model are the pick
-- the message was sent with (NULL = Auto); error is '' while it waits. The
-- message's own `ai query` deletes the row in the transaction that writes the
-- owner's message, so it is never in both places. Clear and a deleted target
-- take the rows by cascade.
CREATE TABLE chat_taken_turns (
    turn_id         TEXT PRIMARY KEY,
    conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    device          TEXT NOT NULL,
    text            TEXT NOT NULL,
    attachment_ids  TEXT NOT NULL DEFAULT '[]',
    provider        TEXT,
    model           TEXT,
    sent_at         TEXT NOT NULL,
    taken_at        TEXT NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0,
    error           TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_chat_taken_turns_conversation ON chat_taken_turns(conversation_id);

-- 1 = the turn's stored model pick was not offered, so it ran on Auto.
ALTER TABLE orchestrator_turns ADD COLUMN pick_dropped INTEGER NOT NULL DEFAULT 0 CHECK (pick_dropped IN (0, 1));

-- +goose Down
ALTER TABLE orchestrator_turns DROP COLUMN pick_dropped;
DROP TABLE chat_taken_turns;
