package watchmanact

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// armingRig is a workbench with a loose claude session in a real git
// worktree, and the hand-over wired to the real arming effects.
type armingRig struct {
	hookRepo
	d       *db.DB
	session int64
	deps    watchmangoal.Deps
	nudges  int
}

func newArmingRig(t *testing.T) *armingRig {
	t.Helper()
	r := &armingRig{hookRepo: newHookRepo(t)}
	require.NoError(t, os.MkdirAll(r.ws, 0o755))
	d, err := db.Open(filepath.Join(t.TempDir(), "arming.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	r.d = d
	wb, err := d.CreateWorkbench("acme", r.work)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (?, 'claude', 'acme', ?, 'sid-acme')`, wb, r.work)
	require.NoError(t, err)
	r.session, err = res.LastInsertId()
	require.NoError(t, err)
	r.deps = watchmangoal.Deps{DB: d,
		ArmedRoots: func(ctx context.Context) (map[string]bool, error) { return ArmedRoots(ctx, d) },
		Sync: func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
			return SyncArming(ctx, r.ws, d, before, func() { r.nudges++ })
		}}
	return r
}

func (r *armingRig) handOver(t *testing.T) watchmangoal.HandOverResult {
	t.Helper()
	res, err := watchmangoal.HandOver(context.Background(), r.deps, watchmangoal.HandOverRequest{
		SessionID: r.session, Goal: "ship it", Criteria: []string{"tests pass"}, Origin: "owner_ui"})
	require.NoError(t, err)
	return res
}

// hooksPath is the worktree's own core.hooksPath; "" = unset.
func (r *armingRig) hooksPath() string {
	out, err := gitOut(r.work, "config", "--worktree", "--get", "core.hooksPath")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (r *armingRig) sidecarSessions(t *testing.T) []int64 {
	t.Helper()
	sc, err := ReadSidecar(SidecarPath(r.ws))
	require.NoError(t, err)
	return sc.Sessions
}

func TestHandOver_SyncsArmingAfterCommit(t *testing.T) {
	r := newArmingRig(t)
	_, err := watchmangoal.HandOver(context.Background(), r.deps, watchmangoal.HandOverRequest{
		SessionID: r.session, Goal: "ship it", Criteria: []string{"a"}, Origin: "owner_ui", Revision: 4})
	require.ErrorIs(t, err, watchmangoal.ErrStale)
	assert.Zero(t, r.nudges)
	assert.Empty(t, r.hooksPath())
	assert.NoFileExists(t, SidecarPath(r.ws))

	res := r.handOver(t)
	assert.Equal(t, 1, r.nudges)
	assert.Equal(t, HooksDir(r.ws), r.hooksPath())
	assert.Equal(t, []int64{r.session}, r.sidecarSessions(t))
	assert.Empty(t, res.Sync.SidecarError)
	assert.Empty(t, res.Sync.HooksWarning)
	require.Len(t, res.Sync.Armed, 1)
	assert.Equal(t, r.session, res.Sync.Armed[0].ID)
}

func TestTakeBack_RestoresHooks(t *testing.T) {
	r := newArmingRig(t)
	r.handOver(t)
	res, err := watchmangoal.TakeBack(context.Background(), r.deps, r.session, "owner_ui")
	require.NoError(t, err)
	assert.Empty(t, r.hooksPath())
	assert.Empty(t, r.sidecarSessions(t))
	assert.Empty(t, res.Sync.Armed)
	assert.Equal(t, 2, r.nudges)
}

func TestUndoTakeBack_ReinstallsHooks(t *testing.T) {
	r := newArmingRig(t)
	r.handOver(t)
	_, err := watchmangoal.TakeBack(context.Background(), r.deps, r.session, "owner_ui")
	require.NoError(t, err)
	require.Empty(t, r.hooksPath())
	res, err := watchmangoal.UndoTakeBack(context.Background(), r.deps, r.session)
	require.NoError(t, err)
	assert.Equal(t, HooksDir(r.ws), r.hooksPath())
	assert.Equal(t, []int64{r.session}, r.sidecarSessions(t))
	require.Len(t, res.Armed, 1)
	assert.Equal(t, 3, r.nudges)
}

// A sidecar that cannot be written, or a layout the guard does not support,
// is reported; the other effects still run.
func TestSyncArming_ReportsWhatFailed(t *testing.T) {
	r := newArmingRig(t)
	require.NoError(t, os.MkdirAll(SidecarPath(r.ws)+".lock", 0o755))
	res := r.handOver(t)
	assert.Contains(t, res.Sync.SidecarError, "lock")
	require.Len(t, res.Sync.Armed, 1, "the rows are read without the sidecar")
	assert.Equal(t, HooksDir(r.ws), r.hooksPath())
	assert.Equal(t, 1, r.nudges)

	bare := newArmingRig(t)
	gitT(t, bare.work, "config", "core.worktree", bare.work)
	res = bare.handOver(t)
	assert.Contains(t, res.Sync.HooksWarning, "cannot be installed in ")
	assert.Equal(t, 1, bare.nudges)
}

// HooksFailed is an install that failed in a repository that can have the
// guard; a folder that is no git worktree has none to install.
func TestSyncArming_HooksFailed(t *testing.T) {
	r := newArmingRig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(HooksDir(r.ws)), 0o755))
	require.NoError(t, os.WriteFile(HooksDir(r.ws), nil, 0o600))
	res := r.handOver(t)
	assert.True(t, res.Sync.HooksFailed)
	assert.Len(t, res.Sync.Armed, 1, "the hand-over stands")

	plain := newArmingRig(t)
	_, err := plain.d.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, t.TempDir(), plain.session)
	require.NoError(t, err)
	res = plain.handOver(t)
	assert.False(t, res.Sync.HooksFailed)
	assert.Len(t, res.Sync.Armed, 1)
}
