-- +goose NO TRANSACTION
-- +goose Up
-- Watchman reaches the goal §2 (#2707): watchman_instructions.scope gains
-- 'workbench' — the project goal of a workbench (ref_id = projects.id), which
-- a target's and a session's instruction refine. Written only by `watchman
-- instruct --workbench` (the Desktop's Settings → Watchman → Goal runs it).
--
-- SQLite cannot change a CHECK in place: the table is rebuilt with every
-- row. It has no foreign keys either way, but foreign keys stay OFF around
-- the dance as every rebuild does (CLAUDE.md). The pragma cannot change
-- inside a transaction, so it stays outside the explicit BEGIN … COMMIT that
-- makes the rebuild one unit; the transaction is one goose statement
-- (StatementBegin … StatementEnd, one multi-statement exec): the driver
-- discards a connection left inside a transaction between execs
-- (internal/sqlcipher/wt_session.go), which rolls it back.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE watchman_instructions_new (
    scope      TEXT NOT NULL CHECK (scope IN ('session','target','workbench')),
    ref_id     INTEGER NOT NULL,          -- session, target or workbench (projects.id) id
    text       TEXT NOT NULL,             -- trimmed, at most 2000 runes
    updated_at TEXT NOT NULL,             -- RFC 3339 UTC
    PRIMARY KEY (scope, ref_id)
);
INSERT INTO watchman_instructions_new (scope, ref_id, text, updated_at)
SELECT scope, ref_id, text, updated_at FROM watchman_instructions;
DROP TABLE watchman_instructions;
ALTER TABLE watchman_instructions_new RENAME TO watchman_instructions;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- The old CHECK cannot hold a workbench row, so the Down drops every project
-- goal. A down migration is a developer's rollback, never run by a release;
-- the loss is stated here and in docs/features/watchman.md.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE watchman_instructions_old (
    scope      TEXT NOT NULL CHECK (scope IN ('session','target')),
    ref_id     INTEGER NOT NULL,          -- session or target id
    text       TEXT NOT NULL,             -- trimmed, at most 2000 runes
    updated_at TEXT NOT NULL,             -- RFC 3339 UTC
    PRIMARY KEY (scope, ref_id)
);
INSERT INTO watchman_instructions_old (scope, ref_id, text, updated_at)
SELECT scope, ref_id, text, updated_at FROM watchman_instructions WHERE scope IN ('session','target');
DROP TABLE watchman_instructions;
ALTER TABLE watchman_instructions_old RENAME TO watchman_instructions;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
