-- +goose Up
-- Inbox redesign, phone Tune over the hub (ask #1997): the outcome of each
-- `remember:` owner message a composed Tune turn (`ai query --persist
-- --compose inbox_tuning`) ran in its own process, by owner message id, so
-- a client never guesses the outcome from the text (PROJ-22(b) extended).
-- Written only by that child, after its start commit and before `started`.
-- No foreign key, as instruction_chat_lines: the chat rows may be deleted.
-- line_id is the instruction_chat_lines row of an 'added' outcome.
CREATE TABLE IF NOT EXISTS instruction_chat_outcomes (
    message_id      INTEGER PRIMARY KEY,
    conversation_id INTEGER NOT NULL,
    outcome         TEXT NOT NULL CHECK (outcome IN ('added','already_present','too_long','empty','not_owner_text','failed')),
    line_id         INTEGER NULL,
    added_at        TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS instruction_chat_outcomes;
