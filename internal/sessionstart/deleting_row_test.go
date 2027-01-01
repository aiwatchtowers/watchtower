package sessionstart

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
)

// A session being deleted (#1716) is deleted as far as a start is
// concerned: spec §4 "Readers of a row being deleted".

// markDeleting sets delete_requested_at the way the Desktop, its only
// writer, does.
func (w *world) markDeleting(id int64) {
	w.t.Helper()
	_, err := w.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-10T12:00:00Z' WHERE id = ?`, id)
	require.NoError(w.t, err)
}

// latestTargetSession never picks a deleting row: a target's Start or
// Reopen opens the target's other session, or none.
func TestLatestTargetSession_SkipsDeletingRow(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	older := w.existingSession(tid)
	newer := w.existingSession(tid)
	_, err := w.db.Exec(`UPDATE terminal_sessions SET last_active_at = '2026-11-10T11:00:00Z' WHERE id = ?`, older)
	require.NoError(t, err)
	_, err = w.db.Exec(`UPDATE terminal_sessions SET last_active_at = '2026-11-10T12:00:00Z' WHERE id = ?`, newer)
	require.NoError(t, err)

	got, found, err := latestTargetSession(context.Background(), w.db, tid, w.wb, "", nil)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, newer, got.id)

	w.markDeleting(newer)
	got, found, err = latestTargetSession(context.Background(), w.db, tid, w.wb, "", nil)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, older, got.id, "the deleting row is skipped")

	w.markDeleting(older)
	_, found, err = latestTargetSession(context.Background(), w.db, tid, w.wb, "", nil)
	require.NoError(t, err)
	assert.False(t, found, "only deleting rows: none")
}

// A helper that inherited the target never opens for it while another session
// has it, however recent the helper is; alone on the target it does.
func TestLatestTargetSession_PrefersItsOwnOverAHelper(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship it")
	own, helper := w.existingSession(tid), w.existingSession(tid)
	_, err := w.db.Exec(`UPDATE terminal_sessions SET last_active_at = '2026-11-10T11:00:00Z', target_inherited = 2 WHERE id = ?`, own)
	require.NoError(t, err)
	_, err = w.db.Exec(`UPDATE terminal_sessions SET last_active_at = '2026-11-10T12:00:00Z', target_inherited = 1 WHERE id = ?`, helper)
	require.NoError(t, err)

	got, _, err := latestTargetSession(context.Background(), w.db, tid, w.wb, "", nil)
	require.NoError(t, err)
	assert.Equal(t, own, got.id)

	w.markDeleting(own)
	got, _, err = latestTargetSession(context.Background(), w.db, tid, w.wb, "", nil)
	require.NoError(t, err)
	assert.Equal(t, helper, got.id)
}

// A start records whether its target was the parent's or given to it.
func TestStartRecordsAnInheritedTarget(t *testing.T) {
	w := newWorld(t)
	w.installHome()
	tid, parent := w.armedParent("Ship it")
	for _, inherited := range []bool{true, false} {
		id := w.begin(handlers.StartRequest{Workbench: w.wb, Target: &tid, ParentSessionID: parent, TargetInherited: inherited})
		target, got, _ := w.binding(id)
		assert.Equal(t, tid, target)
		assert.Equal(t, inherited, got)
	}
}

// armedParent is a session working on a new armed target.
func (w *world) armedParent(text string) (target, session int64) {
	w.t.Helper()
	target = w.target(text)
	require.NoError(w.t, w.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	return target, w.begin(handlers.StartRequest{Workbench: w.wb, Target: &target})
}

// binding is a session's target (0 = none), whether it inherited it, and its
// title.
func (w *world) binding(id int64) (target int64, inherited bool, title string) {
	w.t.Helper()
	require.NoError(w.t, w.db.QueryRow(`SELECT COALESCE(target_id, 0), target_inherited, title FROM terminal_sessions WHERE id = ?`, id).Scan(&target, &inherited, &title))
	return target, inherited, title
}

// The caller read the parent's target before the start; what the parent has
// when the row is written decides. A target that is no longer the parent's is
// never inherited: a helper would stay on it, or own a task nobody gave it.
func TestStartInheritsWhatTheParentHasAtTheInsert(t *testing.T) {
	setTarget := func(w *world, session, target int64) {
		require.NoError(w.t, w.db.SetSessionTarget(session, sql.NullInt64{Int64: target, Valid: target != 0}))
	}
	for _, tc := range []struct {
		name string
		// change is what another process commits before the insert.
		change func(w *world, parent, target, other int64)
		// want picks the new row's target; 0 = none.
		want      func(target, other int64) int64
		inherited bool
	}{
		{"nothing changed", func(*world, int64, int64, int64) {}, func(target, _ int64) int64 { return target }, true},
		{"the parent's target cleared", func(w *world, parent, _, _ int64) { setTarget(w, parent, 0) },
			func(_, _ int64) int64 { return 0 }, false},
		{"the parent moved to another armed target", func(w *world, parent, _, other int64) { setTarget(w, parent, other) },
			func(_, other int64) int64 { return other }, true},
		{"the target taken back", func(w *world, _, target, _ int64) {
			_, err := w.db.DeleteWatchmanArming("target", target)
			require.NoError(w.t, err)
		}, func(_, _ int64) int64 { return 0 }, false},
	} {
		// An armed parent's start_session is a Watchman start too (the CLI marks
		// every start from inside an armed session): it decides nothing here.
		for name, ctx := range map[string]context.Context{"": context.Background(), ", a Watchman start": WithWatchmanStart(context.Background())} {
			t.Run(tc.name+name, func(t *testing.T) {
				w := newWorld(t)
				w.installHome()
				target, parent := w.armedParent("Ship it")
				other, _ := w.armedParent("Bill it")
				beforeInsert = func() { tc.change(w, parent, target, other) }
				t.Cleanup(func() { beforeInsert = nil })
				st, done, _, err := begin(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb, Target: &target, Brief: "check the export", ParentSessionID: parent, TargetInherited: true})
				require.NoError(t, err)
				done()
				got, inherited, title := w.binding(st.id)
				assert.Equal(t, tc.want(target, other), got)
				assert.Equal(t, tc.inherited, inherited)
				switch got {
				case target:
					assert.Equal(t, "Ship it", title)
				case other:
					assert.Equal(t, "Bill it", title)
				default:
					assert.NotEqual(t, "Ship it", title)
				}
			})
		}
	}
}

// A start Watchman claimed for the parent's target is refused when the parent
// works on another one at the insert: its cap and its armed check were the old
// target's. No row is left; a start without a claim follows the parent.
func TestClaimedStartRefusesAParentThatMoved(t *testing.T) {
	w := newWorld(t)
	w.installHome()
	target, parent := w.armedParent("Ship it")
	other, _ := w.armedParent("Bill it")
	require.NoError(t, w.db.SetSessionTarget(parent, sql.NullInt64{Int64: other, Valid: true}))
	count := func() (n int) {
		require.NoError(t, w.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&n))
		return n
	}
	before := count()
	ctx := db.WithWatchmanStartClaim(WithWatchmanStart(context.Background()), 7)
	_, _, _, err := begin(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb, Target: &target,
		Brief: "go on", ParentSessionID: parent, TargetInherited: true, Restart: true})
	require.ErrorIs(t, err, ErrInheritedTargetMoved)
	assert.Equal(t, before, count())
}

// A replacement of a helper keeps the task it was started for: the mark too
// while the parent has that target, finished or not; without it the task is
// the replacement's own, for nobody else holds it.
func TestWatchmanRestartOfAHelperKeepsItsTarget(t *testing.T) {
	w := newWorld(t)
	w.installHome()
	target, parent := w.armedParent("Ship it")
	restart := func() (int64, bool) {
		st, done, _, err := begin(WithWatchmanStart(context.Background()), w.deps(), handlers.StartRequest{Workbench: w.wb, Target: &target,
			Brief: "go on", ParentSessionID: parent, TargetInherited: true, Restart: true})
		require.NoError(t, err)
		done()
		got, inherited, _ := w.binding(st.id)
		return got, inherited
	}
	_, err := w.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-10T12:00:00Z' WHERE id = ?`, parent)
	require.NoError(t, err)
	got, inherited := restart()
	assert.Equal(t, target, got)
	assert.True(t, inherited)

	require.NoError(t, w.db.SetSessionTarget(parent, sql.NullInt64{}))
	got, inherited = restart()
	assert.Equal(t, target, got)
	assert.False(t, inherited)
}

// Starting a deleting row by id is refused as for a missing row.
func TestStart_DeletingRowIsNotFound(t *testing.T) {
	w := newWorld(t)
	id := w.begin(handlers.StartRequest{Workbench: w.wb})
	w.markDeleting(id)
	err := Finish(context.Background(), w.deps(), id, "auto", "", false)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
	_, live := findRun(w.list(), w.deps().scope(), id)
	assert.False(t, live, "nothing launched")
}

// The delete is requested between the finish's row check and its launch:
// the run is stopped at once, as for a row deleted outright.
func TestADeleteRequestBetweenTheCheckAndTheLaunchStopsTheRun(t *testing.T) {
	w := newWorld(t)
	id := w.begin(handlers.StartRequest{Workbench: w.wb})
	beforeLaunch = func(sid int64) { w.markDeleting(sid) }
	t.Cleanup(func() { beforeLaunch = nil })
	err := Finish(context.Background(), w.deps(), id, "auto", "", false)
	require.ErrorContains(t, err, "was deleted before it started")
	eventually(t, "the run is stopped", func() bool {
		info, ok := findRun(w.list(), w.deps().scope(), id)
		return !ok || info.Exited
	})
}

// An exit reason is not worked out from a deleting row: it reads as gone.
func TestExitedReason_DeletingRowReadsAsGone(t *testing.T) {
	w := newWorld(t)
	id := w.existingSession(w.target("Ship it"))
	w.markDeleting(id)
	code := 127
	reason, err := w.deps().exitedReason(context.Background(), id, &code)
	require.NoError(t, err)
	assert.Equal(t, StartNotFinishedReason, reason)
}
