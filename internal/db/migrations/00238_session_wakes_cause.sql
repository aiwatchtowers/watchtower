-- +goose Up
-- Wake cause (#2965): the queued session_messages row a wake was opened for,
-- the one whose Wakeable check admitted it. No foreign key: the row may be
-- pruned; a NULL or missing row lists as an unknown cause, as does every
-- wake opened before this migration.
ALTER TABLE session_wakes ADD COLUMN cause_message_id INTEGER;

-- +goose Down
ALTER TABLE session_wakes DROP COLUMN cause_message_id;
