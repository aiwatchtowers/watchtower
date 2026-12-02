package workbenchgit

import (
	"context"
	"errors"
	"fmt"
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
// the lock keeps it out of every cleanup. No call here forces anything
// (PROJ-18), runs a filter driver of the repository's (withSpareWork), or
// deletes a branch whose commits are found nowhere else (deleteIfReachable).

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
	// SpareReady: listed, locked with SpareReadyReason, and its directory is
	// a checkout of its own.
	SpareReady
	// SpareBroken: listed but unlocked, locked for another reason, or its
	// directory or .git file is gone — for RepairSpare, never claimed.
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

// spareState is e's state; ready also needs ownCheckout.
func (r *repo) spareState(ctx context.Context, p paths, e spareEntry, workbenchID int64) SpareState {
	switch {
	case !e.found:
		return SpareNone
	case !e.locked || e.reason != SpareReadyReason(workbenchID) || e.prunable || !r.ownCheckout(ctx, p, e.path):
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

// sameFile: a and b name the same file (os.SameFile); false when either
// cannot be read.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// spareDirty: the spare has modified tracked or untracked (not ignored)
// files.
func (r *repo) spareDirty(ctx context.Context, path string) (bool, error) {
	out, err := r.in(path).git(ctx, "status", "--porcelain", "--untracked-files=normal")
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
		return fmt.Errorf("the branch %s is checked out in a worktree, kept", b)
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
		return fmt.Errorf("the branch %s holds commits found nowhere else, kept", b)
	}
	// --no-deref: a symbolic ref left at the name goes, never its target.
	if _, err := r.git(ctx, "update-ref", "--no-deref", "-d", ref, tip); err != nil {
		return fmt.Errorf("the branch %s is kept: %s", b, gitError(err))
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

// BuildSpare makes the spare with CreateWorktree's own steps (exclude line,
// `worktree add` from the folder's HEAD, cwd, include copies), running no
// filter driver of the repository's. A leftover wt/spare-<id> with no spare
// listed is deleted first when deleteIfReachable allows and held does not
// name it (ErrSpareHeld), else the build is refused naming it. It does not mark the spare ready: MarkSpareReady is the
// caller's last step. A refusal or a failed add is an error; a warning after
// the add is not.
func BuildSpare(ctx context.Context, o Options, workbenchID int64, held []string) (WorktreeResult, error) {
	ctx = withSpareWork(ctx)
	res, r, p, prefix, ok := openForWorktree(ctx, o)
	if !ok {
		return res, fmt.Errorf("building the spare: refused %s %s", res.Refused, res.Error)
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return res, fmt.Errorf("building the spare: %w", err)
	}
	if e.found {
		return res, fmt.Errorf("building the spare: one is already at %s", e.path)
	}
	if slices.Contains(held, spareBranch(workbenchID)) {
		return res, fmt.Errorf("building the spare: %w: %s", ErrSpareHeld, spareBranch(workbenchID))
	}
	if err := r.deleteIfReachable(ctx, spareBranch(workbenchID)); err != nil {
		return res, fmt.Errorf("building the spare: %w", err)
	}
	r.placeWorktree(ctx, p, &res, prefix, SpareName(workbenchID))
	if !res.Created {
		return res, fmt.Errorf("building the spare: %s", res.Error)
	}
	if res.cwdRefused {
		// Left unlocked: the next prep's repair removes it.
		return res, fmt.Errorf("building the spare: %s", res.Warning)
	}
	return res, nil
}

// MarkSpareReady locks the spare with SpareReadyReason, unless it has
// modified or untracked files (ErrSpareDirty).
func MarkSpareReady(ctx context.Context, o Options, workbenchID int64) error {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return err
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), SpareName(workbenchID))
	if !r.ownCheckout(ctx, p, path) {
		return fmt.Errorf("the spare %s is not a checkout of its own", path)
	}
	dirty, err := r.spareDirty(ctx, path)
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("%w: %s", ErrSpareDirty, path)
	}
	_, err = r.git(ctx, "worktree", "lock", "--reason", SpareReadyReason(workbenchID), path)
	return err
}

// RepairSpare removes a spare that is not ready (unlocked, half-built, or
// left by a claim that failed) with a plain `worktree remove`, lifting its
// ready or git's own "initializing" lock first. Nothing is removed when held
// names wt/spare-<id> or the branch the spare is on (ErrSpareHeld); a spare
// with modified, untracked or ignored work (PROJ-18's rule: only the
// workbench install's own files and unchanged .worktreeinclude copies pass)
// is left, unlocked, with ErrSpareDirty; one locked for another reason, or
// whose .git file is gone, is left with an error. Then wt/spare-<id> and the
// wt/ branch the spare was on are deleted when deleteIfReachable allows.
func RepairSpare(ctx context.Context, o Options, workbenchID int64, held []string) error {
	return repairSpare(ctx, o, workbenchID, held, false)
}

// ErrSpareForeign means the worktree at spare-<id> is on another branch and
// not locked by us: it is not the workbench's spare and is left alone.
var ErrSpareForeign = errors.New("the worktree at the spare's path is not Watchtower's spare, left in place")

// repairSpare is RepairSpare; ownedOnly refuses (ErrSpareForeign), under the
// worktree lock, a tree that is not on wt/spare-<id> and not locked with our
// ready or initializing reason.
func repairSpare(ctx context.Context, o Options, workbenchID int64, held []string, ownedOnly bool) error {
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
	// "initializing" for any worktree add): only a checkout of wt/spare-<id>
	// is the spare. A foreign tree stays; the spare's own branch is still
	// deleted when nothing else holds it and its commits are reachable.
	foreign := ownedOnly && e.found && e.branch != spareBranch(workbenchID)
	branches := []string{spareBranch(workbenchID)}
	if e.found && !foreign && strings.HasPrefix(e.branch, worktreeBranchRoot) && e.branch != branches[0] {
		branches = append(branches, e.branch)
	}
	for _, b := range branches {
		if slices.Contains(held, b) {
			return fmt.Errorf("%w: %s", ErrSpareHeld, b)
		}
	}
	if e.found && !foreign {
		if err := r.removeSpare(ctx, p, e, workbenchID, prefix); err != nil {
			return err
		}
	}
	var errs []error
	if foreign {
		errs = append(errs, fmt.Errorf("%w: %s is on %q", ErrSpareForeign, e.path, e.branch))
	}
	for _, b := range branches {
		errs = append(errs, r.deleteIfReachable(ctx, b))
	}
	return errors.Join(errs...)
}

// removeSpare drops the listed spare e: its admin entry alone when the
// directory is gone, else the worktree when it holds no work. The caller
// holds the repository's worktree lock.
func (r *repo) removeSpare(ctx context.Context, p paths, e spareEntry, workbenchID int64, prefix string) error {
	if e.locked {
		if e.reason != SpareReadyReason(workbenchID) && e.reason != gitInitializingLock {
			return fmt.Errorf("the spare %s is locked by someone else (%q), left in place", e.path, e.reason)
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
		return fmt.Errorf("the spare %s is not a checkout of its own (its .git is gone), left in place", e.path)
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
// the repository's worktree lock) at the folder's HEAD: unlock,
// `checkout -q -b wt/<slug> <HEAD>` in the spare, `worktree move` to
// <top>/.claude/worktrees/<slug>, `branch -D wt/spare-<id>` (only when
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
// unlocked); a failure after it is a Warning on a usable worktree.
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
	if _, err := r.git(ctx, "worktree", "unlock", e.path); err != nil {
		notClaimed(res, err)
		return false
	}
	branch := worktreeBranchRoot + name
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
	if err := r.deleteIfReachable(ctx, spareBranch(workbenchID)); err != nil {
		res.Warning = joinWarning(res.Warning, "the spare's branch "+spareBranch(workbenchID)+" is left: "+gitError(err))
	}
	return true
}

// dropAdminEntry removes the registration of the missing worktree at path:
// the <common dir>/worktrees/<name> whose gitdir record names path/.git.
func dropAdminEntry(p paths, path string) error {
	root := filepath.Join(p.commonDir, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	want := filepath.Join(path, ".git")
	for _, ent := range entries {
		admin := filepath.Join(root, ent.Name())
		rec, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if err != nil {
			continue
		}
		got := strings.TrimSpace(string(rec))
		if !filepath.IsAbs(got) {
			got = filepath.Join(admin, got)
		}
		if got == want {
			return os.RemoveAll(admin)
		}
	}
	return fmt.Errorf("no registration of the missing spare %s found", path)
}

// SpareRemoval is what DeleteSpare left behind.
type SpareRemoval struct {
	// Kept is the spare's path when its tree is still on disk, else "".
	Kept string
	// Notes are plain sentences for the owner about what stayed and why.
	Notes []string
}

// DeleteSpare removes the workbench's own spare for a workbench delete
// (PROJ-02): RepairSpare's rules, but only a checkout of wt/spare-<id>
// counts as the spare (ErrSpareForeign otherwise: the tree stays and is
// named, the spare's own branch still goes when allowed), and only its own
// registration is dropped. A confirmed non-repository folder has no spare:
// nothing is reported. Anything else that stops the check is a note. The
// outcome is read back from disk and git: a tree is Kept only if its
// directory is still there, and a branch that stayed is a note.
func DeleteSpare(ctx context.Context, o Options, workbenchID int64, held []string) SpareRemoval {
	var out SpareRemoval
	// A plain folder has no spare, whether or not git is installed.
	inside, werr := insideRepository(o.Folder)
	if werr != nil {
		out.Notes = append(out.Notes, "The workbench's spare worktree could not be checked: "+werr.Error()+".")
		return out
	}
	if !inside {
		return out
	}
	err := repairSpare(ctx, o, workbenchID, held, true)
	switch {
	case err == nil, errors.Is(err, errNotRepository):
		return out
	case errors.Is(err, gitbin.ErrUnavailable):
		out.Notes = append(out.Notes, "The workbench's spare worktree could not be checked: git is not available.")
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
