-- +goose Up
-- The Watchman chats become trees like the main chat (#3014 D2b): the flat
-- rows of every goal chat and project console chat are chained in id order
-- (00076's rule, limited to those chats and to rows with no parent) and each
-- chat's leaf becomes its newest row, so a flat chat reads the same as before.
-- Data only, in goose's transaction: a failure leaves every chat flat and the
-- next start runs it again. A row the main chat or a re-rooted retention
-- survivor already has stays as it is: a root's MAX(p.id) is NULL.
UPDATE chat_messages SET parent_id = (
    SELECT MAX(p.id) FROM chat_messages p
    WHERE p.conversation_id = chat_messages.conversation_id AND p.id < chat_messages.id
) WHERE parent_id IS NULL AND conversation_id IN (
    SELECT id FROM chat_conversations WHERE context_type IN ('watchman_goal', 'orchestrator'));

UPDATE chat_conversations SET active_leaf_message_id = (
    SELECT MAX(m.id) FROM chat_messages m WHERE m.conversation_id = chat_conversations.id
) WHERE context_type IN ('watchman_goal', 'orchestrator');

-- +goose Down
-- The Watchman chats are flat again: no parents, no leaf (a branch made since
-- Up reads as part of the one thread, in id order).
UPDATE chat_messages SET parent_id = NULL WHERE conversation_id IN (
    SELECT id FROM chat_conversations WHERE context_type IN ('watchman_goal', 'orchestrator'));

UPDATE chat_conversations SET active_leaf_message_id = NULL
WHERE context_type IN ('watchman_goal', 'orchestrator');
