-- +goose Up
-- Watchman: holds from the plan (#3950). blocked_by_plan 1 = the step that
-- holds the task came from a "Depends on:" line of its plan
-- (watchmanact.SetPlanHolds), which may move or end it; every other writer of
-- the step writes 0. blocked_plan_line is the line it came from: the plan, the
-- task and what that one depends on. With blocked_by_plan 0 it is the owner's
-- release: a line = the task is free of that one, and the same line never holds
-- it again; '* ' and the task's intent = he took away a block that was not the
-- plan's, so the next look at the plan puts the line that the plan task of that
-- intent has then in its place (db.PlanReleased).
-- A status change empties the step, so targets_clear_block (00259) is made
-- again with both columns. The owner (no status_actor is the owner too) who
-- moves the card out of a block leaves a release; somebody else's end of a
-- plan's hold leaves none; an earlier release stays through any other move. A
-- snooze only puts the task off, so it is no release either.
ALTER TABLE targets ADD COLUMN blocked_by_plan INTEGER NOT NULL DEFAULT 0;
ALTER TABLE targets ADD COLUMN blocked_plan_line TEXT NOT NULL DEFAULT '';

DROP TRIGGER targets_clear_block;
-- +goose StatementBegin
CREATE TRIGGER targets_clear_block AFTER UPDATE OF status ON targets
WHEN OLD.status IS NOT NEW.status
BEGIN
    UPDATE targets SET blocked_who = '', blocked_on = NULL, blocked_step = '', blocked_why = '',
        blocked_until = NULL, blocked_at = NULL, blocked_asked_at = NULL,
        needs_owner_at = NULL, needs_owner_text = '', blocked_by_plan = 0,
        blocked_plan_line = CASE
            WHEN OLD.blocked_by_plan = 1 THEN
                CASE WHEN COALESCE(NEW.status_actor, 'owner') = 'owner' AND NEW.status NOT IN ('blocked', 'snoozed') THEN blocked_plan_line ELSE '' END
            WHEN COALESCE(NEW.status_actor, 'owner') = 'owner' AND NEW.status NOT IN ('blocked', 'snoozed')
                AND (OLD.status = 'blocked' OR OLD.blocked_who != '') THEN '* ' || NEW.intent
            ELSE blocked_plan_line END
    WHERE id = NEW.id
      AND (blocked_who != '' OR blocked_on IS NOT NULL OR blocked_step != '' OR blocked_why != ''
           OR blocked_until IS NOT NULL OR blocked_at IS NOT NULL OR blocked_asked_at IS NOT NULL
           OR needs_owner_at IS NOT NULL OR needs_owner_text != '' OR blocked_by_plan != 0
           OR blocked_plan_line != ''
           OR (OLD.status = 'blocked' AND COALESCE(NEW.status_actor, 'owner') = 'owner'));
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER targets_clear_block;
ALTER TABLE targets DROP COLUMN blocked_plan_line;
ALTER TABLE targets DROP COLUMN blocked_by_plan;
-- +goose StatementBegin
CREATE TRIGGER targets_clear_block AFTER UPDATE OF status ON targets
WHEN OLD.status IS NOT NEW.status
BEGIN
    UPDATE targets SET blocked_who = '', blocked_on = NULL, blocked_step = '', blocked_why = '',
        blocked_until = NULL, blocked_at = NULL, blocked_asked_at = NULL,
        needs_owner_at = NULL, needs_owner_text = ''
    WHERE id = NEW.id
      AND (blocked_who != '' OR blocked_on IS NOT NULL OR blocked_step != '' OR blocked_why != ''
           OR blocked_until IS NOT NULL OR blocked_at IS NOT NULL OR blocked_asked_at IS NOT NULL
           OR needs_owner_at IS NOT NULL OR needs_owner_text != '');
END;
-- +goose StatementEnd
