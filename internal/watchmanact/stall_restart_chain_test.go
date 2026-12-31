package watchmanact

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
)

// chainMember is a session an earlier restart put in the place of e.session,
// which stayed handed over for its open work.
func (e *restartEnv) chainMember() int64 {
	e.t.Helper()
	id := e.addSession()
	_, err := e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id, session_id, ok)
		VALUES (?, 'restart', ?, ?, ?, 1)`, e.target, stallT0.Add(-time.Hour).UTC().Format(time.RFC3339), e.session, id)
	e.must(err)
	return id
}

// claimFor is another writer's claim, made at at, to restart session id.
func (e *restartEnv) claimFor(id int64, at time.Time) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id) VALUES (?, 'restart', ?, ?)`,
		e.target, at.UTC().Format(time.RFC3339), id)
	e.must(err)
	claim, err := res.LastInsertId()
	e.must(err)
	return claim
}

func (e *restartEnv) dropClaim(claim int64) {
	e.must(e.db.DropWatchmanStart(context.Background(), claim))
}

// restarted is how many agents the stall watch started.
func (e *restartEnv) restarted() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.newSessions)
}

// The owner takes the session back while its replacement starts: the stall watch
// gives way before the agent, so the owner's own restart is the only one. Its
// claim holds the owner's back until it is dropped.
func TestStall_TakenBackWhileTheReplacementStarts(t *testing.T) {
	e := newRestartEnv(t)
	busy := false
	e.onStart = func() {
		e.disarmAll()
		var err error
		_, busy, err = e.db.ClaimWatchmanOwnerRestart(context.Background(), e.session, e.target, e.clock())
		e.must(err)
	}
	at := e.decide(e.stalledAfterThreePings())
	require.Equal(t, []int64{e.session}, e.stopped())
	require.Len(t, e.placed(), 1)
	require.True(t, busy, "a yes meanwhile waits for the start under way")
	require.Zero(t, e.restarted(), "no agent for a session taken back")
	require.Zero(t, e.startRows(), "no try is counted and the owner's restart is free")
	e.onStart = nil
	_, busy, err := e.db.ClaimWatchmanOwnerRestart(context.Background(), e.session, e.target, at)
	e.must(err)
	require.False(t, busy)
	for i := range 2 {
		e.check(at.Add(time.Duration(i+1) * time.Minute))
	}
	require.Zero(t, e.restarted())
	require.Zero(t, e.stallItemCount(), "and no card on it")
}

// While another session of the chain is being restarted the stall watch stops
// nothing; once that start is over it decides again.
func TestStall_ChainRestartUnderWayStopsNothing(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	claim := e.claimFor(e.chainMember(), at)
	at = e.decide(at)
	require.Empty(t, e.stopped())
	require.Zero(t, e.stallItemCount(), "nothing is settled")
	e.dropClaim(claim)
	e.check(at.Add(time.Minute))
	require.Equal(t, []int64{e.session}, e.stopped())
	require.Equal(t, 1, e.restarted())
}

// Another session of the chain runs: the stalled one is not stopped, the owner
// gets the card.
func TestStall_ChainMemberRunsParksWithoutStop(t *testing.T) {
	e := newRestartEnv(t)
	e.setLive(e.chainMember(), true)
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Equal(t, StallReason, e.parkedReason())
}

// An owed restart waits for the start of another session of its chain, over a
// daemon restart too, and parks once that session runs: one agent in the
// worktree, never two.
func TestStall_OwedRestartGivesWayToItsChain(t *testing.T) {
	for name, ran := range map[string]bool{"that start runs": true, "that start came to nothing": false} {
		t.Run(name, func(t *testing.T) {
			e := newRestartEnv(t)
			member := e.chainMember()
			at := e.stalledAfterThreePings()
			e.markOwed()
			e.setLive(e.session, false)
			claim := e.claimFor(member, at)
			for i := range 2 {
				e.twin = e.newTwin()
				e.wire()
				e.check(at.Add(time.Duration(i) * time.Minute))
				require.Empty(t, e.placed())
				require.Zero(t, e.stallItemCount())
				require.Equal(t, stallRestarting, e.row().LastDelivery, "the restart stays owed")
			}
			if ran {
				next := e.addSession()
				e.must(e.db.MarkWatchmanStartMade(context.Background(), claim, next, ""))
				e.setLive(next, true)
				e.check(at.Add(2 * time.Minute))
				require.Empty(t, e.placed())
				require.Equal(t, "The agent stalled and the restart failed: another session of its chain of restarts runs", e.parkedReason())
				return
			}
			e.dropClaim(claim)
			e.check(at.Add(2 * time.Minute))
			require.Equal(t, 1, e.restarted())
			require.Zero(t, e.stallItemCount())
		})
	}
}

// What begins between the claim and the agent wins: the stall watch gives way at
// its last look, spends no try, and the next tick settles what it owes.
func TestStall_LastLookBeforeTheReplacement(t *testing.T) {
	for name, begin := range map[string]func(e *restartEnv, member int64) (end func()){
		"another of its chain is being restarted": func(e *restartEnv, member int64) func() {
			claim := e.claimFor(member, e.clock())
			return func() { e.dropClaim(claim) }
		},
		"another of its chain runs": func(e *restartEnv, member int64) func() {
			e.setLive(member, true)
			return func() { e.setLive(member, false) }
		},
		"the session runs again": func(e *restartEnv, _ int64) func() {
			e.setLive(e.session, true)
			return func() { e.setLive(e.session, false) }
		},
		"the session host cannot be read": func(e *restartEnv, _ int64) func() {
			set := func(err error) {
				e.port.mu.Lock()
				defer e.port.mu.Unlock()
				e.port.liveErr = err
			}
			set(errors.New("host down"))
			return func() { set(nil) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRestartEnv(t)
			member := e.chainMember()
			var end func()
			e.onStart = func() { end = begin(e, member) }
			at := e.decide(e.stalledAfterThreePings())
			require.Len(t, e.placed(), 1)
			require.Zero(t, e.restarted(), "no second agent")
			var mine int
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE replaces_session_id = ? AND session_id <> ?`, e.session, member).Scan(&mine))
			require.Zero(t, mine, "its claim goes with it")
			var unused int
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE agent_error <> ''`).Scan(&unused))
			require.Zero(t, unused, "so does the session that never ran")
			require.Zero(t, e.stallItemCount())
			require.Equal(t, stallRestarting, e.row().LastDelivery, "the restart stays owed")
			e.onStart = nil
			end()
			e.check(at.Add(time.Minute))
			require.Equal(t, 1, e.restarted())
			require.Zero(t, e.stallItemCount())
		})
	}
}

// The daemon dies between the claim and the agent, and the owner takes the
// session back: the dead claim, which names its session, holds the owner's
// restart for db.WatchmanStartInFlight and no longer; nothing starts by itself.
func TestStall_DaemonDiesBeforeTheAgentThenATakeBack(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	e.setLive(e.session, false)
	_, err := e.db.Exec(`UPDATE watchman_starts SET session_id = ? WHERE id = ?`, e.addSession(), e.claimFor(e.session, at))
	e.must(err)
	e.disarmAll()
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Empty(t, e.placed())
	_, busy, err := e.db.ClaimWatchmanOwnerRestart(context.Background(), e.session, e.target, at.Add(db.WatchmanStartInFlight-time.Second))
	e.must(err)
	require.True(t, busy)
	_, busy, err = e.db.ClaimWatchmanOwnerRestart(context.Background(), e.session, e.target, at.Add(db.WatchmanStartInFlight))
	e.must(err)
	require.False(t, busy)
}

// The owner's restart was handed the session's work: no restart is owed any
// more, though the session keeps its arming for its open work, and the stall
// watch of this daemon or the next starts no second one.
func TestStall_HandedOverRestartIsNotOwed(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	e.setLive(e.session, false)
	_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'merge', 'round', 1, 'queued', ?)`, e.wb, e.session, at.UTC().Format(time.RFC3339))
	e.must(err)
	next := e.addSession()
	claim := e.claimFor(e.session, at)
	kept, err := e.db.HandOverCheckinRestart(e.session, next)
	e.must(err)
	require.True(t, kept)
	e.must(e.db.FailWatchmanStart(claim, next)) // its agent did not start
	e.check(at)
	e.twin = e.newTwin()
	e.wire()
	e.check(at.Add(time.Minute))
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount(), "nor is the owner told that it failed")
}

// A Take back, or a hand-over that ends the owed restart, while the last look
// asks the session host: no agent starts, and the claim goes with its session.
func TestStall_TakenBackWhileTheLastLookAsksTheHost(t *testing.T) {
	for name, change := range map[string]func(e *restartEnv){
		"taken back": (*restartEnv).disarmAll,
		"no longer owed": func(e *restartEnv) {
			st := e.row()
			st.LastDelivery = ""
			e.must(e.db.UpsertWatchmanStall(*st))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRestartEnv(t)
			member := e.chainMember()
			at := e.stalledAfterThreePings()
			live := e.twin.d.Live
			e.onStart = func() {
				e.twin.d.Live = func(ctx context.Context, id int64) (askanswer.LiveRun, bool, error) {
					if id == member { // the last one the look asks about
						change(e)
					}
					return live(ctx, id)
				}
			}
			at = e.decide(at)
			require.Len(t, e.placed(), 1)
			require.Zero(t, e.restarted(), "no agent")
			var claims, sessions int
			e.must(e.db.QueryRow(`SELECT (SELECT COUNT(*) FROM watchman_starts WHERE replaces_session_id = ? AND session_id <> ?),
				(SELECT COUNT(*) FROM terminal_sessions)`, e.session, member).Scan(&claims, &sessions))
			require.Zero(t, claims)
			require.Equal(t, 2, sessions)
			require.Zero(t, e.stallItemCount())
			e.onStart = nil
			e.twin.d.Live = live
			e.check(at.Add(time.Minute))
			require.Zero(t, e.restarted(), "nor on the next tick")
		})
	}
}
