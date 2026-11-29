package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// pendingEntries are the entries the fixture repository's pending file
// holds (none when it is missing).
func (a *autoFixture) pendingEntries() []pendingEntry {
	a.t.Helper()
	entries, skipped, err := readPending(a.pendingPath())
	if err != nil || skipped != 0 {
		a.t.Fatalf("pending file: %v, %d malformed", err, skipped)
	}
	return entries
}

// pendingNames are the branches of pendingEntries.
func (a *autoFixture) pendingNames() []string {
	a.t.Helper()
	var names []string
	for _, e := range a.pendingEntries() {
		names = append(names, e.Branch)
	}
	return names
}

// setPending writes the fixture repository's pending file as an earlier
// pass would have.
func (a *autoFixture) setPending(entries ...pendingEntry) {
	a.t.Helper()
	for i := range entries {
		if entries[i].Repo == [2]uint64{} {
			entries[i].Repo = a.repoID()
		}
	}
	if err := writePending(a.pendingPath(), entries); err != nil {
		a.t.Fatal(err)
	}
}

// entryOf is the entry a pass records for root's branch right now.
func (a *autoFixture) entryOf(root, branch string) pendingEntry {
	a.t.Helper()
	return pendingEntry{Branch: branch, Tip: gitIn(a.t, a.repo, "rev-parse", "refs/heads/"+branch), Root: root,
		Repo: a.repoID()}
}

// repoID is the identity of the fixture repository's common dir, as a
// pass records it in a pending entry.
func (a *autoFixture) repoID() [2]uint64 {
	a.t.Helper()
	id, err := repoIdentity(filepath.Join(a.repo, ".git"))
	if err != nil {
		a.t.Fatal(err)
	}
	return id
}

// removeWorktreeByHand removes root's worktree, keeping its branch: what a
// pass stopped right after the removal leaves.
func (a *autoFixture) removeWorktreeByHand(root string) {
	a.t.Helper()
	gitIn(a.t, a.repo, "worktree", "remove", root)
}

// TestProj18_RepositoryPassFinishesAPendingBranch (#2414 item 1): a pass
// stopped between a worktree's removal and its branch's leaves the branch
// pending in Watchtower's own state (never in the repository), recorded
// with its tip and worktree root; the next pass deletes it — its worktree
// gone, the same tip, merged, a commit of its own — and the entry goes.
func TestProj18_RepositoryPassFinishesAPendingBranch(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	want := a.entryOf(root, "worktree-agent-1")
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
	if got := a.pendingEntries(); !slices.Equal(got, []pendingEntry{want}) {
		t.Fatalf("pending %v, want %v", got, want)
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
		t.Fatalf("the settled entry's file stays: %v", err)
	}
}

// TestProj18_PendingBranchWithNewWorkStays (#2414 item 1, fix round 1): a
// pending branch is deleted only while its tip is the recorded one and the
// sweep's branch rules pass with own-commit evidence. New work (the tip
// moved), a branch cut again under that name, and a recorded branch with
// no commit of its own all stay; each is a verdict, so the entry goes.
func TestProj18_PendingBranchWithNewWorkStays(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(a *autoFixture, branch string){
		"tip moved": func(a *autoFixture, branch string) {
			// New work, itself merged and pushed: only the recorded tip
			// tells it from the branch whose worktree the pass removed.
			gitIn(a.t, a.repo, "switch", "-q", branch)
			a.commit(a.repo, "more.txt", "more work\n")
			gitIn(a.t, a.repo, "push", "-q", "origin", branch)
			gitIn(a.t, a.repo, "switch", "-q", "main")
			gitIn(a.t, a.repo, "merge", "-q", "--no-ff", "-m", "merge again", branch)
			gitIn(a.t, a.repo, "push", "-q", "origin", "main")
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
			a.setPending(a.entryOf(root, "worktree-agent-1"))
			a.removeWorktreeByHand(root)
			change(a, "worktree-agent-1")
			tip := gitIn(t, a.repo, "rev-parse", "refs/heads/worktree-agent-1")

			if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 {
				t.Fatalf("res %+v, err %v", res, err)
			}
			if !a.branchExists("worktree-agent-1") || gitIn(t, a.repo, "rev-parse", "refs/heads/worktree-agent-1") != tip {
				t.Fatal("the pending branch went or moved")
			}
			if got := a.pendingNames(); len(got) != 0 {
				t.Fatalf("pending %v, want the entry dropped", got)
			}
		})
	}
	t.Run("no commit of its own", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root := a.claudeWorktree("agent-1", "worktree-agent-1")
		a.setPending(a.entryOf(root, "worktree-agent-1"))
		a.removeWorktreeByHand(root)
		if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || !a.branchExists("worktree-agent-1") {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if got := a.pendingNames(); len(got) != 0 {
			t.Fatalf("pending %v", got)
		}
	})
}

// TestProj18_PendingBranchWithItsWorktreeStays (#2414 failure modes: a
// crash between the record and the worktree's removal): while the worktree
// the entry was recorded with is registered, or a surviving tree has the
// branch checked out, the branch and the entry stay; once the worktree
// goes in a batch, its branch goes with it and the entry leaves the file.
func TestProj18_PendingBranchWithItsWorktreeStays(t *testing.T) {
	t.Parallel()
	t.Run("its worktree registered", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
		a.setPending(a.entryOf(root, "worktree-agent-1"))
		// The tree survived the stop and moved off the branch: only its
		// registration keeps the branch.
		gitIn(t, root, "switch", "-q", "-c", "side")
		ageWorktree(t, root, a.clock()) // active as the pass sees it: no candidate

		if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || res.RepoFailed != 0 {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if !exists(root) || !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") {
			t.Fatal("the pending branch's worktree or branch went")
		}
		if got := a.pendingNames(); !slices.Equal(got, []string{"worktree-agent-1"}) {
			t.Fatalf("pending %v, want the entry kept until its worktree settles", got)
		}

		ageWorktree(t, root, time.Now())
		if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 || !a.gone(root) {
			t.Fatalf("idle: res %+v, err %v", res, err)
		}
		// The next pass finds the recorded worktree gone and finishes it.
		if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 {
			t.Fatalf("after: res %+v, err %v", res, err)
		}
		if a.branchExists("worktree-agent-1") || len(a.pendingNames()) != 0 {
			t.Fatalf("after: branch left %v, pending %v", a.branchExists("worktree-agent-1"), a.pendingNames())
		}
	})
	t.Run("a surviving tree switched to it", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
		a.setPending(a.entryOf(root, "worktree-agent-1"))
		a.removeWorktreeByHand(root)
		gitIn(t, a.repo, "switch", "-q", "worktree-agent-1") // after a restart, the main checkout took it

		if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || !a.branchExists("worktree-agent-1") {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if got := a.pendingNames(); !slices.Equal(got, []string{"worktree-agent-1"}) {
			t.Fatalf("pending %v, want it kept while the branch is checked out", got)
		}
	})
}

// TestRepoPass_UnreadablePendingFileIsIgnored (#2414 failure modes): a
// pending file that is no regular file is logged once and ignored: its
// branches stay (as before the file existed) and the pass is no failure.
func TestRepoPass_UnreadablePendingFileIsIgnored(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.removeWorktreeByHand(root)
	if err := os.MkdirAll(a.pendingPath(), 0o700); err != nil { // a directory in its place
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
}

// TestPending_MalformedLineIsSkipped (#2414 fix round 1): one malformed
// line is logged and dropped; the file's other entries are replayed.
func TestPending_MalformedLineIsSkipped(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	good := a.entryOf(root, "worktree-agent-1")
	a.removeWorktreeByHand(root)
	if err := os.MkdirAll(filepath.Dir(a.pendingPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "worktree-agent-2\n\x00\xff not an entry\n" + good.line() + "\n.hidden " + good.Tip + " x\n"
	if err := os.WriteFile(a.pendingPath(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lines []string
	a.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 || a.branchExists("worktree-agent-1") {
		t.Fatalf("res %+v, err %v: the well-formed entry was not replayed", res, err)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "3 malformed line(s)") }) {
		t.Fatalf("log %q", lines)
	}
	if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the malformed lines stay: %v", err)
	}
}

// TestPending_FileRoundTrip: one "<branch> <tip> <root>" line per branch
// (the last wins), written whole (no temp file left), read back as written
// — unusual valid names and roots with spaces and newlines included — and
// removed when empty; the path is the full sha256 of the common dir under
// cleanup/pending-branches.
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
	tip := strings.Repeat("ab", 20)
	entries := []pendingEntry{
		{Branch: "feat/ünïcode", Tip: tip, Root: "/r/.claude/worktrees/a b\nc", Repo: [2]uint64{1, 2}},
		{Branch: "a b@c", Tip: strings.Repeat("0", 64), Root: "/r/x", Repo: [2]uint64{0, 3}},
		{Branch: "release-1.2/x.y", Tip: tip, Root: "/r/y", Repo: [2]uint64{1<<63 + 5, 1<<64 - 1}},
		{Branch: "foo.lockx", Tip: tip, Root: "/r/z", Repo: [2]uint64{1, 2}},
	}
	if err := writePending(path, entries); err != nil {
		t.Fatal(err)
	}
	if tmp, _ := filepath.Glob(path + ".tmp-*"); len(tmp) != 0 {
		t.Fatalf("temp left: %v", tmp)
	}
	if got, skipped, err := readPending(path); err != nil || skipped != 0 || !slices.Equal(got, entries) {
		t.Fatalf("read %v, %d, %v", got, skipped, err)
	}
	moved := pendingEntry{Branch: "foo.lockx", Tip: strings.Repeat("cd", 20), Root: "/r/z", Repo: [2]uint64{1, 2}}
	if got := putPending(slices.Clone(entries), moved); len(got) != 4 || got[3] != moved {
		t.Fatalf("put %v", got)
	}
	if err := writePending(path, nil); err != nil {
		t.Fatal(err)
	}
	if got, _, err := readPending(path); err != nil || got != nil {
		t.Fatalf("after clearing: %v, %v", got, err)
	}
	for _, bad := range []string{"", "@", "-x", "a..b", "a b", "a~1", "a:b", "a^b", "a?b", "a*b", "a[b", `a\b`,
		"x.lock", "a.lock/b", ".hidden", "a/.b", "a@{1}", "/a", "a/", "a.", "a//b", "a\tb", "a\x7fb"} {
		if plausibleBranchName(bad) {
			t.Errorf("%q passed as a branch name", bad)
		}
	}
	for _, line := range []string{"b " + tip, "b " + tip + " " + "!!", "b xyz " + "L3I", "b " + tip + " cmVs"} {
		if _, ok := parsePendingLine(line); ok {
			t.Errorf("%q parsed as an entry", line)
		}
	}
}

// TestPendingSettled: a verdict on the branch, or on its worktree that
// stayed, settles an entry; a stop, a skip, a check that could not be made
// (the default branch unknown included), a branch still checked out, or no
// item at all does not.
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
		"default branch unknown":  {[]Item{br(ReasonDefaultBranchUnknown, false)}, false},
		"stopped":                 {[]Item{stopped}, false},
		"still checked out":       {[]Item{br(ReasonCheckedOut, false)}, false},
		"not in this evaluation":  {nil, false},
		"worktree not selected":   {[]Item{wt(ReasonNotSelected, false)}, false},
		"worktree check failed":   {[]Item{wt(ReasonCheckFailed, false), br("", false)}, false},
		"worktree session in it":  {[]Item{wt(ReasonSessionInIt, false)}, true},
		"moved since the record":  {[]Item{br(ReasonMoved, false)}, true},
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

// TestPendingEvidence_CouldNotTellIsNoVerdict (#2414 fix round 1): when
// git cannot say whether a pending branch is merged with a commit of its
// own, or the default branch is unknown, the rule errs (check_failed,
// which keeps the entry) instead of keeping it as a verdict.
func TestPendingEvidence_CouldNotTellIsNoVerdict(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	e := a.entryOf(root, "worktree-agent-1")
	a.removeWorktreeByHand(root)
	r := Request{Sweep: true, WorkbenchID: testWorkbench, repoPass: true, folder: a.repo, allOwners: true,
		onlyRoots: map[string]bool{}, pendingBranches: map[string]pendingEntry{e.Branch: e}}
	b, err := newBuilder(context.Background(), a.deps(), r)
	if err != nil {
		t.Fatal(err)
	}
	br := branchRef{Name: e.Branch, Sha: e.Tip}
	if reason, _, err := catchPendingEvidence(context.Background(), b, br); err != nil || reason != "" {
		t.Fatalf("readable: reason %q, err %v", reason, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := catchPendingEvidence(cancelled, b, br); !errors.Is(err, errMergeUnknown) {
		t.Fatalf("cancelled: err %v", err)
	}
	b.repo.git.run = failGitOn()
	if _, _, err := catchPendingEvidence(context.Background(), b, br); !errors.Is(err, errMergeUnknown) {
		t.Fatalf("git failing: err %v", err)
	}
	b.repo.defaultBranch = ""
	if _, _, err := catchPendingEvidence(context.Background(), b, br); !errors.Is(err, errMergeUnknown) {
		t.Fatalf("no default branch: err %v", err)
	}
	it := b.evaluateBranch(context.Background(), br)
	if it.Action != ActionKeep || pendingSettled(e.Branch, []Item{it}) {
		t.Fatalf("an unknown default branch settled the entry: %+v", it)
	}
}

// TestPending_RepositoryReplacedAtThePathDeletesNothing (final review F3):
// between two passes the repository is replaced at the same path by a copy
// — the same branch name and tip, the pending file's name unchanged. The
// entry names the common dir it was recorded in, so the replacement's
// branch stays and the entry goes.
func TestPending_RepositoryReplacedAtThePathDeletesNothing(t *testing.T) {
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
	if !a.gone(root) || !a.branchExists("worktree-agent-1") || len(a.pendingEntries()) != 1 {
		t.Fatal("the stopped pass did not leave the branch pending")
	}
	recorded := a.repoID()
	common := filepath.Join(a.repo, ".git")
	if err := os.Rename(common, common+"-old"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-Rp", common+"-old", common).CombinedOutput(); err != nil {
		t.Fatalf("copying the repository: %v\n%s", err, out)
	}
	if a.repoID() == recorded {
		t.Fatal("the copy has the recorded identity")
	}

	a.git, a.ctx = nil, nil
	res, err := a.run(time.Now())
	if err != nil || res.RepoChanged != 0 || !a.branchExists("worktree-agent-1") {
		t.Fatalf("res %+v, err %v, branch left %v", res, err, a.branchExists("worktree-agent-1"))
	}
	if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the entry of another repository stays: %v", err)
	}
}

// TestPending_RepositoryReplacedBeforeTheRecordIsRefused (residual R1): the
// entry records the identity the pass checked; a common dir replaced
// between the final re-check and the record refuses the write (the caller
// keeps the worktree), so no entry names the replacement.
func TestPending_RepositoryReplacedBeforeTheRecordIsRefused(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	common := filepath.Join(a.repo, ".git")
	checked, err := os.Stat(common)
	if err != nil {
		t.Fatal(err)
	}
	ad := AutoDeps{StateDir: a.stateDir}
	rp := passRepo{key: common, id: checked}
	e := pendingEntry{Branch: "topic", Tip: strings.Repeat("a", 40), Root: filepath.Join(a.base, "gone")}
	undo, err := ad.addPending(rp, e)
	if err != nil || undo == nil {
		t.Fatalf("same repository: err %v", err)
	}
	if got := a.pendingEntries(); len(got) != 1 || got[0].Repo != a.repoID() {
		t.Fatalf("pending %v", got)
	}
	undo()

	if err := os.Rename(common, common+"-old"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-Rp", common+"-old", common).CombinedOutput(); err != nil {
		t.Fatalf("copying the repository: %v\n%s", err, out)
	}
	if _, err := ad.addPending(rp, e); !errors.Is(err, errPendingRepoChanged) {
		t.Fatalf("replaced repository: err %v", err)
	}
	if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an entry was written for the replacement: %v", err)
	}
	if _, err := ad.addPending(passRepo{key: common}, e); !errors.Is(err, errPendingRepoChanged) {
		t.Fatalf("no identity taken: err %v", err)
	}
}

// TestProj18_PendingBranchWithUnicodeWhitespaceIsJudged (#2484 case 2): a
// pending branch whose name holds Unicode whitespace inside and at its end
// is judged as any other — the merge check reads it by its full ref name
// byte for byte — so a merged one with a commit of its own goes and an
// unmerged one stays as a verdict; both entries settle instead of failing
// the check on every pass.
func TestProj18_PendingBranchWithUnicodeWhitespaceIsJudged(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	merged, open := "worktree-agent\u00a01\u2003", "worktree-agent\u00852\u00a0"
	mergedRoot := a.mergedClaudeWork("agent-1", merged)
	openRoot := a.claudeWorktree("agent-2", open)
	a.commit(openRoot, "open.txt", "open work\n")
	gitIn(t, openRoot, "push", "-q", "origin", open)
	a.setPending(a.entryOf(mergedRoot, merged), a.entryOf(openRoot, open))
	a.removeWorktreeByHand(mergedRoot)
	a.removeWorktreeByHand(openRoot)

	res, err := a.run(time.Now())
	if err != nil || res.RepoChanged != 1 || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if a.branchExists(merged) || !a.branchExists(open) {
		t.Fatalf("merged left %v, open left %v", a.branchExists(merged), a.branchExists(open))
	}
	if got := a.pendingNames(); len(got) != 0 {
		t.Fatalf("pending %q, want both entries settled", got)
	}
}

// TestProj18_UnreadableLooseRefIsNoAbsence (#2484 case 3): git ignores a
// loose ref it cannot read or parse (`show-ref --verify --quiet` exits 1,
// `for-each-ref` warns and lists nothing), so the two accounts of git's
// agree on "absent" while the branch's file is still there. Such a pending
// branch is no verdict: the entry and the branch stay, and once the file
// reads again the next pass finishes the branch.
func TestProj18_UnreadableLooseRefIsNoAbsence(t *testing.T) {
	t.Parallel()
	for name, breakRef := range map[string]func(t *testing.T, path string) func(){
		"half written": func(t *testing.T, path string) func() {
			good, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, "abc")
			return func() { writeFile(t, path, string(good)) }
		},
		"permission denied": func(t *testing.T, path string) func() {
			if os.Geteuid() == 0 {
				t.Skip("root reads a file of mode 0")
			}
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newRepoPassFixture(t)
			root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
			a.setPending(a.entryOf(root, "worktree-agent-1"))
			a.removeWorktreeByHand(root)
			loose := filepath.Join(a.repo, ".git", "refs", "heads", "worktree-agent-1")
			restore := breakRef(t, loose)
			r := &repoState{git: systemGitCmd(t), folder: a.repo, commonDir: filepath.Join(a.repo, ".git")}
			if _, _, err := r.exactTip(context.Background(), "worktree-agent-1"); err == nil {
				t.Fatal("a broken loose ref read as absent")
			}

			if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 {
				t.Fatalf("res %+v, err %v", res, err)
			}
			if !exists(loose) || !slices.Equal(a.pendingNames(), []string{"worktree-agent-1"}) {
				t.Fatalf("pending %v, loose ref left %v: the retry was lost", a.pendingNames(), exists(loose))
			}

			restore()
			if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 || a.branchExists("worktree-agent-1") {
				t.Fatalf("after the restore: res %+v, err %v", res, err)
			}
			if got := a.pendingNames(); len(got) != 0 {
				t.Fatalf("pending %v", got)
			}
		})
	}
}

// TestExactTip_AbsenceAcrossRefStores (#2484 case 3): a branch absent from
// git and from the loose refs is not found — with a directory of refs under
// its name (topic/next under topic), a loose ref under a name that is a
// file (topic/next over topic), and in a reftable repository, which keeps
// no loose refs; a packed-refs git cannot read fails git itself, an error.
func TestExactTip_AbsenceAcrossRefStores(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	r := &repoState{git: systemGitCmd(t), folder: a.repo, commonDir: filepath.Join(a.repo, ".git")}
	gitIn(t, a.repo, "branch", "topic/next", "main")
	gitIn(t, a.repo, "branch", "solo", "main")
	for _, name := range []string{"topic", "solo/next", "none"} {
		if _, found, err := r.exactTip(context.Background(), name); err != nil || found {
			t.Fatalf("%s: found %v, err %v", name, found, err)
		}
	}
	if os.Geteuid() != 0 {
		gitIn(t, a.repo, "pack-refs", "--all")
		packed := filepath.Join(a.repo, ".git", "packed-refs")
		if err := os.Chmod(packed, 0); err != nil {
			t.Fatal(err)
		}
		_, _, err := r.exactTip(context.Background(), "none")
		if err := os.Chmod(packed, 0o644); err != nil {
			t.Fatal(err)
		}
		if err == nil {
			t.Fatal("an unreadable packed-refs read as absent")
		}
	}

	bin := gitBinOrSkip(t)
	repo := t.TempDir()
	if out, err := exec.Command(bin, "init", "-q", "--ref-format=reftable", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Skipf("this git cannot make a reftable repository (%v): %s", err, out)
	}
	gitIn(t, repo, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "i")
	rt := &repoState{git: gitCmd{run: SystemGit{}, bin: bin}, folder: repo, commonDir: filepath.Join(repo, ".git")}
	if _, found, err := rt.exactTip(context.Background(), "none"); err != nil || found {
		t.Fatalf("reftable: found %v, err %v", found, err)
	}
	if _, found, err := rt.exactTip(context.Background(), "main"); err != nil || !found {
		t.Fatalf("reftable main: found %v, err %v", found, err)
	}
}

// TestNoLooseRef_Shapes (#2484 case 3): what noLooseRef reads at a loose
// ref's path, with git reading only the config file (so it runs whatever
// git the machine has). A file or a symlink there is a ref git could not
// read: an error. Nothing, a directory or a path through a file is no ref;
// a common dir whose config says reftable keeps none, so a file at that
// path there is not read; a ref storage git has no backend for, or an
// unknown common dir, cannot say.
func TestNoLooseRef_Shapes(t *testing.T) {
	t.Parallel()
	common := t.TempDir()
	heads := filepath.Join(common, "refs", "heads")
	writeFile(t, filepath.Join(heads, "file"), "garbage")
	writeFile(t, filepath.Join(heads, "dir", "next"), "garbage")
	if err := os.Symlink(filepath.Join(heads, "file"), filepath.Join(heads, "link")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := &repoState{git: systemGitCmd(t), folder: common, commonDir: common}
	for ref, wantErr := range map[string]bool{
		"refs/heads/file": true, "refs/heads/link": true,
		"refs/heads/none": false, "refs/heads/dir": false, "refs/heads/file/next": false,
	} {
		if err := r.noLooseRef(ctx, ref); (err != nil) != wantErr {
			t.Errorf("%s: err %v, want an error %v", ref, err, wantErr)
		}
	}
	// The extension counts only in a repository of format 1: a git that
	// reads a format-0 repository ignores it, and the refs are files.
	for config, wantErr := range map[string]bool{
		"[core]\n\trepositoryformatversion = 1\n[extensions]\n\trefStorage = files\n":     true,
		"[core]\n\trepositoryformatversion = 1\n[extensions]\n\trefStorage = reftable\n":  false,
		"[core]\n\trepositoryformatversion = 0\n[extensions]\n\trefStorage = reftable\n":  true,
		"[extensions]\n\trefStorage = reftable\n":                                         true,
		"[core]\n\trepositoryformatversion = 1\n[extensions]\n\trefStorage = fancy\n":     true,
		"[core]\n\trepositoryformatversion = x\n[extensions]\n\trefStorage = reftable\n":  true,
		"[core]\n\trepositoryformatversion = 01\n[extensions]\n\trefStorage = reftable\n": false,
		"[core]\n\trepositoryformatversion = +1\n[extensions]\n\trefStorage = reftable\n": false,
	} {
		writeFile(t, filepath.Join(common, "config"), config)
		if err := r.noLooseRef(ctx, "refs/heads/file"); (err != nil) != wantErr {
			t.Errorf("config %q: err %v, want an error %v", config, err, wantErr)
		}
	}
	if err := (&repoState{}).noLooseRef(ctx, "refs/heads/file"); err == nil {
		t.Error("an unknown common dir said no loose ref")
	}
}

// TestFindDefaultBranch_UnicodeWhitespaceIsKept (#2484 review round 1):
// origin/HEAD naming release<NBSP> is that branch, not "release" beside
// it, so B1 keeps the real default branch.
func TestFindDefaultBranch_UnicodeWhitespaceIsKept(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	const name = "release\u00a0"
	gitIn(t, a.repo, "branch", "release", "main")
	gitIn(t, a.repo, "update-ref", "refs/remotes/origin/"+name, "main")
	gitIn(t, a.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+name)
	r := &repoState{git: systemGitCmd(t), folder: a.repo}
	if got, err := r.findDefaultBranch(context.Background()); err != nil || got != name {
		t.Fatalf("default %q, err %v, want %q", got, err, name)
	}
}

// TestNoLooseRef_StrayReftableDirInAFilesRepository (#2484 review round
// 1): only the repository's own extensions.refStorage says reftable; a
// files repository with a stray reftable/ directory still has its broken
// loose ref seen, and its pending entry stays.
func TestNoLooseRef_StrayReftableDirInAFilesRepository(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	common := filepath.Join(a.repo, ".git")
	if err := os.Mkdir(filepath.Join(common, "reftable"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(common, "refs", "heads", "broken"), "garbage\n")
	r := &repoState{git: systemGitCmd(t), folder: a.repo, commonDir: common}
	if _, _, err := r.exactTip(context.Background(), "broken"); err == nil {
		t.Fatal("a stray reftable/ directory hid the broken loose ref")
	}
	if _, found, err := r.exactTip(context.Background(), "none"); err != nil || found {
		t.Fatalf("none: found %v, err %v", found, err)
	}
	a.setPending(pendingEntry{Branch: "broken", Tip: strings.Repeat("a", 40), Root: filepath.Join(a.base, "gone")})
	if _, err := a.run(time.Now()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.pendingNames(), []string{"broken"}) {
		t.Fatalf("pending %v", a.pendingNames())
	}
}

// TestNoLooseRef_FormatZeroIgnoresTheReftableExtension (#2484 review round
// 2): a format-0 repository whose config names reftable is a files
// repository to the git that reads it, so its broken loose ref is seen and
// the pending entry stays.
func TestNoLooseRef_FormatZeroIgnoresTheReftableExtension(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	common := filepath.Join(a.repo, ".git")
	gitIn(t, a.repo, "config", "core.repositoryformatversion", "0")
	gitIn(t, a.repo, "config", "extensions.refStorage", "reftable")
	writeFile(t, filepath.Join(common, "refs", "heads", "broken"), "garbage\n")
	r := &repoState{git: systemGitCmd(t), folder: a.repo, commonDir: common}
	if _, _, err := r.exactTip(context.Background(), "broken"); err == nil {
		t.Fatal("a format-0 repository's reftable extension hid the broken loose ref")
	}
	a.setPending(pendingEntry{Branch: "broken", Tip: strings.Repeat("a", 40), Root: filepath.Join(a.base, "gone")})
	if _, err := a.run(time.Now()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.pendingNames(), []string{"broken"}) {
		t.Fatalf("pending %v", a.pendingNames())
	}
}
