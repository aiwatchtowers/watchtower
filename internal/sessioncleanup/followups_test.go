package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestAutoRun_RepositoryPassRotatesTheStart (#2414 item 2): each pass
// starts at the repository after the last one the pass before reached,
// wrapping around, so a budget the first repositories use up never keeps
// the rest waiting for ever; a new rotation (a daemon restart) starts from
// the first.
func TestAutoRun_RepositoryPassRotatesTheStart(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	second, third := a.otherRepo("second"), a.otherRepo("third")
	a.store.folders[testWorkbench+1] = second
	a.store.folders[testWorkbench+2] = third
	a.benches = []int64{testWorkbench, testWorkbench + 1, testWorkbench + 2}
	keys := []string{filepath.Join(a.repo, ".git"), filepath.Join(second, ".git"), filepath.Join(third, ".git")}
	a.rotation = &PassRotation{}
	// stopEarly: the repository pass's budget runs out as soon as it reads
	// the live runs of its first repository (no wall clock).
	stopEarly := true
	var budget *expiringCtx
	a.budget = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if d != repoPassBudget || !stopEarly {
			return context.WithCancel(parent)
		}
		budget = newExpiringCtx()
		return budget, func() {}
	}
	a.liveFn = func() (map[int64]bool, error) {
		if budget != nil {
			budget.expire()
		}
		return map[int64]bool{}, nil
	}
	// firsts is the repository each pass took the lock of first.
	pass := func() string {
		t.Helper()
		a.locked, budget = nil, nil
		_, _ = a.run(time.Now())
		if len(a.locked) == 0 {
			t.Fatal("the pass took no lock")
		}
		return a.locked[0]
	}

	if got := pass(); got != keys[0] {
		t.Fatalf("first pass started at %s", got)
	}
	if got := pass(); got != keys[1] {
		t.Fatalf("second pass started at %s, want the one after the last reached", got)
	}
	stopEarly = false
	pass()
	var order []string
	for _, k := range a.locked {
		if len(order) == 0 || order[len(order)-1] != k {
			order = append(order, k)
		}
	}
	if want := []string{keys[2], keys[0], keys[1]}; !slices.Equal(order, want) {
		t.Fatalf("a whole pass went %v, want %v (wrapping around)", order, want)
	}
	a.rotation = &PassRotation{}
	if got := pass(); got != keys[0] {
		t.Fatalf("after a restart the pass started at %s", got)
	}
}

// TestRepoPass_LiveOwnersReadOncePerPass (#2414 item 3, a counting fake):
// liveClear reads the ledger's owners once per repository pass, not once
// per removal. Every evaluation reads them once too (loadOwners): the
// measure, the batch, and each re-check — the rest of the reads.
func TestRepoPass_LiveOwnersReadOncePerPass(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	var roots []string
	for _, n := range []string{"agent-1", "agent-2", "agent-3"} {
		roots = append(roots, a.mergedClaudeWork(n, "worktree-"+n))
	}
	// A live session elsewhere: liveClear reads the owners for each tree.
	a.store.activity = []SessionActivity{{ID: 31, WorkbenchID: 99, AgentCwd: filepath.Join(a.base, "elsewhere")}}
	a.live = map[int64]bool{31: true}
	rechecks := 0
	a.rechecking = func() { rechecks++ }

	res, err := a.run(time.Now())
	if err != nil || res.RepoChanged != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	for _, root := range roots {
		if !a.gone(root) {
			t.Fatalf("%s stayed", root)
		}
	}
	if reads := a.store.ownersReads; reads != rechecks+2+1 {
		t.Fatalf("owners read %d times for %d re-checks, want %d (liveClear once)", reads, rechecks, rechecks+3)
	}
}

// TestLiveClear_OwnersReadOncePerApplier: one pass's liveClear reads the
// owners on first use and answers every later tree from that read; without
// the pass's cache it reads them at each call, as before.
func TestLiveClear_OwnersReadOncePerApplier(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.ledgerOwners = map[string][]int64{"/r/b/": {42}}
	f.store.activity = []SessionActivity{{ID: 42, WorkbenchID: 99, AgentCwd: "/elsewhere"}}
	live := func(context.Context) ([]int64, error) { return []int64{42}, nil }
	a := &applier{deps: f.deps(), req: Request{liveNow: live, passOwners: &passOwners{}}}
	for _, root := range []string{"/r/a", "/r/b", "/r/c"} {
		err := a.liveClear(context.Background(), root)
		if holds := errors.Is(err, errLiveInIt); holds != (root == "/r/b") {
			t.Fatalf("%s: err %v", root, err)
		}
	}
	if f.store.ownersReads != 1 {
		t.Fatalf("owners read %d times", f.store.ownersReads)
	}
	a.req.passOwners = nil
	for range 2 {
		_ = a.liveClear(context.Background(), "/r/a")
	}
	if f.store.ownersReads != 3 {
		t.Fatalf("without the cache: owners read %d times", f.store.ownersReads)
	}
}

// TestProj18_FIFOLockSkipsTheRepositoryBeforeGit (#2414 item 8): a FIFO in
// place of a worktree's lock file makes the repository a failure of this
// pass before `git worktree list` runs (which would wait on it): nothing
// is removed. The owner's Clean Up refuses that repository the same way.
func TestProj18_FIFOLockSkipsTheRepositoryBeforeGit(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	other := a.mergedClaudeWork("agent-2", "worktree-agent-2")
	if err := syscall.Mkfifo(filepath.Join(adminOf(t, other), lockFile), 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	g := &dirLog{}
	a.git = g
	var mu sync.Mutex
	var lines []string
	a.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}

	res, err := a.run(time.Now())
	if err != nil || res.RepoFailed != 1 || res.RepoChanged != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	// No `git worktree list` from the test either: it would wait on the FIFO.
	if !exists(root) || !exists(other) || !a.branchExists("worktree-agent-1") || !a.branchExists("worktree-agent-2") {
		t.Fatal("the pass removed something in a repository it should have skipped")
	}
	for _, op := range g.list() {
		if strings.Contains(op, "worktree list") || strings.Contains(op, "worktree remove") {
			t.Fatalf("git ran on the worktrees: %s", op)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "not a regular file") {
		t.Fatalf("log %q", lines)
	}

	plan := &dirLog{}
	d := a.deps()
	d.Git = plan
	_, err = PlanResult(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("the owner's plan: err %v", err)
	}
	for _, op := range plan.list() {
		if strings.Contains(op, "worktree list") {
			t.Fatalf("the owner's plan listed the worktrees: %s", op)
		}
	}
}

// TestLoadRepo_FolderRetargetedWhileWaitingFailsClosed (#2414 item 6): a
// workbench folder (a symlink) pointed at another repository while the
// apply waited for the cleanup lock makes the evaluation fail, nothing
// removed in either repository — a session's apply and the owner's Clean
// Up alike; one retargeted after the evaluation keeps the item as
// check_failed at its re-check.
func TestLoadRepo_FolderRetargetedWhileWaitingFailsClosed(t *testing.T) {
	t.Parallel()
	type setup struct {
		f            *fixture
		link, other  string
		mine, theirs string
		retarget     func()
		request      Request
		only         []string
		mineKey      string
	}
	prepare := func(t *testing.T, sweep bool) *setup {
		f := newFixture(t)
		s := &setup{f: f, link: filepath.Join(f.base, "link")}
		s.mine = f.pushedWork("wt-a", "feat/a")
		f.record(s.mine, "feat/a")
		other := f.otherRepo("other")
		s.other = other
		s.theirs = f.pushedWorkIn(other, "wt-b", "feat/b")
		if err := os.Symlink(f.repo, s.link); err != nil {
			t.Fatal(err)
		}
		f.store.folders[testWorkbench] = s.link
		s.retarget = func() {
			if err := os.Remove(s.link); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(other, s.link); err != nil {
				t.Error(err)
			}
		}
		s.mineKey = "worktree:" + s.mine
		s.request = Request{SessionID: testSession, WorkbenchID: testWorkbench}
		if sweep {
			s.request = Request{Sweep: true, WorkbenchID: testWorkbench}
			s.only = []string{s.mineKey, "worktree:" + s.theirs}
		}
		return s
	}
	untouched := func(t *testing.T, s *setup) {
		t.Helper()
		if !exists(s.mine) || !exists(s.theirs) || !s.f.branchExists("feat/a") {
			t.Fatal("removed something after the folder moved")
		}
		if out := gitIn(t, s.other, "for-each-ref", "--format=%(refname)", "refs/heads/feat/b"); out == "" {
			t.Fatal("the other repository's branch went")
		}
	}
	for name, sweep := range map[string]bool{"session": false, "sweep": true} {
		t.Run(name+" while waiting", func(t *testing.T) {
			t.Parallel()
			s := prepare(t, sweep)
			d := s.f.deps()
			d.Lock = func(context.Context, string) (func(), error) {
				s.retarget() // another cleanup held the lock meanwhile
				return func() {}, nil
			}
			_, err := Apply(context.Background(), d, s.request, s.only)
			if !errors.Is(err, errFolderMoved) || !strings.Contains(err.Error(), "the folder moved while waiting") {
				t.Fatalf("err %v", err)
			}
			untouched(t, s)
		})
		t.Run(name+" before a removal", func(t *testing.T) {
			t.Parallel()
			s := prepare(t, sweep)
			d := s.f.deps()
			d.Lock = func(context.Context, string) (func(), error) { return func() {}, nil }
			var once sync.Once
			d.rechecking = func() { once.Do(s.retarget) }
			res, err := Apply(context.Background(), d, s.request, s.only)
			if err != nil {
				t.Fatal(err)
			}
			it := wantResultItem(t, res, s.mineKey, ActionKeep, ReasonCheckFailed, false)
			// A sweep's re-check already refuses its pinned folder once it is
			// no longer the bench's (benchFolderGone); a session's has only
			// the lock-time resolution to go by.
			if want := "the folder moved while waiting"; !sweep && !strings.Contains(it.Detail, want) {
				t.Fatalf("detail %q", it.Detail)
			}
			untouched(t, s)
		})
	}
}

// TestLockRepositories_NilScopeIsAnError (#2414 item 7): a request that
// reaches the locks with no folder set read is refused with an error, not
// a panic, and takes no lock.
func TestLockRepositories_NilScopeIsAnError(t *testing.T) {
	t.Parallel()
	d := Deps{Lock: func(context.Context, string) (func(), error) {
		t.Error("a lock was taken")
		return func() {}, nil
	}}
	if unlock, err := lockRepositories(context.Background(), d, Request{Sweep: true}); err == nil || unlock != nil {
		t.Fatalf("err %v", err)
	}
	// Apply with no store reads no scope: the same refusal.
	if _, err := Apply(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench},
		[]string{"worktree:/x"}); err == nil {
		t.Fatal("Apply went on without a scope")
	}
}
