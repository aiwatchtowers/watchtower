package workbenchgit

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

	"watchtower/internal/fsutil"
)

// lockWatch records, for every `git worktree …` call and every fetch,
// whether the repository's worktree lock was held while it ran (#2394,
// #2470).
type lockWatch struct {
	mu    sync.Mutex
	lock  string
	calls map[string]bool // "worktree <verb>" -> held on every call
}

func newLockWatch(commonDir string) *lockWatch {
	return &lockWatch{lock: filepath.Join(commonDir, worktreeLockName), calls: map[string]bool{}}
}

func (w *lockWatch) before(args []string) {
	var key string
	switch {
	case len(args) > 0 && args[0] == "fetch":
		key = "fetch"
	case len(args) > 1 && args[0] == "worktree":
		key = strings.Join(args[:2], " ")
	default:
		return
	}
	unlock, free, err := fsutil.TryLockFile(w.lock)
	if free {
		unlock()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	held, seen := w.calls[key]
	w.calls[key] = (!seen || held) && err == nil && !free
}

func (w *lockWatch) assertHeld(t *testing.T, keys ...string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, k := range keys {
		held, seen := w.calls[k]
		require.True(t, seen, "%s never ran (calls: %v)", k, w.calls)
		assert.True(t, held, "%s ran without the worktree lock", k)
	}
}

func TestWorktreeLock_PublishHoldsItForAddAndRemove(t *testing.T) {
	f := newPublishFixture(t)
	w := newLockWatch(filepath.Join(f.dir, ".git"))
	_, err := Publish(context.Background(), f.options(&recorder{before: w.before}), f.request(31))
	require.NoError(t, err)
	w.assertHeld(t, "fetch", "worktree add", "worktree remove")
}

// halfAddedWorktree registers worktree <name> of the repository whose common
// dir is commonDir the way `git worktree add` leaves it mid-way — its entry
// locked "initializing", with gitdir and commondir written and a placeholder
// HEAD of zeros — and returns what removes it again.
func halfAddedWorktree(t *testing.T, commonDir, name string) func() {
	t.Helper()
	return registerHalfAdded(t, commonDir, name, filepath.Join(t.TempDir(), name))
}

// registerHalfAdded is halfAddedWorktree with the work tree at work.
func registerHalfAdded(t *testing.T, commonDir, name, work string) func() {
	t.Helper()
	entry := filepath.Join(commonDir, "worktrees", name)
	require.NoError(t, os.MkdirAll(entry, 0o755))
	require.NoError(t, os.MkdirAll(work, 0o755))
	writeFile(t, work, ".git", "gitdir: "+entry+"\n")
	writeFile(t, entry, "gitdir", filepath.Join(work, ".git")+"\n")
	writeFile(t, entry, "commondir", "../..\n")
	writeFile(t, entry, "locked", "initializing")
	writeFile(t, entry, "HEAD", strings.Repeat("0", 40)+"\n")
	return func() {
		require.NoError(t, os.RemoveAll(entry))
		require.NoError(t, os.RemoveAll(work))
	}
}

// withLockWait is ctx under which LockWorktrees calls waiting, with the
// context it waits under, each time it finds the lock held and starts to
// wait.
func withLockWait(ctx context.Context, waiting func(context.Context)) context.Context {
	return context.WithValue(ctx, lockWaitKey{}, waiting)
}

// The cause of #2470, pinned on the local git: a fetch's connectivity check
// walks every worktree's HEAD and dies on the placeholder of an add still
// under way, even for a commit the repository already has. Should a future
// git stop failing here, the lock may no longer be needed for this.
func TestWorktreeLock_FetchFailsOnAHalfAddedWorktree(t *testing.T) {
	f := newPublishFixture(t)
	common := filepath.Join(f.dir, ".git")
	drop := halfAddedWorktree(t, common, "40")
	r, err := open(f.options(nil))
	require.NoError(t, err)
	p := paths{commonDir: common}
	err = fetchBase(context.Background(), f.options(nil), r, p, ghURL, f.base)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad object")
	drop()
	require.NoError(t, fetchBase(context.Background(), f.options(nil), r, p, ghURL, f.base))
}

// While a worktree add holds the lock (its half-written entry in place), a
// Publish does not fetch: it waits for the lock, and fetches once the add is
// done (#2470).
func TestWorktreeLock_PublishFetchWaitsForAnAdd(t *testing.T) {
	f := newPublishFixture(t)
	common := filepath.Join(f.dir, ".git")
	held, err := LockWorktrees(context.Background(), common)
	require.NoError(t, err)
	unlock := sync.OnceFunc(held)
	drop := halfAddedWorktree(t, common, "40")
	waiting := make(chan struct{})
	var once sync.Once
	ctx := withLockWait(context.Background(), func(context.Context) { once.Do(func() { close(waiting) }) })
	var published error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, published = Publish(ctx, f.options(nil), f.request(41))
	}()
	t.Cleanup(func() { unlock(); <-done }) // the publish ends before the temp folders go
	select {
	case <-waiting: // blocked on the lock the "add" holds
	case <-done:
		t.Fatalf("Publish finished without waiting for the lock a worktree add held: %v", published)
	}
	drop()
	unlock()
	<-done
	require.NoError(t, published)
	f.assertScratchGone(t, 41)
}

// A publish's cleanup waits for a lock another one holds — a fetch may hold
// it for a whole network budget, longer than the removal's own bound — and
// still removes its scratch worktree once the lock is free.
func TestWorktreeLock_CleanupWaitsBehindAFetch(t *testing.T) {
	f := newPublishFixture(t)
	o := f.options(nil)
	o.NetworkBudget = time.Hour
	r, err := open(o)
	require.NoError(t, err)
	p, err := r.locatePaths(context.Background())
	require.NoError(t, err)
	dir := filepath.Join(f.scratch, "44")
	gitIn(t, f.dir, "worktree", "add", "-q", "--detach", "--no-checkout", dir, f.base)
	held, err := LockWorktrees(context.Background(), p.commonDir)
	require.NoError(t, err)
	unlock := sync.OnceFunc(held)
	t.Cleanup(unlock)
	waiting := make(chan time.Time, 1)
	// The caller's context is already over, as after a timed-out Publish.
	ctx, cancel := context.WithCancel(withLockWait(context.Background(), func(lctx context.Context) {
		deadline, _ := lctx.Deadline()
		waiting <- deadline
	}))
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		removeScratch(ctx, o, r, p, dir)
	}()
	t.Cleanup(func() { unlock(); <-done }) // the cleanup ends before the temp folders go
	var deadline time.Time
	select {
	case deadline = <-waiting:
	case <-done:
		t.Fatal("the cleanup never waited for the held lock")
	}
	assert.Greater(t, time.Until(deadline), o.NetworkBudget, "the cleanup's wait does not outlast a fetch's hold")
	unlock()
	<-done
	f.assertScratchGone(t, 44)
}

// A fetch cut off by the deadline while it holds the lock lets it go: the
// lock is free right after, and the next Publish goes through.
func TestWorktreeLock_TimedOutFetchReleasesIt(t *testing.T) {
	f := newPublishFixture(t)
	ctx := newExpiringCtx()
	t.Cleanup(ctx.expire)
	o := f.options(nil)
	o.Run = func(rctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		if len(args) > 0 && args[0] == "fetch" && rctx.Value(ownerNetworkKey{}) != nil && ctx.Err() == nil {
			ctx.expire()  // the deadline passes while the fetch runs
			<-rctx.Done() // the budget context follows its parent
			return nil, -1, &runError{args: args, err: rctx.Err()}
		}
		return execRunner(rctx, dir, stdin, name, args...)
	}
	_, err := Publish(ctx, o, f.request(42))
	require.ErrorIs(t, err, ErrTimeout)
	unlock, free, err := fsutil.TryLockFile(filepath.Join(f.dir, ".git", worktreeLockName))
	require.NoError(t, err)
	require.True(t, free, "the worktree lock is still held after the timed-out fetch")
	unlock()
	_, err = Publish(context.Background(), o, f.request(43))
	require.NoError(t, err)
	f.assertScratchGone(t, 42)
	f.assertScratchGone(t, 43)
}

func TestWorktreeLock_CreateAndEnsureHoldIt(t *testing.T) {
	dir := newRepo(t)
	w := newLockWatch(filepath.Join(dir, ".git"))
	wt := CreateWorktree(context.Background(), options(dir, &recorder{before: w.before}), WorktreeRequest{Slug: "r"})
	require.True(t, wt.Created, "%+v", wt)
	dropWorktree(t, dir, wt)
	res := EnsureWorktree(context.Background(), options(dir, &recorder{before: w.before}), wt.Path, wt.Branch)
	require.True(t, res.Created, "%+v", res)
	w.assertHeld(t, "worktree add", "worktree prune")
}

// A held lock and a done context: the add is refused, never run unserialized.
func TestWorktreeLock_WaitEndsWithTheContext(t *testing.T) {
	dir := newRepo(t)
	unlock, err := LockWorktrees(context.Background(), filepath.Join(dir, ".git"))
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = LockWorktrees(ctx, filepath.Join(dir, ".git"))
	require.Error(t, err)
}

// No lock file can be made (the common dir is missing): git runs as before.
func TestWorktreeLock_UnopenableLockIsNoFailure(t *testing.T) {
	unlock, err := LockWorktrees(context.Background(), filepath.Join(t.TempDir(), "missing"))
	require.NoError(t, err)
	unlock()
}
