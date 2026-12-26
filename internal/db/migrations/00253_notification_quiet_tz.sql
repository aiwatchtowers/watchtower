-- +goose Up
-- The Mac's IANA time zone for quiet hours (spec 2026-12-20-notifications-module
-- §"Quiet hours use the Mac's time zone"): the hub of an always-on host reads
-- the window in it instead of its own zone. '' = not stamped yet (the hub's
-- local time). Written by internal/notify only.
ALTER TABLE notification_settings ADD COLUMN quiet_tz TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE notification_settings DROP COLUMN quiet_tz;
