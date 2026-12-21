-- +goose NO TRANSACTION
-- +goose Up
-- Agent browser on WebKit (#3215, spec
-- docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md §5.1, §10).
--
-- 1. browser_grants is rebuilt: a grant has its own id (the big-results
--    folder grant-<id>), belongs to an owner ask (a workbench session) or an
--    agent_actions card (a chat), exactly one of the two, and to one Desktop
--    browser instance: instance_key ('session:N' / 'chat:N') and
--    instance_id (the instance's UUID; replaces server_instance). The owner's
--    decision is written once by the first reader of the answer
--    (granted_domains, cookie_source, granted_at, guarded by granted_at = ''
--    and ended_at IS NULL); signin_domains are hosts the owner allowed from
--    the panel. Old rows keep their ask, become 'session:'||session_id with
--    instance_id = server_instance, and are ended: no live instance survives
--    the upgrade. The still open ask of a grant ended here is withdrawn, with
--    the values EndBrowserGrantWithdrawingAsk writes: its answer could open
--    nothing. So is the open ask of every sign-in (browser_sign_ins): the
--    browser it was about is gone too. An answered ask stays as it is. The
--    Down reopens none.
-- 2. browser_audit is rebuilt: ok becomes nullable (the CLI inserts the row
--    with ok = NULL before the call and sets it after; a killed CLI leaves
--    NULL, "unfinished"), and it gains a nullable conversation_id for a
--    chat's calls. Every other column and every row are kept.
--
-- The stamps are browserTimeLayout (internal/db/browser.go): fixed width,
-- nine fraction digits, so they compare as text. Neither table is the parent
-- of a foreign key, but the rebuild follows the CLAUDE.md shape anyway:
-- foreign keys OFF outside, the whole rebuild one BEGIN IMMEDIATE … COMMIT
-- inside one goose statement, so a failure part-way leaves both as they were.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent',
    withdrawn_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
    WHERE status = 'open' AND (id IN (SELECT ask_id FROM browser_grants WHERE ended_at IS NULL)
        OR id IN (SELECT ask_id FROM browser_sign_ins));

CREATE TABLE browser_grants_new (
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
INSERT INTO browser_grants_new (ask_id, instance_key, instance_id, domains, created_at, ended_at)
    SELECT ask_id, 'session:' || session_id, server_instance, domains, created_at,
        COALESCE(ended_at, strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z')
    FROM browser_grants ORDER BY ask_id;
DROP TABLE browser_grants;
ALTER TABLE browser_grants_new RENAME TO browser_grants;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_ask ON browser_grants(ask_id) WHERE ask_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_action ON browser_grants(action_id) WHERE action_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_browser_grants_instance ON browser_grants(instance_key, ended_at);

CREATE TABLE browser_audit_new (
    id              INTEGER PRIMARY KEY,
    session_id      INTEGER NOT NULL,
    conversation_id INTEGER,
    ask_id          INTEGER,
    tool            TEXT NOT NULL,
    host            TEXT NOT NULL DEFAULT '',
    bytes_out       INTEGER NOT NULL DEFAULT 0,
    ok              INTEGER CHECK (ok IN (0,1)),
    created_at      TEXT NOT NULL
);
INSERT INTO browser_audit_new (id, session_id, ask_id, tool, host, bytes_out, ok, created_at)
    SELECT id, session_id, ask_id, tool, host, bytes_out, ok, created_at FROM browser_audit;
DROP INDEX IF EXISTS idx_browser_audit_session;
DROP TABLE browser_audit;
ALTER TABLE browser_audit_new RENAME TO browser_audit;
CREATE INDEX IF NOT EXISTS idx_browser_audit_session ON browser_audit(session_id);
CREATE INDEX IF NOT EXISTS idx_browser_audit_conversation ON browser_audit(conversation_id) WHERE conversation_id IS NOT NULL;

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Back to the 00230 shapes: a chat's grants (no ask) and a chat's audit rows
-- have no place there and are dropped; an unfinished audit row reads as a
-- failed call (ok = 0).
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE browser_grants_old (
    ask_id          INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    session_id      INTEGER NOT NULL,
    server_instance TEXT NOT NULL,
    domains         TEXT NOT NULL,
    created_at      TEXT NOT NULL,
    ended_at        TEXT
);
INSERT INTO browser_grants_old (ask_id, session_id, server_instance, domains, created_at, ended_at)
    SELECT ask_id, CAST(substr(instance_key, 9) AS INTEGER), instance_id, domains, created_at, ended_at
    FROM browser_grants WHERE ask_id IS NOT NULL AND instance_key GLOB 'session:[0-9]*';
DROP INDEX IF EXISTS idx_browser_grants_ask;
DROP INDEX IF EXISTS idx_browser_grants_action;
DROP INDEX IF EXISTS idx_browser_grants_instance;
DROP TABLE browser_grants;
ALTER TABLE browser_grants_old RENAME TO browser_grants;

CREATE TABLE browser_audit_old (
    id         INTEGER PRIMARY KEY,
    session_id INTEGER NOT NULL,
    ask_id     INTEGER,
    tool       TEXT NOT NULL,
    host       TEXT NOT NULL DEFAULT '',
    bytes_out  INTEGER NOT NULL DEFAULT 0,
    ok         INTEGER NOT NULL,
    created_at TEXT NOT NULL
);
INSERT INTO browser_audit_old (id, session_id, ask_id, tool, host, bytes_out, ok, created_at)
    SELECT id, session_id, ask_id, tool, host, bytes_out, COALESCE(ok, 0), created_at
    FROM browser_audit WHERE conversation_id IS NULL;
DROP INDEX IF EXISTS idx_browser_audit_session;
DROP INDEX IF EXISTS idx_browser_audit_conversation;
DROP TABLE browser_audit;
ALTER TABLE browser_audit_old RENAME TO browser_audit;
CREATE INDEX IF NOT EXISTS idx_browser_audit_session ON browser_audit(session_id);

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
