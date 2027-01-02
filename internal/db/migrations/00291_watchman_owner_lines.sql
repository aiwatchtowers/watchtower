-- +goose Up
-- What the owner wrote in the sessions Watchman covers (#1509, spec
-- 2026-12-31-watchman-sub-sessions-view, Part 4).
-- No foreign key to terminal_sessions: the rows outlive a closed or deleted
-- session, and the upkeep removes them when no goal handed over is left above
-- it (PruneOwnerLines). Times are UTC with fixed-width nanoseconds (sort as
-- text).
CREATE TABLE watchman_owner_sessions (
    session_id        INTEGER PRIMARY KEY,
    workbench_id      INTEGER NOT NULL,
    title             TEXT NOT NULL DEFAULT '',
    target_id         INTEGER NOT NULL DEFAULT 0,   -- 0 = none
    parent_session_id INTEGER NOT NULL DEFAULT 0,   -- 0 = none
    restarted_from    INTEGER NOT NULL DEFAULT 0,   -- terminal_sessions.restarted_from, kept once the session is deleted; 0 = none
    goal_targets      TEXT NOT NULL DEFAULT '[]',   -- JSON array: the targets of the goals over the session, nearest first
    conversations     TEXT NOT NULL DEFAULT '{}',   -- JSON: conversation id -> {"cursor", "read_at", "complete", "current", "gone_at", "another", "begun"}; all but "complete" are left out when empty or false
    since             TEXT NOT NULL,                -- the earliest hand-over its lines were read with
    read_to           TEXT NOT NULL DEFAULT '',     -- the newest entry read, of any kind; '' = nothing read yet
    first_saved_at    TEXT NOT NULL,
    saved_at          TEXT NOT NULL DEFAULT ''      -- the last save in which every conversation was read or known; '' = none
);

CREATE TABLE watchman_owner_lines (
    id         INTEGER PRIMARY KEY,                 -- the order of saving
    session_id INTEGER NOT NULL,
    conv       TEXT NOT NULL,
    entry_id   TEXT NOT NULL,
    at         TEXT NOT NULL,
    text       TEXT NOT NULL,                       -- secrets redacted
    UNIQUE (session_id, conv, entry_id)
);

-- What an approval of a branch had read: in each session its review covered,
-- the lines up to read_to.
CREATE TABLE watchman_owner_reads (
    round_id     INTEGER NOT NULL,                  -- review_rounds id, no FK
    workbench_id INTEGER NOT NULL,
    folder_root  TEXT NOT NULL,
    branch       TEXT NOT NULL,
    session_id   INTEGER NOT NULL,
    read_to      TEXT NOT NULL,
    PRIMARY KEY (round_id, session_id)
);

-- start_prompt_sha256: the prompt the session was started with, when somebody
-- else than the owner wrote it, as a hash (sessionfeed.PromptHash), so the first
-- line of its transcript can be told from his. NULL = he wrote it, there was
-- none, or nobody recorded it (every session started before this column).
ALTER TABLE terminal_sessions ADD COLUMN start_prompt_sha256 TEXT;

-- restarted_from: the session this one was started in the place of, by any
-- restart. No foreign key: the number stays when that session is deleted (ids
-- are never used again), and still leads to what is saved of it. NULL = none, or
-- restarted before this column.
ALTER TABLE terminal_sessions ADD COLUMN restarted_from INTEGER;

-- +goose Down
ALTER TABLE terminal_sessions DROP COLUMN restarted_from;
ALTER TABLE terminal_sessions DROP COLUMN start_prompt_sha256;
DROP TABLE watchman_owner_reads;
DROP TABLE watchman_owner_lines;
DROP TABLE watchman_owner_sessions;
