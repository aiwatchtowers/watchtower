-- +goose Up
-- Agent browser (#2816): a session's browser grant. The row links an
-- ordinary owner ask to the browser server process that filed it; only the
-- owner's answer grants it, and Watchman refuses to answer such an ask.
CREATE TABLE browser_grants (
    ask_id          INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    session_id      INTEGER NOT NULL,
    server_instance TEXT NOT NULL,
    domains         TEXT NOT NULL,
    created_at      TEXT NOT NULL,
    ended_at        TEXT
);

-- Saved logins, one row per registrable domain: the storage state (cookies
-- and localStorage) of that domain. The newest updated_at wins.
CREATE TABLE browser_logins (
    domain        TEXT PRIMARY KEY,
    storage_state TEXT NOT NULL,
    source        TEXT NOT NULL CHECK (source IN ('signin','session','chrome','firefox')),
    updated_at    TEXT NOT NULL
);

-- One row per browser tool call: ids and sizes only, never page text.
CREATE TABLE browser_audit (
    id         INTEGER PRIMARY KEY,
    session_id INTEGER NOT NULL,
    ask_id     INTEGER,
    tool       TEXT NOT NULL,
    host       TEXT NOT NULL DEFAULT '',
    bytes_out  INTEGER NOT NULL DEFAULT 0,
    ok         INTEGER NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_browser_audit_session ON browser_audit(session_id);

-- +goose Down
DROP INDEX IF EXISTS idx_browser_audit_session;
DROP TABLE IF EXISTS browser_audit;
DROP TABLE IF EXISTS browser_logins;
DROP TABLE IF EXISTS browser_grants;
