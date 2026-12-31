package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closable is the ids WatchmanClosableSessions lists; only as there.
func closable(t *testing.T, d *DB, only int64) []int64 {
	t.Helper()
	list, err := d.WatchmanClosableSessions(context.Background(), only)
	require.NoError(t, err)
	var ids []int64
	for _, s := range list {
		ids = append(ids, s.SessionID)
	}
	return ids
}

// landed records the merge step's finished merge of session s on leaf.
func landed(t *testing.T, d *DB, wb, s, leaf int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, created_at, decided_at)
		VALUES (?, ?, ?, 'merge', 'round', (SELECT 1000 + COUNT(*) FROM watchman_items), 'done', 'merged', '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`, wb, s, leaf)
	require.NoError(t, err)
	id, _ := res.LastInsertId()
	return id
}

// A session is listed, finished or not, once its leaf is done and merged; each
// thing still waited for keeps it out.
func TestWatchmanClosableSessions(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := a.d.Exec(sql, args...)
		require.NoError(t, err)
	}
	assert.Empty(t, closable(t, a.d, 0), "its leaf is open")
	run(`UPDATE targets SET status = 'done' WHERE id = ?`, a.l1)
	assert.Empty(t, closable(t, a.d, 0), "its work is not merged")
	m := landed(t, a.d, a.wb, s, a.l1)
	run(`UPDATE watchman_items SET rationale = ? WHERE id = ?`, WatchmanSettledByOwner, m)
	assert.Empty(t, closable(t, a.d, 0), "the owner settled the merge unchecked")
	run(`UPDATE watchman_items SET rationale = '' WHERE id = ?`, m)
	assert.Equal(t, []int64{s}, closable(t, a.d, 0))
	run(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z' WHERE id = ?`, s)
	assert.Equal(t, []int64{s}, closable(t, a.d, s), "a finished one too")
	assert.Empty(t, closable(t, a.d, s+100), "another one alone")

	run(`INSERT INTO owner_asks (project_id, session_id, kind, title) VALUES (?, ?, 'question', 'Which port?')`, a.wb, s)
	assert.Empty(t, closable(t, a.d, 0), "its ask is open")
	run(`UPDATE owner_asks SET status = 'withdrawn'`)

	run(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'handover', 'session', ?, 'queued', '2026-12-01T10:00:00Z')`, a.wb, s, s)
	assert.Empty(t, closable(t, a.d, 0), "its hand-over is not decided")
	run(`UPDATE watchman_items SET state = 'done', error = ? WHERE kind = 'handover'`, WatchmanStartPending)
	assert.Empty(t, closable(t, a.d, 0), "its next session is owed")
	run(`UPDATE watchman_items SET error = ''`)
	assert.Equal(t, []int64{s}, closable(t, a.d, 0))

	child := driveSession(t, a.d, a.wb, a.other)
	run(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, s, child)
	assert.Empty(t, closable(t, a.d, 0), "a sub-session's row names it")
	run(`UPDATE terminal_sessions SET parent_session_id = NULL WHERE id = ?`, child)

	run(`UPDATE terminal_sessions SET delete_requested_at = 'x' WHERE id = ?`, s)
	assert.Empty(t, closable(t, a.d, 0), "being deleted already")
}

// Closing needs the session's own coverage: a covered parent session gives
// its sub-session none.
func TestWatchmanClosableSessions_ParentCoverageIsNoRight(t *testing.T) {
	a := newArmedTree(t)
	parent := driveSession(t, a.d, a.wb, a.l1)
	child := driveSession(t, a.d, a.wb, a.other)
	_, err := a.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	require.NoError(t, err)
	_, err = a.d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, a.other)
	require.NoError(t, err)
	landed(t, a.d, a.wb, child, a.other)
	assert.Empty(t, closable(t, a.d, 0))
	a.arm(t, a.other)
	assert.Equal(t, []int64{child}, closable(t, a.d, 0))
}

// A finished session handed over by its own row keeps it while its close is
// owed: refused, waiting its turn, or marked by a close under way. The owner's
// Take back drops the row at once; a reopened leaf and the end of the session
// drop it with the next prune.
func TestPruneWatchmanArming_KeepsAnOwedClose(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.other) // a.other is not armed
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := a.d.Exec(sql, args...)
		require.NoError(t, err)
	}
	arm := func() {
		t.Helper()
		require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: a.now, ArmedBy: "cli"}))
	}
	left := func() int {
		t.Helper()
		_, err := a.d.PruneWatchmanArming()
		require.NoError(t, err)
		var n int
		require.NoError(t, a.d.QueryRow(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, s).Scan(&n))
		return n
	}
	arm()
	run(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z' WHERE id = ?`, s)
	run(`UPDATE targets SET status = 'done' WHERE id = ?`, a.other)
	landed(t, a.d, a.wb, s, a.other)
	assert.Equal(t, 1, left(), "merged, the close still owed")
	assert.Equal(t, []int64{s}, closable(t, a.d, 0))

	run(`UPDATE terminal_sessions SET delete_requested_at = 'x' WHERE id = ?`, s)
	assert.Equal(t, 1, left(), "a close is under way, or died half-way")
	run(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, s)

	run(`DELETE FROM watchman_arming WHERE scope = 'session'`) // Take back
	assert.Empty(t, closable(t, a.d, 0), "taken back")

	// Only a merge MergedHeads accepts keeps the row: the last one, in the
	// target's own repository.
	first := landed(t, a.d, a.wb, s, a.other)
	last := landed(t, a.d, a.wb, s, a.other)
	res, err := a.d.Exec(`INSERT INTO workbench_folders (workbench_id, name, folder_path, position, added_by) VALUES (?, 'api', '/tmp/api', 9, 'owner')`, a.wb)
	require.NoError(t, err)
	api, _ := res.LastInsertId()
	merged := func() {
		run(`UPDATE watchman_items SET target_id = ?, outcome = 'merged', rationale = '', workbench_folder_id = NULL WHERE kind = 'merge'`, a.other)
		run(`UPDATE targets SET workbench_folder_id = NULL`)
	}
	for _, tc := range []struct {
		name, sql string
		args      []any
	}{
		{"last one settled by owner", `UPDATE watchman_items SET rationale = ? WHERE id = ?`, []any{WatchmanSettledByOwner, last}},
		{"last one parked", `UPDATE watchman_items SET outcome = 'parked' WHERE id = ?`, []any{last}},
		{"item of another target", `UPDATE watchman_items SET target_id = ?, workbench_folder_id = ? WHERE kind = 'merge'`, []any{a.l1, api}},
		{"target moved to another repository", `UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, []any{api, a.other}},
	} {
		merged()
		arm()
		require.Equal(t, 1, left(), tc.name)
		run(tc.sql, tc.args...)
		assert.Empty(t, closable(t, a.d, 0), tc.name)
		assert.Zero(t, left(), tc.name)
	}
	merged()
	arm()
	run(`UPDATE watchman_items SET outcome = 'parked' WHERE id = ?`, first)
	assert.Equal(t, 1, left(), "an earlier one parked: the last one landed")
	run(`UPDATE watchman_items SET target_id = ? WHERE kind = 'merge'`, a.l1)
	assert.Equal(t, 1, left(), "the session's own merges in the target's repository count, as they do for the close")
	assert.Equal(t, []int64{s}, closable(t, a.d, 0))

	run(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, a.other)
	assert.Zero(t, left(), "its leaf is open again")
	arm()
	run(`UPDATE targets SET status = 'done' WHERE id = ?`, a.other)
	run(`DELETE FROM terminal_sessions WHERE id = ?`, s)
	assert.Zero(t, left(), "closed")
}

// What the caller writes with the delete lands only with it: an error keeps
// the row, and a delete that takes no row writes nothing.
func TestDeleteMarkedChildless_WritesWithTheDelete(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	ctx := context.Background()
	ok, err := a.d.MarkTerminalDeleteRequested(ctx, s, closeStampA)
	require.NoError(t, err)
	require.True(t, ok)
	calls := 0
	with := func(*sql.Tx) error { calls++; return nil }
	gone, err := a.d.DeleteMarkedChildlessTerminalSession(ctx, s, "another stamp", nil, with)
	require.NoError(t, err)
	assert.False(t, gone)
	assert.Zero(t, calls)
	_, err = a.d.DeleteMarkedChildlessTerminalSession(ctx, s, closeStampA, nil, func(*sql.Tx) error { return errors.New("disk full") })
	require.Error(t, err)
	gone, err = a.d.DeleteMarkedChildlessTerminalSession(ctx, s, closeStampA, nil, with)
	require.NoError(t, err)
	assert.True(t, gone, "the failed one kept the row")
	assert.Equal(t, 1, calls)
}

// The close's own check reads the marked session as if it were not marked, in
// the mark's and in the delete's transaction; its refusal changes nothing.
func TestMarkedSession_CheckedWithItsMarkLifted(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	_, err := a.d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, a.l1)
	require.NoError(t, err)
	landed(t, a.d, a.wb, s, a.l1)
	ctx := context.Background()
	takenBack := errors.New("taken back")
	covered := func(tx *sql.Tx) error {
		list, err := WatchmanClosableSessionsOn(ctx, tx, s)
		if err == nil && len(list) == 0 {
			err = takenBack
		}
		return err
	}
	stamp := func() string {
		at, err := a.d.TerminalDeleteRequestedAt(ctx, s)
		require.NoError(t, err)
		return at
	}
	_, err = a.d.Exec(`UPDATE watchman_arming SET ref_id = ref_id + 1000`)
	require.NoError(t, err)
	_, err = a.d.MarkTerminalClosing(ctx, s, closeStampA, covered)
	require.ErrorIs(t, err, takenBack)
	assert.Empty(t, stamp(), "a Take back before the mark wins")

	_, err = a.d.Exec(`UPDATE watchman_arming SET ref_id = ref_id - 1000`)
	require.NoError(t, err)
	marked, err := a.d.MarkTerminalClosing(ctx, s, closeStampA, covered)
	require.NoError(t, err)
	require.True(t, marked)
	require.NoError(t, a.d.CheckMarkedSession(ctx, s, closeStampA, covered))
	require.ErrorIs(t, a.d.CheckMarkedSession(ctx, s, "another stamp", covered), ErrCloseMarkLost)
	assert.Equal(t, closeStampA, stamp())

	_, err = a.d.Exec(`UPDATE watchman_arming SET ref_id = ref_id + 1000`)
	require.NoError(t, err)
	require.ErrorIs(t, a.d.CheckMarkedSession(ctx, s, closeStampA, covered), takenBack)
	_, err = a.d.DeleteMarkedChildlessTerminalSession(ctx, s, closeStampA, covered, nil)
	require.ErrorIs(t, err, takenBack)
	assert.Equal(t, closeStampA, stamp(), "the row stays, still marked")
	_, err = a.d.Exec(`UPDATE watchman_arming SET ref_id = ref_id - 1000`)
	require.NoError(t, err)
	gone, err := a.d.DeleteMarkedChildlessTerminalSession(ctx, s, closeStampA, covered, nil)
	require.NoError(t, err)
	assert.True(t, gone)
}

// A close left half-way is settled once: its own mark is lifted, another
// writer's stays, and a row that is gone gets its line.
func TestSettleWatchmanClose(t *testing.T) {
	for _, tc := range []struct {
		name, now    string // how the row looks: its stamp, "gone" = deleted
		lifted, line bool
		stays        string
	}{
		{name: "its own mark", now: closeStampA, lifted: true},
		{name: "another writer's mark", now: "another stamp", stays: "another stamp"},
		{name: "no mark", now: ""},
		{name: "deleted by the app", now: "gone", line: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newArmedTree(t)
			s := driveSession(t, a.d, a.wb, a.l1)
			ctx := context.Background()
			i := WatchmanCloseIntent{WorkbenchID: a.wb, SessionID: s, TargetID: a.l1, Stamp: closeStampA, Stopped: true}
			require.NoError(t, a.d.WithTx(func(tx *sql.Tx) error { return a.d.SetWatchmanCloseIntent(tx, i) }))
			list, err := a.d.WatchmanCloseIntents(ctx)
			require.NoError(t, err)
			require.Equal(t, []WatchmanCloseIntent{i}, list)
			if tc.now == "gone" {
				_, err = a.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, s)
			} else {
				_, err = a.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = NULLIF(?, '') WHERE id = ?`, tc.now, s)
			}
			require.NoError(t, err)

			lines := 0
			closed := func(*sql.Tx) error { lines++; return nil }
			lifted, err := a.d.SettleWatchmanClose(ctx, i, closed)
			require.NoError(t, err)
			assert.Equal(t, tc.lifted, lifted)
			assert.Equal(t, tc.line, lines == 1)
			if tc.now != "gone" {
				at, err := a.d.TerminalDeleteRequestedAt(ctx, s)
				require.NoError(t, err)
				assert.Equal(t, tc.stays, at)
			}
			list, err = a.d.WatchmanCloseIntents(ctx)
			require.NoError(t, err)
			assert.Empty(t, list)
			_, err = a.d.SettleWatchmanClose(ctx, i, closed)
			require.NoError(t, err)
			assert.LessOrEqual(t, lines, 1, "settled once")
		})
	}
}

// A check-in's close is another process's: while its mark stands it is left
// alone, and once the mark is gone only its record goes, with no line. A record
// another close wrote since the settle read its own is not touched.
func TestSettleWatchmanClose_Checkin(t *testing.T) {
	ctx := context.Background()
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	i := WatchmanCloseIntent{WorkbenchID: a.wb, SessionID: s, Stamp: closeStampA, Stopped: true, Checkin: true}
	settle := func(i WatchmanCloseIntent) (left int) {
		t.Helper()
		lifted, err := a.d.SettleWatchmanClose(ctx, i, func(*sql.Tx) error { t.Error("a line for a check-in's close"); return nil })
		require.NoError(t, err)
		assert.False(t, lifted)
		list, err := a.d.WatchmanCloseIntents(ctx)
		require.NoError(t, err)
		return len(list)
	}
	begin := func() {
		t.Helper()
		marked, err := a.d.MarkTerminalClosing(ctx, s, closeStampA, func(tx *sql.Tx) error { return a.d.SetWatchmanCloseIntent(tx, i) })
		require.NoError(t, err)
		require.True(t, marked)
	}
	begin()
	older := i
	older.Stamp, older.Checkin = "2026-01-01T00:00:00Z", false
	assert.Equal(t, 1, settle(older), "another close's record")
	assert.Equal(t, 1, settle(i), "it may be under way")
	at, err := a.d.TerminalDeleteRequestedAt(ctx, s)
	require.NoError(t, err)
	assert.Equal(t, closeStampA, at)

	require.NoError(t, a.d.ClearTerminalDeleteRequested(ctx, s, closeStampA))
	assert.Zero(t, settle(i), "the close was given up")
	begin()
	_, err = a.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, s)
	require.NoError(t, err)
	assert.Zero(t, settle(i), "the app finished the delete")
}

// A group session that finished holds the group's leaves until its hand-over
// is settled: the next session goes on with the same leaves.
func TestClaim_NextTaskGroupHandoverNotSettled(t *testing.T) {
	a := newArmedTree(t)
	task := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.l1), "task")
	group := driveSession(t, a.d, a.wb, a.l1)
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := a.d.Exec(sql, args...)
		require.NoError(t, err)
	}
	run(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, wmTime(a.now), group)
	run(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'handover', 'session', ?, 'queued', ?)`, a.wb, group, group, wmTime(a.now))
	taken := func() bool {
		t.Helper()
		got, err := a.d.WatchmanGroupTaken(context.Background(), a.r, task, a.now)
		require.NoError(t, err)
		return got
	}
	assert.True(t, taken(), "not decided")
	run(`UPDATE watchman_items SET state = 'done', error = ?`, WatchmanStartPending)
	assert.True(t, taken(), "its next session is owed")
	assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, WatchmanStart{TargetID: task, NextTask: true, DriveRoot: a.r}))
	run(`UPDATE watchman_items SET error = '', outcome = 'parked'`)
	assert.True(t, taken(), "parked for the owner")
	run(`UPDATE watchman_items SET owner_done_at = ?`, wmTime(a.now))
	assert.False(t, taken(), "the owner settled it")
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: task, NextTask: true, DriveRoot: a.r}))
}
