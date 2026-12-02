-- +goose Up
-- Phone actions still running past their handler's deadline (#2572): a
-- session start, board change or automation run answered held at the
-- deadline, whose real outcome the hub echoes late once it ends. A row lives
-- from the deadline until that late echo is written; one left at a hub start
-- (the hub stopped while it ran) is echoed outcome_unknown. action is the
-- action's identity only (device, ids, kind, order, time), never its params.
CREATE TABLE running_actions (
    record_name TEXT PRIMARY KEY,
    action BLOB NOT NULL
);

-- +goose Down
DROP TABLE running_actions;
