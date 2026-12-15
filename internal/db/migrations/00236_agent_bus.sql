-- +goose Up
-- Agent bus (#2965): channels, claims and wakes between the sessions of one
-- workbench. All rows are keyed by the workbench or by a session.
CREATE TABLE channel_posts (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id    INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    channel         TEXT NOT NULL,
    from_session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    text            TEXT NOT NULL,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX idx_channel_posts_channel ON channel_posts(workbench_id, channel, id);

CREATE TABLE channel_cursors (
    session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    channel    TEXT NOT NULL,
    last_id    INTEGER NOT NULL,
    PRIMARY KEY (session_id, channel)
);

CREATE TABLE session_claims (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL,
    session_id   INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    note         TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (workbench_id, key)
);

CREATE TABLE session_wakes (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    state        TEXT NOT NULL CHECK (state IN ('waking','resumed','failed')),
    reason       TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    finished_at  TEXT,
    -- the queued session_messages row the wake was opened for (no FK: the
    -- row may be pruned; a NULL or missing row lists as an unknown cause)
    cause_message_id INTEGER
);
CREATE UNIQUE INDEX idx_session_wakes_one_waking ON session_wakes(session_id) WHERE state = 'waking';
CREATE INDEX idx_session_wakes_day ON session_wakes(workbench_id, created_at);

CREATE TABLE workbench_bus_settings (
    workbench_id INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    agent_wakes  TEXT NOT NULL CHECK (agent_wakes IN ('on','off')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- A notice is the deliverer's line to a sender: it never wakes a session.
ALTER TABLE session_messages ADD COLUMN notice INTEGER NOT NULL DEFAULT 0;
-- A queued failure row that is not a child's start failure is a deliverer
-- notice written before this column existed. The start failure is told apart
-- by its text: sessionmsg.StartFailureReason ("the sub-session did not start: ...").
UPDATE session_messages SET notice = 1
WHERE kind = 'failure' AND state = 'queued'
  AND text NOT LIKE '%not delivered: the sub-session did not start: %';

-- +goose Down
ALTER TABLE session_messages DROP COLUMN notice;
DROP TABLE IF EXISTS workbench_bus_settings;
DROP TABLE IF EXISTS session_wakes;
DROP TABLE IF EXISTS session_claims;
DROP TABLE IF EXISTS channel_cursors;
DROP TABLE IF EXISTS channel_posts;
