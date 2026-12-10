package watchmanact

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"

	"watchtower/internal/db"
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
		res.SidecarError = err.Error()
		if arming == nil {
			if arming, err = d.ListWatchmanArming(); err != nil {
				res.SidecarError += "; " + err.Error()
				res.ArmedUnknown = true
			}
		}
	}
	if !res.ArmedUnknown {
		res.Armed = watchman.ArmedEntries(arming)
	}
	res.HooksWarning, res.HooksFailed = ensureArmedHooks(ctx, workspace, d)
	restoreHooks(ctx, workspace, d, armedBefore)
	if nudge != nil {
		nudge()
	}
	return res
}

// ensureArmedHooks gives every armed session's worktree Watchman's git hooks
// (spec 2026-11-16-watchman-design §5 item 1) and returns a line for each
// repository the guard cannot be installed in; failed is whether an install
// failed in a repository that can have it (a folder that is no git worktree
// has no hooks to install).
func ensureArmedHooks(ctx context.Context, workspace string, d *db.DB) (warning string, failed bool) {
	sessions, err := d.WatchmanArmedSessions()
	if err != nil {
		log.Printf("watchman arming: the git hooks were not installed (the daemon installs them at its next cycle): %v", err)
		return "", true
	}
	var warnings []string
	done := map[string]bool{}
	for _, s := range sessions {
		if done[s.Folder] {
			continue
		}
		done[s.Folder] = true
		err := EnsureHooks(ctx, s.Folder, workspace)
		var unsupported *GuardUnsupportedError
		switch {
		case errors.As(err, &unsupported):
			if !slices.Contains(warnings, unsupported.Error()) {
				warnings = append(warnings, unsupported.Error())
			}
		case err != nil:
			log.Printf("watchman arming: the git hooks for session %d were not installed (the daemon installs them at its next cycle): %v", s.SessionID, err)
			if _, rerr := WorktreeRoot(ctx, s.Folder); rerr == nil {
				failed = true
			}
		}
	}
	return strings.Join(warnings, "\n"), failed
}

// restoreHooks gives the worktree roots armed before and not now their
// previous git hooks back (canonical roots, so a session still armed on the
// same worktree by another path keeps its guard).
func restoreHooks(ctx context.Context, workspace string, d *db.DB, armedBefore map[string]bool) {
	armedNow, err := ArmedRoots(ctx, d)
	if err != nil {
		log.Printf("watchman arming: the git hooks were not restored (they pass through while not armed): %v", err)
		return
	}
	for root := range armedBefore {
		if armedNow[root] {
			continue
		}
		if err := RestoreHooks(ctx, root, workspace); err != nil {
			log.Printf("watchman arming: the git hooks of %s were not restored (they pass through while not armed): %v", root, err)
		}
	}
}
