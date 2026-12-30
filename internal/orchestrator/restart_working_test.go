package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

var workNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// calls makes every session's open call a, read at workNow.
func (fx *goalFx) calls(a watchmangoal.Activity) {
	fx.fake.now = func() time.Time { return workNow }
	fx.fake.activity = func(context.Context, int64) watchmangoal.Activity { return a }
}

// testsFor is a test run open for d at workNow.
func testsFor(d time.Duration) watchmangoal.Activity {
	return watchmangoal.Activity{Known: true, Text: "running tests", Tool: "Bash", Since: workNow.Add(-d)}
}

func parkStall(t *testing.T, d *db.DB, session int64) {
	t.Helper()
	at := workNow.Add(-10 * time.Minute)
	require.NoError(t, d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: session, StoppedAt: at, ParkedAt: &at}))
}

// TestCheckin_RestartRefusedWhileTheSessionWorks: an open tool call refuses a
// check-in's restart, whether or not the stall watch parked the session once
// (the row outlives the stall); the owner's turn restarts it either way.
func TestCheckin_RestartRefusedWhileTheSessionWorks(t *testing.T) {
	t.Run("open call", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14*time.Minute + 20*time.Second))
		fx.refused(t, "restart_session", map[string]any{"session_id": fx.in},
			fmt.Sprintf("#%d is working (tests, 14 min), not stalled", fx.in))
		fx.calls(testsFor(20 * time.Second))
		fx.refused(t, "restart_session", map[string]any{"session_id": fx.in},
			fmt.Sprintf("#%d is working (tests), not stalled", fx.in))
		assert.Empty(t, fx.fake.stops)
		assert.Empty(t, fx.fake.startIns)
	})
	t.Run("pinged, not parked", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
		require.NoError(t, fx.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: fx.in, StoppedAt: workNow, Pings: 1}))
		fx.refused(t, "restart_session", map[string]any{"session_id": fx.in}, "not stalled")
	})
	t.Run("parked once, works again", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
		parkStall(t, fx.d, fx.in)
		fx.refused(t, "restart_session", map[string]any{"session_id": fx.in},
			fmt.Sprintf("#%d is working (tests, 14 min), not stalled", fx.in))
		assert.Empty(t, fx.fake.stops)
		assert.Empty(t, fx.fake.startIns)
	})
	t.Run("parked, no open call", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(watchmangoal.Activity{Known: true})
		parkStall(t, fx.d, fx.in)
		rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
		appliedOn(t, rc, err, "a parked stall")
		assert.Len(t, fx.fake.startIns, 1)
	})
	t.Run("the owner's turn", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
		rc, err := fx.restart(fx.in)
		appliedOn(t, rc, err, "the owner's turn")
		assert.Len(t, fx.fake.startIns, 1)
	})
	t.Run("a call of an earlier run", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
		fx.fake.runs[fx.in] = askanswer.LiveRun{SessionID: fx.in, Run: 2, Agent: "claude", StartedAt: workNow.Add(-time.Minute)}
		rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
		appliedOn(t, rc, err, "nothing open in this run")
	})
	t.Run("no agent runs", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
		delete(fx.fake.runs, fx.in)
		delete(fx.fake.runs, fx.idle)
		rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
		appliedOn(t, rc, err, "a session whose agent exited")
	})
}

// TestCheckin_RestartWhileTheTurnRuns: the agent thinks between two calls and
// its hook state still says it waits: its log's running turn keeps the session,
// but not one that gave no sign for long, and not one of an earlier run.
func TestCheckin_RestartWhileTheTurnRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		turnAt, runAt time.Duration // before workNow
		refused       bool
	}{
		"a call just ended":           {20 * time.Second, time.Hour, true},
		"no sign for long":            {watchmanact.StallAfter, time.Hour, false},
		"a turn an earlier run began": {20 * time.Second, 10 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.calls(watchmangoal.Activity{Known: true, Text: "last: make lint", Tool: "Bash", Last: true, TurnAt: workNow.Add(-tc.turnAt)})
			fx.fake.runs[fx.in] = askanswer.LiveRun{SessionID: fx.in, Run: 1, Agent: "claude", StartedAt: workNow.Add(-tc.runAt)}
			exec(t, fx.d, `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
				db.AgentStateStamp(workNow.Add(-5*time.Second)), fx.in)
			if tc.refused {
				fx.refused(t, "restart_session", map[string]any{"session_id": fx.in}, fmt.Sprintf("#%d is working, not stalled", fx.in))
				assert.Empty(t, fx.fake.stops)
				assert.Empty(t, fx.fake.startIns)
				return
			}
			rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
			appliedOn(t, rc, err, name)
			assert.Len(t, fx.fake.startIns, 1)
		})
	}
}

// TestCheckin_RestartUnreadableActivity: with no readable activity the
// session's own state decides: a running turn is refused, an idle one acts.
func TestCheckin_RestartUnreadableActivity(t *testing.T) {
	fx := newCheckinFx(t)
	fx.calls(watchmangoal.Activity{})
	fx.fake.runs[fx.in] = askanswer.LiveRun{SessionID: fx.in, Run: 1, Agent: "claude", StartedAt: workNow.Add(-time.Hour)}
	stateAt := db.AgentStateStamp(workNow.Add(-time.Minute))
	exec(t, fx.d, `UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = ? WHERE id = ?`, stateAt, fx.in)
	fx.refused(t, "restart_session", map[string]any{"session_id": fx.in}, fmt.Sprintf("#%d is working, not stalled", fx.in))
	assert.Empty(t, fx.fake.stops)

	exec(t, fx.d, `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`, stateAt, fx.in)
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "an idle session")
	assert.Len(t, fx.fake.startIns, 1)
}

// TestCheckin_RestartAfterTheCallEndedIsRefusedOnce: the call ends right after
// it was read; that slot's restart is refused and the next one acts.
func TestCheckin_RestartAfterTheCallEndedIsRefusedOnce(t *testing.T) {
	fx := newCheckinFx(t)
	fx.calls(watchmangoal.Activity{})
	reads := 0
	fx.fake.activity = func(context.Context, int64) watchmangoal.Activity {
		reads++
		if reads == 1 {
			return testsFor(14 * time.Minute)
		}
		return watchmangoal.Activity{Known: true}
	}
	fx.refused(t, "restart_session", map[string]any{"session_id": fx.in}, "not stalled")
	assert.Empty(t, fx.fake.stops)
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "the next slot")
}

// TestCheckin_RestartCallOpenedBeforeTheStopIsRefused: a call that opens after
// the proposal was let through still keeps the session.
func TestCheckin_RestartCallOpenedBeforeTheStopIsRefused(t *testing.T) {
	fx := newCheckinFx(t)
	fx.calls(watchmangoal.Activity{Known: true})
	b := fx.checkin()
	b.GoalTargetID = fx.goal
	call := tools.Call{Binding: b}
	fx.calls(testsFor(time.Second))
	_, err := runRestart(context.Background(), fx.d, fx.fake.deps(),
		restartArgs{sessionArgs: sessionArgs{SessionID: fx.in, Reason: "r"}}, call)
	require.ErrorContains(t, err, "not stalled")
	assert.Empty(t, fx.fake.stops)
}

// longCallCard is the stall watch's card of session's call begun at started,
// with the call's row.
func (fx *goalFx) longCallCard(session int64, started time.Time) int64 {
	fx.t.Helper()
	return fx.longCallCardOf(session, started, "")
}

// longCallCardOf is longCallCard for the call named callID in the log.
func (fx *goalFx) longCallCardOf(session int64, started time.Time, callID string) int64 {
	fx.t.Helper()
	card := map[string]any{"session_id": session, "reason": "Restart?", db.WatchmanLongCallArg: db.WatchmanLongCallTime(started)}
	if callID != "" {
		card[db.WatchmanLongCallIDArg] = callID
	}
	args, err := json.Marshal(card)
	require.NoError(fx.t, err)
	require.NoError(fx.t, fx.d.WithTx(func(tx *sql.Tx) error {
		_, err := db.PutWatchmanLongCallTx(tx, session, started, workNow)
		return err
	}))
	id, err := fx.d.InsertAgentAction(db.AgentAction{Tool: "restart_session", ArgsJSON: string(args), Reason: "Restart?",
		Surface: tools.SurfaceWatchman, ConversationID: fx.conv, ContextType: db.WatchmanGoalContextType,
		ContextID: strconv.FormatInt(fx.goal, 10), TurnID: "long-call:1", Status: "pending", TrustAtCreate: string(tools.TrustAsk)})
	require.NoError(fx.t, err)
	return id
}

// yes is the owner's press on card id.
func (fx *goalFx) yes(id int64) *db.AgentAction {
	fx.t.Helper()
	ok, err := fx.reg.Approve(context.Background(), id, nil)
	require.NoError(fx.t, err)
	require.True(fx.t, ok)
	row, _ := fx.reg.Apply(context.Background(), id)
	require.NotNil(fx.t, row)
	return row
}

// TestLongCallCard_YesRestarts: the yes while the call runs restarts.
func TestLongCallCard_YesRestarts(t *testing.T) {
	fx := newGoalFx(t)
	fx.calls(testsFor(130 * time.Minute))
	row := fx.yes(fx.longCallCard(fx.in, workNow.Add(-130*time.Minute)))
	assert.Equal(t, "applied", row.Status, row.Error)
	assert.Len(t, fx.fake.stops, 1)
	assert.Len(t, fx.fake.startIns, 1)
}

// TestLongCallCard_YesAfterTheCallEndedRestartsNothing: the call the card asks
// about is over, by any way a call can be; the yes stops and starts nothing.
func TestLongCallCard_YesAfterTheCallEndedRestartsNothing(t *testing.T) {
	ended := watchmangoal.CallEnded(workNow)
	const unread = "could not be read; nothing was stopped"
	for name, tc := range map[string]struct {
		prepare func(fx *goalFx)
		want    string
		asked   int // the call's row: 1 = the owner is not asked about it again
	}{
		"ended":        {func(fx *goalFx) { fx.calls(watchmangoal.Activity{Known: true}) }, ended, 1},
		"a newer call": {func(fx *goalFx) { fx.calls(testsFor(time.Minute)) }, ended, 1},
		"agent exited": {func(fx *goalFx) { delete(fx.fake.runs, fx.in) }, ended, 1},
		"another run": {func(fx *goalFx) {
			fx.fake.runs[fx.in] = askanswer.LiveRun{SessionID: fx.in, Run: 9, Agent: "claude", StartedAt: workNow.Add(-time.Minute)}
		}, ended, 1},
		"session deleted": {func(fx *goalFx) { exec(fx.t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, fx.in) }, "is gone, nothing to restart", 0},
		// The yes could not be checked, so the next pass asks again.
		"not readable":         {func(fx *goalFx) { fx.calls(watchmangoal.Activity{}) }, unread, 0},
		"host does not answer": {func(fx *goalFx) { fx.fake.runErr = errors.New("no host") }, unread, 0},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalFx(t)
			fx.calls(testsFor(130 * time.Minute))
			card := fx.longCallCard(fx.in, workNow.Add(-130*time.Minute))
			tc.prepare(fx)
			row := fx.yes(card)
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Error, tc.want)
			assert.NotContains(t, row.Error, "no host", "never the raw error")
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
			assert.Equal(t, tc.asked, fx.count(`SELECT COUNT(*) FROM watchman_long_calls`))
			assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE `+db.AwaitingOwnerClause()), "waits on nobody")
		})
	}
}

// TestLongCallCard_UncheckedYesKeepsItsRow: the row that lets the pass ask
// again could not be deleted: the failed card stays with the owner instead.
func TestLongCallCard_UncheckedYesKeepsItsRow(t *testing.T) {
	fx := newGoalFx(t)
	fx.calls(watchmangoal.Activity{})
	card := fx.longCallCard(fx.in, workNow.Add(-130*time.Minute))
	exec(t, fx.d, `CREATE TRIGGER keep_call BEFORE DELETE ON watchman_long_calls BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
	row := fx.yes(card)
	assert.Equal(t, "failed", row.Status)
	assert.NotContains(t, row.Error, "disk")
	assert.Empty(t, fx.fake.stops)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE `+db.AwaitingOwnerClause()))
}

// TestLongCallCard_YesNamesOneOfParallelCalls: calls of one reply share their
// start, so the yes is for the call the card names, among all open ones.
func TestLongCallCard_YesNamesOneOfParallelCalls(t *testing.T) {
	at := workNow.Add(-130 * time.Minute)
	open := func(current string, since time.Time, others ...string) watchmangoal.Activity {
		a := watchmangoal.Activity{Known: true, Text: "running tests", Tool: "Bash", Since: since, CallID: current}
		for _, id := range others {
			a.Others = append(a.Others, watchmangoal.OpenCall{ID: id, Since: at})
		}
		return a
	}
	for name, tc := range map[string]struct {
		open    watchmangoal.Activity
		restart bool
		asked   int
	}{
		"it ended, the sibling runs":      {open("toolu_b", at), false, 0}, // the sibling may be asked about
		"the sibling ended, it runs":      {open("toolu_a", at), true, 1},
		"it runs beside its sibling":      {open("toolu_b", at, "toolu_a"), true, 1},
		"it runs beside a newer call":     {open("toolu_c", workNow, "toolu_a"), true, 1},
		"it ended, only a newer one runs": {open("toolu_c", workNow), false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalFx(t)
			fx.calls(tc.open)
			row := fx.yes(fx.longCallCardOf(fx.in, at, "toolu_a"))
			assert.Equal(t, tc.asked, fx.count(`SELECT COUNT(*) FROM watchman_long_calls`))
			if tc.restart {
				assert.Equal(t, "applied", row.Status, row.Error)
				assert.Len(t, fx.fake.stops, 1)
				return
			}
			assert.Equal(t, "failed", row.Status)
			assert.Equal(t, watchmangoal.CallEnded(workNow), row.Error)
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
		})
	}
}

// yesOn is the owner's yes on the card of fx.in's open call.
func (fx *checkinFx) yesOn(prepare func()) (*db.AgentAction, sessionResult) {
	fx.t.Helper()
	fx.fake.stopExits = true
	fx.calls(testsFor(130 * time.Minute))
	card := fx.longCallCard(fx.in, workNow.Add(-130*time.Minute))
	if prepare != nil {
		prepare()
	}
	row := fx.yes(card)
	var res sessionResult
	if row.Status == "applied" {
		require.NoError(fx.t, json.Unmarshal([]byte(row.ResultJSON), &res))
	}
	return row, res
}

func (fx *checkinFx) armedItself(id int64) int {
	return fx.count(fmt.Sprintf(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = %d`, id))
}

// TestLongCallCard_YesKeepsTheHandOver: the yes restarts a session Watchman
// looks after, so the new one is handed over in its place, with the handover
// ask held for its finish, before its agent starts.
func TestLongCallCard_YesKeepsTheHandOver(t *testing.T) {
	fx := newCheckinFx(t)
	ask := heldHandover(t, fx)
	var atLaunch []bool
	row, res := fx.yesOn(func() {
		fx.fake.probe = func(at string) {
			if at == "launch" {
				armed, err := fx.d.WatchmanSessionArmed(int64(fx.count(`SELECT MAX(id) FROM terminal_sessions`)))
				require.NoError(t, err)
				atLaunch = append(atLaunch, armed)
			}
		}
	})
	require.Equal(t, "applied", row.Status, row.Error)
	require.NotZero(t, res.SessionID)
	assert.Equal(t, []bool{true}, atLaunch)
	assert.Equal(t, 1, fx.armedItself(res.SessionID))
	assert.Zero(t, fx.armedItself(fx.in))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, res.SessionID))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_items WHERE ref_id = ? AND session_id = ?`, ask, res.SessionID))
	require.Len(t, fx.fake.startIns, 1)
	assert.Contains(t, fx.fake.startIns[0].Brief, fmt.Sprintf("handover_ask_id %d", ask))
	assert.Contains(t, fx.fake.startIns[0].Brief, "The owner restarted")
}

// TestLongCallCard_YesAfterATakeBackIsTheOwnersRestart: taken back before the
// yes, or while the new session gets its place: the owner's own restart, with
// nothing handed to Watchman and the asks where the owner took them back.
func TestLongCallCard_YesAfterATakeBackIsTheOwnersRestart(t *testing.T) {
	for _, when := range []string{"before the yes", "start_in"} {
		t.Run(when, func(t *testing.T) {
			fx := newCheckinFx(t)
			ask := heldHandover(t, fx)
			takeBack := func() {
				exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
			}
			row, res := fx.yesOn(func() {
				if when == "before the yes" {
					takeBack()
					return
				}
				fx.fake.probe = func(at string) {
					if at == when {
						takeBack()
					}
				}
			})
			require.Equal(t, "applied", row.Status, row.Error)
			assert.Equal(t, []int64{res.SessionID}, fx.fake.launched)
			assert.Zero(t, fx.armedItself(res.SessionID))
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, fx.in))
			require.Len(t, fx.fake.startIns, 1)
			assert.Equal(t, when == "before the yes", fx.fake.startIns[0].HandOver == nil)
			assert.NotContains(t, res.Line, "Watchman")
			assert.NotContains(t, fx.fake.startIns[0].Brief, "handover_ask_id", "told of asks that stayed on the old session")
		})
	}
}

// byTarget hands fx.in to Watchman through its target and not by itself: a
// hand-over takes nothing from it, so every one of them succeeds.
func (fx *checkinFx) byTarget() {
	fx.t.Helper()
	exec(fx.t, fx.d, `DELETE FROM watchman_arming`)
	arm(fx.t, fx.d, "target", int64(fx.count(fmt.Sprintf(`SELECT target_id FROM terminal_sessions WHERE id = %d`, fx.in))))
}

// TestLongCallCard_YesAndACheckinUnderAnArmedTarget: a whole restart of a
// check-in, by its own path, gets in beside the yes. The first claim has the
// restart, whichever it is, and one agent runs. The check-in is another goal
// chat's: the apply lock keeps the writes of one chat apart, so it runs here
// without this chat's lock.
func TestLongCallCard_YesAndACheckinUnderAnArmedTarget(t *testing.T) {
	for name, at := range map[string]string{"the check-in first": "stop", "the yes first": "start_in", "the yes about to launch": "launch"} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.byTarget()
			exec(t, fx.d, `UPDATE projects SET folder_path = '/repo/acme-web' WHERE id = ?`, fx.wb)
			delete(fx.fake.runs, fx.idle)
			var checkin error
			row, res := fx.yesOn(func() {
				fx.fake.probe = func(got string) {
					if got != at {
						return
					}
					fx.fake.probe = nil
					fx.calls(watchmangoal.Activity{}) // stopped: no call is open
					delete(fx.fake.runs, fx.in)
					b := fx.checkin()
					b.GoalTargetID = fx.goal
					_, checkin = runRestart(context.Background(), fx.d, fx.fake.deps(),
						restartArgs{sessionArgs: sessionArgs{SessionID: fx.in}}, tools.Call{Binding: b})
					for _, id := range fx.fake.launched {
						fx.running(id, 7)
					}
				}
			})
			require.Len(t, fx.fake.launched, 1, "one agent for one work")
			if at == "stop" {
				assert.Equal(t, "failed", row.Status)
				assert.Contains(t, row.Error, fmt.Sprintf("#%d stopped, not started again: #%d runs in its worktree already", fx.in, fx.fake.launched[0]))
				return
			}
			require.Equal(t, "applied", row.Status, row.Error)
			assert.Equal(t, res.SessionID, fx.fake.launched[0])
			assert.ErrorContains(t, checkin, "less than 10 minutes ago")
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts WHERE cause = 'restart' AND ok = 1
				AND replaces_session_id = ? AND session_id = ?`, fx.in, res.SessionID))
		})
	}
}

// TestLongCallCard_YesGivesWayBeforeTheHandOver: another restart was claimed
// first, or the owner opened the stopped session: the yes makes no session, so
// the asks and the work stay with the stopped one, also when it stays handed
// over for its open work.
func TestLongCallCard_YesGivesWayBeforeTheHandOver(t *testing.T) {
	for name, tc := range map[string]struct {
		other func(fx *checkinFx)
		why   string
	}{
		"a claimed restart": {func(fx *checkinFx) { fx.claimedRestart(fx.in) }, "another session of its chain of restarts is starting"},
		"it runs again":     {func(fx *checkinFx) { fx.running(fx.in, 9) }, "runs again"},
		"the claims cannot be read": {func(fx *checkinFx) {
			exec(fx.t, fx.d, `ALTER TABLE watchman_starts RENAME TO starts_away`)
		}, "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			ask := heldHandover(t, fx)
			row, _ := fx.yesOn(func() {
				stop := false
				fx.fake.probe = func(at string) {
					switch {
					case at == "stop":
						stop = true
						if name == "a claimed restart" {
							tc.other(fx)
						}
					case stop && at == "run" && name == "it runs again":
						tc.other(fx)
					}
				}
				if name == "the claims cannot be read" {
					tc.other(fx)
				}
			})
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Error, tc.why)
			assert.Empty(t, fx.fake.startIns)
			assert.Equal(t, 1, fx.armedItself(fx.in))
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, fx.in))
		})
	}
}

// TestLongCallCard_YesPastADeadClaimAfterATakeBack: a claim was made, then the
// owner took the session back, so the claim's hand-over is refused, or its
// process died. The yes does not wait for it, and leaves no claim of its own:
// it is the owner's restart.
func TestLongCallCard_YesPastADeadClaimAfterATakeBack(t *testing.T) {
	fx := newCheckinFx(t)
	row, res := fx.yesOn(func() {
		fx.fake.probe = func(at string) {
			if at == "stop" {
				fx.claimedRestart(fx.in)
				exec(t, fx.d, `DELETE FROM watchman_arming`)
			}
		}
	})
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, []int64{res.SessionID}, fx.fake.launched)
	assert.Zero(t, fx.armedItself(res.SessionID))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts`), "only the other writer's claim")
}

// TestLongCallCard_YesBesideACheckinsRestart: a check-in claimed its restart of
// the stopped session before the yes did, and its replacement has the work: the
// yes starts nothing beside it.
func TestLongCallCard_YesBesideACheckinsRestart(t *testing.T) {
	const starting = "another session of its chain of restarts is starting"
	// checkinTook is the check-in's replacement: a row that has the work now.
	checkinTook := func(fx *checkinFx) (id int64) {
		id = newSession(fx.t, fx.d, fx.wb, "the check-in's", fx.goal)
		exec(fx.t, fx.d, `UPDATE watchman_starts SET session_id = ? WHERE replaces_session_id = ?`, id, fx.in)
		_, err := fx.d.HandOverCheckinRestart(fx.in, id)
		require.NoError(fx.t, err)
		return id
	}
	for name, tc := range map[string]struct {
		at    string // where the other restart gets in
		other func(fx *checkinFx)
		why   string
	}{
		"it took the work and starts": {"stop", func(fx *checkinFx) {
			fx.claimedRestart(fx.in)
			checkinTook(fx)
		}, starting},
		"it took the work and runs": {"stop", func(fx *checkinFx) {
			fx.claimedRestart(fx.in)
			fx.running(checkinTook(fx), 5)
			exec(fx.t, fx.d, `UPDATE watchman_starts SET ok = 1`)
		}, "runs in its worktree already"},
		"the host cannot be read": {"start_in", func(fx *checkinFx) {
			exec(fx.t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
			fx.fake.runErr = errors.New("the host is closed")
		}, "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			row, _ := fx.yesOn(func() {
				fx.fake.probe = func(at string) {
					if at == tc.at {
						tc.other(fx)
					}
				}
			})
			assert.Empty(t, fx.fake.launched, "no second agent for one work")
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Error, fmt.Sprintf("#%d stopped, not started again", fx.in))
			assert.Contains(t, row.Error, tc.why)
			assert.NotContains(t, row.Error, "the host is closed")
		})
	}
}

// TestLongCallCard_YesOfAKeptSessionLaunchFails: the stopped session stays
// handed over for its open work and the owner opens it again just before the
// launch: no agent starts beside it, and the claim ends as failed, naming the
// session that has the work.
func TestLongCallCard_YesOfAKeptSessionLaunchFails(t *testing.T) {
	fx := newCheckinFx(t)
	exec(t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'merge', 'round', 1, 'waiting_fix', ?)`, fx.wb, fx.in, stamp(time.Now()))
	row, res := fx.yesOn(func() {
		fx.fake.probe = func(at string) {
			if at == "launch" {
				fx.running(fx.in, 9)
			}
		}
	})
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Empty(t, fx.fake.launched)
	assert.Contains(t, res.Line, fmt.Sprintf("which did not start: #%d runs again", fx.in))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_starts WHERE failed = 1 AND session_id = ?`, res.SessionID))
}

// TestLongCallCard_YesAnotherClientLaunchedIt: another client launched the new
// session's row after the hand-over: it runs, so the restart is made.
func TestLongCallCard_YesAnotherClientLaunchedIt(t *testing.T) {
	fx := newCheckinFx(t)
	row, res := fx.yesOn(func() { fx.fake.launchErr = fmt.Errorf("launching: %w", watchmanact.ErrAlreadyRuns) })
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Contains(t, res.Line, fmt.Sprintf("Restarted session #%d as #%d", fx.in, res.SessionID))
	assert.NotContains(t, res.Line, "did not start")
}

// TestLongCallCard_CallEndsJustBeforeTheStop: the call the yes is for ends
// while the restart is prepared, after its first check: nothing is stopped.
func TestLongCallCard_CallEndsJustBeforeTheStop(t *testing.T) {
	fx := newCheckinFx(t)
	reads := 0
	row, _ := fx.yesOn(func() {
		fx.fake.activity = func(context.Context, int64) watchmangoal.Activity {
			if reads++; reads == 1 {
				return testsFor(130 * time.Minute)
			}
			return watchmangoal.Activity{Known: true}
		}
	})
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, watchmangoal.CallEnded(workNow), row.Error)
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
	assert.Equal(t, 1, fx.armedItself(fx.in))
}

// TestLongCallCard_YesHandOverFails: the new session cannot be handed over:
// its agent does not start and the work stays with the stopped one; when the
// launch fails after the hand-over, the row names the session it went to.
func TestLongCallCard_YesHandOverFails(t *testing.T) {
	t.Run("the hand-over", func(t *testing.T) {
		fx := newCheckinFx(t)
		row, _ := fx.yesOn(func() {
			exec(t, fx.d, `CREATE TRIGGER keep_arming BEFORE DELETE ON watchman_arming BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
		})
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, fmt.Sprintf("#%d stopped, not started again: its worktree could not be handed over", fx.in))
		assert.NotContains(t, row.Error, "disk")
		assert.Empty(t, fx.fake.launched)
		assert.Equal(t, 1, fx.armedItself(fx.in))
	})
	t.Run("the launch", func(t *testing.T) {
		fx := newCheckinFx(t)
		row, res := fx.yesOn(func() { fx.fake.launchErr = errors.New("no such directory") })
		require.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, fmt.Sprintf("#%d stopped; its work was handed over to #%d, which did not start", fx.in, res.SessionID), res.Line)
		assert.Equal(t, 1, fx.armedItself(res.SessionID))
	})
	t.Run("the arming cannot be read", func(t *testing.T) {
		fx := newCheckinFx(t)
		row, _ := fx.yesOn(func() { exec(t, fx.d, `ALTER TABLE watchman_arming RENAME TO arming_away`) })
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "nothing was stopped")
		assert.Empty(t, fx.fake.stops)
		assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_long_calls`), "asked again")
	})
}

// TestLongCallCard_ModelCannotSetTheArgument: a model's long_call_started_at is
// dropped, so its restart is an ordinary one, and is in no schema.
func TestLongCallCard_ModelCannotSetTheArgument(t *testing.T) {
	fx := newGoalFx(t)
	fx.calls(watchmangoal.Activity{Known: true})
	rc, err := fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.in, db.WatchmanLongCallArg: "2026-12-10T09:50:00Z"})
	appliedOn(t, rc, err, "a restart of the model")
	assert.NotContains(t, fx.action(rc.ActionID).ArgsJSON, db.WatchmanLongCallArg)
	assert.Len(t, fx.fake.startIns, 1)

	// Dropped before anything decodes it: of any type and in any case.
	for name, args := range map[string]map[string]any{
		"a number": {db.WatchmanLongCallArg: 5, db.WatchmanLongCallIDArg: []int{1}},
		"cased":    {"Long_Call_Started_At": "2026-12-10T09:50:00Z", "LONG_CALL_ID": "toolu_a"},
	} {
		fx := newGoalFx(t)
		fx.calls(watchmangoal.Activity{Known: true})
		args["session_id"] = fx.in
		rc, err := fx.callGoal(fx.reg, "restart_session", args)
		appliedOn(t, rc, err, name)
		assert.NotContains(t, strings.ToLower(fx.action(rc.ActionID).ArgsJSON), "long_call", name)
	}

	tl, ok := fx.reg.Get("restart_session")
	require.True(t, ok)
	schema, err := json.Marshal(tl.InputSchema)
	require.NoError(t, err)
	assert.NotContains(t, string(schema), "long_call")

	before := fx.count(`SELECT COUNT(*) FROM agent_actions`)
	_, err = fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.in, "force": true})
	require.Error(t, err, "any other unknown field is still refused")
	assert.Equal(t, before, fx.count(`SELECT COUNT(*) FROM agent_actions`))
}
