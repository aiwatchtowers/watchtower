-- +goose Up
-- workbench_folders.protection_accepted_at (#1490): when the owner accepted
-- that this repository's default branch is not protected on GitHub. Watchman's
-- hand-over then neither checks the protection nor warns about it; NULL = it
-- does. Writer: `watchtower watchman accept-unprotected`.
ALTER TABLE workbench_folders ADD COLUMN protection_accepted_at TEXT;

-- +goose Down
ALTER TABLE workbench_folders DROP COLUMN protection_accepted_at;
