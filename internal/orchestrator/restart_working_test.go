package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/tools"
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
// check-in's restart, unless the stall watch parked the session; the owner's
// turn restarts it either way.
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
	t.Run("a stall that cannot be read", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
		exec(t, fx.d, `ALTER TABLE watchman_stalls RENAME TO watchman_stalls_away`)
		_, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
		require.Error(t, err)
		assert.Empty(t, fx.fake.stops)
	})
	t.Run("parked stall", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.calls(testsFor(14 * time.Minute))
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

// longCallCard is the stall watch's card of session's call begun at started.
func (fx *goalFx) longCallCard(session int64, started time.Time) int64 {
	fx.t.Helper()
	args, err := json.Marshal(map[string]any{"session_id": session, "reason": "Restart?",
		db.WatchmanLongCallArg: db.WatchmanLongCallTime(started)})
	require.NoError(fx.t, err)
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
	for name, tc := range map[string]struct {
		prepare func(fx *goalFx)
		want    string
	}{
		"ended":        {func(fx *goalFx) { fx.calls(watchmangoal.Activity{Known: true}) }, ended},
		"a newer call": {func(fx *goalFx) { fx.calls(testsFor(time.Minute)) }, ended},
		"agent exited": {func(fx *goalFx) { delete(fx.fake.runs, fx.in) }, ended},
		"another run": {func(fx *goalFx) {
			fx.fake.runs[fx.in] = askanswer.LiveRun{SessionID: fx.in, Run: 9, Agent: "claude", StartedAt: workNow.Add(-time.Minute)}
		}, ended},
		"session deleted": {func(fx *goalFx) { exec(fx.t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, fx.in) }, "is gone, nothing to restart"},
		"not readable":    {func(fx *goalFx) { fx.calls(watchmangoal.Activity{}) }, "nothing was stopped"},
		"host does not answer": {func(fx *goalFx) {
			fx.fake.runErr = errors.New("no host")
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalFx(t)
			fx.calls(testsFor(130 * time.Minute))
			card := fx.longCallCard(fx.in, workNow.Add(-130*time.Minute))
			tc.prepare(fx)
			row := fx.yes(card)
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Error, tc.want)
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
		})
	}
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

	tl, ok := fx.reg.Get("restart_session")
	require.True(t, ok)
	schema, err := json.Marshal(tl.InputSchema)
	require.NoError(t, err)
	assert.NotContains(t, string(schema), db.WatchmanLongCallArg)

	before := fx.count(`SELECT COUNT(*) FROM agent_actions`)
	_, err = fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.in, "force": true})
	require.Error(t, err, "any other unknown field is still refused")
	assert.Equal(t, before, fx.count(`SELECT COUNT(*) FROM agent_actions`))
}
