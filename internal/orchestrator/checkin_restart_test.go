package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

// restartIn is the check-in's restart_session of fx.in.
func (fx *checkinFx) restartIn() tools.Receipt {
	fx.t.Helper()
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	require.NoError(fx.t, err)
	return rc
}

// planHold blocks target by its plan's "Depends on" (the block first: a new
// block ends the mark).
func (fx *checkinFx) planHold(target int64) {
	fx.t.Helper()
	exec(fx.t, fx.d, `UPDATE targets SET status = 'blocked', blocked_who = 'task' WHERE id = ?`, target)
	exec(fx.t, fx.d, `UPDATE targets SET blocked_by_plan = 1 WHERE id = ?`, target)
}

// TestCheckin_RestartIsAClaimedStart: a check-in's restart takes a start claim
// that names both sessions, past the goal's session limit; the owner's restart
// takes none.
func TestCheckin_RestartIsAClaimedStart(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, "parallel_sessions", "1", time.Now())
	require.NoError(t, err)
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "restarted beside a live sibling")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts WHERE target_id = ? AND cause = 'restart' AND ok = 1
		AND replaces_session_id = ? AND session_id = ?`, fx.goal, fx.in, resultOf(t, rc).SessionID))

	rc, err = fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.idle})
	appliedOn(t, rc, err, "the owner's restart")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts`))
}

// TestCheckin_RestartHeldBeforeTheStop: what the claim would refuse is asked
// before the stop, so a refused restart leaves the agent running.
func TestCheckin_RestartHeldBeforeTheStop(t *testing.T) {
	for name, tc := range map[string]struct {
		hold func(fx *checkinFx)
		want string
	}{
		"the plan holds the target": {func(fx *checkinFx) {
			fx.planHold(fx.goal)
		}, "wait for the owner or for the plan's earlier tasks"},
		"a plugin stop holds the goal": {func(fx *checkinFx) {
			exec(fx.t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, outcome, created_at)
				VALUES (?, ?, 'guard', 'session', ?, ?, 'parked', ?)`, fx.wb, fx.idle, fx.idle, db.PluginSilentStop, stamp(time.Now().Add(time.Hour)))
		}, "wait for the owner or for the plan's earlier tasks"},
		"the day's cap": {func(fx *checkinFx) {
			for range watchmanact.MaxStartsPerDay {
				exec(fx.t, fx.d, `INSERT INTO watchman_starts (target_id, cause, started_at, ok) VALUES (?, 'drive', ?, 1)`,
					fx.goal, stamp(time.Now().Add(-time.Hour)))
			}
		}, "held by the start limits"},
		"the stall watch has it": {func(fx *checkinFx) {
			exec(fx.t, fx.d, `INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id) VALUES (?, 'restart', ?, ?)`,
				fx.goal, stamp(time.Now()), fx.in)
		}, "it was restarted, or started by a restart, less than 10 minutes ago"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			tc.hold(fx)
			starts := fx.count(`SELECT COUNT(*) FROM watchman_starts`)
			rc := fx.restartIn()
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, tc.want)
			assert.Contains(t, rc.Error, "nothing was stopped")
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
			assert.Equal(t, starts, fx.count(`SELECT COUNT(*) FROM watchman_starts`), "no claim is spent")
		})
	}
}

// TestCheckin_RestartHeldWhileStopping: the plan's hold lands after the look
// before the stop: the claim sees it, nothing starts, and the line says why.
func TestCheckin_RestartHeldWhileStopping(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	fx.fake.probe = func(at string) {
		if at == "stop" {
			fx.planHold(fx.goal)
		}
	}
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "the stop was done")
	assert.Equal(t, fmt.Sprintf("#%d stopped, not started again: its target's starts wait for the owner or for the plan's earlier tasks", fx.in),
		resultOf(t, rc).Line)
	assert.Empty(t, fx.fake.startIns)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_starts`))
}

// TestCheckin_RestartReplacementTakenBackBeforeLaunch: the owner takes the new
// session back after its hand-over: its agent does not start, and the line
// names the session that has the work.
func TestCheckin_RestartReplacementTakenBackBeforeLaunch(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	var next int64
	fx.fake.probe = func(at string) {
		if at == "launch" {
			next = int64(fx.count(`SELECT MAX(id) FROM terminal_sessions`))
			exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, next)
		}
	}
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "handed over")
	assert.Empty(t, fx.fake.launched, "no agent runs outside Watchman's arming")
	require.NotZero(t, next)
	assert.Equal(t, fmt.Sprintf("#%d stopped; its work was handed over to #%d, which did not start: it is not handed to Watchman any more", fx.in, next),
		resultOf(t, rc).Line)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts WHERE failed = 1 AND session_id = ?`, next))
}

// TestCheckin_RestartAnotherClientLaunchedIt: another client launched the new
// session's row after the hand-over: it runs, so the restart is made.
func TestCheckin_RestartAnotherClientLaunchedIt(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	fx.fake.launchErr = fmt.Errorf("launching: %w", watchmanact.ErrAlreadyRuns)
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "it runs")
	res := resultOf(t, rc)
	require.NotZero(t, res.SessionID)
	assert.Contains(t, res.Line, fmt.Sprintf("Restarted session #%d as #%d", fx.in, res.SessionID))
	assert.NotContains(t, res.Line, "did not start")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts WHERE ok = 1 AND failed = 0 AND session_id = ?`, res.SessionID))
}

// TestCheckin_RestartSidecarBeforeTheLaunch: the guard's fallback reads the
// sidecar, so it names the new session when the host launches its agent, and
// still does when the start is over, also when the agent did not start.
func TestCheckin_RestartSidecarBeforeTheLaunch(t *testing.T) {
	for name, launchErr := range map[string]error{"started": nil, "not started": fmt.Errorf("host closed")} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits, fx.fake.launchErr = true, launchErr
			sidecar := watchmanact.SidecarPath(fx.fake.workspace)
			looked := false
			fx.fake.probe = func(at string) {
				if at == "launch" {
					looked = true
					raw, err := os.ReadFile(sidecar)
					assert.NoError(t, err)
					assert.Contains(t, string(raw), fmt.Sprintf("session %d\n", fx.count(`SELECT MAX(id) FROM terminal_sessions`)))
				}
			}
			rc := fx.restartIn()
			appliedOn(t, rc, nil, "handed over")
			require.True(t, looked)
			raw, err := os.ReadFile(sidecar)
			require.NoError(t, err)
			assert.Contains(t, string(raw), fmt.Sprintf("session %d\n", resultOf(t, rc).SessionID))
		})
	}
}

// TestCheckin_RestartOfAStoppedSessionBesideOthers: a live session of the same
// target blocks the restart of one that does not run when the two share a
// worktree of their own, by what the host says. In the workbench's folder,
// which every session may share, an older one, a finished one that still runs
// and one of another target do not.
func TestCheckin_RestartOfAStoppedSessionBesideOthers(t *testing.T) {
	setup := func(t *testing.T) *checkinFx {
		fx := newCheckinFx(t)
		delete(fx.fake.runs, fx.in)
		return fx
	}
	for name, other := range map[string]func(fx *checkinFx) (restart int64){
		"the workbench's folder, an older one": func(fx *checkinFx) int64 {
			exec(fx.t, fx.d, `DELETE FROM watchman_arming`)
			arm(fx.t, fx.d, "session", fx.idle)
			delete(fx.fake.runs, fx.idle)
			fx.running(fx.in, 1)
			return fx.idle
		},
		"the workbench's folder, a finished one": func(fx *checkinFx) int64 {
			exec(fx.t, fx.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(time.Now()), fx.idle)
			return fx.in
		},
		"the workbench's folder, another target's": func(fx *checkinFx) int64 {
			exec(fx.t, fx.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, fx.other, fx.idle)
			return fx.in
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := setup(t)
			exec(t, fx.d, `UPDATE projects SET folder_path = '/repo/acme-web' WHERE id = ?`, fx.wb)
			id := other(fx)
			rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": id})
			appliedOn(t, rc, err, "a legitimate restart")
			assert.Equal(t, []int64{resultOf(t, rc).SessionID}, fx.fake.launched)
		})
	}
	for name, finished := range map[string]bool{"its own worktree": false, "its own worktree, finished and running": true} {
		t.Run(name, func(t *testing.T) {
			fx := setup(t)
			if finished {
				exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(time.Now()), fx.idle)
			}
			rc := fx.restartIn()
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, fmt.Sprintf("#%d runs in its worktree already; nothing was started", fx.idle))
			assert.Empty(t, fx.fake.startIns)

			delete(fx.fake.runs, fx.idle)
			appliedOn(t, fx.restartIn(), nil, "nothing runs there")
		})
	}
}

// TestCheckin_RestartOfAReplacementWaits: a replacement that started is not
// restarted again within 10 minutes, though its claim names it as the new
// session and not as the replaced one.
func TestCheckin_RestartOfAReplacementWaits(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "restarted")
	next := resultOf(t, rc).SessionID
	fx.running(next, 1)
	stops := len(fx.fake.stops)

	again := func() tools.Receipt {
		rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
		require.NoError(t, err)
		return rc
	}
	rc = again()
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "it was restarted, or started by a restart, less than 10 minutes ago; nothing was stopped")
	assert.Len(t, fx.fake.stops, stops, "the replacement keeps running")
	assert.Equal(t, []int64{next}, fx.fake.launched)

	fx.ageStarts()
	fx.running(next, 1)
	rc = again()
	appliedOn(t, rc, nil, "10 minutes later")
	assert.Equal(t, []int64{next, resultOf(t, rc).SessionID}, fx.fake.launched)
}

// TestCheckin_RestartOfAReplacementBesideTheReplaced: the replaced session runs
// again while its replacement does not: a check-in starts no second agent for
// their work, in the workbench's folder too.
func TestCheckin_RestartOfAReplacementBesideTheReplaced(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	exec(t, fx.d, `UPDATE projects SET folder_path = '/repo/acme-web' WHERE id = ?`, fx.wb)
	delete(fx.fake.runs, fx.idle)
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "restarted")
	next := resultOf(t, rc).SessionID
	fx.ageStarts()
	delete(fx.fake.runs, next)
	fx.running(fx.in, 2)

	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was not running and #%d runs in its worktree already; nothing was started", next, fx.in))
	assert.Equal(t, []int64{next}, fx.fake.launched)

	delete(fx.fake.runs, fx.in)
	rc, err = fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
	appliedOn(t, rc, err, "neither runs")
}

// TestCheckin_RestartOldRunsAgainBeforeTheLaunch: the owner opened the stopped
// session again while its replacement was placed: no agent starts beside it.
func TestCheckin_RestartOldRunsAgainBeforeTheLaunch(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	fx.fake.probe = func(at string) {
		if at == "launch" {
			fx.running(fx.in, 2)
		}
	}
	rc := fx.restartIn()
	appliedOn(t, rc, nil, "handed over")
	assert.Empty(t, fx.fake.launched)
	next := fx.count(`SELECT MAX(id) FROM terminal_sessions`)
	assert.Equal(t, fmt.Sprintf("#%d stopped; its work was handed over to #%d, which did not start: #%d runs again", fx.in, next, fx.in),
		resultOf(t, rc).Line)
}

// restartedOnce is a chain of one restart, an hour old: next replaced fx.in,
// and no session of the goal runs.
func (fx *checkinFx) restartedOnce() (next int64) {
	fx.t.Helper()
	fx.fake.stopExits = true
	exec(fx.t, fx.d, `UPDATE projects SET folder_path = '/repo/acme-web' WHERE id = ?`, fx.wb)
	delete(fx.fake.runs, fx.idle)
	rc := fx.restartIn()
	appliedOn(fx.t, rc, nil, "restarted")
	next = resultOf(fx.t, rc).SessionID
	fx.ageStarts()
	delete(fx.fake.runs, next)
	delete(fx.fake.runs, fx.in)
	return next
}

// claimedRestart is another writer's restart of session old, just claimed: no
// session and no outcome yet.
func (fx *checkinFx) claimedRestart(old int64) {
	fx.t.Helper()
	exec(fx.t, fx.d, `INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id)
		SELECT target_id, 'restart', ?, id FROM terminal_sessions WHERE id = ?`, stamp(time.Now()), old)
}

// TestCheckin_RestartWhileAnotherOfItsChainStarts: a restart of another session
// of the chain is under way: this one stops and starts nothing.
func TestCheckin_RestartWhileAnotherOfItsChainStarts(t *testing.T) {
	const starting = "another session of its chain of restarts is starting"
	for name, tc := range map[string]struct {
		running bool
		want    string
	}{
		"stopped": {false, "#%d was not running and " + starting + "; nothing was started"},
		"running": {true, "#%d is not restarted: " + starting + "; nothing was stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			next := fx.restartedOnce()
			if tc.running {
				fx.running(next, 2)
			}
			stops := len(fx.fake.stops)
			fx.claimedRestart(fx.in)

			rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, fmt.Sprintf(tc.want, next))
			assert.Len(t, fx.fake.stops, stops)
			assert.Equal(t, []int64{next}, fx.fake.launched)
		})
	}
}

// owedRestart is the stall watch's restart of session id, handed over by itself,
// that it still owes: a stopped agent, no claim yet.
func (fx *checkinFx) owedRestart(id int64) {
	fx.t.Helper()
	require.NoError(fx.t, fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: workNow, ArmedBy: "cli"}))
	require.NoError(fx.t, fx.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: id, StoppedAt: workNow, Pings: 3, LastDelivery: db.WatchmanStallRestarting}))
}

// TestCheckin_RestartWhileOneOfItsChainIsOwed: the stall watch stopped another
// session of the chain and will start its replacement: a check-in gives way to
// it. Taken back or being deleted, it is owed no restart.
func TestCheckin_RestartWhileOneOfItsChainIsOwed(t *testing.T) {
	const starting = "another session of its chain of restarts is starting"
	for name, tc := range map[string]struct {
		running, takenBack, deleting bool
		want                         string
	}{
		"stopped":    {false, false, false, "#%d was not running and " + starting + "; nothing was started"},
		"running":    {true, false, false, "#%d is not restarted: " + starting + "; nothing was stopped"},
		"taken back": {false, true, false, ""},
		"deleted":    {false, false, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			next := fx.restartedOnce()
			fx.owedRestart(fx.in)
			if tc.takenBack {
				exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
			}
			if tc.deleting {
				exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, "2026-12-01T09:00:00Z", fx.in)
			}
			if tc.running {
				fx.running(next, 2)
			}
			stops := len(fx.fake.stops)

			rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
			require.NoError(t, err)
			if tc.want == "" {
				assert.Equal(t, "applied", rc.Status, rc.Error)
				assert.Len(t, fx.fake.launched, 2)
				return
			}
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, fmt.Sprintf(tc.want, next))
			assert.Len(t, fx.fake.stops, stops)
			assert.Equal(t, []int64{next}, fx.fake.launched)
		})
	}
}

// TestCheckin_RestartOfARunningOneBesideItsChain: the replaced session runs
// again beside its replacement: the replacement is not stopped for a start that
// the last look would refuse.
func TestCheckin_RestartOfARunningOneBesideItsChain(t *testing.T) {
	fx := newCheckinFx(t)
	next := fx.restartedOnce()
	fx.running(next, 2)
	fx.running(fx.in, 3)
	stops := len(fx.fake.stops)

	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d is not restarted: #%d runs in its worktree already; nothing was stopped", next, fx.in))
	assert.Len(t, fx.fake.stops, stops)
}

// TestCheckin_RestartLastLook: what changed while the replacement was placed is
// seen right before its launch, and no agent starts.
func TestCheckin_RestartLastLook(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(fx *checkinFx)
		want   string // with fx.in
	}{
		"the owner opened an earlier one of the chain": {func(fx *checkinFx) { fx.running(fx.in, 3) },
			"#%d runs in its worktree already"},
		"another writer restarts an earlier one": {func(fx *checkinFx) { fx.claimedRestart(fx.in) },
			"another session of its chain of restarts is starting"},
		"the stall watch owes a restart of an earlier one": {func(fx *checkinFx) { fx.owedRestart(fx.in) },
			"another session of its chain of restarts is starting"},
		"the host cannot be read": {func(fx *checkinFx) { fx.fake.runErr = errors.New("the host is closed") },
			"whether a session of its chain of restarts runs could not be read"},
		// The arming is read last: a Take back while the host answers counts.
		"taken back during the host's answer": {func(fx *checkinFx) {
			fx.fake.probe = func(at string) {
				if at == "run" {
					exec(fx.t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = (SELECT MAX(id) FROM terminal_sessions)`)
				}
			}
		}, "it is not handed to Watchman any more"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			next := fx.restartedOnce()
			fx.fake.probe = func(at string) {
				if at == "launch" {
					tc.change(fx)
				}
			}
			rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": next})
			appliedOn(t, rc, err, "handed over")
			assert.Equal(t, []int64{next}, fx.fake.launched, "no agent of the new session")
			want := tc.want
			if strings.Contains(want, "%d") {
				want = fmt.Sprintf(want, fx.in)
			}
			assert.Equal(t, fmt.Sprintf("#%d was not running; its work was handed over to #%d, which did not start: %s",
				next, fx.count(`SELECT MAX(id) FROM terminal_sessions`), want), resultOf(t, rc).Line)
		})
	}
}

// TestCheckin_RestartBesideTheOwnersRestart: the owner's restart takes no start
// claim, so in the workbench's folder its new session shows only as a newer
// live one of the same target: a check-in starts no second agent beside it.
func TestCheckin_RestartBesideTheOwnersRestart(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	exec(t, fx.d, `UPDATE projects SET folder_path = '/repo/acme-web' WHERE id = ?`, fx.wb)
	delete(fx.fake.runs, fx.idle)
	rc, err := fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "the owner's restart")
	owners := resultOf(t, rc).SessionID
	fx.running(owners, 1)
	armed, err := fx.d.WatchmanSessionArmed(fx.in)
	require.NoError(t, err)
	require.True(t, armed)
	stops := len(fx.fake.stops)

	rc = fx.restartIn()
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was not running and #%d, a newer session of its target, runs in the same folder; nothing was started", fx.in, owners))
	assert.Len(t, fx.fake.stops, stops)
	assert.Equal(t, []int64{owners}, fx.fake.launched)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_starts`))
}

// TestCheckin_RestartTakenBackDuringThePreflight: the owner takes the session
// back while the checks before the stop run: his agent is not stopped.
func TestCheckin_RestartTakenBackDuringThePreflight(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	checks := 0
	fx.fake.probe = func(at string) {
		if at != "check_agent" {
			return
		}
		if checks++; checks == 2 { // the start limits' own look, the last before the stop
			exec(t, fx.d, `DELETE FROM watchman_arming`)
		}
	}
	rc := fx.restartIn()
	require.GreaterOrEqual(t, checks, 2)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "is not handed to Watchman")
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
}

// diedRestart is the next process after one that died in a check-in's restart
// of in: after the hand-over committed, before the host launched the agent.
type diedRestart struct {
	*checkinFx
	next int64 // the session the hand-over made, never launched
	ask  int64 // the old session's work, handed over to next
}

// diedBeforeTheLaunch plays that death. The database is copied at that point,
// so what the dead process would have written later is not in it: the copy's
// restart_session row is still executing, in turn checkinTurn.
func diedBeforeTheLaunch(t *testing.T) diedRestart {
	t.Helper()
	fx := newCheckinFx(t)
	arm(t, fx.d, "target", fx.goal) // so the old session stays Watchman's
	fx.fake.stopExits = true
	delete(fx.fake.runs, fx.idle) // it shares the folder
	ask := heldHandover(t, fx)
	file := filepath.Join(t.TempDir(), "died.db")
	fx.fake.probe = func(at string) {
		if at == "launch" {
			exec(t, fx.d, `VACUUM INTO ?`, file)
		}
	}
	next := resultOf(t, fx.restartIn()).SessionID

	d2, err := db.Open(file)
	require.NoError(t, err)
	t.Cleanup(func() { d2.Close() })
	fake := &fakeSessions{d: d2, runs: map[int64]askanswer.LiveRun{}, launch: map[int64]uint64{}, workspace: t.TempDir(), stopExits: true}
	after := &checkinFx{owner: ownerSilent, goalFx: &goalFx{
		toolFx: &toolFx{t: t, d: d2, file: file, wb: fx.wb, root: fx.root, conv: fx.toolFx.conv, fake: fake, reg: tools.New(d2)},
		goal:   fx.goal, other: fx.other, conv: fx.conv, in: fx.in, out: fx.out,
	}, idle: fx.idle}
	for _, tl := range append(WriteTools(fake.deps()), GoalTools(fake.deps())...) {
		require.NoError(t, after.reg.Register(tl))
	}
	return diedRestart{checkinFx: after, next: next, ask: ask}
}

// restart is a check-in's restart of session id that the turn's gate lets by.
func (d diedRestart) restart(id int64) tools.Receipt {
	d.t.Helper()
	rc, err := d.propose(context.Background(), "restart_session", map[string]any{"session_id": id})
	require.NoError(d.t, err)
	return rc
}

// TestCheckin_RestartDiesBeforeTheLaunch: the process dies after the hand-over
// committed and before the host launched the agent. The next process finds the
// work with the new session and its claim with no outcome. In a LATER slot (a
// new turn, so the gate does not count the dead one's write) the old session is
// not restarted, the new one is after the target's retry wait, and only one
// agent ever runs. The rerun of the same slot:
// TestCheckin_RestartDiesBeforeTheLaunch_SameSlotRerun.
func TestCheckin_RestartDiesBeforeTheLaunch(t *testing.T) {
	ctx := context.Background()
	after := diedBeforeTheLaunch(t)
	fx, d2, fake, next, ask, restart := after.checkinFx, after.d, after.fake, after.next, after.ask, after.restart

	// The daemon's next cycle: the stall watch starts nothing, and the upkeep
	// names the new session to the guard.
	deps := checkinTwin(d2, fake.deps())
	deps.Answerer = askanswer.New(askanswer.Deps{DB: d2, Sessions: noHost{}})
	watchmanact.NewTwin(deps).CheckStalls(ctx)
	_, err := watchmanact.RefreshSidecar(ctx, fake.workspace, d2)
	require.NoError(t, err)
	raw, err := os.ReadFile(watchmanact.SidecarPath(fake.workspace))
	require.NoError(t, err)
	assert.Contains(t, string(raw), fmt.Sprintf("session %d\n", next))
	assert.Empty(t, fake.startIns)

	assert.Equal(t, 1, after.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, next), "the new session is Watchman's")
	assert.Equal(t, 1, after.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, next), "it has the work")
	assert.Equal(t, 1, after.count(`SELECT COUNT(*) FROM watchman_starts WHERE replaces_session_id = ? AND session_id = ? AND ok = 0 AND failed = 0`, fx.in, next))
	assert.Equal(t, 1, after.count(`SELECT COUNT(*) FROM watchman_starts`))

	after.nextSlot()
	rc := restart(fx.in)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "it was restarted, or started by a restart, less than 10 minutes ago")
	rc = restart(next)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "held by the start limits or a recent failure", "the target's retry wait")
	assert.Empty(t, fake.startIns)

	after.ageStarts()
	rc = restart(next)
	appliedOn(t, rc, nil, "the session that never launched")
	last := resultOf(t, rc).SessionID
	assert.Equal(t, 1, after.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, last))
	after.running(last, 1)
	after.ageStarts()
	rc = restart(fx.in)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d runs in its worktree already; nothing was started", last))
	assert.Equal(t, []int64{last}, fake.launched, "one agent")
}

// TestCheckin_RestartDiesBeforeTheLaunch_SameSlotRerun: the same death, and the
// slot's rerun, which keeps the dead run's turn id. Its restart of the old
// session was settled as interrupted, so the gate refuses it for the whole
// slot; the session that never launched is another subject and is restarted
// after the target's retry wait. One agent runs.
func TestCheckin_RestartDiesBeforeTheLaunch_SameSlotRerun(t *testing.T) {
	after := diedBeforeTheLaunch(t)
	// As the rerun does under the turn lock, before it reads the chat.
	n, err := SettleConversation(context.Background(), after.d, filepath.Dir(after.file), after.conv)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, 1, after.count(`SELECT COUNT(*) FROM agent_actions WHERE tool = 'restart_session' AND turn_id = ? AND status = 'failed' AND error = ?`,
		checkinTurn, InterruptedReason))

	after.refused(t, "restart_session", map[string]any{"session_id": after.in}, errCheckinUnknown.Error())
	assert.Empty(t, after.fake.startIns)
	rc := after.restart(after.next)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "held by the start limits or a recent failure", "the target's retry wait")
	assert.Empty(t, after.fake.startIns)

	after.ageStarts()
	rc = after.restart(after.next)
	appliedOn(t, rc, nil, "the session that never launched")
	last := resultOf(t, rc).SessionID
	assert.NotEqual(t, after.next, last)
	assert.Equal(t, 1, after.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, after.ask, last))
	after.running(last, 1)
	after.ageStarts()
	after.refused(t, "restart_session", map[string]any{"session_id": after.in}, errCheckinUnknown.Error())
	assert.Equal(t, []int64{last}, after.fake.launched, "one agent")
}
