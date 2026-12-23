-- +goose Up
-- The project console chat's files stay out of the image knowledge base too
-- (#3014): the console now takes files the way a Watchman goal chat does
-- (00233, #3001), and such a file is that turn's input, swept a week after
-- it was attached and never sent. chat_attachments_media now skips a row of
-- a watchman_goal or an orchestrator chat; a main chat's image still becomes
-- a media_items row. Trigger only: rows already in media_items stay (the
-- console took no files before). Both statements run in goose's
-- transaction, so a crash part-way leaves the old trigger.
DROP TRIGGER IF EXISTS chat_attachments_media;
-- +goose StatementBegin
CREATE TRIGGER chat_attachments_media AFTER INSERT ON chat_attachments
WHEN NEW.conversation_id IS NOT NULL
 AND NEW.mime IN ('image/png','image/jpeg','image/gif','image/webp')
 AND NOT EXISTS (SELECT 1 FROM chat_conversations c
                 WHERE c.id = NEW.conversation_id AND c.context_type IN ('watchman_goal', 'orchestrator'))
BEGIN
    INSERT INTO media_items (kind, parent_kind, parent_key, chat_attachment_id, locator, name,
                             media_type, size_bytes, scope, from_owner, content_at)
    VALUES ('image', 'chat', 'chat:' || NEW.id, NEW.id, NEW.path, NEW.name,
            NEW.mime, NEW.size, 'owner', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS chat_attachments_media;
-- +goose StatementBegin
CREATE TRIGGER chat_attachments_media AFTER INSERT ON chat_attachments
WHEN NEW.conversation_id IS NOT NULL
 AND NEW.mime IN ('image/png','image/jpeg','image/gif','image/webp')
 AND NOT EXISTS (SELECT 1 FROM chat_conversations c
                 WHERE c.id = NEW.conversation_id AND c.context_type = 'watchman_goal')
BEGIN
    INSERT INTO media_items (kind, parent_kind, parent_key, chat_attachment_id, locator, name,
                             media_type, size_bytes, scope, from_owner, content_at)
    VALUES ('image', 'chat', 'chat:' || NEW.id, NEW.id, NEW.path, NEW.name,
            NEW.mime, NEW.size, 'owner', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
-- +goose StatementEnd
