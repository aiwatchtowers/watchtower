package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const linkBranch = "task/billing"

// mergeSet is the sessions whose lines a merge of session's branch waits on.
func (fx *goalFx) mergeSet(session int64) []int64 {
	fx.t.Helper()
	ids, err := db.WatchmanMergeSet(context.Background(), fx.d, db.MergeSetOf{WorkbenchID: fx.wb, SessionID: session, Branch: linkBranch})
	require.NoError(fx.t, err)
	return ids
}

// restarted is the session restart_session, called from the owner's chat, starts
// in the place of old.
func (fx *goalFx) restarted(old int64) int64 {
	fx.t.Helper()
	rc, err := fx.restart(old)
	appliedOn(fx.t, rc, err, "the restart")
	id := resultOf(fx.t, rc).SessionID
	fx.running(id, 1)
	return id
}

// stalled is the session the stall watch starts in the place of old.
func (fx *goalFx) stalled(old int64) int64 {
	fx.t.Helper()
	id := newSession(fx.t, fx.d, fx.wb, "after the stall", fx.goal)
	exec(fx.t, fx.d, `INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id) VALUES (?, 'restart', '2026-12-31T10:00:00Z', ?)`, fx.goal, old)
	require.NoError(fx.t, fx.d.CompleteWatchmanRestart(old, id, "stalled", time.Now()))
	return id
}

// The owner writes "do not merge" in a session and restarts it from the chat: the
// stopped session stays one with the new one.
func TestRestart_StaysInTheMergeSet(t *testing.T) {
	t.Run("the session and its helper", func(t *testing.T) {
		fx := newGoalFx(t)
		helper := fx.subSession("its helper", 0, fx.in)
		id := fx.restarted(fx.in)
		assert.Equal(t, []int64{fx.in, helper, id}, fx.mergeSet(id))
	})
	t.Run("a helper whose parent is not on the branch", func(t *testing.T) {
		fx := newGoalFx(t)
		helper := fx.subSession("the helper", fx.childTarget("feature/billing-ui"), fx.in)
		fx.running(helper, 3)
		id := fx.restarted(helper)
		assert.Equal(t, []int64{helper, id}, fx.mergeSet(id))
	})
	t.Run("the parent of the reviewed helper", func(t *testing.T) {
		fx := newGoalFx(t)
		helper := fx.subSession("the helper", 0, fx.in)
		exec(t, fx.d, `INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, '/tmp/acme', ?, '2026-12-31T09:00:00.000Z')`, fx.in, linkBranch)
		id := fx.restarted(fx.in)
		assert.Equal(t, []int64{fx.in, helper, id}, fx.mergeSet(helper))
	})
	t.Run("the chat's restart, then a stall's", func(t *testing.T) {
		fx := newGoalFx(t)
		id := fx.restarted(fx.in)
		next := fx.stalled(id)
		assert.Equal(t, []int64{fx.in, id, next}, fx.mergeSet(next))
	})
	t.Run("a stall's restart, then the chat's", func(t *testing.T) {
		fx := newGoalFx(t)
		id := fx.stalled(fx.in)
		next := fx.restarted(id)
		assert.Equal(t, []int64{fx.in, id, next}, fx.mergeSet(next))
	})
	t.Run("the worktree could not be handed over", func(t *testing.T) {
		fx := newGoalFx(t)
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("broken"), 0o600))
		exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, dir, fx.in)
		rc, err := fx.restart(fx.in)
		appliedOn(t, rc, err, "the restart")
		res := resultOf(t, rc)
		require.Contains(t, res.Line, "the worktree could not be handed over")
		assert.Equal(t, []int64{fx.in, res.SessionID}, fx.mergeSet(res.SessionID))
	})
}
