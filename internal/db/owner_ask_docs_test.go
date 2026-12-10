package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionDocAsks(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	mine, other := newTestSession(t, d, pid), newTestSession(t, d, pid)
	review := func(session int64, path, docType string, prev int64) OwnerAsk {
		return OwnerAsk{WorkbenchID: pid, SessionID: sql.NullInt64{Int64: session, Valid: session != 0},
			Kind: AskKindReview, Title: "Review", DocPath: path, DocSnapshot: "# Doc\n", DocType: docType,
			PreviousAskID: sql.NullInt64{Int64: prev, Valid: prev != 0}}
	}
	first := mustInsertAsk(t, d, review(mine, "docs/m.md", "design", 0))
	second := mustInsertAsk(t, d, review(mine, "docs/m.md", "design", first)) // supersedes first
	_, err := d.Exec(`UPDATE owner_asks SET status = 'delivered', answer = '{"verdict":"changes"}' WHERE id = ?`, second)
	require.NoError(t, err)
	legacy := mustInsertAsk(t, d, review(mine, "docs/specs/a.md", "", 0))
	// A stored folder is read as is; NULL (before 00209) as the home folder.
	home := homeFolderID(t, d, pid)
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'hub')`, pid, t.TempDir())
	require.NoError(t, err)
	hub, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE owner_asks SET doc_folder_id = ? WHERE id = ?`, hub, legacy)
	require.NoError(t, err)
	mustInsertAsk(t, d, review(other, "docs/plans/a.md", "plan", 0))
	mustInsertAsk(t, d, review(0, "docs/plans/a.md", "plan", 0))
	mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(mine), Kind: AskKindQuestion, Title: "Q"})

	want := []SessionDocAsk{
		{ID: first, DocFolderID: home, DocType: "design", DocPath: "docs/m.md", Status: "withdrawn"},
		{ID: second, PreviousAskID: first, DocFolderID: home, DocType: "design", DocPath: "docs/m.md", Status: "delivered", Answer: `{"verdict":"changes"}`},
		{ID: legacy, DocFolderID: hub, DocPath: "docs/specs/a.md", Status: "open"},
	}
	got, err := SessionDocAsks(d, mine)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	// Inside a transaction it sees that transaction's own writes.
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		id, _, err := d.InsertOwnerAsk(tx, review(mine, "docs/plans/b.md", "plan", 0))
		require.NoError(t, err)
		got, err := SessionDocAsks(tx, mine)
		require.NoError(t, err)
		assert.Equal(t, append(want, SessionDocAsk{ID: id, DocFolderID: home, DocType: "plan", DocPath: "docs/plans/b.md", Status: "open"}), got)
		return nil
	}))
}
