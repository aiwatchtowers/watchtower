package kb

import (
	"context"
	"database/sql"
	"fmt"

	"watchtower/internal/db"
)

// PruneUnindexedDirty deletes the kb_dirty marks of every source that has
// never been indexed on this host, and returns how many it deleted. The
// daemon calls it while the Knowledge switch is off, the only time nothing
// drains the marks: phaseKnowledgeIndex then runs the guide alone, so the
// marks the source tables' triggers (migrations 00139, 00156, 00164), the
// Atlassian erase (db.EraseAtlassianPeople), a merge of two ideas
// (db.MergeIdeaTx) and the always-on hub's journal Apply
// (internal/aoh/journal kbMark, AOH-02) keep writing would otherwise
// pile up on a host that never indexes (an always-on hub with Knowledge
// off, always-on hub spec §6.3, Task 16).
//
// "Never indexed" is a source with no kb_sources row and no kb_documents
// row. Its marks are redundant: when the switch turns on, its first run
// starts from the empty cursor and renders every key its rows have (Slack
// from rowid 0, the change-marker sources from updated_at/synced_at >= ""
// and Confluence from "" up to the run's horizon), and a mark for a row
// that is gone has no document to delete. So dropping them loses nothing
// (KB-01: the first run equals a from-scratch reindex).
//
// Kept on purpose:
//   - an indexed source's marks (a kb_sources or kb_documents row): its
//     index stays readable while the switch is off (FEAT-01/02) and must
//     catch up with every in-place edit and delete when it turns on again.
//     That table is bounded by the source's distinct document keys (kb_dirty
//     is keyed by source and key; a re-mark bumps gen), not by the number of
//     edits.
//   - the guide (GuideSource): indexed every cycle even with the switch off.
//   - the workbench documents (WorkbenchDocSource): the daemon's run skips a
//     guarded folder, so its first run does not render every key and a mark
//     may be a document's only way in; an always-on hub has no workbenches.
//
// Writers of kb_dirty: the triggers and functions named above (insert or
// bump gen), drainDirty and Reindex (delete), the account purge steps
// (delete an account's key ranges), and this (delete). This runs as one
// write transaction (BEGIN IMMEDIATE), so it sees a source as indexed or
// not as of a committed index batch; a mark inserted after it commits is
// kept until the next call. Accepted race: an indexing run in another
// process (`watchtower kb reindex` while the switch is off) renders a
// source's first batch outside its write transaction; a row edited after
// that render and marked before the batch commits loses its mark if this
// runs in between, and that one document stays stale until its row changes
// again or the next reindex. Failure: an error rolls the delete back; a
// crash leaves the marks as they were. Both are retried at the next cycle.
func PruneUnindexedDirty(ctx context.Context, d *db.DB) (int64, error) {
	var n int64
	err := withTx(ctx, d, func(tx *sql.Tx) error {
		// kb_dirty's primary key leads with source, so the per-source
		// lookups below use indexes (kb_sources' primary key,
		// idx_kb_documents_source_time) — no scan of kb_documents.
		res, err := tx.ExecContext(ctx, `DELETE FROM kb_dirty
			WHERE source NOT IN (?, ?)
			  AND NOT EXISTS (SELECT 1 FROM kb_sources s WHERE s.source = kb_dirty.source)
			  AND NOT EXISTS (SELECT 1 FROM kb_documents k WHERE k.source = kb_dirty.source)`,
			GuideSource, WorkbenchDocSource)
		if err != nil {
			return fmt.Errorf("kb: pruning unindexed dirty marks: %w", err)
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
