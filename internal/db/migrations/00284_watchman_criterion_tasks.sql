-- +goose Up
-- A goal's criteria know the tasks they wait for (#3950, spec
-- 2026-12-29-watchman-manager §5.6). The goal chat's tool replaces the links
-- of one criterion; a criterion whose text changes is a new row, so its links
-- go with the old one, and a deleted task takes its links along.
-- uncheckable is the judge's second column beside the verdict: nothing the
-- work leaves behind could settle the criterion. rewrite_card_rev is the goal
-- revision a card with a new wording was filed for, 0 = none, so a check-in
-- files one card per criterion and revision. plan_finished is the judge's
-- answer to "is every task finished", as its last run found it. The tool runs without a card, as
-- the goal chat's other writes do (00234); an owner's earlier row is kept (OR
-- IGNORE).
CREATE TABLE watchman_criterion_tasks (
    criterion_id INTEGER NOT NULL REFERENCES watchman_criteria(id) ON DELETE CASCADE,
    target_id    INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    PRIMARY KEY (criterion_id, target_id)
);
CREATE INDEX idx_watchman_criterion_tasks_target ON watchman_criterion_tasks(target_id);

ALTER TABLE watchman_criteria ADD COLUMN uncheckable INTEGER NOT NULL DEFAULT 0;
ALTER TABLE watchman_criteria ADD COLUMN rewrite_card_rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE watchman_goals ADD COLUMN plan_finished INTEGER NOT NULL DEFAULT 0;

INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES
    ('watchman_criterion_tasks', 'watchman', 'execute');

-- +goose Down
DELETE FROM tool_trust WHERE surface = 'watchman' AND trust = 'execute' AND tool = 'watchman_criterion_tasks';

ALTER TABLE watchman_goals DROP COLUMN plan_finished;
ALTER TABLE watchman_criteria DROP COLUMN rewrite_card_rev;
ALTER TABLE watchman_criteria DROP COLUMN uncheckable;

DROP INDEX idx_watchman_criterion_tasks_target;
DROP TABLE watchman_criterion_tasks;
