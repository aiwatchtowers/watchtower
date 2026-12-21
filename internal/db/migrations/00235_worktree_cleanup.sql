-- +goose Up
-- Worktree cleanup settings (#2987, spec 2026-12-13-worktree-cleanup-settings):
-- the workbench's cleanup mode (NULL = remove_merged) and its cache folder
-- list. One row per path: an owner's or an agent's added folder, or a
-- detected cache kind the owner switched off. UNIQUE keeps the first
-- writer's row. Runs in goose's single transaction: a crash part-way rolls
-- back the ALTER and the CREATE together, and the next open runs it again.
ALTER TABLE projects ADD COLUMN worktree_cleanup TEXT NULL
  CHECK (worktree_cleanup IS NULL OR worktree_cleanup IN ('remove_merged','caches_only','leave'));
CREATE TABLE workbench_cache_folders (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  workbench_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  path          TEXT NOT NULL COLLATE NOCASE, -- added: relative path; off: a cacheKinds name (NOCASE: APFS)
  state         TEXT NOT NULL CHECK (state IN ('added','off')),
  added_by      TEXT NOT NULL CHECK (added_by IN ('owner','agent')),
  session_label TEXT NULL,                    -- agent rows: the session's title when it was added
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  UNIQUE (workbench_id, path)
);

-- +goose Down
DROP TABLE workbench_cache_folders;
ALTER TABLE projects DROP COLUMN worktree_cleanup;
