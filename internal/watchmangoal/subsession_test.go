package watchmangoal

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func newSubSession(t *testing.T, d *db.DB, wb, parent, target int64) int64 {
	t.Helper()
	id := newSession(t, d, wb, "claude", target)
	exec(t, d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	return id
}

func covered(t *testing.T, d *db.DB, id int64) bool {
	t.Helper()
	ok, err := d.WatchmanItemCovered(id, 0)
	require.NoError(t, err)
	return ok
}

func finish(t *testing.T, d *db.DB, id int64) {
	t.Helper()
	exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:30:00Z' WHERE id = ?`, id)
}

// restarted is session old replaced by a check-in's restart, on old's target
// as the restart starts it; the new session.
func restarted(t *testing.T, d *db.DB, wb, old int64) int64 {
	t.Helper()
	var target int64
	require.NoError(t, d.QueryRow(`SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ?`, old).Scan(&target))
	id := newSession(t, d, wb, "claude", target)
	_, err := d.HandOverCheckinRestart(old, id)
	require.NoError(t, err)
	finish(t, d, old)
	return id
}

// stallReplaced is session old replaced by a restart after a stall, which
// writes only the start's row; the new session is not handed over by itself.
func stallReplaced(t *testing.T, d *db.DB, wb, old int64) int64 {
	t.Helper()
	id := newSession(t, d, wb, "claude", 0)
	exec(t, d, `INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
		VALUES (?, 'restart', ?, '2026-12-10T08:20:00Z', 1, ?)`, newTarget(t, d, wb, 0), id, old)
	finish(t, d, old)
	return id
}

func takeBack(t *testing.T, d *db.DB, id int64) TakeBackResult {
	t.Helper()
	deps, _ := fakeDeps(d)
	res, err := TakeBack(context.Background(), deps, id, "owner_ui")
	require.NoError(t, err)
	return res
}

func armedRows(t *testing.T, d *db.DB) int {
	t.Helper()
	return count(t, d, `SELECT COUNT(*) FROM watchman_arming`)
}

// TestSubSession_TakenBackParentReleasesIt: Take back of the parent releases
// at once, at every depth, what was covered through it; one handed over by
// itself stays. A death before the commit releases nothing.
func TestSubSession_TakenBackParentReleasesIt(t *testing.T) {
	d, wb := board(t)
	parent := newSession(t, d, wb, "claude", 0)
	child := newSubSession(t, d, wb, parent, 0)
	deep := newSubSession(t, d, wb, child, newTarget(t, d, wb, 0))
	own := newSubSession(t, d, wb, parent, 0)
	arm(t, d, parent, "desktop")
	arm(t, d, own, "desktop")
	refuse(t, d, "INSERT", "watchman_takebacks")
	deps, syncs := fakeDeps(d)
	_, err := TakeBack(context.Background(), deps, parent, "owner_ui")
	require.ErrorContains(t, err, "refused")
	require.Zero(t, *syncs)
	require.True(t, covered(t, d, child))
	exec(t, d, `DROP TRIGGER refuse`)

	res := takeBack(t, d, parent)
	assert.Empty(t, res.Released)
	assert.Zero(t, res.CoveredBySession)
	for _, id := range []int64{parent, child, deep} {
		assert.False(t, covered(t, d, id), id)
	}
	assert.True(t, covered(t, d, own))
}

// TestSubSession_TakeBackAloneNamesTheParent: a sub-session without a
// hand-over of its own is released only with its parent; the refusal names it
// and writes nothing.
func TestSubSession_TakeBackAloneNamesTheParent(t *testing.T) {
	d, wb := board(t)
	parent := newSession(t, d, wb, "claude", 0)
	child := newSubSession(t, d, wb, parent, 0)
	deep := newSubSession(t, d, wb, child, 0)
	arm(t, d, parent, "desktop")
	deps, syncs := fakeDeps(d)
	for _, id := range []int64{child, deep} {
		_, err := TakeBack(context.Background(), deps, id, "owner_ui")
		require.ErrorIs(t, err, ErrNotArmed)
		var by *CoveredError
		require.ErrorAs(t, err, &by)
		assert.Equal(t, CoveredError{Session: id, By: parent}, *by)
	}
	assert.Zero(t, *syncs)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_takebacks`))
	assert.True(t, covered(t, d, deep))
}

// TestSubSession_TakeBackOwnRowStaysCovered: the row of its own goes, the
// parent's cover stays, and the result says so.
func TestSubSession_TakeBackOwnRowStaysCovered(t *testing.T) {
	d, wb := board(t)
	parent := newSession(t, d, wb, "claude", 0)
	child := newSubSession(t, d, wb, parent, 0)
	arm(t, d, parent, "desktop")
	arm(t, d, child, "desktop")
	res := takeBack(t, d, child)
	assert.Equal(t, parent, res.CoveredBySession)
	assert.Zero(t, res.CoveredBy)
	assert.True(t, covered(t, d, child))
	own, err := d.WatchmanSessionOwnArmed(context.Background(), child)
	require.NoError(t, err)
	assert.False(t, own)
}

// TestSubSession_TakeBackOfFinishedParent: a finished parent still covers its
// live sub-session, so it can be taken back; it has no Undo.
func TestSubSession_TakeBackOfFinishedParent(t *testing.T) {
	d, wb := board(t)
	parent := newSession(t, d, wb, "claude", 0)
	child := newSubSession(t, d, wb, parent, 0)
	arm(t, d, parent, "desktop")
	finish(t, d, parent)
	require.True(t, covered(t, d, child))
	res := takeBack(t, d, parent)
	assert.False(t, res.Undoable)
	assert.False(t, covered(t, d, child))
	deps, _ := fakeDeps(d)
	_, err := UndoTakeBack(context.Background(), deps, parent, res.TakenAt)
	require.ErrorIs(t, err, ErrSessionFinished)
	assert.False(t, covered(t, d, child))
}

// TestSubSession_TakeBackOfRestartedParentReleasesIt: the parent was
// restarted and its live sub-session hangs on the old one: the Take back of
// the new session, or of the target above it, releases both.
func TestSubSession_TakeBackOfRestartedParentReleasesIt(t *testing.T) {
	t.Run("session", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		fresh := restarted(t, d, wb, old)
		require.True(t, covered(t, d, child))
		res := takeBack(t, d, fresh)
		assert.Equal(t, []int64{old}, res.Released)
		assert.Equal(t, "Released with it: session "+itoa(old), ReleasedLine(res.Released))
		assert.False(t, covered(t, d, child))
		assert.Zero(t, armedRows(t, d))

		// Handed over again later, the old session stays: the last commit wins.
		arm(t, d, old, "desktop")
		assert.True(t, covered(t, d, child))
	})
	t.Run("chain of two under a target", func(t *testing.T) {
		d, wb := board(t)
		target := newTarget(t, d, wb, 0)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		middle := restarted(t, d, wb, old)
		sub := newSubSession(t, d, wb, middle, 0)
		last := restarted(t, d, wb, middle)
		exec(t, d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, last)
		_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "desktop"})
		require.NoError(t, err)
		ok, released, err := d.DisarmWatchmanTarget(target)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, []int64{old, middle}, released)
		assert.False(t, covered(t, d, child))
		assert.False(t, covered(t, d, sub))
		assert.True(t, covered(t, d, last), "its own hand-over stays, as today")
	})
}

// TestSubSession_TakeBackOfReplacementReleasesTheOldOne: the owner sees the
// newest session only, so one Take back of it releases every session it
// replaced, however the restarts were made. The reached goal is
// TestWATCHMAN04_GoalReachedHandsBack's case, disarm the CLI's.
func TestSubSession_TakeBackOfReplacementReleasesTheOldOne(t *testing.T) {
	type step func(*testing.T, *db.DB, int64, int64) int64
	for name, steps := range map[string][]step{
		"one check-in restart":            {restarted},
		"two check-in restarts":           {restarted, restarted},
		"a stall restart, then a checkin": {stallReplaced, restarted},
		"a checkin restart, then a stall": {restarted, stallReplaced},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			old := newSession(t, d, wb, "claude", 0)
			child := newSubSession(t, d, wb, old, 0)
			arm(t, d, old, "desktop")
			last := old
			for _, next := range steps {
				if count(t, d, `SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, last) == 0 {
					arm(t, d, last, "desktop") // the owner handed over what a stall restart made
				}
				last = next(t, d, wb, last)
			}
			require.True(t, covered(t, d, child))
			res := takeBack(t, d, last)
			assert.Contains(t, res.Released, old)
			assert.False(t, covered(t, d, child))
			assert.Zero(t, armedRows(t, d))
		})
	}

	t.Run("the middle session has no row of its own", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		middle := stallReplaced(t, d, wb, old)
		target := newTarget(t, d, wb, 0)
		exec(t, d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, middle)
		_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "desktop"})
		require.NoError(t, err)
		last := restarted(t, d, wb, middle)
		assert.Equal(t, []int64{old}, takeBack(t, d, last).Released)
		assert.False(t, covered(t, d, child))
	})

	t.Run("the new session was pruned", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		fresh := restarted(t, d, wb, old)
		finish(t, d, fresh)
		n, err := d.PruneWatchmanArming()
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
		require.True(t, covered(t, d, child))
		res := takeBack(t, d, fresh)
		assert.Empty(t, res.ArmedBy, "it had no row left")
		assert.Equal(t, []int64{old}, res.Released)
		assert.False(t, covered(t, d, child))
	})

	t.Run("a death before the commit", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		fresh := restarted(t, d, wb, old)
		refuse(t, d, "INSERT", "watchman_takebacks")
		deps, _ := fakeDeps(d)
		_, err := TakeBack(context.Background(), deps, fresh, "owner_ui")
		require.ErrorContains(t, err, "refused")
		assert.Equal(t, 2, armedRows(t, d), "nothing was released")
		exec(t, d, `DROP TRIGGER refuse`)
		assert.Equal(t, []int64{old}, takeBack(t, d, fresh).Released, "the next one does all")
	})

	t.Run("Take back of the old session before its restart", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		fresh := newSession(t, d, wb, "claude", 0)
		takeBack(t, d, old)
		_, err := d.HandOverCheckinRestart(old, fresh)
		require.ErrorIs(t, err, db.ErrWatchmanTakenBack)
		assert.Zero(t, armedRows(t, d))
		assert.False(t, covered(t, d, child))
		assert.False(t, covered(t, d, fresh))
	})

	t.Run("Take back of the old session after its restart", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		fresh := restarted(t, d, wb, old)
		assert.Empty(t, takeBack(t, d, old).Released, "the session that replaced it stays")
		assert.False(t, covered(t, d, child))
		assert.True(t, covered(t, d, fresh))
		takeBack(t, d, fresh)
		assert.Zero(t, armedRows(t, d))
	})

	t.Run("Take back of the target before the restart", func(t *testing.T) {
		d, wb := board(t)
		target := newTarget(t, d, wb, 0)
		old := newSession(t, d, wb, "claude", target)
		_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "desktop"})
		require.NoError(t, err)
		_, _, err = d.DisarmWatchmanTarget(target)
		require.NoError(t, err)
		fresh := newSession(t, d, wb, "claude", 0)
		_, err = d.HandOverCheckinRestart(old, fresh)
		require.ErrorIs(t, err, db.ErrWatchmanTakenBack)
		assert.Zero(t, armedRows(t, d))
	})
}

// TestSubSession_TakeBackDropsTheHoldOnItsBranch: the parent that held the
// sub-session was deleted and its approved branch waits for the owner's card.
// A Take back of the sub-session is the owner's answer: no card comes after.
func TestSubSession_TakeBackDropsTheHoldOnItsBranch(t *testing.T) {
	d, wb := board(t)
	lead := newSession(t, d, wb, "claude", 0)
	child := newSubSession(t, d, wb, lead, 0)
	arm(t, d, lead, "desktop")
	held := db.HelperMergeMark{Parent: lead, Via: lead, Branch: "feature/export"}
	exec(t, d, `INSERT INTO watchman_items (id, session_id, workbench_id, kind, ref_kind, ref_id, state, outcome, error, created_at)
		VALUES (900, ?, ?, 'review_code', 'session', ?, 'done', 'approved', ?, '2026-12-10T08:00:00Z')`, child, wb, child, held.String())
	mark := func() string {
		it, err := d.WatchmanItemByID(context.Background(), 900)
		require.NoError(t, err)
		return it.Error
	}

	arm(t, d, child, "desktop")
	takeBack(t, d, child)
	require.Equal(t, held.String(), mark(), "the parent still holds it")

	arm(t, d, child, "desktop")
	exec(t, d, `DELETE FROM terminal_sessions WHERE id = ?`, lead)
	takeBack(t, d, child)
	assert.Equal(t, db.HelperMergeWaits(lead, "feature/export"), mark(), "nobody holds it")
	review, err := d.WatchmanItemByID(context.Background(), 900)
	require.NoError(t, err)
	parked, err := d.ParkLeftBranch(review, db.WatchmanItem{WorkbenchID: wb, SessionID: child, Kind: "merge",
		RefKind: "session", RefID: child}, "the parent is gone", time.Now())
	require.NoError(t, err)
	assert.False(t, parked)
}

// TestSubSession_UndoOfTakeBackRestoresTheReplacedOnes: Undo is the mirror of
// the Take back, for the rows whose reason still holds.
func TestSubSession_UndoOfTakeBackRestoresTheReplacedOnes(t *testing.T) {
	undo := func(t *testing.T, d *db.DB, id int64, takenAt time.Time) (UndoResult, error) {
		deps, _ := fakeDeps(d)
		return UndoTakeBack(context.Background(), deps, id, takenAt)
	}
	// chain is old (with a live sub-session), restarted as fresh.
	chain := func(t *testing.T) (d *db.DB, wb, old, child, fresh int64) {
		d, wb = board(t)
		old = newSession(t, d, wb, "claude", 0)
		child = newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		return d, wb, old, child, restarted(t, d, wb, old)
	}

	t.Run("back with its link", func(t *testing.T) {
		d, _, old, child, fresh := chain(t)
		res := takeBack(t, d, fresh)
		got, err := undo(t, d, fresh, res.TakenAt)
		require.NoError(t, err)
		assert.Equal(t, []int64{old}, got.Restored)
		assert.Equal(t, "Back with Watchman too: session "+itoa(old), RestoredLine(got.Restored))
		assert.True(t, covered(t, d, child), "its asks reach Watchman again")
		assert.Equal(t, "desktop", armedBy(t, d, old))
		n, err := d.PruneWatchmanArming()
		require.NoError(t, err)
		assert.Zero(t, n, "the upkeep drops nothing just put back")
		assert.Equal(t, []int64{old}, takeBack(t, d, fresh).Released, "one Take back releases all once more")
		assert.Zero(t, armedRows(t, d))
	})

	t.Run("the replaced one itself, with its link", func(t *testing.T) {
		d, _, old, child, fresh := chain(t)
		exec(t, d, `UPDATE terminal_sessions SET finished_at = NULL WHERE id = ?`, old) // resumed
		res := takeBack(t, d, old)
		require.Empty(t, res.Released)
		got, err := undo(t, d, old, res.TakenAt)
		require.NoError(t, err)
		assert.Empty(t, got.Restored, "it is the one named, not one restored with it")
		assert.True(t, covered(t, d, child))
		assert.Equal(t, []int64{old}, takeBack(t, d, fresh).Released, "the new session's Take back still releases it")
		assert.Zero(t, armedRows(t, d))
	})

	t.Run("both kinds of restart", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		middle := stallReplaced(t, d, wb, old)
		arm(t, d, middle, "cli")
		newSubSession(t, d, wb, middle, 0)
		last := restarted(t, d, wb, middle)
		res := takeBack(t, d, last)
		require.Equal(t, []int64{old, middle}, res.Released)
		got, err := undo(t, d, last, res.TakenAt)
		require.NoError(t, err)
		assert.Equal(t, []int64{old, middle}, got.Restored)
		assert.Equal(t, "cli", armedBy(t, d, middle))
		assert.True(t, covered(t, d, child))
		assert.Equal(t, []int64{old, middle}, takeBack(t, d, last).Released)
	})

	t.Run("a row without a reason stays out", func(t *testing.T) {
		d, wb, old, child, middle := chain(t)
		newSubSession(t, d, wb, middle, 0)
		exec(t, d, `INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, created_at)
			VALUES (?, ?, 'merge', 'target', 1, '2026-12-10T08:00:00Z')`, middle, wb)
		last := restarted(t, d, wb, middle)
		exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:40:00Z' WHERE parent_session_id = ?`, middle)
		res := takeBack(t, d, last)
		require.Equal(t, []int64{old, middle}, res.Released)
		finish(t, d, child)
		got, err := undo(t, d, last, res.TakenAt)
		require.NoError(t, err)
		assert.Equal(t, []int64{middle}, got.Restored, "an open merge is a reason")
		assert.Empty(t, armedBy(t, d, old))
	})

	t.Run("a live session without a row of its own", func(t *testing.T) {
		d, wb := board(t)
		old := newSession(t, d, wb, "claude", 0)
		child := newSubSession(t, d, wb, old, 0)
		arm(t, d, old, "desktop")
		fresh := stallReplaced(t, d, wb, old)
		res := takeBack(t, d, fresh)
		require.True(t, res.Undoable)
		got, err := undo(t, d, fresh, res.TakenAt)
		require.NoError(t, err)
		assert.Equal(t, []int64{old}, got.Restored)
		assert.Empty(t, armedBy(t, d, fresh), "it gets no row it never had")
		// Its sub-session finished meanwhile: nothing comes back, and the
		// Undo does not say it did.
		res = takeBack(t, d, fresh)
		finish(t, d, child)
		_, err = undo(t, d, fresh, res.TakenAt)
		require.ErrorIs(t, err, ErrTooLateToUndo)
		assert.Zero(t, armedRows(t, d))
	})

	t.Run("after 38 s", func(t *testing.T) {
		d, _, _, child, fresh := chain(t)
		takeBack(t, d, fresh)
		deps, _ := fakeDeps(d)
		deps.Now = func() time.Time { return time.Now().Add(db.WatchmanTakebackKeep + time.Second) }
		_, err := UndoTakeBack(context.Background(), deps, fresh, time.Time{})
		require.ErrorIs(t, err, ErrTooLateToUndo)
		assert.Zero(t, armedRows(t, d))
		assert.False(t, covered(t, d, child))
	})

	t.Run("a death inside the Undo", func(t *testing.T) {
		d, _, old, _, fresh := chain(t)
		res := takeBack(t, d, fresh)
		exec(t, d, `CREATE TRIGGER refuse BEFORE INSERT ON watchman_arming WHEN NEW.ref_id = `+itoa(old)+` BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		_, err := undo(t, d, fresh, res.TakenAt)
		require.ErrorContains(t, err, "refused")
		assert.Zero(t, armedRows(t, d))
		exec(t, d, `DROP TRIGGER refuse`)
		got, err := undo(t, d, fresh, res.TakenAt)
		require.NoError(t, err, "the stored copy is still there")
		assert.Equal(t, []int64{old}, got.Restored)
	})

	t.Run("the replaced one handed over again", func(t *testing.T) {
		d, _, old, child, fresh := chain(t)
		res := takeBack(t, d, fresh)
		arm(t, d, old, "phone")
		got, err := undo(t, d, fresh, res.TakenAt)
		require.NoError(t, err)
		assert.Empty(t, got.Restored)
		assert.Equal(t, "phone", armedBy(t, d, old), "the newer hand-over stays as it is")
		assert.True(t, covered(t, d, child))
	})

	t.Run("a second Take back", func(t *testing.T) {
		d, _, old, _, fresh := chain(t)
		first := takeBack(t, d, fresh)
		// First it finds nothing and changes nothing: the Undo still works.
		deps, _ := fakeDeps(d)
		_, err := TakeBack(context.Background(), deps, fresh, "owner_ui")
		require.ErrorIs(t, err, ErrNotArmed)
		_, err = undo(t, d, fresh, first.TakenAt)
		require.NoError(t, err)
		// After the Undo it removes all again, and the first copy is stale.
		second := takeBack(t, d, fresh)
		require.Equal(t, []int64{old}, second.Released)
		_, err = undo(t, d, fresh, first.TakenAt)
		require.ErrorIs(t, err, ErrStale)
		assert.Zero(t, armedRows(t, d))
	})
}

// TestCheckin_ListsSubSessionThroughParent: the check-in's data lists each
// sub-session under the session it is covered through, with the mark, and
// counts it in no total.
func TestCheckin_ListsSubSessionThroughParent(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	first, second := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", goal)
	arm(t, d, first, "desktop")
	arm(t, d, second, "desktop")
	before, _ := composedAt(t, d, goal, nil)
	child := newSubSession(t, d, wb, first, 0)
	deep := newSubSession(t, d, wb, child, newTarget(t, d, wb, 0))

	system, prompt, _, _, err := ComposeCheckin(context.Background(), d, goalChat(t, d, goal), "t1", 0, true, nil, nil, nil, t.Logf)
	require.NoError(t, err)
	assert.Contains(t, system, `"through its parent: message and answer only"`)
	data := dataOf(t, prompt)
	type line struct {
		id, through int64
		mark        string
	}
	var got []line
	for _, s := range data.Sessions {
		got = append(got, line{s.ID, s.Through, s.Covered})
	}
	const mark = "through its parent: message and answer only"
	assert.Equal(t, []line{{first, 0, ""}, {child, first, mark}, {deep, first, mark}, {second, 0, ""}}, got)
	after, _ := composedAt(t, d, goal, nil)
	assert.Equal(t, before.Progress, after.Progress, "a sub-session counts in no total")
	assert.Equal(t, before.Tasks, after.Tasks)

	takeBack(t, d, first)
	after, _ = composedAt(t, d, goal, nil)
	require.Len(t, after.Sessions, 1)
	assert.Equal(t, second, after.Sessions[0].ID)
}
