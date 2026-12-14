package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"watchtower/internal/gitdir"
)

// RefusedUnborn is the refusal for a repository with no commit to cut a
// worktree branch from.
const RefusedUnborn = "unborn"

// worktreesDir is where session worktrees live, relative to the top level;
// worktreeExcludeLine keeps them out of the main folder's git status.
const (
	worktreesDir        = ".claude/worktrees"
	worktreeExcludeLine = "/.claude/worktrees/"
	worktreeBranchRoot  = "wt/"
	maxSlug             = 40
)

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// WorktreeRequest is one `workbench worktree create`.
type WorktreeRequest struct {
	Slug string // already ASCII-folded by the caller; validated here
	// Taken are wt/… branch names a session row still holds: never handed
	// out again, even once their branch and directory are gone, so a resume
	// of that row never lands in another session's worktree.
	Taken []string
}

// WorktreeResult is the `workbench worktree create` and `ensure` envelope.
type WorktreeResult struct {
	WorkbenchID     int64    `json:"workbench_id"`
	Created         bool     `json:"created"`
	Path            string   `json:"path"`        // the worktree's top level
	Cwd             string   `json:"cwd"`         // Path + the workbench folder's prefix
	Branch          string   `json:"branch"`      // wt/<slug>
	Base            string   `json:"base"`        // full commit id
	BaseBranch      string   `json:"base_branch"` // "" when detached
	BaseDirty       bool     `json:"base_dirty"`
	Included        []string `json:"included"`
	IncludeWarnings []string `json:"include_warnings"`
	Refused         string   `json:"refused"`
	RefusedDetail   string   `json:"refused_detail"`
	Error           string   `json:"error"`
	Warning         string   `json:"warning"`

	// cwdRefused: the workbench folder is no real folder in the worktree
	// (a committed symlink on its path), so Cwd is the top (finishWorktree).
	cwdRefused bool
}

// CreateWorktree checks out a new branch wt/<slug> from the folder's HEAD
// in <top level>/.claude/worktrees/<slug> (a taken name — an existing
// branch or directory, or one in req.Taken — gets -2, -3, …),
// keeps that directory out of the main folder's status, and copies the
// .worktreeinclude paths into it. A failure after the worktree exists is a
// Warning: the worktree is returned and usable (spec §5).
func CreateWorktree(ctx context.Context, o Options, req WorktreeRequest) (res WorktreeResult) {
	if !validSlug(req.Slug) {
		return refuseSlug()
	}
	res, r, p, prefix, ok := openForWorktree(ctx, o)
	if !ok {
		return res
	}
	slug, err := r.freeSlug(ctx, p.topLevel, req.Slug, req.Taken)
	if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res
	}
	r.placeWorktree(ctx, p, &res, prefix, slug)
	return res
}

// validSlug: lowercase letters, digits and dashes, at most maxSlug, and not
// a spare's name — "spare" itself is refused too, since a taken wt/spare
// would be suffixed into one (spare-2).
func validSlug(slug string) bool {
	return slugPattern.MatchString(slug) && len(slug) <= maxSlug &&
		slug != spareSlugRoot && !strings.HasPrefix(slug, spareSlugRoot+"-")
}

func refuseSlug() WorktreeResult {
	return WorktreeResult{
		Included: []string{}, IncludeWarnings: []string{},
		Refused: RefusedInvalidName, RefusedDetail: "a slug is lowercase letters, digits and dashes, at most 40, and not spare-…",
	}
}

// openForWorktree reads the folder's repository for a new worktree: the
// result carries Base (the folder's HEAD), BaseBranch and BaseDirty, and
// prefix is the folder's path inside the repository. ok false = res is the
// refusal.
func openForWorktree(ctx context.Context, o Options) (res WorktreeResult, r *repo, p paths, prefix string, ok bool) {
	res = WorktreeResult{Included: []string{}, IncludeWarnings: []string{}}
	st, r := readStatus(ctx, o)
	switch {
	case !st.GitAvailable:
		res.Refused = RefusedGitUnavailable
		return res, nil, p, "", false
	case r == nil:
		res.Refused = RefusedNotGit
		return res, nil, p, "", false
	case !st.StatusOK:
		res.Refused, res.Error = RefusedGitFailed, st.StatusError
		return res, nil, p, "", false
	case st.Unborn:
		res.Refused = RefusedUnborn
		return res, nil, p, "", false
	}
	p = paths{topLevel: st.TopLevel, gitDir: st.GitDir, commonDir: st.CommonDir}
	base, err := r.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res, nil, p, "", false
	}
	pre, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res, nil, p, "", false
	}
	res.Base, res.BaseBranch, res.BaseDirty = strings.TrimSpace(string(base)), st.Branch, st.Dirty
	return res, r, p, showPrefix(pre), true
}

// placeWorktree is `worktree add -b wt/<slug>` at <top>/.claude/worktrees/<slug>
// from res.Base, then the cwd and the include copies (finishWorktree).
func (r *repo) placeWorktree(ctx context.Context, p paths, res *WorktreeResult, prefix, slug string) {
	res.Branch = worktreeBranchRoot + slug
	res.Path = filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), slug)
	if err := ensureExcludeLine(ctx, p.commonDir, "session worktrees", worktreeExcludeLine); err != nil {
		res.Warning = clip("adding the exclude line: " + err.Error())
	}
	if err := ensureExcludeLine(ctx, p.commonDir, "include staging", includeStageExcludeLine); err != nil {
		res.Warning = joinWarning(res.Warning, "adding the exclude line: "+err.Error())
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		res.Error = gitError(err)
		return
	}
	err = realWorktreesFolder(p.topLevel)
	if err == nil {
		_, err = r.git(ctx, "worktree", "add", "-b", res.Branch, res.Path, res.Base)
	}
	unlock()
	if err != nil {
		res.Error = gitError(err)
		return
	}
	r.finishWorktree(ctx, p, res, prefix, false)
}

// finishWorktree marks res created, copies the .worktreeinclude paths into
// it (replace: see includeInto) and then sets its cwd (made empty for a
// subfolder workbench whose folder holds no committed or included file). The cwd's
// folders are read and made under the worktree through os.Root, never
// through a symlink: a component the commit holds as a symlink (or a file)
// leaves the cwd at the worktree's top with a Warning, and cwdRefused set.
func (r *repo) finishWorktree(ctx context.Context, p paths, res *WorktreeResult, prefix string, replace bool) {
	res.Created = true
	res.Cwd = res.Path
	// Includes first: a workbench folder that is itself an ignored, included
	// folder (`local/`) is copied in whole, not skipped as an existing one.
	res.Included, res.IncludeWarnings = includeInto(ctx, r, p, res.Path, replace)
	if prefix != "" {
		created, err := realFolderUnder(res.Path, prefix)
		switch {
		case err != nil:
			res.cwdRefused = true
			res.Warning = joinWarning(res.Warning, "the workbench folder "+prefix+" is not a folder in the worktree ("+err.Error()+"); the session starts at its top")
		case created:
			res.Cwd = filepath.Join(res.Path, filepath.FromSlash(prefix))
			// A subfolder workbench whose folder holds no committed file:
			// the session still needs its cwd.
			res.Warning = joinWarning(res.Warning, "the workbench folder "+prefix+" is not in the commit; created it empty")
		default:
			res.Cwd = filepath.Join(res.Path, filepath.FromSlash(prefix))
		}
	}
}

// joinWarning appends next to an earlier warning.
func joinWarning(prev, next string) string {
	if prev == "" {
		return clip(next)
	}
	return clip(prev + "; " + next)
}

// freeSlug is slug, or slug-2, slug-3, … (the base trimmed so the name
// stays within maxSlug) — the first whose branch and directory are both
// free and whose branch no session row holds (taken).
func (r *repo) freeSlug(ctx context.Context, top, slug string, taken []string) (string, error) {
	held := make(map[string]bool, len(taken))
	for _, b := range taken {
		held[b] = true
	}
	for n := 1; n < 1000; n++ {
		cand := slug
		if n > 1 {
			suffix := fmt.Sprintf("-%d", n)
			cand = strings.TrimRight(slug[:min(len(slug), maxSlug-len(suffix))], "-") + suffix
		}
		if held[worktreeBranchRoot+cand] {
			continue
		}
		_, code, err := r.run(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+worktreeBranchRoot+cand)
		if err != nil && code != 1 {
			return "", err
		}
		if code == 0 {
			continue
		}
		if _, statErr := os.Lstat(filepath.Join(top, filepath.FromSlash(worktreesDir), cand)); statErr == nil {
			continue
		}
		return cand, nil
	}
	return "", fmt.Errorf("no free name for %s", slug)
}

// ensureExcludeLine appends line, under a "# watchtower: <comment>" line,
// to <commonDir>/info/exclude unless a line equal to it is already there;
// the owner's lines are never rewritten. A line already present returns
// after a lock-free read; an append runs under the exclude lock every
// Watchtower writer of that file takes (gitdir.LockExclude), waited for with
// ctx, and checks again under it.
func ensureExcludeLine(ctx context.Context, commonDir, comment, line string) error {
	file := filepath.Join(commonDir, "info", "exclude")
	if _, has, err := readExcludeHas(file, line); err != nil || has {
		return err
	}
	unlock, err := gitdir.LockExclude(ctx, commonDir)
	if err != nil {
		return err
	}
	defer unlock()
	raw, has, err := readExcludeHas(file, line)
	if err != nil || has {
		return err
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	prefix := ""
	if len(raw) > 0 && !strings.HasSuffix(string(raw), "\n") {
		prefix = "\n"
	}
	_, werr := f.WriteString(prefix + "# watchtower: " + comment + "\n" + line + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// readExcludeHas reads the exclude file (missing reads as empty) and reports
// whether a line equal to line, spaces trimmed, is in it.
func readExcludeHas(file, line string) (raw []byte, has bool, err error) {
	raw, err = os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	for l := range strings.SplitSeq(string(raw), "\n") {
		if strings.TrimSpace(l) == line {
			return raw, true, nil
		}
	}
	return raw, false, nil
}

// EnsureWorktree puts a placed session's worktree back at path from its
// branch — a resume after #535's cleanup removed it, or after the owner
// deleted the directory (spec §7) — and copies the include paths again. An
// existing directory at path is left alone (Created false, no error); a
// missing branch is RefusedUnknownBranch. Cwd is found as CreateWorktree's
// (finishWorktree). It writes nothing but the new worktree: no remove,
// reset or checkout, and no force flag.
func EnsureWorktree(ctx context.Context, o Options, path, branch string) (res WorktreeResult) {
	res = WorktreeResult{Path: path, Branch: branch, Included: []string{}, IncludeWarnings: []string{}}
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
	}
	root := filepath.Join(st.TopLevel, filepath.FromSlash(worktreesDir))
	if filepath.Dir(filepath.Clean(path)) != root || !strings.HasPrefix(branch, worktreeBranchRoot) {
		res.Refused, res.RefusedDetail = RefusedInvalidName, "not a session worktree: "+path
		return res
	}
	if _, err := os.Lstat(path); err == nil {
		return res
	}
	if _, code, err := r.run(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); code == 1 {
		res.Refused, res.RefusedDetail = RefusedUnknownBranch, branch
		return res
	} else if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res
	}
	// A directory deleted by hand leaves its admin entry, and `worktree add`
	// refuses a registered path (--force is never used), so stale entries go
	// first. `worktree prune` drops every prunable entry, not only ours, which
	// is acceptable here only because a prunable entry is one whose directory
	// is already gone: nothing on disk is touched.
	unlock, err := LockWorktrees(ctx, st.CommonDir)
	if err != nil {
		res.Error = gitError(err)
		return res
	}
	err = realWorktreesFolder(st.TopLevel)
	if err == nil {
		_, err = r.git(ctx, "worktree", "prune")
	}
	if err == nil {
		_, err = r.git(ctx, "worktree", "add", path, branch)
	}
	unlock()
	if err != nil {
		res.Error = gitError(err)
		return res
	}
	p := paths{topLevel: st.TopLevel, gitDir: st.GitDir, commonDir: st.CommonDir}
	// The session folder is found as a new worktree's is (finishWorktree:
	// the workbench folder's path below the top, never through a symlink),
	// so a restored worktree's session lands where it first did.
	prefix := ""
	if pre, err := r.git(ctx, "rev-parse", "--show-prefix"); err == nil {
		prefix = showPrefix(pre)
	} else {
		res.Warning = joinWarning(res.Warning, "reading the workbench folder's place in the repository: "+gitError(err)+"; the session starts at the worktree's top")
	}
	r.finishWorktree(ctx, p, &res, prefix, false)
	return res
}

// Origin says who made a session worktree.
type Origin string

const (
	// OriginSubagent is a Claude Code subagent worktree (agent-<hex>).
	OriginSubagent Origin = "subagent"
	// OriginPlaced is a worktree Watchtower placed for a session (wt/ branch).
	OriginPlaced Origin = "placed"
	// OriginManual is anything else.
	OriginManual Origin = "manual"
	// OriginSpare is a workbench's spare worktree (spare-<id>), made ahead
	// of the session that will claim it.
	OriginSpare Origin = "spare"
	// OriginSession is never returned by WorktreeOrigin: the cleanup sweep
	// sets it on a worktree whose recording session it knows.
	OriginSession Origin = "session"
)

var subagentNamePattern = regexp.MustCompile(`^agent-[0-9a-f]+$`)

// WorktreeOrigin classifies the worktree at root with the given branch. Only
// a direct child of <topLevel>/.claude/worktrees can be subagent or placed;
// paths are compared as given (callers pass resolved paths).
func WorktreeOrigin(topLevel, root, branch string) Origin {
	parent := filepath.Join(topLevel, filepath.FromSlash(worktreesDir))
	if filepath.Dir(filepath.Clean(root)) != parent {
		return OriginManual
	}
	if subagentNamePattern.MatchString(filepath.Base(root)) {
		return OriginSubagent
	}
	if spareNamePattern.MatchString(filepath.Base(root)) {
		return OriginSpare
	}
	if strings.HasPrefix(branch, worktreeBranchRoot) {
		return OriginPlaced
	}
	return OriginManual
}

// realWorktreesFolder refuses a .claude or .claude/worktrees under top
// that is not a real folder (a symlink, or one it cannot read): git makes
// the worktree's parents with mkdir -p, which follows a symlink out of the
// repository (spec 2026-12-02 §2b). A missing one is made. Called under
// LockWorktrees, right before the worktree add, as RegisterSpare's check.
func realWorktreesFolder(top string) error {
	if _, err := realFolderUnder(top, worktreesDir); err != nil {
		return fmt.Errorf("%s is not a real folder: %w", worktreesDir, err)
	}
	return nil
}

// realFolderUnder makes sure every component of prefix (slash-separated)
// is a real folder under root, making the missing ones, through os.Root:
// nothing outside root is read or written, and a symlink or file component
// is an error. created: at least one folder was made.
func realFolderUnder(root, prefix string) (created bool, err error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return false, err
	}
	defer func() { _ = r.Close() }()
	rel := ""
	for part := range strings.SplitSeq(prefix, "/") {
		rel = filepath.Join(rel, part)
		info, err := r.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			if err := r.Mkdir(rel, 0o755); err != nil {
				return created, err
			}
			created = true
			continue
		}
		if err != nil {
			return created, err
		}
		if !info.IsDir() { // Lstat: a symlink is not a folder
			return created, fmt.Errorf("%s is not a folder", filepath.ToSlash(rel))
		}
	}
	return created, nil
}
