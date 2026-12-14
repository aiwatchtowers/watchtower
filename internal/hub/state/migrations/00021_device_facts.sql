-- +goose Up
-- The phone's own facts for the pairing sheet (#2865): its model and app
-- version, written at link and refreshed by its device record (an empty value
-- from an older phone keeps the stored one), and its last contact with the
-- hub (REAL Unix seconds, NULL = never in touch since this column), written
-- each daemon cycle with hub_meta's hub-wide last contact. The pending row
-- carries the hello's app version to the link, as it carries the model.
ALTER TABLE devices ADD COLUMN model TEXT;
ALTER TABLE devices ADD COLUMN app_version TEXT;
ALTER TABLE devices ADD COLUMN last_contact_at REAL;
ALTER TABLE pending_devices ADD COLUMN app_version TEXT;

-- +goose Down
ALTER TABLE pending_devices DROP COLUMN app_version;
ALTER TABLE devices DROP COLUMN last_contact_at;
ALTER TABLE devices DROP COLUMN app_version;
ALTER TABLE devices DROP COLUMN model;
