package watchmanact

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// restartEnv is a stallEnv whose target is armed and whose twin can stop and
// start sessions: the fake stop takes a session off the host, the fake start
// adds a live session on the target.
type restartEnv struct {
	*stallEnv
	stops, starts []int64
	stopErr       error
	startErr      error
	briefs        []string
	feedLines     []string
	feedErr       error
	afterStop     func()
	newSessions   []int64
}

func newRestartEnv(t *testing.T) *restartEnv {
	t.Helper()
	e := &restartEnv{stallEnv: newStallEnv(t)}
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: stallT0.Add(-2 * time.Hour), ArmedBy: "cli"}))
	e.wire()
	return e
}

// wire gives e's current twin the stop and start fakes (a rebuilt twin needs it again).
func (e *restartEnv) wire() {
	d := &e.twin.d
	d.Run = func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "branch" {
			return []byte("wt/export\n"), nil
		}
		return nil, errors.New("unexpected command")
	}
	d.Feed = func(context.Context, int64, int) ([]string, error) { return e.feedLines, e.feedErr }
	d.StopSession = func(_ context.Context, id int64) error {
		e.stops = append(e.stops, id)
		if e.stopErr != nil {
			return e.stopErr
		}
		e.port.mu.Lock()
		e.port.live[id] = false
		e.port.mu.Unlock()
		if e.afterStop != nil {
			e.afterStop()
		}
		return nil
	}
	d.StartSession = func(_ context.Context, wb, target int64, brief string) (int64, error) {
		e.briefs = append(e.briefs, brief)
		if e.startErr != nil {
			return 0, e.startErr
		}
		res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
			VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid2', ?)`, wb, target)
		e.must(err)
		id, _ := res.LastInsertId()
		e.port.mu.Lock()
		e.port.live[id] = true
		e.port.mu.Unlock()
		e.starts = append(e.starts, id)
		e.newSessions = append(e.newSessions, id)
		return id, nil
	}
	d.LiveForTarget = func(_ context.Context, target, except int64) (int64, bool, error) {
		e.port.mu.Lock()
		defer e.port.mu.Unlock()
		for id, live := range e.port.live {
			if live && id != except {
				return id, true, nil
			}
		}
		return 0, false, nil
	}
}

// stalledAfterThreePings drives the first session through three pings and
// returns the time its next check (the decision) is due: the stop after the
// third ping.
func (e *restartEnv) stalledAfterThreePings() time.Time {
	at := stallT0
	for i := 0; i < StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Second))
	}
	require.Len(e.t, e.port.delivered(), StallMaxPings)
	return at.Add(time.Second)
}

// decide stops the agent at `at` and runs the check that decides.
func (e *restartEnv) decide(at time.Time) time.Time {
	e.stop(at)
	e.check(at.Add(StallAfter))
	return at.Add(StallAfter)
}

// cycleFor is pingCycle for session id.
func (e *restartEnv) cycleFor(id int64, at time.Time) time.Time {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?, agent_background = NULL,
		agent_background_at = NULL, agent_background_shells = NULL WHERE id = ?`, db.AgentStateStamp(at), id)
	e.must(err)
	e.check(at.Add(StallAfter))
	return at.Add(StallAfter)
}

func (e *restartEnv) rowOf(id int64) *db.WatchmanStallRow {
	e.t.Helper()
	st, err := e.db.WatchmanStall(id)
	e.must(err)
	return st
}

func (e *restartEnv) parkedReason() string {
	e.t.Helper()
	items := e.stallItems()
	require.Len(e.t, items, 1)
	return items[0].ParkReason
}

func TestStall_RestartsOnceThenParks(t *testing.T) {
	e := newRestartEnv(t)
	e.feedLines = []string{"agent: running the tests", "owner: go on"}
	at := e.decide(e.stalledAfterThreePings())
	require.Equal(t, []int64{e.session}, e.stops)
	require.Len(t, e.starts, 1)
	require.Empty(t, e.stallItems(), "a restart made is no card")
	brief := e.briefs[0]
	require.Contains(t, brief, "Target #"+itoa(e.target))
	require.Contains(t, brief, "Branch: wt/export")
	require.Contains(t, brief, "Worktree: /tmp/acme")
	require.Contains(t, brief, "agent: running the tests")
	require.True(t, strings.HasSuffix(brief, "The previous session stopped and did not continue after 3 pings; pick up from the branch's state."))
	newID := e.starts[0]
	require.Equal(t, e.session, e.rowOf(newID).RestartedFrom, "the replacement's row names the session it replaced")
	require.Empty(t, e.rowOf(e.session).LastDelivery, "the owed marker is cleared")

	// The replacement stalls too: three pings, then it parks, nothing more is stopped.
	for i := 0; i < StallMaxPings; i++ {
		at = e.cycleFor(newID, at.Add(time.Second))
	}
	e.cycleFor(newID, at.Add(time.Second))
	require.Equal(t, []int64{e.session}, e.stops, "a restart is not restarted")
	require.Len(t, e.starts, 1)
	items := e.stallItems()
	require.Len(t, items, 1)
	require.Equal(t, newID, items[0].SessionID)
	require.Equal(t, StallReason, items[0].ParkReason)
}

func TestStall_RestartedSessionFoundThroughStartsWhenRowLost(t *testing.T) {
	e := newRestartEnv(t)
	at := e.decide(e.stalledAfterThreePings())
	newID := e.starts[0]
	e.must(e.db.DeleteWatchmanStall(newID)) // the daemon died before the row was seeded
	for i := 0; i < StallMaxPings; i++ {
		at = e.cycleFor(newID, at.Add(time.Second))
	}
	e.cycleFor(newID, at.Add(time.Second))
	require.Len(t, e.stops, 1)
	require.Equal(t, StallReason, e.parkedReason())
}

func TestStall_RestartKeepsWorktree(t *testing.T) {
	e := newRestartEnv(t)
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stops, 1)
	var folder string
	e.must(e.db.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ?`, e.session).Scan(&folder))
	require.Equal(t, "/tmp/acme", folder, "the stopped session keeps its worktree")
	require.Contains(t, e.briefs[0], "Worktree: /tmp/acme", "the replacement is told where it is")
}

func TestStall_RestartCountsAgainstCap(t *testing.T) {
	e := newRestartEnv(t)
	e.decide(e.stalledAfterThreePings())
	n, err := e.db.CountWatchmanStarts(e.target, stallT0.Add(-time.Hour))
	e.must(err)
	require.Equal(t, 1, n)

	// At the cap the stall parks for the owner, the session is not stopped
	// and the target gets its one cap card.
	e2 := newRestartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e2.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e2.target, Cause: db.WatchmanStartDrive,
			StartedAt: stallT0}, MaxStartsPerDay, stallT0.Add(-startWindow))
		e2.must(err)
		require.True(t, ok)
	}
	e2.decide(e2.stalledAfterThreePings())
	require.Empty(t, e2.stops)
	require.Empty(t, e2.starts)
	require.Equal(t, StallReason, e2.parkedReason())
	var cards int
	e2.must(e2.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive' AND park_reason LIKE 'the target keeps restarting — last cause: stalled session #%'`).Scan(&cards))
	require.Equal(t, 1, cards)
}

func TestStall_UnarmedNoRestart(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.decide(at)
	require.Empty(t, e.stops)
	require.Empty(t, e.starts)
	// Session arming alone parks as before: nothing is started for an unarmed target.
	require.Equal(t, StallReason, e.parkedReason())
}

func TestStall_DisarmedMidwayStartsNothingAndWritesNoCard(t *testing.T) {
	e := newRestartEnv(t)
	e.afterStop = func() { // Take back between the stop and the start
		_, err := e.db.DeleteWatchmanArming("target", e.target)
		e.must(err)
		_, err = e.db.DeleteWatchmanArming("session", e.session)
		e.must(err)
	}
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stops, 1)
	require.Empty(t, e.starts)
	require.Empty(t, e.stallItems(), "nothing acts for a taken-back session")
}

func TestStall_NoTargetParksWithoutStop(t *testing.T) {
	e := newRestartEnv(t)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, e.session)
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stops)
	require.Empty(t, e.starts)
	var reason string
	e.must(e.db.QueryRow(`SELECT park_reason FROM watchman_items WHERE kind = 'stall'`).Scan(&reason))
	require.Equal(t, StallReason, reason)
}

func TestStall_CannotStartParksWithoutStop(t *testing.T) {
	e := newRestartEnv(t)
	other := e.addSession()
	e.port.live[other] = true // another live session on the target
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stops)
	require.Empty(t, e.starts)
	require.Equal(t, StallReason, e.parkedReason())
}

func (e *restartEnv) addSession() int64 {
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
		VALUES (?, 'claude', 'Other', '/tmp/acme', 'uuid3', ?)`, e.wb, e.target)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

func TestStall_StartFailsAfterStopParks(t *testing.T) {
	e := newRestartEnv(t)
	e.startErr = errors.New("host refused")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stops, 1)
	require.Empty(t, e.starts)
	require.Equal(t, "The agent stalled and the restart failed: "+
		"watchman start on target "+itoa(e.target)+" failed (try 1 of 3): host refused", e.parkedReason())
	require.Empty(t, e.rowOf(e.session).LastDelivery)
	require.NotNil(t, e.rowOf(e.session).ParkedAt)
}

func TestStall_StopFailsParks(t *testing.T) {
	e := newRestartEnv(t)
	e.stopErr = errors.New("no such run")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stops, 1)
	require.Empty(t, e.starts)
	require.Equal(t, StallReason+" (stopping it failed: no such run)", e.parkedReason())
	require.Empty(t, e.rowOf(e.session).LastDelivery)
}

func TestStall_StartNotMadeAfterStopParks(t *testing.T) {
	e := newRestartEnv(t)
	// A start for the target already under way in this process: nothing is
	// started, yet the stopped agent still gets its card.
	e.twin.targetStarts.Store(e.target, true)
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stops, 1)
	require.Empty(t, e.starts)
	require.Equal(t, "The agent stalled and the restart failed: it was not started", e.parkedReason())
}

// The daemon dies between the stop and the start: the row says the
// replacement is owed and the run is gone; the next tick starts it.
func TestStall_DaemonDiesBetweenStopAndStartStartsOnNextTick(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	st := e.row()
	st.LastDelivery = stallRestarting
	e.must(e.db.UpsertWatchmanStall(*st))
	e.port.live[e.session] = false
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Len(t, e.starts, 1)
	require.Empty(t, e.stallItems())
	require.Equal(t, e.session, e.rowOf(e.starts[0]).RestartedFrom)
	require.Empty(t, e.rowOf(e.session).LastDelivery)
	e.check(at.Add(time.Minute))
	require.Len(t, e.starts, 1, "the replacement is started once")
}

// The same death after the start (the marker not yet cleared): the live
// replacement is found, nothing more is started.
func TestStall_DaemonDiesAfterStartDoesNotStartTwice(t *testing.T) {
	e := newRestartEnv(t)
	at := e.decide(e.stalledAfterThreePings())
	require.Len(t, e.starts, 1)
	st := e.row()
	st.LastDelivery = stallRestarting
	e.must(e.db.UpsertWatchmanStall(*st))
	e.twin = e.newTwin()
	e.wire()
	e.check(at.Add(time.Minute))
	require.Len(t, e.starts, 1)
	require.Empty(t, e.stallItems())
	require.Empty(t, e.rowOf(e.session).LastDelivery)
}

func TestStall_RestartBriefWithoutFeedOnReadError(t *testing.T) {
	e := newRestartEnv(t)
	e.feedErr = errors.New("transcript missing")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.briefs, 1)
	require.NotContains(t, e.briefs[0], "The last lines")
	require.Contains(t, e.briefs[0], "Worktree: /tmp/acme")
	require.True(t, strings.HasSuffix(e.briefs[0], RestartLine))
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (e *restartEnv) disarmAll() {
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	_, err = e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
}
