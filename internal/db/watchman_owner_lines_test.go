package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"strings"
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

// readFrom is the conversations a writer read from s.
func readFrom(cursor string) map[string]OwnerConversation {
	return ownerSession(0, 0, cursor).Conversations
}

func ownerLine(id, text string, at time.Time) OwnerLine {
	return OwnerLine{Conv: "c1", EntryID: id, At: at, Text: text}
}

func saveOwner(t *testing.T, d *DB, s OwnerSession, from map[string]OwnerConversation, lines ...OwnerLine) {
	t.Helper()
	saved, err := d.SaveOwnerLines(s, from, lines)
	require.NoError(t, err)
	require.True(t, saved)
}

// plantOwner saves one line and one approval's read for s, Watchman's approval.
func plantOwner(t *testing.T, d *DB, s OwnerSession) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
		VALUES (1, 'review_code', 'session', ?, '', 'done', 'approved', ?, '2026-12-31T10:00:00Z')`, s.SessionID, 100+s.SessionID)
	require.NoError(t, err)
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
	// Down with rows in every table and both columns set: a session keeps its row.
	for _, q := range []string{
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, start_prompt_sha256, restarted_from) VALUES (7, 1, 'claude', 'Inbox cleanup', '/tmp/acme', 'ab12', 5)`,
		`INSERT INTO watchman_owner_sessions (session_id, workbench_id, since, first_saved_at) VALUES (7, 1, '2026-12-31T09:00:00.000000000Z', '2026-12-31T09:00:00.000000000Z')`,
		`INSERT INTO watchman_owner_lines (session_id, conv, entry_id, at, text) VALUES (7, 'c1', 'u1', '2026-12-31T09:00:00.000000000Z', 'do not merge yet')`,
		`INSERT INTO watchman_owner_reads (round_id, workbench_id, folder_root, branch, session_id, read_to) VALUES (3, 1, '/tmp/acme', 'task/export', 7, '2026-12-31T09:00:00.000000000Z')`,
	} {
		_, err := raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Zero(t, tables())
	var title string
	require.NoError(t, raw.QueryRow(`SELECT title FROM terminal_sessions WHERE id = 7`).Scan(&title))
	assert.Equal(t, "Inbox cleanup", title)
	var columns int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('terminal_sessions') WHERE name IN ('start_prompt_sha256', 'restarted_from')`).Scan(&columns))
	assert.Zero(t, columns)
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
			"c2": {GoneAt: ownerLinesNow.Add(time.Second), Another: true},
		},
		Since: ownerLinesNow.Add(-time.Hour), ReadTo: ownerLinesNow.Add(5 * time.Nanosecond), FirstSavedAt: ownerLinesNow}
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
	saveOwner(t, d, s, readFrom("c1:10"), ownerLine("e1", "one", ownerLinesNow))
	assert.Equal(t, [3]int{1, 1, 0}, ownerRows(t, d, 7))
}

func TestSaveOwnerLines_KeepsEarlierLines(t *testing.T) {
	d := openTestDB(t)
	saveOwner(t, d, ownerSession(7, 0, "c1:10"), nil, ownerLine("e1", "one", ownerLinesNow))
	later := ownerSession(7, 4, "c1:20")
	later.Since = ownerLinesNow
	later.Title, later.FirstSavedAt, later.SavedAt = "renamed", ownerLinesNow.Add(time.Hour), ownerLinesNow.Add(time.Hour)
	saveOwner(t, d, later, readFrom("c1:10"), ownerLine("e2", "two", ownerLinesNow.Add(time.Minute)))

	got, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	later.FirstSavedAt = ownerLinesNow // the first save's
	later.Since = time.Time{}          // the earliest
	assert.Equal(t, later, *got)
	require.Len(t, lines, 2)
	assert.Equal(t, []string{"one", "two"}, []string{lines[0].Text, lines[1].Text})
}

// A line already saved stays: the same id with the same text is that line,
// its time as first saved; with another text (a transcript written anew, whose
// ids are offsets) it is a second line, once.
func TestSaveOwnerLines_SameIDAnotherText(t *testing.T) {
	d := openTestDB(t)
	before, after := ownerLine("L10", "do not merge", ownerLinesNow), ownerLine("L10", "go on", ownerLinesNow.Add(time.Minute))
	third := ownerLine("L10", "stop", ownerLinesNow.Add(time.Hour))
	s := ownerSession(7, 0, "c1:10")
	saveOwner(t, d, s, nil, before)
	for range 2 {
		saveOwner(t, d, s, s.Conversations, after, third)
	}
	_, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	after.EntryID, third.EntryID = "L10#2", "L10#3"
	assert.Equal(t, []OwnerLine{before, after, third}, lines)

	saveOwner(t, d, s, s.Conversations, lines...) // as they were read back
	_, again, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, lines, again)
}

func TestSaveOwnerLines_KeepsTheFirstTime(t *testing.T) {
	d := openTestDB(t)
	s := ownerSession(7, 0, "c1:10")
	saveOwner(t, d, s, nil, ownerLine("e1", "wait", ownerLinesNow))
	saveOwner(t, d, s, s.Conversations, ownerLine("e1", "wait", ownerLinesNow.Add(time.Hour)))
	_, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, []OwnerLine{ownerLine("e1", "wait", ownerLinesNow)}, lines)
}

// Two writers read the same state, with the same cursors: the second knows
// nothing of what the first wrote and must not write its old view over it.
func TestSaveOwnerLines_StaleWriter(t *testing.T) {
	d := openTestDB(t)
	start := ownerSession(7, 0, "c1:10")
	saveOwner(t, d, start, nil)
	first := ownerSession(7, 0, "c1:10")
	first.Conversations["c1"] = OwnerConversation{Cursor: "c1:10", ReadAt: ownerLinesNow.Add(time.Minute), GoneAt: ownerLinesNow.Add(time.Minute)}
	first.ReadTo, first.SavedAt = ownerLinesNow.Add(time.Minute), ownerLinesNow.Add(time.Minute)
	saveOwner(t, d, first, start.Conversations)

	stale := ownerSession(7, 0, "c1:10")
	stale.Conversations["c1"] = OwnerConversation{Cursor: "c1:10", ReadAt: ownerLinesNow, Complete: true, GoneAt: ownerLinesNow.Add(time.Hour)}
	saved, err := d.SaveOwnerLines(stale, start.Conversations, nil)
	require.NoError(t, err)
	assert.False(t, saved)
	got, _, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, first, *got)
}

func TestSaveOwnerLines_TimesNeverGoBack(t *testing.T) {
	d := openTestDB(t)
	s := ownerSession(7, 0, "c1:10")
	saveOwner(t, d, s, nil)
	older := ownerSession(7, 0, "c1:10")
	older.ReadTo, older.SavedAt = ownerLinesNow.Add(-time.Minute), time.Time{}
	saveOwner(t, d, older, s.Conversations)
	got, _, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, []time.Time{ownerLinesNow, ownerLinesNow}, []time.Time{got.ReadTo, got.SavedAt})
}

func TestSaveOwnerLines_FromMustBeWhatIsStored(t *testing.T) {
	d := openTestDB(t)
	first := ownerSession(7, 0, "c1:10")
	first.Conversations["gone"] = OwnerConversation{GoneAt: ownerLinesNow}
	saveOwner(t, d, first, nil, ownerLine("e1", "one", ownerLinesNow))
	read := first.Conversations["c1"]
	for name, from := range map[string]map[string]OwnerConversation{
		"none":    nil,
		"older":   {"c1": {Cursor: "c1:5", ReadAt: read.ReadAt, Complete: true}, "gone": first.Conversations["gone"]},
		"another": {"c2": read, "gone": first.Conversations["gone"]},
		"fewer":   {"c1": read},
		"more":    {"c1": read, "gone": first.Conversations["gone"], "c2": {}},
	} {
		saved, err := d.SaveOwnerLines(ownerSession(7, 0, "c1:99"), from, []OwnerLine{ownerLine("e2", "two", ownerLinesNow)})
		require.NoError(t, err, name)
		assert.False(t, saved, name)
	}
	got, lines, err := d.OwnerSessionSaved(7)
	require.NoError(t, err)
	assert.Equal(t, first, *got)
	assert.Len(t, lines, 1)

	saved, err := d.SaveOwnerLines(ownerSession(8, 0, "c1:1"), readFrom("c1:10"), nil)
	require.NoError(t, err)
	assert.False(t, saved, "a session pruned since the read")
	assert.Equal(t, dropped, ownerRows(t, d, 8))
}

// Two savers that read from the same cursors: one saves, the other is told,
// reads again and saves the rest. No line is doubled or lost.
func TestSaveOwnerLines_TwoSavers(t *testing.T) {
	d := openTestDB(t)
	saveOwner(t, d, ownerSession(7, 0, "c1:10"), nil, ownerLine("e1", "one", ownerLinesNow))
	from := readFrom("c1:10")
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
		saveOwner(t, d, ownerSession(7, 0, "c1:30"), readFrom("c1:20"), e3)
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

// The parent session or the target of a live sub-session is deleted: its row
// then holds NULL, and the next save must not erase the saved link.
func TestOwnerLines_LinksOutliveTheParentAndTheTarget(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	for _, id := range []int64{1, 5} {
		wmTarget(t, d, id, nil)
	}
	wmTarget(t, d, 2, 1)
	plantGoal(t, d, 1)
	ownerArm(t, d, "target", 1)
	wmSession(t, d, 9, 1, "claude", 5, false) // under 8, which is under 1's session 7
	wmSession(t, d, 10, 1, "claude", nil, false)
	top, middle, child, other := ownerSession(7, 1, "c1:1"), ownerSession(8, 5, "c1:1"), ownerSession(9, 5, "c1:1"), ownerSession(10, 2, "c1:1")
	middle.ParentSessionID, child.ParentSessionID, other.GoalTargets = 7, 8, []int64{1}
	for _, s := range []OwnerSession{top, middle, child, other} {
		plantOwner(t, d, s)
	}
	_, err := d.Exec(`DELETE FROM targets WHERE id = 2`)
	require.NoError(t, err)
	child.ParentSessionID, other.TargetID, other.GoalTargets = 0, 0, nil // as the rows say now
	saveOwner(t, d, child, child.Conversations)
	saveOwner(t, d, other, other.Conversations)

	assert.Zero(t, pruneOwner(t, d, ownerLinesNow))
	got, _, err := d.OwnerSessionSaved(9)
	require.NoError(t, err)
	assert.EqualValues(t, 8, got.ParentSessionID)
	got, _, err = d.OwnerSessionSaved(10)
	require.NoError(t, err)
	assert.EqualValues(t, 2, got.TargetID)
	assert.Equal(t, []int64{1}, got.GoalTargets)

	child.TargetID, child.ParentSessionID = 1, 7 // a new link is taken, and a target with no goal above
	saveOwner(t, d, child, child.Conversations)
	got, _, err = d.OwnerSessionSaved(9)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 7}, []int64{got.TargetID, got.ParentSessionID})
	other.TargetID = 5
	saveOwner(t, d, other, other.Conversations)
	got, _, err = d.OwnerSessionSaved(10)
	require.NoError(t, err)
	assert.Empty(t, got.GoalTargets)
}

// A session whose saved goals cannot be read stays and is named in the log
// without its text; the others go as usual.
func TestPruneOwnerLines_UnreadableRow(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	plantOwner(t, d, ownerSession(7, 0, "c1:1"))
	plantOwner(t, d, ownerSession(8, 0, "c1:1"))
	_, err := d.Exec(`UPDATE watchman_owner_sessions SET goal_targets = 'broken' WHERE session_id = 7`)
	require.NoError(t, err)
	var logs bytes.Buffer
	out := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(out) })

	n, err := d.PruneOwnerLines(context.Background(), ownerLinesNow)
	assert.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, kept, ownerRows(t, d, 7))
	assert.Equal(t, dropped, ownerRows(t, d, 8))
	assert.Equal(t, 1, strings.Count(logs.String(), "session 7"), logs.String())
	assert.Contains(t, logs.String(), "*json.SyntaxError")
	assert.NotContains(t, logs.String(), "broken")
}

// A hand-over, or a Take back that can be undone, between the read that found
// the rows and the delete: they stay.
func TestPruneOwnerLines_ChangedBeforeTheDelete(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, d *DB){
		"hand-over": func(t *testing.T, d *DB) { ownerArm(t, d, "target", 1) },
		"take back": func(t *testing.T, d *DB) {
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				return SaveWatchmanTakebackTx(tx, 70, WatchmanTakeback{Scope: "session", RefID: 70, ArmedBy: "desktop", TakenAt: ownerLinesNow})
			}))
		},
		"nothing": nil,
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wmTestWorkbench(t, d, 1)
			wmTarget(t, d, 1, nil)
			plantGoal(t, d, 1)
			plantOwner(t, d, ownerSession(7, 1, "c1:1"))
			n, err := d.pruneOwnerLines(context.Background(), ownerLinesNow, func() {
				if change != nil {
					change(t, d)
				}
			})
			require.NoError(t, err)
			if change == nil {
				assert.EqualValues(t, 1, n)
				assert.Equal(t, dropped, ownerRows(t, d, 7))
				return
			}
			assert.Zero(t, n)
			assert.Equal(t, kept, ownerRows(t, d, 7))
		})
	}
}

// A session of no workbench is an ordinary row and keeps nothing.
func TestPruneOwnerLines_ASessionOfNoWorkbench(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	_, err := d.Exec(`INSERT INTO terminal_sessions (id, kind, title, folder_path) VALUES (30, 'shell', 'Terminal', '/tmp')`)
	require.NoError(t, err)
	plantOwner(t, d, ownerSession(8, 0, "c1:1"))
	assert.EqualValues(t, 1, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, dropped, ownerRows(t, d, 8))
}

// The owner's own approval covers every session of the branch, so what it read
// stays past its own session while Watchman has any session of the workbench.
func TestPruneOwnerLines_TheOwnersApprovalStays(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTestWorkbench(t, d, 2)
	wmSession(t, d, 7, 1, "claude", nil, false)
	wmSession(t, d, 8, 1, "claude", nil, false)
	ownerArm(t, d, "session", 7)
	plantOwner(t, d, ownerSession(8, 0, "c1:1"))
	at := ownerLinesNow.Add(time.Minute)
	approve := func(round, wb, session int64) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return SaveOwnerReadsTx(tx, round, wb, "/tmp/acme", "feature/a", map[int64]time.Time{session: at})
		}))
	}
	approve(1, 1, 8)
	approve(2, 2, 20) // another workbench, where Watchman has nothing
	approved := func() time.Time {
		t.Helper()
		_, owner, err := d.OwnerApprovals(context.Background(), 1, "/tmp/acme", "feature/a")
		require.NoError(t, err)
		return owner
	}

	assert.EqualValues(t, 2, pruneOwner(t, d, ownerLinesNow))
	assert.Equal(t, [3]int{0, 0, 1}, ownerRows(t, d, 8), "the owner's read only")
	assert.True(t, approved().Equal(at), approved())
	assert.Equal(t, dropped, ownerRows(t, d, 20))

	n, err := d.pruneOwnerLines(context.Background(), ownerLinesNow, func() { t.Error("a transaction for nothing") })
	require.NoError(t, err)
	assert.Zero(t, n)

	ownerDisarm(t, d, "session", 7)
	assert.EqualValues(t, 1, pruneOwner(t, d, ownerLinesNow))
	assert.True(t, approved().IsZero())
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

// What ends the wait for the owner settles the loss, but only when he ended it.
func TestOwnerLinesGoneSettled(t *testing.T) {
	gone := ownerLinesNow.Add(500 * time.Millisecond)
	at, before := wmTime(gone), wmTime(gone.Add(-time.Second))
	const note = `{"answers":[{"id":"a","labels":[],"other":"Parked for the owner: gone"}]}`
	for _, tc := range []struct {
		name string
		sql  []string
		want bool
	}{
		{"the twin's own note", []string{`INSERT INTO owner_asks (id, project_id, session_id, kind, title, status, answer) VALUES (1, 1, 7, 'question', 'Which?', 'answered', '` + note + `')`}, false},
		{"an open ask", []string{`INSERT INTO owner_asks (id, project_id, session_id, kind, title, doc_path, status) VALUES (1, 1, 7, 'review', 'Which?', 'docs/plan.md', 'open')`}, false},
		{"answered", []string{`INSERT INTO owner_asks (id, project_id, session_id, kind, title, doc_path, status, answer) VALUES (1, 1, 7, 'review', 'Which?', 'docs/plan.md', 'answered', '{"verdict":"approved"}')`}, true},
		{"answered by Watchman's chat", []string{
			`INSERT INTO owner_asks (id, project_id, session_id, kind, title, doc_path, status, answer) VALUES (1, 1, 7, 'review', 'Which?', 'docs/plan.md', 'answered', '{"verdict":"approved"}')`,
			`INSERT INTO orchestrator_answers (ask_id, action_id, answered_at) VALUES (1, 1, '` + at + `')`}, false},
		{"withdrawn", []string{`INSERT INTO owner_asks (id, project_id, session_id, kind, title, doc_path, status) VALUES (1, 1, 7, 'review', 'Which?', 'docs/plan.md', 'withdrawn')`}, false},
		{"withdrawn, marked done", []string{`INSERT INTO owner_asks (id, project_id, session_id, kind, title, doc_path, status) VALUES (1, 1, 7, 'review', 'Which?', 'docs/plan.md', 'withdrawn')`,
			`UPDATE watchman_items SET owner_done_at = '` + at + `'`}, true},
		{"marked done", []string{`UPDATE watchman_items SET owner_done_at = '` + at + `'`}, true},
		{"superseded", []string{`UPDATE watchman_items SET outcome = 'superseded', owner_done_at = '` + at + `'`}, false},
		{"queued again", []string{`UPDATE watchman_items SET state = 'queued', owner_done_at = '` + at + `'`}, false},
		{"left for another reason", []string{`UPDATE watchman_items SET error = '', owner_done_at = '` + at + `'`}, false},
		{"left for an earlier loss", []string{`UPDATE watchman_items SET decided_at = '` + before + `', owner_done_at = '` + at + `'`}, false},
		{"of another session", []string{`UPDATE watchman_items SET session_id = 8, owner_done_at = '` + at + `'`}, false},
		{"a prompt allowed", []string{`UPDATE watchman_items SET kind = 'permission', ref_kind = 'permission'`,
			`INSERT INTO permission_requests (id, terminal_session_id, workbench_id, tool_name, status, created_at, decided_by) VALUES (1, 7, 1, 'Bash', 'allowed', '` + at + `', 'phone')`}, true},
		{"a prompt Watchman denied", []string{`UPDATE watchman_items SET kind = 'permission', ref_kind = 'permission'`,
			`INSERT INTO permission_requests (id, terminal_session_id, workbench_id, tool_name, status, created_at, decided_by) VALUES (1, 7, 1, 'Bash', 'denied', '` + at + `', 'watchman')`}, false},
		{"a prompt nobody waits for", []string{`UPDATE watchman_items SET kind = 'permission', ref_kind = 'permission'`,
			`INSERT INTO permission_requests (id, terminal_session_id, workbench_id, tool_name, status, created_at) VALUES (1, 7, 1, 'Bash', 'expired', '` + at + `')`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openTestDB(t)
			wmTestWorkbench(t, d, 1)
			wmSession(t, d, 7, 1, "claude", nil, false)
			wmSession(t, d, 8, 1, "claude", nil, false)
			for _, q := range append([]string{`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, error, created_at, decided_at)
				VALUES (1, 7, 'ask', 'ask', 1, 'done', 'parked', 'owner_lines_gone', '` + before + `', '` + at + `')`}, tc.sql...) {
				_, err := d.Exec(q)
				require.NoError(t, err)
			}
			got, err := d.OwnerLinesGoneSettled(context.Background(), 7, gone)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
