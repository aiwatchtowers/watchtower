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

-- +goose Down
DROP TABLE IF EXISTS orchestrator_answers;
