package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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
	entry := filepath.Join(commonDir, "worktrees", name)
	work := filepath.Join(t.TempDir(), name)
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

// The cause of #2470, pinned on the local git: a fetch's connectivity check
// walks every worktree's HEAD and dies on the placeholder of an add still
// under way, even for a commit the repository already has.
func TestWorktreeLock_FetchFailsOnAHalfAddedWorktree(t *testing.T) {
	f := newPublishFixture(t)
	common := filepath.Join(f.dir, ".git")
	drop := halfAddedWorktree(t, common, "40")
	r, err := open(f.options(nil))
	require.NoError(t, err)
	p := paths{commonDir: common}
	err = fetchBase(context.Background(), f.options(nil), r, p, ghURL, f.base)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad object worktrees/40/HEAD")
	drop()
	require.NoError(t, fetchBase(context.Background(), f.options(nil), r, p, ghURL, f.base))
}

// While a worktree add holds the lock (its half-written entry in place), a
// Publish does not fetch: it waits, and fetches once the add is done (#2470).
func TestWorktreeLock_PublishFetchWaitsForAnAdd(t *testing.T) {
	f := newPublishFixture(t)
	common := filepath.Join(f.dir, ".git")
	held, err := LockWorktrees(context.Background(), common)
	require.NoError(t, err)
	unlock := sync.OnceFunc(held)
	t.Cleanup(unlock)
	drop := halfAddedWorktree(t, common, "40")
	located := make(chan struct{})
	var once sync.Once
	rec := &recorder{before: func(args []string) {
		if len(args) > 1 && args[0] == "rev-parse" && args[1] == "--absolute-git-dir" { // locatePaths, right before the lock
			once.Do(func() { close(located) })
		}
	}}
	done := make(chan error, 1)
	go func() {
		_, err := Publish(context.Background(), f.options(rec), f.request(41))
		done <- err
	}()
	select {
	case <-located:
	case err := <-done:
		t.Fatalf("Publish finished while a worktree add held the lock: %v", err)
	}
	drop()
	unlock()
	require.NoError(t, <-done)
	f.assertScratchGone(t, 41)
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
