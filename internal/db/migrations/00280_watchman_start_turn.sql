-- +goose NO TRANSACTION
-- +goose Up
-- The start turn of a goal handed to Watchman (spec 2026-12-29 §3.2, D20): the
-- first check-in may write the goal and the criteria once by itself.
-- watchman_goals gains start_done_at ('' = the start turn is still ahead),
-- start_wrote_at ('' = no start turn wrote the goal; an owner's write never
-- clears it) and start_tasks_state (the reminder about tasks: '', reminded,
-- closed), and
-- updated_by and the criterion events' by gain 'watchman_start', so a rewrite of
-- his is never shown as the owner's edit.
--
-- A goal that exists already had its chat and its check-ins: its start turn
-- counts as done now and its tasks as asked about, so nothing on it changes by
-- itself after the update. No start turn ever wrote it: start_wrote_at is ''.
--
-- Both CHECKs need a rebuild. watchman_criteria references watchman_goals, so
-- foreign keys are off (outside any transaction); each table is replaced in one
-- transaction, so a failure part-way leaves both as they were.
PRAGMA foreign_keys = OFF;

-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE watchman_goals_new (
    target_id      INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    goal           TEXT NOT NULL,
    revision       INTEGER NOT NULL DEFAULT 1,
    updated_at     TEXT NOT NULL,
    updated_by     TEXT NOT NULL CHECK (updated_by IN ('owner_ui','owner_chat','owner_phone','orchestrator','watchman_start')),
    judge_due_at   TEXT,
    judge_failures INTEGER NOT NULL DEFAULT 0,
    judge_runs_day TEXT,
    judge_runs     INTEGER NOT NULL DEFAULT 0,
    judged_at      TEXT,
    reached_at     TEXT,
    checkin_due_at TEXT,
    checkin_slot   TEXT,
    checkin_failures INTEGER NOT NULL DEFAULT 0,
    checkin_at     TEXT,
    checkin_ask_id INTEGER,
    checkin_reply_id INTEGER,
    checkin_armed_at TEXT,
    checkin_digest  TEXT NOT NULL DEFAULT '',
    checkin_pr_seen TEXT NOT NULL DEFAULT '',
    start_done_at   TEXT NOT NULL DEFAULT '',
    start_wrote_at  TEXT NOT NULL DEFAULT '',
    start_tasks_state TEXT NOT NULL DEFAULT '' CHECK (start_tasks_state IN ('','reminded','closed'))
);
INSERT INTO watchman_goals_new (target_id, goal, revision, updated_at, updated_by, judge_due_at, judge_failures, judge_runs_day,
    judge_runs, judged_at, reached_at, checkin_due_at, checkin_slot, checkin_failures, checkin_at, checkin_ask_id, checkin_reply_id,
    checkin_armed_at, checkin_digest, checkin_pr_seen, start_done_at, start_wrote_at, start_tasks_state)
SELECT target_id, goal, revision, updated_at, updated_by, judge_due_at, judge_failures, judge_runs_day,
    judge_runs, judged_at, reached_at, checkin_due_at, checkin_slot, checkin_failures, checkin_at, checkin_ask_id, checkin_reply_id,
    checkin_armed_at, checkin_digest, checkin_pr_seen, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), '', 'closed'
FROM watchman_goals;
DROP TABLE watchman_goals;
ALTER TABLE watchman_goals_new RENAME TO watchman_goals;

CREATE TABLE watchman_criterion_events_new (
    id           INTEGER PRIMARY KEY,
    target_id    INTEGER NOT NULL,
    criterion_id INTEGER NOT NULL,
    at           TEXT NOT NULL,
    verdict      TEXT NOT NULL,
    why          TEXT NOT NULL DEFAULT '',
    evidence     TEXT NOT NULL DEFAULT '[]',
    by           TEXT NOT NULL CHECK (by IN ('judge','owner_edit','watchman_start'))
);
INSERT INTO watchman_criterion_events_new (id, target_id, criterion_id, at, verdict, why, evidence, by)
SELECT id, target_id, criterion_id, at, verdict, why, evidence, by FROM watchman_criterion_events;
DROP TABLE watchman_criterion_events;
ALTER TABLE watchman_criterion_events_new RENAME TO watchman_criterion_events;
CREATE INDEX watchman_criterion_events_target ON watchman_criterion_events(target_id, at);
COMMIT;
-- +goose StatementEnd

PRAGMA foreign_keys = ON;

-- +goose Down
-- The older schema has no name for the start turn: its goal write becomes the
-- orchestrator's, its criterion rows the judge's (never the owner's).
PRAGMA foreign_keys = OFF;

-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE watchman_goals_old (
    target_id      INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    goal           TEXT NOT NULL,
    revision       INTEGER NOT NULL DEFAULT 1,
    updated_at     TEXT NOT NULL,
    updated_by     TEXT NOT NULL CHECK (updated_by IN ('owner_ui','owner_chat','owner_phone','orchestrator')),
    judge_due_at   TEXT,
    judge_failures INTEGER NOT NULL DEFAULT 0,
    judge_runs_day TEXT,
    judge_runs     INTEGER NOT NULL DEFAULT 0,
    judged_at      TEXT,
    reached_at     TEXT,
    checkin_due_at TEXT,
    checkin_slot   TEXT,
    checkin_failures INTEGER NOT NULL DEFAULT 0,
    checkin_at     TEXT,
    checkin_ask_id INTEGER,
    checkin_reply_id INTEGER,
    checkin_armed_at TEXT,
    checkin_digest  TEXT NOT NULL DEFAULT '',
    checkin_pr_seen TEXT NOT NULL DEFAULT ''
);
INSERT INTO watchman_goals_old (target_id, goal, revision, updated_at, updated_by, judge_due_at, judge_failures, judge_runs_day,
    judge_runs, judged_at, reached_at, checkin_due_at, checkin_slot, checkin_failures, checkin_at, checkin_ask_id, checkin_reply_id,
    checkin_armed_at, checkin_digest, checkin_pr_seen)
SELECT target_id, goal, revision, updated_at, CASE updated_by WHEN 'watchman_start' THEN 'orchestrator' ELSE updated_by END,
    judge_due_at, judge_failures, judge_runs_day,
    judge_runs, judged_at, reached_at, checkin_due_at, checkin_slot, checkin_failures, checkin_at, checkin_ask_id, checkin_reply_id,
    checkin_armed_at, checkin_digest, checkin_pr_seen
FROM watchman_goals;
DROP TABLE watchman_goals;
ALTER TABLE watchman_goals_old RENAME TO watchman_goals;

CREATE TABLE watchman_criterion_events_old (
    id           INTEGER PRIMARY KEY,
    target_id    INTEGER NOT NULL,
    criterion_id INTEGER NOT NULL,
    at           TEXT NOT NULL,
    verdict      TEXT NOT NULL,
    why          TEXT NOT NULL DEFAULT '',
    evidence     TEXT NOT NULL DEFAULT '[]',
    by           TEXT NOT NULL CHECK (by IN ('judge','owner_edit'))
);
INSERT INTO watchman_criterion_events_old (id, target_id, criterion_id, at, verdict, why, evidence, by)
SELECT id, target_id, criterion_id, at, verdict, why, evidence, CASE by WHEN 'watchman_start' THEN 'judge' ELSE by END
FROM watchman_criterion_events;
DROP TABLE watchman_criterion_events;
ALTER TABLE watchman_criterion_events_old RENAME TO watchman_criterion_events;
CREATE INDEX watchman_criterion_events_target ON watchman_criterion_events(target_id, at);
COMMIT;
-- +goose StatementEnd

PRAGMA foreign_keys = ON;
