package db

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWatchmanInstruction_SetGetClear(t *testing.T) {
	d := openTestDB(t)
	got, err := d.WatchmanInstruction("session", 7)
	require.NoError(t, err)
	require.Empty(t, got)

	require.NoError(t, d.SetWatchmanInstruction("session", 7, "  ship task 3 only\n"))
	require.NoError(t, d.SetWatchmanInstruction("target", 7, "ask me before the schema"))
	got, err = d.WatchmanInstruction("session", 7)
	require.NoError(t, err)
	require.Equal(t, "ship task 3 only", got)
	got, err = d.WatchmanInstruction("target", 7)
	require.NoError(t, err)
	require.Equal(t, "ask me before the schema", got)

	require.NoError(t, d.SetWatchmanInstruction("session", 7, "replaced"))
	got, err = d.WatchmanInstruction("session", 7)
	require.NoError(t, err)
	require.Equal(t, "replaced", got)

	// Empty (or blank) deletes the row.
	require.NoError(t, d.SetWatchmanInstruction("session", 7, " \n "))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_instructions WHERE scope = 'session'`).Scan(&n))
	require.Zero(t, n)
	got, err = d.WatchmanInstruction("target", 7)
	require.NoError(t, err)
	require.Equal(t, "ask me before the schema", got, "the target's row is its own")

	// The scope CHECK holds.
	require.Error(t, d.SetWatchmanInstruction("folder", 7, "x"))
}

func TestWatchmanInstruction_ClippedTo2000Runes(t *testing.T) {
	d := openTestDB(t)
	in := "  " + strings.Repeat("я", 2500) + "  "
	require.NoError(t, d.SetWatchmanInstruction("session", 1, in))
	got, err := d.WatchmanInstruction("session", 1)
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("я", 2000), got)

	// A clip that ends on a space is trimmed again.
	in = strings.Repeat("a", 1999) + "   tail"
	require.NoError(t, d.SetWatchmanInstruction("session", 2, in))
	got, err = d.WatchmanInstruction("session", 2)
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("a", 1999), got)
}

func TestWatchmanSessionInstructions_TargetThenSession(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, nil)
	wmSession(t, d, 10, 1, "claude", 2, false) // under target 1 (through 2)
	wmSession(t, d, 11, 1, "claude", 3, false) // its target is not armed

	require.NoError(t, d.SetWatchmanInstruction("target", 1, "group text"))
	require.NoError(t, d.SetWatchmanInstruction("target", 2, "sub-task text"))
	require.NoError(t, d.SetWatchmanInstruction("target", 3, "unarmed target text"))
	require.NoError(t, d.SetWatchmanInstruction("session", 10, "session text"))
	require.NoError(t, d.SetWatchmanInstruction("session", 11, "other session"))

	// Nothing armed: no target text, the session's own stays.
	tgt, ses, err := d.WatchmanSessionInstructions(10)
	require.NoError(t, err)
	require.Empty(t, tgt)
	require.Equal(t, "session text", ses)

	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: 1, ArmedAt: t0, ArmedBy: "cli"}))
	tgt, ses, err = d.WatchmanSessionInstructions(10)
	require.NoError(t, err)
	require.Equal(t, "group text", tgt, "the armed target covering the session")
	require.Equal(t, "session text", ses)

	// Two armed targets cover it: the oldest-armed one's text.
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: 2, ArmedAt: t0.Add(-time.Hour), ArmedBy: "cli"}))
	tgt, _, err = d.WatchmanSessionInstructions(10)
	require.NoError(t, err)
	require.Equal(t, "sub-task text", tgt)

	// A session whose target is not armed reads no target text.
	tgt, ses, err = d.WatchmanSessionInstructions(11)
	require.NoError(t, err)
	require.Empty(t, tgt)
	require.Equal(t, "other session", ses)

	// Unknown session: both empty.
	tgt, ses, err = d.WatchmanSessionInstructions(99)
	require.NoError(t, err)
	require.Empty(t, tgt)
	require.Empty(t, ses)
}

func TestWatchmanUpkeep_PrunesInstructions(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, nil)
	wmSession(t, d, 10, 1, "claude", nil, false) // live
	wmSession(t, d, 11, 1, "claude", nil, true)  // finished, its row still there
	wmSession(t, d, 12, 1, "claude", nil, false) // being deleted
	for _, id := range []int64{10, 11, 12, 13} { // 13: no such session
		require.NoError(t, d.SetWatchmanInstruction("session", id, "s"))
	}
	for _, id := range []int64{1, 2} {
		require.NoError(t, d.SetWatchmanInstruction("target", id, "t"))
	}
	_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-01T10:00:00Z' WHERE id = 12`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM targets WHERE id = 2`)
	require.NoError(t, err)

	n, err := d.PruneWatchmanInstructions()
	require.NoError(t, err)
	require.Equal(t, int64(3), n)
	rows, err := d.Query(`SELECT scope, ref_id FROM watchman_instructions ORDER BY scope, ref_id`)
	require.NoError(t, err)
	defer rows.Close()
	var left []string
	for rows.Next() {
		var scope string
		var id int64
		require.NoError(t, rows.Scan(&scope, &id))
		left = append(left, fmt.Sprintf("%s/%d", scope, id))
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"session/10", "session/11", "target/1"}, left)
}

func TestArmWatchmanSet_OneTransaction(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 7, 1, "claude", nil, false)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	first := "first"
	inserted, err := d.ArmWatchmanSet([]WatchmanArming{{Scope: "session", RefID: 7, ArmedAt: t0, ArmedBy: "cli"}}, &first)
	require.NoError(t, err)
	require.True(t, inserted)
	second := "second"
	inserted, err = d.ArmWatchmanSet([]WatchmanArming{{Scope: "session", RefID: 7, ArmedAt: t0.Add(time.Hour), ArmedBy: "cli"}}, &second)
	require.NoError(t, err)
	require.False(t, inserted, "a re-arm keeps the row")
	got, err := d.WatchmanInstruction("session", 7)
	require.NoError(t, err)
	require.Equal(t, "second", got)
	arming, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, arming, 1)
	require.True(t, arming[0].ArmedAt.Equal(t0))

	// nil text keeps the stored one.
	_, err = d.ArmWatchmanSet([]WatchmanArming{{Scope: "session", RefID: 7, ArmedAt: t0, ArmedBy: "cli"}}, nil)
	require.NoError(t, err)
	got, err = d.WatchmanInstruction("session", 7)
	require.NoError(t, err)
	require.Equal(t, "second", got)

	// A bad second row fails the whole set: the first is neither armed nor given text.
	x := "x"
	_, err = d.ArmWatchmanSet([]WatchmanArming{
		{Scope: "session", RefID: 8, ArmedAt: t0, ArmedBy: "cli"},
		{Scope: "bogus", RefID: 9, ArmedAt: t0, ArmedBy: "cli"},
	}, &x)
	require.Error(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_instructions WHERE ref_id IN (8, 9)`).Scan(&n))
	require.Zero(t, n)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_arming WHERE ref_id IN (8, 9)`).Scan(&n))
	require.Zero(t, n)
}

// wmFolder adds a live workbench folder row.
func wmFolder(t *testing.T, d *DB, id, workbenchID int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, ?, ?, 'owner', ?)`, id, workbenchID, fmt.Sprintf("/tmp/acme-f%d", id), id, fmt.Sprintf("f%d", id))
	require.NoError(t, err)
}

func TestWatchmanProjectInstruction_FolderThenProjectFallback(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTestWorkbench(t, d, 2)
	wmFolder(t, d, 20, 2)
	wmSession(t, d, 10, 1, "claude", nil, false) // folder in workbench 2
	wmSession(t, d, 11, 1, "claude", nil, false) // no folder: its project
	wmSession(t, d, 12, 2, "claude", nil, false) // no folder: workbench 2
	_, err := d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = 20 WHERE id = 10`)
	require.NoError(t, err)
	require.NoError(t, d.SetWatchmanInstruction("workbench", 1, "goal of bench 1"))

	// No row for workbench 2 yet.
	got, err := d.WatchmanProjectInstruction(10)
	require.NoError(t, err)
	require.Empty(t, got, "the folder's workbench has no goal")
	got, err = d.WatchmanProjectInstruction(12)
	require.NoError(t, err)
	require.Empty(t, got)

	require.NoError(t, d.SetWatchmanInstruction("workbench", 2, "goal of bench 2"))
	got, err = d.WatchmanProjectInstruction(10)
	require.NoError(t, err)
	require.Equal(t, "goal of bench 2", got, "the folder's workbench wins over the session's project")
	got, err = d.WatchmanProjectInstruction(11)
	require.NoError(t, err)
	require.Equal(t, "goal of bench 1", got, "no folder: the session's project")

	// Unknown session: empty.
	got, err = d.WatchmanProjectInstruction(99)
	require.NoError(t, err)
	require.Empty(t, got)

	// A session being deleted reads no goal (PROJ-17).
	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-01T10:00:00Z' WHERE id = 10`)
	require.NoError(t, err)
	got, err = d.WatchmanProjectInstruction(10)
	require.NoError(t, err)
	require.Empty(t, got)

	// An empty text clears the goal.
	require.NoError(t, d.SetWatchmanInstruction("workbench", 1, "  "))
	got, err = d.WatchmanProjectInstruction(11)
	require.NoError(t, err)
	require.Empty(t, got)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = 1`).Scan(&n))
	require.Zero(t, n)
}

func TestWatchmanUpkeep_PrunesWorkbenchGoals(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTestWorkbench(t, d, 2)
	require.NoError(t, d.SetWatchmanInstruction("workbench", 1, "keep"))
	require.NoError(t, d.SetWatchmanInstruction("workbench", 2, "gone"))
	// A goal row of a bench that never was (written before #2727, which
	// refuses it now).
	_, err := d.Exec(`INSERT INTO watchman_instructions (scope, ref_id, text, updated_at) VALUES ('workbench', 3, 'never was', '2026-11-01T00:00:00Z')`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM projects WHERE id = 2`)
	require.NoError(t, err)

	n, err := d.PruneWatchmanInstructions()
	require.NoError(t, err)
	require.Equal(t, int64(2), n)
	got, err := d.WatchmanInstruction("workbench", 1)
	require.NoError(t, err)
	require.Equal(t, "keep", got)
}

// TestMigration00221_DownDropsWorkbenchGoals: the Down restores the old
// CHECK and drops the workbench rows it cannot hold; the session and
// target rows survive the round trip.
func TestMigration00221_DownDropsWorkbenchGoals(t *testing.T) {
	t.Parallel()
	d, err := Open(filepath.Join(t.TempDir(), "watchman-goal-cycle.db"))
	require.NoError(t, err)
	defer d.Close()
	wmTestWorkbench(t, d, 9)
	require.NoError(t, d.SetWatchmanInstruction("session", 7, "session text"))
	require.NoError(t, d.SetWatchmanInstruction("target", 8, "target text"))
	require.NoError(t, d.SetWatchmanInstruction("workbench", 9, "project goal"))

	// DownTo(220), not a bare Down: a later migration can move the tip past 00221.
	require.NoError(t, gooseDownTo(d.DB, "migrations", 220))
	var left string
	require.NoError(t, d.QueryRow(`SELECT group_concat(scope || '/' || ref_id || '/' || text, ', ')
		FROM (SELECT * FROM watchman_instructions ORDER BY scope)`).Scan(&left))
	require.Equal(t, "session/7/session text, target/8/target text", left)
	require.Error(t, d.SetWatchmanInstruction("workbench", 9, "x"), "the old CHECK is back")

	require.NoError(t, gooseUp(d.DB, "migrations"))
	require.NoError(t, d.SetWatchmanInstruction("workbench", 9, "again"), "re-Up accepts workbench")
	got, err := d.WatchmanInstruction("session", 7)
	require.NoError(t, err)
	require.Equal(t, "session text", got)
}

// #2727 §2: a goal of a workbench that is not there (merged or deleted) is
// refused inside the write's transaction, and nothing is written.
func TestWatchmanInstruction_MissingWorkbenchRefused(t *testing.T) {
	d := openTestDB(t)
	err := d.SetWatchmanInstruction("workbench", 5, "ship it")
	require.ErrorIs(t, err, ErrWorkbenchNotFound)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_instructions`).Scan(&n))
	require.Zero(t, n)

	wmTestWorkbench(t, d, 5)
	require.NoError(t, d.SetWatchmanInstruction("workbench", 5, "ship it"))
	_, err = d.Exec(`DELETE FROM projects WHERE id = 5`)
	require.NoError(t, err)
	require.ErrorIs(t, d.SetWatchmanInstruction("workbench", 5, "too late"), ErrWorkbenchNotFound)
	got, err := d.WatchmanInstruction("workbench", 5)
	require.NoError(t, err)
	require.Equal(t, "ship it", got, "the refused write changed nothing")
}

// #2727 §6: with several workbenches' goals, a session reads only its own
// bench's goal — a session in A never reads B's, whether its bench comes
// from its folder or its project.
func TestWatchmanProjectInstruction_SeveralWorkbenches(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTestWorkbench(t, d, 2)
	wmTestWorkbench(t, d, 3)
	wmFolder(t, d, 21, 1)
	wmFolder(t, d, 22, 2)
	wmSession(t, d, 10, 1, "claude", nil, false) // A, by its folder
	wmSession(t, d, 11, 2, "claude", nil, false) // B, by its folder
	wmSession(t, d, 12, 1, "claude", nil, false) // A, no folder
	wmSession(t, d, 13, 3, "claude", nil, false) // C, no goal
	_, err := d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = 21 WHERE id = 10`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = 22 WHERE id = 11`)
	require.NoError(t, err)
	require.NoError(t, d.SetWatchmanInstruction("workbench", 1, "goal of A"))
	require.NoError(t, d.SetWatchmanInstruction("workbench", 2, "goal of B"))

	for session, want := range map[int64]string{10: "goal of A", 11: "goal of B", 12: "goal of A", 13: ""} {
		got, err := d.WatchmanProjectInstruction(session)
		require.NoError(t, err)
		require.Equal(t, want, got, "session %d", session)
	}
}
