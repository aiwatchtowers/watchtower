-- +goose Up
-- Watchtower never opens a link found in synced content (spec
-- docs/superpowers/specs/2026-12-10-no-link-fetch-design.md, KB-04). Every
-- media row that came from opening one goes: the web links (kind 'link') and
-- the images fetched from an external URL (locator 'url:…'). Images that are
-- files of a synced source (Slack files, Confluence attachments, mail parts,
-- chat and target uploads) stay. The 00156 delete trigger marks the parent
-- document of every deleted 'ok' row in kb_dirty, so the next index pass
-- re-renders it without the link sections. No table, column or CHECK
-- changes: the kind CHECK keeps 'link', nothing writes it any more
-- (db.RecordMedia refuses it, db.SweepLinkMedia removes what a stale binary
-- writes with the same predicate).
DELETE FROM media_items WHERE kind = 'link' OR locator LIKE 'url:%';

-- +goose Down
-- Deleted rows are not restored: the fetched summaries are gone for good.
