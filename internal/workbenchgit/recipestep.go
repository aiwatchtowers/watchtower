package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"watchtower/internal/gitbin"
)

// RecipeStep is one recipe that main holds, or no longer holds, and the
// owner's folder is to follow.
type RecipeStep struct {
	Rel string // relative to the folder
	// Main is the commit the folder goes to, and no further: the pushed one.
	Main MainRef
}

// StepFolder puts main's version of the recipe into the folder's index and
// fast-forwards the folder when it is on main (spec 2026-12-27 §4). Nothing
// else of the folder changes. false: a merge, a rebase or another git has the
// repository now, and nothing was changed that a later try does not take up
// again. It may be repeated after a crash at any point.
func StepFolder(ctx context.Context, o Options, s RecipeStep) (done bool, err error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, p, err := openTop(ctx, o)
	if err != nil {
		return false, err
	}
	if busy, err := isBusy(p.gitDir); busy || err != nil {
		return false, err
	}
	head, err := headCommit(ctx, r)
	if err != nil {
		return false, err
	}
	// HEAD may be further than main was then: its version is the newer one.
	if follows, err := IsAncestor(ctx, o, s.Main.Commit, head); follows || err != nil {
		return follows, err
	}
	if done, err = stageRecipe(ctx, o, r, s, head); !done || err != nil {
		return false, err
	}
	return fastForward(ctx, o, r, head, s.Main)
}

// isBusy: an operation is in progress, or another git writes the index. Both
// are the work tree's own, so gitDir is a linked worktree's own folder.
func isBusy(gitDir string) (bool, error) {
	if op, err := operationIn(gitDir); op != "" || err != nil {
		return op != "", err
	}
	_, err := os.Lstat(filepath.Join(gitDir, "index.lock"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// tookIndex reports git's failure to take the index, which another git has.
// The step's git runs in the C locale.
func tookIndex(err error) bool {
	var re *runError
	return errors.As(err, &re) && strings.Contains(re.stderr, "index.lock': File exists")
}

// fileEntry is a file as a tree or the index holds it; the zero one is no
// file.
type fileEntry struct{ mode, blob string }

// stageRecipe stages main's version of the recipe, unless the owner staged
// something of their own there. false: try again later.
func stageRecipe(ctx context.Context, o Options, r *repo, s RecipeStep, head string) (bool, error) {
	path, err := recipePath(ctx, o, s.Rel)
	if err != nil {
		return false, err
	}
	var want fileEntry
	if want.mode, want.blob, err = recipeAt(ctx, r, s.Main.Commit, path); err != nil {
		return false, err
	}
	have, err := indexEntry(ctx, r, path)
	if err != nil || have.blob == unmergedIndex {
		return false, err
	}
	if have == want {
		return true, nil
	}
	ours, err := replaceable(ctx, r, path, have, head, s.Main)
	if err != nil {
		return false, err
	}
	if !ours {
		return true, nil
	}
	// The history of main can take long to read.
	if now, err := indexEntry(ctx, r, path); now != have || err != nil {
		return false, err
	}
	change := []string{"update-index", "--force-remove", "--", path}
	if want.blob != "" {
		change = []string{"update-index", "--add", "--cacheinfo", want.mode + "," + want.blob + "," + path}
	}
	_, err = r.git(ctx, change...)
	if tookIndex(err) {
		return false, nil
	}
	return err == nil, err
}

// indexEntry is path in the index, whatever kind of file it is; its blob is
// unmergedIndex when path is in conflict.
func indexEntry(ctx context.Context, r *repo, path string) (fileEntry, error) {
	out, err := r.git(ctx, "ls-files", "-s", "-z", "--", ":(literal)"+path)
	if err != nil || len(out) == 0 {
		return fileEntry{}, err
	}
	entry, _, _ := strings.Cut(string(out), "\t") // <mode> <id> <stage>\t<path>
	f := strings.Fields(entry)
	if len(f) != 3 {
		return fileEntry{}, fmt.Errorf("git ls-files: unexpected output %q", out)
	}
	if f[2] != "0" {
		return fileEntry{blob: unmergedIndex}, nil
	}
	return fileEntry{mode: f[0], blob: f[1]}, nil
}

// replaceable: the index entry holds no work of the owner's. It is absent,
// HEAD's, or a version main once had: an earlier step staged that.
func replaceable(ctx context.Context, r *repo, path string, have fileEntry, head string, main MainRef) (bool, error) {
	if have == (fileEntry{}) {
		return true, nil
	}
	if head != "" {
		mode, blob, err := recipeAt(ctx, r, head, path)
		if err != nil || have == (fileEntry{mode, blob}) {
			return err == nil, err
		}
	}
	// Every commit and every parent of a merge; the owner's log settings must
	// not change what is printed.
	out, err := r.git(ctx, "--literal-pathspecs", "log", "--format=", "--raw", "--no-abbrev", "--no-renames",
		"--full-history", "--diff-merges=separate", "--no-follow", "--no-show-signature", main.Commit, "--", path)
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(out)) { // :<old mode> <new mode> <old id> <new id> <status>\t<path>
		f := strings.Fields(strings.TrimPrefix(line, ":"))
		if len(f) >= 4 && (have == fileEntry{f[0], f[2]} || have == fileEntry{f[1], f[3]}) {
			return true, nil
		}
	}
	return false, nil
}

// fastForward moves the folder to main when it is on main and has no commits
// of its own. git's refusal, over files that would be overwritten, is no
// failure: the recipe stays staged. The merge and the owner's post-merge hook
// have the limit of a push; when that ends them it is an error, and the next
// try looks at the folder anew.
func fastForward(ctx context.Context, o Options, r *repo, head string, main MainRef) (bool, error) {
	if behind, err := IsAncestor(ctx, o, head, main.Commit); !behind || err != nil {
		return err == nil, err
	}
	// Last, as the owner may switch branches at any time. A HEAD that moved
	// on this branch is --ff-only's to refuse.
	branch, code, err := r.run(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && code != 1 { // 1: detached
		return false, err
	}
	if strings.TrimSpace(string(branch)) != heads+main.Branch {
		return true, nil
	}
	mctx, cancel := pushContext(ctx, o)
	defer cancel()
	// Whatever the owner's merge settings say: their staged work is not
	// stashed away, and an ignored file is not overwritten.
	_, err = r.git(gitbin.WithProcessGroup(mctx), "merge", "--ff-only", "--no-squash", "--no-autostash",
		"--no-overwrite-ignore", "--quiet", main.Commit)
	var exited *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay): // git exited 0, its hook left a process
		return true, nil
	case tookIndex(err):
		return false, nil
	case mctx.Err() != nil, !errors.As(err, &exited):
		return false, err
	}
	return true, nil
}
