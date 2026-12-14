-- +goose Up
-- Chat gate, compound Bash lines (#2874 T3, D7, ask #2425): curl and wget
-- are ruled per host now ("curl example.com"), and rm, rmdir, mv, cp,
-- chmod, ln, tar, zip, unzip get no Allow always. A stored whole-program
-- rule for any of them matches nothing any more and would only confuse
-- Settings, so it is deleted. Data only: no schema change. One statement in
-- goose's transaction: a crash part-way rolls it back and the next open runs
-- it again.
DELETE FROM chat_tool_rules
WHERE tool = 'Bash'
  AND pattern IN ('rm', 'rmdir', 'mv', 'cp', 'chmod', 'ln', 'tar', 'zip', 'unzip', 'curl', 'wget');

-- +goose Down
-- The deleted rules are not restored: they matched nothing.
SELECT 1;
