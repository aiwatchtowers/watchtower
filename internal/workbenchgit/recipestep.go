package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"watchtower/internal/gitbin"
)

// RecipeStep is one recipe that main holds, or no longer holds, and the
// owner's folder is to follow.
type RecipeStep struct {
	Rel string // relative to the folder
	// Main is the commit the folder goes to, and no further: the pushed one.
	Main MainRef
}

// folderStep is one step at work on the owner's repository.
type folderStep struct {
	o      Options
	r      *repo // at the top level
	gitDir string
	path   string // the recipe's, from the top level
	head   string // "" while the branch has no commit
	main   MainRef
}

// StepFolder puts main's version of the recipe into the folder's index and
// fast-forwards the folder when it is on main (spec 2026-12-27 §4). Nothing
// else of the folder changes. false: a merge, a rebase or another git has the
// repository now, and nothing was changed that a later try does not take up
// again. It may be repeated after a crash at any point. The end of ctx ends
// what it reads, not a write that git has begun (writeContext).
func StepFolder(ctx context.Context, o Options, s RecipeStep) (done bool, err error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, p, err := openTop(ctx, o)
	if err != nil {
		return false, err
	}
	if busy, err := isBusy(p.gitDir); busy || err != nil {
		return false, err
	}
	step := folderStep{o: o, r: r, gitDir: p.gitDir, main: s.Main}
	if step.head, err = headCommit(ctx, r); err != nil {
		return false, err
	}
	// HEAD may be further than main was then: its version is the newer one.
	if follows, err := IsAncestor(ctx, o, s.Main.Commit, step.head); follows || err != nil {
		return follows, err
	}
	if step.path, err = recipePath(ctx, o, s.Rel); err != nil {
		return false, err
	}
	if done, err = step.stageRecipe(ctx); !done || err != nil {
		return false, err
	}
	return step.fastForward(ctx)
}

// stopGrace is what git has to put its lock files away when a write reaches
// its limit.
const stopGrace = 5 * time.Second

// writeContext is what a write to the owner's index or files runs under: a
// push's limit, but not ctx's end. git killed half-way leaves a lock that
// stops the owner's own git, or a half-written checkout. A ctx that has ended
// already starts no write.
func (s folderStep) writeContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := pushContext(context.WithoutCancel(ctx), s.o)
	return gitbin.WithGracefulStop(ctx, stopGrace), cancel, nil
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

// lockHeld reports that git did not get the index's or a ref's lock: another
// git has it. The step's git runs in the C locale.
func lockHeld(err error) bool {
	var re *runError
	return errors.As(err, &re) && strings.Contains(re.stderr, ".lock': File exists")
}

// refusals are the lines git merge ends on before it changed anything, when
// the owner's files or commits are in its way. A merge that broke exits with
// the same codes.
var refusals = []string{
	"error: Your local changes to the following files would be overwritten by merge:",
	"error: The following untracked working tree files would be overwritten by merge:",
	"error: The following untracked working tree files would be removed by merge:",
	"error: Updating the following directories would lose untracked files in them:",
	"fatal: Not possible to fast-forward, aborting.",
}

// unsigned are the refusals of the owner's merge.verifySignatures, after the
// commit's id; the two that name a signer go on.
var unsigned = regexp.MustCompile(`^fatal: Commit [0-9a-f]+ (does not have a GPG signature\.$|` +
	`has a bad GPG signature allegedly by |has an untrusted GPG signature, allegedly by )`)

func refusedMerge(err error) bool {
	var re *runError
	if !errors.As(err, &re) {
		return false
	}
	for line := range strings.Lines(re.stderr) {
		line = strings.TrimSpace(line)
		if slices.Contains(refusals, line) || unsigned.MatchString(line) {
			return true
		}
	}
	return false
}

// fileEntry is a file as a tree or the index holds it; the zero one is no
// file.
type fileEntry struct{ mode, blob string }

// stageRecipe stages main's version of the recipe, unless the index holds
// work of the owner's there. false: try again later.
func (s folderStep) stageRecipe(ctx context.Context) (bool, error) {
	want, err := entryAt(ctx, s.r, s.main.Commit, s.path)
	if err != nil {
		return false, err
	}
	have, err := indexEntry(ctx, s.r, s.path)
	if err != nil || have.blob == unmergedIndex {
		return false, err
	}
	if have == want {
		return true, nil
	}
	ours, err := s.replaceable(ctx, have, want)
	if err != nil {
		return false, err
	}
	if !ours {
		return true, nil
	}
	// The history of main can take long to read.
	if now, err := indexEntry(ctx, s.r, s.path); now != have || err != nil {
		return false, err
	}
	if busy, err := isBusy(s.gitDir); busy || err != nil {
		return false, err
	}
	change := []string{"update-index", "--force-remove", "--", s.path}
	if want.blob != "" {
		change = []string{"update-index", "--add", "--cacheinfo", want.mode + "," + want.blob + "," + s.path}
	}
	wctx, cancel, err := s.writeContext(ctx)
	if err != nil {
		return false, err
	}
	defer cancel()
	_, err = s.r.git(wctx, change...)
	if lockHeld(err) {
		return false, nil
	}
	return err == nil, err
}

// entryAt is path in a commit; "" is the unborn HEAD, which has no file.
func entryAt(ctx context.Context, r *repo, commit, path string) (e fileEntry, err error) {
	if commit != "" {
		e.mode, e.blob, err = recipeAt(ctx, r, commit, path)
	}
	return e, err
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

// replaceable: the index entry holds no work of the owner's. It is what main
// had once, a removal included: an earlier step staged that. It may also be
// absent where HEAD has no file either, or the owner's own commit, when their
// file on disk is main's version already. The owner's commit of main's text
// with a mode of their own stays.
func (s folderStep) replaceable(ctx context.Context, have, want fileEntry) (bool, error) {
	inHead, err := entryAt(ctx, s.r, s.head, s.path)
	if err != nil {
		return false, err
	}
	if have == (fileEntry{}) && inHead == have {
		return true, nil
	}
	// Before main's history: in a treeless partial clone that read may fetch.
	if have == inHead && have.blob != want.blob {
		if same, err := s.onDisk(ctx, want.blob); same || err != nil {
			return same, err
		}
	}
	return s.mainHad(ctx, have)
}

// mainHad: main's history held e at the path, or, for no file, deleted the
// path; that it was not there before it was added does not count.
func (s folderStep) mainHad(ctx context.Context, e fileEntry) (bool, error) {
	// Every commit and every parent of a merge; the owner's log settings must
	// not change what is printed.
	out, err := s.r.git(ctx, "--literal-pathspecs", "log", "--format=", "--raw", "-z", "--no-abbrev", "--no-renames",
		"--full-history", "--diff-merges=separate", "--no-follow", "--no-show-signature", s.main.Commit, "--", s.path)
	if err != nil {
		return false, err
	}
	// :<old mode> <new mode> <old id> <new id> <status>\0<path>\0
	records := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(records); i += 2 {
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(records[i]), ":"))
		if len(f) != 5 {
			return false, fmt.Errorf("git log: unexpected output %q", records[i])
		}
		if records[i+1] != s.path {
			continue // below the path: main once had a folder there
		}
		if e == (fileEntry{}) {
			if f[4] == "D" {
				return true, nil
			}
		} else if e == (fileEntry{f[0], f[2]}) || e == (fileEntry{f[1], f[3]}) {
			return true, nil
		}
	}
	return false, nil
}

// onDisk: the recipe's file is blob, byte for byte or as git would stage it;
// "" is no file.
func (s folderStep) onDisk(ctx context.Context, blob string) (bool, error) {
	file, err := fileBlob(ctx, s.r, filepath.Join(s.r.o.Folder, s.path))
	if errors.Is(err, ErrNotRegularFile) {
		return false, nil
	}
	if err != nil || file == blob || file == "" || blob == "" {
		return err == nil && file == blob, err
	}
	out, err := s.r.git(ctx, "hash-object", "--", s.path)
	return err == nil && strings.TrimSpace(string(out)) == blob, err
}

// fastForward moves the folder to main when it is on main and has no commits
// of its own. git's refusal, over files that would be overwritten or a
// signature the owner's git asks for, is no failure: the recipe stays staged.
// Any other failure is an error, and the next try looks at the folder anew;
// so is the end of the limit, a push's, that the merge and the owner's
// post-merge hook have.
func (s folderStep) fastForward(ctx context.Context) (bool, error) {
	if behind, err := IsAncestor(ctx, s.o, s.head, s.main.Commit); !behind || err != nil {
		return err == nil, err
	}
	// Last, as the owner may switch branches at any time. A HEAD that moved
	// on this branch is --ff-only's to refuse.
	branch, code, err := s.r.run(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && code != 1 { // 1: detached
		return false, err
	}
	if strings.TrimSpace(string(branch)) != heads+s.main.Branch {
		return true, nil
	}
	wctx, cancel, err := s.writeContext(ctx)
	if err != nil {
		return false, err
	}
	defer cancel()
	// Whatever the owner's merge settings say: their staged work is not
	// stashed away, and an ignored file is not overwritten.
	_, err = s.r.git(wctx, "merge", "--ff-only", "--no-squash", "--no-autostash",
		"--no-overwrite-ignore", "--quiet", s.main.Commit)
	switch {
	// ErrWaitDelay: git exited 0, and its hook left a process.
	case err == nil, errors.Is(err, exec.ErrWaitDelay), refusedMerge(err):
		return true, nil
	case lockHeld(err):
		return false, nil
	}
	return false, err
}
