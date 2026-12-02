-- +goose Up
-- One-time field refetch (docs/features/jira-custom-fields.md): issues stored
-- before the sync kept every custom field hold only the board-mapped roles. A
-- per-project cursor (the last Jira issue id rewritten) and a pending flag let
-- the syncer walk each project once, resumably, rewriting custom_fields_json
-- and raw_json. Only the rows that exist now are marked: a project first
-- synced later already stores every field.
ALTER TABLE jira_sync_state ADD COLUMN fields_refetch_after_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE jira_sync_state ADD COLUMN fields_refetch_pending INTEGER NOT NULL DEFAULT 0;
UPDATE jira_sync_state SET fields_refetch_pending = 1;

-- +goose Down
ALTER TABLE jira_sync_state DROP COLUMN fields_refetch_pending;
ALTER TABLE jira_sync_state DROP COLUMN fields_refetch_after_id;
