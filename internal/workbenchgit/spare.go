package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A spare is a worktree made ahead of time for a workbench, at
// <top>/.claude/worktrees/spare-<id> on wt/spare-<id>, that the next
// worktree start claims instead of running `git worktree add` on the click
// path (#2544). `git worktree lock` with SpareReadyReason is its ready
// marker: only a spare locked with exactly that reason is claimed, and the
// lock keeps it out of every cleanup. No call here forces anything (PROJ-18).

const spareSlugRoot = "spare"

var spareNamePattern = regexp.MustCompile(`^spare-[0-9]+$`)

// ErrSpareDirty means the spare holds modified or untracked files, so it is
// neither claimed nor removed; it stays for the owner.
var ErrSpareDirty = errors.New("the spare worktree has changes, left in place")

// SpareName is the spare's directory name and its branch's slug.
func SpareName(workbenchID int64) string {
	return spareSlugRoot + "-" + strconv.FormatInt(workbenchID, 10)
}

// SpareReadyReason is the `git worktree lock --reason` of a ready spare.
func SpareReadyReason(workbenchID int64) string {
	return "watchtower spare " + strconv.FormatInt(workbenchID, 10) + " ready"
}

// SpareState is what FindSpare saw.
type SpareState int

const (
	// SpareNone: git lists no spare worktree for the workbench.
	SpareNone SpareState = iota
	// SpareReady: listed, present and locked with SpareReadyReason.
	SpareReady
	// SpareBroken: listed but unlocked, locked for another reason, or its
	// directory is gone — for RepairSpare, never claimed.
	SpareBroken
)

// spareEntry is the spare's `git worktree list --porcelain` block.
type spareEntry struct {
	found, locked, prunable bool
	path, branch, reason    string
}

func (e spareEntry) state(workbenchID int64) SpareState {
	switch {
	case !e.found:
		return SpareNone
	case e.locked && e.reason == SpareReadyReason(workbenchID) && !e.prunable:
		return SpareReady
	}
	return SpareBroken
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
	return e.path, e.state(workbenchID), nil
}

// BuildSpare makes the spare with CreateWorktree's own steps (exclude line,
// `worktree add` from the folder's HEAD, cwd, include copies). It does not
// mark it ready: MarkSpareReady is the caller's last step. A refusal or a
// failed add is an error; a warning after the add is not.
func BuildSpare(ctx context.Context, o Options, workbenchID int64) (WorktreeResult, error) {
	res, r, p, prefix, ok := openForWorktree(ctx, o)
	if !ok {
		return res, fmt.Errorf("building the spare: refused %s %s", res.Refused, res.Error)
	}
	r.placeWorktree(ctx, p, &res, prefix, SpareName(workbenchID))
	if !res.Created {
		return res, fmt.Errorf("building the spare: %s", res.Error)
	}
	return res, nil
}

// MarkSpareReady locks the spare with SpareReadyReason.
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
	_, err = r.git(ctx, "worktree", "lock", "--reason", SpareReadyReason(workbenchID), path)
	return err
}

// RepairSpare removes a spare that is not ready (unlocked, half-built, or
// left by a claim that failed at the move) with a plain `worktree remove`,
// lifting the ready lock first if it has one. A spare with changes is left
// and ErrSpareDirty returned (unlocked, so it no longer reads as ready); one
// locked for another reason is left with an error. Then it deletes
// wt/spare-<id> and the wt/ branch the spare was on, unless held names it.
func RepairSpare(ctx context.Context, o Options, workbenchID int64, held []string) error {
	r, p, err := openPaths(ctx, o)
	if err != nil {
		return err
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return err
	}
	defer unlock()
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return err
	}
	branches := []string{worktreeBranchRoot + SpareName(workbenchID)}
	if e.found {
		if err := r.removeSpare(ctx, e, workbenchID); err != nil {
			return err
		}
		if strings.HasPrefix(e.branch, worktreeBranchRoot) && e.branch != branches[0] && !slices.Contains(held, e.branch) {
			branches = append(branches, e.branch)
		}
	}
	for _, b := range branches {
		if _, code, err := r.run(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+b); code == 1 {
			continue
		} else if err != nil {
			return err
		}
		if _, err := r.git(ctx, "branch", "-D", b); err != nil {
			return err
		}
	}
	return nil
}

// removeSpare drops the listed spare e: its admin entry alone when the
// directory is gone, else the clean worktree. The caller holds the
// repository's worktree lock.
func (r *repo) removeSpare(ctx context.Context, e spareEntry, workbenchID int64) error {
	if e.locked {
		if e.reason != SpareReadyReason(workbenchID) {
			return fmt.Errorf("the spare %s is locked by someone else (%q), left in place", e.path, e.reason)
		}
		if _, err := r.git(ctx, "worktree", "unlock", e.path); err != nil {
			return err
		}
	}
	if e.prunable {
		// Only entries whose directory is already gone are pruned.
		_, err := r.git(ctx, "worktree", "prune")
		return err
	}
	out, err := r.in(e.path).git(ctx, "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != "" {
		return fmt.Errorf("%w: %s", ErrSpareDirty, e.path)
	}
	_, err = r.git(ctx, "worktree", "remove", e.path)
	return err
}

// ClaimSpare turns the workbench's ready spare into the session worktree
// wt/<slug> (a taken name gets -2, -3, … as in CreateWorktree) at the
// folder's HEAD: unlock, `checkout -q -B wt/<slug> <HEAD>` in the spare,
// `worktree move` to <top>/.claude/worktrees/<slug>, `branch -D
// wt/spare-<id>`, then the include copies. false = no ready spare, or a step
// before the move failed: the caller creates the worktree as usual, and the
// spare stays for RepairSpare (a failed checkout locks it ready again —
// git refused to touch its files); a git failure is named in Warning for
// the caller's log. true = the result is CreateWorktree's:
// a failed move is Error with Created false (the spare directory stays, on
// wt/<slug>, unlocked); a failure after it is a Warning on a usable
// worktree.
func ClaimSpare(ctx context.Context, o Options, workbenchID int64, slug string, taken []string) (WorktreeResult, bool) {
	if !validSlug(slug) {
		return refuseSlug(), false
	}
	res, r, p, prefix, ok := openForWorktree(ctx, o)
	if !ok {
		return res, false
	}
	e, err := r.spareEntry(ctx, p.topLevel, workbenchID)
	if err != nil {
		return notClaimed(res, err), false
	}
	if e.state(workbenchID) != SpareReady {
		return res, false
	}
	name, err := r.freeSlug(ctx, p.topLevel, slug, taken)
	if err != nil {
		return notClaimed(res, err), false
	}
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return notClaimed(res, err), false
	}
	claimed := r.claim(ctx, p, e, workbenchID, name, &res)
	unlock()
	if claimed {
		r.finishWorktree(ctx, p, &res, prefix)
	}
	return res, claimed || res.Error != ""
}

// notClaimed notes why a ready spare was not claimed in res.Warning, for
// the caller's log.
func notClaimed(res WorktreeResult, err error) WorktreeResult {
	res.Warning = joinWarning(res.Warning, "the spare was not claimed: "+gitError(err))
	return res
}

// claim runs the git steps of ClaimSpare under the worktree lock: true =
// the worktree is at res.Path; false with res.Error = the move failed;
// false without it = nothing was handed out.
func (r *repo) claim(ctx context.Context, p paths, e spareEntry, workbenchID int64, name string, res *WorktreeResult) bool {
	reason := SpareReadyReason(workbenchID)
	if _, err := r.git(ctx, "worktree", "unlock", e.path); err != nil {
		*res = notClaimed(*res, err)
		return false
	}
	branch := worktreeBranchRoot + name
	if _, err := r.in(e.path).git(ctx, "checkout", "-q", "-B", branch, res.Base); err != nil {
		*res = notClaimed(*res, err)
		// Locked again so it reads ready; should this fail too, the spare
		// reads broken and the next prep repairs it.
		if _, lockErr := r.git(ctx, "worktree", "lock", "--reason", reason, e.path); lockErr != nil {
			res.Warning = joinWarning(res.Warning, "locking the spare again: "+gitError(lockErr))
		}
		return false
	}
	res.Branch = branch
	res.Path = filepath.Join(p.topLevel, filepath.FromSlash(worktreesDir), name)
	if _, err := r.git(ctx, "worktree", "move", e.path, res.Path); err != nil {
		res.Error = gitError(err)
		return false
	}
	spareBranch := worktreeBranchRoot + SpareName(workbenchID)
	if _, err := r.git(ctx, "branch", "-D", spareBranch); err != nil {
		res.Warning = joinWarning(res.Warning, "the spare's branch "+spareBranch+" is left: "+gitError(err))
	}
	return true
}
