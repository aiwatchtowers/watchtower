-- +goose Up
-- Quiet start (spec 2026-12-27-quiet-start-design.md, sections 1.1 and 2.2).
-- Only new tables and ADD COLUMN, in goose's one transaction: a failure
-- part-way leaves the schema of the version before, and the next open starts
-- over. The columns come first, so a failure in a later statement proves it.

-- The result of the owner's Inbox rules for an item, written by Go in the
-- transaction that writes the item or the rules: rule_action is '' (no rule),
-- 'top' or 'fold'; rule_key names the inbox_rules row that decided it.
ALTER TABLE inbox_items ADD COLUMN rule_action TEXT NOT NULL DEFAULT '';
ALTER TABLE inbox_items ADD COLUMN rule_key TEXT NOT NULL DEFAULT '';

-- What matching needs about the messages an item holds and mentions does not
-- list: a JSON array of {"sender", "kind"}, each pair once. '' = the item
-- was written before this column; a pair with both values empty stands for
-- messages nobody knows any more. It holds no text and no screen reads it.
ALTER TABLE inbox_items ADD COLUMN unlisted_messages TEXT NOT NULL DEFAULT '';

-- The message link of the Inbox item a track event came from, kept when the
-- fresh start deletes that item.
ALTER TABLE track_events ADD COLUMN source_permalink TEXT NOT NULL DEFAULT '';

-- The brainstorm mark of a chat: 'open' while its proposals wait for the
-- owner, 'accepted' after the first one was accepted.
ALTER TABLE chat_conversations ADD COLUMN brainstorm TEXT NOT NULL DEFAULT '' CHECK (brainstorm IN ('', 'open', 'accepted'));

-- The owner's Inbox rules. senders, channels, projects and kinds are JSON
-- arrays; [] = any.
CREATE TABLE inbox_rules (
    rule_key   TEXT NOT NULL PRIMARY KEY,
    action     TEXT NOT NULL CHECK (action IN ('top', 'fold')),
    senders    TEXT NOT NULL DEFAULT '[]',
    channels   TEXT NOT NULL DEFAULT '[]',
    projects   TEXT NOT NULL DEFAULT '[]',
    kinds      TEXT NOT NULL DEFAULT '[]',
    label      TEXT NOT NULL DEFAULT '',
    origin     TEXT NOT NULL CHECK (origin IN ('words', 'guess')),
    position   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- The Inbox setup and the one-time fresh start: one row.
CREATE TABLE inbox_setup (
    id                INTEGER PRIMARY KEY CHECK (id = 1),
    state             TEXT NOT NULL DEFAULT 'new' CHECK (state IN ('new', 'rules', 'skipped')),
    words             TEXT NOT NULL DEFAULT '',
    revision          INTEGER NOT NULL DEFAULT 0,
    fresh_start       TEXT NOT NULL DEFAULT 'none' CHECK (fresh_start IN ('none', 'pending', 'done')),
    fresh_start_at    INTEGER NOT NULL DEFAULT 0,
    fresh_start_error TEXT NOT NULL DEFAULT '',
    updated_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- What was already stored when the fresh start ran, row by row.
CREATE TABLE inbox_fresh_seen (
    source     TEXT NOT NULL,
    account_id INTEGER NOT NULL,
    kind       TEXT NOT NULL,
    ref        TEXT NOT NULL,
    version    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (source, account_id, kind, ref)
);

-- Which modules were set up or removed; both are Unix seconds.
CREATE TABLE module_state (
    module_id  TEXT NOT NULL PRIMARY KEY,
    set_up_at  INTEGER,
    removed_at INTEGER
);

-- The fresh start is pending only where there is an old Inbox to clear: an
-- item, a brief, an automation card in the Inbox, or a folder the owner
-- made. A new install has none and never sees the line.
INSERT INTO inbox_setup (id, state, fresh_start)
SELECT 1, 'new', CASE WHEN EXISTS (SELECT 1 FROM inbox_items)
                        OR EXISTS (SELECT 1 FROM briefings)
                        OR EXISTS (SELECT 1 FROM automation_outputs WHERE kind = 'inbox')
                        OR EXISTS (SELECT 1 FROM inbox_folders WHERE kind = 'owner')
                      THEN 'pending' ELSE 'none' END;

-- A module that already has output is set up, one statement per module. The
-- Desktop's readiness check holds the same conditions; both are tested on
-- internal/db/testdata/module_output_cases.json. Output is a real result,
-- not a trace of an attempt. A JSON column is read only inside
-- CASE WHEN json_valid(…): SQLite's JSON functions fail on text that is not
-- JSON, AND does not promise to skip its right side, and one bad row must
-- not fail the migration.
INSERT INTO module_state (module_id, set_up_at)
SELECT 'workbench', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM projects);

INSERT INTO module_state (module_id, set_up_at)
SELECT 'watchman', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM watchman_arming)
   OR EXISTS (SELECT 1 FROM watchman_workbenches);

INSERT INTO module_state (module_id, set_up_at)
SELECT 'meetings', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM calendar_events)
   OR EXISTS (SELECT 1 FROM meeting_transcripts);

-- A period with nothing in it also ends 'ready': a recap counts by a topic,
-- a decision, a meeting or a "needs you" line.
INSERT INTO module_state (module_id, set_up_at)
SELECT 'catch-up', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (
    SELECT 1 FROM catchup_recaps
    WHERE status = 'ready'
      AND CASE WHEN json_valid(body_json) THEN
                COALESCE(json_array_length(body_json, '$.topics'), 0) > 0
             OR COALESCE(json_array_length(body_json, '$.decisions'), 0) > 0
             OR COALESCE(json_array_length(body_json, '$.meetings'), 0) > 0
             OR COALESCE(json_array_length(body_json, '$.needs_you'), 0) > 0
          ELSE 0 END);

INSERT INTO module_state (module_id, set_up_at)
SELECT 'digests', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM digests WHERE summary != '')
   OR EXISTS (
    SELECT 1 FROM stream_digests
    WHERE CASE WHEN json_valid(topics_json) THEN json_array_length(topics_json) > 0 ELSE 0 END);

-- 'insufficient_data' is the placeholder of a person with too few messages.
INSERT INTO module_state (module_id, set_up_at)
SELECT 'people', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM people_cards WHERE status = 'active');

-- Entity pages for people and channels are made before any reading.
INSERT INTO module_state (module_id, set_up_at)
SELECT 'memory', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM memory_nodes WHERE type != 'entity');

INSERT INTO module_state (module_id, set_up_at)
SELECT 'statistics', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM messages);

INSERT INTO module_state (module_id, set_up_at)
SELECT 'tracks', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM tracks);

-- The three built-ins: a card the built-in wrote, or what it made. A run
-- that succeeded and made nothing does not count. A day plan counts by an
-- item the plan itself proposed, not the owner's own or a meeting copied
-- from the calendar.
INSERT INTO module_state (module_id, set_up_at)
SELECT 'morning-brief', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
              WHERE a.builtin_id = 'morning-brief')
   OR EXISTS (SELECT 1 FROM briefings)
   OR EXISTS (SELECT 1 FROM day_plan_items WHERE source_type NOT IN ('manual', 'calendar'));

INSERT INTO module_state (module_id, set_up_at)
SELECT 'idea-finder', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
              WHERE a.builtin_id = 'idea-finder')
   OR EXISTS (SELECT 1 FROM ideas WHERE source = 'mined');

INSERT INTO module_state (module_id, set_up_at)
SELECT 'track-my-threads', CAST(strftime('%s','now') AS INTEGER)
WHERE EXISTS (SELECT 1 FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
              WHERE a.builtin_id = 'track-my-threads')
   OR EXISTS (SELECT 1 FROM tracks WHERE origin = 'auto');

-- +goose Down
DROP TABLE IF EXISTS module_state;
DROP TABLE IF EXISTS inbox_fresh_seen;
DROP TABLE IF EXISTS inbox_setup;
DROP TABLE IF EXISTS inbox_rules;
ALTER TABLE chat_conversations DROP COLUMN brainstorm;
ALTER TABLE track_events DROP COLUMN source_permalink;
ALTER TABLE inbox_items DROP COLUMN unlisted_messages;
ALTER TABLE inbox_items DROP COLUMN rule_key;
ALTER TABLE inbox_items DROP COLUMN rule_action;
