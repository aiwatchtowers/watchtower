-- +goose Up
-- The chat's artifact_edit tool (spec 2026-12-19-chat-finish-spec.md §2): an
-- artifact version made by edits carries how many passages they changed and
-- the hash of the last edit's arguments (a repeated call answers the same).
-- NULL in both = the version was not made by artifact_edit.
ALTER TABLE chat_artifacts ADD COLUMN edit_passages INTEGER;
ALTER TABLE chat_artifacts ADD COLUMN edit_request TEXT;

-- The tool writes only its own chat's artifacts, so it runs without a card.
-- An owner's earlier row for the name is kept (OR IGNORE).
INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES ('artifact_edit', 'main', 'execute');

-- A settled edit keeps no text: the artifact's version holds it. The reason
-- goes too, as it may quote the artifact. A change of the title or the
-- attributes alone counts as one, as in the tool's result. An edit its
-- process left unfinished is db.ScrubStrandedArtifactEdits' to reduce the
-- same way. A rebuild of agent_actions recreates this trigger.
-- +goose StatementBegin
CREATE TRIGGER agent_actions_artifact_edit_settled
AFTER UPDATE OF status ON agent_actions
WHEN NEW.tool = 'artifact_edit' AND NEW.status IN ('applied','failed','rejected')
BEGIN
    UPDATE agent_actions SET reason = '', args_json = CASE WHEN json_valid(NEW.args_json) THEN json_object(
        'key', json_extract(NEW.args_json, '$.key'),
        'base_version', json_extract(NEW.args_json, '$.base_version'),
        'edit_count', max(COALESCE(json_array_length(NEW.args_json, '$.edits'), json_extract(NEW.args_json, '$.edit_count'), 0), 1)
    ) ELSE NEW.args_json END WHERE id = NEW.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS agent_actions_artifact_edit_settled;
-- Only the seeded value goes: an owner's 'ask' stays.
DELETE FROM tool_trust WHERE tool = 'artifact_edit' AND surface = 'main' AND trust = 'execute';
ALTER TABLE chat_artifacts DROP COLUMN edit_request;
ALTER TABLE chat_artifacts DROP COLUMN edit_passages;
