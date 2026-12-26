-- +goose NO TRANSACTION
-- +goose Up
-- Harness modules (phase 0, task 8): slack_live_status.provider held only
-- 'claude' and 'codex'. The provider is a harness id now (the module with the
-- SlackLive facet writes its verdict; the writers take it from the probe or the
-- chat that ran, both registered harnesses). The schema only refuses
-- an empty one. The rebuild runs as one transaction: a failure part-way
-- leaves the old table as it was, and the next open runs it again.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE slack_live_status_new (
  team_id TEXT NOT NULL,
  provider TEXT NOT NULL CHECK (provider <> ''),
  status TEXT NOT NULL CHECK (status IN ('ok','not_connected','needs_admin','no_plan','unavailable')),
  error_class TEXT NOT NULL DEFAULT '',
  connector_id TEXT NOT NULL DEFAULT '',
  checked_at TEXT NOT NULL,
  PRIMARY KEY (team_id, provider)
);
INSERT INTO slack_live_status_new (team_id, provider, status, error_class, connector_id, checked_at)
  SELECT team_id, provider, status, error_class, connector_id, checked_at FROM slack_live_status;
DROP TABLE slack_live_status;
ALTER TABLE slack_live_status_new RENAME TO slack_live_status;
COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE slack_live_status_old (
  team_id TEXT NOT NULL,
  provider TEXT NOT NULL CHECK (provider IN ('claude','codex')),
  status TEXT NOT NULL CHECK (status IN ('ok','not_connected','needs_admin','no_plan','unavailable')),
  error_class TEXT NOT NULL DEFAULT '',
  connector_id TEXT NOT NULL DEFAULT '',
  checked_at TEXT NOT NULL,
  PRIMARY KEY (team_id, provider)
);
INSERT INTO slack_live_status_old (team_id, provider, status, error_class, connector_id, checked_at)
  SELECT team_id, provider, status, error_class, connector_id, checked_at FROM slack_live_status
  WHERE provider IN ('claude','codex');
DROP TABLE slack_live_status;
ALTER TABLE slack_live_status_old RENAME TO slack_live_status;
COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
