-- +goose Up
-- The notifications module, spec 2026-12-20-notifications-module-design.md §2.
-- notification_routes: per-kind overrides only (a kind without a row uses its
-- catalog defaults; a row for a kind the reader does not know is kept).
-- notification_settings: the single row of global rules (absent row = defaults).
-- notification_events: the outbox of Mac-detected notices for the phone,
-- pruned to 7 days by every emit. Written by internal/notify only.
CREATE TABLE notification_routes (
  kind_id    TEXT PRIMARY KEY,
  mac        INTEGER NOT NULL CHECK (mac IN (0,1)),
  phone      INTEGER NOT NULL CHECK (phone IN (0,1)),
  updated_at TEXT NOT NULL
);

CREATE TABLE notification_settings (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  paused_mac       INTEGER NOT NULL DEFAULT 0 CHECK (paused_mac IN (0,1)),
  paused_phone     INTEGER NOT NULL DEFAULT 0 CHECK (paused_phone IN (0,1)),
  quiet_enabled    INTEGER NOT NULL DEFAULT 0 CHECK (quiet_enabled IN (0,1)),
  quiet_start_min  INTEGER NOT NULL DEFAULT 1320 CHECK (quiet_start_min BETWEEN 0 AND 1439),
  quiet_end_min    INTEGER NOT NULL DEFAULT 480  CHECK (quiet_end_min BETWEEN 0 AND 1439),
  phone_mode       TEXT    NOT NULL DEFAULT 'away' CHECK (phone_mode IN ('away','always')),
  reminder_minutes INTEGER NOT NULL DEFAULT 5 CHECK (reminder_minutes BETWEEN 0 AND 60),
  imported_at      TEXT,
  updated_at       TEXT NOT NULL
);

CREATE TABLE notification_events (
  key        TEXT PRIMARY KEY,
  kind_id    TEXT NOT NULL,
  title      TEXT NOT NULL,
  body       TEXT NOT NULL,
  deeplink   TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE INDEX idx_notification_events_created ON notification_events(created_at, key);

-- +goose Down
DROP INDEX IF EXISTS idx_notification_events_created;
DROP TABLE IF EXISTS notification_events;
DROP TABLE IF EXISTS notification_settings;
DROP TABLE IF EXISTS notification_routes;
