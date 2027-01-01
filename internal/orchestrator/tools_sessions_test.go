package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	_ "watchtower/internal/harness/all" // the registry's agents
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/tools"
)

// childTarget is a target under fx's goal.
func (fx *goalFx) childTarget(text string) int64 {
	fx.t.Helper()
	return exec(fx.t, fx.d, `INSERT INTO targets (text, period_start, period_end, status, project_id, parent_id)
		VALUES (?, '2026-12-01', '2026-12-31', 'todo', ?, ?)`, text, fx.wb, fx.goal)
}

// subSession is a session of fx's project on target (0 = none) started by
// parent.
func (fx *goalFx) subSession(title string, target, parent int64) int64 {
	fx.t.Helper()
	id := newSession(fx.t, fx.d, fx.wb, title, target)
	exec(fx.t, fx.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	return id
}

// inTree reports whether session id is in the goal's tree.
func (fx *goalFx) inTree(id int64) bool {
	fx.t.Helper()
	tree, err := fx.d.GoalSessionTree(context.Background(), fx.goal)
	require.NoError(fx.t, err)
	for _, s := range tree {
		if s.ID == id {
			return true
		}
	}
	return false
}

func (fx *goalFx) parentOf(id int64) int64 {
	fx.t.Helper()
	return int64(fx.count(`SELECT COALESCE(parent_session_id, 0) FROM terminal_sessions WHERE id = ?`, id))
}

// lastStartParent is the parent the last start asked the host for.
func (fx *goalFx) lastStartParent() int64 {
	fx.t.Helper()
	require.NotEmpty(fx.t, fx.fake.starts)
	return fx.fake.starts[len(fx.fake.starts)-1].ParentSessionID
}

// TestStartFromGoal_ParentIsTheRoot: with no parent_session_id the goal
// chat's start goes under the tree's oldest live root — a root being one
// with no parent in the tree (none, or a session outside it); finished,
// failed and being-deleted rows are not live, nor is one the host does not
// run — and lands in the tree, a prompt-only start included. A tree with
// nothing live gives no parent: a target under the goal still puts the
// session in the tree, a prompt-only start is refused, nothing started.
func TestStartFromGoal_ParentIsTheRoot(t *testing.T) {
	fx := newGoalFx(t)
	child := fx.childTarget("feature/billing-ui")
	sub := fx.subSession("billing sub", 0, fx.in) // in the tree by its parent, not a root
	// outsideParent's child is a root of the goal's tree: its parent is
	// outside it.
	outsideParent := newSession(t, fx.d, fx.wb, "search helper", fx.other)
	rootByTarget := fx.subSession("billing from search", child, outsideParent)
	laterRoot := newSession(t, fx.d, fx.wb, "billing later", child)
	fx.running(rootByTarget, 1)
	fx.running(laterRoot, 1)
	require.True(t, fx.inTree(sub))
	require.True(t, fx.inTree(rootByTarget))

	rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"target_id": child})
	appliedOn(t, rc, err, "with a live root")
	assert.Equal(t, fx.in, fx.lastStartParent(), "the oldest live root")
	res := resultOf(t, rc)
	assert.Equal(t, fmt.Sprintf("Started session #%d under #%d", res.SessionID, fx.in), res.Line)
	assert.Equal(t, fx.in, fx.parentOf(res.SessionID))

	rc, err = fx.callGoal(fx.reg, "start_project_session", map[string]any{"prompt": "look at the logs"})
	appliedOn(t, rc, err, "prompt-only")
	assert.Equal(t, fx.in, fx.lastStartParent())
	assert.True(t, fx.inTree(resultOf(t, rc).SessionID), "a prompt-only start joins the tree by its parent")

	// The oldest root finishes, the next fails, the next is being deleted:
	// the oldest root still live is the one whose parent is outside the tree.
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-02T00:00:00Z' WHERE id = ?`, fx.in)
	rc, err = fx.callGoal(fx.reg, "start_project_session", map[string]any{"prompt": "go on"})
	appliedOn(t, rc, err, "first root finished")
	assert.Equal(t, rootByTarget, fx.lastStartParent())

	exec(t, fx.d, `UPDATE terminal_sessions SET agent_failed_at = '2026-12-02T00:00:00Z' WHERE id = ?`, rootByTarget)
	rc, err = fx.callGoal(fx.reg, "start_project_session", map[string]any{"prompt": "go on"})
	appliedOn(t, rc, err, "second root failed")
	assert.Equal(t, laterRoot, fx.lastStartParent())

	// No live root left: the last one is being deleted (its children, now
	// roots, are reached and live until they finish too), the rest finished.
	exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-02T00:00:00Z' WHERE id = ?`, laterRoot)
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-02T00:00:00Z' WHERE id <> ? AND agent_failed_at IS NULL`, laterRoot)
	starts := len(fx.fake.starts)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go on"},
		"this goal has no running session to start under; give a target under the goal")
	assert.Len(t, fx.fake.starts, starts, "a refused start starts nothing")

	rc, err = fx.callGoal(fx.reg, "start_project_session", map[string]any{"target_id": fx.goal})
	appliedOn(t, rc, err, "no live root, a target under the goal")
	assert.Zero(t, fx.lastStartParent(), "no live root: no parent")
	res = resultOf(t, rc)
	assert.Equal(t, fmt.Sprintf("Started session #%d", res.SessionID), res.Line)
	assert.True(t, fx.inTree(res.SessionID), "its target puts it in the tree")
}

// TestStartFromGoal_ParentOutsideTreeRefused: a parent_session_id outside
// the goal's tree is refused, one of another project is not found, both
// before any row; one in the tree is the parent as asked, a sub-session
// included.
func TestStartFromGoal_ParentOutsideTreeRefused(t *testing.T) {
	fx := newGoalFx(t)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go", "parent_session_id": fx.out}, notInTree(fx.out))
	otherWb := newWorkbench(t, fx.d)
	foreign := newSession(t, fx.d, otherWb, "elsewhere", 0)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go", "parent_session_id": foreign},
		fmt.Sprintf("there is no session #%d in this project", foreign))
	assert.Empty(t, fx.fake.starts)

	sub := fx.subSession("billing sub", 0, fx.in)
	rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"prompt": "go", "parent_session_id": sub})
	appliedOn(t, rc, err, "a parent in the tree")
	assert.Equal(t, sub, fx.lastStartParent())
	assert.True(t, fx.inTree(resultOf(t, rc).SessionID))
}

// TestStartFromGoal_WatchmanArgRefused: the start has no hand-over argument
// (a hand-over is the session strip's Watchman button, #3058): a `watchman`
// key is refused by the input schema, whatever else the start names, and
// nothing starts.
func TestStartFromGoal_WatchmanArgRefused(t *testing.T) {
	fx := newGoalFx(t)
	for _, args := range []map[string]any{
		{"target_id": fx.goal, "watchman": map[string]any{"goal": "ship"}},
		{"prompt": "go", "watchman": map[string]any{"goal": "ship"}},
		{"prompt": "go", "parent_session_id": fx.in, "watchman": map[string]any{"goal": "ship"}},
	} {
		fx.refusedOnGoal("start_project_session", args, `validating root: unexpected additional properties ["watchman"]`)
	}
	assert.Empty(t, fx.fake.starts)
}

// TestStartFromGoal_StaleRootIsNoParent: a root the tree calls running that
// the host does not run (its run ended without the row hearing) is no
// parent: the start goes under the next live root, and with none live a
// prompt-only start is refused.
func TestStartFromGoal_StaleRootIsNoParent(t *testing.T) {
	fx := newGoalFx(t)
	later := newSession(t, fx.d, fx.wb, "billing later", fx.goal)
	fx.running(later, 1)
	delete(fx.fake.runs, fx.in)
	rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"prompt": "go"})
	appliedOn(t, rc, err, "a live root after a stale one")
	assert.Equal(t, later, fx.lastStartParent())

	delete(fx.fake.runs, later)
	starts := len(fx.fake.starts)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go"},
		"this goal has no running session to start under; give a target under the goal")
	assert.Len(t, fx.fake.starts, starts)
}

// TestStartFromGoal_LivenessUnknownRefused: the host cannot be read, so the
// default parent cannot be told: the start is refused before any row, a
// target-bound one too; nothing started.
func TestStartFromGoal_LivenessUnknownRefused(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.runErr = errors.New("session host socket timed out")
	for _, args := range []map[string]any{{"prompt": "go"}, {"target_id": fx.goal}} {
		fx.refusedOnGoal("start_project_session", args,
			"can't tell which sessions run now; try again once the session host is up")
	}
	assert.Empty(t, fx.fake.starts)
}

// TestStartFromGoal_FallsBackToLiveChild: the root finished but its child
// runs: the start goes under that child (the oldest live session of the
// tree), and lands in the tree.
func TestStartFromGoal_FallsBackToLiveChild(t *testing.T) {
	fx := newGoalFx(t)
	child := fx.subSession("billing sub", 0, fx.in)
	later := fx.subSession("billing sub 2", 0, fx.in)
	fx.running(child, 2)
	fx.running(later, 3)
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-02T00:00:00Z' WHERE id = ?`, fx.in)
	rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"prompt": "go on"})
	appliedOn(t, rc, err, "a live child under a finished root")
	assert.Equal(t, child, fx.lastStartParent())
	res := resultOf(t, rc)
	assert.Equal(t, child, fx.parentOf(res.SessionID))
	assert.True(t, fx.inTree(res.SessionID))
}

// TestStartFromGoal_TargetStartNoLiveRootNoParent: the root finished, six
// of its sub-sessions run. A start on a target under the goal takes no
// parent (its target keeps it in the tree), so the limit does not apply; a
// prompt-only start falls back to the oldest live sub-session and is
// refused by the limit, nothing started.
func TestStartFromGoal_TargetStartNoLiveRootNoParent(t *testing.T) {
	fx := newGoalFx(t)
	for i := range tools.MaxLiveSubSessions {
		id := fx.subSession(fmt.Sprintf("sub %d", i), 0, fx.in)
		exec(t, fx.d, `UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, id)
		fx.running(id, 1)
	}
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-02T00:00:00Z' WHERE id = ?`, fx.in)

	rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"target_id": fx.childTarget("feature/billing-ui")})
	appliedOn(t, rc, err, "a target under the goal, no live root")
	assert.Zero(t, fx.lastStartParent())
	res := resultOf(t, rc)
	assert.Zero(t, fx.parentOf(res.SessionID))
	assert.True(t, fx.inTree(res.SessionID), "its target puts it in the tree")

	starts := len(fx.fake.starts)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go"},
		fmt.Sprintf("limit: %d sub-sessions are live under #%d", tools.MaxLiveSubSessions, fx.in))
	assert.Len(t, fx.fake.starts, starts)
}

// TestStartFromGoal_SubSessionLimits: the goal chat's start keeps
// start_session's limits (tools.SubSessionLimits): no parent three deep
// under its root, and no seventh live sub-session under one root, the
// default parent's or one asked for; nothing started.
func TestStartFromGoal_SubSessionLimits(t *testing.T) {
	fx := newGoalFx(t)
	s1 := fx.subSession("level 1", 0, fx.in)
	s2 := fx.subSession("level 2", 0, s1)
	s3 := fx.subSession("level 3", 0, s2)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go", "parent_session_id": s3},
		fmt.Sprintf("limit: sub-sessions nest at most %d deep; #%d is 3 deep under #%d.", tools.MaxSubSessionDepth, s3, fx.in))
	assert.Empty(t, fx.fake.starts)

	// s1..s3 are starting (live); three more running make six under fx.in.
	for i := range 3 {
		id := fx.subSession(fmt.Sprintf("more %d", i), 0, fx.in)
		exec(t, fx.d, `UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, id)
		fx.running(id, 1)
	}
	want := fmt.Sprintf("limit: %d sub-sessions are live under #%d", tools.MaxLiveSubSessions, fx.in)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go"}, want)
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go", "parent_session_id": s1}, want)
	assert.Empty(t, fx.fake.starts)
}

// TestOwnerChatStart_NotRefusedByTheLimit: the owner's own start from the
// chat is not one of Watchman's: past parallel_sessions live sessions it
// starts, and it leaves no claim that would count in the daily cap.
func TestOwnerChatStart_NotRefusedByTheLimit(t *testing.T) {
	fx := newGoalFx(t)
	_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, "parallel_sessions", "1", time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	target := fx.childTarget("feature/billing-ui")
	for range 2 {
		rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"target_id": target})
		appliedOn(t, rc, err, "a start at the limit")
	}
	assert.Len(t, fx.fake.starts, 2)
	var claims int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&claims))
	assert.Zero(t, claims)
}

// TestStartFromGoal_RootGoneUnderLock: the parent is read again under the
// apply lock. The only live root, deleted while the start waited for the
// lock, is no parent: the prompt-only start is refused there, nothing
// started; a target-bound one starts with no parent, in the tree by its
// target.
func TestStartFromGoal_RootGoneUnderLock(t *testing.T) {
	fx := newGoalFx(t)
	reg := tools.New(fx.d)
	for _, tl := range WriteTools(fx.fake.deps()) {
		if tl.Name == "start_project_session" {
			lock := tl.ApplyLock
			tl.ApplyLock = func(ctx context.Context, d *db.DB, row *db.AgentAction) (func(), error) {
				exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-02T00:00:00Z' WHERE id = ?`, fx.in)
				return lock(ctx, d, row)
			}
		}
		require.NoError(t, reg.Register(tl))
	}
	rc, err := fx.callGoal(reg, "start_project_session", map[string]any{"prompt": "go"})
	require.NoError(t, err, "a live root when proposed")
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, "this goal has no running session to start under; give a target under the goal", rc.Error)
	assert.Empty(t, fx.fake.starts)

	exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, fx.in)
	rc, err = fx.callGoal(reg, "start_project_session", map[string]any{"target_id": fx.goal})
	appliedOn(t, rc, err, "a target under the goal")
	assert.Zero(t, fx.lastStartParent())
	assert.True(t, fx.inTree(resultOf(t, rc).SessionID))
}

// TestStartFromGoal_FailedStartIsNoRoot: a start the host refused (it went
// down) fails and names its row; that row, failed, is never a later start's
// parent: the next start still goes under the live root.
func TestStartFromGoal_FailedStartIsNoRoot(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.startErr = errors.New("session host is down")
	rc, err := fx.callGoal(fx.reg, "start_project_session", map[string]any{"target_id": fx.goal})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "failed to start: session host is down")
	assert.Equal(t, fx.in, fx.lastStartParent())

	// Not even as a root: with its parent cleared, the failed row is still
	// no parent once the live root finishes.
	var row int64
	require.NoError(t, fx.d.QueryRow(`SELECT MAX(id) FROM terminal_sessions`).Scan(&row))
	exec(t, fx.d, `UPDATE terminal_sessions SET parent_session_id = NULL WHERE id = ?`, row)
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-02T00:00:00Z' WHERE id = ?`, fx.in)
	fx.fake.startErr = nil
	fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "go"},
		"this goal has no running session to start under; give a target under the goal")
}

// restart restarts session id from the goal chat.
func (fx *goalFx) restart(id int64) (tools.Receipt, error) {
	fx.t.Helper()
	return fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": id})
}

// TestRestart_KeepsParent: a restarted sub-session is started under its old
// parent from the goal chat, and stays in the goal's tree; a restarted
// root stays a root.
func TestRestart_KeepsParent(t *testing.T) {
	fx := newGoalFx(t)
	child := fx.childTarget("feature/billing-ui")
	sub := fx.subSession("billing sub", child, fx.in)
	fx.running(sub, 3)
	rc, err := fx.restart(sub)
	appliedOn(t, rc, err, "the sub-session")
	require.Len(t, fx.fake.startIns, 1)
	assert.Equal(t, fx.in, fx.fake.startIns[0].ParentSessionID)
	res := resultOf(t, rc)
	assert.Equal(t, fx.in, fx.parentOf(res.SessionID))
	assert.True(t, fx.inTree(res.SessionID), "the new session stays in the tree")

	rc, err = fx.restart(fx.in)
	appliedOn(t, rc, err, "the root")
	require.Len(t, fx.fake.startIns, 2)
	assert.Zero(t, fx.fake.startIns[1].ParentSessionID)
}

// TestRestart_ParentBeingRemovedStopsNothing: a sub-session whose parent is
// being removed is not restarted: the start would be refused after the
// stop. Nothing is stopped or started; once the parent is gone (its delete
// clears the child's parent) the restart starts a root.
func TestRestart_ParentBeingRemovedStopsNothing(t *testing.T) {
	fx := newGoalFx(t)
	sub := fx.subSession("billing sub", fx.goal, fx.in)
	fx.running(sub, 3)
	exec(t, fx.d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-02T00:00:00Z' WHERE id = ?`, fx.in)
	rc, err := fx.restart(sub)
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("#%d's parent session #%d is being removed; nothing was stopped", sub, fx.in), rc.Error)
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)

	exec(t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, fx.in)
	require.Zero(t, fx.parentOf(sub), "the delete clears the parent")
	rc, err = fx.restart(sub)
	appliedOn(t, rc, err, "parent gone")
	require.Len(t, fx.fake.startIns, 1)
	assert.Zero(t, fx.fake.startIns[0].ParentSessionID)
}

// TestRestart_NotInstalledStopsNothing: the new session's folder fails the
// start's own check (no Watchtower install there): the restart refuses
// before the stop, so the running session keeps running; the check runs as
// a sub-session's for a sub-session. With the install back it restarts.
func TestRestart_NotInstalledStopsNothing(t *testing.T) {
	fx := newGoalFx(t)
	sub := fx.subSession("billing sub", fx.childTarget("feature/billing-ui"), fx.in)
	fx.running(sub, 3)
	fx.fake.folderErr = errors.New("not_installed: Install Watchtower in hub first")
	rc, err := fx.restart(sub)
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, "not_installed: Install Watchtower in hub first; nothing was stopped", rc.Error)
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
	assert.Equal(t, []bool{true}, fx.fake.folderChecks, "checked as a sub-session's start")

	fx.fake.folderErr = nil
	rc, err = fx.restart(fx.in)
	appliedOn(t, rc, err, "a root, installed")
	assert.Equal(t, []bool{true, false}, fx.fake.folderChecks, "a root's start is no sub-session's")
}

// TestRestart_RefusedAgentStopsNothing: the start would refuse the old
// session's agent (Watchman may not start it): the restart refuses before
// the stop, so the running session keeps running and its row is as it was.
// Once the agent is accepted the restart goes as before.
func TestRestart_RefusedAgentStopsNothing(t *testing.T) {
	fx := newGoalFx(t)
	fx.running(fx.in, 3)
	exec(t, fx.d, `UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?`, fx.in)
	rowOf := func() (row string) {
		t.Helper()
		require.NoError(t, fx.d.QueryRow(`SELECT json_array(kind, folder_path, target_id, parent_session_id, agent_session_id,
			launch_gen, last_active_at, finished_at, delete_requested_at) FROM terminal_sessions WHERE id = ?`, fx.in).Scan(&row))
		return row
	}
	before, sessions := rowOf(), fx.count(`SELECT COUNT(*) FROM terminal_sessions`)
	fx.fake.agentErr = errors.New("agent_unguarded: Watchman can't start sessions of it")
	rc, err := fx.restart(fx.in)
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, "agent_unguarded: Watchman can't start sessions of it; nothing was stopped", rc.Error)
	assert.Equal(t, []string{"codex"}, fx.fake.agentChecks, "asked of the session's own agent")
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
	assert.Equal(t, before, rowOf())
	assert.Equal(t, sessions, fx.count(`SELECT COUNT(*) FROM terminal_sessions`))

	fx.fake.agentErr = nil
	rc, err = fx.restart(fx.in)
	appliedOn(t, rc, err, "an accepted agent")
	assert.Equal(t, [][2]int64{{fx.in, 3}}, fx.fake.stops)
	require.Len(t, fx.fake.startIns, 1)
	assert.Equal(t, "codex", fx.fake.startIns[0].Agent)
}

// TestRestart_BriefNamesTheGoalChat: the restart brief names the chat it
// came from.
func TestRestart_BriefNamesTheGoalChat(t *testing.T) {
	fx := newGoalFx(t)
	rc, err := fx.restart(fx.in)
	appliedOn(t, rc, err, "the goal chat")
	require.Len(t, fx.fake.startIns, 1)
	assert.Contains(t, fx.fake.startIns[0].Brief,
		fmt.Sprintf("The owner restarted session #%d from goal #%d's Watchman chat;", fx.in, fx.goal))
	assert.NotContains(t, fx.fake.startIns[0].Brief, "the project's Watchman chat")
}

// TestRestart_BriefIsNotHisLine: Go wrote the brief, so the reader of the
// owner's lines must not take it for his.
func TestRestart_BriefIsNotHisLine(t *testing.T) {
	fx := newGoalFx(t)
	rc, err := fx.restart(fx.in)
	appliedOn(t, rc, err, "the goal chat")
	require.Len(t, fx.fake.startIns, 1)
	assert.True(t, sessionfeed.TypedByOthers(fx.fake.startIns[0].Brief))
}

// TestRestart_StartFailsAfterStop: the host refuses the new session after
// the old one stopped (it went down between the two): the action fails with
// "stopped, not started again"; the old session stays stopped, in the tree
// under its parent, so the goal chat can restart it again, and that restart
// (it is no longer running) keeps the parent.
func TestRestart_StartFailsAfterStop(t *testing.T) {
	fx := newGoalFx(t)
	sub := fx.subSession("billing sub", fx.childTarget("feature/billing-ui"), fx.in)
	fx.running(sub, 3)
	fx.fake.startErr = errors.New("session host is down")
	rc, err := fx.restart(sub)
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d stopped, not started again: session host is down", sub))
	assert.Equal(t, [][2]int64{{sub, 3}}, fx.fake.stops)
	assert.True(t, fx.inTree(sub), "the stopped session stays in the tree")
	assert.Equal(t, fx.in, fx.parentOf(sub))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NOT NULL`, sub))

	// The host is back; the stopped session is no longer running (the same
	// as a crash between the stop and the start).
	delete(fx.fake.runs, sub)
	fx.fake.startErr = nil
	rc, err = fx.restart(sub)
	appliedOn(t, rc, err, "again")
	res := resultOf(t, rc)
	assert.Equal(t, fmt.Sprintf("#%d was not running; started #%d", sub, res.SessionID), res.Line)
	require.Len(t, fx.fake.startIns, 2)
	assert.Equal(t, fx.in, fx.fake.startIns[1].ParentSessionID)
	assert.True(t, fx.inTree(res.SessionID))
	assert.Len(t, fx.fake.stops, 1, "nothing stopped twice")
}

// The agent argument's description names every agent a start may pick.
func TestStartProjectSession_SchemaNamesTheAgents(t *testing.T) {
	got := startProjectSessionTool(ToolDeps{}).InputSchema.Properties["agent"].Description
	assert.Equal(t, agentkind.LaunchChoices("or")+"; empty = the default agent", got)
	assert.Contains(t, got, "claude, codex")
}

// An agent whose launch is not built yet is neither offered nor started:
// the call is refused in validation, before the start dependency, as is an
// unknown one.
func TestStartProjectSession_RefusesNotLaunchableAgent(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	require.Contains(t, agentkind.Choices("or"), pending, "the fixture kind must be registered")
	assert.NotContains(t, startProjectSessionTool(ToolDeps{}).InputSchema.Properties["agent"].Description, pending)

	fx := newGoalFx(t)
	for _, agent := range []string{pending, "gpt"} {
		_, launchErr := agentkind.ParseLaunchable(agent)
		require.Error(t, launchErr)
		fx.refusedOnGoal("start_project_session", map[string]any{"prompt": "look at the logs", "agent": agent},
			agentkind.LaunchRefusal("agent", agent, launchErr).Error())
	}
	assert.Empty(t, fx.fake.starts, "nothing started")
}
