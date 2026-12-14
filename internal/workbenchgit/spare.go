package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"watchtower/internal/gitbin"
)

// A spare is a worktree made ahead of time for a workbench, at
// <top>/.claude/worktrees/spare-<id> on wt/spare-<id>, that the next
// worktree start claims instead of running `git worktree add` on the click
// path (#2544). `git worktree lock` with SpareReadyReason is its ready
// marker: only a clean spare locked with exactly that reason is claimed, and
// the lock keeps it out of every cleanup. Only a tree whose ownership marker
// names the workbench (spare_owner.go) is the spare: anything else at its
// path is never claimed nor removed. No call here forces anything on a tree
// that is not the build's own unfinished output (PROJ-18), runs a filter
// driver of the repository's (withSpareWork), or deletes a branch whose
// commits are found nowhere else (deleteIfReachable).

const spareSlugRoot = "spare"

// gitInitializingLock is the lock reason `git worktree add` holds while it
// runs (git runs under LC_ALL=C, gitbin): a prep killed mid-add leaves it.
const gitInitializingLock = "initializing"

var spareNamePattern = regexp.MustCompile(`^spare-[0-9]+$`)

// ErrSpareDirty means the spare holds modified, untracked or ignored work,
// so it is neither marked ready, claimed nor removed; it stays for the owner.
var ErrSpareDirty = errors.New("the spare worktree has changes, left in place")

// ErrSpareHeld means a session row holds the spare's branch or the branch
// its directory is on (an old session named spare-<id>): nothing is removed.
var ErrSpareHeld = errors.New("a session holds the spare's branch, left in place")

// SpareName is the spare's directory name and its branch's slug.
func SpareName(workbenchID int64) string {
	return spareSlugRoot + "-" + strconv.FormatInt(workbenchID, 10)
}

// SpareReadyReason is the `git worktree lock --reason` of a ready spare.
func SpareReadyReason(workbenchID int64) string {
	return "watchtower spare " + strconv.FormatInt(workbenchID, 10) + " ready"
}

func spareBranch(workbenchID int64) string { return worktreeBranchRoot + SpareName(workbenchID) }

// SpareState is what FindSpare saw.
type SpareState int

const (
	// SpareNone: git lists no spare worktree for the workbench.
	SpareNone SpareState = iota
	// SpareReady: listed, locked with SpareReadyReason, owned and built
	// (its marker), and its directory is a checkout of its own.
	SpareReady
	// SpareBroken: listed but unlocked, locked for another reason, not
	// owned or not built, or its directory or .git file is gone — for
	// RepairSpare (which leaves a tree that is not owned), never claimed.
	SpareBroken
)

// spareEntry is the spare's `git worktree list --porcelain` block.
type spareEntry struct {
	found, locked, prunable bool
	path, branch, reason    string
}

// spareEntry reads the porcelain list for <top>/.claude/worktrees/spare-<id>;
// no other path counts.
func (r *repo) spareEntry(ctx context.Context, top string, workbenchID int64) (spareEntry, error) {
	out, err := r.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return spareEntry{}, err
	}
	want := filepath.Join(top, filepath.FromSlash(worktreesDir), SpareName(workbenchID))
	for block := range strings.SplitSeq(string(out), "\n\n") {
		e := spareEntry{}
		for line := range strings.SplitSeq(block, "\n") {
			key, val, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				e.path = val
			case "branch":
				e.branch = strings.TrimPrefix(val, "refs/heads/")
			case "locked":
				e.locked, e.reason = true, val
			case "prunable":
				e.prunable = true
			}
		}
		if e.path == want {
			e.found = true
			return e, nil
		}
	}
	return spareEntry{}, nil
}

// spareState is e's state; ready also needs the marker (owned, built) and
// ownCheckout.
func (r *repo) spareState(ctx context.Context, p paths, e spareEntry, workbenchID int64) SpareState {
	if !e.found {
		return SpareNone
	}
	if !e.locked || e.reason != SpareReadyReason(workbenchID) || e.prunable {
		return SpareBroken
	}
	if m, owned := spareOwned(p, e, workbenchID); !owned || !m.built() || !r.ownCheckout(ctx, p, e.path) {
		return SpareBroken
	}
	return SpareReady
}

// ownCheckout: path is a directory with a .git entry whose top level git
// names as path itself, and whose git dir is an admin entry of this
// repository (<common dir>/worktrees/<name>; git suffixes the name on a
// clash, so it is not compared) whose gitdir record points back at
// <path>/.git — not a clone put in its place. Without the .git entry no git
// runs there: git would answer from the enclosing home checkout. git
// failing to confirm it is no checkout of its own.
func (r *repo) ownCheckout(ctx context.Context, p paths, path string) bool {
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return false
	}
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		return false
	}
	out, err := r.in(path).git(ctx, "rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return false
	}
	top, gitDir, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if top != path || !sameFile(filepath.Dir(gitDir), filepath.Join(p.commonDir, "worktrees")) {
		return false
	}
	record, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return false
	}
	back := strings.TrimSpace(string(record))
	if !filepath.IsAbs(back) { // worktree.useRelativePaths
		back = filepath.Join(gitDir, back)
	}
	return sameFile(back, filepath.Join(path, ".git"))
}

// CheckSpareCheckout reports whether the workbench's spare in o.Folder's
// repository may still be installed into at folder, the session folder the
// build or SpareReusable derived: listed, unlocked, owned and built on
// wt/spare-<id> and a checkout of its own (SpareUnmarked's test), its .git
// naming its registered admin dir (gitFileNames), and folder the spare or a
// real folder in it (realFolderIn: no symlinked component). The prep asks
// it under the folder lock right before its installer writes.
func CheckSpareCheckout(ctx context.Context, o Options, workbenchID int64, folder string) error {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return err
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return err
	}
	if !e.found || e.locked || e.prunable || !spareBuiltOwned(p, e, workbenchID) || !r.ownCheckout(ctx, p, e.path) {
		return fmt.Errorf("%s is no longer the spare's checkout", e.path)
	}
	admin, err := adminDirOf(p, e.path)
	if err != nil {
		return err
	}
	if err := gitFileNames(e.path, admin); err != nil {
		return err
	}
	rel, err := filepath.Rel(e.path, folder)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return fmt.Errorf("%s is not inside the spare %s", folder, e.path)
	}
	if rel != "." && !realFolderIn(e.path, filepath.ToSlash(rel)) {
		return fmt.Errorf("%s is not a real folder in the spare", folder)
	}
	return nil
}

// CheckoutTop is the top level of the checkout holding folder; inside is
// false (with no error) for a folder in no repository. Any other failure to
// tell is the error.
func CheckoutTop(ctx context.Context, folder string) (top string, inside bool, err error) {
	if inside, err = insideRepository(folder); err != nil || !inside {
		return "", false, err
	}
	_, p, err := openPaths(ctx, Options{Folder: folder})
	if err != nil {
		return "", false, err
	}
	return p.topLevel, true, nil
}

// HeldMissingFolder reports whether the checkout holding folder (an
// existing ancestor of missing, a folder gone from disk) is the one that
// held missing: missing — compared along folder's symlink-resolved path, as
// git prints the top level — lies below its top level, and its HEAD tracks
// a file strictly below it (a literal pathspec; a blob or a submodule at
// missing itself is no evidence). top is that checkout's top level, "" for
// a folder in no repository (held false, no error).
func HeldMissingFolder(ctx context.Context, folder, missing string) (top string, held bool, err error) {
	top, inside, err := CheckoutTop(ctx, folder)
	if err != nil || !inside {
		return "", false, err
	}
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return top, false, err
	}
	tail, err := filepath.Rel(folder, missing)
	if err != nil || !filepath.IsLocal(tail) {
		return top, false, nil // missing is not below folder: not this checkout's
	}
	rel, err := filepath.Rel(top, filepath.Join(resolved, tail))
	if err != nil || !filepath.IsLocal(rel) {
		return top, false, nil // not below the top: not this checkout's
	}
	r, err := open(Options{Folder: top})
	if err != nil {
		return top, false, err
	}
	slash := filepath.ToSlash(rel)
	out, err := r.git(ctx, "--literal-pathspecs", "ls-tree", "-r", "-z", "HEAD", "--", slash)
	if err != nil {
		return top, false, err
	}
	for entry := range strings.SplitSeq(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 && f[1] == "blob" && strings.HasPrefix(name, slash+"/") {
			return top, true, nil
		}
	}
	return top, false, nil
}

// gitFileLimit bounds the read of a worktree's .git file (one gitdir line).
const gitFileLimit = 4096

// gitFileNames: the .git entry in the folder path is a regular file whose
// "gitdir:" line names admin (os.SameFile) — the folder is still the
// checkout registered there, not another one put in its place.
func gitFileNames(path, admin string) error {
	name := filepath.Join(path, ".git")
	info, err := os.Lstat(name)
	if err != nil {
		return fmt.Errorf("%s is no longer the spare's checkout: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is no longer the spare's checkout: its .git is not a file", path)
	}
	f, err := os.Open(name)
	if err != nil {
		return fmt.Errorf("%s is no longer the spare's checkout: %w", path, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, gitFileLimit))
	if err != nil {
		return fmt.Errorf("%s is no longer the spare's checkout: %w", path, err)
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if ok && !filepath.IsAbs(dir) { // worktree.useRelativePaths
		dir = filepath.Join(path, dir)
	}
	if !ok || !sameFile(dir, admin) {
		return fmt.Errorf("%s is no longer the spare's checkout: its .git names another git dir", path)
	}
	return nil
}

// sameFile: a and b name the same file (os.SameFile); false when either
// cannot be read.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// spareDirty: the spare has modified tracked or untracked (not ignored)
// files. The read is guarded as readStatus's is (filter drivers off through
// the runner; a submodule, its own repository with its own config, is not
// entered — `worktree remove` refuses a tree holding one anyway).
func (r *repo) spareDirty(ctx context.Context, path string) (bool, error) {
	out, err := r.in(path).git(ctx, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// in is r running in dir — the same git and runner.
func (r *repo) in(dir string) *repo {
	return &repo{o: Options{Folder: dir, Run: r.o.Run, Locate: r.o.Locate}, bin: r.bin}
}

// openPaths opens o.Folder's repository and reads where it lives.
func openPaths(ctx context.Context, o Options) (*repo, paths, error) {
	r, err := open(o)
	if err != nil {
		return nil, paths{}, err
	}
	p, err := r.locatePaths(ctx)
	if err != nil {
		return nil, paths{}, err
	}
	return r, p, nil
}

// deleteIfReachable deletes the local branch b when its tip is an ancestor
// of the folder's HEAD or another ref contains it: no commit is lost. The
// delete is `update-ref -d` against the tip it checked, so a branch that
// moved since is kept (git refuses); a symbolic ref at the name is deleted
// itself (--no-deref), and the branch's config section with it. A missing branch is no failure; one
// checked out in a worktree, or whose commits are found nowhere else, is
// kept and reported as an error.
func (r *repo) deleteIfReachable(ctx context.Context, b string) error {
	ref := "refs/heads/" + b
	if _, code, err := r.run(ctx, "show-ref", "--verify", "--quiet", ref); code == 1 {
		return nil
	} else if err != nil {
		return err
	}
	list, err := r.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	if slices.Contains(strings.Split(string(list), "\n"), "branch "+ref) {
		return keep(fmt.Errorf("the branch %s is checked out in a worktree, kept", b))
	}
	out, err := r.git(ctx, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return err
	}
	tip := strings.TrimSpace(string(out))
	reachable := false
	if _, code, err := r.run(ctx, "merge-base", "--is-ancestor", tip, "HEAD"); code == 0 {
		reachable = true
	} else if code != 1 {
		return err
	}
	if !reachable {
		refs, err := r.git(ctx, "for-each-ref", "--contains", tip, "--format=%(refname)")
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(strings.TrimSpace(string(refs)), "\n") {
			if line != "" && line != ref {
				reachable = true
				break
			}
		}
	}
	if !reachable {
		return keep(fmt.Errorf("the branch %s holds commits found nowhere else, kept", b))
	}
	// --no-deref: a symbolic ref left at the name goes, never its target.
	if _, err := r.git(ctx, "update-ref", "--no-deref", "-d", ref, tip); err != nil {
		return keep(fmt.Errorf("the branch %s is kept: %s", b, gitError(err)))
	}
	// Its config section (upstream, description) goes with it; none is fine.
	if _, err := r.git(ctx, "config", "--remove-section", "branch."+b); err != nil && !strings.Contains(gitError(err), "no such section") {
		return fmt.Errorf("the branch %s is deleted; its config section stays: %s", b, gitError(err))
	}
	return nil
}

// FindSpare reports the workbench's spare in o.Folder's repository: its
// path and state (SpareNone with path "" when git lists none).
func FindSpare(ctx context.Context, o Options, workbenchID int64) (string, SpareState, error) {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return "", SpareNone, err
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return "", SpareNone, err
	}
	return e.path, r.spareState(ctx, p, e, workbenchID), nil
}

// BuildSpare is RegisterSpare then Populate: the whole build in one call.
func BuildSpare(ctx context.Context, o Options, workbenchID int64, held []string) (WorktreeResult, error) {
	b, res, err := RegisterSpare(ctx, o, workbenchID, held)
	if err != nil {
		return res, err
	}
	return b.Populate(ctx)
}

// openForSpare is openForWorktree without its full-tree `git status`: a
// build needs the repository's paths, the folder's HEAD (Base; none is
// RefusedUnborn) and its prefix, and its caller (the prep) has read the
// home folder's status already — one full scan per build. BaseBranch and
// BaseDirty stay empty: nobody reads them off a spare's build.
func openForSpare(ctx context.Context, o Options) (res WorktreeResult, r *repo, p paths, prefix string, ok bool) {
	res = WorktreeResult{Included: []string{}, IncludeWarnings: []string{}}
	r, p, available, _, err := probe(ctx, o)
	switch {
	case r == nil && !available:
		res.Refused = RefusedGitUnavailable
		return res, nil, p, "", false
	case r == nil:
		res.Refused = RefusedNotGit
		return res, nil, p, "", false
	case err != nil:
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res, nil, p, "", false
	}
	base, code, err := r.run(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	switch {
	case code == 1:
		res.Refused = RefusedUnborn
		return res, nil, p, "", false
	case err != nil:
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res, nil, p, "", false
	}
	pre, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		res.Refused, res.Error = RefusedGitFailed, gitError(err)
		return res, nil, p, "", false
	}
	res.Base = strings.TrimSpace(string(base))
	return res, r, p, showPrefix(pre), true
}

// SpareBuild is a spare RegisterSpare registered; Populate writes its
// files.
type SpareBuild struct {
	r           *repo
	p           paths
	prefix      string
	workbenchID int64
	res         WorktreeResult
}

// RegisterSpare is the first, short step of a build (the repository opened
// by openForSpare, no full-tree status), all of it under the repository's
// worktree lock: CreateWorktree's exclude lines, then — once
// <top>/.claude and <top>/.claude/worktrees are real folders (made through
// os.Root when missing; a symlink or file there refuses the build) — a
// leftover wt/spare-<id> with no spare listed is deleted when
// deleteIfReachable allows and held does not name it (ErrSpareHeld; else
// the build is refused naming it), `git worktree add --no-checkout -b
// wt/spare-<id>` from the folder's HEAD (git writes no file of the tree),
// and the ownership marker in state "building". A marker that cannot be
// written takes the empty tree back at once: unmarked, it would be no one's
// spare. No file of the tree is written here (Populate).
func RegisterSpare(ctx context.Context, o Options, workbenchID int64, held []string) (*SpareBuild, WorktreeResult, error) {
	ctx = withSpareWork(ctx)
	res, r, p, prefix, ok := openForSpare(ctx, o)
	if !ok {
		return nil, res, fmt.Errorf("building the spare: refused %s %s", res.Refused, res.Error)
	}
	if slices.Contains(held, spareBranch(workbenchID)) {
		return nil, res, fmt.Errorf("building the spare: %w: %s", ErrSpareHeld, spareBranch(workbenchID))
	}
	res.Branch = spareBranch(workbenchID)
	res.Path = filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), SpareName(workbenchID))
	if err := ensureExcludeLine(ctx, p.commonDir, "session worktrees", worktreeExcludeLine); err != nil {
		res.Warning = clip("adding the exclude line: " + err.Error())
	}
	if err := ensureExcludeLine(ctx, p.commonDir, "include staging", includeStageExcludeLine); err != nil {
		res.Warning = joinWarning(res.Warning, "adding the exclude line: "+err.Error())
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return nil, res, fmt.Errorf("building the spare: %w", err)
	}
	defer unlock()
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return nil, res, fmt.Errorf("building the spare: %w", err)
	}
	if e.found {
		return nil, res, fmt.Errorf("building the spare: one is already at %s", e.path)
	}
	if err := r.deleteIfReachable(ctx, res.Branch); err != nil {
		return nil, res, fmt.Errorf("building the spare: %w", err)
	}
	// git makes missing folders on the way with mkdir -p, which follows a
	// symlink: a .claude or .claude/worktrees that is one would put the
	// spare (and the session that claims it) outside the repository.
	if _, err := realFolderUnder(p.topLevel, worktreesDir); err != nil {
		return nil, res, fmt.Errorf("building the spare: %s is not a real folder: %w", worktreesDir, err)
	}
	if _, err := r.git(ctx, "worktree", "add", "--no-checkout", "-b", res.Branch, res.Path, res.Base); err != nil {
		res.Error = gitError(err)
		return nil, res, fmt.Errorf("building the spare: %s", res.Error)
	}
	admin, err := adminDirOf(p, res.Path)
	if err == nil {
		err = writeSpareMarker(admin, workbenchID, spareMarkerBuilding)
	}
	if err == nil {
		// The branch's own record: a retirement that finds the branch with
		// no spare on it knows it is the build's (SpareRetireOptions).
		_, err = r.git(ctx, "config", spareBranchRecord(workbenchID), strconv.FormatInt(workbenchID, 10))
	}
	if err != nil {
		// The tree was made a moment ago under this lock and holds no file:
		// --force only because git reads its missing files as deletions.
		_, rerr := r.git(ctx, "worktree", "remove", "--force", res.Path)
		if rerr == nil {
			rerr = r.deleteIfReachable(ctx, res.Branch)
		}
		return nil, res, errors.Join(fmt.Errorf("building the spare: writing its ownership marker: %w", err), rerr)
	}
	return &SpareBuild{r: r, p: p, prefix: prefix, workbenchID: workbenchID, res: res}, res, nil
}

// Populate is the long step of a build, run outside every lock: `git
// read-tree -m -u HEAD` in the spare (no filter driver of the
// repository's, no hook: withSpareWork; never `reset --hard`) writes its
// files, then CreateWorktree's include copies and cwd (finishWorktree), and
// last the marker turns "built" — each write only while the spare folder's
// .git still names its admin dir (gitFileNames). A failure leaves the marker "building" for
// the next prep's repair. It does not mark the spare ready (SpareCleanHead
// and LockSpareAt do). A refusal or a failed step is an error; a warning is
// not.
func (b *SpareBuild) Populate(ctx context.Context) (WorktreeResult, error) {
	ctx = withSpareWork(ctx)
	res := b.res
	// The registration's own admin dir (found by its gitdir record pointing
	// back at the spare) and still marked "building" by this workbench: git
	// is pinned to it and to the spare's directory, so a .git file gone or
	// swapped never lets read-tree find the home repository and write the
	// owner's files.
	admin, err := adminDirOf(b.p, res.Path)
	if err != nil {
		return res, fmt.Errorf("building the spare: %w", err)
	}
	if m := readSpareMarker(admin); !m.found || m.id != b.workbenchID || !m.building {
		return res, fmt.Errorf("building the spare: %s is no longer this build's", res.Path)
	}
	if info, err := os.Lstat(res.Path); err != nil || !info.IsDir() {
		return res, fmt.Errorf("building the spare: %s is not a folder", res.Path)
	}
	// The folder at the spare's path must still be the spare's own checkout
	// (its .git file names this admin dir): a folder put in its place gets
	// no file written into it. A refusal leaves the marker "building" for
	// the repair, which leaves a tree that is not its own checkout in place.
	if err := gitFileNames(res.Path, admin); err != nil {
		return res, fmt.Errorf("building the spare: %w", err)
	}
	if _, err := b.r.in(res.Path).git(ctx, "--git-dir="+admin, "--work-tree="+res.Path, "read-tree", "-m", "-u", "HEAD"); err != nil {
		res.Error = gitError(err)
		return res, fmt.Errorf("building the spare: writing its files: %s", res.Error)
	}
	b.r.finishWorktree(ctx, b.p, &res, b.prefix, false)
	// Again before the folder is marked built and handed to the installer.
	if err := gitFileNames(res.Path, admin); err != nil {
		return res, fmt.Errorf("building the spare: %w", err)
	}
	// Into the same admin dir the files were written for.
	if err := writeSpareMarker(admin, b.workbenchID); err != nil {
		return res, fmt.Errorf("building the spare: marking it built: %w", err)
	}
	if res.cwdRefused {
		// Left unlocked: the next prep's repair removes it.
		return res, fmt.Errorf("building the spare: %s", res.Warning)
	}
	return res, nil
}

// RepairSpare removes the workbench's spare that is not ready (unlocked,
// half-built, or left by a claim that failed) with a plain `worktree
// remove`, lifting its ready or git's own "initializing" lock first. Only an
// owned tree (its marker names the workbench, and it is on wt/spare-<id> or
// on the branch a claim recorded) is the spare: anything else at its path is
// left with ErrSpareForeign. Nothing is removed when held names
// wt/spare-<id> or the branch the spare is on (ErrSpareHeld). A built spare
// with modified, untracked or ignored work (PROJ-18's rule: only the
// workbench install's own files and unchanged .worktreeinclude copies pass)
// is left, unlocked, with ErrSpareDirty; one locked for another reason, or
// whose .git file is gone, is left with an error. A spare whose marker
// still says "building" (a prep killed mid-build) goes even when it reads
// as dirty, but only over the build's own half-made output (unbuiltWork:
// files not written yet, or with exactly their commit's bytes) and never
// with a HEAD found nowhere else (R7). Then wt/spare-<id> and the wt/ branch the
// spare was on are deleted when deleteIfReachable allows.
func RepairSpare(ctx context.Context, o Options, workbenchID int64, held []string) error {
	return repairSpare(ctx, o, workbenchID, held, SpareRetireOptions{})
}

// SpareRetireOptions narrows what RetireSpare may remove.
type SpareRetireOptions struct {
	// OwnedBranchOnly: wt/spare-<id> is deleted only when this call saw the
	// workbench's own spare on it, or the branch carries the record the
	// build writes (branch.wt/spare-<id>.watchtowerSpare = <id>); any other
	// branch of that name stays and is noted (ErrSpareBranchNotOurs).
	OwnedBranchOnly bool
	// BuildRunning: a prep holds the workbench's builder lock, so a spare
	// still marked "building" is that prep's work in progress: it stays
	// (ErrSpareBuilding), for the prep's own re-checks of the workbench.
	BuildRunning bool
}

// ErrSpareBranchNotOurs means a wt/spare-<id> branch with no spare of the
// workbench's on it and no build record was left in place.
var ErrSpareBranchNotOurs = errors.New("the branch was not made by the workbench's spare, left in place")

// ErrSpareBuilding means a running prep is building the spare; it is left
// to that prep.
var ErrSpareBuilding = errors.New("a prep is building the spare, left to it")

// spareBranchRecord is the config key the build sets on wt/spare-<id>.
func spareBranchRecord(workbenchID int64) string {
	return "branch." + spareBranch(workbenchID) + ".watchtowerSpare"
}

// branchRecorded: wt/spare-<id> carries the build's record for workbenchID.
func (r *repo) branchRecorded(ctx context.Context, workbenchID int64) bool {
	out, err := r.git(ctx, "config", "--get", spareBranchRecord(workbenchID))
	return err == nil && strings.TrimSpace(string(out)) == strconv.FormatInt(workbenchID, 10)
}

func repairSpare(ctx context.Context, o Options, workbenchID int64, held []string, opt SpareRetireOptions) error {
	ctx = withSpareWork(ctx)
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return err
	}
	pre, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return err
	}
	prefix := showPrefix(pre)
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return err
	}
	defer unlock()
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return err
	}
	// A lock is not ownership (it stops no branch switch, and git holds
	// "initializing" for any worktree add): only the marker and the branch
	// make the spare. A foreign tree stays; the spare's own branch is still
	// deleted when nothing else holds it and its commits are reachable.
	m, owned := spareOwned(p, e, workbenchID)
	foreign := e.found && !owned
	branches := []string{spareBranch(workbenchID)}
	if owned && strings.HasPrefix(e.branch, worktreeBranchRoot) && e.branch != branches[0] {
		branches = append(branches, e.branch)
	}
	for _, b := range branches {
		if slices.Contains(held, b) {
			return fmt.Errorf("%w: %s", ErrSpareHeld, b)
		}
	}
	if owned {
		if m.building && opt.BuildRunning {
			return fmt.Errorf("%w: %s", ErrSpareBuilding, e.path)
		}
		if err := r.removeSpare(ctx, p, e, m, workbenchID, prefix); err != nil {
			return err
		}
	}
	var errs []error
	// Only the workbench's own spare seen on wt/spare-<id> vouches for that
	// branch: an owned tree on a session branch (a claim that failed before
	// its move) says nothing about who made wt/spare-<id>.
	onSpareBranch := owned && e.branch == branches[0]
	if opt.OwnedBranchOnly && !onSpareBranch && !r.branchRecorded(ctx, workbenchID) {
		// Exit 1 is the one "absent"; any other failure is not taken for it.
		switch _, code, err := r.run(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+branches[0]); code {
		case 0:
			errs = append(errs, fmt.Errorf("%w: %s", ErrSpareBranchNotOurs, branches[0]))
		case 1:
		default:
			if err == nil {
				err = fmt.Errorf("git show-ref exited %d", code)
			}
			errs = append(errs, fmt.Errorf("reading the branch %s failed, left in place: %s", branches[0], gitError(err)))
		}
		branches = branches[1:]
	}
	if foreign {
		on := "detached"
		if e.branch != "" {
			on = "on " + e.branch
		}
		errs = append(errs, fmt.Errorf("%w: %s is %s, not marked as this workbench's spare on its branch", ErrSpareForeign, e.path, on))
	}
	for _, b := range branches {
		errs = append(errs, r.deleteIfReachable(ctx, b))
	}
	return errors.Join(errs...)
}

// ErrSpareForeign means the worktree at spare-<id> carries no ownership
// marker of the workbench's, or is on another branch than its marker
// allows: it is not the workbench's spare and is left alone.
var ErrSpareForeign = errors.New("the worktree at the spare's path is not Watchtower's spare, left in place")

// removeSpare drops the listed spare e: its admin entry alone when the
// directory is gone, else the worktree when it holds no work. The caller
// holds the repository's worktree lock.
func (r *repo) removeSpare(ctx context.Context, p paths, e spareEntry, m spareMarker, workbenchID int64, prefix string) error {
	if e.locked {
		if e.reason != SpareReadyReason(workbenchID) && e.reason != gitInitializingLock {
			return keep(fmt.Errorf("the spare %s is locked by someone else (%q), left in place", e.path, e.reason))
		}
		if _, err := r.git(ctx, "worktree", "unlock", e.path); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(e.path); errors.Is(err, os.ErrNotExist) {
		// Only this spare's own registration goes, never `worktree prune`:
		// other worktrees' stale registrations are not ours to drop.
		return dropAdminEntry(p, e.path)
	}
	if !r.ownCheckout(ctx, p, e.path) {
		return keep(fmt.Errorf("the spare %s is not a checkout of its own (its .git is gone), left in place", e.path))
	}
	if m.building {
		// Only the build wrote here and it never finished (a prep killed
		// mid-checkout or mid-copy; an unbuilt spare is never marked ready,
		// so never claimed): what the tree holds is its half-made output,
		// which a plain remove would refuse forever. Still no commit is
		// lost (R7).
		if err := r.spareHeadReachable(ctx, e.path, workbenchID); err != nil {
			return err
		}
		// --force only over what read-tree itself would have written: a
		// file missing, or one with exactly its commit's bytes and mode.
		work, err := r.unbuiltWork(ctx, p, e.path, prefix, workbenchID)
		if err != nil {
			return err
		}
		if work != "" {
			return fmt.Errorf("%w: %s holds %s, not the build's own output", ErrSpareDirty, e.path, work)
		}
		_, err = r.git(ctx, "worktree", "remove", "--force", e.path)
		return err
	}
	dirty, err := r.spareDirty(ctx, e.path)
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("%w: %s", ErrSpareDirty, e.path)
	}
	work, err := r.spareIgnoredWork(ctx, p, e.path, prefix, workbenchID)
	if err != nil {
		return err
	}
	if work != "" {
		return fmt.Errorf("%w: %s holds the ignored file %s", ErrSpareDirty, e.path, work)
	}
	if err := r.spareHeadReachable(ctx, e.path, workbenchID); err != nil {
		return err
	}
	_, err = r.git(ctx, "worktree", "remove", e.path)
	return err
}

// ClaimSpare turns the workbench's ready spare into the session worktree
// wt/<slug> (a taken name gets -2, -3, … as in CreateWorktree, chosen under
// the repository's worktree lock) at the folder's HEAD: unlock, the
// marker set to "claim wt/<slug>", `checkout -q -b wt/<slug> <HEAD>` in the
// spare, `worktree move` to <top>/.claude/worktrees/<slug>, the marker
// dropped, `branch -D wt/spare-<id>` (only when
// deleteIfReachable allows; else a Warning), then the include copies made
// again from the main work tree. The worktree lock serializes git's own
// registrations only: the caller holds the placement lock, which keeps two
// starts from claiming one spare (spec §8).
//
// false = no ready spare, or a step before the move failed: the caller
// creates the worktree as usual, and the spare is left for RepairSpare —
// unlocked (so it reads broken) once its claim began; a dirty spare is
// unlocked too, never claimed. A git failure is named in Warning for the
// caller's log. true = the result is CreateWorktree's: a failed move is
// Error with Created false (the spare directory stays, on wt/<slug>,
// unlocked, still marked as the workbench's: the next repair takes it
// back); a failure after it is a Warning on a usable worktree.
func ClaimSpare(ctx context.Context, o Options, workbenchID int64, slug string, taken []string) (WorktreeResult, bool) {
	ctx = withSpareWork(ctx)
	if !validSlug(slug) {
		return refuseSlug(), false
	}
	res, r, p, prefix, ok := openForWorktree(ctx, o)
	if !ok {
		return res, false
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		notClaimed(&res, err)
		return res, false
	}
	claimed := r.claim(ctx, p, workbenchID, slug, taken, &res)
	unlock()
	if claimed {
		r.finishWorktree(ctx, p, &res, prefix, true)
	}
	return res, claimed || res.Error != ""
}

// notClaimed notes why a spare was not claimed in res.Warning, for the
// caller's log.
func notClaimed(res *WorktreeResult, err error) {
	res.Warning = joinWarning(res.Warning, "the spare was not claimed: "+gitError(err))
}

// claim runs the git steps of ClaimSpare under the worktree lock: true =
// the worktree is at res.Path; false with res.Error = the move failed;
// false without it = nothing was handed out.
func (r *repo) claim(ctx context.Context, p paths, workbenchID int64, slug string, taken []string, res *WorktreeResult) bool {
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		notClaimed(res, err)
		return false
	}
	if r.spareState(ctx, p, e, workbenchID) != SpareReady {
		return false
	}
	dirty, err := r.spareDirty(ctx, e.path)
	if err != nil {
		notClaimed(res, err)
		return false
	}
	if dirty {
		notClaimed(res, fmt.Errorf("%w: %s", ErrSpareDirty, e.path))
		if _, err := r.git(ctx, "worktree", "unlock", e.path); err != nil {
			res.Warning = joinWarning(res.Warning, "unlocking the dirty spare: "+gitError(err))
		}
		return false
	}
	name, err := r.freeSlug(ctx, p.topLevel, slug, taken)
	if err != nil {
		notClaimed(res, err)
		return false
	}
	admin, err := adminDirOf(p, e.path)
	if err != nil {
		notClaimed(res, err)
		return false
	}
	if _, err := r.git(ctx, "worktree", "unlock", e.path); err != nil {
		notClaimed(res, err)
		return false
	}
	branch := worktreeBranchRoot + name
	// The marker names the session branch before the spare is switched to
	// it: a claim that stops before its move leaves a spare that is still
	// Watchtower's, which the next prep's repair takes back.
	if err := writeSpareMarker(admin, workbenchID, spareMarkerClaim, branch); err != nil {
		notClaimed(res, err) // left unlocked, still marked built: broken, repaired
		return false
	}
	if _, err := r.in(e.path).git(ctx, "checkout", "-q", "-b", branch, res.Base); err != nil {
		notClaimed(res, err) // left unlocked: broken, for the next prep's repair (spec §7)
		return false
	}
	res.Branch = branch
	res.Path = filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), name)
	if _, err := r.git(ctx, "worktree", "move", e.path, res.Path); err != nil {
		res.Error = gitError(err)
		return false
	}
	// A session worktree now: it carries no spare marker (git keeps the
	// admin dir through the move).
	if err := os.Remove(filepath.Join(admin, spareMarkerName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		res.Warning = joinWarning(res.Warning, "removing the spare's marker from the session worktree: "+err.Error())
	}
	if err := r.deleteIfReachable(ctx, spareBranch(workbenchID)); err != nil {
		res.Warning = joinWarning(res.Warning, "the spare's branch "+spareBranch(workbenchID)+" is left: "+gitError(err))
	}
	return true
}

// dropAdminEntry removes the registration of the missing worktree at path:
// the <common dir>/worktrees/<name> whose gitdir record names path/.git.
func dropAdminEntry(p paths, path string) error {
	admin, err := adminDirOf(p, path)
	if err != nil {
		return err
	}
	return os.RemoveAll(admin)
}

// SpareRemoval is what DeleteSpare left behind.
type SpareRemoval struct {
	// Kept is the spare's path when its tree is still on disk, else "".
	Kept string
	// Notes are plain sentences for the owner about what stayed and why.
	Notes []string
	// Err is set when something failed rather than was kept on purpose (a
	// git removal that failed, an outcome that could not be verified); a
	// spare or branch kept for its work, a hold or its owner is no Err.
	Err error
}

// keptError marks a refusal that keeps something on purpose (work in it,
// someone else's lock, a branch whose commits are found nowhere else): an
// outcome, not a failure. Its text is the wrapped error's.
type keptError struct{ error }

func (k keptError) Unwrap() error { return k.error }

func keep(err error) error { return keptError{err} }

// keptOnly: every error joined in err is a kept outcome (keptError or one
// of the sentinels that leave something in place).
func keptOnly(err error) bool {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			if e != nil && !keptOnly(e) {
				return false
			}
		}
		return true
	}
	var k keptError
	return errors.As(err, &k) || errors.Is(err, ErrSpareDirty) || errors.Is(err, ErrSpareHeld) ||
		errors.Is(err, ErrSpareForeign) || errors.Is(err, ErrSpareBranchNotOurs) || errors.Is(err, ErrSpareBuilding)
}

// DeleteSpare removes the workbench's own spare for a workbench delete
// (PROJ-02): RepairSpare's rules — only an owned tree counts as the spare
// (ErrSpareForeign otherwise: the tree stays and is named, the spare's own
// branch still goes when allowed), and only its own registration is
// dropped. A confirmed non-repository folder has no spare:
// nothing is reported. Anything else that stops the check is a note. The
// outcome is read back from disk and git: a tree is Kept only if its
// directory is still there, and a branch that stayed is a note.
func DeleteSpare(ctx context.Context, o Options, workbenchID int64, held []string) SpareRemoval {
	return RetireSpare(ctx, o, workbenchID, held, SpareRetireOptions{})
}

// RetireSpare is DeleteSpare narrowed by opt (a folder remove retiring the
// old home's spare, a delete while a prep runs).
func RetireSpare(ctx context.Context, o Options, workbenchID int64, held []string, opt SpareRetireOptions) SpareRemoval {
	var out SpareRemoval
	// A plain folder has no spare, whether or not git is installed.
	inside, werr := insideRepository(o.Folder)
	if werr != nil {
		out.Notes = append(out.Notes, "The workbench's spare worktree could not be checked: "+werr.Error()+".")
		out.Err = werr
		return out
	}
	if !inside {
		return out
	}
	err := repairSpare(ctx, o, workbenchID, held, opt)
	switch {
	case err == nil, errors.Is(err, errNotRepository):
		return out
	case errors.Is(err, gitbin.ErrUnavailable):
		out.Notes = append(out.Notes, "The workbench's spare worktree could not be checked: git is not available.")
		out.Err = err
		return out
	}
	verified := false
	if r, p, oerr := openPaths(ctx, o); oerr == nil {
		if e, eerr := r.spareEntry(ctx, p.topLevel, workbenchID); eerr == nil {
			verified = true
			if e.found {
				// Only a confirmed absence is "gone"; any other stat error
				// leaves the state unknown.
				switch _, serr := os.Lstat(e.path); {
				case serr == nil:
					out.Kept = e.path
				case !errors.Is(serr, fs.ErrNotExist):
					verified = false
				}
			}
		}
	}
	if !verified || !keptOnly(err) {
		out.Err = err
	}
	switch {
	case errors.Is(err, ErrSpareForeign):
		out.Kept = ""
		out.Notes = append(out.Notes, "The workbench's spare worktree was not removed: "+gitError(err)+".")
	case !verified:
		out.Notes = append(out.Notes, "Could not verify the state of the workbench's spare worktree: "+gitError(err)+".")
	case out.Kept != "":
		out.Notes = append(out.Notes, "The workbench's spare worktree "+out.Kept+" stays: "+gitError(err)+".")
	default:
		out.Notes = append(out.Notes, "The workbench's spare worktree is gone, but: "+gitError(err)+".")
	}
	return out
}

// spareHeadReachable: the commit the spare at path has checked out is an
// ancestor of the folder's HEAD or contained in a ref other than
// wt/spare-<id>, so removing the tree loses no commit. A detached HEAD on a
// commit of its own, or a spare branch with commits of its own, is kept
// (ErrSpareDirty): deleteIfReachable only ever judged named branches.
func (r *repo) spareHeadReachable(ctx context.Context, path string, workbenchID int64) error {
	out, err := r.in(path).git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("%w: %s: reading its HEAD failed: %s", ErrSpareDirty, path, gitError(err))
	}
	head := strings.TrimSpace(string(out))
	if _, code, err := r.run(ctx, "merge-base", "--is-ancestor", head, "HEAD"); code == 0 {
		return nil
	} else if code != 1 {
		return err
	}
	refs, err := r.git(ctx, "for-each-ref", "--contains", head, "--format=%(refname)")
	if err != nil {
		return err
	}
	own := "refs/heads/" + spareBranch(workbenchID)
	for line := range strings.SplitSeq(strings.TrimSpace(string(refs)), "\n") {
		if line != "" && line != own {
			return nil
		}
	}
	return fmt.Errorf("%w: %s holds the commit %s found nowhere else", ErrSpareDirty, path, head[:min(12, len(head))])
}

// insideRepository is gitbin.InsideRepository, except that a failure to look
// (permissions, I/O) is an error rather than "no repository".
func insideRepository(dir string) (bool, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	for cur := abs; ; cur = filepath.Dir(cur) {
		_, err := os.Lstat(filepath.Join(cur, ".git"))
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
			return false, err
		}
		if filepath.Dir(cur) == cur {
			return false, nil
		}
	}
}
