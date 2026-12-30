-- +goose Up
-- The check-in default goes from 2h to 30m (spec
-- 2026-12-29-watchman-manager-design.md §2.3, D11). checkin_digest is the
-- digest of what the last check-in read, checkin_pr_seen the last PR line read
-- of each armed session (JSON: session id -> line).
ALTER TABLE watchman_goals ADD COLUMN checkin_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE watchman_goals ADD COLUMN checkin_pr_seen TEXT NOT NULL DEFAULT '';
-- A workbench without a stored interval had the old default: its waiting
-- check-ins come forward to at most 30 minutes from now. A slot in flight
-- keeps the due time, which is its lease.
UPDATE watchman_goals SET checkin_due_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '+30 minutes')
WHERE checkin_slot IS NULL
  AND checkin_due_at > strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '+30 minutes')
  AND EXISTS (SELECT 1 FROM targets t WHERE t.id = watchman_goals.target_id AND t.project_id IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM watchman_project_settings s WHERE s.workbench_id = t.project_id AND s.key = 'checkin_every'));

-- +goose Down
ALTER TABLE watchman_goals DROP COLUMN checkin_pr_seen;
ALTER TABLE watchman_goals DROP COLUMN checkin_digest;
