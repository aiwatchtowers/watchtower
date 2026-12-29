package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// throughParents are sub-sessions Watchman has only through fx.in: one with no
// target, one on a target outside the goal, and one below the first.
func throughParents(fx *checkinFx) []int64 {
	child := fx.subSession("fixtures", 0, fx.in)
	outside := fx.subSession("search fixtures", fx.other, fx.in)
	deep := fx.subSession("fixture data", 0, child)
	ids := []int64{child, outside, deep}
	for _, id := range ids {
		fx.running(id, 1)
	}
	return ids
}

func onlySpeaks(id, through int64) string {
	return fmt.Sprintf("session #%d is with Watchman only through session #%d: message it or answer its ask, "+
		"but do not stop, close or restart it", id, through)
}

// TestCheckin_MessageReachesSubSessionThroughParent: a check-in types to a
// sub-session Watchman has through its parent and answers its ask, with all
// three tools and at any depth (WATCHMAN-10).
func TestCheckin_MessageReachesSubSessionThroughParent(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.parked = func(int64, string) (string, bool, error) { return "", false, nil }
	for i, id := range throughParents(fx) {
		if i > 0 { // each its own check-in's budget
			exec(t, fx.d, `DELETE FROM agent_actions`)
		}
		for _, tool := range []string{"message_session", "watchman_agent_line"} {
			rc, err := fx.propose(context.Background(), tool, map[string]any{"session_id": id, "text": "run the billing tests"})
			appliedOn(t, rc, err, fmt.Sprintf("%s to #%d", tool, id))
		}
		assert.Equal(t, 2, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ? AND goal_armed = 1`, id))
		ask := newAsk(t, fx.d, fx.wb, id, "Which store?", "pick")
		exec(t, fx.d, `UPDATE owner_asks SET payload = ? WHERE id = ?`, storeQuestion, ask)
		before := fx.fake.answers
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask,
			"answer": map[string]any{"answers": []any{map[string]any{"id": "a", "labels": []string{"SQLite"}, "other": ""}}}})
		appliedOn(t, rc, err, fmt.Sprintf("answer_ask of #%d", id))
		assert.Equal(t, before+1, fx.fake.answers)
	}
}

// TestCheckin_MessageRefusedAfterParentTakenBack: the owner takes the parent
// back between the model's choice and the call, or while the call waits for
// its lock: the arming is read again and nothing is queued.
func TestCheckin_MessageRefusedAfterParentTakenBack(t *testing.T) {
	fx := newCheckinFx(t)
	sub := throughParents(fx)[0]
	back := fmt.Sprintf("session #%d is not handed to Watchman; report it", sub)
	b := fx.checkin()
	b.GoalTargetID = fx.goal
	require.NoError(t, speakSessionIn(context.Background(), fx.d, b, sub))
	exec(t, fx.d, `DELETE FROM watchman_arming`)
	require.ErrorContains(t, speakSessionIn(context.Background(), fx.d, b, sub), back)
	for _, tool := range []string{"message_session", "watchman_agent_line"} {
		fx.refused(t, tool, map[string]any{"session_id": sub, "text": "hello"}, back)
	}
	args, err := json.Marshal(map[string]any{"session_id": sub, "text": "hello", "reason": "the check-in found it"})
	require.NoError(t, err)
	_, err = fx.writeTool("message_session").Execute(context.Background(), fx.d, tools.Call{ActionID: 1, Args: args, Binding: b})
	require.ErrorContains(t, err, back)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestCheckin_RestartOfSubSessionThroughParentRefused: through its parent a
// sub-session gives a check-in no stop, no close and no restart (WATCHMAN-10,
// the owner's choice A). A refusal leaves no record and costs nothing of the
// budget: the turn's last write still goes. The same sub-session handed over
// by itself is stopped.
func TestCheckin_RestartOfSubSessionThroughParentRefused(t *testing.T) {
	fx := newCheckinFx(t)
	subs := throughParents(fx)
	for range CheckinBudget - 1 {
		newAction(t, fx.d, fx.conv, fx.wb, "message_session", checkinTurn, time.Now())
	}
	for _, id := range subs {
		for _, tool := range []string{"restart_session", "stop_session", "close_session"} {
			fx.refused(t, tool, map[string]any{"session_id": id}, onlySpeaks(id, fx.in))
		}
	}
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
	assert.Empty(t, fx.fake.closes)

	arm(t, fx.d, "session", subs[0])
	rc, err := fx.propose(context.Background(), "stop_session", map[string]any{"session_id": subs[0]})
	appliedOn(t, rc, err, "handed over by itself")
	assert.Len(t, fx.fake.stops, 1)
}

// TestCheckin_StopRefusedWhenOnlyTheParentIsLeft: the sub-session had its own
// hand-over when the check-in chose to stop it. Taken back in between, it is
// still covered through its parent, which gives no stop.
func TestCheckin_StopRefusedWhenOnlyTheParentIsLeft(t *testing.T) {
	fx := newCheckinFx(t)
	sub := throughParents(fx)[0]
	arm(t, fx.d, "session", sub)
	b := fx.checkin()
	b.GoalTargetID = fx.goal
	require.NoError(t, stillActs(context.Background(), fx.d, b, sub))
	exec(t, fx.d, `DELETE FROM watchman_arming WHERE ref_id = ?`, sub)
	require.ErrorContains(t, stillActs(context.Background(), fx.d, b, sub), onlySpeaks(sub, fx.in))
}

// TestCheckin_RestartNamesTheLiveSubSession: a restarted parent whose
// sub-session still works keeps its hand-over beside the new session's, and
// the result says why.
func TestCheckin_RestartNamesTheLiveSubSession(t *testing.T) {
	fx := newCheckinFx(t)
	sub := throughParents(fx)[0]
	fx.fake.stopExits = true
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "restarted")
	res := resultOf(t, rc)
	assert.Equal(t, fmt.Sprintf("Restarted session #%d as #%d; #%d stays handed to Watchman too, for its live sub-session or its open work (a review, merge or handover)",
		fx.in, res.SessionID, fx.in), res.Line)
	covered, err := fx.d.WatchmanItemCovered(sub, 0)
	require.NoError(t, err)
	assert.True(t, covered)
}
