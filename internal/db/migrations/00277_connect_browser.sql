-- +goose NO TRANSACTION
-- +goose Up
-- The connect assistant in the agent browser (#3904, spec
-- docs/superpowers/specs/2026-12-29-connect-own-browser-design.md §2).
--
-- 1. browser_grants is rebuilt for its CHECKs: instance_key may be
--    'connect:N' (a connect run), and such a row has neither an ask nor a
--    card (the owner's Start in the connect panel is the answer) and is never
--    undecided (granted_at is set). A session's and a chat's row keep exactly
--    one of the two. Every row, its id and the
--    AUTOINCREMENT high-water mark are kept: a grant's id names its
--    big-results folder (grant-<id>), so none is given twice.
-- 2. browser_audit gains connect_run: the run's N, NULL for a session's or a
--    chat's call, with a partial index as conversation_id has. A connect
--    run's row has session_id = 0.
--
-- Foreign keys are OFF outside, and the whole change is one BEGIN IMMEDIATE
-- … COMMIT inside one goose statement (as 00150 and 00246): a failure
-- part-way leaves both tables as they were.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE browser_grants_new (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    ask_id          INTEGER REFERENCES owner_asks(id) ON DELETE CASCADE,
    action_id       INTEGER REFERENCES agent_actions(id) ON DELETE CASCADE,
    instance_key    TEXT NOT NULL CHECK (instance_key GLOB 'session:[0-9]*' OR instance_key GLOB 'chat:[0-9]*'
                                         OR instance_key GLOB 'connect:[0-9]*'),
    instance_id     TEXT NOT NULL,
    domains         TEXT NOT NULL,
    granted_domains TEXT NOT NULL DEFAULT '',
    signin_domains  TEXT NOT NULL DEFAULT '',
    cookie_source   TEXT NOT NULL DEFAULT '' CHECK (cookie_source IN ('','logins','chrome','firefox','none')),
    created_at      TEXT NOT NULL,
    granted_at      TEXT NOT NULL DEFAULT '',
    ended_at        TEXT,
    CHECK ((instance_key GLOB 'connect:[0-9]*' AND ask_id IS NULL AND action_id IS NULL AND granted_at <> '')
        OR (instance_key NOT GLOB 'connect:[0-9]*' AND (ask_id IS NULL) <> (action_id IS NULL)))
);
INSERT INTO browser_grants_new (id, ask_id, action_id, instance_key, instance_id, domains, granted_domains,
    signin_domains, cookie_source, created_at, granted_at, ended_at)
SELECT id, ask_id, action_id, instance_key, instance_id, domains, granted_domains,
    signin_domains, cookie_source, created_at, granted_at, ended_at
FROM browser_grants;
DELETE FROM sqlite_sequence WHERE name = 'browser_grants_new';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'browser_grants_new', seq FROM sqlite_sequence WHERE name = 'browser_grants';
DROP TABLE browser_grants;
ALTER TABLE browser_grants_new RENAME TO browser_grants;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_ask ON browser_grants(ask_id) WHERE ask_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_action ON browser_grants(action_id) WHERE action_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_browser_grants_instance ON browser_grants(instance_key, ended_at);

ALTER TABLE browser_audit ADD COLUMN connect_run INTEGER;
CREATE INDEX IF NOT EXISTS idx_browser_audit_connect ON browser_audit(connect_run) WHERE connect_run IS NOT NULL;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Back to the 00246 shapes: a connect run's grants (neither ask nor card)
-- have no place there, and its audit rows would read as session 0's calls, so
-- both are dropped.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE browser_grants_old (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    ask_id          INTEGER REFERENCES owner_asks(id) ON DELETE CASCADE,
    action_id       INTEGER REFERENCES agent_actions(id) ON DELETE CASCADE,
    instance_key    TEXT NOT NULL CHECK (instance_key GLOB 'session:[0-9]*' OR instance_key GLOB 'chat:[0-9]*'),
    instance_id     TEXT NOT NULL,
    domains         TEXT NOT NULL,
    granted_domains TEXT NOT NULL DEFAULT '',
    signin_domains  TEXT NOT NULL DEFAULT '',
    cookie_source   TEXT NOT NULL DEFAULT '' CHECK (cookie_source IN ('','logins','chrome','firefox','none')),
    created_at      TEXT NOT NULL,
    granted_at      TEXT NOT NULL DEFAULT '',
    ended_at        TEXT,
    CHECK ((ask_id IS NULL) <> (action_id IS NULL))
);
INSERT INTO browser_grants_old (id, ask_id, action_id, instance_key, instance_id, domains, granted_domains,
    signin_domains, cookie_source, created_at, granted_at, ended_at)
SELECT id, ask_id, action_id, instance_key, instance_id, domains, granted_domains,
    signin_domains, cookie_source, created_at, granted_at, ended_at
FROM browser_grants WHERE instance_key NOT GLOB 'connect:[0-9]*';
DELETE FROM sqlite_sequence WHERE name = 'browser_grants_old';
INSERT INTO sqlite_sequence (name, seq)
    SELECT 'browser_grants_old', seq FROM sqlite_sequence WHERE name = 'browser_grants';
DROP TABLE browser_grants;
ALTER TABLE browser_grants_old RENAME TO browser_grants;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_ask ON browser_grants(ask_id) WHERE ask_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_action ON browser_grants(action_id) WHERE action_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_browser_grants_instance ON browser_grants(instance_key, ended_at);

DELETE FROM browser_audit WHERE connect_run IS NOT NULL;
DROP INDEX IF EXISTS idx_browser_audit_connect;
ALTER TABLE browser_audit DROP COLUMN connect_run;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
