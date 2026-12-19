-- +goose Up
-- Channel stats count live messages per (channel, author) and take the
-- latest time without reading message text (#1286): a partial covering
-- index over the live rows only. Index only: no table rebuild, no data
-- change, messages rowids untouched (SEARCHIDX-01).
CREATE INDEX IF NOT EXISTS idx_messages_channel_user_live ON messages(channel_id, user_id, ts_unix) WHERE is_deleted = 0;

-- +goose Down
DROP INDEX IF EXISTS idx_messages_channel_user_live;
