package watchmanact

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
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
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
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

// ownerReviews is the owner's choice of who approves, which a new hand-over
// needs (WATCHMAN-09).
var ownerReviews = map[string]string{"design": "me", "spec": "me", "plan": "me"}

// ownerMerge is the owner's choice of who merges, which a new hand-over
// needs as well (decision 53).
var ownerMerge = "all"

func (r *armingRig) handOver(t *testing.T) watchmangoal.HandOverResult {
	t.Helper()
	res, err := watchmangoal.HandOver(context.Background(), r.deps, watchmangoal.HandOverRequest{
		SessionID: r.session, Goal: "ship it", Criteria: []string{"tests pass"}, Origin: "owner_ui", Reviews: ownerReviews, AutoMerge: &ownerMerge})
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
		SessionID: r.session, Goal: "ship it", Criteria: []string{"a"}, Origin: "owner_ui", Revision: 4, Reviews: ownerReviews, AutoMerge: &ownerMerge})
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
	res, err := watchmangoal.UndoTakeBack(context.Background(), r.deps, r.session, time.Time{})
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

// A session whose folder may have the guard and did not get it is reported;
// only a folder outside any git repository has none to install.
func TestSyncArming_HooksFailed(t *testing.T) {
	r := newArmingRig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(HooksDir(r.ws)), 0o755))
	require.NoError(t, os.WriteFile(HooksDir(r.ws), nil, 0o600))
	res := r.handOver(t)
	assert.Equal(t, map[int64]watchmangoal.HookProblem{r.session: watchmangoal.HooksFailed}, res.Sync.Hooks)
	assert.Len(t, res.Sync.Armed, 1, "the hand-over stands")

	for name, c := range map[string]struct {
		folder func(t *testing.T) string
		failed bool
	}{
		"no repository": {func(t *testing.T) string { return t.TempDir() }, false},
		// What a checkout git cannot inspect looks like: both its lookups fail.
		"broken checkout": {func(t *testing.T) string {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+filepath.Join(dir, "gone")+"\n"), 0o600))
			sub := filepath.Join(dir, "sub")
			require.NoError(t, os.Mkdir(sub, 0o755))
			return sub
		}, true},
		"missing folder": {func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newArmingRig(t)
			folder := c.folder(t)
			_, err := WorktreeRoot(context.Background(), folder)
			require.Error(t, err)
			_, err = r.d.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, folder, r.session)
			require.NoError(t, err)
			res := r.handOver(t)
			assert.Equal(t, c.failed, res.Sync.Hooks[r.session] == watchmangoal.HooksFailed)
			assert.Len(t, res.Sync.Armed, 1)
		})
	}
}

// What a covered sub-session's start does before its agent runs: the sidecar
// names it and its worktree has the hooks; one failing does not stop the
// other, and a folder outside git has no hooks to fail.
func TestSubSession_GuardFolder(t *testing.T) {
	ctx := context.Background()
	rig := func(t *testing.T) (*armingRig, int64) {
		t.Helper()
		r := newArmingRig(t)
		res, err := r.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, parent_session_id)
			SELECT project_id, 'claude', 'sub', folder_path, 'sid-sub', id FROM terminal_sessions WHERE id = ?`, r.session)
		require.NoError(t, err)
		sub, err := res.LastInsertId()
		require.NoError(t, err)
		require.NoError(t, r.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: r.session, ArmedAt: time.Now(), ArmedBy: "cli"}))
		return r, sub
	}
	t.Run("both", func(t *testing.T) {
		r, sub := rig(t)
		require.NoError(t, GuardFolder(ctx, r.ws, r.d, r.work))
		assert.Equal(t, []int64{r.session, sub}, r.sidecarSessions(t))
		assert.Equal(t, HooksDir(r.ws), r.hooksPath())
	})
	t.Run("outside git", func(t *testing.T) {
		r, sub := rig(t)
		require.NoError(t, GuardFolder(ctx, r.ws, r.d, t.TempDir()))
		assert.Contains(t, r.sidecarSessions(t), sub)
	})
	t.Run("the hooks fail", func(t *testing.T) {
		r, sub := rig(t)
		require.NoError(t, os.MkdirAll(filepath.Dir(HooksDir(r.ws)), 0o755))
		require.NoError(t, os.WriteFile(HooksDir(r.ws), nil, 0o600))
		require.Error(t, GuardFolder(ctx, r.ws, r.d, r.work))
		assert.Contains(t, r.sidecarSessions(t), sub)
	})
	t.Run("the sidecar fails", func(t *testing.T) {
		r, _ := rig(t)
		require.NoError(t, os.MkdirAll(SidecarPath(r.ws), 0o755))
		require.Error(t, GuardFolder(ctx, r.ws, r.d, r.work))
		assert.Equal(t, HooksDir(r.ws), r.hooksPath())
	})
}

// A take-back whose restore is delayed past a concurrent hand-over never
// strips the hooks that hand-over installs: the restore decides and acts
// under the hooks lock, so the hand-over's install waits for it and lands
// after it.
func TestTakeBack_DelayedRestoreKeepsConcurrentHandOversHooks(t *testing.T) {
	r := newArmingRig(t)
	r.handOver(t)
	// The undo's commit is signalled from its Sync, which runs after it.
	committed := make(chan struct{})
	signal := sync.OnceFunc(func() { close(committed) })
	again := r.deps
	again.Sync = func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
		signal()
		return SyncArming(ctx, r.ws, r.d, before, nil)
	}
	// One concurrent hand-over only (the hand-over's own restore runs the
	// seam again), so a single goroutine sends on done.
	done := make(chan error, 1)
	var once sync.Once
	fired := false
	afterRestoreRead = func() {
		// Every restore decides under the hooks lock: the take-back's and
		// the hand-over's own.
		unlock, acquired, err := fsutil.TryLockFile(filepath.Join(r.ws, "watchman", "hooks.lock"))
		assert.NoError(t, err)
		if acquired {
			unlock() // never keep the lock: the restores and the hand-over need it
		}
		assert.False(t, acquired, "the restore decides under the hooks lock")
		once.Do(func() {
			fired = true
			go func() {
				_, err := watchmangoal.UndoTakeBack(context.Background(), again, r.session, time.Time{})
				done <- err
			}()
			// The take-back's restore stays paused after its read until the
			// hand-over has committed: the interleaving under test, every run.
			select {
			case <-committed:
			case err := <-done: // the hand-over failed before its commit
				done <- err
			}
		})
	}
	t.Cleanup(func() { afterRestoreRead = func() {} })
	_, err := watchmangoal.TakeBack(context.Background(), r.deps, r.session, "owner_ui")
	require.NoError(t, err)
	require.True(t, fired, "the take-back's restore ran the seam")
	require.NoError(t, <-done)
	assert.Equal(t, HooksDir(r.ws), r.hooksPath(), "the hand-over's hooks stay")
}
