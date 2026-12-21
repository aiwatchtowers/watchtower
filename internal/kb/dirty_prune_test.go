package kb

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func marksOf(t *testing.T, d *db.DB, source string) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT count(*) FROM kb_dirty WHERE source = ?`, source).Scan(&n))
	return n
}

// TestAOHKbDirtyBoundedOnHostWithoutIndex: on a host with Knowledge off
// (the daemon runs the guide alone, then PruneUnindexedDirty), the marks of
// a never-indexed source are pruned however many edits land, an indexed
// source's marks stay for its catch-up, the workbench's are untouched;
// turning Knowledge on afterwards indexes the rows whose marks
// were pruned, with their edited text.
func TestAOHKbDirtyBoundedOnHostWithoutIndex(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	now := testNow()
	offCycle := func() int64 {
		t.Helper()
		_, err := Run(ctx, d, Options{Now: now, Sources: []string{GuideSource}})
		require.NoError(t, err)
		n, err := PruneUnindexedDirty(ctx, d)
		require.NoError(t, err)
		return n
	}

	// Gmail was indexed once (the switch was on before); Slack never was.
	seedGmail(t, d)
	_, err := Run(ctx, d, Options{Now: now, Sources: []string{"gmail"}})
	require.NoError(t, err)
	day, tss := oldDM(t, d, now, "alpha", "gamma", "delta")
	offCycle()

	// Edits and deletes land (a sync, or the always-on hub's journal
	// Apply: both write kb_dirty the same way), cycle after cycle.
	exec(t, d, `DELETE FROM gmail_messages WHERE id = 'm2'`)
	exec(t, d, `INSERT INTO kb_dirty (source, key) VALUES (?, 'wbdoc:1:a.md')`, WorkbenchDocSource)
	for i := range 5 {
		exec(t, d, `UPDATE messages SET text = ? WHERE ts = ?`, fmt.Sprintf("beta-%d", i), tss[0])
		exec(t, d, `UPDATE messages SET is_deleted = 1, text = '' WHERE ts = ?`, tss[1])
		require.Positive(t, marksOf(t, d, "slack"))
		before := dirtyCount(t, d)
		pruned := offCycle()
		assert.EqualValues(t, before-dirtyCount(t, d), pruned)
		assert.Zero(t, marksOf(t, d, "slack"), "a never-indexed source's marks are pruned")
		assert.Equal(t, 1, marksOf(t, d, "gmail"), "an indexed source's marks stay for its catch-up")
		assert.Equal(t, 1, marksOf(t, d, WorkbenchDocSource))
		assert.Equal(t, 2, dirtyCount(t, d), "the table does not grow cycle over cycle")
	}
	n, err := PruneUnindexedDirty(ctx, d)
	require.NoError(t, err)
	assert.Zero(t, n, "a second prune finds nothing")

	// Knowledge on: the first Slack run covers the rows whose marks went,
	// and gmail drains its kept mark.
	exec(t, d, `DELETE FROM kb_dirty WHERE source = ?`, WorkbenchDocSource) // a fake no folder backs
	_, err = Run(ctx, d, Options{Now: now})
	require.NoError(t, err)
	got := docText(t, d, slackDayRef("1:D7", day))
	assert.Contains(t, got, "beta-4")
	assert.Contains(t, got, "delta")
	assert.NotContains(t, got, "alpha")
	assert.NotContains(t, got, "gamma")
	assert.NotContains(t, docText(t, d, "gmail:1:t1"), "unique-second-body")
	assert.Zero(t, dirtyCount(t, d))
}

// A source whose first run stopped part-way (a kb_sources row, its cursor
// mid-feed) or that has documents counts as indexed: its marks stay, since
// its next run resumes from that cursor and would not re-render rows behind
// it. The guide and the workbench are never pruned, indexed or not.
func TestPruneUnindexedDirty_KeepsIndexedGuideAndWorkbench(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	exec(t, d, `INSERT INTO kb_sources (source, cursor, updated_at) VALUES ('jira', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	exec(t, d, `INSERT INTO kb_documents (id, source, title, content_hash) VALUES ('linear:1:L-1', 'linear', 't', 'h')`)
	exec(t, d, `INSERT INTO kb_dirty (source, key) VALUES ('jira', 'jira:1:A-1'), ('linear', 'linear:1:L-2'), ('gmail', 'gmail:1:t1'),
		(?, 'guide:x'), (?, 'wbdoc:1:a.md')`, GuideSource, WorkbenchDocSource)
	n, err := PruneUnindexedDirty(ctx, d)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, 1, marksOf(t, d, "jira"))
	assert.Equal(t, 1, marksOf(t, d, "linear"))
	assert.Equal(t, 1, marksOf(t, d, GuideSource))
	assert.Equal(t, 1, marksOf(t, d, WorkbenchDocSource))
	assert.Zero(t, marksOf(t, d, "gmail"))
}

// A failed prune leaves every mark (one transaction) and returns the error.
func TestPruneUnindexedDirty_ErrorKeepsMarks(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	exec(t, d, `INSERT INTO kb_dirty (source, key) VALUES ('gmail', 'gmail:1:t1')`)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err := PruneUnindexedDirty(cctx, d)
	require.Error(t, err)
	assert.Equal(t, 1, dirtyCount(t, d))
}
