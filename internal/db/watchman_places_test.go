package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// link links claim to session as the start's insert does.
func (a *armedTree) link(t *testing.T, claim, session int64) {
	t.Helper()
	ctx := WithWatchmanStartClaim(context.Background(), claim)
	tx, err := a.d.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, LinkWatchmanStartTx(ctx, tx, session))
	require.NoError(t, tx.Commit())
}

// owe marks session's restart as owed; "" settles it.
func (a *armedTree) owe(t *testing.T, session int64, marker string) {
	t.Helper()
	require.NoError(t, a.d.UpsertWatchmanStall(WatchmanStallRow{SessionID: session, StoppedAt: a.now, LastDelivery: marker}))
}

// fixSession is what a fix for item on a.l1 reads of session.
func (a *armedTree) fixSession(t *testing.T, item, session int64) WatchmanFixSession {
	t.Helper()
	all, err := a.d.WatchmanFixSessions(context.Background(), a.l1, item, a.now)
	require.NoError(t, err)
	for _, s := range all {
		if s.ID == session {
			return s
		}
	}
	require.Failf(t, "not read", "session %d", session)
	return WatchmanFixSession{}
}

// A restart in flight takes one place at every step of it: the stopped
// session, the replacement's claim and the replacement's row are one.
func TestClaim_ARestartInFlightTakesOnePlace(t *testing.T) {
	a := newArmedTree(t)
	old := driveSession(t, a.d, a.wb, a.l1)
	room := func(step string, gone ...int64) {
		t.Helper()
		for limit, want := range map[string]bool{"1": false, "2": true} {
			a.parallel(t, limit)
			got, err := a.d.WatchmanStartRoom(context.Background(),
				WatchmanStart{TargetID: a.l2, RootID: a.r, Cause: WatchmanStartFix, StartedAt: a.now, Gone: gone})
			require.NoError(t, err)
			assert.Equal(t, want, got, "%s, limit %s", step, limit)
		}
	}
	a.owe(t, old, WatchmanStallRestarting)
	room("marked, still running")
	room("stopped", old)

	claim, res, err := a.d.ClaimWatchmanStartArmed(context.Background(), WatchmanStart{TargetID: a.l1, RootID: a.r,
		Cause: WatchmanStartRestart, Replacing: old, StartedAt: a.now}, 30, a.since)
	require.NoError(t, err)
	require.Equal(t, WatchmanClaimMade, res)
	room("claimed", old)

	replacement := driveSession(t, a.d, a.wb, a.l1)
	a.startedAt(t, replacement, 0)
	a.link(t, claim, replacement)
	room("its row is there", old, replacement)
	room("it runs", old)

	a.owe(t, old, "")
	_, err = a.d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T12:00:00Z' WHERE id = ?`, old)
	require.NoError(t, err)
	require.NoError(t, a.d.MarkWatchmanStartMade(context.Background(), claim, replacement, ""))
	room("settled")
}

// A start under way takes one place too: its claim until the row is there,
// then the row.
func TestClaim_ALinkedClaimIsItsRow(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "2")
	claim, res := a.claim(t, a.l1, a.r)
	require.Equal(t, WatchmanClaimMade, res)
	launched := driveSession(t, a.d, a.wb, a.l1)
	a.startedAt(t, launched, 0)
	a.link(t, claim, launched)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2, Gone: []int64{launched}}), "one place is free")
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l2, Gone: []int64{launched}}))
}

// The link says nothing about the outcome, and never touches a settled claim.
func TestLinkWatchmanStartTx_OnlyAnOpenClaim(t *testing.T) {
	a := newArmedTree(t)
	read := func(id int64) (sid, ok, failed int64) {
		t.Helper()
		require.NoError(t, a.d.QueryRow(`SELECT session_id, ok, failed FROM watchman_starts WHERE id = ?`, id).Scan(&sid, &ok, &failed))
		return sid, ok, failed
	}
	open, _ := a.claim(t, a.l1, a.r)
	a.link(t, open, 41)
	sid, ok, failed := read(open)
	assert.Equal(t, []int64{41, 0, 0}, []int64{sid, ok, failed})

	settled, _ := a.claim(t, a.l1, a.r)
	require.NoError(t, a.d.FailWatchmanStart(settled, 0))
	a.link(t, settled, 42)
	sid, _, failed = read(settled)
	assert.Equal(t, []int64{0, 1}, []int64{sid, failed})

	made, _ := a.claim(t, a.l1, a.r)
	require.NoError(t, a.d.MarkWatchmanStartMade(context.Background(), made, 43, ""))
	a.link(t, made, 44)
	sid, ok, _ = read(made)
	assert.Equal(t, []int64{43, 1}, []int64{sid, ok})
}

// The owner's own start that failed to launch has no claim to say so; its row
// does. It holds neither a place nor a checkout.
func TestClaim_AnOwnersFailedLaunchHoldsNothing(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	owners := driveSession(t, a.d, a.wb, a.l1)
	a.startedAt(t, owners, 0)
	start := WatchmanStart{TargetID: a.l2, Gone: []int64{owners}}
	require.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, start), "being launched")
	require.True(t, a.fixSession(t, 7, owners).Launching)

	require.NoError(t, a.d.setLaunchError(context.Background(), owners, "no such binary", a.now, false, ""))
	assert.False(t, a.fixSession(t, 7, owners).Launching)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, start))
}

// Only the session a fix claim of the item made is the item's own start: a
// later session on the same target is not.
func TestWatchmanFixSessions_OwnStartIsTheLinkedOne(t *testing.T) {
	a := newArmedTree(t)
	const item = 7
	claim, res, err := a.d.ClaimWatchmanStartArmed(context.Background(), WatchmanStart{TargetID: a.l1, RootID: a.r,
		Cause: WatchmanStartFix, ItemID: item, StartedAt: a.now}, 30, a.since)
	require.NoError(t, err)
	require.Equal(t, WatchmanClaimMade, res)
	later := driveSession(t, a.d, a.wb, a.l1)
	a.startedAt(t, later, -time.Second)
	assert.False(t, a.fixSession(t, item, later).OwnStart, "the claim made no session")

	own := driveSession(t, a.d, a.wb, a.l1)
	a.link(t, claim, own)
	assert.True(t, a.fixSession(t, item, own).OwnStart)
	assert.False(t, a.fixSession(t, item, later).OwnStart)
	assert.False(t, a.fixSession(t, item+1, own).OwnStart, "another item's")
	require.NoError(t, a.d.MarkWatchmanStartMade(context.Background(), claim, own, ""))
	assert.False(t, a.fixSession(t, item, own).OwnStart, "its outcome is known")
}

// The agent's directory counts only when the current run reported it.
func TestWatchmanFixSessions_AgentCwdOfTheCurrentRun(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	began, before, after := AgentStateStamp(a.now), AgentStateStamp(a.now.Add(-time.Minute)), AgentStateStamp(a.now.Add(time.Minute))
	for _, c := range []struct {
		name      string
		at, turns any
		want      string
	}{
		{"reported by this run", after, `{"since":"` + began + `"}`, "/tmp/acme-wt"},
		{"at its very start", began, `{"since":"` + began + `"}`, "/tmp/acme-wt"},
		{"left by an earlier run", before, `{"since":"` + began + `"}`, ""},
		{"stamp cleared by a new run", nil, `{"since":"` + began + `"}`, ""},
		{"no run mark", after, nil, ""},
		{"unreadable run mark", after, `{`, ""},
		{"malformed stamp", "yesterday", `{"since":"` + began + `"}`, ""},
		{"malformed run mark", after, `{"since":"0"}`, ""},
	} {
		_, err := a.d.Exec(`UPDATE terminal_sessions SET agent_cwd = '/tmp/acme-wt', agent_cwd_at = ?, agent_turns = ? WHERE id = ?`, c.at, c.turns, s)
		require.NoError(t, err)
		assert.Equal(t, c.want, a.fixSession(t, 7, s).AgentCwd, c.name)
	}
}

// An owed restart is reported with the directory its replacement starts in,
// while Watchman still has the session.
func TestWatchmanFixSessions_OwedRestart(t *testing.T) {
	a := newArmedTree(t)
	s, left := driveSession(t, a.d, a.wb, a.l1), driveSession(t, a.d, a.wb, a.other)
	_, err := a.d.Exec(`UPDATE terminal_sessions SET agent_cwd = '/tmp/acme-wt'`)
	require.NoError(t, err)
	assert.False(t, a.fixSession(t, 7, s).Restarting)
	a.owe(t, s, WatchmanStallRestarting)
	a.owe(t, left, WatchmanStallRestarting)
	got := a.fixSession(t, 7, s)
	assert.True(t, got.Restarting)
	assert.Equal(t, "/tmp/acme-wt", got.AgentCwd)
	got = a.fixSession(t, 7, left)
	assert.False(t, got.Restarting, "not Watchman's: no restart is coming")
	assert.Empty(t, got.AgentCwd)
	a.owe(t, s, "")
	assert.False(t, a.fixSession(t, 7, s).Restarting)
}

// The row of the drive's own start is refused when another session took the
// target after the claim. A leaf's claim saw nobody there, so any session that
// holds it counts; on an armed target only a main session bound since the
// claim does, or an old one would refuse the umbrella's session for ever.
func TestLinkWatchmanStartTx_RefusesATargetTakenSince(t *testing.T) {
	for name, c := range map[string]struct {
		root    bool // the armed target, else a leaf
		cause   string
		item    int64
		group   bool   // the target is a leaf of a group, which the other session takes
		nested  bool   // the group is armed itself, under the goal
		other   string // the other session's row, set over the defaults
		refused bool
	}{
		"nobody else":                       {cause: WatchmanStartDrive},
		"the owner's on the leaf":           {cause: WatchmanStartDrive, other: `kind = 'claude'`, refused: true},
		"rebound to the leaf, an older row": {cause: WatchmanStartDrive, other: `created_at = '2026-11-01T00:00:00Z'`, refused: true},
		"finished":                          {cause: WatchmanStartDrive, other: `finished_at = '2026-12-01T12:00:00Z'`},
		"a shell":                           {cause: WatchmanStartDrive, other: `kind = 'shell'`},
		"a fix":                             {cause: WatchmanStartFix, other: `kind = 'claude'`},
		"a hand-over's next session":        {cause: WatchmanStartDrive, item: 7, other: `kind = 'claude'`},
		"the owner's on the group":          {cause: WatchmanStartDrive, group: true, other: `kind = 'claude'`, refused: true},
		"the owner's on an armed group":     {cause: WatchmanStartDrive, group: true, nested: true, other: `kind = 'claude'`, refused: true},
		"finished on the group":             {cause: WatchmanStartDrive, group: true, other: `finished_at = '2026-12-01T12:00:00Z'`},
		"a fix under the group":             {cause: WatchmanStartFix, group: true, other: `kind = 'claude'`},
		"the goal, taken since":             {root: true, cause: WatchmanStartDrive, other: `created_at = '2026-12-01T12:00:01Z'`, refused: true},
		"the goal, bound since":             {root: true, cause: WatchmanStartDrive, other: `created_at = '2026-11-01T00:00:00Z', target_bound_at = '2026-12-01T12:00:01.5Z'`, refused: true},
		"the goal, an old session":          {root: true, cause: WatchmanStartDrive, other: `created_at = '2026-11-01T00:00:00Z'`},
		"the goal, a helper of its session": {root: true, cause: WatchmanStartDrive, other: `created_at = '2026-12-01T12:00:01Z', parent_session_id = (SELECT MIN(id) FROM terminal_sessions)`},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArmedTree(t)
			target := a.l1
			if c.root {
				target = a.r
			}
			on := target
			if c.group {
				on = a.l1
				target = SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.l1), "leaf of the group")
			}
			if c.nested {
				a.arm(t, a.l1)
			}
			session := func(on int64) int64 {
				id := newTestSession(t, a.d, a.wb)
				_, err := a.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, on, id)
				require.NoError(t, err)
				return id
			}
			session(a.other)
			res, err := a.d.Exec(`INSERT INTO watchman_starts (target_id, cause, item_id, started_at) VALUES (?, ?, ?, ?)`, target, c.cause, c.item, wmTime(a.now))
			require.NoError(t, err)
			claim, err := res.LastInsertId()
			require.NoError(t, err)
			if c.other != "" {
				_, err := a.d.Exec(`UPDATE terminal_sessions SET `+c.other+` WHERE id = ?`, session(on))
				require.NoError(t, err)
			}
			mine := session(target)
			ctx := WithWatchmanStartClaim(context.Background(), claim)
			err = a.d.WithTx(func(tx *sql.Tx) error { return LinkWatchmanStartTx(ctx, tx, mine) })
			if c.refused {
				require.ErrorIs(t, err, ErrWatchmanStartMoved)
				return
			}
			require.NoError(t, err)
		})
	}
}

// A helper's next session is refused by a sub-session on its target: the
// caller's word that its run is gone frees the target, but not for a row the
// caller did not see, one launched a moment ago or one owed a restart. The
// umbrella's session (no SessionID) does not ask.
func TestClaim_AHelpersStartWaitsForASubSession(t *testing.T) {
	for name, c := range map[string]struct {
		set      string // the sub-session's row, set over an old unfinished one
		gone     bool   // the caller saw it with no live run
		owed     bool   // its restart is owed
		itself   bool   // it is the helper
		umbrella bool
		want     WatchmanClaim
	}{
		"live, or not seen by the look": {want: WatchmanClaimAtLimit},
		"its run is gone":               {gone: true, want: WatchmanClaimMade},
		"launched a moment ago":         {gone: true, set: `created_at = '2026-12-01T11:59:59Z'`, want: WatchmanClaimAtLimit},
		"its restart is owed":           {gone: true, owed: true, want: WatchmanClaimAtLimit},
		"finished":                      {set: `finished_at = '2026-12-01T11:00:00Z'`, want: WatchmanClaimMade},
		"being deleted":                 {set: `delete_requested_at = '2026-12-01T11:00:00Z'`, want: WatchmanClaimMade},
		"on another target":             {set: `target_id = (SELECT MAX(id) FROM targets)`, want: WatchmanClaimMade},
		"the helper itself":             {itself: true, want: WatchmanClaimMade},
		"the umbrella's session":        {umbrella: true, want: WatchmanClaimMade},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArmedTree(t)
			sub := driveSession(t, a.d, a.wb, a.l1)
			_, err := a.d.Exec(`UPDATE terminal_sessions SET created_at = '2026-11-01T00:00:00Z', parent_session_id = ? WHERE id = ?`,
				driveSession(t, a.d, a.wb, a.other), sub)
			require.NoError(t, err)
			SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.r), "the last one")
			if c.set != "" {
				_, err := a.d.Exec(`UPDATE terminal_sessions SET `+c.set+` WHERE id = ?`, sub)
				require.NoError(t, err)
			}
			if c.owed {
				require.NoError(t, a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: sub, ArmedAt: a.now, ArmedBy: "cli"}))
				a.owe(t, sub, WatchmanStallRestarting)
			}
			s := WatchmanStart{TargetID: a.l1, RootID: a.r, Cause: WatchmanStartDrive, StartedAt: a.now, Alone: true, SessionID: sub + 1000}
			switch {
			case c.itself:
				s.SessionID = sub
			case c.umbrella:
				s.SessionID = 0
			}
			ctx := context.Background()
			if c.gone {
				ctx = WithWatchmanGoneSubSessions(ctx, []int64{sub})
			}
			_, res, err := a.d.ClaimWatchmanStartArmed(ctx, s, 30, a.since)
			require.NoError(t, err)
			assert.Equal(t, c.want, res)
		})
	}
}
