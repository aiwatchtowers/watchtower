-- +goose NO TRANSACTION
-- +goose Up
-- Watchman autofinish (spec 2026-12-01-watchman-autofinish-design.md, Data).
-- watchman_items gains kinds merge/relevance/drive, ref kinds target/start, the
-- state waiting_fix, the outcomes merged/deferred_to_end/overridden and the
-- columns approved_head, fix_reason, fix_head, fix_requests, fix_requested_at,
-- workbench_folder_id: SQLite cannot
-- change a CHECK in place, so the table is rebuilt with every row, its id and
-- its AUTOINCREMENT high-water mark (sqlite_sequence carry) and its three
-- indexes. One transaction as one goose statement (see 00150); foreign keys
-- are OFF around it so the DROP fires no cascade (nothing references the table).
-- watchman_relevance: the last relevance verdict per leaf (owner_kept = the
-- owner reopened it, Watchman never closes it again). watchman_starts: the
-- automatic starts per target (drive / fix / restart), counted per day.
-- (watchman_stalls.restarted_from is its own migration, 00216: this one runs
-- outside a goose transaction, so a replay after a crash must not repeat an
-- ALTER.)
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;
CREATE TABLE watchman_items_new (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id    INTEGER,
    target_id     INTEGER,
    kind          TEXT NOT NULL CHECK (kind IN ('ask','review_doc','check','handover','permission','review_code','guard','stall','merge','relevance','drive')),
    ref_kind      TEXT NOT NULL CHECK (ref_kind IN ('ask','permission','session','round','guard','target','start')),
    ref_id        INTEGER NOT NULL,
    state         TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','deciding','waiting_fix','done')),
    outcome       TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('','answered','handed','parked','owner_first','approved','changes','superseded','merged','deferred_to_end','overridden')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    lease_until   TEXT,
    not_before    TEXT,
    question      TEXT NOT NULL DEFAULT '',  -- redacted, at most 2048 runes
    choice        TEXT NOT NULL DEFAULT '',
    rationale     TEXT NOT NULL DEFAULT '',
    precedent_ids TEXT NOT NULL DEFAULT '[]',  -- JSON array of watchman_precedents ids
    confidence    TEXT NOT NULL DEFAULT '',
    importance    TEXT NOT NULL DEFAULT '',
    category      TEXT NOT NULL DEFAULT '',
    unsure        INTEGER NOT NULL DEFAULT 1 CHECK (unsure IN (0, 1)),  -- every twin decision is journalled unsure (D43)
    park_reason   TEXT NOT NULL DEFAULT '',
    delivery      TEXT NOT NULL DEFAULT '',
    round_id      INTEGER,
    cost_usd      REAL NOT NULL DEFAULT 0,
    error         TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    decided_at    TEXT,
    feedback      TEXT NOT NULL DEFAULT '' CHECK (feedback IN ('','ok','corrected')),  -- written by the Desktop only
    feedback_text TEXT NOT NULL DEFAULT '',
    feedback_at   TEXT,
    check_done_at TEXT,
    owner_done_at TEXT,
    correction_sent_at TEXT,
    moves         INTEGER,
    approved_head TEXT NOT NULL DEFAULT '',
    fix_reason    TEXT NOT NULL DEFAULT '',
    fix_head      TEXT NOT NULL DEFAULT '',
    fix_requests  INTEGER NOT NULL DEFAULT 0,
    fix_requested_at TEXT,
    workbench_folder_id INTEGER,  -- merge: the item's repository, read once at queue time (NULL = the home folder)
    UNIQUE (ref_kind, ref_id, kind)
);
INSERT INTO watchman_items_new (id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, attempts, lease_until, not_before, question, choice, rationale, precedent_ids, confidence, importance, category, unsure, park_reason, delivery, round_id, cost_usd, error, created_at, decided_at, feedback, feedback_text, feedback_at, check_done_at, owner_done_at, correction_sent_at, moves)
    SELECT id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, attempts, lease_until, not_before, question, choice, rationale, precedent_ids, confidence, importance, category, unsure, park_reason, delivery, round_id, cost_usd, error, created_at, decided_at, feedback, feedback_text, feedback_at, check_done_at, owner_done_at, correction_sent_at, moves FROM watchman_items;
DELETE FROM sqlite_sequence WHERE name = 'watchman_items_new';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'watchman_items_new', seq FROM sqlite_sequence WHERE name = 'watchman_items';
DROP TABLE watchman_items;
ALTER TABLE watchman_items_new RENAME TO watchman_items;
CREATE INDEX IF NOT EXISTS idx_watchman_items_queue ON watchman_items(state, not_before);
CREATE INDEX IF NOT EXISTS idx_watchman_items_wb ON watchman_items(workbench_id, created_at);
CREATE INDEX IF NOT EXISTS idx_watchman_items_created ON watchman_items(created_at);
CREATE TABLE IF NOT EXISTS watchman_relevance (
    target_id     INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    main_head     TEXT NOT NULL,
    verdict       TEXT NOT NULL CHECK (verdict IN ('current','done_already','obsolete')),
    reason        TEXT NOT NULL DEFAULT '',
    commits       TEXT NOT NULL DEFAULT '',
    closed_status TEXT NOT NULL DEFAULT '',
    closed_history_id INTEGER NOT NULL DEFAULT 0,  -- the target_status_history row Watchman's close wrote; Undo only reverses that row
    owner_kept    INTEGER NOT NULL DEFAULT 0,  -- 1: the owner reopened the leaf; Watchman never closes it again
    checked_at    TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS watchman_starts (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    target_id  INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    cause      TEXT NOT NULL CHECK (cause IN ('drive','fix','restart')),
    item_id    INTEGER NOT NULL DEFAULT 0,
    session_id INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    ok         INTEGER NOT NULL DEFAULT 0,
    replaces_session_id INTEGER NOT NULL DEFAULT 0,
    failed     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_watchman_starts_target ON watchman_starts(target_id, started_at);
COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- The new kinds, states and outcomes cannot live in the old table: they go
-- with the new tables (restarted_from goes with 00216's Down).
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;
DROP TABLE IF EXISTS watchman_starts;
DROP TABLE IF EXISTS watchman_relevance;
DELETE FROM watchman_items WHERE kind IN ('merge','relevance','drive') OR ref_kind IN ('target','start')
    OR state = 'waiting_fix' OR outcome IN ('merged','deferred_to_end','overridden');
CREATE TABLE watchman_items_new (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id    INTEGER,
    target_id     INTEGER,
    kind          TEXT NOT NULL CHECK (kind IN ('ask','review_doc','check','handover','permission','review_code','guard','stall')),
    ref_kind      TEXT NOT NULL CHECK (ref_kind IN ('ask','permission','session','round','guard')),
    ref_id        INTEGER NOT NULL,
    state         TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','deciding','done')),
    outcome       TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('','answered','handed','parked','owner_first','approved','changes','superseded')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    lease_until   TEXT,
    not_before    TEXT,
    question      TEXT NOT NULL DEFAULT '',  -- redacted, at most 2048 runes
    choice        TEXT NOT NULL DEFAULT '',
    rationale     TEXT NOT NULL DEFAULT '',
    precedent_ids TEXT NOT NULL DEFAULT '[]',  -- JSON array of watchman_precedents ids
    confidence    TEXT NOT NULL DEFAULT '',
    importance    TEXT NOT NULL DEFAULT '',
    category      TEXT NOT NULL DEFAULT '',
    unsure        INTEGER NOT NULL DEFAULT 1 CHECK (unsure IN (0, 1)),  -- every twin decision is journalled unsure (D43)
    park_reason   TEXT NOT NULL DEFAULT '',
    delivery      TEXT NOT NULL DEFAULT '',
    round_id      INTEGER,
    cost_usd      REAL NOT NULL DEFAULT 0,
    error         TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    decided_at    TEXT,
    feedback      TEXT NOT NULL DEFAULT '' CHECK (feedback IN ('','ok','corrected')),  -- written by the Desktop only
    feedback_text TEXT NOT NULL DEFAULT '',
    feedback_at   TEXT,
    check_done_at TEXT,
    owner_done_at TEXT,
    correction_sent_at TEXT,
    moves         INTEGER,
    UNIQUE (ref_kind, ref_id, kind)
);
INSERT INTO watchman_items_new (id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, attempts, lease_until, not_before, question, choice, rationale, precedent_ids, confidence, importance, category, unsure, park_reason, delivery, round_id, cost_usd, error, created_at, decided_at, feedback, feedback_text, feedback_at, check_done_at, owner_done_at, correction_sent_at, moves)
    SELECT id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, attempts, lease_until, not_before, question, choice, rationale, precedent_ids, confidence, importance, category, unsure, park_reason, delivery, round_id, cost_usd, error, created_at, decided_at, feedback, feedback_text, feedback_at, check_done_at, owner_done_at, correction_sent_at, moves FROM watchman_items;
DELETE FROM sqlite_sequence WHERE name = 'watchman_items_new';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'watchman_items_new', seq FROM sqlite_sequence WHERE name = 'watchman_items';
DROP TABLE watchman_items;
ALTER TABLE watchman_items_new RENAME TO watchman_items;
CREATE INDEX IF NOT EXISTS idx_watchman_items_queue ON watchman_items(state, not_before);
CREATE INDEX IF NOT EXISTS idx_watchman_items_wb ON watchman_items(workbench_id, created_at);
CREATE INDEX IF NOT EXISTS idx_watchman_items_created ON watchman_items(created_at);
COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
