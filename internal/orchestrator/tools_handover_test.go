package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// ready saves who merges (merge) and who approves the three documents for
// the fixture's project.
func (fx *toolFx) ready(merge string) {
	fx.t.Helper()
	now := time.Now()
	_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, "auto_merge", merge, now)
	require.NoError(fx.t, err)
	fx.reviewsSet()
}

// reviewsSet saves who approves the three documents, and nothing else.
func (fx *toolFx) reviewsSet() {
	fx.t.Helper()
	for _, key := range db.WatchmanReviewKeys {
		_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, key, "me", time.Now())
		require.NoError(fx.t, err)
	}
}

// armed is whether session has an arming row of its own.
func (fx *toolFx) armed(session int64) bool {
	fx.t.Helper()
	return fx.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, session) > 0
}

// switches are wb's Watchman learning (a watchman_workbenches row) and its
// Agent analytics.
func (fx *toolFx) switches(wb int64) [2]int {
	fx.t.Helper()
	return [2]int{
		fx.count(`SELECT COUNT(*) FROM watchman_workbenches WHERE workbench_id = ?`, wb),
		fx.count(`SELECT agent_analytics FROM projects WHERE id = ?`, wb),
	}
}

func refusalOf(t *testing.T, rc tools.Receipt) Refusal {
	t.Helper()
	require.NotNil(t, rc.Result, "a refusal carries its code: %+v", rc)
	raw, err := json.Marshal(rc.Result)
	require.NoError(t, err)
	var r Refusal
	require.NoError(t, json.Unmarshal(raw, &r))
	return r
}

func handOverCall(session int64) map[string]any {
	return map[string]any{"session_id": session, "goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}
}

// TestOrchestratorHandOver_AsksWhoMergesFirst: a project that has not chosen
// who merges is asked on the setup card; nothing is armed or turned on.
func TestOrchestratorHandOver_AsksWhoMergesFirst(t *testing.T) {
	fx := newToolFx(t)
	fx.reviewsSet()
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, "Choose who merges first", rc.Error)
	assert.Equal(t, Refusal{Code: RefusedMergeUnset, Open: OpenSetupCard, Line: "Choose who merges first"}, refusalOf(t, rc))
	assert.False(t, fx.armed(s))
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
	assert.Zero(t, fx.fake.handOvers, "the check refuses before HandOver")
}

// TestOrchestratorHandOver_AsksWhoApprovesFirst: a missing review choice is
// asked on the setup card while who merges is unset too, else in Project
// setup; the same for a start with `watchman`; a choice deleted after the
// check is HandOver's ErrReviewsUnset, the same answer, nothing armed.
func TestOrchestratorHandOver_AsksWhoApprovesFirst(t *testing.T) {
	const text = "Choose who approves the design, the spec and the plan first"
	fx := newToolFx(t)
	s := newSession(t, fx.d, fx.wb, "billing", 0)

	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, text, rc.Error)
	assert.Equal(t, Refusal{Code: RefusedReviewsUnset, Open: OpenSetupCard, Line: text}, refusalOf(t, rc))

	_, err = db.SetWatchmanProjectSetting(fx.d, fx.wb, "auto_merge", "off", time.Now())
	require.NoError(t, err)
	rc, err = fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	assert.Equal(t, Refusal{Code: RefusedReviewsUnset, Open: OpenProjectSetup, Line: text}, refusalOf(t, rc))

	rc, err = fx.call("start_project_session", map[string]any{"prompt": "fix the billing page",
		"watchman": map[string]any{"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, Refusal{Code: RefusedReviewsUnset, Open: OpenProjectSetup, Line: text}, refusalOf(t, rc))
	assert.Empty(t, fx.fake.starts, "a refused hand-over starts nothing")
	assert.Zero(t, fx.fake.handOvers)

	// Deleted between the check and HandOver's transaction.
	fx.reviewsSet()
	fx.fake.beforeWrite = func() error {
		_, err := fx.d.Exec(`DELETE FROM watchman_project_settings WHERE workbench_id = ? AND key = 'review_spec'`, fx.wb)
		return err
	}
	rc, err = fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, text, rc.Error)
	assert.Equal(t, Refusal{Code: RefusedReviewsUnset, Open: OpenProjectSetup, Line: text}, refusalOf(t, rc))
	assert.Equal(t, 1, fx.fake.handOvers)
	assert.False(t, fx.armed(s))
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
}

// TestOrchestratorHandOver_PassesSavedMerge: who merges deleted after the
// check is written back with the value the check read, never the default.
func TestOrchestratorHandOver_PassesSavedMerge(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("umbrella")
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.fake.beforeWrite = func() error {
		_, err := fx.d.Exec(`DELETE FROM watchman_project_settings WHERE workbench_id = ? AND key = 'auto_merge'`, fx.wb)
		return err
	}
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.True(t, fx.armed(s))
	var merge string
	require.NoError(t, fx.d.QueryRow(`SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = 'auto_merge'`, fx.wb).Scan(&merge))
	assert.Equal(t, "umbrella", merge)
}

// TestOrchestratorHandOver_FirstTurnsLearningOn: the project's first
// hand-over turns learning and analytics on, says so with the estimate and
// wakes the learner once; the second says nothing of it and wakes nothing.
func TestOrchestratorHandOver_FirstTurnsLearningOn(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	first := newSession(t, fx.d, fx.wb, "billing", target)
	second := newSession(t, fx.d, fx.wb, "web", 0)
	est, err := watchman.Estimate(context.Background(), fx.d, fx.fake.gitRunner(), fx.wb)
	require.NoError(t, err)

	rc, err := fx.call("hand_over", handOverCall(first))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	line := handOverOf(t, rc).Line
	assert.Contains(t, line, fmt.Sprintf("Handed #%d over to the Watchman", first))
	assert.Contains(t, line, "Watchman learning and Agent analytics are on for this project")
	assert.Contains(t, line, fmt.Sprintf("~%d decisions", est.Decisions))
	assert.Equal(t, [2]int{1, 1}, fx.switches(fx.wb))
	assert.Equal(t, 1, fx.fake.learnerWakes)
	assert.True(t, fx.armed(first))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM orchestrator_undo WHERE action_id = ? AND kind = 'hand_over'`, rc.ActionID))

	rc, err = fx.call("hand_over", handOverCall(second))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	line = handOverOf(t, rc).Line
	assert.Equal(t, fmt.Sprintf("Handed #%d over to the Watchman", second), line)
	assert.Equal(t, 1, fx.fake.learnerWakes)
	// A goal-less session got a target from the goal (made by the agent).
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM terminal_sessions s JOIN watchman_goals g ON g.target_id = s.target_id WHERE s.id = ?`, second))
}

func handOverOf(t *testing.T, rc tools.Receipt) handOverResult {
	t.Helper()
	raw, err := json.Marshal(rc.Result)
	require.NoError(t, err)
	var r handOverResult
	require.NoError(t, json.Unmarshal(raw, &r))
	return r
}

// TestOrchestratorHandOver_StaleTargetWritesNothing: the session's target
// moved between the tool's read and HandOver's write: nothing written, one
// HandOver call, the owner is asked to say it again.
func TestOrchestratorHandOver_StaleTargetWritesNothing(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	a := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	b := newTarget(t, fx.d, fx.wb, "feature/invoices", "todo")
	s := newSession(t, fx.d, fx.wb, "billing", a)
	fx.fake.beforeWrite = func() error {
		_, err := fx.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, b, s)
		return err
	}
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("#%d changed meanwhile — say it again", s), rc.Error)
	assert.Equal(t, RefusedStale, refusalOf(t, rc).Code)
	assert.Equal(t, 1, fx.fake.handOvers)
	assert.False(t, fx.armed(s))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals`))
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM orchestrator_undo`))
}

// TestOrchestratorHandOver_SyncWarningShown: what the arming effects could
// not do is on the action line; the hand-over stands.
func TestOrchestratorHandOver_SyncWarningShown(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.fake.syncRes = watchmangoal.SyncResult{SidecarError: "the guard file is read-only", HooksWarning: "acme-web: the git hooks cannot be installed"}
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	line := handOverOf(t, rc).Line
	assert.Contains(t, line, "the guard file is read-only")
	assert.Contains(t, line, "acme-web: the git hooks cannot be installed")
	assert.True(t, fx.armed(s))
}

// TestOrchestratorHandOver_TurnOnErrorArmsNothing: a turn-on write that
// fails inside the hand-over's transaction leaves learning, analytics and
// the arming as they were; a start with `watchman` whose turn-on plan fails
// starts no session.
func TestOrchestratorHandOver_TurnOnErrorArmsNothing(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	exec(t, fx.d, `CREATE TRIGGER analytics_fails BEFORE UPDATE OF agent_analytics ON projects
		BEGIN SELECT RAISE(ABORT, 'the analytics write failed'); END`)
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "the analytics write failed")
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
	assert.False(t, fx.armed(s))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals`))
	assert.Zero(t, fx.fake.learnerWakes)

	// The plan step (the estimate) fails: no session is started.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.fake.git = func(context.Context, string, ...string) ([]byte, error) {
		cancel()
		return nil, errors.New("killed")
	}
	raw, err := json.Marshal(map[string]any{"prompt": "fix the billing page", "reason": "asked",
		"watchman": map[string]any{"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}})
	require.NoError(t, err)
	rc, err = fx.reg.Propose(ctx, "start_project_session", raw, fx.binding(OriginMac, ""))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "the Watchman could not be turned on; nothing started")
	assert.Empty(t, fx.fake.starts)
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
}

// TestOrchestratorHandOver_RepeatAfterTurnOnCrash: a hand-over that dies
// before its commit leaves everything off; the owner's repeat turns both on
// and arms once.
func TestOrchestratorHandOver_RepeatAfterTurnOnCrash(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.fake.inWrite = func() error { return errors.New("the host closed") }
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
	assert.False(t, fx.armed(s))

	fx.fake.inWrite = nil
	rc, err = fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, [2]int{1, 1}, fx.switches(fx.wb))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_arming`))
	assert.Equal(t, 1, fx.fake.learnerWakes)
}

// TestOrchestratorStart_WatchmanRefusedStartsNothing: a start with
// `watchman` on a project without who merges starts nothing.
func TestOrchestratorStart_WatchmanRefusedStartsNothing(t *testing.T) {
	fx := newToolFx(t)
	rc, err := fx.call("start_project_session", map[string]any{"prompt": "fix the billing page",
		"watchman": map[string]any{"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, RefusedReviewsUnset, refusalOf(t, rc).Code)
	assert.Equal(t, OpenSetupCard, refusalOf(t, rc).Open)
	assert.Empty(t, fx.fake.starts)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM terminal_sessions`))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_arming`))
}

// TestOrchestratorStart_HandOverFailureKeepsSession: a start whose hand-over
// fails keeps the started session and says why it was not handed over; a
// start whose hand-over passes arms the new session.
func TestOrchestratorStart_HandOverFailureKeepsSession(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	watch := map[string]any{"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}
	fx.fake.beforeWrite = func() error { return errors.New("the disk is full") }
	rc, err := fx.call("start_project_session", map[string]any{"prompt": "fix the billing page", "watchman": watch})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res := resultOf(t, rc)
	require.Positive(t, res.SessionID)
	assert.Equal(t, fmt.Sprintf("#%d started, not handed over: the disk is full", res.SessionID), res.Line)
	assert.False(t, fx.armed(res.SessionID))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ?`, res.SessionID))

	fx.fake.beforeWrite = nil
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	rc, err = fx.call("start_project_session", map[string]any{"target_id": target, "watchman": watch})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res = resultOf(t, rc)
	assert.True(t, fx.armed(res.SessionID))
	assert.Contains(t, res.Line, fmt.Sprintf("Started session #%d and handed it over to the Watchman", res.SessionID))
	g, err := watchmangoal.Get(context.Background(), fx.d, target)
	require.NoError(t, err)
	assert.Equal(t, "The billing page ships", g.Goal)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM orchestrator_undo WHERE action_id = ? AND kind = 'hand_over'`, rc.ActionID))
}

// TestOrchestratorTakeBack_UndoUntil: a take-back's result says until when
// it can be undone: its TakenAt plus the kept 38 seconds.
func TestOrchestratorTakeBack_UndoUntil(t *testing.T) {
	fx := newToolFx(t)
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	arm(t, fx.d, "session", s)
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res := handOverOf(t, rc)
	require.NotNil(t, res.TakenAt)
	require.NotNil(t, res.UndoUntil)
	assert.Equal(t, res.TakenAt.Add(db.WatchmanTakebackKeep), *res.UndoUntil)
	assert.Equal(t, 38*time.Second, res.UndoUntil.Sub(*res.TakenAt))
	assert.Equal(t, fmt.Sprintf("Took #%d back from the Watchman", s), res.Line)
	assert.False(t, fx.armed(s))
	var after string
	require.NoError(t, fx.d.QueryRow(`SELECT after_json FROM orchestrator_undo WHERE action_id = ? AND kind = 'take_back'`, rc.ActionID).Scan(&after))
	assert.Contains(t, after, fmt.Sprintf(`"session_id":%d`, s))

	rc, err = fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "was not handed to Watchman")
}

// TestOrchestratorSetGoal_StaleRetriesOnce: a goal changed between the read
// and the write is read again and written once more; changed twice, the
// owner is asked to say it again; a repeated criterion is refused with its
// text.
func TestOrchestratorSetGoal_StaleRetriesOnce(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	ownerEdit := func() error {
		g, err := watchmangoal.Get(context.Background(), fx.d, target)
		rev := g.Revision
		if err != nil {
			rev = 0
		}
		_, err = watchmangoal.Set(context.Background(), fx.d, watchmangoal.SetRequest{TargetID: target, Goal: "The owner's goal",
			Criteria: []string{"the owner's criterion"}, By: "owner_ui", Revision: rev})
		return err
	}
	args := func() map[string]any {
		return map[string]any{"target_id": target, "goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}
	}

	edits := 0
	fx.fake.beforeWrite = func() error {
		edits++
		if edits == 1 {
			return ownerEdit()
		}
		return nil
	}
	rc, err := fx.call("set_goal", args())
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	g, err := watchmangoal.Get(context.Background(), fx.d, target)
	require.NoError(t, err)
	assert.Equal(t, "The billing page ships", g.Goal)
	assert.Equal(t, 2, g.Revision)
	assert.Equal(t, 2, edits, "read again and written once more")
	var before string
	require.NoError(t, fx.d.QueryRow(`SELECT before_json FROM orchestrator_undo WHERE action_id = ? AND kind = 'set_goal'`, rc.ActionID).Scan(&before))
	assert.Contains(t, before, "The owner's goal", "the undo restores what the write replaced")

	fx.fake.beforeWrite = ownerEdit
	rc, err = fx.call("set_goal", args())
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("#%d changed meanwhile — say it again", target), rc.Error)
	g, err = watchmangoal.Get(context.Background(), fx.d, target)
	require.NoError(t, err)
	assert.Equal(t, "The owner's goal", g.Goal)

	fx.fake.beforeWrite = nil
	rc, err = fx.call("set_goal", map[string]any{"target_id": target, "goal": "x", "criteria": []string{"same", "same"}})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "Criterion repeats")
}

// TestWATCHMAN04_OrchestratorTurnsOnOnlyByHandOver: no other orchestrator
// tool turns learning or analytics on or off; a hand-over turns on only its
// own workbench's; one refused by the D22 check turns nothing on.
func TestWATCHMAN04_OrchestratorTurnsOnOnlyByHandOver(t *testing.T) {
	fx := newToolFx(t)
	other, err := fx.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	armedOne := newSession(t, fx.d, fx.wb, "web", 0)
	arm(t, fx.d, "session", armedOne)
	fx.running(s, 1)
	ask := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")

	// Refused by D22: nothing turns on.
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))

	fx.ready("off")
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"start_project_session", map[string]any{"prompt": "fix the billing page"}},
		{"message_session", map[string]any{"session_id": s, "text": "run the billing tests"}},
		{"answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "ship it"}}},
		{"set_goal", map[string]any{"target_id": target, "goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}},
		{"take_back", map[string]any{"session_id": armedOne}},
		{"restart_session", map[string]any{"session_id": s}},
		{"stop_session", map[string]any{"session_id": s}},
	} {
		rc, err := fx.call(c.tool, c.args)
		require.NoError(t, err, c.tool)
		require.Equal(t, "applied", rc.Status, "%s: %s", c.tool, rc.Error)
		assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb), c.tool)
		assert.Equal(t, [2]int{0, 0}, fx.switches(other), c.tool)
	}

	// On, then every other tool leaves both on.
	fresh := newSession(t, fx.d, fx.wb, "api", 0)
	rc, err = fx.call("hand_over", handOverCall(fresh))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, [2]int{1, 1}, fx.switches(fx.wb))
	assert.Equal(t, [2]int{0, 0}, fx.switches(other), "another workbench is untouched")
	rc, err = fx.call("take_back", map[string]any{"session_id": fresh})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, [2]int{1, 1}, fx.switches(fx.wb), "a take-back turns nothing off")
	assert.Equal(t, [2]int{0, 0}, fx.switches(other))
	rc, err = fx.call("set_goal", map[string]any{"target_id": target, "goal": "The invoices page ships", "criteria": []string{"the invoice tests pass"}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, [2]int{1, 1}, fx.switches(fx.wb), "a goal edit turns nothing off")
	rc, err = fx.call("hand_over", handOverCall(newSession(t, fx.d, fx.wb, "docs", 0)))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, [2]int{1, 1}, fx.switches(fx.wb), "a later hand-over turns nothing off")
	assert.Equal(t, [2]int{0, 0}, fx.switches(other))
}

// TestOrchestratorTakeBack_TargetStillCovers: a session armed both on its
// own and through its target loses only its own row, and the line says the
// target still hands it to the Watchman; one covered only through its target
// is refused with that target named, and stays armed.
func TestOrchestratorTakeBack_TargetStillCovers(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	arm(t, fx.d, "target", target)
	arm(t, fx.d, "session", s)
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Took #%d's own hand-over back; target #%d still hands it to the Watchman — take the target back on its panel", s, target),
		handOverOf(t, rc).Line)
	assert.False(t, fx.armed(s))

	rc, err = fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("#%d is handed to the Watchman through target #%d — take the target back on its panel", s, target), rc.Error)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'target' AND ref_id = ?`, target))
}

// TestOrchestratorTakeBack_FinishedHasNoUndo: a finished session is taken
// back without an undo window, since UndoTakeBack refuses it.
func TestOrchestratorTakeBack_FinishedHasNoUndo(t *testing.T) {
	fx := newToolFx(t)
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	arm(t, fx.d, "session", s)
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T09:00:00Z' WHERE id = ?`, s)
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res := handOverOf(t, rc)
	assert.Nil(t, res.UndoUntil)
	assert.False(t, fx.armed(s))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM orchestrator_undo WHERE action_id = ?`, rc.ActionID))
}

// TestOrchestratorWrites_ProjectCheckedInTheWrite: a session or a target
// moved to another project between the tool's check and its write is not
// written: hand_over arms nothing, take_back leaves the arming, set_goal
// leaves the goal.
func TestOrchestratorWrites_ProjectCheckedInTheWrite(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	other, err := fx.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	move := func(table string, id int64) func() error {
		return func() error {
			_, err := fx.d.Exec(`UPDATE `+table+` SET project_id = ? WHERE id = ?`, other, id)
			return err
		}
	}

	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.fake.beforeWrite = move("terminal_sessions", s)
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("there is no session #%d in this project", s), rc.Error)
	assert.False(t, fx.armed(s))

	armedOne := newSession(t, fx.d, fx.wb, "web", 0)
	arm(t, fx.d, "session", armedOne)
	fx.fake.beforeWrite = move("terminal_sessions", armedOne)
	rc, err = fx.call("take_back", map[string]any{"session_id": armedOne})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("there is no session #%d in this project", armedOne), rc.Error)
	assert.True(t, fx.armed(armedOne))

	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	fx.fake.beforeWrite = move("targets", target)
	rc, err = fx.call("set_goal", map[string]any{"target_id": target, "goal": "The billing page ships", "criteria": []string{"the billing tests pass"}})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("there is no target #%d in this project", target), rc.Error)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals WHERE target_id = ?`, target))
}

// TestOrchestratorHandOver_ReviewRemovedUnderTargetArmsNothing: a session
// covered through its armed target, whose review choice is removed after the
// check, gets no arming row of its own.
func TestOrchestratorHandOver_ReviewRemovedUnderTargetArmsNothing(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	arm(t, fx.d, "target", target)
	fx.fake.beforeWrite = func() error {
		_, err := fx.d.Exec(`DELETE FROM watchman_project_settings WHERE workbench_id = ? AND key = 'review_spec'`, fx.wb)
		return err
	}
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, RefusedReviewsUnset, refusalOf(t, rc).Code)
	assert.Equal(t, db.ErrReviewsUnset.Error(), rc.Error)
	assert.False(t, fx.armed(s))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals`))
}

// TestOrchestratorHandOver_UndoRecordsTheArming: the undo row says whether
// this hand-over made the session's arming row, and its armed_at, so an
// undo never removes a row another hand-over made.
func TestOrchestratorHandOver_UndoRecordsTheArming(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	after := func(action int64) map[string]any {
		var raw string
		require.NoError(t, fx.d.QueryRow(`SELECT after_json FROM orchestrator_undo WHERE action_id = ?`, action).Scan(&raw))
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &m))
		return m
	}
	armedAt := func(s int64) time.Time {
		var at string
		require.NoError(t, fx.d.QueryRow(`SELECT armed_at FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, s).Scan(&at))
		ts, err := time.Parse(time.RFC3339Nano, at)
		require.NoError(t, err)
		return ts
	}

	s := newSession(t, fx.d, fx.wb, "billing", 0)
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	a := after(rc.ActionID)
	assert.Equal(t, true, a["arming_inserted"])
	at, err := time.Parse(time.RFC3339Nano, a["armed_at"].(string))
	require.NoError(t, err)
	assert.True(t, at.Equal(armedAt(s)))

	rc, err = fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	a = after(rc.ActionID)
	assert.Equal(t, false, a["arming_inserted"], "the row was there before")
	at, err = time.Parse(time.RFC3339Nano, a["armed_at"].(string))
	require.NoError(t, err)
	assert.True(t, at.Equal(armedAt(s)), "a re-arm keeps armed_at")
}

// TestOrchestratorHandOver_HooksMissingShown: a session left without the git
// guard, or arming whose guard state could not be read, says so on the line.
func TestOrchestratorHandOver_HooksMissingShown(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.fake.syncRes = watchmangoal.SyncResult{Hooks: map[int64]watchmangoal.HookProblem{s: watchmangoal.HooksFailed}}
	rc, err := fx.call("hand_over", handOverCall(s))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Contains(t, handOverOf(t, rc).Line, fmt.Sprintf("Watchman's git guard is not set up in #%d's folder yet", s))

	s2 := newSession(t, fx.d, fx.wb, "web", 0)
	fx.fake.syncRes = watchmangoal.SyncResult{HooksUnknown: true}
	rc, err = fx.call("hand_over", handOverCall(s2))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Contains(t, handOverOf(t, rc).Line, fmt.Sprintf("Watchman's git guard is not set up in #%d's folder yet", s2))
}

// TestOrchestratorStart_TurnOnWriteFailsKeepsSession: a start with
// `watchman` whose learning or analytics write fails in the hand-over keeps
// the started session, says why on one line, and arms and turns on nothing.
func TestOrchestratorStart_TurnOnWriteFailsKeepsSession(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	exec(t, fx.d, `CREATE TRIGGER analytics_fails BEFORE UPDATE OF agent_analytics ON projects
		BEGIN SELECT RAISE(ABORT, 'the analytics write failed'); END`)
	rc, err := fx.call("start_project_session", map[string]any{"prompt": "fix the billing page",
		"watchman": map[string]any{"goal": "The billing page ships", "criteria": []string{"the billing tests pass"}}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res := resultOf(t, rc)
	require.Positive(t, res.SessionID)
	assert.Regexp(t, fmt.Sprintf(`^#%d started, not handed over: .*the analytics write failed$`, res.SessionID), res.Line)
	assert.False(t, fx.armed(res.SessionID))
	assert.Equal(t, [2]int{0, 0}, fx.switches(fx.wb))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals`))
	assert.Zero(t, fx.fake.learnerWakes)
}

// TestOrchestratorTakeBack_FinishedStillCoveredByTarget: a finished session
// whose own row is taken back while an armed target above it still
// authorizes its open work is said to stay with the Watchman.
func TestOrchestratorTakeBack_FinishedStillCoveredByTarget(t *testing.T) {
	fx := newToolFx(t)
	parent := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	child := newTarget(t, fx.d, fx.wb, "feature/billing-ui", "in_progress")
	exec(t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, parent, child)
	s := newSession(t, fx.d, fx.wb, "billing", child)
	arm(t, fx.d, "target", parent)
	arm(t, fx.d, "session", s)
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T09:00:00Z' WHERE id = ?`, s)
	openItem(t, fx, s, child, "merge")
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Took #%d's own hand-over back; target #%d still hands it to the Watchman — take the target back on its panel", s, parent),
		handOverOf(t, rc).Line)
	assert.Nil(t, handOverOf(t, rc).UndoUntil)
}

// TestOrchestratorTakeBack_TargetOnlyReadInTheTakeBack: the target that
// covers a session without its own row is read for that session alone, so a
// bad arming row elsewhere neither hides it nor is swallowed.
func TestOrchestratorTakeBack_TargetOnlyReadInTheTakeBack(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	arm(t, fx.d, "target", target)
	other := newSession(t, fx.d, fx.wb, "web", 0)
	exec(t, fx.d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, 'garbage', 'cli')`, other)
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("#%d is handed to the Watchman through target #%d — take the target back on its panel", s, target), rc.Error)
}

// TestOrchestratorSetGoal_CancelledWritesNothing: a request cancelled inside
// the goal's transaction, after the project check, leaves the goal unwritten.
func TestOrchestratorSetGoal_CancelledWritesNothing(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.fake.inWrite = func() error { cancel(); return nil }
	raw, err := json.Marshal(map[string]any{"target_id": target, "goal": "The billing page ships",
		"criteria": []string{"the billing tests pass"}, "reason": "asked"})
	require.NoError(t, err)
	rc, err := fx.reg.Propose(ctx, "set_goal", raw, fx.binding(OriginMac, ""))
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals WHERE target_id = ?`, target))
}

// openItem stores a queued item of kind on session and target.
func openItem(t *testing.T, fx *toolFx, session, target int64, kind string) {
	t.Helper()
	exec(t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, ?, ?, 'target', ?, 'queued', '2026-12-10T09:00:00Z')`, fx.wb, session, target, kind, target)
}

// finishedWithHandover is a finished session on an armed source target with
// its own arming row and, as its only work left, a hand-over to dest.
func finishedWithHandover(t *testing.T, fx *toolFx) (s, source, dest int64) {
	t.Helper()
	source = newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	dest = newTarget(t, fx.d, fx.wb, "feature/billing-ui", "todo")
	s = newSession(t, fx.d, fx.wb, "billing", source)
	arm(t, fx.d, "target", source)
	arm(t, fx.d, "session", s)
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T09:00:00Z' WHERE id = ?`, s)
	openItem(t, fx, s, dest, "handover")
	return s, source, dest
}

// TestOrchestratorTakeBack_HandoverSourceDoesNotCover: the next session of a
// hand-over starts only under its destination's arming, so an armed source
// target is not named.
func TestOrchestratorTakeBack_HandoverSourceDoesNotCover(t *testing.T) {
	fx := newToolFx(t)
	s, _, _ := finishedWithHandover(t, fx)
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Took #%d back from the Watchman", s), handOverOf(t, rc).Line)
}

// TestOrchestratorTakeBack_HandoverDestinationCovers: an armed destination
// keeps the hand-over going, so it is the target named.
func TestOrchestratorTakeBack_HandoverDestinationCovers(t *testing.T) {
	fx := newToolFx(t)
	s, _, dest := finishedWithHandover(t, fx)
	arm(t, fx.d, "target", dest)
	rc, err := fx.call("take_back", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Took #%d's own hand-over back; target #%d still hands it to the Watchman — take the target back on its panel", s, dest),
		handOverOf(t, rc).Line)
}
