-- +goose NO TRANSACTION
-- +goose Up
-- Harness modules, phase 0 (plan docs/superpowers/plans/2026-12-13-harness-modules-phase0.md
-- Task 8, spec 2026-12-13-harness-modules-design §5).
--
-- terminal_sessions is agent-neutral: claude_session_id becomes
-- agent_session_id (it always held the session id of whichever agent ran,
-- Claude Code or Codex), and the CHECKs that named the agents go — kind
-- IN ('claude','codex','shell') and "a claude row has a session id". Which
-- kinds exist is Go's to say: createTerminalSession refuses a kind the
-- harness registry does not know (db.RegisterKindValidator).
--
-- Neither the hub nor the phone reads the column (the hub never publishes it;
-- WatchtowerKit, WatchtowerMobile and WatchtowerInterface never name it).
--
-- One compatibility alias stays: claude_session_id, a VIRTUAL generated
-- column that reads agent_session_id. A process built before 00262 keeps
-- running through an update: the session host the new app adopts (PROJ-20)
-- with its rollout watch (GetCodexWatchRow, SetAgentWatchIssue and the
-- failed/aborted-turn writes, all of which only read the column or filter on
-- it), and the MCP servers of agents that host started. Their SQL still
-- names claude_session_id; without the alias each tick fails, the run stays
-- reported watched and the app's bridge probe leaves it alone, so a failed
-- turn could stay "Working". The alias cannot be written (SQLite refuses an
-- UPDATE or INSERT naming a generated column), so an old binary's id write —
-- a SessionStart switch, a new row — fails loudly instead of writing a stale
-- column; no current writer has one. PRAGMA table_info does not list it, so
-- Go's HasColumns and schema checks see the neutral table; Swift's GRDB
-- db.columns(in:) reads table_xinfo and does list it, which nothing there
-- relies on. Go and Swift code never read it; a later migration drops it once no pre-00262 host can still
-- be running (a host exits 60 s after its last session is forgotten).
--
-- SQLite cannot drop a CHECK or rename a column used by a CHECK in place, so
-- the table is rebuilt with every row, its id and the AUTOINCREMENT mark.
-- terminal_sessions is the parent of many tables (ON DELETE CASCADE / SET
-- NULL), so foreign keys are OFF around the dance: the DROP must not cascade.
-- Ids are kept, so nothing is re-pointed. Its three triggers (00127, 00193)
-- name the column and are recreated on agent_session_id. The pragma cannot
-- change inside a transaction, so it stays outside the explicit BEGIN …
-- COMMIT that makes the rebuild one unit: a failure part-way (or the process
-- dying) leaves the old table as it was and the next Open re-runs it. The
-- transaction is one goose statement (StatementBegin … StatementEnd): the
-- driver discards a connection left inside a transaction between execs
-- (internal/sqlcipher/wt_session.go), which rolls it back.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE terminal_sessions_new (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id        INTEGER REFERENCES projects(id) ON DELETE CASCADE,
    kind              TEXT NOT NULL CHECK(kind <> ''),
    title             TEXT NOT NULL,
    title_source      TEXT NOT NULL DEFAULT 'auto' CHECK(title_source IN ('auto','ai','user')),
    target_id         INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    folder_path       TEXT NOT NULL,
    agent_session_id  TEXT,
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    last_active_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    closed_at         TEXT,
    agent_state       TEXT CHECK (agent_state IN ('working','waiting','approval')),
    agent_state_at    TEXT,
    finished_at       TEXT,
    finish_summary    TEXT NOT NULL DEFAULT '',
    agent_failed_at   TEXT,
    agent_error       TEXT NOT NULL DEFAULT '',
    agent_turn_end    INTEGER,
    agent_tool_run    INTEGER NOT NULL DEFAULT 0,
    agent_background  INTEGER CHECK (agent_background IS NULL OR agent_background >= 0),
    agent_background_at TEXT,
    chat_question     TEXT,
    chat_question_at  TEXT,
    agent_turns       TEXT,
    agent_transcript_path TEXT,
    agent_cwd         TEXT,
    agent_cwd_at      TEXT,
    cleanup_result    TEXT,
    cleanup_at        TEXT,
    worktree_branch   TEXT,
    worktree_base     TEXT,
    automation_run_id INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL,
    target_bound_at   TEXT,
    agent_watch_issue TEXT CHECK(agent_watch_issue IN ('missing','permission','compressed','unreadable')),
    agent_watch_issue_at TEXT,
    start_notice      TEXT,
    agent_background_shells INTEGER CHECK (agent_background_shells IS NULL OR agent_background_shells >= 0),
    delete_requested_at TEXT,
    workbench_folder_id INTEGER REFERENCES workbench_folders(id) ON DELETE SET NULL,
    parent_session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    launch_gen INTEGER NOT NULL DEFAULT 0,
    claude_session_id TEXT GENERATED ALWAYS AS (agent_session_id) VIRTUAL,
    CHECK (title != '' AND folder_path != '')
);
INSERT INTO terminal_sessions_new (
    id, project_id, kind, title, title_source, target_id, folder_path, agent_session_id, created_at,
    last_active_at, closed_at, agent_state, agent_state_at, finished_at, finish_summary,
    agent_failed_at, agent_error, agent_turn_end, agent_tool_run, agent_background,
    agent_background_at, chat_question, chat_question_at, agent_turns, agent_transcript_path,
    agent_cwd, agent_cwd_at, cleanup_result, cleanup_at, worktree_branch, worktree_base,
    automation_run_id, target_bound_at, agent_watch_issue, agent_watch_issue_at, start_notice,
    agent_background_shells, delete_requested_at, workbench_folder_id, parent_session_id, launch_gen)
SELECT
    id, project_id, kind, title, title_source, target_id, folder_path, claude_session_id, created_at,
    last_active_at, closed_at, agent_state, agent_state_at, finished_at, finish_summary,
    agent_failed_at, agent_error, agent_turn_end, agent_tool_run, agent_background,
    agent_background_at, chat_question, chat_question_at, agent_turns, agent_transcript_path,
    agent_cwd, agent_cwd_at, cleanup_result, cleanup_at, worktree_branch, worktree_base,
    automation_run_id, target_bound_at, agent_watch_issue, agent_watch_issue_at, start_notice,
    agent_background_shells, delete_requested_at, workbench_folder_id, parent_session_id, launch_gen
FROM terminal_sessions;
-- Carry the AUTOINCREMENT high-water mark: a deleted session's id is never
-- handed out again (tombstones and ledgers keep ids of deleted rows).
DELETE FROM sqlite_sequence WHERE name = 'terminal_sessions_new';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'terminal_sessions_new', seq FROM sqlite_sequence WHERE name = 'terminal_sessions';
DROP TABLE terminal_sessions;
ALTER TABLE terminal_sessions_new RENAME TO terminal_sessions;
CREATE INDEX idx_terminal_sessions_project ON terminal_sessions(project_id, last_active_at);
CREATE INDEX idx_terminal_sessions_target ON terminal_sessions(target_id);
CREATE INDEX idx_terminal_sessions_parent ON terminal_sessions(parent_session_id);
CREATE TRIGGER terminal_session_agent_sessions_ai AFTER INSERT ON terminal_sessions
WHEN NEW.agent_session_id IS NOT NULL
BEGIN
    INSERT OR IGNORE INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
    VALUES (NEW.id, NEW.agent_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER terminal_session_agent_sessions_au AFTER UPDATE OF agent_session_id ON terminal_sessions
WHEN NEW.agent_session_id IS NOT NULL
BEGIN
    INSERT OR IGNORE INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
    VALUES (NEW.id, NEW.agent_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER agent_session_tombstones_bd BEFORE DELETE ON terminal_sessions
BEGIN
    INSERT OR IGNORE INTO agent_session_tombstones (agent_session_id, deleted_at)
    SELECT agent_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now')
    FROM terminal_session_agent_sessions WHERE terminal_session_id = OLD.id;
    INSERT OR IGNORE INTO agent_session_tombstones (agent_session_id, deleted_at)
    SELECT OLD.agent_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now')
    WHERE OLD.agent_session_id IS NOT NULL;
END;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Back to the 00261 table. Rows the old CHECKs refuse — a kind other than
-- claude, codex or shell, or a claude row with no session id — are deleted
-- inside the rebuild's transaction, so a failure anywhere leaves every row
-- and link as it was. Foreign keys are off there, so the delete's actions
-- are done by hand: the rows go first (the tombstone trigger still reads
-- their ledger), then their CASCADE children are deleted and their SET NULL
-- references cleared, as ON DELETE would. The guard below aborts the Down
-- when a table this list does not know references terminal_sessions, and
-- the foreign-key check after the rebuild aborts it on any dangling link.
-- agent_log_sessions is listed with no statement and left out of that check:
-- a leftover of 00116 that moved to agentlog.db (#849). Nothing in this file
-- reads or writes it any more, and SQL cannot name a table that may be gone
-- (a file without it would fail the UPDATE), so a legacy row pointing at a
-- deleted session keeps its dangling id instead of the old SET NULL — dead
-- data, never worth aborting the Down for.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TEMP TABLE terminal_sessions_down_fk_known (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO terminal_sessions_down_fk_known
SELECT count(*) FROM sqlite_master m, pragma_foreign_key_list(m.name) f
WHERE m.type = 'table' AND f."table" = 'terminal_sessions'
  AND m.name || '.' || f."from" NOT IN (
    'owner_asks.session_id', 'owner_presence.session_id', 'review_notes.session_id',
    'review_rounds.session_id', 'session_decisions.session_id',
    'session_messages.from_session_id', 'session_messages.to_session_id',
    'terminal_sessions.parent_session_id',
    'permission_requests.terminal_session_id', 'session_outside_touches.session_id',
    'terminal_session_agent_sessions.terminal_session_id', 'terminal_session_targets.session_id',
    'terminal_session_worktrees.session_id', 'watchman_stalls.session_id',
    'watchman_lines.session_id',
    'channel_posts.from_session_id', 'channel_cursors.session_id',
    'session_claims.session_id', 'session_wakes.session_id',
    'agent_log_sessions.terminal_session_id');
DROP TABLE terminal_sessions_down_fk_known;

CREATE TEMP TABLE terminal_sessions_down_dropped AS SELECT id FROM terminal_sessions
WHERE kind NOT IN ('claude','codex','shell') OR (kind = 'claude' AND agent_session_id IS NULL);
DELETE FROM terminal_sessions WHERE id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM permission_requests WHERE terminal_session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM session_outside_touches WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM terminal_session_agent_sessions WHERE terminal_session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM terminal_session_targets WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM terminal_session_worktrees WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM watchman_stalls WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM channel_cursors WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM session_claims WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DELETE FROM session_wakes WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE channel_posts SET from_session_id = NULL WHERE from_session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE owner_asks SET session_id = NULL WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE owner_presence SET session_id = NULL WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE review_notes SET session_id = NULL WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE review_rounds SET session_id = NULL WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE watchman_lines SET session_id = NULL WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE session_decisions SET session_id = NULL WHERE session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE session_messages SET from_session_id = NULL WHERE from_session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE session_messages SET to_session_id = NULL WHERE to_session_id IN (SELECT id FROM terminal_sessions_down_dropped);
UPDATE terminal_sessions SET parent_session_id = NULL WHERE parent_session_id IN (SELECT id FROM terminal_sessions_down_dropped);
DROP TABLE terminal_sessions_down_dropped;

CREATE TABLE terminal_sessions_old (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id        INTEGER REFERENCES projects(id) ON DELETE CASCADE,
    kind              TEXT NOT NULL CHECK(kind IN ('claude','codex','shell')),
    title             TEXT NOT NULL,
    title_source      TEXT NOT NULL DEFAULT 'auto' CHECK(title_source IN ('auto','ai','user')),
    target_id         INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    folder_path       TEXT NOT NULL,
    claude_session_id TEXT,
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    last_active_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    closed_at         TEXT,
    agent_state       TEXT CHECK (agent_state IN ('working','waiting','approval')),
    agent_state_at    TEXT,
    finished_at       TEXT,
    finish_summary    TEXT NOT NULL DEFAULT '',
    agent_failed_at   TEXT,
    agent_error       TEXT NOT NULL DEFAULT '',
    agent_turn_end    INTEGER,
    agent_tool_run    INTEGER NOT NULL DEFAULT 0,
    agent_background  INTEGER CHECK (agent_background IS NULL OR agent_background >= 0),
    agent_background_at TEXT,
    chat_question     TEXT,
    chat_question_at  TEXT,
    agent_turns       TEXT,
    agent_transcript_path TEXT,
    agent_cwd         TEXT,
    agent_cwd_at      TEXT,
    cleanup_result    TEXT,
    cleanup_at        TEXT,
    worktree_branch   TEXT,
    worktree_base     TEXT,
    automation_run_id INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL,
    target_bound_at   TEXT,
    agent_watch_issue TEXT CHECK(agent_watch_issue IN ('missing','permission','compressed','unreadable')),
    agent_watch_issue_at TEXT,
    start_notice      TEXT,
    agent_background_shells INTEGER CHECK (agent_background_shells IS NULL OR agent_background_shells >= 0),
    delete_requested_at TEXT,
    workbench_folder_id INTEGER REFERENCES workbench_folders(id) ON DELETE SET NULL,
    parent_session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    launch_gen INTEGER NOT NULL DEFAULT 0,
    CHECK (title != '' AND folder_path != ''),
    CHECK (kind <> 'claude' OR claude_session_id IS NOT NULL)
);
INSERT INTO terminal_sessions_old (
    id, project_id, kind, title, title_source, target_id, folder_path, claude_session_id, created_at,
    last_active_at, closed_at, agent_state, agent_state_at, finished_at, finish_summary,
    agent_failed_at, agent_error, agent_turn_end, agent_tool_run, agent_background,
    agent_background_at, chat_question, chat_question_at, agent_turns, agent_transcript_path,
    agent_cwd, agent_cwd_at, cleanup_result, cleanup_at, worktree_branch, worktree_base,
    automation_run_id, target_bound_at, agent_watch_issue, agent_watch_issue_at, start_notice,
    agent_background_shells, delete_requested_at, workbench_folder_id, parent_session_id, launch_gen)
SELECT
    id, project_id, kind, title, title_source, target_id, folder_path, agent_session_id, created_at,
    last_active_at, closed_at, agent_state, agent_state_at, finished_at, finish_summary,
    agent_failed_at, agent_error, agent_turn_end, agent_tool_run, agent_background,
    agent_background_at, chat_question, chat_question_at, agent_turns, agent_transcript_path,
    agent_cwd, agent_cwd_at, cleanup_result, cleanup_at, worktree_branch, worktree_base,
    automation_run_id, target_bound_at, agent_watch_issue, agent_watch_issue_at, start_notice,
    agent_background_shells, delete_requested_at, workbench_folder_id, parent_session_id, launch_gen
FROM terminal_sessions;
-- Carry the AUTOINCREMENT high-water mark: a deleted session's id is never
-- handed out again (tombstones and ledgers keep ids of deleted rows).
DELETE FROM sqlite_sequence WHERE name = 'terminal_sessions_old';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'terminal_sessions_old', seq FROM sqlite_sequence WHERE name = 'terminal_sessions';
DROP TABLE terminal_sessions;
ALTER TABLE terminal_sessions_old RENAME TO terminal_sessions;
CREATE INDEX idx_terminal_sessions_project ON terminal_sessions(project_id, last_active_at);
CREATE INDEX idx_terminal_sessions_target ON terminal_sessions(target_id);
CREATE INDEX idx_terminal_sessions_parent ON terminal_sessions(parent_session_id);
CREATE TRIGGER terminal_session_agent_sessions_ai AFTER INSERT ON terminal_sessions
WHEN NEW.claude_session_id IS NOT NULL
BEGIN
    INSERT OR IGNORE INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
    VALUES (NEW.id, NEW.claude_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER terminal_session_agent_sessions_au AFTER UPDATE OF claude_session_id ON terminal_sessions
WHEN NEW.claude_session_id IS NOT NULL
BEGIN
    INSERT OR IGNORE INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
    VALUES (NEW.id, NEW.claude_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER agent_session_tombstones_bd BEFORE DELETE ON terminal_sessions
BEGIN
    INSERT OR IGNORE INTO agent_session_tombstones (agent_session_id, deleted_at)
    SELECT agent_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now')
    FROM terminal_session_agent_sessions WHERE terminal_session_id = OLD.id;
    INSERT OR IGNORE INTO agent_session_tombstones (agent_session_id, deleted_at)
    SELECT OLD.claude_session_id, strftime('%Y-%m-%dT%H:%M:%SZ','now')
    WHERE OLD.claude_session_id IS NOT NULL;
END;

CREATE TEMP TABLE terminal_sessions_down_fk_guard (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO terminal_sessions_down_fk_guard
SELECT count(*) FROM sqlite_master m, pragma_foreign_key_check(m.name) c
WHERE m.type = 'table' AND c."parent" = 'terminal_sessions' AND m.name <> 'agent_log_sessions';
DROP TABLE terminal_sessions_down_fk_guard;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
