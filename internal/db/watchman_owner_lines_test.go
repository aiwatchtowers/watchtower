package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ownerLinesNow = time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)

// ownerSession is a saved session with one conversation read up to offset.
func ownerSession(id, target int64, cursor string) OwnerSession {
	return OwnerSession{SessionID: id, WorkbenchID: 1, Title: "acme", TargetID: target,
		Conversations: map[string]OwnerConversation{"c1": {Cursor: cursor, ReadAt: ownerLinesNow, Complete: true}},
		ReadTo:        ownerLinesNow, FirstSavedAt: ownerLinesNow, SavedAt: ownerLinesNow}
}

func ownerLine(id, text string, at time.Time) OwnerLine {
	return OwnerLine{Conv: "c1", EntryID: id, At: at, Text: text}
}

func saveOwner(t *testing.T, d *DB, s OwnerSession, from map[string]string, lines ...OwnerLine) {
	t.Helper()
	saved, err := d.SaveOwnerLines(s, from, lines)
	require.NoError(t, err)
	require.True(t, saved)
}

// plantOwner saves one line and one approval's read for s.
func plantOwner(t *testing.T, d *DB, s OwnerSession) {
	t.Helper()
	saveOwner(t, d, s, nil, ownerLine("e1", "do not merge yet", ownerLinesNow))
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return SaveOwnerReadsTx(tx, 100+s.SessionID, 1, "/tmp/acme", "feature/a", map[int64]time.Time{s.SessionID: ownerLinesNow})
	}))
}

// ownerRows counts the rows of one session in the three tables.
func ownerRows(t *testing.T, d *DB, session int64) [3]int {
	t.Helper()
	return [3]int{
		countRows(t, d, `SELECT COUNT(*) FROM watchman_owner_sessions WHERE session_id = ?`, session),
		countRows(t, d, `SELECT COUNT(*) FROM watchman_owner_lines WHERE session_id = ?`, session),
		countRows(t, d, `SELECT COUNT(*) FROM watchman_owner_reads WHERE session_id = ?`, session),
	}
}

func pruneOwner(t *testing.T, d *DB, now time.Time) int64 {
	t.Helper()
	n, err := d.PruneOwnerLines(context.Background(), now)
	require.NoError(t, err)
	return n
}

func ownerArm(t *testing.T, d *DB, scope string, ref int64) {
	t.Helper()
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: scope, RefID: ref, ArmedAt: ownerLinesNow, ArmedBy: "desktop"}))
}

func ownerDisarm(t *testing.T, d *DB, scope string, ref int64) {
	t.Helper()
	ok, err := d.DeleteWatchmanArming(scope, ref)
	require.NoError(t, err)
	require.True(t, ok)
}

var (
	kept    = [3]int{1, 1, 1}
	dropped = [3]int{}
)

func TestMigration00290_WatchmanOwnerLines(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 289)
	tables := func() (n int) {
		require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'watchman_owner_%'`).Scan(&n))
		return n
	}
	applyNextMigration(t, raw)
	assert.Equal(t, 3, tables())
	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Zero(t, tables())
}

func TestSaveOwnerLines_RoundTrip(t *testing.T) {
	d := openTestDB(t)
	none, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Nil(t, none)
	assert.Empty(t, lines)

	s := OwnerSession{SessionID: 7, WorkbenchID: 1, Title: "Inbox cleanup", TargetID: 3, ParentSessionID: 5, GoalTargets: []int64{3, 1},
		Conversations: map[string]OwnerConversation{
			"c1": {Cursor: "c1:120@1.2", ReadAt: ownerLinesNow, Complete: true},
			"c2": {GoneAt: ownerLinesNow.Add(time.Second)},
		},
		ReadTo: ownerLinesNow.Add(5 * time.Nanosecond), FirstSavedAt: ownerLinesNow}
	// Two lines of one moment keep the order they were saved in.
	want := []OwnerLine{
		ownerLine("z", "first", ownerLinesNow),
		ownerLine("a", "second", ownerLinesNow),
		ownerLine("m", "later", ownerLinesNow.Add(time.Millisecond)),
	}
	saveOwner(t, d, s, nil, want...)
	got, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, s, *got)
	assert.True(t, got.SavedAt.IsZero(), "never saved in full")
	assert.Equal(t, want, lines)

	var raw string
	require.NoError(t, d.QueryRow(`SELECT conversations FROM watchman_owner_sessions`).Scan(&raw))
	var stored map[string]map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &stored))
	assert.Equal(t, map[string]any{"cursor": "c1:120@1.2", "read_at": "2026-12-31T09:00:00Z", "complete": true}, stored["c1"])
}

func TestSaveOwnerLines_TwiceIsTheSame(t *testing.T) {
	d := openTestDB(t)
	s := ownerSession(7, 0, "c1:10")
	saveOwner(t, d, s, nil, ownerLine("e1", "one", ownerLinesNow))
	saveOwner(t, d, s, map[string]string{"c1": "c1:10"}, ownerLine("e1", "one", ownerLinesNow))
	assert.Equal(t, [3]int{1, 1, 0}, ownerRows(t, d, 7))
}

func TestSaveOwnerLines_KeepsEarlierLines(t *testing.T) {
	d := openTestDB(t)
	saveOwner(t, d, ownerSession(7, 0, "c1:10"), nil, ownerLine("e1", "one", ownerLinesNow))
	later := ownerSession(7, 4, "c1:20")
	later.Title, later.FirstSavedAt, later.SavedAt = "renamed", ownerLinesNow.Add(time.Hour), ownerLinesNow.Add(time.Hour)
	saveOwner(t, d, later, map[string]string{"c1": "c1:10"}, ownerLine("e2", "two", ownerLinesNow.Add(time.Minute)))

	got, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	later.FirstSavedAt = ownerLinesNow // the first save's
	assert.Equal(t, later, *got)
	require.Len(t, lines, 2)
	assert.Equal(t, []string{"one", "two"}, []string{lines[0].Text, lines[1].Text})
}

// An entry read again with more text (sessionfeed: callers upsert by id)
// keeps its row and its place.
func TestSaveOwnerLines_GrownEntry(t *testing.T) {
	d := openTestDB(t)
	saveOwner(t, d, ownerSession(7, 0, "c1:10"), nil, ownerLine("e1", "do", ownerLinesNow), ownerLine("e2", "two", ownerLinesNow))
	saveOwner(t, d, ownerSession(7, 0, "c1:20"), map[string]string{"c1": "c1:10"}, ownerLine("e1", "do not merge", ownerLinesNow))
	_, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, []OwnerLine{ownerLine("e1", "do not merge", ownerLinesNow), ownerLine("e2", "two", ownerLinesNow)}, lines)
}

func TestSaveOwnerLines_FromMustBeTheStoredCursors(t *testing.T) {
	d := openTestDB(t)
	first := ownerSession(7, 0, "c1:10")
	first.Conversations["gone"] = OwnerConversation{GoneAt: ownerLinesNow} // no cursor: nothing to compare
	saveOwner(t, d, first, nil, ownerLine("e1", "one", ownerLinesNow))
	for name, from := range map[string]map[string]string{
		"none":    nil,
		"older":   {"c1": "c1:5"},
		"another": {"c2": "c1:10"},
		"more":    {"c1": "c1:10", "c2": "c2:1"},
	} {
		saved, err := d.SaveOwnerLines(ownerSession(7, 0, "c1:99"), from, []OwnerLine{ownerLine("e2", "two", ownerLinesNow)})
		require.NoError(t, err, name)
		assert.False(t, saved, name)
	}
	got, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, first, *got)
	assert.Len(t, lines, 1)

	saved, err := d.SaveOwnerLines(ownerSession(8, 0, "c1:1"), map[string]string{"c1": "c1:10"}, nil)
	require.NoError(t, err)
	assert.False(t, saved, "a session pruned since the read")
	assert.Equal(t, dropped, ownerRows(t, d, 8))
}

// Two savers that read from the same cursors: one saves, the other is told,
// reads again and saves the rest. No line is doubled or lost.
func TestSaveOwnerLines_TwoSavers(t *testing.T) {
	d := openTestDB(t)
	saveOwner(t, d, ownerSession(7, 0, "c1:10"), nil, ownerLine("e1", "one", ownerLinesNow))
	from := map[string]string{"c1": "c1:10"}
	e2, e3 := ownerLine("e2", "two", ownerLinesNow.Add(time.Second)), ownerLine("e3", "three", ownerLinesNow.Add(2*time.Second))
	reads := []struct {
		cursor string
		lines  []OwnerLine
	}{{"c1:20", []OwnerLine{e2}}, {"c1:30", []OwnerLine{e2, e3}}}
	var saved [2]bool
	var errs [2]error
	var wg sync.WaitGroup
	for i, r := range reads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			saved[i], errs[i] = d.SaveOwnerLines(ownerSession(7, 0, r.cursor), from, r.lines)
		}()
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.NotEqual(t, saved[0], saved[1], "exactly one saves")
	if saved[0] {
		saveOwner(t, d, ownerSession(7, 0, "c1:30"), map[string]string{"c1": "c1:20"}, e3)
	}
	_, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, []OwnerLine{ownerLine("e1", "one", ownerLinesNow), e2, e3}, lines)
}

func TestSaveOwnerReadsTx(t *testing.T) {
	d := openTestDB(t)
	save := func(round int64, readTo map[int64]time.Time) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return SaveOwnerReadsTx(tx, round, 1, "/tmp/acme", "feature/a", readTo)
		}))
	}
	save(1, map[int64]time.Time{7: ownerLinesNow, 8: ownerLinesNow})
	save(1, map[int64]time.Time{7: ownerLinesNow.Add(time.Second)})
	save(2, map[int64]time.Time{7: ownerLinesNow})
	assert.Equal(t, 3, countRows(t, d, `SELECT COUNT(*) FROM watchman_owner_reads WHERE workbench_id = 1 AND folder_root = '/tmp/acme' AND branch = 'feature/a'`))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_owner_reads WHERE round_id = 1 AND session_id = 7 AND read_to = '2026-12-31T09:00:01.000000000Z'`))
}

func TestOwnerLines_OutliveTheSession(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	plantGoal(t, d, 1)
	ownerArm(t, d, "target", 1)
	wmSession(t, d, 7, 1, "claude", 1, false)
	plantOwner(t, d, ownerSession(7, 1, "c1:10"))
	_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = 7`)
	require.NoError(t, err)
	assert.Equal(t, kept, ownerRows(t, d, 7))
	assert.Zero(t, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, kept, ownerRows(t, d, 7))
}

// A Take back of the goal's only handed-over session, a prune, an Undo: the
// lines of a closed session are still there. Without the Undo they go at the
// first pass after the 38 s (P7).
func TestPruneOwnerLines_WaitsForUndo(t *testing.T) {
	for _, undo := range []bool{true, false} {
		d := openTestDB(t)
		wmTestWorkbench(t, d, 1)
		wmTarget(t, d, 1, nil)
		wmTarget(t, d, 2, 1)
		plantGoal(t, d, 1)
		wmSession(t, d, 7, 1, "claude", 1, false)
		ownerArm(t, d, "session", 7)
		plantOwner(t, d, ownerSession(8, 2, "c1:10")) // closed: no terminal_sessions row
		require.Zero(t, pruneOwner(t, d, ownerLinesNow), "the goal is in hand through its session")

		ownerDisarm(t, d, "session", 7)
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return SaveWatchmanTakebackTx(tx, 7, WatchmanTakeback{Scope: "session", RefID: 7, ArmedBy: "desktop", TakenAt: ownerLinesNow})
		}))
		assert.Zero(t, pruneOwner(t, d, ownerLinesNow.Add(WatchmanTakebackKeep)), "it can still be undone")
		assert.Equal(t, kept, ownerRows(t, d, 8))
		if undo {
			ownerArm(t, d, "session", 7)
		}
		n := pruneOwner(t, d, ownerLinesNow.Add(WatchmanTakebackKeep+time.Nanosecond))
		if undo {
			assert.Zero(t, n)
			assert.Equal(t, kept, ownerRows(t, d, 8))
		} else {
			assert.EqualValues(t, 1, n)
			assert.Equal(t, dropped, ownerRows(t, d, 8))
		}
	}
}

// Targets: 1 (goal) > 2 (goal) > 3; 4 (goal) apart; 5 with no goal. All saved
// sessions are closed ones.
func TestPruneOwnerLines_GoalsAbove(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	for id, parent := range map[int64]any{1: nil, 4: nil, 5: nil} {
		wmTarget(t, d, id, parent)
	}
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, 2)
	for _, g := range []int64{1, 2, 4} {
		plantGoal(t, d, g)
		ownerArm(t, d, "target", g)
	}
	plantOwner(t, d, ownerSession(13, 3, "c1:1"))
	plantOwner(t, d, ownerSession(14, 4, "c1:1"))
	plantOwner(t, d, ownerSession(15, 5, "c1:1"))
	plantOwner(t, d, ownerSession(16, 0, "c1:1"))

	assert.EqualValues(t, 2, pruneOwner(t, d, ownerLinesNow), "no goal above")
	assert.Equal(t, dropped, ownerRows(t, d, 15))
	assert.Equal(t, dropped, ownerRows(t, d, 16))

	ownerDisarm(t, d, "target", 2) // the inner goal is taken back or reached
	assert.Zero(t, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, kept, ownerRows(t, d, 13), "the outer goal goes on")

	ownerDisarm(t, d, "target", 1)
	assert.EqualValues(t, 1, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, dropped, ownerRows(t, d, 13))
	assert.Equal(t, kept, ownerRows(t, d, 14), "another goal's rows")
}

func TestPruneOwnerLines_TargetMovedOrDeleted(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	for _, id := range []int64{1, 9} {
		wmTarget(t, d, id, nil)
		plantGoal(t, d, id)
	}
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, 1)
	ownerArm(t, d, "target", 1)
	with := func(id, target int64, goals ...int64) OwnerSession {
		s := ownerSession(id, target, "c1:1")
		s.GoalTargets = goals
		return s
	}
	plantOwner(t, d, with(12, 2, 1))  // its target is moved out of the goal
	plantOwner(t, d, with(13, 3, 1))  // its target is deleted, the goal is in hand
	plantOwner(t, d, with(14, 77, 9)) // its target is deleted, the goal is not
	_, err := d.Exec(`UPDATE targets SET parent_id = NULL WHERE id = 2`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM targets WHERE id = 3`)
	require.NoError(t, err)

	assert.EqualValues(t, 2, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, dropped, ownerRows(t, d, 12), "the board's place counts, not the saved goals")
	assert.Equal(t, kept, ownerRows(t, d, 13))
	assert.Equal(t, dropped, ownerRows(t, d, 14))
}

// A sub-session's work lands with its parent's branch: its rows stay with the
// parent's goal wherever its own target is, also when the sub-session between
// them was deleted.
func TestPruneOwnerLines_ThroughTheParent(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 5, nil)
	plantGoal(t, d, 1)
	ownerArm(t, d, "target", 1)
	wmSession(t, d, 7, 1, "claude", 1, true) // never saved itself
	child, grandchild := ownerSession(8, 0, "c1:1"), ownerSession(9, 5, "c1:1")
	child.ParentSessionID, grandchild.ParentSessionID = 7, 8
	looped := ownerSession(10, 5, "c1:1")
	looped.ParentSessionID = 10
	for _, s := range []OwnerSession{child, grandchild, looped} {
		plantOwner(t, d, s)
	}
	assert.EqualValues(t, 1, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, kept, ownerRows(t, d, 8))
	assert.Equal(t, kept, ownerRows(t, d, 9))
	assert.Equal(t, dropped, ownerRows(t, d, 10), "a loop of parents ends")

	ownerDisarm(t, d, "target", 1)
	assert.EqualValues(t, 2, pruneOwner(t, d, ownerLinesNow))
}

// A session handed over with no goal keeps its rows while Watchman has it.
func TestPruneOwnerLines_CoveredWithoutAGoal(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 7, 1, "claude", nil, false)
	ownerArm(t, d, "session", 7)
	plantOwner(t, d, ownerSession(7, 0, "c1:1"))
	assert.Zero(t, pruneOwner(t, d, ownerLinesNow))
	ownerDisarm(t, d, "session", 7)
	assert.EqualValues(t, 1, pruneOwner(t, d, ownerLinesNow))
}
