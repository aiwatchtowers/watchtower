-- +goose Up
-- A chat's rows are detached before the chat goes (#3014): chat_messages
-- .parent_id cascades on delete, so deleting a chat whose rows chain deeper
-- than SQLite's trigger depth (1000) walked the chain one cascade level per
-- row and failed ("too many levels of trigger recursion"). Migration 00236
-- turns every long Watchman chat into such a chain; the main chat was one
-- already. With the parents cleared first, the conversation's own cascade
-- takes every row at one level. Every chat_conversations delete fires it:
-- the Go deleters, a target's trigger (targets_watchman_chat_ad) and the
-- Desktop alike.
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS chat_conversations_detach_bd BEFORE DELETE ON chat_conversations
BEGIN
    UPDATE chat_messages SET parent_id = NULL WHERE conversation_id = OLD.id AND parent_id IS NOT NULL;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS chat_conversations_detach_bd;
