-- +goose Up
-- A Watchman chat's rows with no parent newer than its leaf and every linked
-- row are the unlinked tail an older binary appended, and every reader chains
-- them under the leaf (#3014 D3b). The console's retention sweep re-roots the
-- replies whose question it deletes, which can leave a sibling reply that
-- looks just like such a row. tail_floor is the newest row when the sweep
-- ran: a row at or below it with no parent is a root on purpose, never tail.
-- NULL = no sweep.
ALTER TABLE chat_conversations ADD COLUMN tail_floor INTEGER;

-- +goose Down
ALTER TABLE chat_conversations DROP COLUMN tail_floor;
