package watchmanact

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// ArmedRoots is the canonical worktree roots of the armed sessions
// (WorktreeRoot, the key the hooks are installed under), so two sessions on
// one worktree by different paths count as one. A folder that is no git
// worktree has no hooks and is left out.
func ArmedRoots(ctx context.Context, d *db.DB) (map[string]bool, error) {
	sessions, err := d.WatchmanArmedSessions()
	if err != nil {
		return nil, err
	}
	roots := map[string]bool{}
	for _, s := range sessions {
		if root, err := WorktreeRoot(ctx, s.Folder); err == nil {
			roots[root] = true
		}
	}
	return roots, nil
}

// SyncArming brings what follows the arming rows in line with them after a
// change is committed: the sidecar, the git hooks of the armed worktrees,
// the hooks of the ones armed before (ArmedRoots, read before the change)
// and not now, and nudge, the daemon's wake-up (nil = none). Nothing here
// fails the change: the result says what the owner should know, the rest is
// logged, and the daemon's upkeep repairs the sidecar and the hooks at its
// next cycle.
func SyncArming(ctx context.Context, workspace string, d *db.DB, armedBefore map[string]bool, nudge func()) watchmangoal.SyncResult {
	var res watchmangoal.SyncResult
	arming, err := RefreshSidecar(ctx, workspace, d)
	if err != nil {
		res.SidecarError = logredact.Full(err) // the owner reads it
		if arming == nil {
			if arming, err = d.ListWatchmanArming(); err != nil {
				res.SidecarError += "; " + logredact.Full(err)
				res.ArmedUnknown = true
			}
		}
	}
	if !res.ArmedUnknown {
		res.Armed = watchman.ArmedEntries(arming)
	}
	ensureArmedHooks(ctx, workspace, d, &res)
	restoreHooks(ctx, workspace, d, armedBefore)
	if nudge != nil {
		nudge()
	}
	return res
}

// ensureArmedHooks gives every armed session's worktree Watchman's git hooks
// (spec 2026-11-16-watchman-design §5 item 1) and puts into res what is
// missing: per session, and a line for each repository the guard cannot be
// installed in. A folder outside any git repository has no hooks to install.
func ensureArmedHooks(ctx context.Context, workspace string, d *db.DB, res *watchmangoal.SyncResult) {
	sessions, err := d.WatchmanArmedSessions()
	if err != nil {
		log.Printf("watchman arming: the git hooks were not installed (the daemon installs them at its next cycle): %v", err)
		res.HooksUnknown = true
		return
	}
	var warnings []string
	res.Hooks = map[int64]watchmangoal.HookProblem{}
	done := map[string]watchmangoal.HookProblem{}
	for _, s := range sessions {
		problem, seen := done[s.Folder]
		if !seen {
			err := EnsureHooks(ctx, s.Folder, workspace)
			var unsupported *GuardUnsupportedError
			switch {
			case errors.As(err, &unsupported):
				problem = watchmangoal.HooksUnsupported
				if !slices.Contains(warnings, unsupported.Error()) {
					warnings = append(warnings, unsupported.Error())
				}
			case err != nil:
				log.Printf("watchman arming: the git hooks for session %d were not installed (the daemon installs them at its next cycle): %v", s.SessionID, err)
				if !outsideGit(s.Folder) {
					problem = watchmangoal.HooksFailed
				}
			}
			done[s.Folder] = problem
		}
		if problem != "" {
			res.Hooks[s.SessionID] = problem
		}
	}
	res.HooksWarning = strings.Join(warnings, "\n")
}

// GuardFolder is what a session of Watchman's needs before its agent runs in
// folder: the sidecar with the session in it, and Watchman's git hooks in
// folder's worktree. One failing does not stop the other; the
// daemon's upkeep does both again. A folder outside any git repository has no
// hooks to install.
func GuardFolder(ctx context.Context, workspace string, d *db.DB, folder string) error {
	_, sidecarErr := RefreshSidecar(ctx, workspace, d)
	hooksErr := EnsureHooks(ctx, folder, workspace)
	if hooksErr != nil && outsideGit(folder) {
		hooksErr = nil
	}
	var unsupported *GuardUnsupportedError
	if errors.As(hooksErr, &unsupported) {
		hooksErr = hidePaths(hooksErr, unsupported.Repo) // the start logs it
	}
	return errors.Join(sidecarErr, hooksErr)
}

// outsideGit reports whether folder exists and neither it nor a parent holds
// a .git entry. It asks the file system, not git: git calls a checkout it
// may not read "not a git repository" too. What cannot be read is not
// confirmed.
func outsideGit(folder string) bool {
	dir, err := filepath.EvalSymlinks(folder)
	if err != nil || !filepath.IsAbs(dir) {
		return false
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}
}

// restoreHooks gives the worktree roots armed before and not now their
// previous git hooks back (canonical roots, so a session still armed on the
// same worktree by another path keeps its guard). "Not now" is read under
// the hooks lock EnsureHooks takes, and the restores run under it too: a
// hand-over committed before the read keeps its worktree's hooks, and one
// committed after it installs them once the restores are done — a delayed
// take-back never strips the hooks a concurrent hand-over installed.
func restoreHooks(ctx context.Context, workspace string, d *db.DB, armedBefore map[string]bool) {
	unlock, err := lockHooks(ctx, workspace)
	if err != nil {
		log.Printf("watchman arming: the git hooks were not restored (they pass through while not armed): %v", err)
		return
	}
	defer unlock()
	armedNow, err := ArmedRoots(ctx, d)
	if err != nil {
		log.Printf("watchman arming: the git hooks were not restored (they pass through while not armed): %v", err)
		return
	}
	afterRestoreRead()
	for root := range armedBefore {
		if armedNow[root] {
			continue
		}
		if err := restoreHooksLocked(ctx, root, workspace); err != nil {
			log.Printf("watchman arming: the git hooks of a worktree were not restored (they pass through while not armed): %v", err)
		}
	}
}

// afterRestoreRead runs between restoreHooks' read of the armed roots and
// its restores (a test seam for a hand-over landing in that window).
var afterRestoreRead = func() {}
