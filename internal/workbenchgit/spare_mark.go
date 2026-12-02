package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/fsutil"
)

// A spare is marked ready in two steps, so a caller that marks under a lock
// starts share (the placement lock) holds it only for a few small git
// calls: SpareCleanHead does the full-tree check before the lock,
// LockSpareAt re-checks cheaply under it. Only the spare's one builder
// writes a spare that is not ready yet, so what SpareCleanHead saw still
// holds when LockSpareAt finds the same HEAD.

// SpareCleanHead is the spare's HEAD when it is a checkout of its own with
// no modified or untracked files (ErrSpareDirty otherwise) — the full-tree
// part of the mark.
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
// unlocked, owned and built (its marker), as a checkout of its own, at
// head — a few small git calls and one small file read, no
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
	case e.locked || e.prunable || !spareBuiltOwned(p, e, workbenchID) || !r.ownCheckout(ctx, p, e.path):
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

// spareBuiltOwned: e is the workbench's own built spare on wt/spare-<id>
// (no claim began on it).
func spareBuiltOwned(p paths, e spareEntry, workbenchID int64) bool {
	m, owned := spareOwned(p, e, workbenchID)
	return owned && m.built() && e.branch == spareBranch(workbenchID)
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
// a broken build: listed, unlocked, owned and built (its marker), a
// checkout of its own on wt/spare-<id>.
// A few small git calls (no tree read, no worktree lock), for a caller
// holding the placement lock: a claim holds it from its unlock to its move,
// so under it an unlocked spare is never one a claim is working on. Whether
// it may be installed into again is SpareReusable's.
func SpareUnmarked(ctx context.Context, o Options, workbenchID int64) (path string, unmarked bool, err error) {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return "", false, err
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return "", false, err
	}
	ok := e.found && !e.locked && !e.prunable && spareBuiltOwned(p, e, workbenchID) && r.ownCheckout(ctx, p, e.path)
	return e.path, ok, nil
}

// SpareReusable reports whether an unmarked spare (SpareUnmarked) may be
// installed into again instead of being removed and rebuilt: still
// unmarked, owned and built, and exactly what RepairSpare would remove
// without refusing — no
// session holds wt/spare-<id> (held), no modified or untracked file, no
// ignored work (the same judge as RepairSpare's). cwd is the session folder
// in it, the workbench folder's path below its top level as BuildSpare
// derives it (`rev-parse --show-prefix`); it must already be a real folder
// in the spare (nothing is created, no symlink followed). false = repair it
// (which reports a refusal).
func SpareReusable(ctx context.Context, o Options, workbenchID int64, held []string) (cwd string, ok bool, err error) {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return "", false, err
	}
	pre, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return "", false, err
	}
	prefix := showPrefix(pre)
	if slices.Contains(held, spareBranch(workbenchID)) {
		return "", false, nil
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return "", false, err
	}
	if !e.found || e.locked || e.prunable || !spareBuiltOwned(p, e, workbenchID) || !r.ownCheckout(ctx, p, e.path) {
		return "", false, nil
	}
	if dirty, err := r.spareDirty(ctx, e.path); err != nil || dirty {
		return "", false, err
	}
	if work, err := r.spareIgnoredWork(ctx, p, e.path, prefix, workbenchID); err != nil || work != "" {
		return "", false, err
	}
	if !realFolderIn(e.path, prefix) {
		return "", false, nil // no session folder of its own: repaired and built again
	}
	return filepath.Join(e.path, filepath.FromSlash(prefix)), true, nil
}

// realFolderIn: every component of prefix (slash-separated) is a real
// folder under root, read through os.Root — no symlink followed, nothing
// created. "" is root itself.
func realFolderIn(root, prefix string) bool {
	if prefix == "" {
		return true
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	rel := ""
	for part := range strings.SplitSeq(prefix, "/") {
		rel = filepath.Join(rel, part)
		info, err := r.Lstat(rel)
		if err != nil || !info.IsDir() { // Lstat: a symlink is not a folder
			return false
		}
	}
	return true
}

// showPrefix is `git rev-parse --show-prefix`'s answer as a path: only the
// line end and the trailing slash go (a folder name may start or end with
// spaces).
func showPrefix(out []byte) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r"), "/")
}
