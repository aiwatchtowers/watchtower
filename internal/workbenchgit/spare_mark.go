package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/fsutil"
)

// MarkSpareReady in two steps, so a caller that marks under a lock starts
// share (the placement lock) holds it only for a few small git calls:
// SpareCleanHead does the full-tree check before the lock, LockSpareAt
// re-checks cheaply under it. Only the spare's one builder writes a spare
// that is not ready yet, so what SpareCleanHead saw still holds when
// LockSpareAt finds the same HEAD.

// SpareCleanHead is the spare's HEAD when it is a checkout of its own with
// no modified or untracked files (ErrSpareDirty otherwise) — the full-tree
// part of MarkSpareReady.
func SpareCleanHead(ctx context.Context, o Options, workbenchID int64) (string, error) {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return "", err
	}
	path := filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), SpareName(workbenchID))
	if !r.ownCheckout(ctx, p, path) {
		return "", fmt.Errorf("the spare %s is not a checkout of its own", path)
	}
	dirty, err := r.spareDirty(ctx, path)
	if err != nil {
		return "", err
	}
	if dirty {
		return "", fmt.Errorf("%w: %s", ErrSpareDirty, path)
	}
	return r.spareHead(ctx, path)
}

// ErrWorktreesBusy means another Watchtower process holds the repository's
// worktree lock (a `worktree add` or `remove` running); LockSpareAt does not
// wait for it.
var ErrWorktreesBusy = errors.New("the repository's worktrees are busy")

// LockSpareAt locks the spare with SpareReadyReason when git still lists it
// unlocked, as a checkout of its own, at head — a few small git calls, no
// read of the work tree. It never waits for the repository's worktree lock
// (its caller holds a lock starts wait on): busy is ErrWorktreesBusy, and
// WaitWorktrees waits for it once that lock is let go.
func LockSpareAt(ctx context.Context, o Options, workbenchID int64, head string) error {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return err
	}
	unlock, ok, err := tryLockWorktrees(p.commonDir)
	if err != nil {
		return err
	}
	if !ok {
		return ErrWorktreesBusy
	}
	defer unlock()
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	switch {
	case err != nil:
		return err
	case !e.found:
		return fmt.Errorf("the spare %s is gone", SpareName(workbenchID))
	case e.locked || e.prunable || !r.ownCheckout(ctx, p, e.path):
		return fmt.Errorf("the spare %s changed since its check", e.path)
	}
	now, err := r.spareHead(ctx, e.path)
	if err != nil {
		return err
	}
	if now != head {
		return fmt.Errorf("the spare %s moved since its check", e.path)
	}
	_, err = r.git(ctx, "worktree", "lock", "--reason", SpareReadyReason(workbenchID), e.path)
	return err
}

func (r *repo) spareHead(ctx context.Context, path string) (string, error) {
	out, err := r.in(path).git(ctx, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// tryLockWorktrees is LockWorktrees without the wait.
func tryLockWorktrees(commonDir string) (func(), bool, error) {
	path := filepath.Join(commonDir, worktreeLockName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, true, nil //nolint:nilerr // no lock file can be created: git runs unserialized, as LockWorktrees does
	}
	_ = f.Close()
	unlock, ok, err := fsutil.TryLockFile(path)
	if err != nil {
		return nil, false, err //nolint:wrapcheck // fsutil names the lock file
	}
	return unlock, ok, nil
}

// WaitWorktrees waits until the repository's worktree lock is free, and
// lets it go at once.
func WaitWorktrees(ctx context.Context, o Options) error {
	_, p, err := openPaths(ctx, o)
	if err != nil {
		return err
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return err
	}
	unlock()
	return nil
}

// SpareUnmarked reports a spare left by an install that failed rather than
// a broken build: listed, unlocked, a checkout of its own on wt/spare-<id>.
// Whether its tree is whole and clean is SpareCleanHead's.
func SpareUnmarked(ctx context.Context, o Options, workbenchID int64) (path string, unmarked bool, err error) {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return "", false, err
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return "", false, err
	}
	ok := e.found && !e.locked && !e.prunable && e.branch == spareBranch(workbenchID) && r.ownCheckout(ctx, p, e.path)
	return e.path, ok, nil
}
