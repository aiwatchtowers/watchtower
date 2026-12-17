package sessioncleanup

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/db"
)

// DiskUsage is a workbench's worktrees on disk (spec §3.4, the settings
// screen's "On disk" line).
type DiskUsage struct {
	// Worktrees is the linked worktrees (not main, not prunable) git lists
	// for the repositories of the workbench's folders.
	Worktrees int `json:"worktrees"`
	// Idle is those whose last activity is idleFor (72 h) ago or more; one
	// whose activity cannot be measured is not idle.
	Idle int `json:"idle"`
	// CacheBytes is the allocated bytes of the cache folders the prune
	// would look at (findBuilds with the workbench's set), trash leftovers
	// included; TotalBytes is the worktrees' own.
	CacheBytes int64 `json:"cache_bytes"`
	TotalBytes int64 `json:"total_bytes"`
	// Partial: the budget ran out, or a git read, a walk or a size failed;
	// the counts are what was counted.
	Partial bool `json:"partial"`
}

// DiskUsageBudget is the budget of one WorkbenchDiskUsage (spec §3.4).
const DiskUsageBudget = 60 * time.Second

// WorkbenchDiskUsage counts the linked worktrees of the repositories of
// folders (a workbench's live folders), each repository once: how many,
// how many are idle, and the bytes of their cache folders (the cache set of
// settings) and of the worktrees. It is read-only and takes no lock: it
// runs git rev-parse and worktree list, reads the admin dirs, and walks.
// d needs Git, DB (WorktreeLastSeen, for the activity) and Sizer (nil
// leaves every size unknown: Partial); Clock is the idle clock. A folder
// that is not a git repository counts nothing. Over budget, or on any
// failure past the git binary, the result is Partial, never an error;
// ErrNoGit when there is no git.
func WorkbenchDiskUsage(ctx context.Context, d Deps, folders []string, settings db.WorktreeCleanupSettings,
	budget time.Duration) (DiskUsage, error) {
	bin, ok := d.Git.GitBinary()
	if !ok {
		return DiskUsage{}, ErrNoGit
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	g := gitCmd{run: d.Git, bin: bin}
	cs := cacheSetOf(settings)
	var u DiskUsage
	seen := map[string]bool{}
	for _, folder := range folders {
		if ctx.Err() != nil {
			u.Partial = true
			break
		}
		in, err := inGitRepository(folder)
		if err != nil {
			u.Partial = true
			continue
		}
		if !in {
			continue
		}
		list, admins, common, err := listWorktrees(ctx, g, folder)
		if err != nil {
			u.Partial = true
			continue
		}
		if seen[common] {
			continue
		}
		seen[common] = true
		for _, w := range list {
			if w.Bare || w.Main || w.Prunable {
				continue
			}
			if ctx.Err() != nil {
				u.Partial = true // the budget is spent: what was counted
				return u, nil
			}
			u.Worktrees++
			u.Partial = !u.countWorktree(ctx, d, cs, w.Root, admins[w.Root]) || u.Partial
		}
	}
	return u, nil
}

// listWorktrees is the repository of folder: its worktrees (roots
// symlink-resolved), their admin dirs and the common dir.
func listWorktrees(ctx context.Context, g gitCmd, folder string) ([]worktree, map[string]string, string, error) {
	out, err := g.output(ctx, folder, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, nil, "", fmt.Errorf("locating the repository of %s: %w", folder, err)
	}
	common := absFrom(folder, string(trimNewline(out)))
	if out, err = g.output(ctx, folder, worktreeListArgs...); err != nil {
		return nil, nil, "", fmt.Errorf("listing worktrees: %w", err)
	}
	list, err := parseWorktrees(out)
	if err != nil {
		return nil, nil, "", err
	}
	for i := range list {
		list[i].Root = resolvePath(list[i].Root)
	}
	admins, err := readAdminDirs(common)
	if err != nil {
		return nil, nil, "", err
	}
	return list, admins, common, nil
}

// trimNewline drops git's trailing newline only: a path may end in a
// space.
func trimNewline(out []byte) []byte {
	if n := len(out); n > 0 && out[n-1] == '\n' {
		return out[:n-1]
	}
	return out
}

// countWorktree adds root's idleness and sizes to u; false when any of
// them could not be counted whole.
func (u *DiskUsage) countWorktree(ctx context.Context, d Deps, cs CacheSet, root, admin string) bool {
	whole := true
	left := func() time.Duration {
		dl, _ := ctx.Deadline()
		return time.Until(dl)
	}
	if admin == "" {
		whole = false
	} else if at, err := lastActivityWithin(ctx, d, cs, root, admin, left()); err != nil {
		whole = false
	} else if clockNow(d).Sub(at) >= idleFor {
		u.Idle++
	}
	if d.Sizer == nil {
		return false
	}
	finds, err := findBuildDirs(ctx, cs, root, left())
	if err != nil {
		whole = false
	}
	var caches int64
	for _, f := range finds {
		n, known := d.Sizer.Size(ctx, f.path, left())
		caches += n
		whole = whole && known
	}
	n, known := d.Sizer.Size(ctx, root, left())
	// The caches are within the worktree, so they never weigh more than
	// it: each size dedups hard links within its own folder only, and a
	// file linked from two caches would count twice. Only a known total
	// bounds them; a partial one (0 included) would drop real cache bytes.
	if known {
		caches = min(caches, n)
	}
	u.CacheBytes += caches
	u.TotalBytes += n
	return whole && known
}
