-- +goose Up
-- Board #2464: title_target_id records that a session's title was derived
-- from a target (a start with it, or a later binding that renamed it), so a
-- binding knows which titles it may replace. NULL = not derived from a
-- target. No FK: the id only marks the title as target-derived.
ALTER TABLE terminal_sessions ADD COLUMN title_target_id INTEGER;

-- The trimmed text below uses Go's strings.TrimSpace set (db.TargetSessionTitle).
-- Rows started with a target (never re-bound: target_bound_at NULL) and still
-- named after it are target-derived; a launch title later bound to a target
-- of the same text is not.
UPDATE terminal_sessions
SET title_target_id = target_id
WHERE target_id IS NOT NULL
  AND target_bound_at IS NULL
  AND title_source = 'auto'
  AND title = (
    SELECT CASE WHEN trim(t.text, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288)) = '' THEN 'Target #' || t.id
                ELSE trim(t.text, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288)) END
    FROM targets t WHERE t.id = terminal_sessions.target_id);

-- A session bound to a target after it started kept its provisional
-- "New session · HH:MM" title (the Desktop asks no AI title for a
-- target-bound session): name it after its target the way a start with that
-- target does, the trimmed text or "Target #N" when it is empty.
UPDATE terminal_sessions
SET title = (
        SELECT CASE WHEN trim(t.text, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288)) = '' THEN 'Target #' || t.id
                    ELSE trim(t.text, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288)) END
        FROM targets t WHERE t.id = terminal_sessions.target_id),
    title_target_id = target_id
WHERE target_id IS NOT NULL
  AND title_source = 'auto'
  AND title GLOB 'New session · [0-9][0-9]:[0-9][0-9]'
  AND EXISTS (SELECT 1 FROM targets t WHERE t.id = terminal_sessions.target_id);

-- +goose Down
-- The renamed titles stay: the provisional times are not kept.
ALTER TABLE terminal_sessions DROP COLUMN title_target_id;
