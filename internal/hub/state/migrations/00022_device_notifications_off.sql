-- +goose Up
-- The phone's notification permission being off, from its device record
-- (notifications_off): the hub only stores and serves it (hub phones) so the
-- Desktop can say why a push did not arrive. Written only by the record's
-- rewrite; a re-link starts it at 0 again.
ALTER TABLE devices ADD COLUMN notifications_off INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE devices DROP COLUMN notifications_off;
