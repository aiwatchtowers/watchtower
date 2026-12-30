package watchmanact

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

func turnRuns() error { return nil }

// checkinPlace is where a check-in restarts e's session.
func (e *restartEnv) checkinPlace() StartPlace {
	return StartPlace{WorkbenchID: e.wb, TargetID: e.target, Dir: e.folder, Agent: "claude", Brief: "go on", Restart: true}
}

func (e *restartEnv) checkinRestart() (int64, error) {
	return RestartForCheckin(context.Background(), e.twin.d, e.session, e.checkinPlace(), turnRuns)
}

func (e *restartEnv) checkinHeld() error {
	return CheckinRestartHeld(context.Background(), e.twin.d, e.session, e.checkinPlace())
}

// restartRows counts the claimed restarts of e's session.
func (e *restartEnv) restartRows() (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE cause = 'restart' AND replaces_session_id = ?`, e.session).Scan(&n))
	return n
}

// fillGoal puts n live sessions beside e's on its target.
func (e *restartEnv) fillGoal(n int) {
	for range n {
		e.setLive(e.addSession(), true)
	}
}

// Two of the goal's three places are taken beside the restarted session's own:
// the replacement takes that one.
func TestRestart_WithTwoLiveSiblingsStarts(t *testing.T) {
	e := newRestartEnv(t)
	e.fillGoal(2)
	e.setLive(e.session, false)
	id, err := e.checkinRestart()
	require.NoError(t, err)
	assert.NotZero(t, id)
	assert.Equal(t, 1, e.restartRows())
}

// The owner's sessions fill the goal, or more than fill it: a restart takes no
// new place, so the stall watch's and the check-in's both start.
func TestRestart_AtAndAboveTheLimitStarts(t *testing.T) {
	for _, n := range []int{3, 4} {
		e := newRestartEnv(t)
		e.fillGoal(n)
		e.decide(e.stalledAfterThreePings())
		require.Len(t, e.placed(), 1, "the stall watch, %d live", n)

		e = newRestartEnv(t)
		e.fillGoal(n)
		e.setLive(e.session, false)
		require.NoError(t, e.checkinHeld())
		_, err := e.checkinRestart()
		require.NoError(t, err, "a check-in, %d live", n)
	}
}

// The stall watch and a check-in both ask to restart one session within a
// minute: whoever claims first starts it, the other starts nothing.
func TestRestart_StallWatchAndCheckinOneStart(t *testing.T) {
	const again = "it was restarted, or started by a restart, less than 10 minutes ago"
	t.Run("the stall watch first", func(t *testing.T) {
		e := newRestartEnv(t)
		e.decide(e.stalledAfterThreePings())
		require.Len(t, e.placed(), 1)
		require.EqualError(t, e.checkinHeld(), again)
		_, err := e.checkinRestart()
		require.EqualError(t, err, again)
		require.Len(t, e.placed(), 1)
		require.Equal(t, 1, e.restartRows())
	})
	t.Run("the stall watch stopped it", func(t *testing.T) {
		e := newRestartEnv(t)
		e.stalledAfterThreePings()
		e.markOwed()
		require.EqualError(t, e.checkinHeld(), "the stall watch is restarting it already")
		require.Zero(t, e.restartRows())
	})
	t.Run("the check-in first", func(t *testing.T) {
		e := newRestartEnv(t)
		at := e.stalledAfterThreePings()
		_, err := e.checkinRestart()
		require.NoError(t, err)
		e.decide(at)
		require.Len(t, e.placed(), 1, "one replacement")
		require.Empty(t, e.stopped(), "the stall watch stops nothing for a restart it cannot make")
		require.Equal(t, 1, e.restartRows())
	})
}

// The stall watch stopped the session and a check-in claimed its restart first:
// while that claim has no outcome the stall waits, and then goes by it.
func TestRestart_StallWaitsForTheCheckinsClaim(t *testing.T) {
	const failed = "The agent stalled and the restart failed: "
	for name, tc := range map[string]struct {
		settle func(e *restartEnv, claim int64)
		after  time.Duration
		parked string
	}{
		"it started": {after: 2 * time.Minute, settle: func(e *restartEnv, claim int64) {
			id := e.addSession()
			e.setLive(id, true)
			e.must(e.db.MarkWatchmanStartMade(context.Background(), claim, id, ""))
		}},
		"it failed": {after: 2 * time.Minute, parked: failed + "the replacement did not launch",
			settle: func(e *restartEnv, claim int64) { e.must(e.db.FailWatchmanStart(claim, 0)) }},
		"nobody settled it": {after: db.WatchmanStartInFlight + time.Minute, parked: failed + unconfirmedStart,
			settle: func(*restartEnv, int64) {}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRestartEnv(t)
			at := e.stalledAfterThreePings()
			var claim int64
			e.afterStop = func() {
				id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
					StartedAt: at.Add(StallAfter), Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
				e.must(err)
				require.True(t, ok)
				claim = id
			}
			at = e.decide(at)
			require.Len(t, e.stopped(), 1)
			e.check(at.Add(time.Minute))
			require.Zero(t, e.stallItemCount(), "the check-in's start is under way")
			require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery)

			tc.settle(e, claim)
			e.check(at.Add(tc.after))
			require.Empty(t, e.placed(), "the stall watch starts no second one")
			if tc.parked != "" {
				require.Equal(t, tc.parked, e.parkedReason())
				return
			}
			require.Zero(t, e.stallItemCount())
			require.NotEqual(t, stallRestarting, e.rowOf(e.session).LastDelivery)
			require.True(t, e.finished(e.session))
		})
	}
}

// A failed restart is retried after 10 minutes, not at once.
func TestRestart_CheckinFailedStartWaits(t *testing.T) {
	e := newRestartEnv(t)
	e.setLive(e.session, false)
	e.startErr = errors.New("host closed")
	_, err := e.checkinRestart()
	require.ErrorContains(t, err, "host closed")
	e.startErr = nil
	_, err = e.checkinRestart()
	require.Error(t, err)
	require.Len(t, e.placed(), 1)

	e.mu.Lock()
	e.stallEnv.now = e.stallEnv.now.Add(db.WatchmanRestartAgainAfter + time.Second)
	e.mu.Unlock()
	_, err = e.checkinRestart()
	require.NoError(t, err)
	require.Len(t, e.placed(), 2)
}

// The turn ends, or the owner takes the target back, before the claim: nothing
// is claimed or started.
func TestRestart_CheckinRefusedBeforeTheClaim(t *testing.T) {
	e := newRestartEnv(t)
	ended := errors.New("this check-in has ended")
	_, err := RestartForCheckin(context.Background(), e.twin.d, e.session, e.checkinPlace(), func() error { return ended })
	require.ErrorIs(t, err, ended)

	_, err = e.db.Exec(`DELETE FROM watchman_arming`)
	e.must(err)
	_, err = e.checkinRestart()
	require.Equal(t, CheckinRefusal("it is not handed to Watchman any more"), err)
	require.Empty(t, e.placed())
	require.Zero(t, e.restartRows())
}

// A check-in starts a leaf below the goal's limit.
func TestCheckinStart_StartsUnderIt(t *testing.T) {
	e := newDriveEnv(t)
	e.newSession(e.leaf("a", "todo"))
	e.newSession(e.leaf("b", "todo"))
	c := e.leaf("c", "todo")
	id, err := StartForCheckin(context.Background(), e.twin.d, e.wb, c, turnRuns)
	require.NoError(t, err)
	assert.NotZero(t, id)
	e.wantLeafStarts(c)
}

// At the limit it starts nothing, claims nothing and says how many run.
func TestCheckinStart_RefusedAtTheLimit(t *testing.T) {
	e := newDriveEnv(t)
	for _, name := range []string{"a", "b", "c"} {
		e.newSession(e.leaf(name, "todo"))
	}
	d := e.leaf("d", "todo")
	id, err := StartForCheckin(context.Background(), e.twin.d, e.wb, d, turnRuns)
	require.ErrorContains(t, err, "the goal already runs 3 sessions")
	assert.Zero(t, id)
	assert.Empty(t, e.starts())
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&n))
	assert.Zero(t, n)

	_, err = db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "4", e.now())
	e.must(err)
	_, err = StartForCheckin(context.Background(), e.twin.d, e.wb, d, turnRuns)
	require.NoError(t, err)
}

// Another start takes the last place between the check-in's look and its
// claim: the claim refuses, in the same words.
func TestCheckinStart_LastPlaceTakenMeanwhile(t *testing.T) {
	e := newDriveEnv(t)
	e.newSession(e.leaf("a", "todo"))
	e.newSession(e.leaf("b", "todo"))
	c, d := e.leaf("c", "todo"), e.leaf("d", "todo")
	taken := false
	e.twin.d.CheckAgent = func(context.Context, string) error {
		if !taken {
			taken = true
			e.newSession(d)
		}
		return nil
	}
	_, err := StartForCheckin(context.Background(), e.twin.d, e.wb, c, turnRuns)
	require.True(t, taken)
	require.ErrorContains(t, err, "the goal already runs 3 sessions")
	assert.Empty(t, e.starts())
}

// The drive and a check-in (another process) take one leaf at the same moment:
// whichever is second starts nothing.
func TestCheckinStart_DriveAndCheckinOneStart(t *testing.T) {
	for _, first := range []string{"check-in", "drive"} {
		t.Run(first+" first", func(t *testing.T) {
			e := newDriveEnv(t)
			l := e.leaf("l", "todo")
			checkin := func() error {
				_, err := StartForCheckin(context.Background(), e.twin.d, e.wb, l, turnRuns)
				return err
			}
			met := false
			e.onStart = func() { // the first one's claim is made, its session not yet
				if met {
					return
				}
				met = true
				if first == "drive" {
					assert.Error(t, checkin())
				} else {
					NewTwin(e.twin.d).Drive(context.Background(), nil)
				}
			}
			if first == "drive" {
				e.drive()
			} else {
				require.NoError(t, checkin())
			}
			require.True(t, met)
			e.wantLeafStarts(l)
		})
	}
}

// A check-in's failed start of a leaf counts with the drive's: the leaf waits
// out the retry rule for both and is the owner's at the third failure, while a
// sibling starts.
func TestCheckinStart_FailureCountsWithTheDrive(t *testing.T) {
	e := newDriveEnv(t)
	l, sibling := e.leaf("l", "todo"), e.leaf("sibling", "todo")
	tries := 0
	plain, placed := e.twin.d.StartSession, e.twin.d.StartSessionIn
	e.twin.d.StartSession = func(ctx context.Context, wb, target int64, brief string) (int64, error) {
		if target == l {
			tries++
			return 0, errors.New("host closed")
		}
		return plain(ctx, wb, target, brief)
	}
	e.twin.d.StartSessionIn = func(ctx context.Context, p StartPlace) (int64, error) {
		if p.TargetID == l {
			tries++
			return 0, errors.New("host closed")
		}
		return placed(ctx, p)
	}
	checkin := func() error {
		_, err := StartForCheckin(context.Background(), e.twin.d, e.wb, l, turnRuns)
		return err
	}
	require.Error(t, checkin())
	require.Equal(t, 1, tries)
	e.drive()
	require.Equal(t, 1, tries, "the drive waits out the check-in's failure")
	e.wantLeafStarts(sibling)

	e.advance(StartRetryAfter + time.Second)
	e.drive()
	require.Equal(t, 2, tries)
	require.ErrorContains(t, checkin(), "recent failure")
	require.Equal(t, 2, tries, "the check-in waits out the drive's failure")

	e.advance(StartRetryAfter + time.Second)
	require.Error(t, checkin())
	require.Equal(t, MaxAttempts, tries)
	e.advance(StartRetryAfter + time.Second)
	e.drive()
	require.Error(t, checkin())
	require.Equal(t, MaxAttempts, tries, "it is the owner's now")
}

// A check-in starts no task of a plan that waits for another, with no pass of
// the twin before it: the hold is judged at its own start.
func TestCheckinStart_PlanTaskWaitsForItsDependency(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	id, err := StartForCheckin(context.Background(), e.twin.d, e.wb, ids[1], turnRuns)
	require.ErrorContains(t, err, "waits for the plan's earlier tasks")
	var refused *tools.ValidationError
	require.ErrorAs(t, err, &refused)
	assert.Zero(t, id)
	assert.Empty(t, e.starts())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))

	_, err = StartForCheckin(context.Background(), e.twin.d, e.wb, ids[0], turnRuns)
	require.NoError(t, err)
	e.wantLeafStarts(ids[0])
}

// The check-in points a free target's intent at a plan task whose dependency
// is not finished, then starts it in the same turn.
func TestCheckinStart_IntentPointedAtAWaitingPlanTask(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	first, free := e.leaf("Part 1", "todo"), e.leaf("free", "todo")
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(1), first)
	e.twin.HoldPlanTasks(context.Background())
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(2), free)
	_, err := StartForCheckin(context.Background(), e.twin.d, e.wb, free, turnRuns)
	require.ErrorContains(t, err, "waits for the plan's earlier tasks")
	assert.Empty(t, e.starts())
	assert.Equal(t, heldOn(first), e.hold(free))
}

// The intent changes between the check-in's judgement and its claim: the
// claim compares it again and starts nothing.
func TestCheckinStart_IntentChangedBeforeTheClaim(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(1)
	e.twin.d.CheckAgent = func(context.Context, string) error {
		e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(2), ids[0])
		return nil
	}
	_, err := StartForCheckin(context.Background(), e.twin.d, e.wb, ids[0], turnRuns)
	require.Error(t, err)
	assert.Empty(t, e.starts())
}
