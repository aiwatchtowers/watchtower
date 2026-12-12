-- +goose Up
-- Who answered an ask from the project's Watchman chat (#2731, spec
-- 2026-12-09-watchman-orchestrator-design.md §6.2 answer_ask, D7): one row
-- per ask, written by answer_ask in the transaction whose compare-and-set on
-- owner_asks.status stored the answer, so it exists exactly when the chat's
-- answer won. The twin's learning sources leave such an ask out. action_id
-- has no foreign key: the provenance outlives a pruned action row.
CREATE TABLE orchestrator_answers (
    ask_id      INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    action_id   INTEGER NOT NULL,
    answered_at TEXT NOT NULL
);

-- The chat's answers made before this table: an applied answer_ask action
-- of the orchestrator surface stored its answer (a lost compare-and-set
-- fails the action), so each becomes the row the sources read; the first
-- one per ask, its ask still there.
INSERT OR IGNORE INTO orchestrator_answers (ask_id, action_id, answered_at)
SELECT json_extract(x.args_json, '$.ask_id'), MIN(x.id),
       COALESCE(NULLIF(MIN(x.applied_at), ''), MIN(x.created_at))
FROM agent_actions x
WHERE x.tool = 'answer_ask' AND x.surface = 'orchestrator' AND x.status = 'applied'
  AND json_valid(x.args_json)
  AND json_extract(x.args_json, '$.ask_id') IN (SELECT id FROM owner_asks)
GROUP BY json_extract(x.args_json, '$.ask_id');

-- +goose Down
DROP TABLE IF EXISTS orchestrator_answers;
