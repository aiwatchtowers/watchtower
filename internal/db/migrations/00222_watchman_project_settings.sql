-- +goose Up
-- Watchman project setup (#2730, spec 2026-12-08-watchman-settings-design.md §4).
-- A project's Watchman settings; a missing row is the default (auto_merge: all).
-- Keys and values are validated in Go (db.WatchmanProjectSettingKeys), so a
-- sibling can add a key without a table rebuild.
CREATE TABLE watchman_project_settings (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL,
    value        TEXT NOT NULL,
    updated_at   TEXT NOT NULL,   -- UTC, fixed-width nanoseconds (sorts as text)
    PRIMARY KEY (workbench_id, key)
);

-- A merge item stopped at the owner-merge gate: since when (NULL = not
-- waiting on the owner), the card's facts (JSON: pr, base, branch, title,
-- has_ci, not_landed_at; cleared with the marker), the owner's gesture
-- (check | settle | NULL) with its token (UTC time + '#' + random hex, unique
-- per write; a pass compares it for equality before it clears the gesture).
ALTER TABLE watchman_items ADD COLUMN owner_merge_since TEXT;
ALTER TABLE watchman_items ADD COLUMN owner_merge_card TEXT;
ALTER TABLE watchman_items ADD COLUMN owner_merge_ask TEXT CHECK (owner_merge_ask IN ('check', 'settle'));
ALTER TABLE watchman_items ADD COLUMN owner_merge_ask_at TEXT;

-- Where an owner limit came from: chat | cli | NULL (rows from before).
ALTER TABLE watchman_extra_limits ADD COLUMN added_via TEXT CHECK (added_via IN ('chat', 'cli'));

-- +goose Down
ALTER TABLE watchman_extra_limits DROP COLUMN added_via;
ALTER TABLE watchman_items DROP COLUMN owner_merge_ask_at;
ALTER TABLE watchman_items DROP COLUMN owner_merge_ask;
ALTER TABLE watchman_items DROP COLUMN owner_merge_card;
ALTER TABLE watchman_items DROP COLUMN owner_merge_since;
DROP TABLE watchman_project_settings;
