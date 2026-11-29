-- +goose Up
-- Board #2464: a session bound to a target after it started kept its
-- provisional "New session · HH:MM" title (the Desktop asks no AI title for a
-- target-bound session). Name such rows after their target the way a start
-- with that target does (db.TargetSessionTitle): the trimmed text, or
-- "Target #N" when it is empty. A row whose target is gone keeps its title.
UPDATE terminal_sessions
SET title = COALESCE((
    SELECT CASE WHEN trim(t.text, ' ' || char(9, 10, 13)) = '' THEN 'Target #' || t.id
                ELSE trim(t.text, ' ' || char(9, 10, 13)) END
    FROM targets t WHERE t.id = terminal_sessions.target_id), title)
WHERE target_id IS NOT NULL
  AND title_source = 'auto'
  AND title GLOB 'New session · [0-9][0-9]:[0-9][0-9]';

-- +goose Down
-- Irreversible data repair: the provisional times are not kept. No-op.
SELECT 1;
