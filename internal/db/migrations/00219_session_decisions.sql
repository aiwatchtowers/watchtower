-- +goose Up
-- Session decisions journal (#2640, spec docs/superpowers/specs/2026-12-04-session-decisions-design.md,
-- "Data"): one row per decision a workbench session recorded through the
-- record_decision tool. Append-only (SDEC-02): nothing updates or deletes a
-- row; the workbench's delete cascades, a deleted session, target or ask only
-- nulls its link (the journal outlives them). decided_by is set by Go from the
-- session's own state, never from the agent's word (SDEC-01). The UNIQUE key
-- makes a retried call return the existing row instead of a second one.
CREATE TABLE IF NOT EXISTS session_decisions (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id   INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    target_id    INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    ask_id       INTEGER REFERENCES owner_asks(id) ON DELETE SET NULL,
    owner_quote  TEXT NOT NULL DEFAULT '',
    decided_by   TEXT NOT NULL CHECK (decided_by IN ('owner','watchman','agent')),
    decision     TEXT NOT NULL,
    why          TEXT NOT NULL DEFAULT '',
    if_wrong     TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    UNIQUE (session_id, decision)
);
CREATE INDEX IF NOT EXISTS session_decisions_workbench ON session_decisions(workbench_id, created_at DESC);
CREATE INDEX IF NOT EXISTS session_decisions_session ON session_decisions(session_id, created_at);
CREATE INDEX IF NOT EXISTS session_decisions_target ON session_decisions(target_id, created_at);

-- +goose Down
DROP TABLE IF EXISTS session_decisions;
