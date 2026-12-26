package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 00259 (#1393): guard passes on watchman_items, the step that
// unblocks a board task on targets, and watchman_lines.

// blockColumns are the nine targets columns the clearing trigger empties.
var blockColumns = []string{
	"blocked_who", "blocked_on", "blocked_step", "blocked_why", "blocked_until",
	"blocked_at", "blocked_asked_at", "needs_owner_at", "needs_owner_text",
}

// storeBlock fills all nine block columns of a target.
func storeBlock(t *testing.T, d *DB, id int64) {
	t.Helper()
	_, err := d.Exec(`UPDATE targets SET blocked_who = 'task', blocked_on = 7, blocked_step = 'Merge the parser',
		blocked_why = 'The importer reads its output', blocked_until = '2026-12-26T10:00:00Z',
		blocked_at = '2026-12-25T10:00:00Z', blocked_asked_at = '2026-12-25T11:00:00Z',
		needs_owner_at = '2026-12-25T12:00:00Z', needs_owner_text = 'Merge the parser?' WHERE id = ?`, id)
	require.NoError(t, err)
	require.Len(t, setBlockColumns(t, d.DB, id), len(blockColumns))
}

// setBlockColumns returns the target's block columns that hold a value.
func setBlockColumns(t *testing.T, raw *sql.DB, id int64) []string {
	t.Helper()
	var set []string
	for _, col := range blockColumns {
		var v string
		require.NoError(t, raw.QueryRow(`SELECT COALESCE(`+col+`, '') FROM targets WHERE id = ?`, id).Scan(&v), col)
		if v != "" {
			set = append(set, col)
		}
	}
	return set
}

func TestMigration259_StatusChangeClearsTheBlock(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "importer")
	setTargetStatusRaw(t, d, id, "blocked")
	storeBlock(t, d, id)
	before := len(statusHistory(t, d, id))

	_, err := d.Exec(`UPDATE targets SET text = 'importer v2' WHERE id = ?`, id)
	require.NoError(t, err)
	assert.Len(t, setBlockColumns(t, d.DB, id), len(blockColumns), "a text change keeps the block")
	setTargetStatusRaw(t, d, id, "blocked")
	assert.Len(t, setBlockColumns(t, d.DB, id), len(blockColumns), "the same status written again keeps the block")

	setTargetStatusRaw(t, d, id, "in_progress")
	assert.Empty(t, setBlockColumns(t, d.DB, id))
	assert.Len(t, statusHistory(t, d, id), before+1, "the clear writes no history of its own")
}

// The clear works with recursive triggers on, and with the statement that
// writes status and board column together (PROJ-19).
func TestMigration259_ClearWithColumnAndRecursiveTriggers(t *testing.T) {
	d := openTestDB(t)
	_, err := d.Exec(`PRAGMA recursive_triggers = ON`)
	require.NoError(t, err)
	wb := newTestWorkbench(t, d)
	cols := replaceColumns(t, d, wb, BoardColumn{Status: "in_progress", Title: "Code"})
	code := columnID(t, cols, "Code")
	id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "importer")
	setTargetStatusRaw(t, d, id, "blocked")
	storeBlock(t, d, id)
	before := len(statusHistory(t, d, id))

	setColumn(t, d, id, "in_progress", &code)

	assert.Empty(t, setBlockColumns(t, d.DB, id))
	assert.Equal(t, "in_progress", targetStatus(t, d, id))
	assert.Equal(t, nullID(code), targetColumn(t, d, id))
	h := statusHistory(t, d, id)
	require.Len(t, h, before+1)
	assert.Equal(t, [3]string{"blocked", "in_progress", "agent"}, transitions(h)[before])
}

// A parent's status is written by the rollup trigger (PROJ-05), so its block
// goes from inside that trigger.
func TestMigration259_RollupClearsTheParentsBlock(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	parent := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "feature")
	child := SeedTestWorkbenchTarget(t, d, wb, nullID(parent), "importer")
	setTargetStatusRaw(t, d, child, "blocked")
	require.Equal(t, "blocked", targetStatus(t, d, parent))
	storeBlock(t, d, parent)

	setTargetStatusRaw(t, d, child, "in_progress")

	assert.Equal(t, "in_progress", targetStatus(t, d, parent))
	assert.Empty(t, setBlockColumns(t, d.DB, parent))
}

func TestMigration259_OneOpenCheckPerCall(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	insert := func(refID, session int64, kind, key string) error {
		_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, guard_key, created_at)
			VALUES (?, ?, ?, 'guard', ?, ?, '2026-12-25T10:00:00Z')`, wb, session, kind, refID, key)
		return err
	}
	require.NoError(t, insert(1, 5, "guard", "k1"))
	err := insert(2, 5, "guard", "k1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UNIQUE constraint failed: watchman_items.session_id, watchman_items.guard_key")
	require.NoError(t, insert(2, 6, "guard", "k1"), "another session")
	require.NoError(t, insert(3, 5, "guard", "k2"), "another call")
	require.NoError(t, insert(4, 5, "permission", "k1"), "another kind")

	_, err = d.Exec(`UPDATE watchman_items SET state = 'done' WHERE ref_id = 1`)
	require.NoError(t, err)
	require.NoError(t, insert(5, 5, "guard", "k1"), "the first is done")

	require.NoError(t, insert(6, 5, "guard", ""))
	require.NoError(t, insert(7, 5, "guard", ""), "an empty key is no call")
}

func TestMigration259_LinesFollowTheirSessionAndTarget(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "importer")
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (?, 'claude', 'importer', '/tmp/acme', 's1')`, wb)
	require.NoError(t, err)
	session, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO watchman_lines (session_id, target_id, line, created_at)
		VALUES (?, ?, 'Go on.', '2026-12-25T10:00:00Z')`, session, id)
	require.NoError(t, err)

	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, session)
	require.NoError(t, err)
	var gotSession sql.NullInt64
	var deliveredAt sql.NullString
	var delivery string
	require.NoError(t, d.QueryRow(`SELECT session_id, delivered_at, delivery FROM watchman_lines WHERE target_id = ?`, id).
		Scan(&gotSession, &deliveredAt, &delivery))
	assert.False(t, gotSession.Valid, "a deleted session leaves the line")
	assert.False(t, deliveredAt.Valid)
	assert.Empty(t, delivery)

	_, err = d.Exec(`DELETE FROM targets WHERE id = ?`, id)
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_lines`).Scan(&n))
	assert.Zero(t, n, "a deleted target takes its lines")
}

// Rows written before 00259 keep their values and read back with empty new
// columns, and the Down gives them back as they were.
func TestMigration259_OldRowsKeep(t *testing.T) {
	raw := openRawDBAtVersion(t, 258)
	_, err := raw.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO targets (id, text, level, custom_label, period_start, period_end, source_type, project_id, status)
		VALUES (1, 'importer', 'custom', 'project', '2026-12-25', '2026-12-25', 'chat', 1, 'blocked')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, question, created_at)
		VALUES (1, 1, 5, 1, 'guard', 'guard', 1, 'done', 'parked', 'make deploy', '2026-12-24T10:00:00Z')`)
	require.NoError(t, err)
	checkOld := func() {
		t.Helper()
		var status, outcome, question string
		require.NoError(t, raw.QueryRow(`SELECT t.status, i.outcome, i.question FROM targets t JOIN watchman_items i ON i.target_id = t.id`).
			Scan(&status, &outcome, &question))
		assert.Equal(t, []string{"blocked", "parked", "make deploy"}, []string{status, outcome, question})
	}

	require.NoError(t, gooseUpTo(raw, "migrations", 259))

	checkOld()
	assert.Empty(t, setBlockColumns(t, raw, 1))
	for _, col := range []string{"guard_key", "guard_text", "guard_branch", "pass_by", "merge_pr", "push_refs"} {
		var v string // NOT NULL DEFAULT '': a NULL fails the scan
		require.NoError(t, raw.QueryRow(`SELECT `+col+` FROM watchman_items WHERE id = 1`).Scan(&v), col)
		assert.Empty(t, v, col)
	}
	for _, col := range []string{"pass_until", "pass_used_at", "push_used_at", "guard_task"} {
		var v sql.NullString
		require.NoError(t, raw.QueryRow(`SELECT `+col+` FROM watchman_items WHERE id = 1`).Scan(&v), col)
		assert.False(t, v.Valid, col)
	}

	require.NoError(t, gooseDownTo(raw, "migrations", 258))
	checkOld()
	assert.False(t, columnNames(t, raw, "targets")["blocked_who"])
	assert.False(t, columnNames(t, raw, "watchman_items")["guard_key"])
	require.NoError(t, gooseUpTo(raw, "migrations", 259))
	checkOld()
}
