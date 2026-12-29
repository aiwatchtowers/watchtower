package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One session is restarted once in WatchmanRestartAgainAfter, by any writer;
// a sibling's restart is not held by it.
func TestClaim_ASessionIsRestartedOnceIn10Min(t *testing.T) {
	a := newArmedTree(t)
	s, sibling := driveSession(t, a.d, a.wb, a.l1), driveSession(t, a.d, a.wb, a.l1)
	restart := WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: s}
	since := a.now.Add(-WatchmanRestartAgainAfter)
	again, err := a.d.WatchmanRestartedSince(context.Background(), s, since)
	require.NoError(t, err)
	require.False(t, again)
	require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, restart))

	again, err = a.d.WatchmanRestartedSince(context.Background(), s, since)
	require.NoError(t, err)
	assert.True(t, again)
	restart.StartedAt = a.now.Add(WatchmanRestartAgainAfter - time.Second)
	assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, restart))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: sibling}))
	restart.StartedAt = a.now.Add(WatchmanRestartAgainAfter)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, restart))
}

// The session a restart started is not restarted within WatchmanRestartAgainAfter
// of that restart's claim; one that failed to start, or whose outcome nobody
// recorded, is.
func TestClaim_AReplacementIsNotRestartedWithin10Min(t *testing.T) {
	for name, tc := range map[string]struct {
		settle func(d *DB, claim, session int64) error
		want   WatchmanClaim
	}{
		"it started": {func(d *DB, claim, session int64) error {
			return d.MarkWatchmanStartMade(context.Background(), claim, session, "")
		}, WatchmanClaimTaken},
		"it failed": {func(d *DB, claim, session int64) error {
			return d.FailWatchmanStart(claim, session)
		}, WatchmanClaimMade},
		"no outcome": {func(d *DB, claim, session int64) error {
			_, err := d.Exec(`UPDATE watchman_starts SET session_id = ? WHERE id = ?`, session, claim)
			return err
		}, WatchmanClaimMade},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArmedTree(t)
			old, next := driveSession(t, a.d, a.wb, a.l1), driveSession(t, a.d, a.wb, a.l1)
			id, res, err := a.d.ClaimWatchmanStartArmed(context.Background(), WatchmanStart{TargetID: a.l1, RootID: a.r,
				Cause: WatchmanStartRestart, Replacing: old, StartedAt: a.now}, 30, a.since)
			require.NoError(t, err)
			require.Equal(t, WatchmanClaimMade, res)
			require.NoError(t, tc.settle(a.d, id, next))

			again, err := a.d.WatchmanRestartedSince(context.Background(), next, a.now.Add(-time.Second))
			require.NoError(t, err)
			assert.Equal(t, tc.want == WatchmanClaimTaken, again)
			restart := WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: next}
			restart.StartedAt = a.now.Add(WatchmanRestartAgainAfter - time.Second)
			assert.Equal(t, tc.want, a.limitClaim(t, a.d, restart))
			restart.StartedAt = a.now.Add(2 * WatchmanRestartAgainAfter)
			assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, restart), "10 minutes later")
		})
	}
}

// AskHold refuses a restart whose target its plan holds, or whose goal a plugin
// stop does; the stall watch's restart, without it, is not asked.
func TestClaim_AskHold(t *testing.T) {
	claim := func(d *DB, root, target, session int64, at time.Time, ask bool) WatchmanClaim {
		t.Helper()
		_, res, err := d.ClaimWatchmanStartArmed(context.Background(), WatchmanStart{TargetID: target, RootID: root, DriveRoot: root,
			Cause: WatchmanStartRestart, Replacing: session, AskHold: ask, StartedAt: at}, 30, at.Add(-24*time.Hour))
		require.NoError(t, err)
		return res
	}
	held := func(d *DB, root, target int64) bool {
		t.Helper()
		h, err := d.WatchmanStartHeld(context.Background(), root, target)
		require.NoError(t, err)
		return h
	}
	t.Run("the plan", func(t *testing.T) {
		a := newArmedTree(t)
		s := driveSession(t, a.d, a.wb, a.l1)
		require.False(t, held(a.d, a.r, a.l1))
		for _, q := range []string{`UPDATE targets SET status = 'blocked', blocked_who = 'task' WHERE id = ?`, `UPDATE targets SET blocked_by_plan = 1 WHERE id = ?`} {
			_, err := a.d.Exec(q, a.l1)
			require.NoError(t, err)
		}
		assert.True(t, held(a.d, a.r, a.l1))
		assert.False(t, held(a.d, a.r, a.l2), "a sibling is not held")
		assert.Equal(t, WatchmanClaimHeld, claim(a.d, a.r, a.l1, s, a.now, true))
		assert.Equal(t, WatchmanClaimMade, claim(a.d, a.r, a.l1, s, a.now, false))
	})
	t.Run("the plan, on a board with no Blocked column", func(t *testing.T) {
		a := newArmedTree(t)
		s := driveSession(t, a.d, a.wb, a.l1)
		_, err := a.d.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, a.l1)
		require.NoError(t, err)
		_, err = a.d.Exec(`UPDATE targets SET blocked_who = 'task', blocked_by_plan = 1 WHERE id = ?`, a.l1)
		require.NoError(t, err)
		assert.True(t, held(a.d, a.r, a.l1))
		assert.Equal(t, WatchmanClaimHeld, claim(a.d, a.r, a.l1, s, a.now, true))
	})
	t.Run("a plugin stop", func(t *testing.T) {
		s := newDriveStop(t, PluginSilentStop)
		at := s.at.Add(time.Minute)
		assert.True(t, held(s.d, s.root, s.leaf))
		assert.Equal(t, WatchmanClaimHeld, claim(s.d, s.root, s.leaf, s.session, at, true))
		assert.Equal(t, WatchmanClaimMade, claim(s.d, s.root, s.leaf, s.session, at, false))
	})
}

// The chain of replacements: finished ones stay in it, a row being deleted and
// a claim with no session do not.
func TestWatchmanRestartChain(t *testing.T) {
	a := newArmedTree(t)
	ids := make([]int64, 5)
	for i := range ids {
		ids[i] = driveSession(t, a.d, a.wb, a.l1)
	}
	first, second, third, other, deleting := ids[0], ids[1], ids[2], ids[3], ids[4]
	for _, c := range [][2]int64{{first, second}, {second, third}, {other, first}, {first, deleting}, {first, 0}} {
		_, err := a.d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id, session_id) VALUES (?, 'restart', ?, ?, ?)`,
			a.l1, wmTime(a.now), c[0], c[1])
		require.NoError(t, err)
	}
	_, err := a.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, wmTime(a.now), second)
	require.NoError(t, err)
	_, err = a.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, wmTime(a.now), deleting)
	require.NoError(t, err)
	got, err := WatchmanReplacementsIn(context.Background(), a.d, first)
	require.NoError(t, err)
	assert.Equal(t, []int64{second, third}, got)
	got, err = WatchmanReplacementsIn(context.Background(), a.d, third)
	require.NoError(t, err)
	assert.Empty(t, got)
	got, err = WatchmanRestartChainIn(context.Background(), a.d, third)
	require.NoError(t, err)
	assert.Equal(t, []int64{first, second, other}, got, "the whole chain, from its end")
	got, err = WatchmanRestartChainIn(context.Background(), a.d, driveSession(t, a.d, a.wb, a.l1))
	require.NoError(t, err)
	assert.Empty(t, got, "never restarted")
}

// The outcome and the age of a claim come from one read, so a caller cannot
// see an outcome of one moment with the age of another.
func TestWatchmanRestartClaim_InFlight(t *testing.T) {
	a := newArmedTree(t)
	old, next := driveSession(t, a.d, a.wb, a.l1), driveSession(t, a.d, a.wb, a.l1)
	require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, Cause: WatchmanStartRestart, Replacing: old, StartedAt: a.now}))
	read := func() *WatchmanRestartClaim {
		c, err := a.d.WatchmanRestartClaimFor(old, a.now)
		require.NoError(t, err)
		require.NotNil(t, c)
		return c
	}
	c := read()
	assert.True(t, c.StartedAt.Equal(a.now.Truncate(time.Second)), c.StartedAt)
	assert.True(t, c.InFlight(c.StartedAt.Add(WatchmanStartInFlight-time.Second)))
	assert.False(t, c.InFlight(c.StartedAt.Add(WatchmanStartInFlight)), "its process died")
	require.NoError(t, a.d.MarkWatchmanStartMade(context.Background(), c.ID, next, ""))
	assert.False(t, read().InFlight(a.now), "it has an outcome")
}

// The reads behind the guard's list stop with their caller's context.
func TestWatchmanSidecarReadsUnderAContext(t *testing.T) {
	d := OpenTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.ListWatchmanArmingContext(ctx)
	assert.ErrorIs(t, err, context.Canceled)
	_, err = d.WatchmanArmedSessionsContext(ctx)
	assert.ErrorIs(t, err, context.Canceled)
	_, err = d.WatchmanExtraLimitsContext(ctx)
	assert.ErrorIs(t, err, context.Canceled)
}
