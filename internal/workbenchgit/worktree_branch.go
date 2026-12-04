package workbenchgit

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
)

// branchSlugUnsafe is what a branch name loses on its way to a slug.
var branchSlugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// BranchSlug is the worktree slug for an existing branch: "br-" and the
// branch lowercased, every run of other characters a dash, within maxSlug.
func BranchSlug(branch string) string {
	s := strings.Trim(branchSlugUnsafe.ReplaceAllString(strings.ToLower(branch), "-"), "-")
	s = "br-" + s
	if len(s) > maxSlug {
		s = s[:maxSlug]
	}
	return strings.TrimRight(s, "-")
}

// BranchWorktree makes a worktree under .claude/worktrees with an existing
// branch checked out — the local branch when there is one, else a new local
// branch at origin/<branch> (the caller fetched it), tracking it whenever a
// fetch refspec covers it (whatever branch.autoSetupMerge says). No wt/ branch is
// made: the worktree reads as the owner's own (WorktreeOrigin's Manual), so
// a session cleanup never removes it or its branch. The branch must not be
// checked out anywhere else (git refuses). Includes are copied as for a
// placed worktree. A refusal or a failed git command leaves Created false.
func BranchWorktree(ctx context.Context, o Options, branch string) (res WorktreeResult) {
	res = WorktreeResult{Included: []string{}, IncludeWarnings: []string{}}
	if branch == "" || strings.HasPrefix(branch, "-") {
		res.Refused, res.RefusedDetail = RefusedInvalidName, "no branch to check out"
		return res
	}
	st, r := readStatus(ctx, o)
	switch {
	case !st.GitAvailable:
		res.Refused = RefusedGitUnavailable
		return res
	case r == nil:
		res.Refused = RefusedNotGit
		return res
	case !st.StatusOK:
		res.Refused, res.Error = RefusedGitFailed, st.StatusError
		return res
	case st.Unborn:
		res.Refused = RefusedUnborn
		return res
	}
	p := paths{topLevel: st.TopLevel, gitDir: st.GitDir, commonDir: st.CommonDir}
	prefix, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res
	}
	slug, err := r.freeSlug(ctx, p.topLevel, BranchSlug(branch), nil)
	if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res
	}
	res.Branch, res.BaseBranch = branch, branch
	res.Path = filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), slug)
	if err := ensureExcludeLine(p.commonDir, "session worktrees", worktreeExcludeLine); err != nil {
		res.Warning = clip("adding the exclude line: " + err.Error())
	}
	if err := ensureExcludeLine(p.commonDir, "include staging", includeStageExcludeLine); err != nil {
		res.Warning = joinWarning(res.Warning, "adding the exclude line: "+err.Error())
	}
	_, code, err := r.run(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil && code != 1 {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res
	}
	args := []string{"worktree", "add", res.Path, branch}
	if code == 1 {
		// No --track: autoSetupMerge=true (forced, whatever the owner's
		// config) sets the upstream when a fetch refspec covers
		// origin/<branch>, and skips it in a single-branch clone, where an
		// explicit --track fails ("cannot set up tracking information") and
		// no worktree would ever be made.
		args = []string{"-c", "branch.autoSetupMerge=true", "worktree", "add", "-b", branch, res.Path, "origin/" + branch}
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		res.Error = gitError(err)
		return res
	}
	newBranch := ""
	if code == 1 {
		newBranch = branch
	}
	err = realWorktreesFolder(p.topLevel)
	if err == nil {
		err = r.addWorktree(ctx, p, res.Path, newBranch, args)
	}
	unlock()
	if err != nil {
		res.Error = gitError(err)
		return res
	}
	if base, err := r.git(ctx, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}"); err == nil {
		res.Base = strings.TrimSpace(string(base))
	}
	// The same tail as a placed worktree: includes first, then the cwd made
	// under the worktree through os.Root, never through a symlink.
	r.finishWorktree(ctx, p, &res, showPrefix(prefix), false)
	return res
}
