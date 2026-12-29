package orchestrator

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
		}, "a restart of it was made less than 10 minutes ago"},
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

// TestCheckin_RestartSyncsArmingAfterTheLaunch: what follows the arming change
// (git per armed worktree) is not done inside the start, which holds the
// workbench's placement lock; it is done once the start is over, also when the
// new session did not start.
func TestCheckin_RestartSyncsArmingAfterTheLaunch(t *testing.T) {
	for name, launchErr := range map[string]error{"started": nil, "not started": fmt.Errorf("host closed")} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits, fx.fake.launchErr = true, launchErr
			sidecar := watchmanact.SidecarPath(fx.fake.workspace)
			looked := false
			fx.fake.probe = func(at string) {
				if at == "launch" {
					looked = true
					_, err := os.Stat(sidecar)
					assert.ErrorIs(t, err, os.ErrNotExist)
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
// worktree of their own, by what the host says; in the workbench's folder,
// which every session may share, it does not.
func TestCheckin_RestartOfAStoppedSessionBesideOthers(t *testing.T) {
	setup := func(t *testing.T) *checkinFx {
		fx := newCheckinFx(t)
		delete(fx.fake.runs, fx.in)
		return fx
	}
	t.Run("the workbench's folder", func(t *testing.T) {
		fx := setup(t)
		exec(t, fx.d, `UPDATE projects SET folder_path = '/repo/acme-web' WHERE id = ?`, fx.wb)
		rc := fx.restartIn()
		appliedOn(t, rc, nil, "a legitimate restart")
		assert.Equal(t, []int64{resultOf(t, rc).SessionID}, fx.fake.launched)
	})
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
