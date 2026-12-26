-- +goose Up
-- Watchman: fewer handoffs (#1393). Storage only: a command the guard hook
-- cannot judge becomes a watchman_items row with a one-time pass; a blocked
-- board task carries who can unblock it and by which step; watchman_lines
-- holds the lines the owner's buttons leave for an agent, and with item_id
-- Watchman's own, typed only into a session still handed to it. Times are UTC
-- ISO-8601 text. guard_text holds the call with its secrets redacted, never the
-- raw one: the plain command for the owner's stop of a Bash command, JSON
-- (watchmanact.GuardCheckedCall) for everything else. guard_key is its hash.
ALTER TABLE watchman_items ADD COLUMN guard_key TEXT NOT NULL DEFAULT '';
ALTER TABLE watchman_items ADD COLUMN guard_text TEXT NOT NULL DEFAULT '';
ALTER TABLE watchman_items ADD COLUMN guard_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE watchman_items ADD COLUMN pass_until TEXT;
ALTER TABLE watchman_items ADD COLUMN pass_used_at TEXT;
ALTER TABLE watchman_items ADD COLUMN pass_by TEXT NOT NULL DEFAULT '' CHECK (pass_by IN ('','watchman','owner'));
ALTER TABLE watchman_items ADD COLUMN merge_pr TEXT NOT NULL DEFAULT '';
ALTER TABLE watchman_items ADD COLUMN push_refs TEXT NOT NULL DEFAULT '';
ALTER TABLE watchman_items ADD COLUMN push_used_at TEXT;
ALTER TABLE watchman_items ADD COLUMN guard_task INTEGER;
ALTER TABLE watchman_items ADD COLUMN prompt_used_at TEXT;
-- One open check per stopped call of a session.
CREATE UNIQUE INDEX idx_watchman_items_guard_open ON watchman_items(session_id, guard_key)
    WHERE kind = 'guard' AND state != 'done' AND guard_key != '';
CREATE INDEX idx_watchman_items_guard_key ON watchman_items(session_id, guard_key);

ALTER TABLE targets ADD COLUMN blocked_who TEXT NOT NULL DEFAULT '' CHECK (blocked_who IN ('','owner','task','outside'));
ALTER TABLE targets ADD COLUMN blocked_on INTEGER;
ALTER TABLE targets ADD COLUMN blocked_step TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN blocked_why TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN blocked_until TEXT;
ALTER TABLE targets ADD COLUMN blocked_at TEXT;
ALTER TABLE targets ADD COLUMN blocked_asked_at TEXT;
ALTER TABLE targets ADD COLUMN needs_owner_at TEXT;
ALTER TABLE targets ADD COLUMN needs_owner_text TEXT NOT NULL DEFAULT '';

-- A status change ends the block, whoever writes it (a rollup of the parent
-- included), so a writer of both sets the status first and the block in a
-- later statement. The inner UPDATE names no column the rollup, history,
-- actor or board-column triggers watch, so none of them fires again; its
-- WHERE keeps a target without a block unwritten.
-- +goose StatementBegin
CREATE TRIGGER targets_clear_block AFTER UPDATE OF status ON targets
WHEN OLD.status IS NOT NEW.status
BEGIN
    UPDATE targets SET blocked_who = '', blocked_on = NULL, blocked_step = '', blocked_why = '',
        blocked_until = NULL, blocked_at = NULL, blocked_asked_at = NULL,
        needs_owner_at = NULL, needs_owner_text = ''
    WHERE id = NEW.id
      AND (blocked_who != '' OR blocked_on IS NOT NULL OR blocked_step != '' OR blocked_why != ''
           OR blocked_until IS NOT NULL OR blocked_at IS NOT NULL OR blocked_asked_at IS NOT NULL
           OR needs_owner_at IS NOT NULL OR needs_owner_text != '');
END;
-- +goose StatementEnd

CREATE TABLE watchman_lines (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    target_id    INTEGER REFERENCES targets(id) ON DELETE CASCADE,
    line         TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    delivered_at TEXT,
    delivery     TEXT NOT NULL DEFAULT '',
    item_id      INTEGER
);

-- +goose Down
DROP TABLE IF EXISTS watchman_lines;

DROP TRIGGER IF EXISTS targets_clear_block;
ALTER TABLE targets DROP COLUMN needs_owner_text;
ALTER TABLE targets DROP COLUMN needs_owner_at;
ALTER TABLE targets DROP COLUMN blocked_asked_at;
ALTER TABLE targets DROP COLUMN blocked_at;
ALTER TABLE targets DROP COLUMN blocked_until;
ALTER TABLE targets DROP COLUMN blocked_why;
ALTER TABLE targets DROP COLUMN blocked_step;
ALTER TABLE targets DROP COLUMN blocked_on;
ALTER TABLE targets DROP COLUMN blocked_who;

DROP INDEX IF EXISTS idx_watchman_items_guard_key;
DROP INDEX IF EXISTS idx_watchman_items_guard_open;
ALTER TABLE watchman_items DROP COLUMN prompt_used_at;
ALTER TABLE watchman_items DROP COLUMN guard_task;
ALTER TABLE watchman_items DROP COLUMN push_used_at;
ALTER TABLE watchman_items DROP COLUMN push_refs;
ALTER TABLE watchman_items DROP COLUMN merge_pr;
ALTER TABLE watchman_items DROP COLUMN pass_by;
ALTER TABLE watchman_items DROP COLUMN pass_used_at;
ALTER TABLE watchman_items DROP COLUMN pass_until;
ALTER TABLE watchman_items DROP COLUMN guard_branch;
ALTER TABLE watchman_items DROP COLUMN guard_text;
ALTER TABLE watchman_items DROP COLUMN guard_key;
