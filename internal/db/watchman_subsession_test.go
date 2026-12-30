package db

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
)

// A sub-session is handed over with its parent (spec 4.3a, D34).

var subT0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// subSession plants a live claude session of workbench wb under parent.
func subSession(t *testing.T, d *DB, id, wb, parent int64, target any) {
	t.Helper()
	wmSession(t, d, id, wb, "claude", target, false)
	_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
}

func armRow(t *testing.T, d *DB, scope string, id int64, at time.Time) {
	t.Helper()
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: scope, RefID: id, ArmedAt: at, ArmedBy: "cli"}))
}

func coveredIDs(t *testing.T, d *DB) []int64 {
	t.Helper()
	list, err := d.WatchmanArmedSessions()
	require.NoError(t, err)
	ids := []int64{}
	for _, s := range list {
		ids = append(ids, s.SessionID)
		one, err := d.WatchmanSessionArmed(s.SessionID)
		require.NoError(t, err)
		require.True(t, one, "both reads agree on session %d", s.SessionID)
	}
	return ids
}

// setSub changes one column of a session.
func setSub(t *testing.T, d *DB, id int64, set string, args ...any) {
	t.Helper()
	_, err := d.Exec(`UPDATE terminal_sessions SET `+set+` WHERE id = ?`, append(args, id)...)
	require.NoError(t, err)
}

// subLayouts plants every layout of 4.3a in one database: target 1 is armed
// with 2 below it, 3 is outside. Session 10 is on 2 (cases a, b, c), 20 has
// its own row (d1, d2); 30, 31 and 32 are depth 2 (e, under a, c and d1).
func subLayouts(t *testing.T) *DB {
	t.Helper()
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTestWorkbench(t, d, 2)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, nil)
	wmSession(t, d, 10, 1, "claude", 2, false)
	wmSession(t, d, 20, 1, "claude", nil, false)
	subSession(t, d, 11, 1, 10, nil) // a
	subSession(t, d, 12, 1, 10, 2)   // b
	subSession(t, d, 13, 1, 10, 3)   // c
	subSession(t, d, 21, 1, 20, nil) // d1
	subSession(t, d, 22, 1, 20, 3)   // d2
	subSession(t, d, 30, 1, 11, nil) // e under a
	subSession(t, d, 31, 1, 13, nil) // e under c
	subSession(t, d, 32, 1, 21, nil) // e under d1
	armRow(t, d, "target", 1, subT0)
	armRow(t, d, "session", 20, subT0.Add(time.Minute))
	return d
}

func TestSubSession_EveryLayoutIsCovered(t *testing.T) {
	d := subLayouts(t)
	require.Equal(t, []int64{10, 11, 12, 13, 20, 21, 22, 30, 31, 32}, coveredIDs(t, d))
	// The twin takes an ask of each.
	for _, id := range []int64{11, 12, 13, 21, 22, 30, 31, 32} {
		_, err := d.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, created_at)
			VALUES (?, 1, 'ask', 'ask', ?, 'queued', '2026-01-02T03:04:05Z')`, id, id)
		require.NoError(t, err)
		it, err := d.LeaseArmedWatchmanItem(subT0, time.Minute, wmAll)
		require.NoError(t, err)
		require.NotNil(t, it, id)
		require.Equal(t, id, it.SessionID)
	}
}

func TestSubSession_OfUnarmedParentNotCovered(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 10, 1, "claude", nil, false)
	subSession(t, d, 11, 1, 10, nil)
	armRow(t, d, "session", 11, subT0) // the child's row does not cover its parent
	require.Equal(t, []int64{11}, coveredIDs(t, d))
}

func TestSubSession_OtherWorkbenchNotCovered(t *testing.T) {
	d := subLayouts(t)
	subSession(t, d, 23, 2, 20, nil)
	subSession(t, d, 24, 1, 23, nil) // the walk stops at 23
	require.NotContains(t, coveredIDs(t, d), int64(23))
	require.NotContains(t, coveredIDs(t, d), int64(24))
	setSub(t, d, 21, `project_id = 2`) // the folder moved away
	require.NotContains(t, coveredIDs(t, d), int64(21))
	require.NotContains(t, coveredIDs(t, d), int64(32))
}

func TestSubSession_UnguardedKindNotCovered(t *testing.T) {
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return []agentkind.Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true}}
	})
	d := subLayouts(t)
	setSub(t, d, 21, `kind = 'newagent'`)
	require.Equal(t, []int64{10, 11, 12, 13, 20, 22, 30, 31}, coveredIDs(t, d))
	setSub(t, d, 21, `kind = 'shell'`)
	require.Equal(t, []int64{10, 11, 12, 13, 20, 22, 30, 31}, coveredIDs(t, d))
}

func TestSubSession_CycleInParentsIsNotCovered(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 10, 1, "claude", nil, false)
	subSession(t, d, 11, 1, 10, nil)
	subSession(t, d, 12, 1, 11, nil)
	setSub(t, d, 10, `parent_session_id = 12`)
	require.Empty(t, coveredIDs(t, d))
	// One armed session of the loop covers the rest, and the read ends.
	armRow(t, d, "session", 11, subT0)
	require.Equal(t, []int64{10, 11, 12}, coveredIDs(t, d))
}

func TestSubSession_ParentFinishedStaysCovered(t *testing.T) {
	d := subLayouts(t)
	for _, id := range []int64{10, 11, 13, 20, 21} {
		setSub(t, d, id, `finished_at = '2026-12-01T12:30:00Z'`)
	}
	_, err := d.PruneWatchmanArming()
	require.NoError(t, err)
	require.Equal(t, []int64{12, 22, 30, 31, 32}, coveredIDs(t, d))
}

func TestSubSession_DeletedParentReleasesIt(t *testing.T) {
	d := subLayouts(t)
	setSub(t, d, 20, `delete_requested_at = '2026-12-01T12:30:00Z'`)
	require.Equal(t, []int64{10, 11, 12, 13, 30, 31}, coveredIDs(t, d), "being deleted")
	_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = 10`)
	require.NoError(t, err)
	require.Equal(t, []int64{12}, coveredIDs(t, d), "deleted: only its own target covers 12")
}

func TestSubSession_RepointedOutsideStaysCovered(t *testing.T) {
	d := subLayouts(t)
	setSub(t, d, 12, `target_id = 3`)
	require.Contains(t, coveredIDs(t, d), int64(12))
	own, err := d.WatchmanItemArmed(12, 0)
	require.NoError(t, err)
	require.False(t, own, "the merge right went with the target")
	setSub(t, d, 12, `target_id = 2`)
	own, err = d.WatchmanItemArmed(12, 0)
	require.NoError(t, err)
	require.True(t, own)
}

func TestSubSession_StartedDuringTakeBackNotCovered(t *testing.T) {
	d := subLayouts(t)
	ok, err := d.DeleteWatchmanArming("session", 20)
	require.NoError(t, err)
	require.True(t, ok)
	subSession(t, d, 25, 1, 20, nil)
	require.Equal(t, []int64{10, 11, 12, 13, 30, 31}, coveredIDs(t, d))
}

func TestSubSession_ItemQueuedAfterTakeBackNotDecided(t *testing.T) {
	d := subLayouts(t)
	queue := func(ref int64) {
		_, err := d.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, created_at)
			VALUES (21, 1, 'ask', 'ask', ?, 'queued', '2026-01-02T03:04:05Z')`, ref)
		require.NoError(t, err)
	}
	queue(1)
	it, err := d.LeaseArmedWatchmanItem(subT0, time.Minute, wmAll)
	require.NoError(t, err)
	require.NotNil(t, it, "before the take-back it is taken")
	_, err = d.DeleteWatchmanArming("session", 20)
	require.NoError(t, err)
	queue(2)
	it, err = d.LeaseArmedWatchmanItem(subT0, time.Minute, wmAll)
	require.NoError(t, err)
	require.Nil(t, it)
}

func pruned(t *testing.T, d *DB) int64 {
	t.Helper()
	n, err := d.PruneWatchmanArming()
	require.NoError(t, err)
	return n
}

func TestPruneWatchmanArming_KeepsTheParentOfALiveSubSession(t *testing.T) {
	d := subLayouts(t)
	setSub(t, d, 20, `finished_at = '2026-12-01T12:30:00Z'`)
	setSub(t, d, 21, `finished_at = '2026-12-01T12:30:00Z'`)
	setSub(t, d, 22, `finished_at = '2026-12-01T12:30:00Z'`)
	require.Zero(t, pruned(t, d), "32, at depth 2, still works")
	require.Contains(t, coveredIDs(t, d), int64(32))
	// One covered in its own right does not hold the parent's row.
	armRow(t, d, "session", 32, subT0)
	require.EqualValues(t, 1, pruned(t, d))
	require.Contains(t, coveredIDs(t, d), int64(32))
}

func TestPruneWatchmanArming_DropsTheParentAfterItsLastSubSession(t *testing.T) {
	d := subLayouts(t)
	for _, id := range []int64{20, 21, 22, 32} {
		setSub(t, d, id, `finished_at = '2026-12-01T12:30:00Z'`)
	}
	require.EqualValues(t, 1, pruned(t, d))
}

// A finished sub-session's hand-over is decided through its parent: the
// parent's row stays until that is done.
func TestPruneWatchmanArming_KeepsTheParentOfAPendingHandover(t *testing.T) {
	d := subLayouts(t)
	for _, id := range []int64{20, 21, 22, 32} {
		setSub(t, d, id, `finished_at = '2026-12-01T12:30:00Z'`)
	}
	res, err := d.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (32, 1, 'handover', 'ask', 1, 'queued', '2026-01-02T03:04:05Z')`)
	require.NoError(t, err)
	item, err := res.LastInsertId()
	require.NoError(t, err)
	for state, rows := range map[string]int64{"queued": 0, "deciding": 0} {
		_, err = d.Exec(`UPDATE watchman_items SET state = ? WHERE id = ?`, state, item)
		require.NoError(t, err)
		require.Equal(t, rows, pruned(t, d), state)
		armed, err := d.WatchmanItemCovered(32, 0)
		require.NoError(t, err)
		require.True(t, armed)
	}
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked' WHERE id = ?`, item)
	require.NoError(t, err)
	require.EqualValues(t, 1, pruned(t, d))
}

// A deleted session's row that an approved branch still names stays for the
// owner's card, and is no hand-over to show.
func TestListWatchmanArming_LeavesOutADeletedCover(t *testing.T) {
	d := subLayouts(t)
	_, err := d.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, outcome, error, created_at)
		VALUES (32, 1, 'review_code', 'session', 32, 'done', 'approved', ?, '2026-01-02T03:04:05Z')`,
		HelperMergeMark{Parent: 21, Via: 20, Branch: "task/export"}.String())
	require.NoError(t, err)
	require.Equal(t, []int64{20}, armingRows(t, d))
	setSub(t, d, 20, `delete_requested_at = '2026-12-01T12:30:00Z'`)
	require.Empty(t, armingRows(t, d), "being deleted")
	setSub(t, d, 20, `delete_requested_at = NULL`)
	require.Equal(t, []int64{20}, armingRows(t, d), "the delete was undone")
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = 20`)
	require.NoError(t, err)
	require.Zero(t, pruned(t, d))
	require.Empty(t, armingRows(t, d))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = 20`).Scan(&n))
	require.Equal(t, 1, n, "the row waits for the card")
}

func TestPruneWatchmanArming_ChildInsertedAfterIsNotCovered(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 20, 1, "claude", nil, true)
	armRow(t, d, "session", 20, subT0)
	require.EqualValues(t, 1, pruned(t, d))
	subSession(t, d, 21, 1, 20, nil)
	require.Empty(t, coveredIDs(t, d))
}

func armingRows(t *testing.T, d *DB) []int64 {
	t.Helper()
	list, err := d.ListWatchmanArming()
	require.NoError(t, err)
	ids := []int64{}
	for _, a := range list {
		if a.Scope == "session" {
			ids = append(ids, a.RefID)
		}
	}
	slices.Sort(ids)
	return ids
}

// linkOf is the session that replaced id by its arming row; -1 without a row.
func linkOf(t *testing.T, d *DB, id int64) int64 {
	t.Helper()
	list, err := d.ListWatchmanArming()
	require.NoError(t, err)
	for _, a := range list {
		if a.Scope == "session" && a.RefID == id {
			return a.ReplacedBy
		}
	}
	return -1
}

// checkinRestart is a check-in's restart of old as id; old finishes after it.
func checkinRestart(t *testing.T, d *DB, old, id int64) {
	t.Helper()
	wmSession(t, d, id, 1, "claude", nil, false)
	_, err := d.HandOverCheckinRestart(old, id)
	require.NoError(t, err)
	setSub(t, d, old, `finished_at = '2026-12-01T12:30:00Z'`)
}

// stallRestart is what a restart after a stall leaves: the claim's link and,
// when the new session is handed over again by the owner, its own row.
func stallRestart(t *testing.T, d *DB, old, id int64, own bool) {
	t.Helper()
	wmSession(t, d, id, 1, "claude", nil, false)
	_, err := d.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
		VALUES (3, 'restart', ?, '2026-12-01T12:20:00Z', 1, ?)`, id, old)
	require.NoError(t, err)
	setSub(t, d, old, `finished_at = '2026-12-01T12:30:00Z'`)
	if own {
		armRow(t, d, "session", id, subT0)
	}
}

// release deletes id's own row and the rows of the sessions it replaced.
func release(t *testing.T, d *DB, id int64) (rows []WatchmanReplaced) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		if _, err = DeleteWatchmanArmingTx(tx, "session", id); err != nil {
			return err
		}
		rows, err = ReleaseReplacedSessionsTx(tx, []int64{id})
		return err
	}))
	return rows
}

func restore(t *testing.T, d *DB, rows []WatchmanReplaced) (ids []int64) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		ids, err = RestoreReplacedSessionsTx(tx, rows, subT0.Add(time.Hour))
		return err
	}))
	return ids
}

func TestReleaseReplacedSessions_Chains(t *testing.T) {
	t.Run("two check-in restarts", func(t *testing.T) {
		d := subLayouts(t)
		checkinRestart(t, d, 20, 40)
		checkinRestart(t, d, 40, 41) // 40 covers nothing: no copy of it
		require.Equal(t, []int64{20, 41}, armingRows(t, d))
		require.EqualValues(t, 41, linkOf(t, d, 20), "the first copy points to the newest")
		require.Equal(t, []WatchmanReplaced{{SessionID: 20, ArmedBy: "cli", ReplacedBy: 41}}, release(t, d, 41))
		require.Equal(t, []int64{10, 11, 12, 13, 30, 31}, coveredIDs(t, d))
	})
	t.Run("a stall restart, then a check-in restart", func(t *testing.T) {
		d := subLayouts(t)
		stallRestart(t, d, 20, 40, true)
		checkinRestart(t, d, 40, 41)
		require.EqualValues(t, 41, linkOf(t, d, 20))
		require.Equal(t, []int64{20}, ReplacedSessionIDs(release(t, d, 41)))
	})
	t.Run("a check-in restart, then a stall restart with no own row in the middle", func(t *testing.T) {
		d := subLayouts(t)
		checkinRestart(t, d, 20, 40)
		_, err := d.DeleteWatchmanArming("session", 40)
		require.NoError(t, err)
		stallRestart(t, d, 40, 41, false)
		// 41 has no row either; its Take back still reaches the first copy.
		require.Equal(t, []int64{20}, ReplacedSessionIDs(release(t, d, 41)))
		require.Empty(t, release(t, d, 41), "nothing is left")
	})
	t.Run("a session that replaced nothing", func(t *testing.T) {
		d := subLayouts(t)
		require.Empty(t, release(t, d, 20))
		require.Empty(t, armingRows(t, d))
	})
	t.Run("a target", func(t *testing.T) {
		d := subLayouts(t)
		checkinRestart(t, d, 20, 40)
		setSub(t, d, 40, `target_id = 2`)
		ok, released, err := d.DisarmWatchmanTarget(1)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []int64{20}, released)
		require.Equal(t, []int64{40}, armingRows(t, d), "a live session with its own row stays handed over")
		ok, released, err = d.DisarmWatchmanTarget(1)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, released)
	})
}

func TestRestoreReplacedSessions_OnlyWhileTheReasonHolds(t *testing.T) {
	d := subLayouts(t)
	checkinRestart(t, d, 20, 40)
	rows := release(t, d, 40)
	require.Equal(t, []int64{20}, restore(t, d, rows))
	require.EqualValues(t, 40, linkOf(t, d, 20), "the link is back")
	require.Zero(t, pruned(t, d))
	require.Contains(t, coveredIDs(t, d), int64(32))

	// Handed over again meanwhile: the row stays as it is.
	require.Equal(t, []int64{20}, ReplacedSessionIDs(release(t, d, 40)))
	armRow(t, d, "session", 20, subT0.Add(2*time.Minute))
	require.Empty(t, restore(t, d, rows))
	require.Zero(t, linkOf(t, d, 20))

	// Its sub-sessions finished: no row, unless an open merge is left.
	_, err := d.DeleteWatchmanArming("session", 20)
	require.NoError(t, err)
	for _, id := range []int64{21, 22, 32} {
		setSub(t, d, id, `finished_at = '2026-12-01T12:31:00Z'`)
	}
	require.Empty(t, restore(t, d, rows))
	require.EqualValues(t, -1, linkOf(t, d, 20))
	_, err = d.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (20, 1, 'merge', 'round', 1, 'waiting_fix', '2026-01-02T03:04:05Z')`)
	require.NoError(t, err)
	require.Equal(t, []int64{20}, restore(t, d, rows))
	require.Zero(t, pruned(t, d))
}

func TestSubSession_OwnTargetBeforeParent(t *testing.T) {
	d := subLayouts(t)
	armRow(t, d, "session", 10, subT0.Add(-time.Hour))
	m := armingOf(t, d)
	require.Equal(t, WatchmanSessionArming{ArmedAt: subT0, ArmedBy: "cli", TargetID: 1}, m[12], "its own target, though the parent's row is older")
	armRow(t, d, "session", 12, subT0.Add(time.Hour))
	require.True(t, armingOf(t, d)[12].OwnRow())
	_, err := d.DeleteWatchmanArming("session", 12)
	require.NoError(t, err)
	_, err = d.DeleteWatchmanArming("target", 1)
	require.NoError(t, err)
	require.Equal(t, WatchmanSessionArming{ArmedAt: subT0.Add(-time.Hour), ArmedBy: "cli", SessionID: 10}, armingOf(t, d)[12])
}

func TestSubSession_ArmingNamesTheCoveringSession(t *testing.T) {
	d := subLayouts(t)
	m := armingOf(t, d)
	at := subT0.Add(time.Minute)
	require.Equal(t, WatchmanSessionArming{ArmedAt: at, ArmedBy: "cli", SessionID: 20}, m[21])
	require.Equal(t, WatchmanSessionArming{ArmedAt: at, ArmedBy: "cli", SessionID: 20}, m[32], "depth 2 names the one that is covered itself")
	require.Equal(t, WatchmanSessionArming{ArmedAt: subT0, ArmedBy: "cli", TargetID: 1, SessionID: 10}, m[13])
	require.Equal(t, WatchmanSessionArming{ArmedAt: subT0, ArmedBy: "cli", TargetID: 1, SessionID: 10}, m[31])
	require.False(t, m[21].OwnRow())
}

func TestSubSession_InstructionsOfTheCoveringRow(t *testing.T) {
	d := subLayouts(t)
	for _, i := range []struct {
		scope string
		id    int64
		text  string
	}{{"target", 1, "group"}, {"target", 3, "outside"}, {"session", 10, "main"}, {"session", 13, "helper"}, {"session", 20, "own"}} {
		require.NoError(t, d.SetWatchmanInstruction(i.scope, i.id, i.text))
	}
	for id, want := range map[int64][2]string{
		10: {"group", "main"}, 11: {"group", "main"}, 13: {"group", "main\nhelper"},
		31: {"group", "main"}, 21: {"", "own"}, 32: {"", "own"},
		12: {"group", ""}, // covered by its own target
	} {
		target, session, err := d.WatchmanSessionInstructions(id)
		require.NoError(t, err)
		require.Equal(t, want, [2]string{target, session}, id)
	}
}

func TestWatchmanGoalSessions_ThroughTheParent(t *testing.T) {
	d := subLayouts(t)
	setSub(t, d, 20, `target_id = 3`)
	through := func(goal int64) map[int64]int64 {
		out := map[int64]int64{}
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			list, err := WatchmanGoalSessionsTx(tx, goal)
			for _, s := range list {
				out[s.ID] = s.Through
			}
			return err
		}))
		return out
	}
	require.Equal(t, map[int64]int64{10: 0, 11: 10, 12: 0, 13: 10, 30: 10, 31: 10}, through(1))
	// 13 and 22 are on target 3 themselves.
	require.Subset(t, through(3), map[int64]int64{13: 10, 20: 0, 21: 20, 22: 20, 32: 20})
	// Handed over by itself too, 11 stays in the goal's list through its parent,
	// now in its own right, and is the one its sub-session is covered through.
	armRow(t, d, "session", 11, subT0)
	got := through(1)
	require.Contains(t, got, int64(11))
	require.Zero(t, got[11])
	require.EqualValues(t, 11, got[30])
}

func TestSubSession_CheckinRestartOfParentKeepsCover(t *testing.T) {
	d := subLayouts(t)
	checkinRestart(t, d, 20, 40)
	require.EqualValues(t, 40, linkOf(t, d, 20))
	require.Zero(t, linkOf(t, d, 40))
	// Under a target there is no row to move, and nothing changes below it.
	wmSession(t, d, 41, 1, "claude", 2, false)
	kept, err := d.HandOverCheckinRestart(10, 41)
	require.NoError(t, err)
	require.False(t, kept)
	require.Subset(t, coveredIDs(t, d), []int64{11, 13, 30, 31})
	// One covered only through its parent is not restarted.
	wmSession(t, d, 42, 1, "claude", nil, false)
	_, err = d.HandOverCheckinRestart(21, 42)
	require.ErrorIs(t, err, ErrWatchmanTakenBack)

	require.Equal(t, []int64{20, 40}, armingRows(t, d))
	require.Zero(t, pruned(t, d))
	require.Subset(t, coveredIDs(t, d), []int64{21, 22, 32, 40})
	for _, id := range []int64{21, 22, 32} {
		setSub(t, d, id, `finished_at = '2026-12-01T12:31:00Z'`)
	}
	require.EqualValues(t, 1, pruned(t, d))
	require.Equal(t, []int64{40}, armingRows(t, d))
}

func armingOf(t *testing.T, d *DB) map[int64]WatchmanSessionArming {
	t.Helper()
	m, err := WatchmanSessionArmings(context.Background(), d)
	require.NoError(t, err)
	return m
}
