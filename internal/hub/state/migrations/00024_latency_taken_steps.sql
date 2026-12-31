-- +goose NO TRANSACTION
-- +goose Up
-- Two latency steps of a message the Mac took from a phone for a Watchman
-- chat (#3950): taken_started is its store -> the start of its reply's turn,
-- started_text is that start -> the first text of the reply. Nothing travels
-- in them, so their transport is a new value, mac. No device, record or turn
-- id and no content. The table is rebuilt as 00018 did.
PRAGMA foreign_keys = OFF;

-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE latency_samples_new (
    at REAL NOT NULL,
    transport TEXT NOT NULL CHECK (transport IN ('cloudkit', 'relay', 'mac')),
    step TEXT NOT NULL CHECK (step IN ('read_applied', 'applied_saved', 'read_saved', 'event_read', 'nudge_saved', 'taken_started', 'started_text')),
    ms INTEGER NOT NULL CHECK (ms >= 0),
    kind TEXT NOT NULL DEFAULT ''
);
INSERT INTO latency_samples_new (at, transport, step, ms, kind) SELECT at, transport, step, ms, kind FROM latency_samples;
DROP TABLE latency_samples;
ALTER TABLE latency_samples_new RENAME TO latency_samples;
CREATE INDEX IF NOT EXISTS latency_samples_at ON latency_samples(at);
COMMIT;
-- +goose StatementEnd

PRAGMA foreign_keys = ON;

-- +goose Down
PRAGMA foreign_keys = OFF;

-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE latency_samples_old (
    at REAL NOT NULL,
    transport TEXT NOT NULL CHECK (transport IN ('cloudkit', 'relay')),
    step TEXT NOT NULL CHECK (step IN ('read_applied', 'applied_saved', 'read_saved', 'event_read', 'nudge_saved')),
    ms INTEGER NOT NULL CHECK (ms >= 0),
    kind TEXT NOT NULL DEFAULT ''
);
INSERT INTO latency_samples_old (at, transport, step, ms, kind) SELECT at, transport, step, ms, kind FROM latency_samples
    WHERE transport IN ('cloudkit', 'relay') AND step IN ('read_applied', 'applied_saved', 'read_saved', 'event_read', 'nudge_saved');
DROP TABLE latency_samples;
ALTER TABLE latency_samples_old RENAME TO latency_samples;
CREATE INDEX IF NOT EXISTS latency_samples_at ON latency_samples(at);
COMMIT;
-- +goose StatementEnd

PRAGMA foreign_keys = ON;
