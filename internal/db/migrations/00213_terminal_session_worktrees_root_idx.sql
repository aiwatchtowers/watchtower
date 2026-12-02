-- +goose Up
-- The cleanup's "which sessions used this worktree root" lookups
-- (terminal_session_worktrees WHERE root = ?) scanned the table; the primary
-- key leads with session_id and cannot serve them.
CREATE INDEX IF NOT EXISTS idx_terminal_session_worktrees_root ON terminal_session_worktrees(root);

-- +goose Down
DROP INDEX IF EXISTS idx_terminal_session_worktrees_root;
