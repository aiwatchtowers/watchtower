-- +goose Up
-- A merge moves quotes to an idea without touching that idea's row, so the
-- knowledge index, which finds changed ideas by updated_at, never rendered it
-- again. db.MergeIdeaTx now marks the idea; this marks the ones that received
-- a merge before. The next index run renders them and drops the marks.
INSERT INTO kb_dirty (source, key)
SELECT DISTINCT 'idea', 'idea:' || merged_into_id FROM ideas WHERE merged_into_id IS NOT NULL
ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;

-- +goose Down
-- Nothing to undo: a mark only asks for one more render, and one written here
-- cannot be told from one written since.
SELECT 1;
