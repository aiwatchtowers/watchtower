-- +goose Up
-- Watchman mode (#2732, spec 2026-12-09-watchman-mode-design.md §1): the goal
-- and acceptance criteria of a target, and the Undo copy of a Take back.
CREATE TABLE watchman_goals (
    target_id      INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    goal           TEXT NOT NULL,              -- trimmed, 1..500 runes
    revision       INTEGER NOT NULL DEFAULT 1, -- bumped by every owner write of goal or criteria
    updated_at     TEXT NOT NULL,              -- RFC 3339 UTC, as every time here unless noted
    updated_by     TEXT NOT NULL CHECK (updated_by IN ('owner_ui','owner_chat','owner_phone','orchestrator')),
    judge_due_at   TEXT,                       -- set by a trigger (spec §5); NULL = nothing to judge
    judge_failures INTEGER NOT NULL DEFAULT 0, -- reset to 0 by a successful run
    judge_runs_day TEXT,                       -- local date of the counter below
    judge_runs     INTEGER NOT NULL DEFAULT 0, -- runs on judge_runs_day; cap 12 a day per goal
    judged_at      TEXT,
    reached_at     TEXT                        -- set by goal reached (spec §5), cleared by any owner write of the goal
);

CREATE TABLE watchman_criteria (
    id        INTEGER PRIMARY KEY,
    target_id INTEGER NOT NULL REFERENCES watchman_goals(target_id) ON DELETE CASCADE,
    pos       INTEGER NOT NULL,
    text      TEXT NOT NULL,                   -- trimmed, 1..300 runes; at most 12 per goal
    verdict   TEXT NOT NULL DEFAULT 'open' CHECK (verdict IN ('open','met','not_met')),
    why       TEXT NOT NULL DEFAULT '',
    evidence  TEXT NOT NULL DEFAULT '[]',      -- JSON [{kind: commit|test|file|review|target, ref, label}]
    judged_at TEXT,
    UNIQUE (target_id, pos)
);

-- Append-only: a criterion's History and the timeline. No FK: the daemon's
-- upkeep prunes the events of a goal that is gone.
CREATE TABLE watchman_criterion_events (
    id           INTEGER PRIMARY KEY,
    target_id    INTEGER NOT NULL,
    criterion_id INTEGER NOT NULL,
    at           TEXT NOT NULL,
    verdict      TEXT NOT NULL,
    why          TEXT NOT NULL DEFAULT '',
    evidence     TEXT NOT NULL DEFAULT '[]',
    by           TEXT NOT NULL CHECK (by IN ('judge','owner_edit'))
);
CREATE INDEX watchman_criterion_events_target ON watchman_criterion_events(target_id, at);

-- What Undo of a Take back restores; one per session, kept 38 s.
CREATE TABLE watchman_takebacks (
    session_id INTEGER PRIMARY KEY,
    scope      TEXT NOT NULL,                  -- the deleted watchman_arming row
    ref_id     INTEGER NOT NULL,
    armed_by   TEXT NOT NULL,
    taken_at   TEXT NOT NULL                   -- UTC, fixed-width nanoseconds (sorts as text)
);

-- The trigger below runs for every deleted target.
CREATE INDEX idx_chat_conversations_watchman_goal ON chat_conversations(context_id) WHERE context_type = 'watchman_goal';

-- A target's Watchman chat (context_id = the target id) and its queued
-- drafts go with the target, a workbench's cascade included.
-- +goose StatementBegin
CREATE TRIGGER targets_watchman_chat_ad AFTER DELETE ON targets
BEGIN
    DELETE FROM chat_conversations WHERE context_type = 'watchman_goal' AND context_id = CAST(OLD.id AS TEXT);
    DELETE FROM chat_queued_drafts
    WHERE substr(surface_key, 1, length('watchman_goal.' || OLD.id || '.')) = 'watchman_goal.' || OLD.id || '.';
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER targets_watchman_chat_ad;
DROP INDEX idx_chat_conversations_watchman_goal;
DROP TABLE watchman_takebacks;
DROP TABLE watchman_criterion_events;
DROP TABLE watchman_criteria;
DROP TABLE watchman_goals;
