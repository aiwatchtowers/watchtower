-- +goose Up
-- Automation start form (plan docs/superpowers/plans/2026-12-08-automation-hotkeys-and-start-form.md Task 1):
-- automations.inputs_json is the recipe's parsed start form, a JSON array of
-- fields ('[]' when the recipe has none), written by the indexer. Kept apart
-- from 00250's rebuild (a Go migration, migration_00250.go) so it commits together with its goose
-- version record.
ALTER TABLE automations ADD COLUMN inputs_json TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE automations DROP COLUMN inputs_json;
