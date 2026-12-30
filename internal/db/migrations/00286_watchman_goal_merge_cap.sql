-- +goose Up
-- A goal's own merge rule (#3950, spec 2026-12-29-watchman-manager §5.8, D32):
-- '' = as the project, 'umbrella' = Watchman merges tasks and the owner merges
-- into main, 'off' = the owner merges everything. The merge step and the guard
-- hook take the narrower of it and the project's auto_merge.
ALTER TABLE watchman_goals ADD COLUMN merge_cap TEXT NOT NULL DEFAULT '' CHECK (merge_cap IN ('', 'umbrella', 'off'));

-- +goose Down
ALTER TABLE watchman_goals DROP COLUMN merge_cap;
