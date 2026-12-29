package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"watchtower/internal/gitbin"
)

// CloseReady is why closing r's session now would leave its row or strand
// unmerged work, in words; none = ready (spec 2026-12-29-watchman-manager
// D17, §4.6). An unattended close asks it before it stops the agent, so it
// judges what the cleanup after the stop would: the same evaluation, except
// that the session's own terminal, and any process in its worktree (the
// agent's own cannot be told from another's yet), hold nothing. On top of
// the cleanup's rules, which pass pushed work, each commit that would go
// must be merged: in the default branch or under one of mergedHeads. The
// worktree the session works in counts whoever owns it, and so does another
// session at work in it; a session whose place is not known is not ready. It removes nothing and takes no lock. The
// cleanup re-checks its own rules only, not the merge: the close asks this
// again once the agent is stopped.
func CloseReady(ctx context.Context, d Deps, r Request, mergedHeads []string) ([]string, error) {
	r.beforeStop, r.NoSize = true, true
	if plain, err := nonGitClose(ctx, d, r); err != nil {
		return nil, err
	} else if plain {
		return []string{"the session's folder is not in a repository, so its work cannot be checked"}, nil
	}
	b, err := newBuilder(ctx, d, r)
	if err != nil {
		return nil, err
	}
	var blocks []string
	for _, it := range b.evaluate(ctx).Items {
		if why := b.closeBlock(ctx, it, mergedHeads); why != "" {
			blocks = append(blocks, fmt.Sprintf("%s %s: %s", it.Kind, it.Name, why))
		}
	}
	if why := b.workedInBlock(ctx, mergedHeads); why != "" {
		blocks = append(blocks, why)
	}
	return blocks, nil
}

// closeBlock is why item it blocks the close, "" when it does not.
func (b *builder) closeBlock(ctx context.Context, it Item, heads []string) string {
	switch {
	case it.Error != "":
		return "could not be checked"
	case it.Action == ActionKeep && GroupOf(it.Reason) == GroupNotOurs:
		return ""
	case it.Action == ActionKeep:
		return ReasonPhrase(it.Reason)
	case it.Kind == KindBranch:
		sha, ok := b.repo.branchTip(it.Name)
		if !ok {
			return "could not be checked"
		}
		return b.unmerged(ctx, sha, heads)
	case it.Kind == KindWorktree:
		for _, w := range b.repo.worktrees {
			if it.Key == "worktree:"+w.Root {
				return b.unmergedIn(ctx, w, heads)
			}
		}
		return "could not be checked"
	}
	return "" // a leftover, an orphan or a bundle holds no commits
}

// workedInBlock is why the worktree the session's agent works in blocks the
// close, "" when it does not. One the cleanup would remove was judged as an
// item too; here it is the ones it never removes: the main folder, or a
// worktree that is not the session's.
func (b *builder) workedInBlock(ctx context.Context, heads []string) string {
	cwd := b.activity[b.req.SessionID].AgentCwd
	if cwd == "" {
		return "where the session works is not known"
	}
	in := b.worktreeOf(cwd)
	if b.inRemovedWorktree(cwd, in) {
		return ""
	}
	if in == nil {
		if gitbin.InsideRepository(cwd) {
			return "the session works outside its repository"
		}
		return ""
	}
	var why string
	if dirty, err := b.repo.isDirty(ctx, in.Root); err != nil {
		why = "could not be checked"
	} else if dirty {
		why = ReasonPhrase(ReasonUncommittedChanges)
	} else {
		why = b.unmergedIn(ctx, *in, heads)
	}
	if why == "" {
		// The ownership catch answers before the shared-worktree one, so for a
		// worktree the session does not own nobody has looked.
		reason, _ := b.sessionWorkingIn(func(a SessionActivity) bool {
			return a.ID != b.req.SessionID && b.worktreeOf(a.AgentCwd) == in
		})
		why = ReasonPhrase(reason)
	}
	if why == "" {
		return ""
	}
	return fmt.Sprintf("the session works in %s: %s", filepath.Base(in.Root), why)
}

// inRemovedWorktree reports whether cwd lay in a worktree of the session that
// is gone (a close died after it removed it): nothing is left there, and the
// checkout in around it (nil = none) is not where it worked. Only the session's
// own record of that worktree says so; any other folder that is gone was a
// folder of in, whose state still counts.
func (b *builder) inRemovedWorktree(cwd string, in *worktree) bool {
	for root := range b.ledgerRoots {
		if !pathWithin(cwd, root) || (in != nil && len(root) <= len(in.Root)) {
			continue
		}
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// worktreeOf is the innermost worktree of the repository that holds cwd, nil =
// none.
func (b *builder) worktreeOf(cwd string) *worktree {
	var in *worktree
	for i, w := range b.repo.worktrees {
		if pathWithin(cwd, w.Root) && (in == nil || len(w.Root) > len(in.Root)) {
			in = &b.repo.worktrees[i]
		}
	}
	return in
}

func (b *builder) unmergedIn(ctx context.Context, w worktree, heads []string) string {
	sha, err := b.repo.recordedHead(w)
	if err != nil {
		return "could not be checked"
	}
	return b.unmerged(ctx, sha, heads)
}

// unmerged is why commit sha does not count as merged, "" when it does. A
// merged head git cannot compare (its commit is gone) blocks only when no
// other one holds sha.
func (b *builder) unmerged(ctx context.Context, sha string, heads []string) string {
	in, err := b.repo.inDefault(ctx, sha)
	if err == nil && in {
		return ""
	}
	failed := err != nil
	for _, h := range heads {
		_, code, err := b.repo.git.exitCode(ctx, b.repo.folder, "merge-base", "--is-ancestor", sha, h)
		if err == nil && code == 0 {
			return ""
		}
		failed = failed || err != nil
	}
	if failed {
		return "whether its commits are merged could not be checked"
	}
	return "its commits are not merged"
}
