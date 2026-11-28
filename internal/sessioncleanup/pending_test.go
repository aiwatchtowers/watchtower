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
	"testing"
	"time"
)

// pendingPath is the fixture repository's pending-branches file.
func (a *autoFixture) pendingPath() string {
	a.t.Helper()
	return AutoDeps{StateDir: a.stateDir}.pendingFile(filepath.Join(a.repo, ".git"))
}

// pendingNames are the names the fixture repository's pending file holds
// (none when it is missing).
func (a *autoFixture) pendingNames() []string {
	a.t.Helper()
	names, err := readPending(a.pendingPath())
	if err != nil {
		a.t.Fatal(err)
	}
	return names
}

// setPending writes the fixture repository's pending file as an earlier
// pass would have.
func (a *autoFixture) setPending(names ...string) {
	a.t.Helper()
	if err := writePending(a.pendingPath(), names); err != nil {
		a.t.Fatal(err)
	}
}

// removeWorktreeByHand removes root's worktree, keeping its branch: what a
// pass stopped right after the removal leaves.
func (a *autoFixture) removeWorktreeByHand(root string) {
	a.t.Helper()
	gitIn(a.t, a.repo, "worktree", "remove", root)
}

// TestProj18_RepositoryPassFinishesAPendingBranch (#2414 item 1): a pass
// stopped between a worktree's removal and its branch's leaves the branch
// pending in Watchtower's own state (never in the repository); the next
// pass deletes it — merged, no worktree, a commit of its own — and the name
// leaves the file.
func TestProj18_RepositoryPassFinishesAPendingBranch(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.git = &cancelAfterRemove{cancel: cancel}
	a.ctx = ctx

	if _, err := a.run(time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if !a.gone(root) || !a.branchExists("worktree-agent-1") {
		t.Fatal("the stopped pass did not stop between the worktree and its branch")
	}
	if got := a.pendingNames(); !slices.Equal(got, []string{"worktree-agent-1"}) {
		t.Fatalf("pending %v", got)
	}
	if !strings.HasPrefix(a.pendingPath(), filepath.Join(a.stateDir, "cleanup", "pending-branches")+"/") {
		t.Fatalf("pending file at %s", a.pendingPath())
	}
	if out := gitIn(t, a.repo, "status", "--porcelain", "--ignored"); out != "" {
		t.Fatalf("the pass wrote into the repository: %q", out)
	}

	a.git, a.ctx = nil, nil
	res, err := a.run(time.Now())
	if err != nil || res.RepoChanged != 1 || res.RepoFailed != 0 || a.branchExists("worktree-agent-1") {
		t.Fatalf("next pass: res %+v, err %v, branch left %v", res, err, a.branchExists("worktree-agent-1"))
	}
	if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the settled name's file stays: %v", err)
	}
}

// TestProj18_PendingBranchWithNewWorkStays (#2414 item 1): a pending
// branch is deleted only under the sweep's branch rules with own-commit
// evidence: one that got new work since, or one cut again under that name
// from main with no commit of its own, stays; either is a verdict, so the
// name leaves the file.
func TestProj18_PendingBranchWithNewWorkStays(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(a *autoFixture, branch string){
		"new work": func(a *autoFixture, branch string) {
			gitIn(a.t, a.repo, "switch", "-q", branch)
			a.commit(a.repo, "more.txt", "more work\n")
			gitIn(a.t, a.repo, "switch", "-q", "main")
		},
		"cut again": func(a *autoFixture, branch string) {
			gitIn(a.t, a.repo, "branch", "-D", branch)
			gitIn(a.t, a.repo, "branch", branch, "main")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newRepoPassFixture(t)
			root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
			a.removeWorktreeByHand(root)
			change(a, "worktree-agent-1")
			tip := gitIn(t, a.repo, "rev-parse", "refs/heads/worktree-agent-1")
			a.setPending("worktree-agent-1")

			if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 {
				t.Fatalf("res %+v, err %v", res, err)
			}
			if !a.branchExists("worktree-agent-1") || gitIn(t, a.repo, "rev-parse", "refs/heads/worktree-agent-1") != tip {
				t.Fatal("the pending branch went or moved")
			}
			if got := a.pendingNames(); len(got) != 0 {
				t.Fatalf("pending %v, want the name dropped once kept for its work", got)
			}
		})
	}
}

// TestProj18_PendingBranchWithItsWorktreeStays (#2414 failure modes: a
// crash between the name's write and the worktree's removal): the next
// pass finds the branch still checked out in its worktree and keeps both,
// and the name, while the worktree is no candidate; once the worktree goes
// in a batch, its branch goes with it and the name leaves the file.
func TestProj18_PendingBranchWithItsWorktreeStays(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	ageWorktree(t, root, a.clock()) // active as the pass sees it: no candidate
	a.setPending("worktree-agent-1")

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !exists(root) || !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") {
		t.Fatal("the pending branch's worktree or branch went")
	}
	if got := a.pendingNames(); !slices.Equal(got, []string{"worktree-agent-1"}) {
		t.Fatalf("pending %v, want the name kept until its worktree settles", got)
	}

	ageWorktree(t, root, time.Now())
	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 {
		t.Fatalf("idle: res %+v, err %v", res, err)
	}
	if !a.gone(root) || a.branchExists("worktree-agent-1") || len(a.pendingNames()) != 0 {
		t.Fatalf("idle: worktree gone %v, branch left %v, pending %v",
			a.gone(root), a.branchExists("worktree-agent-1"), a.pendingNames())
	}
}

// TestRepoPass_UnreadablePendingFileIsIgnored (#2414 failure modes): a
// pending file that holds garbage, or that is no regular file, is logged
// once and ignored: its branches stay (as before the file existed) and the
// pass is no failure.
func TestRepoPass_UnreadablePendingFileIsIgnored(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(path string) error{
		"garbage": func(path string) error {
			return os.WriteFile(path, []byte("worktree-agent-1\n\x00\xff not a name\n"), 0o600)
		},
		"a directory": func(path string) error { return os.Mkdir(path, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newRepoPassFixture(t)
			root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
			a.removeWorktreeByHand(root)
			if err := os.MkdirAll(filepath.Dir(a.pendingPath()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := plant(a.pendingPath()); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var lines []string
			a.logf = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				lines = append(lines, fmt.Sprintf(format, args...))
			}

			if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || res.RepoFailed != 0 {
				t.Fatalf("res %+v, err %v", res, err)
			}
			if !a.branchExists("worktree-agent-1") {
				t.Fatal("a branch named only by an unreadable file went")
			}
			if len(lines) != 1 || !strings.Contains(lines[0], "pending branches are ignored") {
				t.Fatalf("log %q", lines)
			}
		})
	}
}

// TestPending_FileRoundTrip: the file is one name per line, written whole
// (no temp file left), read back as written, and removed when empty; the
// path is the full sha256 of the common dir under cleanup/pending-branches.
func TestPending_FileRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := AutoDeps{StateDir: dir}.pendingFile("/r/.git")
	if base := filepath.Base(path); len(base) != 64 || filepath.Dir(path) != filepath.Join(dir, "cleanup", "pending-branches") {
		t.Fatalf("path %s", path)
	}
	if got := (AutoDeps{}).pendingFile("/r/.git"); got != "" {
		t.Fatalf("no state dir: %q", got)
	}
	if err := writePending(path, []string{"feat/a", "worktree-agent-1"}); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(path); string(body) != "feat/a\nworktree-agent-1\n" {
		t.Fatalf("body %q", body)
	}
	if tmp, _ := filepath.Glob(path + ".tmp-*"); len(tmp) != 0 {
		t.Fatalf("temp left: %v", tmp)
	}
	if got, err := readPending(path); err != nil || !slices.Equal(got, []string{"feat/a", "worktree-agent-1"}) {
		t.Fatalf("read %v, %v", got, err)
	}
	if err := writePending(path, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := readPending(path); err != nil || got != nil {
		t.Fatalf("after clearing: %v, %v", got, err)
	}
	for _, bad := range []string{"-x", "a..b", "a b", "a~1", "a:b", "x.lock", "a@{1}", "/a", "a/", "a\tb"} {
		if plausibleBranchName(bad) {
			t.Errorf("%q passed as a branch name", bad)
		}
	}
}

// TestPendingSettled: a verdict on the branch, or on its worktree that
// stayed, settles a name; a stop, a skip, a check that could not be made,
// a branch still checked out, or no item at all does not.
func TestPendingSettled(t *testing.T) {
	t.Parallel()
	br := func(reason string, done bool) Item {
		it := Item{Kind: KindBranch, Name: "b", Done: done, Action: ActionRemove}
		if reason != "" {
			it.Action, it.Reason = ActionKeep, reason
		}
		return it
	}
	wt := func(reason string, done bool) Item {
		it := Item{Kind: KindWorktree, Branch: "b", Done: done, Action: ActionRemove}
		if reason != "" {
			it.Action, it.Reason = ActionKeep, reason
		}
		return it
	}
	stopped := br(ReasonCheckFailed, false)
	stopped.stopped = true
	for name, c := range map[string]struct {
		items []Item
		want  bool
	}{
		"deleted":                 {[]Item{wt("", true), br("", true)}, true},
		"kept for its work":       {[]Item{br(ReasonUnpushedCommits, false)}, true},
		"gone":                    {[]Item{br(ReasonNotABranch, false)}, true},
		"worktree kept for work":  {[]Item{wt(ReasonUncommittedChanges, false), br(ReasonNotAttempted, false)}, true},
		"stopped after worktree":  {[]Item{wt("", true), br(ReasonNotAttempted, false)}, false},
		"worktree not attempted":  {[]Item{wt(ReasonNotAttempted, false), br(ReasonNotAttempted, false)}, false},
		"check failed":            {[]Item{br(ReasonCheckFailed, false)}, false},
		"stopped":                 {[]Item{stopped}, false},
		"still checked out":       {[]Item{br(ReasonCheckedOut, false)}, false},
		"not in this evaluation":  {nil, false},
		"worktree not selected":   {[]Item{wt(ReasonNotSelected, false)}, false},
		"worktree check failed":   {[]Item{wt(ReasonCheckFailed, false), br("", false)}, false},
		"worktree session in it":  {[]Item{wt(ReasonSessionInIt, false)}, true},
		"moved since the check":   {[]Item{br(ReasonMoved, false)}, true},
		"refused by git":          {[]Item{br(ReasonGitRefused, false)}, true},
		"no commit of its own":    {[]Item{br(ReasonCreatedUnknown, false)}, true},
		"the default branch":      {[]Item{br(ReasonDefaultBranch, false)}, true},
		"another worktree's name": {[]Item{{Kind: KindWorktree, Branch: "other", Action: ActionKeep, Reason: ReasonLocked}}, false},
	} {
		if got := pendingSettled("b", c.items); got != c.want {
			t.Errorf("%s: settled %v, want %v", name, got, c.want)
		}
	}
}
