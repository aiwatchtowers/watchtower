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

	"watchtower/internal/gitbin"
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
	// Fix round 1: and one scoped lookup of each root right before its removal.
	if a.store.ownersOfReads != len(roots) {
		t.Fatalf("scoped owner lookups %d, want %d", a.store.ownersOfReads, len(roots))
	}
}

// TestRepoPass_OwnerRecordedMidPassKeepsTheTree (#2414 fix round 1): a
// live session that recorded the tree after the pass first read the
// ledger is found by the scoped lookup right before the removal: the tree
// stays. The pass's own read only ever adds owners.
func TestRepoPass_OwnerRecordedMidPassKeepsTheTree(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.store.activity = []SessionActivity{{ID: 31, WorkbenchID: 99, AgentCwd: filepath.Join(a.base, "elsewhere")}}
	a.live = map[int64]bool{31: true}
	a.store.recordedLater = map[string][]int64{root: {31}}

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !exists(root) || !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") {
		t.Fatal("a tree a live session recorded mid-pass went")
	}
}

// TestPassRotation_StartsAfterTheLastKeyEvenWhenItLeft (#2414 fix round
// 1): the pass goes in key order from the first key after the last one
// reached, whether or not that one is still listed, wrapping around.
func TestPassRotation_StartsAfterTheLastKeyEvenWhenItLeft(t *testing.T) {
	t.Parallel()
	repos := []passRepo{{key: "/d"}, {key: "/a"}, {key: "/c"}}
	keys := func(rs []passRepo) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.key)
		}
		return out
	}
	for last, want := range map[string][]string{
		"": {"/a", "/c", "/d"}, "/a": {"/c", "/d", "/a"}, "/b": {"/c", "/d", "/a"}, "/d": {"/a", "/c", "/d"},
		"/z": {"/a", "/c", "/d"},
	} {
		pr := &PassRotation{last: last}
		if got := keys(pr.order(repos)); !slices.Equal(got, want) {
			t.Errorf("after %q: %v, want %v", last, got, want)
		}
	}
	if got := keys((*PassRotation)(nil).order(repos)); !slices.Equal(got, []string{"/d", "/a", "/c"}) {
		t.Errorf("no rotation: %v", got)
	}
}

// TestReadLocksBefore_OnlyAMissingDirIsNoLock (#2414 fix round 1): no
// worktrees dir means no lock to judge; one that cannot be read is an
// error, so the repository is not evaluated.
func TestReadLocksBefore_OnlyAMissingDirIsNoLock(t *testing.T) {
	t.Parallel()
	common := t.TempDir()
	if got, err := readLocksBefore(common); err != nil || len(got) != 0 {
		t.Fatalf("missing: %v, %v", got, err)
	}
	base := filepath.Join(common, "worktrees")
	if err := os.Mkdir(base, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o755) })
	if _, err := os.ReadDir(base); err == nil {
		t.Skip("an unreadable dir reads here (running as root?)")
	}
	if _, err := readLocksBefore(common); err == nil {
		t.Fatal("an unreadable worktrees dir read as no lock")
	}
}

// TestApply_EvaluatedRepositoryMustBeTheLockedOne (#2414 fix round 1):
// a folder that resolves as before the lock wait but leads to another
// repository after it (its directory swapped for another repository's
// worktree) fails closed, nothing removed.
func TestApply_EvaluatedRepositoryMustBeTheLockedOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	mine := f.pushedWork("wt-a", "feat/a")
	f.record(mine, "feat/a")
	other := f.otherRepo("other")
	theirs := f.pushedWorkIn(other, "wt-b", "feat/b")
	aside := filepath.Join(f.base, "aside")
	d := f.deps()
	d.Lock = func(context.Context, string) (func(), error) {
		if err := os.Rename(f.repo, aside); err != nil {
			t.Error(err)
		}
		if err := os.Rename(theirs, f.repo); err != nil {
			t.Error(err)
		}
		return func() {}, nil
	}
	_, err := Apply(context.Background(), d, Request{SessionID: testSession, WorkbenchID: testWorkbench}, nil)
	if !errors.Is(err, errRepositoryMoved) {
		t.Fatalf("err %v", err)
	}
	if !exists(mine) || !exists(f.repo) {
		t.Fatal("removed something in the swapped repository")
	}
	if out := gitIn(t, other, "for-each-ref", "--format=%(refname)", "refs/heads/feat/b"); out == "" {
		t.Fatal("the other repository's branch went")
	}
}

// TestSweep_MovedFolderOfSeveralIsSkippedWithANote (#2414 item 6, fix
// round 1): in a sweep of several folders, one that moved while the apply
// waited for the locks is left out with a note, the rest evaluated.
func TestSweep_MovedFolderOfSeveralIsSkippedWithANote(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, third := f.otherRepo("other"), f.otherRepo("third")
	link := filepath.Join(f.base, "link")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	f.store.bench = []string{f.repo, link}
	mine := f.pushedWork("wt-a", "feat/a")
	var once sync.Once
	d := f.deps()
	d.Lock = func(context.Context, string) (func(), error) {
		once.Do(func() {
			if err := os.Remove(link); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(third, link); err != nil {
				t.Error(err)
			}
		})
		return func() {}, nil
	}
	res, err := Apply(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench},
		[]string{"worktree:" + mine})
	if err != nil {
		t.Fatalf("the whole sweep failed: %v", err)
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "the folder moved while waiting") }) {
		t.Fatalf("notes %q", res.Notes)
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

// TestSweep_FolderSwappedForAnotherSweptRepositorysWorktreeIsSkipped
// (#2414 fix round 2): in a sweep of two folders over two repositories, a
// folder whose directory became a worktree of the other repository during
// the lock wait leads to a locked repository — just not its own. It is
// skipped with a note, so a selection of its keys never reaches the other
// repository's branches.
func TestSweep_FolderSwappedForAnotherSweptRepositorysWorktreeIsSkipped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other := f.otherRepo("other")
	theirs := f.pushedWorkIn(other, "wt-b", "feat/b")
	gitIn(t, other, "branch", "feat/x", "main") // removable in a sweep
	gitIn(t, f.repo, "branch", "feat/x", "main")
	f.store.bench = []string{f.repo, other}
	aside := filepath.Join(f.base, "aside")
	var once sync.Once
	d := f.deps()
	d.Lock = func(context.Context, string) (func(), error) {
		once.Do(func() {
			if err := os.Rename(f.repo, aside); err != nil {
				t.Error(err)
			}
			if err := os.Rename(theirs, f.repo); err != nil {
				t.Error(err)
			}
		})
		return func() {}, nil
	}
	key := "branch:" + f.repo + ":feat/x" // the first folder's, from its earlier plan
	res, err := Apply(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench}, []string{key})
	if err != nil {
		t.Fatal(err)
	}
	if out := gitIn(t, other, "for-each-ref", "--format=%(refname)", "refs/heads/feat/x"); out == "" {
		t.Fatal("the other repository's branch went through the first folder's key")
	}
	// Since fix round 5 the replaced directory is caught right after the
	// locks (was replaced while waiting), before its repository is read.
	if !slices.ContainsFunc(res.Notes, func(n string) bool {
		return strings.Contains(n, f.repo+": ") && strings.Contains(n, "not cleaned up")
	}) {
		t.Fatalf("notes %q", res.Notes)
	}
}

// TestRepoPass_PendingRecordedBeforeTheLastLiveCheck (#2414 fix round 2):
// the entry is on disk before the final live check, and nothing but the
// unlock stands between that check and `git worktree remove`.
func TestRepoPass_PendingRecordedBeforeTheLastLiveCheck(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	a.mergedClaudeWork("agent-1", "worktree-agent-1")
	var mu sync.Mutex
	var events []string
	a.liveFn = func() (map[int64]bool, error) {
		_, err := os.Lstat(a.pendingPath())
		mu.Lock()
		defer mu.Unlock()
		events = append(events, fmt.Sprintf("live pending=%v", err == nil))
		return map[int64]bool{}, nil
	}
	a.git = &hookGit{after: func(args []string) {
		if len(args) >= 2 && args[0] == "worktree" && args[1] == "remove" {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, "remove")
		}
	}}

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	i := slices.Index(events, "remove")
	if i < 1 || events[i-1] != "live pending=true" {
		t.Fatalf("events %v: the last live check before the removal must already see the entry", events)
	}
}

// hookGit is the real git calling after once each run returned.
type hookGit struct {
	SystemGit
	after func(args []string)
}

func (g *hookGit) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	out, code, err := g.SystemGit.RunGit(ctx, dir, bin, args...)
	g.after(args)
	return out, code, err
}

// TestRepoPass_UnrecordablePendingKeepsTheWorktree (#2414 fix round 2):
// a pending file that is there but cannot be read (here: over its bound)
// is never overwritten, and the worktree whose branch could not be
// recorded stays this pass; entries that would not fit are refused.
func TestRepoPass_UnrecordablePendingKeepsTheWorktree(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	if err := os.MkdirAll(filepath.Dir(a.pendingPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	big := []byte(strings.Repeat("x", pendingFileMax+1))
	if err := os.WriteFile(a.pendingPath(), big, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := a.run(time.Now())
	if err != nil || res.RepoChanged != 0 || res.RepoFailed != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !exists(root) || !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") {
		t.Fatal("removed a worktree whose branch could not be recorded")
	}
	if body, _ := os.ReadFile(a.pendingPath()); len(body) != len(big) {
		t.Fatal("the unreadable pending file was overwritten")
	}

	var many []pendingEntry
	for i := range 300 {
		many = append(many, pendingEntry{Branch: fmt.Sprintf("b%d", i), Tip: strings.Repeat("a", 40),
			Root: "/" + strings.Repeat("r", 1024)})
	}
	path := filepath.Join(t.TempDir(), "p")
	if err := writePending(path, many); !errors.Is(err, errPendingTooLarge) {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an oversized list was written")
	}
}

// TestPending_UnicodeWhitespaceNameIsNotMissing (#2414 fix round 2,
// #2484 case 2): a pending branch whose name holds a non-breaking space is
// read by its exact ref, never reported gone, and the merge check reads it
// byte for byte too: merged with a commit of its own, it goes and its entry
// settles.
func TestPending_UnicodeWhitespaceNameIsNotMissing(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	name := "agent\u00a0one"
	root := a.mergedClaudeWork("agent-1", name)
	a.setPending(a.entryOf(root, name))
	a.removeWorktreeByHand(root)
	refs, err := readBranches(context.Background(), systemGitCmd(t), a.repo)
	if err != nil || !slices.ContainsFunc(refs, func(r branchRef) bool { return r.Name == name }) {
		t.Fatalf("listing %v, %v", refs, err)
	}

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if a.branchExists(name) {
		t.Fatal("the branch stayed")
	}
	if got := a.pendingNames(); len(got) != 0 {
		t.Fatalf("pending %q, want the entry settled", got)
	}
}

// TestLiveClear_FreshLookupErrorRefusesTheRemoval (#2414 fix round 2): a
// scoped owner lookup that fails is errLiveUnreadable: the tree stays and
// the repository's pass is a failure.
func TestLiveClear_FreshLookupErrorRefusesTheRemoval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.ownersOfErr = errors.New("database is locked")
	a := &applier{deps: f.deps(), req: Request{passOwners: &passOwners{},
		liveNow: func(context.Context) ([]int64, error) { return []int64{42}, nil }}}
	if err := a.liveClear(context.Background(), "/r/a"); !errors.Is(err, errLiveUnreadable) {
		t.Fatalf("err %v", err)
	}

	p := newRepoPassFixture(t)
	root := p.mergedClaudeWork("agent-1", "worktree-agent-1")
	p.live = map[int64]bool{31: true}
	p.store.activity = []SessionActivity{{ID: 31, WorkbenchID: 99, AgentCwd: filepath.Join(p.base, "elsewhere")}}
	p.store.ownersOfErr = errors.New("database is locked")
	if res, err := p.run(time.Now()); err != nil || res.RepoChanged != 0 || res.RepoFailed != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !exists(root) || !p.branchExists("worktree-agent-1") {
		t.Fatal("removed a tree whose owners could not be read")
	}
}

// systemGitCmd is the real git as the fixture locates it.
func systemGitCmd(t *testing.T) gitCmd {
	t.Helper()
	bin, ok := gitbin.Locate()
	if !ok {
		t.Skip("git is not available")
	}
	return gitCmd{run: SystemGit{}, bin: bin}
}

// TestApply_CommonDirReplacedAtTheSamePathFailsClosed (#2414 fix round
// 3): the main checkout renamed aside and another repository's main
// checkout moved to its path during the lock wait — the same folder path,
// the same common dir path, another directory: the apply fails closed.
func TestApply_CommonDirReplacedAtTheSamePathFailsClosed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	mine := f.pushedWork("wt-a", "feat/a")
	f.record(mine, "feat/a")
	other := f.otherRepo("other")
	gitIn(t, other, "branch", "feat/a", "main")
	d := f.deps()
	d.Lock = func(context.Context, string) (func(), error) {
		if err := os.Rename(f.repo, filepath.Join(f.base, "aside")); err != nil {
			t.Error(err)
		}
		if err := os.Rename(other, f.repo); err != nil {
			t.Error(err)
		}
		return func() {}, nil
	}
	_, err := Apply(context.Background(), d, Request{SessionID: testSession, WorkbenchID: testWorkbench}, nil)
	if !errors.Is(err, errRepositoryMoved) || !strings.Contains(err.Error(), "not the directory locked") {
		t.Fatalf("err %v", err)
	}
	if !exists(mine) || gitIn(t, f.repo, "for-each-ref", "--format=%(refname)", "refs/heads/feat/a") == "" {
		t.Fatal("removed something after the repository was swapped")
	}
}

// TestRepoPass_PendingRecordTakenBackWhenKeptBeforeTheRemove (#2414 fix
// round 3): a worktree kept by the final live check (here: its owners
// could not be read) never reached `git worktree remove`, so its entry is
// taken back; one whose removal ran and failed keeps its entry.
func TestRepoPass_PendingRecordTakenBackWhenKeptBeforeTheRemove(t *testing.T) {
	t.Parallel()
	t.Run("kept before the remove", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
		a.live = map[int64]bool{31: true}
		a.store.activity = []SessionActivity{{ID: 31, WorkbenchID: 99, AgentCwd: filepath.Join(a.base, "elsewhere")}}
		a.store.ownersOfErr = errors.New("database is locked")
		if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if !exists(root) {
			t.Fatal("the tree went")
		}
		if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the entry of a tree kept before its removal stays: %v", a.pendingNames())
		}
	})
	t.Run("the remove failed", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
		a.git = &removeFails{}
		if _, err := a.run(time.Now()); err != nil {
			t.Fatal(err)
		}
		if !exists(root) || !slices.Equal(a.pendingNames(), []string{"worktree-agent-1"}) {
			t.Fatalf("exists %v, pending %v: a removal that ran keeps its entry", exists(root), a.pendingNames())
		}
	})
}

// removeFails is the real git whose `git worktree remove` fails without a
// refusal of git's (it could not run).
type removeFails struct{ SystemGit }

func (g *removeFails) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	if len(args) >= 2 && args[0] == "worktree" && args[1] == "remove" {
		return nil, -1, errors.New("git could not run")
	}
	return g.SystemGit.RunGit(ctx, dir, bin, args...)
}

// TestPending_BranchShadowedByATagIsStillFound (#2414 fix round 3): a tag
// of the same name never makes the pending branch read as gone: it is
// listed by its full ref and replayed.
func TestPending_BranchShadowedByATagIsStillFound(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "foo")
	a.setPending(a.entryOf(root, "foo"))
	a.removeWorktreeByHand(root)
	gitIn(t, a.repo, "tag", "foo", "main")

	if _, err := a.run(time.Now()); err != nil {
		t.Fatal(err)
	}
	refs, err := readBranches(context.Background(), systemGitCmd(t), a.repo)
	if err != nil || slices.ContainsFunc(refs, func(r branchRef) bool { return r.Name == "heads/foo" }) {
		t.Fatalf("listing %v, %v", refs, err)
	}
	if gitIn(t, a.repo, "for-each-ref", "--format=%(refname)", "refs/heads/foo") != "" || len(a.pendingNames()) != 0 {
		t.Fatalf("refs/heads/foo stayed or its entry did (%v)", a.pendingNames())
	}
	if gitIn(t, a.repo, "for-each-ref", "--format=%(refname)", "refs/tags/foo") == "" {
		t.Fatal("the tag went")
	}
}

// TestExactTip_MissingIsNotUnreadable (#2414 fix round 3): no such ref is
// "not found"; a ref there whose tip is no commit is an error, and its
// pending entry stays.
func TestExactTip_MissingIsNotUnreadable(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	r := &repoState{git: systemGitCmd(t), folder: a.repo, commonDir: filepath.Join(a.repo, ".git")}
	main := gitIn(t, a.repo, "rev-parse", "main")
	if tip, found, err := r.exactTip(context.Background(), "main"); err != nil || !found || tip != main {
		t.Fatalf("main: %q %v %v", tip, found, err)
	}
	if _, found, err := r.exactTip(context.Background(), "none"); err != nil || found {
		t.Fatalf("none: %v %v", found, err)
	}
	blob := gitIn(t, a.repo, "rev-parse", "main:README.md")
	// git refuses a branch to a blob; the ref file written by hand.
	writeFile(t, filepath.Join(a.repo, ".git", "refs", "heads", "blobby"), blob+"\n")
	if _, _, err := r.exactTip(context.Background(), "blobby"); err == nil {
		t.Fatal("a ref to a blob read as a tip")
	}
	a.setPending(pendingEntry{Branch: "blobby", Tip: blob, Root: filepath.Join(a.repo, ".claude", "worktrees", "gone")})
	if _, err := a.run(time.Now()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.pendingNames(), []string{"blobby"}) || !a.branchExists("blobby") {
		t.Fatalf("pending %v: an unreadable tip settled the entry", a.pendingNames())
	}
}

// commonDirAt is the real git that reports bogus as the common dir of
// folder: a repository whose common dir cannot be stat'ed.
type commonDirAt struct {
	SystemGit
	folder, bogus string
}

func (g *commonDirAt) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	if dir == g.folder && slices.Contains(args, "--git-common-dir") {
		return []byte(g.bogus + "\n"), 0, nil
	}
	return g.SystemGit.RunGit(ctx, dir, bin, args...)
}

// TestLockRepositories_UnstatableCommonDirIsUnreadable (#2414 fix round
// 4): a key whose directory cannot be stat'ed is never locked or judged:
// its folder is left out with a note (a sweep of several folders) or the
// apply fails; and a key with no recorded identity never passes.
func TestLockRepositories_UnstatableCommonDirIsUnreadable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other := f.otherRepo("other")
	d := f.deps()
	d.Git = &commonDirAt{folder: other, bogus: filepath.Join(f.base, "gone", ".git")}
	var took []string
	d.Lock = func(_ context.Context, k string) (func(), error) { took = append(took, k); return func() {}, nil }

	sweep := Request{Sweep: true, scope: &repoScope{bench: []string{f.repo, other}}}
	if _, err := lockRepositories(context.Background(), d, sweep); err != nil {
		t.Fatal(err)
	}
	if note, ok := sweep.scope.unlocked[other]; !ok || !strings.Contains(note, "could not be read") {
		t.Fatalf("unlocked %v", sweep.scope.unlocked)
	}
	if !slices.Equal(took, []string{filepath.Join(f.repo, ".git")}) {
		t.Fatalf("locked %v", took)
	}
	if sweep.scope.sameKeyDir(filepath.Join(f.base, "gone", ".git")) {
		t.Fatal("a key with no recorded identity passed")
	}
	one := Request{Sweep: true, scope: &repoScope{bench: []string{other}}}
	if _, err := lockRepositories(context.Background(), d, one); err == nil {
		t.Fatal("a one-folder apply went on with an unreadable repository")
	}
}

// TestRepoPass_CheckoutReplacedAfterDiscoveryDeletesNothing (#2414 fix
// round 4): the main checkout replaced by another repository at the same
// path between discovery and a hold of the lock — the pending replay's or
// a later batch's — makes the pass touch nothing there.
func TestRepoPass_CheckoutReplacedAfterDiscoveryDeletesNothing(t *testing.T) {
	t.Parallel()
	for _, at := range []int{1, 2} {
		t.Run(fmt.Sprintf("at hold %d", at), func(t *testing.T) {
			t.Parallel()
			a := newRepoPassFixture(t)
			a.mergedClaudeWork("agent-1", "worktree-agent-1")
			// The replacement: a merged branch with a commit of its own and
			// no worktree, named by a pending entry under the same key.
			other := a.otherRepo("other")
			wt := filepath.Join(a.base, "wt-x")
			gitIn(t, other, "worktree", "add", "-q", "-b", "feat/x", wt, "main")
			a.commit(wt, "x.txt", "x\n")
			gitIn(t, wt, "push", "-q", "origin", "feat/x")
			gitIn(t, other, "merge", "-q", "--no-ff", "-m", "merge", "feat/x")
			gitIn(t, other, "push", "-q", "origin", "main")
			gitIn(t, other, "worktree", "remove", wt)
			tip := gitIn(t, other, "rev-parse", "refs/heads/feat/x")
			a.setPending(pendingEntry{Branch: "feat/x", Tip: tip, Root: wt})
			// A registered worktree of the replacement with an unlock marker:
			// no hold may restore it there.
			wy := filepath.Join(a.base, "wt-y")
			gitIn(t, other, "worktree", "add", "-q", "-b", "feat/y", wy, "main")
			writeFile(t, filepath.Join(adminOf(t, wy), unlockMarker), planReason)
			g := &dirLog{}
			a.git = g
			swapped := -1
			a.onTryLock = func(n int) {
				if n != at {
					return
				}
				if err := os.Rename(a.repo, filepath.Join(a.base, "aside")); err != nil {
					t.Error(err)
				}
				if err := os.Rename(other, a.repo); err != nil {
					t.Error(err)
				}
				swapped = len(g.list())
			}

			res, _ := a.run(time.Now())
			if swapped < 0 || res.RepoChanged != 0 {
				t.Fatalf("res %+v, swapped at %d", res, swapped)
			}
			if gitIn(t, a.repo, "for-each-ref", "--format=%(refname)", "refs/heads/feat/x") == "" {
				t.Fatal("the replacement's branch went")
			}
			for _, op := range g.list()[swapped:] {
				if strings.Contains(op, "update-ref") || strings.Contains(op, "worktree remove") ||
					strings.Contains(op, "worktree lock") {
					t.Fatalf("wrote in the replacement: %s", op)
				}
			}
			admin := filepath.Join(a.repo, ".git", "worktrees", "wt-y")
			if !exists(filepath.Join(admin, unlockMarker)) || exists(filepath.Join(admin, lockFile)) {
				t.Fatal("the replacement's unlock marker was restored")
			}
		})
	}
}

// TestApply_ReplacedRepositoryIsNotRestored (#2414 fix round 4): the
// identity check runs before the restore of interrupted unlocks, so a
// repository swapped in during the wait gets no relock from its markers.
func TestApply_ReplacedRepositoryIsNotRestored(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	mine := f.pushedWork("wt-a", "feat/a")
	f.record(mine, "feat/a")
	other := f.otherRepo("other")
	theirs := f.pushedWorkIn(other, "wt-b", "feat/b")
	writeFile(t, filepath.Join(adminOf(t, theirs), unlockMarker), planReason)
	d := f.deps()
	d.Lock = func(context.Context, string) (func(), error) {
		if err := os.Rename(f.repo, filepath.Join(f.base, "aside")); err != nil {
			t.Error(err)
		}
		if err := os.Rename(other, f.repo); err != nil {
			t.Error(err)
		}
		return func() {}, nil
	}
	_, err := Apply(context.Background(), d, Request{SessionID: testSession, WorkbenchID: testWorkbench}, nil)
	if !errors.Is(err, errRepositoryMoved) {
		t.Fatalf("err %v", err)
	}
	admin := filepath.Join(f.repo, ".git", "worktrees", "wt-b")
	if !exists(filepath.Join(admin, unlockMarker)) || exists(filepath.Join(admin, lockFile)) {
		t.Fatal("the replacement's marker was restored")
	}
}

// TestPending_UnconfirmedAbsenceKeepsTheEntry (#2414 fix rounds 4–5):
// absence is git's word twice over (show-ref exits 1, for-each-ref lists
// no such ref). A show-ref that fails (exit 128), or a for-each-ref that
// does, says nothing: the entry stays. A loose ref git itself ignores as
// broken is absent to git, yet its file is there (#2484 case 3): the entry
// stays too, the file is left alone.
func TestPending_UnconfirmedAbsenceKeepsTheEntry(t *testing.T) {
	t.Parallel()
	t.Run("malformed loose ref", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		writeFile(t, filepath.Join(a.repo, ".git", "refs", "heads", "broken"), "garbage\n")
		a.setPending(pendingEntry{Branch: "broken", Tip: strings.Repeat("a", 40), Root: filepath.Join(a.base, "gone")})
		if _, err := a.run(time.Now()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(a.pendingNames(), []string{"broken"}) || !exists(filepath.Join(a.repo, ".git", "refs", "heads", "broken")) {
			t.Fatalf("pending %v", a.pendingNames())
		}
	})
	t.Run("for-each-ref fails", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		a.setPending(pendingEntry{Branch: "gone-branch", Tip: strings.Repeat("a", 40), Root: filepath.Join(a.base, "gone")})
		a.git = &failExactListing{}
		if _, err := a.run(time.Now()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(a.pendingNames(), []string{"gone-branch"}) {
			t.Fatalf("pending %v", a.pendingNames())
		}
	})
	t.Run("show-ref fails", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
		a.setPending(a.entryOf(root, "worktree-agent-1"))
		a.removeWorktreeByHand(root)
		a.git = failGitOn("show-ref")
		if _, err := a.run(time.Now()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(a.pendingNames(), []string{"worktree-agent-1"}) || !a.branchExists("worktree-agent-1") {
			t.Fatalf("pending %v", a.pendingNames())
		}
	})
}

// failExactListing is the real git whose `for-each-ref` of one exact
// branch ref fails (the absence check), every other run as usual.
type failExactListing struct{ SystemGit }

func (g *failExactListing) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	if len(args) == 3 && args[0] == "for-each-ref" && strings.HasPrefix(args[2], "refs/heads/") {
		return nil, 128, &GitError{Args: args, Code: 128, Stderr: "fatal: injected failure"}
	}
	return g.SystemGit.RunGit(ctx, dir, bin, args...)
}

// TestPending_NamespaceReuseAndCrashSettle (#2414 fix round 5): an entry
// whose branch is gone settles even when the ref namespace was reused — a
// branch under it (topic → topic/next) or the reverse — and after a crash
// right after its delete; no entry is stuck, so the file cannot grow until
// it refuses every removal.
func TestPending_NamespaceReuseAndCrashSettle(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ recorded, after string }{
		"topic then topic/next":  {"topic", "topic/next"},
		"topic/next then topic":  {"topic/next", "topic"},
		"crash after the delete": {"topic", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newRepoPassFixture(t)
			gitIn(t, a.repo, "branch", c.recorded, "main")
			a.setPending(pendingEntry{Branch: c.recorded, Tip: gitIn(t, a.repo, "rev-parse", "main"),
				Root: filepath.Join(a.base, "gone")})
			gitIn(t, a.repo, "branch", "-D", c.recorded)
			if c.after != "" {
				gitIn(t, a.repo, "branch", c.after, "main")
			}
			if _, err := a.run(time.Now()); err != nil {
				t.Fatal(err)
			}
			if got := a.pendingNames(); len(got) != 0 {
				t.Fatalf("pending %v: a gone branch's entry is stuck", got)
			}
			if c.after != "" && !a.branchExists(c.after) {
				t.Fatalf("%s went", c.after)
			}
		})
	}
}

// TestSweep_ReplacedRepositoryOfSeveralIsNeverRead (#2414 fix round 5): in
// a sweep of two folders, the repository of one replaced at its path
// during the wait is left out with a note before anything reads it; the
// other folder is evaluated.
func TestSweep_ReplacedRepositoryOfSeveralIsNeverRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, third := f.otherRepo("other"), f.otherRepo("third")
	f.store.bench = []string{f.repo, other}
	g := &dirLog{}
	f.git = g
	swapped := -1
	var once sync.Once
	d := f.deps()
	d.Lock = func(context.Context, string) (func(), error) {
		once.Do(func() {
			if err := os.Rename(other, filepath.Join(f.base, "other-aside")); err != nil {
				t.Error(err)
			}
			if err := os.Rename(third, other); err != nil {
				t.Error(err)
			}
			swapped = len(g.list())
		})
		return func() {}, nil
	}
	res, err := Apply(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench}, []string{"worktree:/none"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "was replaced while waiting") }) {
		t.Fatalf("notes %q", res.Notes)
	}
	for _, op := range g.list()[swapped:] {
		if strings.HasPrefix(op, other+":") {
			t.Fatalf("read the replacement: %s", op)
		}
	}
}

// TestPending_TipReadCutByTheBudgetIsTheStop (#2414 fix round 5): a
// pending branch whose exact read fails because the pass's ctx ran out is
// marked as the stop, so the repository's pass does not count it as a
// failure.
func TestPending_TipReadCutByTheBudgetIsTheStop(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	gitIn(t, a.repo, "branch", "topic", "main")
	e := pendingEntry{Branch: "topic", Tip: gitIn(t, a.repo, "rev-parse", "main"), Root: filepath.Join(a.base, "gone"),
		Repo: a.repoID()}
	r := Request{Sweep: true, WorkbenchID: testWorkbench, repoPass: true, folder: a.repo, allOwners: true,
		onlyRoots: map[string]bool{}, pendingBranches: map[string]pendingEntry{e.Branch: e}}
	b, err := newBuilder(context.Background(), a.deps(), r)
	if err != nil {
		t.Fatal(err)
	}
	b.checkedOutIn, b.checkedOutStaying = map[string]string{}, map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	items := b.branchItems(ctx, nil)
	if len(items) != 1 || items[0].Reason != ReasonCheckFailed || !items[0].stopped || passFailure(items) != "" {
		t.Fatalf("items %+v, failure %q", items, passFailure(items))
	}
}
