-- +goose Up
-- Sending ticked data to Claude or Codex while the local model is missing
-- (spec 2026-12-25-local-llm-setup-design.md, section 3).
--
-- ai_local_outage: at most one row, present while the local model is missing.
-- since = when it was first found missing, seen = the last look that found it
-- missing, server and model = what was looked for. For any other server or
-- model the row says nothing, and '' matches none. Only the daemon writes it;
-- `ai local set` deletes it, so that the count begins anew.
--
-- ai_local_sent: one row per call sent to a provider because of an outage,
-- written before the text leaves; a call whose row cannot be written is not
-- sent. sources = JSON array of the ticked sources, outage = the since of the
-- outage the call belongs to. Rows are deleted 30 days after at.
--
-- Neither table holds text, an account or a message id, so an account purge
-- has nothing to delete here.
CREATE TABLE ai_local_outage (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    since  TEXT NOT NULL,
    seen   TEXT NOT NULL,
    server TEXT NOT NULL DEFAULT '',
    model  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE ai_local_sent (
    id       INTEGER PRIMARY KEY,
    at       TEXT NOT NULL,
    tag      TEXT NOT NULL,
    sources  TEXT NOT NULL,
    provider TEXT NOT NULL,
    outage   TEXT NOT NULL,
    reason   TEXT NOT NULL CHECK (reason IN ('server_down', 'model_missing'))
);
CREATE INDEX idx_ai_local_sent_at ON ai_local_sent(at);

-- +goose Down
DROP TABLE IF EXISTS ai_local_sent;
DROP TABLE IF EXISTS ai_local_outage;
