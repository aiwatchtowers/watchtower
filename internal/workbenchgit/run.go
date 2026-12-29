// Package workbenchgit reads a workbench folder's git state — the current
// branch, its changes, the local branches and origin's remote-only ones, the
// files git does not ignore — fetches origin, and switches to, creates or
// checks out a branch for the Desktop's workbench header. git
// is located through internal/gitbin, never the macOS /usr/bin/git shim, and
// no git process runs outside a repository. A switch never forces,
// discards, resets or cleans, and never swaps the owner's uncommitted work
// or a running agent's files without the caller's explicit confirmation
// (PROJ-10, docs/inventory/workbench.md).
package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchcheck"
)

// errorLimit caps the git stderr handed back in an envelope.
const errorLimit = 300

var errNotRepository = errors.New("the folder is not a git work tree")

// Options configures one call.
type Options struct {
	// Folder is the workbench folder whose repository a call runs in.
	Folder string
	// Folders is every live folder of the bench, the home folder first;
	// read only by ResolveFolder when Folder is "", to choose the folder
	// the requested path belongs to.
	Folders []string
	// Run runs the located git binary (its absolute path is the name
	// argument). nil = DefaultRunner.
	Run workbenchcheck.Runner
	// Locate finds git. nil = gitbin.Locate.
	Locate func() (string, bool)
	// GHPath is the gh binary Publish, PRState and ClosePR run and the
	// credential helper an owner's push names. "" = gh from PATH.
	GHPath string
	// Scratch is the folder Publish adds its detached worktrees under
	// (<workspace>/coach-pr), one <Scratch>/<id> per request, and
	// BuildRecipeCommit and PushRecipeCommit keep their files in.
	Scratch string
	// Repo is the GitHub repository (HOST/OWNER/REPO) the caller chose
	// among origin's URLs with GitHubOrigin: DefaultBase and Publish work on
	// it and refuse when origin no longer names it. "" = the first of
	// origin's URLs that names a repository.
	Repo string
	// NetworkBudget bounds each git fetch, ls-remote or push and each gh
	// call Publish, PRState, ClosePR, GHReady and DefaultBase make.
	// 0 = defaultNetworkBudget.
	NetworkBudget time.Duration
	// PushContext bounds PushRecipeCommit's push, the pre-push hook
	// included, the checkout it may need first, and each of StepFolder's
	// writes, which its ctx does not end. nil = 5 minutes.
	PushContext func(context.Context) (context.Context, context.CancelFunc)
	// BeforePush is asked directly before PushRecipeCommit starts git push,
	// after the hook lookup and the checkout of main, which can take minutes.
	// Its error is returned and nothing is pushed. Once git runs, so does the
	// pre-push hook, and nothing can be asked any more. nil = nothing to ask.
	BeforePush func(context.Context) error
}

// runError carries git's stderr apart from the rest of the failure, so an
// envelope can show git's own words.
type runError struct {
	tool   string // "" = git
	args   []string
	err    error
	stderr string
}

func (e *runError) Error() string {
	tool := e.tool
	if tool == "" {
		tool = "git"
	}
	sub := ""
	if len(e.args) > 0 {
		sub = e.args[0]
	}
	switch {
	case errors.Is(e.err, context.DeadlineExceeded):
		return tool + " " + sub + " timed out"
	case errors.Is(e.err, context.Canceled):
		return tool + " " + sub + " was canceled"
	case e.stderr == "":
		return fmt.Sprintf("%s %s: %v", tool, strings.Join(e.args, " "), e.err)
	}
	return fmt.Sprintf("%s %s: %v: %s", tool, strings.Join(e.args, " "), e.err, e.stderr)
}

func (e *runError) Unwrap() error { return e.err }

// DefaultRunner runs a real process with everything a call sets up for it.
// A Run that only watches or stops some calls passes the others on to it.
func DefaultRunner() workbenchcheck.Runner { return execRunner }

// execRunner runs a real process through gitbin.Exec (non-interactive, no
// inherited repository variables) and keeps git's stderr apart in a
// runError. The owner's own writes (a switch, its stash and restore) run
// the repository's hooks as a terminal would; every other call is a
// background read that runs none, nor a filter driver (gitbin.ReadArgsIn);
// a fetch from origin also runs no credential helper, askpass or ssh prompt
// (gitbin.FetchArgs, gitbin.ExecFetch). The network calls of an owner's
// Publish (ctx from withOwnerNetwork) keep the owner's credentials and still
// never prompt (gitbin.ExecOwnerNetwork). A checkout of spare work
// (withSpareWork) blanks every filter driver of the repository's; one of an
// unattended place (WithUnattendedCheckout) every one but git-lfs's
// standard driver, with the folder's own network helpers replaced by the
// owner's, network protocols only, and it is refused in a repository whose
// own config includes another file (gitbin.UnattendedCheckoutArgsIn,
// gitbin.ExecUnattendedCheckout). A read under WithoutLazyFetch fetches
// nothing in a partial clone. A recipe push's calls (withOwnerPush) all
// run as the owner's own push would, without a prompt
// (gitbin.ExecOwnerPush).
func execRunner(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
	var stdout, stderr []byte
	var err error
	gh, owner := ownerNetwork(ctx)
	if isOwnerPush(ctx) {
		stdout, stderr, err = gitbin.ExecOwnerPush(ctx, dir, name, ownerPushArgs(args)...)
	} else if owner && networkCall(args) {
		stdout, stderr, err = gitbin.ExecOwnerNetwork(ctx, dir, gh, name, args...)
	} else if networkCall(args) && args[0] != "fetch" { // a push or ls-remote is only ever the owner's
		return nil, -1, &runError{args: args, err: errors.New("a network call outside an owner's publish")}
	} else if len(args) > 0 && args[0] == "fetch" { // the network: never a prompt (gitbin.ExecFetch)
		stdout, stderr, err = gitbin.ExecFetch(ctx, dir, isUnattended(ctx), name, gitbin.FetchArgs(args...)...)
	} else {
		argv := gitbin.OwnerArgs(args...)
		unattended := false
		if !ownerWrite(args) {
			guard := gitbin.ReadArgsIn
			if gitDir, workTree, sub, ok := pinnedArgs(args); ok && isSpareWork(ctx) && spareContentWrite(sub) {
				// A pinned spare write (Populate): the filter listing and git
				// itself name the spare's own admin dir and work tree.
				guard = func(ctx context.Context, bin, dir string, _ ...string) ([]string, error) {
					argv, err := gitbin.BackgroundWriteArgsIn(ctx, bin, dir, gitDir, sub...)
					if err != nil {
						return nil, err
					}
					head := slices.Clone(argv[:len(argv)-len(sub)])
					return append(append(head, "--work-tree="+workTree), sub...), nil
				}
			} else if isSpareWork(ctx) && spareContentWrite(args) {
				guard = func(ctx context.Context, bin, dir string, args ...string) ([]string, error) {
					return gitbin.BackgroundWriteArgsIn(ctx, bin, dir, "", args...)
				}
			} else if IsUnattendedCheckout(ctx) && checkoutWrite(args) {
				guard, unattended = gitbin.UnattendedCheckoutArgsIn, true
			}
			read, readErr := guard(ctx, name, dir, args...)
			if errors.Is(readErr, gitbin.ErrRepositoryInclude) {
				// Its words first, not after the argv: the place card shows them.
				return nil, -1, &runError{args: args, err: readErr, stderr: readErr.Error()}
			}
			if readErr != nil {
				return nil, -1, &runError{args: args, err: readErr}
			}
			argv = read
		}
		if unattended { // network protocols only, its own process group
			stdout, stderr, err = gitbin.ExecUnattendedCheckout(ctx, dir, name, argv...)
		} else {
			stdout, stderr, err = gitbin.ExecEnv(ctx, dir, readEnv(ctx), stdin, name, argv...)
		}
	}
	var exitErr *exec.ExitError
	switch {
	case err != nil && ctx.Err() != nil: // killed or never started: say why
		return stdout, -1, &runError{args: args, err: ctx.Err()}
	case err == nil:
		return stdout, 0, nil
	case errors.As(err, &exitErr):
		return stdout, exitErr.ExitCode(), &runError{args: args, err: err, stderr: string(stderr)}
	default:
		return nil, -1, err
	}
}

// spareWorkKey marks a context of the spare's prep, claim or repair (#2544):
// writes nobody watches, whose checkouts run no filter driver of the
// repository's (gitbin.BackgroundWriteArgsIn).
type spareWorkKey struct{}

func withSpareWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, spareWorkKey{}, true)
}

func isSpareWork(ctx context.Context) bool {
	v, _ := ctx.Value(spareWorkKey{}).(bool)
	return v
}

// unattendedCheckoutKey marks a context whose worktree adds no owner asked
// for: a place Watchman makes (spec 2026-12-02 §2a). Its checkouts run no
// filter driver of the repository's but git-lfs's standard one
// (gitbin.UnattendedCheckoutArgsIn). Spare work keeps its own, stricter
// rule (withSpareWork).
type unattendedCheckoutKey struct{}

// WithUnattendedCheckout marks ctx's worktree adds as unattended: the
// placement of a session Watchman starts, and a branch worktree it makes.
// The owner's own clicks and starts never carry it.
func WithUnattendedCheckout(ctx context.Context) context.Context {
	return context.WithValue(ctx, unattendedCheckoutKey{}, true)
}

// IsUnattendedCheckout reports whether ctx carries WithUnattendedCheckout.
func IsUnattendedCheckout(ctx context.Context) bool {
	v, _ := ctx.Value(unattendedCheckoutKey{}).(bool)
	return v
}

// checkoutWrite: args, after any leading `-c k=v` pairs, check files out
// into a work tree — `worktree add`, `checkout`, `read-tree`.
func checkoutWrite(args []string) bool {
	for len(args) > 1 && args[0] == "-c" {
		args = args[2:]
	}
	switch {
	case len(args) > 0 && (args[0] == "checkout" || args[0] == "read-tree"):
		return true
	case len(args) > 1 && args[0] == "worktree":
		return args[1] == "add"
	}
	return false
}

// spareContentWrite: args write or check a work tree's files —
// `checkout`, `read-tree` (a spare's populate), `worktree add`, `worktree
// remove`.
func spareContentWrite(args []string) bool {
	switch {
	case len(args) > 0 && (args[0] == "checkout" || args[0] == "read-tree"):
		return true
	case len(args) > 1 && args[0] == "worktree":
		return args[1] == "add" || args[1] == "remove"
	}
	return false
}

// pinnedArgs splits a call that names its repository up front —
// "--git-dir=<dir>", "--work-tree=<dir>", then the subcommand — into its
// parts; ok only when both are there, in that order, with values.
func pinnedArgs(args []string) (gitDir, workTree string, sub []string, ok bool) {
	if len(args) < 3 {
		return "", "", nil, false
	}
	gitDir, okDir := strings.CutPrefix(args[0], "--git-dir=")
	workTree, okTree := strings.CutPrefix(args[1], "--work-tree=")
	if !okDir || !okTree || gitDir == "" || workTree == "" {
		return "", "", nil, false
	}
	return gitDir, workTree, args[2:], true
}

// ownerWrite: the call is part of a branch switch or create the owner
// confirmed (PROJ-10) — `switch`, `stash push`, `stash apply` — or the
// owner's Remove from Git of the automation recipes (`rm --cached`, #2596),
// or the fast-forward to a recipe's push (`merge --ff-only`, StepFolder).
func ownerWrite(args []string) bool {
	switch {
	case len(args) == 0:
		return false
	case args[0] == "switch":
		return true
	case args[0] == "rm":
		return len(args) > 1 && args[1] == "--cached"
	case args[0] == "merge":
		return len(args) > 1 && args[1] == "--ff-only"
	case args[0] == "stash" && len(args) > 1:
		return args[1] == "push" || args[1] == "apply"
	}
	return false
}

// repo is a folder whose git binary was found and which sits inside a
// repository; every git call goes through it.
type repo struct {
	o   Options
	bin string
}

// open resolves git and checks the folder; no process runs. The error is
// gitbin.ErrUnavailable or errNotRepository.
func open(o Options) (*repo, error) {
	if o.Run == nil {
		o.Run = execRunner
	}
	locate := o.Locate
	if locate == nil {
		locate = gitbin.Locate
	}
	bin, ok := locate()
	if !ok {
		return nil, gitbin.ErrUnavailable
	}
	if !gitbin.InsideRepository(o.Folder) {
		return nil, errNotRepository
	}
	return &repo{o: o, bin: bin}, nil
}

func (r *repo) git(ctx context.Context, args ...string) ([]byte, error) {
	out, _, err := r.run(ctx, args...)
	return out, err
}

// run is git with its exit code.
func (r *repo) run(ctx context.Context, args ...string) ([]byte, int, error) {
	return r.o.Run(ctx, r.o.Folder, nil, r.bin, args...)
}

// worktreeLockName is the flock file in the common dir that serializes this
// repository's worktree registrations across goroutines and Watchtower
// processes (the daemon's coach publish and session cleanup, a CLI starting
// a session): `git worktree add` reads every <common dir>/worktrees/* entry
// and fails on one another add or remove is still changing ("failed to read
// …/commondir", #2394).
const worktreeLockName = "watchtower-worktree.lock"

// LockWorktrees takes that lock of the repository whose git common dir is
// commonDir, waiting until ctx is done; every `git worktree add`, `remove`
// and `prune` Watchtower runs holds it, and so does a coach publish's fetch
// (fetchBase, #2470). A lock file that cannot be created
// (a read-only .git) is no failure: git then runs unserialized, as before
// the lock existed. Any other locking failure is returned.
func LockWorktrees(ctx context.Context, commonDir string) (func(), error) {
	path := filepath.Join(commonDir, worktreeLockName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, nil //nolint:nilerr // no lock file can be created: git runs unserialized, as before the lock
	}
	_ = f.Close()
	if waiting, ok := ctx.Value(lockWaitKey{}).(func(context.Context)); ok {
		if unlock, free, err := fsutil.TryLockFile(path); err == nil && free {
			return unlock, nil
		}
		waiting(ctx)
	}
	return fsutil.LockFile(ctx, path)
}

// lockWaitKey carries a test's func that LockWorktrees calls when it finds
// the lock held and starts to wait (withLockWait, tests only).
type lockWaitKey struct{}

// paths is where the folder's repository lives.
type paths struct {
	topLevel, gitDir, commonDir string
}

// locatePaths reads the work tree's top level, its git dir and the common
// dir shared by every worktree. It fails in a folder inside a repository
// but outside its work tree (a .git directory itself, a bare repository).
func (r *repo) locatePaths(ctx context.Context) (paths, error) {
	out, err := r.git(ctx, "rev-parse", "--absolute-git-dir", "--git-common-dir", "--show-toplevel")
	if err != nil {
		return paths{}, err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != 3 {
		return paths{}, fmt.Errorf("git rev-parse: unexpected output %q", out)
	}
	p := paths{gitDir: lines[0], commonDir: lines[1], topLevel: lines[2]}
	// --git-common-dir is relative to the folder unless git made it absolute.
	if !filepath.IsAbs(p.commonDir) {
		abs, err := filepath.Abs(r.o.Folder)
		if err != nil {
			return paths{}, err
		}
		p.commonDir = filepath.Join(abs, p.commonDir)
	}
	p.commonDir = filepath.Clean(p.commonDir)
	return p, nil
}

// gitError is the failure as the envelope shows it: git's stderr when
// there is one, trimmed and capped at errorLimit characters.
func gitError(err error) string {
	msg := err.Error()
	var re *runError
	if errors.As(err, &re) && re.stderr != "" {
		msg = re.stderr
	}
	return clip(strings.TrimSpace(msg))
}

// clip caps msg at errorLimit characters.
func clip(msg string) string {
	if r := []rune(msg); len(r) > errorLimit {
		return string(r[:errorLimit-1]) + "…"
	}
	return msg
}
