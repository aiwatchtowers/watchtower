package sessioncleanup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// planReason is the lock reason the tests' plan rule writes.
const planReason = "plan running"

// idleLater is a clock idleFor and a day past now: every worktree the
// test made is idle by it.
func idleLater() func() time.Time {
	at := time.Now().Add(idleFor + 24*time.Hour)
	return func() time.Time { return at }
}

// mergedWork is pushedWork whose branch is then merged into main (a merge
// commit) and main pushed: the branch has a commit of its own and its work
// is in the default branch.
func (f *fixture) mergedWork(name, branch string) string {
	f.t.Helper()
	root := f.pushedWork(name, branch)
	gitIn(f.t, f.repo, "merge", "-q", "--no-ff", "-m", "merge "+branch, branch)
	gitIn(f.t, f.repo, "push", "-q", "origin", "main")
	return root
}

// lock locks root as a plan does.
func (f *fixture) lock(root string) {
	f.t.Helper()
	gitIn(f.t, f.repo, "worktree", "lock", "--reason", planReason, root)
}

// adminOf is root's admin dir (<common>/worktrees/<name>).
func adminOf(t *testing.T, root string) string {
	t.Helper()
	return gitIn(t, root, "rev-parse", "--absolute-git-dir")
}

// lockOf reads root's lock: its reason, and whether it is locked at all.
func lockOf(t *testing.T, root string) (string, bool) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(adminOf(t, root), "locked"))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(body), true
}

func wantLocked(t *testing.T, root string) {
	t.Helper()
	// git writes the reason with a newline.
	if reason, ok := lockOf(t, root); !ok || reason != planReason+"\n" {
		t.Fatalf("%s: locked %v with %q, want %q", root, ok, reason, planReason+"\n")
	}
	if exists(filepath.Join(adminOf(t, root), unlockMarker)) {
		t.Fatalf("%s: the unlock marker is still there", root)
	}
}

// interruptedUnlock leaves root as a pass killed between its unlock and its
// remove does: the marker with the old reason, and no lock.
func interruptedUnlock(t *testing.T, f *fixture, root string) {
	t.Helper()
	writeFile(t, filepath.Join(adminOf(t, root), unlockMarker), planReason+"\n")
	gitIn(t, f.repo, "worktree", "unlock", root)
}

// TestProj18_LockedMergedIdleWorktreeGoes (#2402 §3): a locked worktree
// whose branch is merged with a commit of its own and that has been idle
// for idleFor is unlocked right before its removal and goes, its branch
// with it.
func TestProj18_LockedMergedIdleWorktreeGoes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()

	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	wantResultItem(t, res, "branch:feat/x", ActionRemove, "", true)
	if exists(root) || f.listsWorktree(root) {
		t.Fatal("the worktree stayed")
	}
}

// TestProj18_CommitlessLockedBranchStays: a locked worktree on a branch cut
// from main with no commit of its own is not merged (a freshly cut
// umbrella), however idle; nor is a detached HEAD.
func TestProj18_CommitlessLockedBranchStays(t *testing.T) {
	t.Parallel()
	t.Run("commit-less branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.worktree("wt", "feat/umbrella")
		f.record(root, "feat/umbrella")
		f.lock(root)
		f.clock = idleLater()

		res := f.apply(Request{}, nil, nil)
		wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
		wantLocked(t, root)
	})
	t.Run("detached HEAD", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.mergedWork("wt", "feat/x")
		gitIn(t, root, "switch", "-q", "--detach")
		f.record(root, "")
		f.lock(root)
		f.clock = idleLater()

		res := f.apply(Request{}, nil, nil)
		wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
		wantLocked(t, root)
	})
}

// TestProj18_LockedMergedRemoveFailureRelocks: when `git worktree remove`
// fails after the unlock — git's refusal or a failure of git itself — the
// worktree is locked again with its old reason, the marker is gone, and it
// is kept as check_failed.
func TestProj18_LockedMergedRemoveFailureRelocks(t *testing.T) {
	t.Parallel()
	for name, ans := range map[string]*gitAnswer{
		"git refuses": {code: 128, err: &GitError{Args: []string{"worktree", "remove"}, Code: 128,
			Stderr: "fatal: injected refusal"}},
		"git fails": {code: -1, err: errors.New("injected: git could not run")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.mergedWork("wt", "feat/x")
			f.record(root, "feat/x")
			f.lock(root)
			f.clock = idleLater()
			f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
				if slices.Equal(args, []string{"worktree", "remove", root}) {
					return ans
				}
				return nil
			}}

			res := f.apply(Request{}, nil, nil)
			it := wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonCheckFailed, false)
			if !strings.Contains(it.Detail, "injected") || !strings.Contains(it.Detail, "locked again") {
				t.Fatalf("detail %q", it.Detail)
			}
			if !f.listsWorktree(root) {
				t.Fatal("the worktree went")
			}
			wantLocked(t, root)
		})
	}
}

// TestProj18_UnlockedByAnInterruptedPassIsRelocked: a pass killed between
// its unlock and its remove left the marker; the next apply locks the
// worktree again with the saved reason and deletes the marker before it
// evaluates anything. A worktree that may not go then stays locked; one
// that may goes as usual (re-evaluated). A pass killed between the marker
// and the unlock left the lock in place: the marker alone goes.
func TestProj18_UnlockedByAnInterruptedPassIsRelocked(t *testing.T) {
	t.Parallel()
	t.Run("kept: not merged", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.pushedWork("wt", "feat/x")
		f.record(root, "feat/x")
		f.lock(root)
		interruptedUnlock(t, f, root)

		res := f.apply(Request{}, nil, nil)
		wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
		wantLocked(t, root)
	})
	t.Run("re-evaluated: merged and idle", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.mergedWork("wt", "feat/x")
		f.record(root, "feat/x")
		f.lock(root)
		interruptedUnlock(t, f, root)
		f.clock = idleLater()

		res := f.apply(Request{}, nil, nil)
		wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	})
	t.Run("killed before the unlock", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.pushedWork("wt", "feat/x")
		f.record(root, "feat/x")
		f.lock(root)
		writeFile(t, filepath.Join(adminOf(t, root), unlockMarker), "a stale reason")

		f.apply(Request{}, nil, nil)
		wantLocked(t, root)
	})
	t.Run("the plan alone writes nothing", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.pushedWork("wt", "feat/x")
		f.record(root, "feat/x")
		f.lock(root)
		interruptedUnlock(t, f, root)

		wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonCheckFailed)
		if _, locked := lockOf(t, root); locked || !exists(filepath.Join(adminOf(t, root), unlockMarker)) {
			t.Fatal("the plan relocked the worktree")
		}
	})
}

// TestProj18_FailedRelockKeepsTheWorktree: a marker whose relock fails stays,
// and its worktree is kept as check_failed even when it is merged and idle;
// the next apply relocks it.
func TestProj18_FailedRelockKeepsTheWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	interruptedUnlock(t, f, root)
	f.clock = idleLater()
	f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
		if i := slices.Index(args, "worktree"); i >= 0 && i+1 < len(args) && args[i+1] == "lock" {
			return &gitAnswer{code: 128, err: &GitError{Args: args, Code: 128, Stderr: "fatal: injected"}}
		}
		return nil
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonCheckFailed, false)
	if !f.listsWorktree(root) || !exists(filepath.Join(adminOf(t, root), unlockMarker)) {
		t.Fatal("the worktree or its marker went")
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "injected") }) {
		t.Fatalf("notes %v", res.Notes)
	}

	f.git = nil
	f.clock = nil
	f.apply(Request{}, nil, nil)
	wantLocked(t, root)
}

// TestProj18_SweepUnlocksOnlyRightBeforeTheRemove: the Clean Up screen's
// sweep removes a locked, merged, idle worktree; the unlock is the git run
// right before `git worktree remove`, after the final re-check's listing,
// and a plan never unlocks.
func TestProj18_SweepUnlocksOnlyRightBeforeTheRemove(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.lock(root)
	f.clock = idleLater()
	log := &opLog{}
	f.git = &loggingGit{log: log}

	wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionRemove, "")
	if slices.ContainsFunc(log.list(), func(op string) bool { return strings.Contains(op, "worktree unlock") }) {
		t.Fatal("the plan unlocked")
	}
	res := f.apply(Request{Sweep: true}, []string{"worktree:" + root}, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	ops := log.list()
	unlock := slices.Index(ops, "git worktree unlock "+root)
	remove := slices.Index(ops, "git worktree remove "+root)
	if unlock < 0 || remove != unlock+1 {
		t.Fatalf("unlock at %d, remove at %d: %v", unlock, remove, ops)
	}
	lastList := -1
	for i, op := range ops {
		if op == "git worktree list --porcelain -z" && i < unlock {
			lastList = i
		}
	}
	// The final re-check (its listing, then every catch) runs after the
	// evaluation's and the first re-check's listings, before the unlock.
	if lists := countOps(ops[:unlock], "git worktree list --porcelain -z"); lists < 3 || lastList < 0 {
		t.Fatalf("%d listings before the unlock: %v", lists, ops)
	}
	if strings.Count(strings.Join(ops, "\n"), "worktree unlock") != 1 {
		t.Fatalf("more than one unlock: %v", ops)
	}
}

func countOps(ops []string, op string) int {
	n := 0
	for _, o := range ops {
		if o == op {
			n++
		}
	}
	return n
}

// TestProj18_SessionStartedBeforeTheRemoveKeepsIt: a session that starts
// working in the worktree after the plan, seen by the final re-check, keeps
// it — locked, with no unlock run and no marker.
func TestProj18_SessionStartedBeforeTheRemoveKeepsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	log := &opLog{}
	// Listings: the evaluation's, the first re-check's, the final one's;
	// the session starts right before the final one.
	lists := 0
	f.git = &loggingGit{log: log, before: func(args []string) *gitAnswer {
		if slices.Equal(args, worktreeListArgs) {
			if lists++; lists == 3 {
				f.store.activity = append(f.store.activity, SessionActivity{ID: 99, WorkbenchID: testWorkbench,
					Title: "other", AgentCwd: root, ReportedAt: f.clock()})
			}
		}
		return nil
	}}
	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonSessionInIt, false)
	wantLocked(t, root)
	if slices.ContainsFunc(log.list(), func(op string) bool { return strings.Contains(op, "unlock") }) {
		t.Fatal("unlocked")
	}
}

// TestLocked_ActiveMergedWorktreeStays: merged but not idle keeps the lock.
func TestLocked_ActiveMergedWorktreeStays(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// TestLocked_UnlockFailureKeepsTheLock: an unlock git refuses leaves the
// worktree locked with its reason and no marker (check_failed).
func TestLocked_UnlockFailureKeepsTheLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
		if slices.Equal(args, []string{"worktree", "unlock", root}) {
			return &gitAnswer{code: 128, err: &GitError{Args: args, Code: 128, Stderr: "fatal: injected"}}
		}
		return nil
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonCheckFailed, false)
	wantLocked(t, root)
}

// TestLocked_MergeCheckFailureKeepsTheLock: a merge check git cannot
// answer is "not merged": the lock stays (fail closed).
func TestLocked_MergeCheckFailureKeepsTheLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	f.git = failGitOn("reflog")

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// TestRestoreLocks_ListsNothingWithoutWorktrees: a repository with no
// linked worktree has nothing to restore.
func TestRestoreLocks_ListsNothingWithoutWorktrees(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if notes := restoreLocks(context.Background(), gitCmd{run: SystemGit{}, bin: gitBinOrSkip(t)},
		filepath.Join(f.repo, ".git")); len(notes) != 0 {
		t.Fatalf("notes %v", notes)
	}
}

func gitBinOrSkip(t *testing.T) string {
	t.Helper()
	bin, ok := SystemGit{}.GitBinary()
	if !ok {
		t.Skip("git is not available")
	}
	return bin
}

// TestLocked_AgentLockAfterTheFinalCheckWins: a worktree the final re-check
// listed unlocked is never unlocked by the apply, even when an agent locks
// it right after (here during the final re-check's status, after W3): git
// refuses the remove and the agent's lock stays.
func TestLocked_AgentLockAfterTheFinalCheckWins(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.clock = idleLater()
	log := &opLog{}
	statuses := 0
	f.git = &loggingGit{log: log, before: func(args []string) *gitAnswer {
		if len(args) > 2 && args[0] == "status" && args[2] == "--untracked-files=normal" {
			// W4's status: the evaluation's, the first re-check's, the final one's.
			if statuses++; statuses == 3 {
				f.lock(root)
			}
		}
		return nil
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonGitRefused, false)
	wantLocked(t, root)
	if slices.ContainsFunc(log.list(), func(op string) bool { return strings.Contains(op, "worktree unlock") }) {
		t.Fatal("the apply unlocked the agent's lock")
	}
}

// TestLocked_SquashMergedBranchGoes (fix round 1, F1): a branch of several
// commits squash-merged into main is merged — the drift check's squash
// detection pipes the branch diff into `git patch-id`, so stdin must reach
// git — and its idle locked worktree goes.
func TestLocked_SquashMergedBranchGoes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	f.commit(root, "b.txt", "b\n")
	gitIn(t, root, "push", "-q", "origin", "feat/x")
	gitIn(t, f.repo, "merge", "-q", "--squash", "feat/x")
	gitIn(t, f.repo, "commit", "-q", "-m", "feat/x squashed")
	gitIn(t, f.repo, "push", "-q", "origin", "main")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
}

// statusHook runs at at-th W4 status (the evaluation's, the first
// re-check's, the final re-check's for one worktree), after W3.
func statusHook(at int, hook func()) func(args []string) *gitAnswer {
	n := 0
	return func(args []string) *gitAnswer {
		if len(args) > 2 && args[0] == "status" && args[2] == "--untracked-files=normal" {
			if n++; n == at {
				hook()
			}
		}
		return nil
	}
}

// TestLocked_LockReplacedAfterW3IsKept (fix round 1, F5): an agent drops
// the lock W3 judged and takes a new one while the final re-check's later
// catches run: the apply does not unlock the new lock, and the worktree
// stays with it.
func TestLocked_LockReplacedAfterW3IsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	log := &opLog{}
	f.git = &loggingGit{log: log, before: statusHook(3, func() {
		gitIn(t, f.repo, "worktree", "unlock", root)
		gitIn(t, f.repo, "worktree", "lock", "--reason", "agent B", root)
	})}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	if reason, ok := lockOf(t, root); !ok || reason != "agent B\n" {
		t.Fatalf("lock %v %q", ok, reason)
	}
	if exists(filepath.Join(adminOf(t, root), unlockMarker)) ||
		slices.Contains(log.list(), "git worktree unlock "+root) {
		t.Fatal("the apply unlocked the new lock")
	}
}

// failingScan fails every process scan: the evaluation cannot load its
// facts.
type failingScan struct{}

func (failingScan) Scan(context.Context) ([]Proc, error) {
	return nil, errors.New("injected scan failure")
}
func (failingScan) Terminate(Proc, ...syscall.Signal) error { return nil }

// TestLocked_RestoreRunsBeforeTheFactsLoad (fix round 1, F6): an apply
// whose evaluation cannot load its facts still turns an interrupted
// pass's marker back into the lock first.
func TestLocked_RestoreRunsBeforeTheFactsLoad(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	interruptedUnlock(t, f, root)
	d := f.deps()
	d.Procs = failingScan{}
	if _, err := Apply(context.Background(), d, Request{SessionID: testSession}, nil); err == nil {
		t.Fatal("the apply loaded its facts")
	}
	wantLocked(t, root)
}

// TestLocked_UnlockStepFailureStopsTheApply (fix round 1, F7): a failure
// of the unlock step that is not git's own refusal — the marker cannot be
// written, git cannot run — keeps the worktree locked as check_failed and
// stops the apply (its branch is not attempted).
func TestLocked_UnlockStepFailureStopsTheApply(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(f *fixture, root string){
		"the marker cannot be written": func(f *fixture, root string) {
			f.git = &loggingGit{log: &opLog{}, before: statusHook(3, func() {
				if err := os.Mkdir(filepath.Join(adminOf(t, root), unlockMarker), 0o755); err != nil {
					t.Error(err)
				}
			})}
		},
		"git cannot run": func(f *fixture, root string) {
			f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
				if slices.Equal(args, []string{"worktree", "unlock", root}) {
					return &gitAnswer{code: -1, err: errors.New("injected: git could not start")}
				}
				return nil
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.mergedWork("wt", "feat/x")
			f.record(root, "feat/x")
			f.lock(root)
			f.clock = idleLater()
			setup(f, root)

			res := f.apply(Request{}, nil, nil)
			wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonCheckFailed, false)
			wantResultItem(t, res, "branch:feat/x", ActionKeep, ReasonNotAttempted, false)
			if reason, ok := lockOf(t, root); !ok || reason != planReason+"\n" {
				t.Fatalf("lock %v %q", ok, reason)
			}
		})
	}
}

// afterGit is the real git; after, when set, runs once a run has finished
// (with its arguments).
type afterGit struct {
	SystemGit
	after func(args []string)
}

func (g *afterGit) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	out, code, err := g.SystemGit.RunGit(ctx, dir, bin, args...)
	if g.after != nil {
		g.after(args)
	}
	return out, code, err
}

// TestLocked_LockTakenAfterTheListingIsKept (fix round 2, R2-1): a lock an
// agent takes after the final re-check's `worktree list` showed the
// worktree unlocked, before W3 reads the admin dir, is never judged
// removable: the worktree stays, locked.
func TestLocked_LockTakenAfterTheListingIsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.clock = idleLater()
	lists := 0
	f.git = &afterGit{after: func(args []string) {
		if slices.Equal(args, worktreeListArgs) {
			if lists++; lists == 3 { // the final re-check's listing
				f.lock(root)
			}
		}
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// TestLocked_RestoreStaysInTheLockedRepository (fix round 2, R2-2): a
// bench folder symlink retargeted to another repository while the apply
// waits for its lock does not make it restore markers in that repository:
// only the repository whose lock it holds is restored.
func TestLocked_RestoreStaysInTheLockedRepository(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.pushedWork("wt", "feat/x")
	f.record(a, "feat/x")
	f.lock(a)
	interruptedUnlock(t, f, a)
	hub := f.otherRepo("hub")
	b := f.pushedWorkIn(hub, "hub-wt", "feat/hub")
	gitIn(t, hub, "worktree", "lock", "--reason", planReason, b)
	writeFile(t, filepath.Join(adminOf(t, b), unlockMarker), planReason+"\n")
	gitIn(t, hub, "worktree", "unlock", b)
	link := filepath.Join(f.base, "bench")
	if err := os.Symlink(f.repo, link); err != nil {
		t.Fatal(err)
	}
	f.store.folders[testWorkbench] = link
	d := f.deps()
	var locked []string
	d.Lock = func(_ context.Context, repo string) (func(), error) {
		locked = append(locked, repo)
		// Retarget the folder while the lock is taken.
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(hub, link); err != nil {
			t.Error(err)
		}
		return func() {}, nil
	}
	_, _ = Apply(context.Background(), d, Request{SessionID: testSession}, nil)
	if !slices.Equal(locked, []string{filepath.Join(f.repo, ".git")}) {
		t.Fatalf("locked %v", locked)
	}
	wantLocked(t, a)
	if _, ok := lockOf(t, b); ok || !exists(filepath.Join(adminOf(t, b), unlockMarker)) {
		t.Fatal("the other repository's marker was restored without its lock")
	}
}

// TestLocked_WrongWorkbenchRestoresNothing (fix round 2, R2-3): a request
// for a session of another workbench is refused before any recovery: its
// markers stay, nothing is relocked.
func TestLocked_WrongWorkbenchRestoresNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	interruptedUnlock(t, f, root)
	_, err := Apply(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench + 1}, nil)
	if !errors.Is(err, ErrWrongWorkbench) {
		t.Fatalf("err %v", err)
	}
	if _, ok := lockOf(t, root); ok || !exists(filepath.Join(adminOf(t, root), unlockMarker)) {
		t.Fatal("a refused request relocked the worktree")
	}
}

// TestLocked_FailedRelockAfterARefusedUnlockStopsTheApply (fix round 2,
// R2-6): git refuses the unlock (yet the lock is gone) and the relock
// fails too: that is no plain refusal — the apply stops, the marker stays
// for the next pass.
func TestLocked_FailedRelockAfterARefusedUnlockStopsTheApply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
		switch {
		case slices.Equal(args, []string{"worktree", "unlock", root}):
			gitIn(t, f.repo, "worktree", "unlock", root)
			return &gitAnswer{code: 128, err: &GitError{Args: args, Code: 128, Stderr: "fatal: injected refusal"}}
		case len(args) > 1 && args[0] == "worktree" && args[1] == "lock":
			return &gitAnswer{code: 128, err: &GitError{Args: args, Code: 128, Stderr: "fatal: injected"}}
		}
		return nil
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonCheckFailed, false)
	wantResultItem(t, res, "branch:feat/x", ActionKeep, ReasonNotAttempted, false)
	if !f.listsWorktree(root) || !exists(filepath.Join(adminOf(t, root), unlockMarker)) {
		t.Fatal("the worktree or its marker went")
	}
}

// TestLocked_LockReplacedBeforeW3IsKept (fix round 3, R3-1): the listing
// showed a lock, then an agent replaced it before W3 read the admin dir:
// the replacement is not the lock seen before the listing, so it is never
// judged, and the worktree stays with it.
func TestLocked_LockReplacedBeforeW3IsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	lists := 0
	f.git = &afterGit{after: func(args []string) {
		if slices.Equal(args, worktreeListArgs) {
			if lists++; lists == 3 { // the final re-check's listing
				gitIn(t, f.repo, "worktree", "unlock", root)
				gitIn(t, f.repo, "worktree", "lock", "--reason", "agent B", root)
			}
		}
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	if reason, ok := lockOf(t, root); !ok || reason != "agent B\n" {
		t.Fatalf("lock %v %q", ok, reason)
	}
}

// TestRestoreLocks_NamesTheGitDir (fix round 3, R3-2): the restore names
// the common dir with --git-dir rather than relying on discovery from it,
// so a bare repository's linked worktree is relocked too.
func TestRestoreLocks_NamesTheGitDir(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	bare := filepath.Join(f.base, "remote.git")
	wt := filepath.Join(f.base, "bare-wt")
	gitIn(t, f.base, "--git-dir="+bare, "worktree", "add", "-q", wt, "main")
	gitIn(t, f.base, "--git-dir="+bare, "worktree", "lock", "--reason", planReason, wt)
	admin := gitIn(t, wt, "rev-parse", "--absolute-git-dir")
	writeFile(t, filepath.Join(admin, unlockMarker), planReason+"\n")
	gitIn(t, f.base, "--git-dir="+bare, "worktree", "unlock", wt)
	log := &opLog{}

	if notes := restoreLocks(context.Background(), gitCmd{run: &loggingGit{log: log}, bin: gitBinOrSkip(t)},
		bare); len(notes) != 0 {
		t.Fatalf("notes %v", notes)
	}
	if body, err := os.ReadFile(filepath.Join(admin, lockFile)); err != nil || string(body) != planReason+"\n" {
		t.Fatalf("lock %q, err %v", body, err)
	}
	want := "git --git-dir=" + bare + " worktree lock --reason " + planReason + " " + resolvePath(wt)
	if !slices.Contains(log.list(), want) {
		t.Fatalf("runs %v, want %q", log.list(), want)
	}
}

// fifoAdmin is an admin dir whose lock file and unlock marker are FIFOs
// with no writer: a blocking open or read of either would hang.
func fifoAdmin(t *testing.T) string {
	t.Helper()
	admin := filepath.Join(t.TempDir(), "worktrees", "wt")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{lockFile, unlockMarker} {
		if err := syscall.Mkfifo(filepath.Join(admin, name), 0o600); err != nil {
			t.Skipf("no FIFOs here: %v", err)
		}
	}
	return admin
}

// TestLocked_FIFOLockFileNeverBlocks (fix round 4, R4-1): a FIFO in place
// of a lock file or a marker is never opened for a blocking read: the
// pre-listing snapshot refuses the repository (#2414 item 8: before, it left
// the lock out), W3 keeps the worktree (check_failed), the restore fails
// with a note, and no git runs for it.
func TestLocked_FIFOLockFileNeverBlocks(t *testing.T) {
	t.Parallel()
	admin := fifoAdmin(t)
	common := filepath.Dir(filepath.Dir(admin))
	if got, err := readLocksBefore(common); err == nil || len(got) != 0 {
		t.Fatalf("snapshot %v, err %v", got, err)
	}
	b := &builder{repo: &repoState{adminDirs: map[string]string{"/wt": admin}}}
	if reason, _, err := catchLocked(context.Background(), b, worktree{Root: "/wt", Branch: "feat/x", Locked: true}); err == nil {
		t.Fatalf("W3 passed a FIFO lock: reason %q", reason)
	}
	ran := false
	g := gitCmd{run: &loggingGit{log: &opLog{}, before: func([]string) *gitAnswer {
		ran = true
		return &gitAnswer{code: 128, err: errors.New("no git expected")}
	}}, bin: "git"}
	if err := relock(context.Background(), g, "", common, admin, "/wt"); err == nil || ran {
		t.Fatalf("relock err %v, git ran %v", err, ran)
	}
	// A prune's trash marker is read the same way.
	trash := filepath.Join(t.TempDir(), ".build"+trashInfix+"x")
	if err := os.MkdirAll(trash, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(trash, trashMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := isTrashLeftover(trash, filepath.Base(trash), true); ok {
		t.Fatal("a FIFO marker made a leftover")
	}
}

// TestRestoreLocks_UnreadableTreeIsRelocked (final review F4): a marker whose
// worktree cannot be read right now (EACCES here; an unmounted volume alike)
// is not a gone tree: it is locked again through the admin entry, so git's
// own `worktree prune` never drops it unlocked. Only a tree that does not
// exist is left with its marker.
func TestRestoreLocks_UnreadableTreeIsRelocked(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads every directory")
	}
	f := newFixture(t)
	root := f.rootedWorktree(".claude/worktrees/plan-x", "feat/plan-x")
	f.lock(root)
	admin := adminOf(t, root)
	interruptedUnlock(t, f, root)
	parent := filepath.Dir(root)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("stat %v, want a permission error", err)
	}

	notes := restoreLocks(context.Background(), gitCmd{run: SystemGit{}, bin: gitBinOrSkip(t)},
		filepath.Join(f.repo, ".git"))
	if len(notes) != 0 {
		t.Fatalf("notes %v", notes)
	}
	if body, err := os.ReadFile(filepath.Join(admin, lockFile)); err != nil || string(body) != planReason+"\n" {
		t.Fatalf("lock %q, err %v", body, err)
	}
	if exists(filepath.Join(admin, unlockMarker)) {
		t.Fatal("the marker stayed")
	}
}

// TestLocked_BranchCutFromASquashMergedFeatureStays (final review C2): a
// locked branch cut from a pushed feature tip, with no commit of its own,
// reads as merged once its parent is squash-merged (patch equivalence) —
// but every commit of it is also its parent's: no commit of its own, so the
// idle locked worktree stays locked.
func TestLocked_BranchCutFromASquashMergedFeatureStays(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := f.worktree("wt-parent", "feat/parent")
	f.commit(parent, "a.txt", "a\n")
	gitIn(t, parent, "push", "-q", "origin", "feat/parent")
	root := filepath.Join(f.base, "wt-child")
	gitIn(t, f.repo, "worktree", "add", "-q", "-b", "feat/child", root, "feat/parent")
	gitIn(t, root, "push", "-q", "origin", "feat/child")
	gitIn(t, f.repo, "merge", "-q", "--squash", "feat/parent")
	gitIn(t, f.repo, "commit", "-q", "-m", "feat/parent squashed")
	gitIn(t, f.repo, "push", "-q", "origin", "main")
	f.record(root, "feat/child")
	f.lock(root)
	f.clock = idleLater()

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// TestLocked_OwnCommitCheckFailureKeepsTheLock (final review C2): when git
// cannot tell whether the branch has a commit of its own, the merged idle
// locked worktree stays locked.
func TestLocked_OwnCommitCheckFailureKeepsTheLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	// Both readings fail: the reflog's (#2414 item 9, read first: its
	// ancestry check of the commit entry) and the reachability it falls
	// back to.
	f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
		if len(args) == 4 && args[0] == "merge-base" && args[1] == "--is-ancestor" && args[3] == "refs/heads/feat/x" ||
			len(args) >= 3 && slices.Equal(args[:3], []string{"rev-list", "-1", "refs/heads/feat/x"}) {
			return &gitAnswer{code: 128, err: &GitError{Args: args, Code: 128, Stderr: "fatal: injected failure"}}
		}
		return nil
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// TestLocked_LockSwappedWhileTheMarkerIsWrittenIsKept (final review C3): a
// lock dropped and taken again by someone else between the marker's write
// and the unlock is not the one W3 judged: the apply never unlocks it, the
// worktree stays as a locked keep with that new lock, and the marker goes.
func TestLocked_LockSwappedWhileTheMarkerIsWrittenIsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.mergedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()
	log := &opLog{}
	f.git = &loggingGit{log: log}

	res := f.apply(Request{}, nil, func(d *Deps) {
		d.markerWritten = func(string) {
			gitIn(t, f.repo, "worktree", "unlock", root)
			gitIn(t, f.repo, "worktree", "lock", "--reason", "agent B", root)
		}
	})
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	if reason, ok := lockOf(t, root); !ok || reason != "agent B\n" {
		t.Fatalf("lock %v %q", ok, reason)
	}
	if exists(filepath.Join(adminOf(t, root), unlockMarker)) ||
		slices.ContainsFunc(log.list(), func(op string) bool { return strings.Contains(op, "worktree unlock") }) {
		t.Fatal("the apply unlocked the new lock, or left its marker")
	}
}

// TestRestoreLocks_MissingTreeWithItsAdminEntryIsRelocked (final review
// residual R3): a marker lives in the admin dir, so a marker still there
// means the removal did not complete — a volume not mounted, a crash
// mid-remove — even when the checkout path is missing: the admin entry is
// locked again (git locks it by its recorded path), so git's own
// `worktree prune` never drops it unlocked.
func TestRestoreLocks_MissingTreeWithItsAdminEntryIsRelocked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.rootedWorktree(".claude/worktrees/plan-y", "feat/plan-y")
	f.lock(root)
	admin := adminOf(t, root)
	interruptedUnlock(t, f, root)
	if err := os.Rename(root, root+"-elsewhere"); err != nil { // as if its volume were not mounted
		t.Fatal(err)
	}

	notes := restoreLocks(context.Background(), gitCmd{run: SystemGit{}, bin: gitBinOrSkip(t)},
		filepath.Join(f.repo, ".git"))
	if len(notes) != 0 {
		t.Fatalf("notes %v", notes)
	}
	if body, err := os.ReadFile(filepath.Join(admin, lockFile)); err != nil || string(body) != planReason+"\n" {
		t.Fatalf("lock %q, err %v", body, err)
	}
	if exists(filepath.Join(admin, unlockMarker)) {
		t.Fatal("the marker stayed")
	}
}

// TestLocked_PrunableTreeWithAPendingMarkerIsKept (final review residual
// Q3): a worktree whose directory is gone meets only the prunable catches,
// which used to leave out the one that sees an unlock marker; one whose
// relock failed (the marker is still there) is kept as check_failed, never
// removed with its marker.
func TestLocked_PrunableTreeWithAPendingMarkerIsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.lock(root)
	admin := adminOf(t, root)
	interruptedUnlock(t, f, root)
	if err := os.RemoveAll(root); err != nil { // the fixture's own temp worktree
		t.Fatal(err)
	}
	f.git = &loggingGit{log: &opLog{}, before: func(args []string) *gitAnswer {
		if i := slices.Index(args, "worktree"); i >= 0 && i+1 < len(args) && args[i+1] == "lock" {
			return &gitAnswer{code: 128, err: &GitError{Args: args, Code: 128, Stderr: "fatal: injected failure"}}
		}
		return nil
	}}

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonCheckFailed, false)
	if !exists(filepath.Join(admin, unlockMarker)) {
		t.Fatal("the pending marker went with the worktree")
	}
}

// TestProj18_ChildOfASquashedParentHasNoOwnCommit (#2414 item 9): a locked
// branch cut from a feature tip, with no commit of its own, reads as merged
// once the feature is squash-merged; with the feature's branch then deleted
// here and on origin, nothing else reaches its commits — but the child's
// reflog holds only its creation, so it has no commit of its own and the
// idle locked worktree stays locked.
func TestProj18_ChildOfASquashedParentHasNoOwnCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.squashedParentChild()
	f.record(root, "feat/child")
	f.lock(root)
	f.clock = idleLater()

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// squashedParentChild is the worktree of feat/child, cut from the pushed
// tip of feat/parent with no commit of its own and pushed; feat/parent is
// then squash-merged into main and its worktree and branch are gone, here
// and on origin.
func (f *fixture) squashedParentChild() string {
	f.t.Helper()
	parent := f.worktree("wt-parent", "feat/parent")
	f.commit(parent, "a.txt", "a\n")
	gitIn(f.t, parent, "push", "-q", "origin", "feat/parent")
	root := filepath.Join(f.base, "wt-child")
	gitIn(f.t, f.repo, "worktree", "add", "-q", "-b", "feat/child", root, "feat/parent")
	gitIn(f.t, root, "push", "-q", "origin", "feat/child")
	gitIn(f.t, f.repo, "merge", "-q", "--squash", "feat/parent")
	gitIn(f.t, f.repo, "commit", "-q", "-m", "feat/parent squashed")
	gitIn(f.t, f.repo, "push", "-q", "origin", "main")
	gitIn(f.t, f.repo, "worktree", "remove", parent)
	gitIn(f.t, f.repo, "branch", "-q", "-D", "feat/parent")
	gitIn(f.t, f.repo, "push", "-q", "origin", "--delete", "feat/parent")
	return root
}

// TestProj18_CommitOnTheBranchIsOwnWork (#2414 item 9): a commit made on
// the branch is its own work even when another branch reaches it — here a
// follow-up branch cut from its tip — so once the branch is squash-merged
// its idle locked worktree goes. Reachability alone read it as having no
// commit of its own.
func TestProj18_CommitOnTheBranchIsOwnWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	gitIn(t, root, "push", "-q", "origin", "feat/x")
	gitIn(t, f.repo, "branch", "feat/x-next", "feat/x")
	gitIn(t, f.repo, "merge", "-q", "--squash", "feat/x")
	gitIn(t, f.repo, "commit", "-q", "-m", "feat/x squashed")
	gitIn(t, f.repo, "push", "-q", "origin", "main")
	f.record(root, "feat/x")
	f.lock(root)
	f.clock = idleLater()

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	if exists(root) || f.listsWorktree(root) {
		t.Fatal("the worktree stayed")
	}
}

// TestProj18_NoReflogFallsBackToReachability (#2414 item 9, failure
// modes): a branch with no reflog, or one git cannot read, is judged by
// reachability as before — a merged branch whose commit nothing else
// reaches goes; and a child of a squashed, deleted parent without a reflog
// is judged the same way (the reflog is what tells it apart).
func TestProj18_NoReflogFallsBackToReachability(t *testing.T) {
	t.Parallel()
	t.Run("no reflog", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.worktree("wt", "feat/x")
		f.commit(root, "a.txt", "a\n")
		gitIn(t, root, "push", "-q", "origin", "feat/x")
		gitIn(t, f.repo, "merge", "-q", "--squash", "feat/x")
		gitIn(t, f.repo, "commit", "-q", "-m", "feat/x squashed")
		gitIn(t, f.repo, "push", "-q", "origin", "main")
		dropReflog(t, f, "feat/x")
		f.record(root, "feat/x")
		f.lock(root)
		f.clock = idleLater()

		res := f.apply(Request{}, nil, nil)
		wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	})
	t.Run("reflog unreadable", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.mergedWork("wt", "feat/x")
		b := ownCommitJudge(t, f, failGitOn(ownReflogArgs("feat/x")...))
		if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); known || own {
			t.Fatalf("an unreadable reflog said own=%v known=%v", own, known)
		}
		if !b.hasOwnCommit(context.Background(), "feat/x") {
			t.Fatal("an unreadable reflog did not fall back to reachability")
		}
	})
	t.Run("child without a reflog", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.squashedParentChild()
		b := ownCommitJudge(t, f, SystemGit{})
		if b.hasOwnCommit(context.Background(), "feat/child") {
			t.Fatal("the child's reflog read as own work")
		}
		dropReflog(t, f, "feat/child")
		if !b.hasOwnCommit(context.Background(), "feat/child") {
			t.Fatal("without a reflog the child was not judged by reachability")
		}
	})
}

// dropReflog deletes branch's reflog file, as logging off or an expired
// log leaves it.
func dropReflog(t *testing.T, f *fixture, branch string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.repo, ".git", "logs", "refs", "heads", filepath.FromSlash(branch))); err != nil {
		t.Fatal(err)
	}
}

// ownCommitJudge is a builder over f's repository whose git runs through
// run, enough for hasOwnCommit.
func ownCommitJudge(t *testing.T, f *fixture, run GitRunner) *builder {
	t.Helper()
	return &builder{repo: &repoState{git: gitCmd{run: run, bin: gitBinOrSkip(t)}, folder: f.repo,
		commonDir: filepath.Join(f.repo, ".git"), defaultBranch: "main"}}
}

// TestOwnReflogRead_IsARepositoryWideRead (#2414 item 9): the reflog read
// is one of the reads the repository pass pins to the locked common dir
// (gitArgv), under the hooks-off read guard.
func TestOwnReflogRead_IsARepositoryWideRead(t *testing.T) {
	t.Parallel()
	if args := ownReflogArgs("feat/x"); !repositoryWideRead(args) || ownerWrite(args) {
		t.Fatalf("%q is not a pinned read", args)
	}
	argv, err := gitArgv(withBackgroundWrites(context.Background(), "/locked/.git"), t.TempDir(), "git", ownReflogArgs("feat/x"))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "-c core.hooksPath=/dev/null") ||
		!strings.HasSuffix(joined, " --git-dir=/locked/.git "+strings.Join(ownReflogArgs("feat/x"), " ")) {
		t.Fatalf("argv %q", joined)
	}
}

// TestOwnCommitInReflog_CopiedBranchIsNotItsSourcesWork (#2414 item 9, fix
// round 1): `git branch -c` copies the source's reflog, its commit entries
// included. Those are the source's: the reading stops at the copy and,
// with the squash-merged source still there to reach the commits, the copy
// has no commit of its own.
func TestOwnCommitInReflog_CopiedBranchIsNotItsSourcesWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	gitIn(t, root, "push", "-q", "origin", "feat/x")
	gitIn(t, f.repo, "merge", "-q", "--squash", "feat/x")
	gitIn(t, f.repo, "commit", "-q", "-m", "feat/x squashed")
	gitIn(t, f.repo, "branch", "-c", "feat/x", "feat/copy")
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/copy"); own || known {
		t.Fatalf("the copy's inherited entries: own=%v known=%v, want neither", own, known)
	}
	if b.hasOwnCommit(context.Background(), "feat/copy") {
		t.Fatal("the copy of a squash-merged branch has a commit of its own")
	}
	if !b.hasOwnCommit(context.Background(), "feat/x") {
		t.Fatal("the source lost its own commit")
	}
}

// TestOwnCommitInReflog_CommitResetAwayIsNotOwnWork (#2414 item 9, fix
// round 1): a commit entry counts only while its commit is in the branch.
// One reset away is not own work; one rewritten by a rebase leaves the
// reflog unable to tell (reachability decides).
func TestOwnCommitInReflog_CommitResetAwayIsNotOwnWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	gitIn(t, root, "reset", "-q", "--hard", "main")
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || !known {
		t.Fatalf("reset away: own=%v known=%v, want known and not own", own, known)
	}

	f.commit(root, "b.txt", "b\n")
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); !own || !known {
		t.Fatalf("a commit in the branch: own=%v known=%v", own, known)
	}
	f.commit(f.repo, "m.txt", "m\n")
	gitIn(t, root, "rebase", "-q", "main")
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || known {
		t.Fatalf("rebased: own=%v known=%v, want unknown", own, known)
	}
	if !b.hasOwnCommit(context.Background(), "feat/x") {
		t.Fatal("a rebased branch's own commit was not found by reachability")
	}
}

// TestOwnCommitInReflog_PathNamedLikeTheRefIsNotAPath (#2414 item 9, fix
// round 1): the read ends with `--`, so a file named refs/heads/<branch> in
// the folder never makes the ref ambiguous.
func TestOwnCommitInReflog_PathNamedLikeTheRefIsNotAPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	writeFile(t, filepath.Join(f.repo, "refs", "heads", "feat", "x"), "not a ref\n")
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); !own || !known {
		t.Fatalf("own=%v known=%v with a path named like the ref", own, known)
	}
}

// TestOwnCommitInReflog_RenameKeepsTheBranchsOwnHistory (#2414 item 9, fix
// round 2): `git branch -m` moves the branch's own reflog, so the reading
// goes on past the rename. A renamed commit-less child of a squash-merged,
// deleted parent still has no commit of its own; a renamed branch with a
// real commit still has one.
func TestOwnCommitInReflog_RenameKeepsTheBranchsOwnHistory(t *testing.T) {
	t.Parallel()
	t.Run("commit-less child", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.squashedParentChild()
		gitIn(t, f.repo, "branch", "-m", "feat/child", "feat/renamed")
		b := ownCommitJudge(t, f, SystemGit{})
		if own, known := b.ownCommitInReflog(context.Background(), "feat/renamed"); own || !known {
			t.Fatalf("own=%v known=%v, want known and not own", own, known)
		}
		if b.hasOwnCommit(context.Background(), "feat/renamed") {
			t.Fatal("the renamed child has a commit of its own")
		}
	})
	t.Run("real commit", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.worktree("wt", "feat/x")
		f.commit(root, "a.txt", "a\n")
		gitIn(t, f.repo, "branch", "-m", "feat/x", "feat/y")
		b := ownCommitJudge(t, f, SystemGit{})
		if own, known := b.ownCommitInReflog(context.Background(), "feat/y"); !own || !known {
			t.Fatalf("own=%v known=%v, want own", own, known)
		}
	})
}

// TestOwnCommitInReflog_PullRebaseIsARewrite (#2414 item 9, fix round 2):
// `git pull --rebase` writes `pull … --rebase (finish): …` into the
// branch's reflog (checked here against git itself); a commit entry it left
// behind is rewritten, not reset away — the reflog cannot tell, and
// reachability decides.
func TestOwnCommitInReflog_PullRebaseIsARewrite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	remote := gitIn(t, f.repo, "-c", "user.name=a", "-c", "user.email=a@example.com",
		"commit-tree", "main^{tree}", "-p", "main", "-m", "pushed elsewhere")
	gitIn(t, f.repo, "push", "-q", "origin", remote+":refs/heads/feat/x")
	f.commit(root, "b.txt", "b\n")
	gitIn(t, root, "pull", "-q", "--rebase", "origin", "feat/x")

	newest, _, _ := strings.Cut(gitIn(t, f.repo, "reflog", "show", "--format=%gs", "refs/heads/feat/x", "--"), "\n")
	if !strings.HasPrefix(newest, "pull") || !rewritingSubject(newest) {
		t.Fatalf("newest entry %q is not taken for a pull's rebase", newest)
	}
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || known {
		t.Fatalf("own=%v known=%v, want unknown", own, known)
	}
	if !b.hasOwnCommit(context.Background(), "feat/x") {
		t.Fatal("the rebased commit was not found by reachability")
	}
}

func TestRewritingSubject(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]bool{
		"rebase (finish): refs/heads/x onto 0123":            true,
		"rebase -i (finish): refs/heads/x onto 0123":         true,
		"rebase finished: refs/heads/x onto 0123":            true,
		"pull --rebase (finish): refs/heads/x onto 0123":     true,
		"pull -q --rebase (pick): change":                    true,
		"pull -r origin x (finish): refs/heads/x onto 0123":  true,
		"pull --rebase=merges (start): checkout 0123":        true,
		"pull (finish): refs/heads/x onto 0123":              true,
		"pull -q --rebase: Fast-forward":                     false,
		"pull origin (release): Fast-forward":                false,
		"pull -q --rebase (finish): Fast-forward":            false,
		"pull origin (wip) (finish): refs/heads/x onto 0123": true,
		"reset: moving to t(rebase)":                         false,
		"commit: rebase the thing":                           false,
		"checkout (rebase-step): something":                  false,
		"pull: Fast-forward":                                 false,
		"pull origin x: Merge made by the 'ort' strategy.":   false,
		"reset: moving to main":                              false,
		"Branch: renamed refs/heads/a to refs/heads/b":       false,
		"merge main: Fast-forward":                           false,
	} {
		if got := rewritingSubject(subject); got != want {
			t.Errorf("rewritingSubject(%q) = %v, want %v", subject, got, want)
		}
	}
}

// TestOwnCommitInReflog_PullActions (#2414 item 9, fix round 3): entries
// are judged by their action, as real git writes them. A pull under
// pull.rebase=true that rebases (`pull (finish)`) is a rewrite (unknown); a
// `pull --rebase` that fast-forwards is neither a rewrite nor own work.
func TestOwnCommitInReflog_PullActions(t *testing.T) {
	t.Parallel()
	t.Run("pull.rebase=true rebases", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.worktree("wt", "feat/x")
		pushElsewhere(t, f, "feat/x")
		f.commit(root, "b.txt", "b\n")
		gitIn(t, root, "-c", "pull.rebase=true", "pull", "-q", "origin", "feat/x")
		newest := newestSubject(t, f, "feat/x")
		if !strings.HasPrefix(newest, "pull") || strings.Contains(newest, "--rebase") || !rewritingSubject(newest) {
			t.Fatalf("newest entry %q is not taken for pull.rebase's rewrite", newest)
		}
		b := ownCommitJudge(t, f, SystemGit{})
		if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || known {
			t.Fatalf("own=%v known=%v, want unknown", own, known)
		}
	})
	t.Run("--rebase fast-forward", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.worktree("wt", "feat/x")
		pushElsewhere(t, f, "feat/x")
		gitIn(t, root, "pull", "-q", "--rebase", "origin", "feat/x")
		newest := newestSubject(t, f, "feat/x")
		if !strings.HasSuffix(newest, ": Fast-forward") || rewritingSubject(newest) {
			t.Fatalf("newest entry %q", newest)
		}
		b := ownCommitJudge(t, f, SystemGit{})
		if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || !known {
			t.Fatalf("own=%v known=%v, want known and not own", own, known)
		}
	})
}

// TestOwnCommitInReflog_ActionNotText (#2414 item 9, fix round 3): a reset
// whose target names a rebase is a reset — the commit it dropped is not
// own work — and a commit whose message says "rebase" is a commit.
func TestOwnCommitInReflog_ActionNotText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	gitIn(t, f.repo, "tag", "t(rebase)", "main")
	gitIn(t, root, "reset", "-q", "--hard", "t(rebase)")
	if newest := newestSubject(t, f, "feat/x"); !strings.HasPrefix(newest, "reset: ") || !strings.Contains(newest, "(rebase") {
		t.Fatalf("newest entry %q", newest)
	}
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || !known {
		t.Fatalf("reset: own=%v known=%v, want known and not own", own, known)
	}
	writeFile(t, filepath.Join(root, "b.txt"), "b\n")
	gitIn(t, root, "add", "b.txt")
	gitIn(t, root, "commit", "-q", "-m", "rebase the thing")
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); !own || !known {
		t.Fatalf("commit: own=%v known=%v, want own", own, known)
	}
}

// TestOwnCommitInReflog_ExpiredHistoryIsUnknown (#2414 item 9, fix round
// 3): a reflog that does not reach the branch's creation — expired down to
// the one entry a later rename wrote — cannot say the branch has no commit
// of its own: unknown, reachability decides.
func TestOwnCommitInReflog_ExpiredHistoryIsUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	f.commit(root, "a.txt", "a\n")
	gitIn(t, f.repo, "reflog", "expire", "--expire=now", "refs/heads/feat/x")
	gitIn(t, f.repo, "branch", "-m", "feat/x", "feat/y")
	if out := gitIn(t, f.repo, "reflog", "show", "--format=%gs", "refs/heads/feat/y", "--"); !strings.HasPrefix(out, "Branch: renamed ") ||
		strings.Contains(out, "\n") {
		t.Fatalf("reflog %q, want the rename alone", out)
	}
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/y"); own || known {
		t.Fatalf("own=%v known=%v, want unknown", own, known)
	}
	if !b.hasOwnCommit(context.Background(), "feat/y") {
		t.Fatal("reachability did not decide")
	}
}

// pushElsewhere moves origin's branch to a new commit on main made
// elsewhere.
func pushElsewhere(t *testing.T, f *fixture, branch string) {
	t.Helper()
	remote := gitIn(t, f.repo, "-c", "user.name=a", "-c", "user.email=a@example.com",
		"commit-tree", "main^{tree}", "-p", "main", "-m", "pushed elsewhere")
	gitIn(t, f.repo, "push", "-q", "origin", remote+":refs/heads/"+branch)
}

// newestSubject is the newest reflog subject of branch.
func newestSubject(t *testing.T, f *fixture, branch string) string {
	t.Helper()
	newest, _, _ := strings.Cut(gitIn(t, f.repo, "reflog", "show", "--format=%gs", "refs/heads/"+branch, "--"), "\n")
	return newest
}

// TestProj18_FetchCreatedChildOfASquashedParentIsKept (#2414 item 9, fix
// round 4): a branch made by `git fetch origin <parent>:<child>` starts its
// reflog with `fetch …: storing head`, not `branch: Created from`. Its
// creation is still read — the entry's all-zero old object id, as
// branchBirth reads it — so a commit-less child of a squash-merged, deleted
// parent is known to have no commit of its own, and its idle locked
// worktree stays.
func TestProj18_FetchCreatedChildOfASquashedParentIsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := f.worktree("wt-parent", "feat/parent")
	f.commit(parent, "a.txt", "a\n")
	gitIn(t, parent, "push", "-q", "origin", "feat/parent")
	gitIn(t, f.repo, "fetch", "-q", "origin", "feat/parent:feat/child")
	root := filepath.Join(f.base, "wt-child")
	gitIn(t, f.repo, "worktree", "add", "-q", root, "feat/child")
	gitIn(t, root, "push", "-q", "origin", "feat/child")
	gitIn(t, f.repo, "merge", "-q", "--squash", "feat/parent")
	gitIn(t, f.repo, "commit", "-q", "-m", "feat/parent squashed")
	gitIn(t, f.repo, "push", "-q", "origin", "main")
	gitIn(t, f.repo, "worktree", "remove", parent)
	gitIn(t, f.repo, "branch", "-q", "-D", "feat/parent")
	gitIn(t, f.repo, "push", "-q", "origin", "--delete", "feat/parent")
	if out := gitIn(t, f.repo, "reflog", "show", "--format=%gs", "refs/heads/feat/child", "--"); !strings.HasPrefix(out, "fetch ") {
		t.Fatalf("reflog %q, want the fetch's entry", out)
	}
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/child"); own || !known {
		t.Fatalf("own=%v known=%v, want known and not own", own, known)
	}
	f.record(root, "feat/child")
	f.lock(root)
	f.clock = idleLater()

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonLocked, false)
	wantLocked(t, root)
}

// TestOwnCommitInReflog_PullOfAParenthesisedBranchIsNoRewrite (#2414 item
// 9, fix round 4): a fast-forward pull of a branch named "(release)" writes
// `pull -q origin (release): Fast-forward` — parentheses that are no rebase
// step: not a rewrite, not own work.
func TestOwnCommitInReflog_PullOfAParenthesisedBranchIsNoRewrite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.worktree("wt", "feat/x")
	pushElsewhere(t, f, "(release)")
	gitIn(t, root, "pull", "-q", "origin", "(release)")
	if newest := newestSubject(t, f, "feat/x"); newest != "pull -q origin (release): Fast-forward" || rewritingSubject(newest) {
		t.Fatalf("newest entry %q", newest)
	}
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || !known {
		t.Fatalf("own=%v known=%v, want known and not own", own, known)
	}
}

// TestOwnCommitInReflog_RewrittenExpiryIsUnknown (#2414 item 9, fix round
// 5): `reflog expire --rewrite` gives the entry left first an all-zero old
// id — here a rename. A zero old id alone is no creation: the reflog does
// not reach the branch's creation, so it is unknown.
func TestOwnCommitInReflog_RewrittenExpiryIsUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gitAt(t, f.repo, time.Unix(1577836800, 0), "branch", "feat/x", "main")
	gitAt(t, f.repo, time.Unix(1577923200, 0), "branch", "-m", "feat/x", "feat/y")
	gitIn(t, f.repo, "reflog", "expire", "--rewrite", "--expire=2020-01-01T12:00:00Z", "refs/heads/feat/y")
	line, ok := reflogFirstLine(filepath.Join(f.repo, ".git", "logs", "refs", "heads", "feat", "y"))
	if !ok || !strings.HasPrefix(line, strings.Repeat("0", 40)+" ") || !strings.Contains(line, "\tBranch: renamed ") {
		t.Fatalf("first log line %q, want a rename with a zero old id", line)
	}
	b := ownCommitJudge(t, f, SystemGit{})
	if own, known := b.ownCommitInReflog(context.Background(), "feat/y"); own || known {
		t.Fatalf("own=%v known=%v, want unknown", own, known)
	}
}

// TestOwnCommitInReflog_ReftableCreationFromGit (#2414 item 9, fix round
// 5): a reftable repository has no loose log file; the creation is read
// from git's own reflog output, so a commit-less branch is known to have no
// commit of its own.
func TestOwnCommitInReflog_ReftableCreationFromGit(t *testing.T) {
	t.Parallel()
	bin := gitBinOrSkip(t)
	repo := t.TempDir()
	if out, err := exec.Command(bin, "init", "-q", "--ref-format=reftable", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Skipf("this git cannot make a reftable repository (%v): %s", err, out)
	}
	writeFile(t, filepath.Join(repo, "a.txt"), "a\n")
	gitIn(t, repo, "add", "a.txt")
	gitIn(t, repo, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "-m", "i")
	gitIn(t, repo, "branch", "feat/x")
	if exists(filepath.Join(repo, ".git", "logs", "refs", "heads", "feat", "x")) {
		t.Fatal("a reftable repository wrote a loose log")
	}
	b := &builder{repo: &repoState{git: gitCmd{run: SystemGit{}, bin: bin}, folder: repo,
		commonDir: filepath.Join(repo, ".git"), defaultBranch: "main"}}
	if own, known := b.ownCommitInReflog(context.Background(), "feat/x"); own || !known {
		t.Fatalf("own=%v known=%v, want known and not own", own, known)
	}
}

// TestBranchBirth_FIFOLogIsNotBorn (#2414 fix round 5): a FIFO in place of
// the branch's log is no birth, read at once without blocking; a regular
// log still is.
func TestBranchBirth_FIFOLogIsNotBorn(t *testing.T) {
	t.Parallel()
	common := t.TempDir()
	heads := filepath.Join(common, "logs", "refs", "heads")
	if err := os.MkdirAll(heads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(heads, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(heads, "plain"),
		strings.Repeat("0", 40)+" "+strings.Repeat("1", 40)+" a <a@example.com> 1577836800 +0000\tbranch: Created from main\n")
	if err := os.Symlink(filepath.Join(heads, "plain"), filepath.Join(heads, "link")); err != nil {
		t.Fatal(err)
	}
	r := &repoState{commonDir: common}
	if _, ok := r.branchBirth("fifo"); ok {
		t.Fatal("a FIFO log was a birth")
	}
	if _, ok := r.branchBirth("link"); ok {
		t.Fatal("a symlinked log was a birth")
	}
	if at, ok := r.branchBirth("plain"); !ok || at.Unix() != 1577836800 {
		t.Fatalf("plain log: %v %v", at, ok)
	}
}

// TestOwnCommitInReflog_UpdateRefWithoutMessageIsUnknown (#2484 case 1, a
// limit kept on purpose): `git update-ref refs/heads/x <sha>` with no -m
// starts the branch's reflog with an empty subject and an all-zero old id.
// An update-ref with no -m in the middle of a branch's history, once
// `reflog expire --rewrite` drops the entries before it, leaves the same
// entry first — identical in git's reflog output (an empty subject; the
// zero old id is not shown) — although a commit of the branch's own was
// made before it. git's reflog output (both ref backends) cannot tell the
// two apart, so neither is read as a creation:
// unknown, and reachability decides, which finds the own commit of the
// second.
func TestOwnCommitInReflog_UpdateRefWithoutMessageIsUnknown(t *testing.T) {
	t.Parallel()
	bin := gitBinOrSkip(t)
	// files: git's default, so a git older than --ref-format runs it too.
	for format, flags := range map[string][]string{"files": nil, "reftable": {"--ref-format=reftable"}} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			repo := t.TempDir()
			args := append([]string{"init", "-q", "-b", "main"}, flags...)
			if out, err := exec.Command(bin, append(args, repo)...).CombinedOutput(); err != nil {
				t.Skipf("this git cannot make a %s repository (%v): %s", format, err, out)
			}
			gitAt(t, repo, time.Unix(1577836800, 0), "commit", "-q", "--allow-empty", "-m", "i")
			main := gitIn(t, repo, "rev-parse", "main")
			b := &builder{repo: &repoState{git: gitCmd{run: SystemGit{}, bin: bin}, folder: repo,
				commonDir: filepath.Join(repo, ".git"), defaultBranch: "main"}}
			oldest := func(branch string) string {
				out := gitIn(t, repo, "reflog", "show", "--format=%H [%gs]", "refs/heads/"+branch, "--")
				return out[strings.LastIndex(out, "\n")+1:]
			}

			gitAt(t, repo, time.Unix(1577923200, 0), "update-ref", "refs/heads/made", main)
			if got := oldest("made"); got != main+" []" {
				t.Fatalf("made: oldest entry %q", got)
			}
			if own, known := b.ownCommitInReflog(context.Background(), "made"); own || known {
				t.Fatalf("made: own=%v known=%v, want unknown", own, known)
			}

			gitAt(t, repo, time.Unix(1577836800, 0), "branch", "worked", "main")
			gitAt(t, repo, time.Unix(1577836800, 0), "switch", "-q", "worked")
			gitAt(t, repo, time.Unix(1577836800, 0), "commit", "-q", "--allow-empty", "-m", "own work")
			own := gitIn(t, repo, "rev-parse", "worked")
			gitAt(t, repo, time.Unix(1577836800, 0), "switch", "-q", "main")
			gitAt(t, repo, time.Unix(1577923200, 0), "update-ref", "refs/heads/worked", main)
			gitAt(t, repo, time.Unix(1578009600, 0), "update-ref", "-m", "reset: moving to "+own, "refs/heads/worked", own)
			gitIn(t, repo, "reflog", "expire", "--rewrite", "--expire=2020-01-01T12:00:00Z", "refs/heads/worked")
			if got := oldest("worked"); got != main+" []" {
				t.Fatalf("worked: oldest entry %q, want the same shape as made's", got)
			}
			if own, known := b.ownCommitInReflog(context.Background(), "worked"); own || known {
				t.Fatalf("worked: own=%v known=%v, want unknown", own, known)
			}
			if !b.hasOwnCommit(context.Background(), "worked") {
				t.Fatal("reachability did not find the own commit")
			}
		})
	}
}
