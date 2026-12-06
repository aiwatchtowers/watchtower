-- +goose Up
-- Phone actions still running past their handler's deadline (#2572): a
-- session start, board change or automation run answered held at the
-- deadline, whose real outcome the hub echoes late once it ends. A row lives
-- from the deadline until that late echo is written; one left when a hub
-- starts with no such work alive in its process (the hub stopped while it
-- ran) is echoed outcome_unknown. Keyed by the record name and the phone's
-- link (linked_at, ms: a re-link restarts the record names), and holding the
-- action's identity only — ids, kind, order, time — never its params.
CREATE TABLE running_actions (
    record_name TEXT NOT NULL,
    linked_at INTEGER NOT NULL,
    device_id TEXT NOT NULL,
    action_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    entity_id TEXT,
    action_seq INTEGER,
    created_at REAL NOT NULL,
    PRIMARY KEY (record_name, linked_at)
);

-- +goose Down
DROP TABLE running_actions;
