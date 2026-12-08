-- +goose NO TRANSACTION
-- +goose Up
-- Automation start form (spec docs/superpowers/specs/2026-12-08-automation-hotkeys-and-start-form-design.md §2,
-- plan docs/superpowers/plans/2026-12-08-automation-hotkeys-and-start-form.md Task 1).
--
-- 1. automation_runs.input_json: the values one manual run was started with
--    (a JSON object, NULL = no values were given).
-- 2. automation_runs.error_kind gains 'input' (a run whose values are missing
--    or no longer fit the form ends failed before its script starts).
-- 3. idx_automation_runs_queued_trigger gains AND input_json IS NULL: a run
--    with input is never coalesced, a run without input still coalesces only
--    with another queued run without input.
-- automations.inputs_json is 00222, an ordinary transactional migration.
--
-- Rerun-safe: should the process die after COMMIT but before goose records
-- this version, the next open runs it again over the already rebuilt table —
-- the copy names its columns, so it works, and input_json is still NULL in
-- every row then (nothing writes it before the migrations finish).
--
-- SQLite cannot change a CHECK or an index predicate in place, so
-- automation_runs is rebuilt with every row, its id and its AUTOINCREMENT
-- high-water mark (sqlite_sequence carry). It is the parent of ON DELETE
-- CASCADE / SET NULL children (steps, replay log, outputs, owner asks,
-- terminal sessions, rerun_of), so foreign keys are OFF around the dance:
-- the DROP must fire no cascade. The pragma cannot change inside a
-- transaction, so it stays outside the explicit BEGIN … COMMIT that makes the
-- rebuild one unit, run as one goose statement (StatementBegin … StatementEnd)
-- because the driver discards a connection left inside a transaction between
-- execs (internal/sqlcipher/wt_session.go). The other indexes and the replay
-- cleanup trigger are carried verbatim from 00150; live_slack from 00188.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE automation_runs_new (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id     INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    trigger           TEXT NOT NULL CHECK (trigger IN ('schedule','catch_up','button','event','manual','dry_run','reply','sync')),
    scheduled_for     TEXT,
    event_cycle       TEXT,
    event_json        TEXT NOT NULL DEFAULT '',
    rerun_of          INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL,
    status            TEXT NOT NULL DEFAULT 'queued'
                      CHECK (status IN ('queued','running','waiting','succeeded','failed','budget_exceeded',
                                        'timed_out','cancelled','expired')),
    waiting_reason    TEXT NOT NULL DEFAULT '' CHECK (waiting_reason IN ('','approval','ask','session','app')),
    recipe_hash       TEXT NOT NULL DEFAULT '',
    recipe_snapshot   TEXT NOT NULL DEFAULT '',
    budget_tokens     INTEGER NOT NULL DEFAULT 0,
    budget_minutes    INTEGER NOT NULL DEFAULT 0,
    input_tokens      INTEGER NOT NULL DEFAULT 0,
    output_tokens     INTEGER NOT NULL DEFAULT 0,
    tokens_estimated  INTEGER NOT NULL DEFAULT 0,
    reported_cost_usd REAL,
    active_ms         INTEGER NOT NULL DEFAULT 0,
    error             TEXT NOT NULL DEFAULT '',
    error_kind        TEXT NOT NULL DEFAULT ''
                      CHECK (error_kind IN ('','script','permission','budget','daily_cap','timeout','interrupted',
                                            'not_runnable','expired','cancelled','backend','input')),
    summary           TEXT NOT NULL DEFAULT '',
    queued_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    started_at        TEXT,
    finished_at       TEXT,
    resume_pending    INTEGER NOT NULL DEFAULT 0 CHECK (resume_pending IN (0, 1)),
    not_resumable     INTEGER NOT NULL DEFAULT 0 CHECK (not_resumable IN (0, 1)),
    random_seed       INTEGER NOT NULL DEFAULT 0,
    live_slack        INTEGER NOT NULL DEFAULT 0,
    input_json        TEXT
);
INSERT INTO automation_runs_new (id, automation_id, trigger, scheduled_for, event_cycle, event_json, rerun_of, status,
    waiting_reason, recipe_hash, recipe_snapshot, budget_tokens, budget_minutes, input_tokens, output_tokens,
    tokens_estimated, reported_cost_usd, active_ms, error, error_kind, summary, queued_at, started_at, finished_at,
    resume_pending, not_resumable, random_seed, live_slack)
SELECT id, automation_id, trigger, scheduled_for, event_cycle, event_json, rerun_of, status,
    waiting_reason, recipe_hash, recipe_snapshot, budget_tokens, budget_minutes, input_tokens, output_tokens,
    tokens_estimated, reported_cost_usd, active_ms, error, error_kind, summary, queued_at, started_at, finished_at,
    resume_pending, not_resumable, random_seed, live_slack
FROM automation_runs;
DELETE FROM sqlite_sequence WHERE name = 'automation_runs_new';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'automation_runs_new', seq FROM sqlite_sequence WHERE name = 'automation_runs';
DROP TABLE automation_runs;
ALTER TABLE automation_runs_new RENAME TO automation_runs;

CREATE INDEX IF NOT EXISTS idx_automation_runs_automation_status ON automation_runs(automation_id, status);
CREATE INDEX IF NOT EXISTS idx_automation_runs_status_queued ON automation_runs(status, queued_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_event_cycle ON automation_runs(automation_id, event_cycle)
    WHERE event_cycle IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_queued_trigger ON automation_runs(automation_id, trigger)
    WHERE status = 'queued' AND trigger <> 'reply' AND input_json IS NULL;
CREATE INDEX IF NOT EXISTS idx_automation_runs_rerun_of ON automation_runs(rerun_of);
CREATE INDEX IF NOT EXISTS idx_automation_runs_started_at ON automation_runs(started_at);

CREATE TRIGGER IF NOT EXISTS automation_runs_replay_cleanup AFTER UPDATE OF status ON automation_runs
WHEN NEW.status NOT IN ('queued','running','waiting')
BEGIN
    DELETE FROM automation_run_replay WHERE run_id = NEW.id;
    UPDATE automation_runs SET resume_pending = 0 WHERE id = NEW.id AND resume_pending = 1;
END;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Every row is kept; first the rows are made to fit the old constraints: an
-- input failure reads as not_runnable, and of the queued runs of one
-- (automation, trigger) other than reply runs only the oldest stays queued
-- (the old index allows one, whatever its input), the others end cancelled.
-- input_json is dropped. As in Up, one explicit transaction
-- inside the foreign_keys pragmas.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

UPDATE automation_runs SET error_kind = 'not_runnable' WHERE error_kind = 'input';
UPDATE automation_runs
SET status = 'cancelled', error_kind = 'cancelled', finished_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
WHERE id IN (
    SELECT id FROM (
        SELECT id, ROW_NUMBER() OVER (PARTITION BY automation_id, trigger ORDER BY queued_at, id) AS n
        FROM automation_runs
        WHERE status = 'queued' AND trigger <> 'reply'
    ) WHERE n > 1
);

CREATE TABLE automation_runs_old (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id     INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    trigger           TEXT NOT NULL CHECK (trigger IN ('schedule','catch_up','button','event','manual','dry_run','reply','sync')),
    scheduled_for     TEXT,
    event_cycle       TEXT,
    event_json        TEXT NOT NULL DEFAULT '',
    rerun_of          INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL,
    status            TEXT NOT NULL DEFAULT 'queued'
                      CHECK (status IN ('queued','running','waiting','succeeded','failed','budget_exceeded',
                                        'timed_out','cancelled','expired')),
    waiting_reason    TEXT NOT NULL DEFAULT '' CHECK (waiting_reason IN ('','approval','ask','session','app')),
    recipe_hash       TEXT NOT NULL DEFAULT '',
    recipe_snapshot   TEXT NOT NULL DEFAULT '',
    budget_tokens     INTEGER NOT NULL DEFAULT 0,
    budget_minutes    INTEGER NOT NULL DEFAULT 0,
    input_tokens      INTEGER NOT NULL DEFAULT 0,
    output_tokens     INTEGER NOT NULL DEFAULT 0,
    tokens_estimated  INTEGER NOT NULL DEFAULT 0,
    reported_cost_usd REAL,
    active_ms         INTEGER NOT NULL DEFAULT 0,
    error             TEXT NOT NULL DEFAULT '',
    error_kind        TEXT NOT NULL DEFAULT ''
                      CHECK (error_kind IN ('','script','permission','budget','daily_cap','timeout','interrupted',
                                            'not_runnable','expired','cancelled','backend')),
    summary           TEXT NOT NULL DEFAULT '',
    queued_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    started_at        TEXT,
    finished_at       TEXT,
    resume_pending    INTEGER NOT NULL DEFAULT 0 CHECK (resume_pending IN (0, 1)),
    not_resumable     INTEGER NOT NULL DEFAULT 0 CHECK (not_resumable IN (0, 1)),
    random_seed       INTEGER NOT NULL DEFAULT 0,
    live_slack        INTEGER NOT NULL DEFAULT 0
);
INSERT INTO automation_runs_old (id, automation_id, trigger, scheduled_for, event_cycle, event_json, rerun_of, status,
    waiting_reason, recipe_hash, recipe_snapshot, budget_tokens, budget_minutes, input_tokens, output_tokens,
    tokens_estimated, reported_cost_usd, active_ms, error, error_kind, summary, queued_at, started_at, finished_at,
    resume_pending, not_resumable, random_seed, live_slack)
SELECT id, automation_id, trigger, scheduled_for, event_cycle, event_json, rerun_of, status,
    waiting_reason, recipe_hash, recipe_snapshot, budget_tokens, budget_minutes, input_tokens, output_tokens,
    tokens_estimated, reported_cost_usd, active_ms, error, error_kind, summary, queued_at, started_at, finished_at,
    resume_pending, not_resumable, random_seed, live_slack
FROM automation_runs;
DELETE FROM sqlite_sequence WHERE name = 'automation_runs_old';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'automation_runs_old', seq FROM sqlite_sequence WHERE name = 'automation_runs';
DROP TABLE automation_runs;
ALTER TABLE automation_runs_old RENAME TO automation_runs;

CREATE INDEX IF NOT EXISTS idx_automation_runs_automation_status ON automation_runs(automation_id, status);
CREATE INDEX IF NOT EXISTS idx_automation_runs_status_queued ON automation_runs(status, queued_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_event_cycle ON automation_runs(automation_id, event_cycle)
    WHERE event_cycle IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_queued_trigger ON automation_runs(automation_id, trigger)
    WHERE status = 'queued' AND trigger <> 'reply';
CREATE INDEX IF NOT EXISTS idx_automation_runs_rerun_of ON automation_runs(rerun_of);
CREATE INDEX IF NOT EXISTS idx_automation_runs_started_at ON automation_runs(started_at);

CREATE TRIGGER IF NOT EXISTS automation_runs_replay_cleanup AFTER UPDATE OF status ON automation_runs
WHEN NEW.status NOT IN ('queued','running','waiting')
BEGIN
    DELETE FROM automation_run_replay WHERE run_id = NEW.id;
    UPDATE automation_runs SET resume_pending = 0 WHERE id = NEW.id AND resume_pending = 1;
END;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
