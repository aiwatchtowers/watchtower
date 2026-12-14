package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// executing inserts an orchestrator row left executing in conv.
func (fx *toolFx) executing(conv int64, tool, args string) int64 {
	fx.t.Helper()
	return exec(fx.t, fx.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status, created_at) VALUES (?, ?, 'asked', 'orchestrator', ?, ?, ?, 't1', 'executing', '2026-12-10T09:00:00Z')`,
		tool, args, conv, db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10))
}

// holdLock takes the lock file dir/name/conv.lock until the test ends or the
// returned func runs.
func holdLock(t *testing.T, dbDir, dir string, conv int64) func() {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dbDir, dir), 0o700))
	unlock, err := fsutil.LockFile(context.Background(), filepath.Join(dbDir, dir, strconv.FormatInt(conv, 10)+".lock"))
	require.NoError(t, err)
	once := false
	release := func() {
		if !once {
			once = true
			unlock()
		}
	}
	t.Cleanup(release)
	return release
}

// TestOrchestratorSettle_SettledOnlyWhenTurnGone: a row whose turn or apply
// lock is held is left executing; once both are free it is settled
// interrupted, once; another surface's executing row is not touched.
func TestOrchestratorSettle_SettledOnlyWhenTurnGone(t *testing.T) {
	fx := newToolFx(t)
	ctx := context.Background()
	dbDir := filepath.Dir(fx.file)
	id := fx.executing(fx.conv, "set_project_goal", `{"text":"Ship billing"}`)
	other := exec(t, fx.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status) VALUES ('set_project_goal', '{}', 'asked', 'chat', ?, 'chat', '', 't1', 'executing')`, fx.conv+1000)

	releaseTurn := holdLock(t, dbDir, turnLocksDirName, fx.conv)
	n, err := SettleInterrupted(ctx, fx.d, dbDir)
	require.NoError(t, err)
	assert.Zero(t, n, "the turn is alive")
	assert.Equal(t, "executing", fx.action(id).Status)
	releaseTurn()

	releaseApply := holdLock(t, dbDir, ApplyLocksDirName, fx.conv)
	n, err = SettleInterrupted(ctx, fx.d, dbDir)
	require.NoError(t, err)
	assert.Zero(t, n, "an action is running")
	assert.Equal(t, "executing", fx.action(id).Status)
	releaseApply()

	n, err = SettleInterrupted(ctx, fx.d, dbDir)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	row := fx.action(id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, InterruptedReason, row.Error)
	n, err = SettleInterrupted(ctx, fx.d, dbDir)
	require.NoError(t, err)
	assert.Zero(t, n, "settled once")
	assert.Equal(t, "executing", fx.action(other).Status)

	// A new turn holding the turn lock settles its own conversation.
	id = fx.executing(fx.conv, "set_project_goal", `{"text":"Ship billing"}`)
	holdLock(t, dbDir, turnLocksDirName, fx.conv)
	n, err = SettleConversation(ctx, fx.d, dbDir, fx.conv)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, "failed", fx.action(id).Status)
}

// TestOrchestratorSettle_RunningConfirmIsNotSettled: a Confirm applying with
// no turn holds the apply lock, so the sweep leaves its row, and the row
// ends applied.
func TestOrchestratorSettle_RunningConfirmIsNotSettled(t *testing.T) {
	fx := newToolFx(t)
	fx.setSetting("auto_merge", "off")
	rc, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	ok, err := fx.reg.Approve(context.Background(), rc.ActionID, nil)
	require.NoError(t, err)
	require.True(t, ok)

	inside, release := make(chan struct{}), make(chan struct{})
	faultAt = func(step string) error {
		if step == "undo.insert" {
			close(inside)
			<-release
		}
		return nil
	}
	t.Cleanup(func() { faultAt = nil })
	done := make(chan error, 1)
	go func() {
		_, err := fx.reg.Apply(context.Background(), rc.ActionID)
		done <- err
	}()
	<-inside
	// The daemon's sweep is another process: its own handle.
	sweeper, err := db.Open(fx.file)
	require.NoError(t, err)
	defer sweeper.Close()
	var status string
	require.NoError(t, sweeper.QueryRow(`SELECT status FROM agent_actions WHERE id = ?`, rc.ActionID).Scan(&status))
	assert.Equal(t, "executing", status)
	n, err := SettleInterrupted(context.Background(), sweeper, filepath.Dir(fx.file))
	require.NoError(t, err)
	assert.Zero(t, n)
	close(release)
	require.NoError(t, <-done)
	assert.Equal(t, "applied", fx.action(rc.ActionID).Status)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))
}

// TestOrchestratorSettle_InterruptedStartShowsSessions: an interrupted start
// names the sessions of its target started since it was asked.
func TestOrchestratorSettle_InterruptedStartShowsSessions(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	other := newTarget(t, fx.d, fx.wb, "acme-web", "todo")
	before := newSession(t, fx.d, fx.wb, "old", target)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET created_at = '2026-12-10T08:00:00Z' WHERE id = ?`, before)
	require.NoError(t, err)
	id := fx.executing(fx.conv, "start_project_session", fmt.Sprintf(`{"target_id":%d}`, target))
	first, err := AfterInterrupted(context.Background(), fx.d, *fx.action(id))
	require.NoError(t, err)
	assert.Equal(t, "No session started since", first)

	s := newSession(t, fx.d, fx.wb, "billing", target)
	newSession(t, fx.d, fx.wb, "web", other)
	n, err := SettleInterrupted(context.Background(), fx.d, filepath.Dir(fx.file))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	entries, err := Feed(context.Background(), fx.d, fx.wb, time.Time{})
	require.NoError(t, err)
	var line string
	for _, e := range entries {
		if e.Action != nil && e.Action.ActionID == id {
			line = e.Action.Interrupted
		}
	}
	assert.Equal(t, fmt.Sprintf("Started since: #%d", s), line)
}

// TestOrchestratorSettle_InterruptedFirstGoalKeepsTheFeed: a set_goal
// interrupted on a target that never had a goal reads "no goal"; it does
// not hide the feed.
func TestOrchestratorSettle_InterruptedFirstGoalKeepsTheFeed(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	id := fx.executing(fx.conv, "set_goal", fmt.Sprintf(`{"target_id":%d}`, target))
	n, err := SettleInterrupted(context.Background(), fx.d, filepath.Dir(fx.file))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	entries, err := Feed(context.Background(), fx.d, fx.wb, time.Time{})
	require.NoError(t, err)
	var line string
	for _, e := range entries {
		if e.Action != nil && e.Action.ActionID == id {
			line = e.Action.Interrupted
		}
	}
	assert.Equal(t, fmt.Sprintf("#%d's goal now: no goal — change it in the target's goal", target), line)
}

// TestOrchestratorSettle_InterruptedRestartShowsSessions: an interrupted
// restart_session names the old session's state and the sessions started
// on its target since, so asking again does not start a second agent in
// the same worktree unseen.
func TestOrchestratorSettle_InterruptedRestartShowsSessions(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	old := newSession(t, fx.d, fx.wb, "billing", target)
	id := fx.executing(fx.conv, "restart_session", fmt.Sprintf(`{"session_id":%d}`, old))
	// The source session in the same second as the action is not "since".
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET created_at = (SELECT created_at FROM agent_actions WHERE id = ?) WHERE id = ?`, id, old)
	require.NoError(t, err)
	line, err := AfterInterrupted(context.Background(), fx.d, *fx.action(id))
	require.NoError(t, err)
	// A restart stops the launch without finishing the session: whether it
	// stopped is not known from the database, and the line says so.
	assert.Equal(t, fmt.Sprintf("whether #%d was stopped is not known; no session started on #%d since", old, target), line)

	s := newSession(t, fx.d, fx.wb, "billing again", target)
	line, err = AfterInterrupted(context.Background(), fx.d, *fx.action(id))
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("whether #%d was stopped is not known; started on #%d since: #%d", old, target, s), line)
}

// TestOrchestratorSettle_RefusesNoConversationOrRelativeDir: no lock file
// is made for conversation 0 or under the working directory.
func TestOrchestratorSettle_RefusesNoConversationOrRelativeDir(t *testing.T) {
	fx := newToolFx(t)
	dir := filepath.Dir(fx.file)
	_, err := SettleConversation(context.Background(), fx.d, dir, 0)
	require.Error(t, err)
	t.Chdir(t.TempDir())
	_, err = SettleConversation(context.Background(), fx.d, ".", fx.conv)
	require.Error(t, err)
	_, err = SettleInterrupted(context.Background(), fx.d, "rel")
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(dir, ApplyLocksDirName, "0.lock"))
	assert.True(t, os.IsNotExist(statErr))
	_, statErr = os.Stat(ApplyLocksDirName)
	assert.True(t, os.IsNotExist(statErr))
}

// goalExecuting inserts a Watchman goal chat's row of target left executing
// in conv.
func (fx *toolFx) goalExecuting(conv, target int64, tool, args string) int64 {
	fx.t.Helper()
	return exec(fx.t, fx.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status, created_at) VALUES (?, ?, 'asked', 'watchman', ?, ?, ?, 't1', 'executing', '2026-12-10T09:00:00Z')`,
		tool, args, conv, db.WatchmanGoalContextType, strconv.FormatInt(target, 10))
}

// TestSettle_WatchmanGoalRowsFailed: a goal chat's rows left executing by a
// turn that is gone are settled interrupted — the session tools' and, since
// ask #2543, its own three tools' (they finish inside their Execute under
// the apply lock), read on the workbench of its target. A settled line is
// failed for good: no later Apply queues it.
func TestSettle_WatchmanGoalRowsFailed(t *testing.T) {
	fx := newToolFx(t)
	ctx := context.Background()
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	old := newSession(t, fx.d, fx.wb, "billing", target)
	conv := fx.conv + 50
	id := fx.goalExecuting(conv, target, "restart_session", fmt.Sprintf(`{"session_id":%d}`, old))
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET created_at = (SELECT created_at FROM agent_actions WHERE id = ?) WHERE id = ?`, id, old)
	require.NoError(t, err)
	closing := fx.goalExecuting(conv, target, "close_session", fmt.Sprintf(`{"session_id":%d}`, old))
	line := fx.goalExecuting(conv, target, "watchman_agent_line", `{"text":"keep going"}`)

	releaseTurn := holdLock(t, filepath.Dir(fx.file), turnLocksDirName, conv)
	n, err := SettleInterrupted(ctx, fx.d, filepath.Dir(fx.file))
	require.NoError(t, err)
	assert.Zero(t, n, "the turn is alive")
	releaseTurn()

	n, err = SettleInterrupted(ctx, fx.d, filepath.Dir(fx.file))
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	for _, id := range []int64{id, closing, line} {
		row := fx.action(id)
		assert.Equal(t, "failed", row.Status)
		assert.Equal(t, InterruptedReason, row.Error)
	}
	reg := tools.New(fx.d)
	for _, tl := range watchmangoal.ChatTools(fx.fake.deps().GoalChatDeps()) {
		require.NoError(t, reg.Register(tl))
	}
	_, err = reg.Apply(ctx, line)
	require.ErrorIs(t, err, tools.ErrBadTransition, "a settled line never runs again")
	var queued int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM session_messages`).Scan(&queued))
	assert.Zero(t, queued, "nothing typed twice: the settle queues nothing")

	after, err := AfterInterrupted(ctx, fx.d, *fx.action(id))
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("whether #%d was stopped is not known; no session started on #%d since", old, target), after)
	wb, err := actionWorkbench(ctx, fx.d, *fx.action(id))
	require.NoError(t, err)
	assert.Equal(t, fx.wb, wb, "the workbench is read through the target")
	require.NoError(t, fx.d.DeleteTarget(int(target)))
	wb, err = actionWorkbench(ctx, fx.d, *fx.action(id))
	require.NoError(t, err)
	assert.Zero(t, wb, "a deleted target has none")
}

// TestSettle_NextTurnSettlesWatchmanGoal: the next goal chat turn settles
// the rows the previous one left executing (SettleConversation, as `ai
// query --compose watchman_goal` runs it under the new turn's lock), unless
// an action holds the apply lock.
func TestSettle_NextTurnSettlesWatchmanGoal(t *testing.T) {
	fx := newToolFx(t)
	ctx := context.Background()
	dbDir := filepath.Dir(fx.file)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	conv := fx.conv + 50
	id := fx.goalExecuting(conv, target, "stop_session", `{"session_id":1}`)
	line := fx.goalExecuting(conv, target, "watchman_agent_line", `{"text":"keep going"}`)

	releaseApply := holdLock(t, dbDir, ApplyLocksDirName, conv)
	n, err := SettleConversation(ctx, fx.d, dbDir, conv)
	require.NoError(t, err)
	assert.Zero(t, n, "an action is running")
	releaseApply()

	n, err = SettleConversation(ctx, fx.d, dbDir, conv)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	for _, id := range []int64{id, line} {
		assert.Equal(t, "failed", fx.action(id).Status)
		assert.Equal(t, InterruptedReason, fx.action(id).Error)
	}
}

// TestWriteTools_GoalChatWithNoProject: a session tool proposed in a goal
// chat whose target is gone, or moved since the turn was composed, is
// refused with "this chat has no project" — it never acts on another
// workbench.
func TestWriteTools_GoalChatWithNoProject(t *testing.T) {
	fx := newToolFx(t)
	ctx := context.Background()
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	stop, ok := fx.reg.Get("stop_session")
	require.True(t, ok)
	id := strconv.FormatInt(target, 10)
	scopeOn := func(hint int64) error {
		wb, err := tools.ResolveChatWorkbench(ctx, fx.d, db.WatchmanGoalContextType, id, hint)
		require.NoError(t, err)
		b := tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: fx.conv + 50, ContextType: db.WatchmanGoalContextType,
			ContextID: id, WorkbenchID: wb, TurnID: "t1"}
		return stop.Scope(ctx, fx.d, []byte(`{"session_id":1,"reason":"the owner asked"}`), b)
	}
	other, err := fx.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, target)
	require.NoError(t, err)
	require.ErrorContains(t, scopeOn(fx.wb), "this chat has no project", "moved since the compose")
	require.NoError(t, fx.d.DeleteTarget(int(target)))
	require.ErrorContains(t, scopeOn(0), "this chat has no project", "the target is gone")
}
