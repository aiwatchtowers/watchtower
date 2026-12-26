-- +goose NO TRANSACTION
-- +goose Up
-- Harness modules (phase 0, task 8): one plan-usage table pair for every
-- harness. plan_usage_status was Claude's singleton (id = 1) and
-- codex_plan_usage_status Codex's; both become rows of plan_usage_status keyed
-- by provider (the harness id). plan_usage_samples gains provider and scope
-- (a 64-character identity scope, '' for a provider without one) and takes
-- codex_plan_usage_samples' rows. The Codex pair is dropped. The per-row
-- rules of the Codex tables stay: the identity/scope pairing on the status
-- row, and a Codex sample's 64-character scope and percent in 0..100, as
-- strong as in codex_plan_usage_samples; any scoped sample keeps the percent
-- range too. Claude's samples never had a range (legacy rows past 100 exist)
-- and keep none. The provider literal is the Codex table's own rule carried
-- over, as the copies below name both providers.
--
-- One transaction: a failure part-way leaves all four old tables as they
-- were, and the next open runs it again. No foreign key or trigger touches
-- these tables; the pragma follows the rebuild pattern (00150).
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE plan_usage_status_new (
    provider               TEXT NOT NULL PRIMARY KEY CHECK (provider <> ''),
    state                  TEXT NOT NULL CHECK (state IN ('ok','stale','unavailable','error','disabled')),
    reason                 TEXT NOT NULL DEFAULT '',
    plan                   TEXT NOT NULL DEFAULT '',
    fetched_at             TEXT,
    last_error             TEXT NOT NULL DEFAULT '',
    last_error_at          TEXT,
    limits_json            TEXT NOT NULL DEFAULT '[]',
    breakdown_json         TEXT NOT NULL DEFAULT '[]',
    updated_at             TEXT NOT NULL,
    plot_json              TEXT NOT NULL DEFAULT '{}',
    publication_proof      TEXT NOT NULL DEFAULT '',
    scope                  TEXT NOT NULL DEFAULT '',
    identity_known         INTEGER NOT NULL DEFAULT 0 CHECK (identity_known IN (0,1)),
    ordinary_usage_allowed INTEGER CHECK (ordinary_usage_allowed IN (0,1)),
    CHECK ((identity_known = 0 AND scope = '') OR (identity_known = 1 AND length(scope) = 64))
);
INSERT INTO plan_usage_status_new (provider, state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof)
  SELECT 'claude', state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof FROM plan_usage_status;
INSERT INTO plan_usage_status_new (provider, state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof, scope, identity_known, ordinary_usage_allowed)
  SELECT 'codex', state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof, scope, identity_known, ordinary_usage_allowed
  FROM codex_plan_usage_status;

CREATE TABLE plan_usage_samples_new (
    provider   TEXT NOT NULL CHECK (provider <> ''),
    scope      TEXT NOT NULL DEFAULT '' CHECK (scope = '' OR length(scope) = 64),
    limit_key  TEXT NOT NULL,
    taken_at   TEXT NOT NULL,
    percent    REAL NOT NULL,
    resets_at  TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (provider, scope, limit_key, taken_at),
    CHECK (scope = '' OR (percent >= 0 AND percent <= 100)),
    CHECK (provider <> 'codex' OR (length(scope) = 64 AND percent >= 0 AND percent <= 100))
);
INSERT INTO plan_usage_samples_new (provider, scope, limit_key, taken_at, percent, resets_at)
  SELECT 'claude', '', limit_key, taken_at, percent, resets_at FROM plan_usage_samples;
INSERT INTO plan_usage_samples_new (provider, scope, limit_key, taken_at, percent, resets_at)
  SELECT 'codex', scope, limit_key, taken_at, percent, resets_at FROM codex_plan_usage_samples;

DROP TABLE plan_usage_status;
DROP TABLE plan_usage_samples;
DROP TABLE codex_plan_usage_status;
DROP TABLE codex_plan_usage_samples;
ALTER TABLE plan_usage_status_new RENAME TO plan_usage_status;
ALTER TABLE plan_usage_samples_new RENAME TO plan_usage_samples;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Rows of any provider but the two the old tables hold are dropped; the
-- Codex rows go back to the Codex pair.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE plan_usage_status_old (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    state          TEXT NOT NULL CHECK (state IN ('ok','stale','unavailable','error','disabled')),
    reason         TEXT NOT NULL DEFAULT '',
    plan           TEXT NOT NULL DEFAULT '',
    fetched_at     TEXT,
    last_error     TEXT NOT NULL DEFAULT '',
    last_error_at  TEXT,
    limits_json    TEXT NOT NULL DEFAULT '[]',
    breakdown_json TEXT NOT NULL DEFAULT '[]',
    updated_at     TEXT NOT NULL,
    plot_json      TEXT NOT NULL DEFAULT '{}',
    publication_proof TEXT NOT NULL DEFAULT ''
);
INSERT INTO plan_usage_status_old (id, state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof)
  SELECT 1, state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof
  FROM plan_usage_status WHERE provider = 'claude';

CREATE TABLE codex_plan_usage_status (
    id                     INTEGER PRIMARY KEY CHECK (id = 1),
    state                  TEXT NOT NULL CHECK (state IN ('ok','stale','unavailable','error','disabled')),
    reason                 TEXT NOT NULL DEFAULT '',
    plan                   TEXT NOT NULL DEFAULT '',
    fetched_at             TEXT,
    last_error             TEXT NOT NULL DEFAULT '',
    last_error_at          TEXT,
    limits_json            TEXT NOT NULL DEFAULT '[]',
    breakdown_json         TEXT NOT NULL DEFAULT '[]',
    updated_at             TEXT NOT NULL,
    plot_json              TEXT NOT NULL DEFAULT '{}',
    publication_proof      TEXT NOT NULL DEFAULT '',
    scope                  TEXT NOT NULL DEFAULT '',
    identity_known         INTEGER NOT NULL DEFAULT 0 CHECK (identity_known IN (0,1)),
    ordinary_usage_allowed INTEGER CHECK (ordinary_usage_allowed IN (0,1)),
    CHECK ((identity_known = 0 AND scope = '') OR (identity_known = 1 AND length(scope) = 64))
);
INSERT INTO codex_plan_usage_status (id, state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof, scope, identity_known, ordinary_usage_allowed)
  SELECT 1, state, reason, plan, fetched_at, last_error, last_error_at,
    limits_json, breakdown_json, updated_at, plot_json, publication_proof, scope, identity_known, ordinary_usage_allowed
  FROM plan_usage_status WHERE provider = 'codex';

CREATE TABLE plan_usage_samples_old (
    taken_at   TEXT NOT NULL,
    limit_key  TEXT NOT NULL,
    percent    REAL NOT NULL,
    resets_at  TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (limit_key, taken_at)
);
INSERT INTO plan_usage_samples_old (taken_at, limit_key, percent, resets_at)
  SELECT taken_at, limit_key, percent, resets_at FROM plan_usage_samples WHERE provider = 'claude' AND scope = '';

CREATE TABLE codex_plan_usage_samples (
    scope      TEXT NOT NULL CHECK (length(scope) = 64),
    limit_key  TEXT NOT NULL,
    taken_at   TEXT NOT NULL,
    percent    REAL NOT NULL CHECK (percent >= 0 AND percent <= 100),
    resets_at  TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (scope, limit_key, taken_at)
);
INSERT INTO codex_plan_usage_samples (scope, limit_key, taken_at, percent, resets_at)
  SELECT scope, limit_key, taken_at, percent, resets_at FROM plan_usage_samples
  WHERE provider = 'codex' AND length(scope) = 64;

DROP TABLE plan_usage_status;
DROP TABLE plan_usage_samples;
ALTER TABLE plan_usage_status_old RENAME TO plan_usage_status;
ALTER TABLE plan_usage_samples_old RENAME TO plan_usage_samples;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
