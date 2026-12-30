package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// The close_session failure table (spec 2026-12-13-watchman-chat-session-control
// §3.6): the tool's own steps over the real database, the cleanup and the
// session host faked. TestClose_KeepsUnmerged (cmd) runs the real cleanup.

// closeOn proposes close_session for id from fx's goal chat.
func (fx *goalFx) closeOn(id int64) tools.Receipt {
	fx.t.Helper()
	fx.fake.stopExits = true
	rc, err := fx.callGoal(fx.reg, "close_session", map[string]any{"session_id": id})
	require.NoError(fx.t, err)
	return rc
}

// mark is id's delete_requested_at ("" = unmarked); gone when the row is.
func (fx *goalFx) mark(id int64) (mark string, gone bool) {
	fx.t.Helper()
	m, err := fx.d.TerminalDeleteRequestedAt(context.Background(), id)
	if err != nil {
		return "", true
	}
	return m, false
}

// working puts id in the database's running state (an agent state, not
// finished).
func (fx *goalFx) working(id int64) {
	fx.t.Helper()
	exec(fx.t, fx.d, `UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = '2026-12-01T00:00:00Z' WHERE id = ?`, id)
}

// finished puts id in the database's finished state.
func (fx *goalFx) finished(id int64) {
	fx.t.Helper()
	exec(fx.t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, id)
}

// untouched asserts id's row is there and unmarked, and no cleanup ran.
func (fx *goalFx) untouched(id int64) {
	fx.t.Helper()
	mark, gone := fx.mark(id)
	require.False(fx.t, gone, "the row stays")
	assert.Empty(fx.t, mark, "the row is not marked")
	assert.Empty(fx.t, fx.fake.closes, "no cleanup ran")
	assert.Empty(fx.t, fx.fake.notified, "the Desktop hears nothing")
}

func TestClose_Clean(t *testing.T) {
	fx := newGoalFx(t)
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	r := resultOf(t, rc)
	assert.Equal(t, fmt.Sprintf("Closed #%d: removed the worktree and the branch", fx.in), r.Line)
	assert.Equal(t, fx.in, r.Stopped)
	assert.Equal(t, [][2]int64{{fx.in, 1}}, fx.fake.stops, "stopped first")
	assert.Equal(t, [][2]int64{{fx.wb, fx.in}}, fx.fake.closes)
	_, gone := fx.mark(fx.in)
	assert.True(t, gone, "the row is deleted")
	assert.Equal(t, [][2]int64{{fx.wb, fx.in}}, fx.fake.notified)
}

func TestClose_StopFailsNothingTouched(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.stopErr = errors.New("the session host closed")
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d did not stop; nothing was cleaned", fx.in))
	fx.untouched(fx.in)

	// A run restarted between the read and the stop: not stopped, nothing
	// cleaned either.
	fx.fake.stopErr = nil
	fx.fake.launch[fx.in] = 2
	rc = fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d did not stop; nothing was cleaned: it was restarted meanwhile", fx.in))
	fx.untouched(fx.in)

	// A host that cannot be read: nothing stopped, nothing cleaned.
	delete(fx.fake.launch, fx.in)
	fx.fake.runErr = errors.New("dial failed")
	rc = fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d did not stop; nothing was cleaned", fx.in))
	fx.untouched(fx.in)
}

func TestClose_LostTheMark(t *testing.T) {
	fx := newGoalFx(t)
	const theirs = "2026-12-01T00:00:00.000000001Z"
	// Another close (the phone's, a Desktop delete) marks the row after the
	// scope check, while this close stops it.
	fx.fake.probe = func(where string) {
		if where == "stop" {
			exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, theirs, fx.in)
		}
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d is already being closed", fx.in))
	assert.Empty(t, fx.fake.closes, "no cleanup ran")
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Equal(t, theirs, mark, "the other close's mark stays")
	// Typed, so a check-in that loses the mark right after its look gets no card.
	b := fx.goalBinding()
	by := closeBy{wb: b.WorkbenchID, goal: b.GoalTargetID, unattended: b.Unattended,
		still:   func(ctx context.Context) error { return stillCloses(ctx, fx.d, b, fx.in) },
		covered: func(ctx context.Context, tx *sql.Tx) error { return closeScope(ctx)(tx, b, fx.in) }}
	_, err := finishClose(context.Background(), fx.d, fx.fake.deps(), by, fx.in, true)
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)

	// A parent with a stopped sub-session is never marked by this close, so
	// another close's claim refuses it before its unmarked cleanup.
	fx = newGoalFx(t)
	child := fx.subSession("child", 0, fx.in)
	fx.finished(child)
	fx.fake.probe = func(where string) {
		if where == "stop" {
			exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, theirs, fx.in)
		}
	}
	rc = fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d is already being closed elsewhere; nothing was cleaned", fx.in))
	assert.Empty(t, fx.fake.closes, "no cleanup ran under another close's claim")
	mark, gone = fx.mark(fx.in)
	require.False(t, gone)
	assert.Equal(t, theirs, mark)
}

func TestClose_CleanupFailsClearsMark(t *testing.T) {
	fx := newGoalFx(t)
	var seen string
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		seen, _ = fx.mark(fx.in)
		return CloseOutcome{}, errors.New("git worktree remove failed")
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was not cleaned up: git worktree remove failed; it is visible again", fx.in))
	assert.NotEmpty(t, seen, "the cleanup ran on a marked row")
	mark, gone := fx.mark(fx.in)
	require.False(t, gone, "the row stays")
	assert.Empty(t, mark, "the close's own mark is cleared")
	assert.Empty(t, fx.fake.notified)

	// The clear is the close's own stamp only: a mark another writer put
	// there meanwhile stays.
	const theirs = "2026-12-01T00:00:00.000000002Z"
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, theirs, fx.in)
		return CloseOutcome{}, errors.New("timed out")
	}
	rc = fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	mark, _ = fx.mark(fx.in)
	assert.Equal(t, theirs, mark)
}

func TestClose_DeletedElsewhereIsClosed(t *testing.T) {
	for _, cleanupErr := range []error{nil, errors.New("the worktree is gone")} {
		t.Run(fmt.Sprint(cleanupErr), func(t *testing.T) {
			fx := newGoalFx(t)
			// The Desktop's launch recovery of marked rows finishes the
			// close first and deletes the row.
			fx.fake.closeFn = func(_ context.Context, _, id int64) (CloseOutcome, error) {
				exec(t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, id)
				return CloseOutcome{}, cleanupErr
			}
			rc := fx.closeOn(fx.in)
			require.Equal(t, "applied", rc.Status, rc.Error)
			assert.Equal(t, fmt.Sprintf("Closed #%d", fx.in), resultOf(t, rc).Line)
			assert.Equal(t, [][2]int64{{fx.wb, fx.in}}, fx.fake.notified)
		})
	}
}

func TestClose_RefusesParentWithRunningChild(t *testing.T) {
	fx := newGoalFx(t)
	a := fx.subSession("child a", 0, fx.in)
	b := fx.subSession("child b", 0, fx.in)
	c := fx.subSession("child c", 0, fx.in) // running in the database, not live on the host: stopped
	fx.working(a)
	fx.working(b)
	fx.working(c)
	fx.running(a, 1)
	fx.running(b, 1)
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d has running sub-sessions #%d, #%d; stop or close them first", fx.in, a, b))
	assert.Empty(t, fx.fake.stops, "refused before the stop")
	fx.untouched(fx.in)

	// A host that cannot be read refuses too: the children may run.
	fx.fake.runErr = errors.New("dial failed")
	rc = fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.in)
}

// startingAt makes id a starting row (no agent state) created at the
// given time, with the deps' clock at now.
func (fx *goalFx) startingAt(id int64, created, now time.Time) {
	fx.t.Helper()
	at := created.UTC().Format(time.RFC3339)
	exec(fx.t, fx.d, `UPDATE terminal_sessions SET agent_state = NULL, finished_at = NULL, created_at = ?, last_active_at = ? WHERE id = ?`,
		at, at, id)
	fx.fake.now = func() time.Time { return now }
}

// TestClose_StartingChild: a starting sub-session younger than
// startingGrace counts as running with no run on the host yet; an older
// one with no run is stopped (a launch that never came up), unless the host
// lists it live.
func TestClose_StartingChild(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("fresh, no run: refused", func(t *testing.T) {
		fx := newGoalFx(t)
		c := fx.subSession("child", 0, fx.in)
		fx.startingAt(c, now.Add(-startingGrace+time.Second), now)
		rc := fx.closeOn(fx.in)
		require.Equal(t, "failed", rc.Status)
		assert.Contains(t, rc.Error, fmt.Sprintf("#%d has running sub-sessions #%d; stop or close them first", fx.in, c))
		assert.Empty(t, fx.fake.stops, "refused before the stop")
		fx.untouched(fx.in)
	})
	t.Run("a slow launch three minutes in, no run: refused", func(t *testing.T) {
		fx := newGoalFx(t)
		c := fx.subSession("child", 0, fx.in)
		fx.startingAt(c, now.Add(-3*time.Minute), now)
		rc := fx.closeOn(fx.in)
		require.Equal(t, "failed", rc.Status, "the grace is five minutes")
		assert.Empty(t, fx.fake.stops)
	})
	t.Run("stale, no run: not counted", func(t *testing.T) {
		fx := newGoalFx(t)
		c := fx.subSession("child", 0, fx.in)
		fx.startingAt(c, now.Add(-startingGrace), now)
		rc := fx.closeOn(fx.in)
		require.Equal(t, "applied", rc.Status, rc.Error)
		assert.Contains(t, resultOf(t, rc).Line, fmt.Sprintf("kept the row: sub-sessions #%d still exist", c))
	})
	t.Run("old row relaunched just now, no run: refused", func(t *testing.T) {
		fx := newGoalFx(t)
		c := fx.subSession("child", 0, fx.in)
		fx.startingAt(c, now.Add(-24*time.Hour), now)
		// A reopen or a Start fresh writes last_active_at, not created_at.
		exec(t, fx.d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`,
			now.Add(-time.Minute).Format(time.RFC3339), c)
		rc := fx.closeOn(fx.in)
		require.Equal(t, "failed", rc.Status)
		assert.Contains(t, rc.Error, fmt.Sprintf("#%d has running sub-sessions #%d; stop or close them first", fx.in, c))
		assert.Empty(t, fx.fake.stops)
	})
	t.Run("a starting child deleted after the tree read: not running", func(t *testing.T) {
		fx := newGoalFx(t)
		c := fx.subSession("child", 0, fx.in)
		fx.startingAt(c, now.Add(-time.Second), now)
		// The clock is read between the tree read and the start read.
		fx.fake.now = func() time.Time {
			exec(t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, c)
			return now
		}
		rc := fx.closeOn(fx.in)
		require.Equal(t, "applied", rc.Status, rc.Error)
		_, gone := fx.mark(fx.in)
		assert.True(t, gone, "a child gone meanwhile neither runs nor holds the row")
	})
	t.Run("stale, live on the host: refused", func(t *testing.T) {
		fx := newGoalFx(t)
		c := fx.subSession("child", 0, fx.in)
		fx.startingAt(c, now.Add(-time.Hour), now)
		fx.running(c, 3)
		rc := fx.closeOn(fx.in)
		require.Equal(t, "failed", rc.Status)
		assert.Contains(t, rc.Error, fmt.Sprintf("#%d has running sub-sessions #%d; stop or close them first", fx.in, c))
		assert.Empty(t, fx.fake.stops)
		fx.untouched(fx.in)
	})
}

// TestClose_ParentWithKeptChildKeepsRowThenCloses: a session with child
// rows is stopped and cleaned but never marked (a crash mid-cleanup leaves
// no mark for the Desktop's launch recovery to delete it by) nor deleted.
func TestClose_ParentWithKeptChildKeepsRowThenCloses(t *testing.T) {
	fx := newGoalFx(t)
	child := fx.subSession("child", 0, fx.in) // stopped: its own close kept unmerged work
	fx.finished(child)
	var markAtCleanup []string
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		m, _ := fx.mark(fx.in)
		markAtCleanup = append(markAtCleanup, m)
		return CloseOutcome{Summary: "removed the worktree and the branch"}, nil
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, []string{""}, markAtCleanup, "the cleanup runs on an unmarked row")
	assert.Equal(t, fmt.Sprintf("Stopped #%d, kept the row: sub-sessions #%d still exist; removed the worktree and the branch", fx.in, child),
		resultOf(t, rc).Line)
	assert.Equal(t, [][2]int64{{fx.in, 1}}, fx.fake.stops, "the parent is stopped")
	assert.Equal(t, [][2]int64{{fx.wb, fx.in}}, fx.fake.closes, "and cleaned")
	mark, gone := fx.mark(fx.in)
	require.False(t, gone, "its row is kept")
	assert.Empty(t, mark, "and unmarked")
	assert.True(t, fx.inTree(child), "the child stays in the tree")
	assert.Equal(t, fx.in, fx.parentOf(child))
	assert.Empty(t, fx.fake.notified)

	// A child row being deleted still keeps the parent's row: its close may
	// keep it yet.
	exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = 'x' WHERE id = ?`, child)
	rc = fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("#%d was not running; kept the row: sub-sessions #%d still exist; removed the worktree and the branch", fx.in, child),
		resultOf(t, rc).Line, "it had stopped before this close")
	assert.Zero(t, resultOf(t, rc).Stopped)

	assert.Equal(t, []string{"", ""}, markAtCleanup, "never marked")

	// The child's row gone, a second close marks and deletes the parent.
	exec(t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, child)
	rc = fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Closed #%d: removed the worktree and the branch", fx.in), resultOf(t, rc).Line)
	_, gone = fx.mark(fx.in)
	assert.True(t, gone)
	require.Len(t, markAtCleanup, 3)
	assert.NotEmpty(t, markAtCleanup[2], "with no child rows the cleanup runs marked")
	assert.Len(t, fx.fake.stops, 1, "a stopped session is not stopped again")
	assert.Equal(t, [][2]int64{{fx.wb, fx.in}}, fx.fake.notified)
}

func TestClose_ArmedRootLeavesTargetArming(t *testing.T) {
	fx := newGoalFx(t)
	arm(t, fx.d, "target", fx.goal)
	arm(t, fx.d, "session", fx.in)
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	_, gone := fx.mark(fx.in)
	require.True(t, gone)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'target' AND ref_id = ?`, fx.goal))
	// Upkeep prunes the closed session's arming; the goal's stays.
	_, err := fx.d.PruneWatchmanArming()
	require.NoError(t, err)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'target' AND ref_id = ?`, fx.goal))
}

func TestClose_NoHubStillCloses(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.notifyErr = errors.New("hub: the hub is not running")
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Closed #%d: removed the worktree and the branch", fx.in), resultOf(t, rc).Line)
	assert.Equal(t, [][2]int64{{fx.wb, fx.in}}, fx.fake.notified, "it was tried")
	_, gone := fx.mark(fx.in)
	assert.True(t, gone)
}

func TestClose_PanicClearsMark(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) { panic("cleanup bug") }
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("closing #%d failed part-way; it is visible again", fx.in))
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Empty(t, mark, "the mark is cleared")
	assert.Empty(t, fx.fake.notified)
}

// TestClose_ChildAddedDuringCleanupKeepsRow: a child row inserted after
// the pre-mark check (an explicit start under the stopped session) is
// caught by the re-check past the cleanup: the row stays, its mark taken
// back.
func TestClose_ChildAddedDuringCleanupKeepsRow(t *testing.T) {
	fx := newGoalFx(t)
	var child int64
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		child = fx.subSession("late child", 0, fx.in)
		return CloseOutcome{Summary: "removed the worktree"}, nil
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Stopped #%d, kept the row: sub-sessions #%d still exist", fx.in, child), resultOf(t, rc).Line)
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Empty(t, mark)
}

// TestClose_ChildAddedBeforeDeleteKeepsRow: a sub-session launched after
// the last child check (here at the host read just before the delete) keeps
// the row; the close takes its own mark back.
func TestClose_ChildAddedBeforeDeleteKeepsRow(t *testing.T) {
	fx := newGoalFx(t)
	cleaned := false
	var child int64
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		cleaned = true
		return CloseOutcome{Summary: "removed the worktree"}, nil
	}
	fx.fake.probe = func(where string) {
		if where == "run" && cleaned && child == 0 {
			child = fx.subSession("late child", 0, fx.in)
		}
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	require.NotZero(t, child, "the seam ran")
	assert.Equal(t, fmt.Sprintf("Stopped #%d, kept the row: sub-sessions #%d still exist", fx.in, child), resultOf(t, rc).Line)
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Empty(t, mark, "the close's own mark is cleared")
	assert.Equal(t, fx.in, fx.parentOf(child), "the child stays on the tree")
}

// TestClose_PanicPastCleanupClearsMark: a panic in the re-checks between
// the mark and the delete (here the host read) takes the mark back and
// fails the close.
func TestClose_PanicPastCleanupClearsMark(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		fx.fake.runPanic = true
		return CloseOutcome{Summary: "removed the worktree"}, nil
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("closing #%d failed part-way; it is visible again", fx.in))
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Empty(t, mark, "the mark is cleared")
	assert.Empty(t, fx.fake.notified)
}

// TestClose_NoticePanicAfterDeleteIsClosed: a panic past the delete (the
// notice) never reads "failed part-way; it is visible again": the row is
// gone, and the close says so.
func TestClose_NoticePanicAfterDeleteIsClosed(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.notifyPanic = true
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Closed #%d: removed the worktree and the branch", fx.in), resultOf(t, rc).Line)
	_, gone := fx.mark(fx.in)
	assert.True(t, gone)
}

// TestClose_RemovesTheSessionFolder: the closed session's own folder goes
// right after its row, and a failed or panicked removal is not the close's
// (the daemon's sweep takes the folder). A close that keeps the row keeps
// the folder.
func TestClose_RemovesTheSessionFolder(t *testing.T) {
	for name, set := range map[string]func(*fakeSessions){
		"removed":  func(*fakeSessions) {},
		"failed":   func(f *fakeSessions) { f.removeErr = errors.New("host down") },
		"panicked": func(f *fakeSessions) { f.removePanic = true },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalFx(t)
			set(fx.fake)
			rc := fx.closeOn(fx.in)
			require.Equal(t, "applied", rc.Status, rc.Error)
			assert.Equal(t, fmt.Sprintf("Closed #%d: removed the worktree and the branch", fx.in), resultOf(t, rc).Line)
			assert.Equal(t, []int64{fx.in}, fx.fake.removed)
			assert.Equal(t, []bool{false}, fx.fake.removedLive, "only once the row is gone")
		})
	}
	t.Run("row kept", func(t *testing.T) {
		fx := newGoalFx(t)
		fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
			return CloseOutcome{Kept: []string{"worktree wt: uncommitted changes"}}, nil
		}
		rc := fx.closeOn(fx.in)
		require.Equal(t, "applied", rc.Status, rc.Error)
		assert.Empty(t, fx.fake.removed)
	})
}

// TestClose_KeptItemsKeepRow: a cleanup that kept work leaves the row
// unmarked and lists what it kept.
func TestClose_KeptItemsKeepRow(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		return CloseOutcome{Kept: []string{"worktree acme-web-billing: it has unsaved changes", "branch feature/billing: not merged"}}, nil
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Stopped #%d, kept: worktree acme-web-billing: it has unsaved changes; branch feature/billing: not merged", fx.in),
		resultOf(t, rc).Line)
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Empty(t, mark)
	assert.Empty(t, fx.fake.notified)
}

// TestClose_ScopedToTheGoal: a session outside the goal's tree is refused
// with nothing touched; the console has no close_session.
func TestClose_ScopedToTheGoal(t *testing.T) {
	fx := newGoalFx(t)
	fx.refusedOnGoal("close_session", map[string]any{"session_id": fx.out}, notInTree(fx.out))
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.out)
	_, err := fx.call("close_session", map[string]any{"session_id": fx.in})
	require.Error(t, err, "not on the orchestrator surface")
	fx.untouched(fx.in)
}

// TestClose_RestartedDuringCleanupKeepsRow: a run started again while the
// cleanup ran (a restart from elsewhere) keeps the row, its mark taken
// back, as the phone close does.
func TestClose_RestartedDuringCleanupKeepsRow(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		fx.running(fx.in, 7)
		return CloseOutcome{Summary: "removed the worktree"}, nil
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Stopped #%d, kept the row: its agent is running again", fx.in), resultOf(t, rc).Line)
	mark, gone := fx.mark(fx.in)
	require.False(t, gone)
	assert.Empty(t, mark)
	assert.Empty(t, fx.fake.notified)
}
