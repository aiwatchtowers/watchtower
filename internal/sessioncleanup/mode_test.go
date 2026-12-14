package sessioncleanup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
)

// The workbench's worktree cleanup mode (#2987, spec
// 2026-12-13-worktree-cleanup-settings §3.1, §4.2): only the automatic
// passes obey it; the owner's own delete, a session's close and the
// Clean Up sweep do not (D6).

// otherWorkbench is a second workbench over the fixture repository.
const otherWorkbench = testWorkbench + 1

// setMode sets workbench wb's cleanup mode in the fixture store.
func (f *fixture) setMode(wb int64, mode db.WorktreeCleanupMode) {
	if f.store.cleanupModes == nil {
		f.store.cleanupModes = map[int64]db.WorktreeCleanupMode{}
	}
	f.store.cleanupModes[wb] = mode
}

// pushedWithBuild is a worktree of the session whose branch is pushed,
// ignores .build and holds a SwiftPM build at its root; the session part
// removes it under remove_merged (W10).
func (a *autoFixture) pushedWithBuild() (root, build string) {
	a.t.Helper()
	root = a.worktree("wt", "feat/x")
	a.commit(root, ".gitignore", ".build/\n")
	gitIn(a.t, root, "push", "-q", "origin", "feat/x")
	a.record(root, "feat/x")
	return root, swiftBuild(a.t, filepath.Join(root, ".build"))
}

// mergedWithBuild is mergedClaudeWork whose branch ignores .build, with a
// SwiftPM build at the worktree root.
func (a *autoFixture) mergedWithBuild(name, branch string) (root, build string) {
	a.t.Helper()
	root = a.claudeWorktree(name, branch)
	a.commit(root, ".gitignore", ".build/\n")
	a.commit(root, name+".txt", "work\n")
	gitIn(a.t, root, "push", "-q", "origin", branch)
	gitIn(a.t, a.repo, "merge", "-q", "--no-ff", "-m", "merge "+branch, branch)
	gitIn(a.t, a.repo, "push", "-q", "origin", "main")
	return root, swiftBuild(a.t, filepath.Join(root, ".build"))
}

// ownedBy makes root owned by session id of workbench wb, finished long ago.
func (a *autoFixture) ownedBy(root string, id, wb int64) {
	if a.store.ledgerOwners == nil {
		a.store.ledgerOwners = map[string][]int64{}
	}
	a.store.ledgerOwners[root] = append(a.store.ledgerOwners[root], id)
	a.store.activity = append(a.store.activity, SessionActivity{ID: id, WorkbenchID: wb, Title: "owner",
		Finished: true, LastActive: a.clock().Add(-30 * 24 * time.Hour)})
}

// TestProj18_CachesOnlyKeepsAMergedWorktreeAndDropsItsCaches (P2): under
// caches_only the session part keeps the worktree it would remove, with
// reason cleanup_setting, and still deletes its build.
func TestProj18_CachesOnlyKeepsAMergedWorktreeAndDropsItsCaches(t *testing.T) {
	t.Parallel()
	a := newAutoFixture(t)
	root, build := a.pushedWithBuild()
	a.setMode(testWorkbench, db.CleanupCachesOnly)
	now := time.Now()
	a.quietSession(now.Add(-30 * time.Hour))

	res, err := a.run(now)
	if err != nil || res.Failed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || exists(build) {
		t.Fatalf("worktree kept %v, build kept %v", a.listsWorktree(root), exists(build))
	}
	it := savedItem(t, a, "worktree:"+root)
	if it.Action != ActionKeep || it.Reason != ReasonCleanupSetting || it.Detail != string(db.CleanupCachesOnly) {
		t.Fatalf("worktree item %+v", it)
	}
	if len(it.BuildsRemoved) != 1 || it.BuildError != "" {
		t.Fatalf("worktree item %+v: want its build removed", it)
	}
}

// TestProj18_CachesOnlyKeepsAMergedBranch (P2): the branch of a kept
// worktree stays too — in the session part and in the repository pass.
func TestProj18_CachesOnlyKeepsAMergedBranch(t *testing.T) {
	t.Parallel()
	t.Run("session part", func(t *testing.T) {
		t.Parallel()
		a := newAutoFixture(t)
		a.pushedWithBuild()
		a.setMode(testWorkbench, db.CleanupCachesOnly)
		now := time.Now()
		a.quietSession(now.Add(-30 * time.Hour))
		if res, err := a.run(now); err != nil || res.Failed != 0 {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if !a.branchExists("feat/x") {
			t.Fatal("the branch went")
		}
		// Its worktree stays, so the branch is kept as checked out there.
		if it := savedItem(t, a, "branch:feat/x"); it.Action != ActionKeep || it.Done {
			t.Fatalf("branch item %+v", it)
		}
	})
	t.Run("repository pass", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root, build := a.mergedWithBuild("agent-1", "worktree-agent-1")
		a.setMode(testWorkbench, db.CleanupCachesOnly)
		res, err := a.run(time.Now())
		if err != nil || res.RepoFailed != 0 {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") || exists(build) {
			t.Fatalf("worktree %v, branch %v, build %v: want both kept, the build gone",
				a.listsWorktree(root), a.branchExists("worktree-agent-1"), exists(build))
		}
	})
}

// TestProj18_LeaveEverythingSkipsTheSessionPass (P3): under leave the
// session part removes nothing, prunes nothing and saves no result, so the
// session stays due.
func TestProj18_LeaveEverythingSkipsTheSessionPass(t *testing.T) {
	t.Parallel()
	a := newAutoFixture(t)
	root, build := a.pushedWithBuild()
	a.setMode(testWorkbench, db.CleanupLeave)
	now := time.Now()
	a.quietSession(now.Add(-30 * time.Hour))

	res, err := a.run(now)
	if err != nil || res.Failed != 0 || res.Applied != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || !a.branchExists("feat/x") || !exists(build) {
		t.Fatal("a leave workbench lost a worktree, branch or build")
	}
	if a.results.body != "" {
		t.Fatalf("a result was saved: %s", a.results.body)
	}
}

// TestProj18_LeaveEverythingSkipsTheRepositoryPass (P3): the repository
// pass takes no worktree, branch or build of a leave repository.
func TestProj18_LeaveEverythingSkipsTheRepositoryPass(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	merged, mergedBuild := a.mergedWithBuild("agent-1", "worktree-agent-1")
	open := a.claudeWorktree("plan-b", "feat/plan-b") // main ignores .build since the merge
	openBuild := swiftBuild(t, filepath.Join(open, ".build"))
	a.setMode(testWorkbench, db.CleanupLeave)

	res, err := a.run(time.Now())
	if err != nil || res.RepoChanged != 0 || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(merged) || !a.branchExists("worktree-agent-1") || !exists(mergedBuild) ||
		!a.listsWorktree(open) || !exists(openBuild) {
		t.Fatal("the repository pass touched a leave repository")
	}
}

// TestProj18_ExplicitDeleteIgnoresTheMode (D6, pin): the owner's apply of
// a session removes its work under leave.
func TestProj18_ExplicitDeleteIgnoresTheMode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.endSession()
	f.setMode(testWorkbench, db.CleanupLeave)

	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	wantResultItem(t, res, "branch:feat/x", ActionRemove, "", true)
}

// TestProj18_ApplyCloseIgnoresTheMode (D6, pin): closing a session
// removes its work under leave.
func TestProj18_ApplyCloseIgnoresTheMode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.endSession()
	f.setMode(testWorkbench, db.CleanupLeave)
	none := func(context.Context) ([]int64, error) { return nil, nil }

	res, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, none)
	if err != nil {
		t.Fatal(err)
	}
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
}

// TestProj18_SweepIgnoresTheMode (D6, pin): the owner's Clean Up sweep
// removes a stale worktree under leave.
func TestProj18_SweepIgnoresTheMode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.setMode(testWorkbench, db.CleanupLeave)

	res := f.apply(Request{Sweep: true}, []string{"worktree:" + root}, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
}

// TestProj18_OwnedWorktreeFollowsItsSessionsWorkbench (§3.5): in a
// repository two workbenches share, a worktree a session of the
// remove_merged one owns goes although the other is leave; the unowned one
// takes the strictest mode and stays.
func TestProj18_OwnedWorktreeFollowsItsSessionsWorkbench(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	a.store.folders[otherWorkbench] = a.repo
	a.benches = []int64{testWorkbench, otherWorkbench}
	owned := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	unowned := a.mergedClaudeWork("agent-2", "worktree-agent-2")
	a.ownedBy(owned, 41, otherWorkbench)
	a.setMode(testWorkbench, db.CleanupLeave)

	res, err := a.run(time.Now())
	if err != nil || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.gone(owned) || a.branchExists("worktree-agent-1") {
		t.Fatal("the remove_merged workbench's worktree stayed")
	}
	if !a.listsWorktree(unowned) || !a.branchExists("worktree-agent-2") {
		t.Fatal("the unowned worktree went under a leave workbench")
	}
}

// TestProj18_UnownedWorktreeTakesTheStrictestMode (§3.5): with one
// workbench remove_merged and the other caches_only, an unowned merged
// worktree stays and loses its build.
func TestProj18_UnownedWorktreeTakesTheStrictestMode(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	a.store.folders[otherWorkbench] = a.repo
	a.benches = []int64{testWorkbench, otherWorkbench}
	root, build := a.mergedWithBuild("agent-1", "worktree-agent-1")
	a.setMode(otherWorkbench, db.CleanupCachesOnly)

	if res, err := a.run(time.Now()); err != nil || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") || exists(build) {
		t.Fatalf("worktree %v, branch %v, build %v", a.listsWorktree(root), a.branchExists("worktree-agent-1"), exists(build))
	}
}

// TestProj18_UnownedWorktreeUsesTheUnionOfLists (§3.5, D12): a kind one
// workbench switched off is still cleaned while the other keeps it on; off
// in both, it stays.
func TestProj18_UnownedWorktreeUsesTheUnionOfLists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		otherOff  bool
		wantBuild bool
	}{{"off in one", false, false}, {"off in both", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newRepoPassFixture(t)
			a.store.folders[otherWorkbench] = a.repo
			a.benches = []int64{testWorkbench, otherWorkbench}
			root, build := a.mergedWithBuild("agent-1", "worktree-agent-1")
			a.setMode(testWorkbench, db.CleanupCachesOnly)
			a.setMode(otherWorkbench, db.CleanupCachesOnly)
			a.store.cleanupRowsOf = map[int64][]db.CacheFolderRow{testWorkbench: {offRow(".build")}}
			if tc.otherOff {
				a.store.cleanupRowsOf[otherWorkbench] = []db.CacheFolderRow{offRow(".build")}
			}
			if res, err := a.run(time.Now()); err != nil || res.RepoFailed != 0 {
				t.Fatalf("res %+v, err %v", res, err)
			}
			if !a.listsWorktree(root) || exists(build) != tc.wantBuild {
				t.Fatalf("worktree %v, build kept %v, want %v", a.listsWorktree(root), exists(build), tc.wantBuild)
			}
		})
	}
	// A folder one workbench added is a cache in a worktree that follows
	// both, whichever of the two added it (fix rounds 1 and 2).
	for _, adder := range []int64{testWorkbench, otherWorkbench} {
		t.Run(fmt.Sprintf("added on workbench %d", adder), func(t *testing.T) {
			addedOnOne(t, adder)
		})
	}
}

// addedOnOne: an unowned merged worktree of a repository two caches_only
// workbenches share loses its ignored dist, which only adder added.
func addedOnOne(t *testing.T, adder int64) {
	t.Parallel()
	a := newRepoPassFixture(t)
	a.store.folders[otherWorkbench] = a.repo
	a.benches = []int64{testWorkbench, otherWorkbench}
	root := a.claudeWorktree("agent-1", "worktree-agent-1")
	a.commit(root, ".gitignore", "dist/\n")
	a.commit(root, "agent-1.txt", "work\n")
	gitIn(t, root, "push", "-q", "origin", "worktree-agent-1")
	gitIn(t, a.repo, "merge", "-q", "--no-ff", "-m", "merge worktree-agent-1", "worktree-agent-1")
	gitIn(t, a.repo, "push", "-q", "origin", "main")
	dist := filepath.Join(root, "dist")
	writeFile(t, filepath.Join(dist, "app.js"), "js\n")
	a.setMode(testWorkbench, db.CleanupCachesOnly)
	a.setMode(otherWorkbench, db.CleanupCachesOnly)
	a.store.cleanupRowsOf = map[int64][]db.CacheFolderRow{adder: {addedRow("dist")}}
	if res, err := a.run(time.Now()); err != nil || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || exists(dist) || len(trashIn(t, root)) > 0 {
		t.Fatalf("worktree %v, dist kept %v", a.listsWorktree(root), exists(dist))
	}
}

// TestProj18_OwnersInTwoWorkbenchesTakeTheStrictest (§3.5): a worktree
// sessions of two workbenches own takes the stricter mode of the two.
func TestProj18_OwnersInTwoWorkbenchesTakeTheStrictest(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	a.store.folders[otherWorkbench] = a.repo
	a.benches = []int64{testWorkbench, otherWorkbench}
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.ownedBy(root, 41, testWorkbench)
	a.ownedBy(root, 42, otherWorkbench)
	a.setMode(otherWorkbench, db.CleanupLeave)

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") {
		t.Fatal("a worktree a leave workbench's session owns went")
	}
}

// TestProj18_GoneOwnerWorkbenchFallsBackToTheRepository (§3.5, F13): the
// owner session's workbench was deleted; the worktree takes the
// repository's workbenches' mode, not the default.
func TestProj18_GoneOwnerWorkbenchFallsBackToTheRepository(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.ownedBy(root, 41, 99)
	a.store.goneWorkbenches = map[int64]bool{99: true}
	a.setMode(testWorkbench, db.CleanupLeave)

	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) {
		t.Fatal("the worktree of a gone workbench's session went under a leave repository")
	}
}

// TestProj18_PendingBranchesWaitOutsideRemoveMerged (§4.2): a pending
// branch is not finished while a workbench of the repository is not
// remove_merged; its entry stays, and the pass after the switch back
// deletes it.
func TestProj18_PendingBranchesWaitOutsideRemoveMerged(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	want := a.entryOf(root, "worktree-agent-1")
	a.removeWorktreeByHand(root)
	a.setPending(want)
	a.setMode(testWorkbench, db.CleanupCachesOnly)

	if res, err := a.run(time.Now()); err != nil || res.RepoFailed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.branchExists("worktree-agent-1") {
		t.Fatal("the pending branch went under caches_only")
	}
	if got := a.pendingEntries(); !slices.Equal(got, []pendingEntry{want}) {
		t.Fatalf("pending %v, want %v", got, want)
	}

	a.setMode(testWorkbench, db.CleanupRemoveMerged)
	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 1 || a.branchExists("worktree-agent-1") {
		t.Fatalf("after the switch: res %+v, err %v, branch left %v", res, err, a.branchExists("worktree-agent-1"))
	}
}

// worktreeRemove matches `git worktree remove`.
func worktreeRemove(args []string) bool {
	return len(args) > 1 && args[0] == "worktree" && args[1] == "remove"
}

// TestProj18_ModeChangedMidApplyStopsTheNextStep (F6): the owner switches
// to leave while the session part removes its first worktree; the next
// removal's re-check sees it and stops the apply there.
func TestProj18_ModeChangedMidApplyStopsTheNextStep(t *testing.T) {
	t.Parallel()
	a := newAutoFixture(t)
	first := a.pushedWork("wt-a", "feat/a")
	a.record(first, "feat/a")
	second := a.pushedWork("wt-b", "feat/b")
	a.record(second, "feat/b")
	now := time.Now()
	a.quietSession(now.Add(-30 * time.Hour))
	g := &flipOnGit{match: worktreeRemove, flip: func() { a.setMode(testWorkbench, db.CleanupLeave) }}
	a.git = g

	if _, err := a.run(now); err != nil {
		t.Fatal(err)
	}
	if !g.done {
		t.Fatal("no worktree removal ran")
	}
	gone := 0
	for _, root := range []string{first, second} {
		if !a.listsWorktree(root) {
			gone++
		}
	}
	if gone != 1 {
		t.Fatalf("%d worktrees went, want 1: the switch must stop the next one", gone)
	}
	var saved Result
	if err := json.Unmarshal([]byte(a.results.body), &saved); err != nil {
		t.Fatal(err)
	}
	// The apply halted there: one worktree stopped on the change, and both
	// branches, which come after every worktree, were not attempted (fix
	// rounds 1 and 2, M1/P4).
	stopped := 0
	for _, it := range saved.Items {
		if it.Kind == KindWorktree && !it.Done && it.Reason == ReasonCheckFailed && it.Detail == errSettingChanged.Error() {
			stopped++
		}
	}
	if stopped != 1 {
		t.Fatalf("%d worktrees stopped on the change, want 1: %s", stopped, a.results.body)
	}
	for _, name := range []string{"feat/a", "feat/b"} {
		it := savedItem(t, a, "branch:"+name)
		if it.Done || it.Reason != ReasonNotAttempted {
			t.Fatalf("branch %s: %+v, want not_attempted: %s", name, it, a.results.body)
		}
	}
}

// unpushedBuildIn is a second kept worktree of the session (unpushed work)
// with one SwiftPM build.
func (a *autoFixture) unpushedBuildIn(name, branch string) string {
	a.t.Helper()
	root := a.worktree(name, branch)
	a.commit(root, ".gitignore", ".build/\n")
	a.record(root, branch)
	return swiftBuild(a.t, filepath.Join(root, ".build"))
}

// prunedCount is how many of builds went.
func prunedCount(builds []string) int {
	n := 0
	for _, b := range builds {
		if !exists(b) {
			n++
		}
	}
	return n
}

// TestProj18_ModeChangedMidApplyStopsTheNextPrune (F6): leave set while a
// build is moved aside keeps the worktree's next build, with the change as
// its build error, and the apply halts: the other worktree's build stays
// too; caches_only set instead lets every build go.
func TestProj18_ModeChangedMidApplyStopsTheNextPrune(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode  db.WorktreeCleanupMode
		halts bool
	}{{db.CleanupLeave, true}, {db.CleanupCachesOnly, false}} {
		t.Run(string(tc.mode), func(t *testing.T) {
			t.Parallel()
			a := newAutoFixture(t)
			root, builds := a.unpushedWithBuild()
			other := a.unpushedBuildIn("wt-2", "feat/y")
			now := time.Now()
			a.quietSession(now.Add(-30 * time.Hour))
			g := &flipOnGit{match: lsFilesOfABuild, flip: func() { a.setMode(testWorkbench, tc.mode) }}
			a.git = g
			if _, err := a.run(now); err != nil {
				t.Fatal(err)
			}
			if !g.done {
				t.Fatal("no build reached ls-files")
			}
			// git may list either worktree's build first: the counts are
			// over both (fix round 2, P3). Under leave the apply halts (M1):
			// only the build moved aside before the switch went, and one
			// worktree carries the change as its build error.
			all := append(slices.Clone(builds), other)
			wantPruned, wantErrs := len(all), 0
			if tc.halts {
				wantPruned, wantErrs = 1, 1
			}
			errs := 0
			for _, key := range []string{"worktree:" + root, "worktree:" + filepath.Dir(other)} {
				if strings.Contains(savedItem(t, a, key).BuildError, errSettingChanged.Error()) {
					errs++
				}
			}
			if n := prunedCount(all); n != wantPruned || errs != wantErrs {
				t.Fatalf("%d of %d builds went, %d stop errors; want %d, %d: %s", n, len(all), errs,
					wantPruned, wantErrs, a.results.body)
			}
		})
	}
}

// TestProj18_SettingsUnreadableMidPruneHalts (F6, fix round 1 C4): the
// settings cannot be read on one prune re-check; that build stays with the
// failure as its build error, and the apply halts: no later build goes,
// although a later read would succeed.
func TestProj18_SettingsUnreadableMidPruneHalts(t *testing.T) {
	t.Parallel()
	a := newAutoFixture(t)
	root, builds := a.unpushedWithBuild()
	other := a.unpushedBuildIn("wt-2", "feat/y")
	now := time.Now()
	a.quietSession(now.Add(-30 * time.Hour))
	failNext := false
	a.store.onCleanupRead = func(_ int, s *fakeStore) {
		s.cleanupErr = nil
		if failNext {
			failNext, s.cleanupErr = false, errors.New("database is locked")
		}
	}
	g := &flipOnGit{match: lsFilesOfABuild, flip: func() { failNext = true }}
	a.git = g
	if _, err := a.run(now); err != nil {
		t.Fatal(err)
	}
	if !g.done {
		t.Fatal("no build reached ls-files")
	}
	all := append(slices.Clone(builds), other)
	if n := prunedCount(all); n != 1 {
		t.Fatalf("%d of %d builds went, want only the one before the failure", n, len(all))
	}
	broken := 0
	for _, key := range []string{"worktree:" + root, "worktree:" + filepath.Dir(other)} {
		if strings.Contains(savedItem(t, a, key).BuildError, errSettingsUnreadable.Error()) {
			broken++
		}
	}
	if broken != 1 {
		t.Fatalf("%d items carry the settings failure, want 1: %s", broken, a.results.body)
	}
}

// TestProj18_SettingsReadFailureRemovesNothing (F10): the settings cannot
// be read; neither part removes anything, and each counts a failure.
func TestProj18_SettingsReadFailureRemovesNothing(t *testing.T) {
	t.Parallel()
	t.Run("session part", func(t *testing.T) {
		t.Parallel()
		a := newAutoFixture(t)
		root, build := a.pushedWithBuild()
		a.store.cleanupErr = errors.New("database is locked")
		now := time.Now()
		a.quietSession(now.Add(-30 * time.Hour))
		res, err := a.run(now)
		if err != nil || res.Failed != 1 {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if !a.listsWorktree(root) || !exists(build) {
			t.Fatal("something went without the settings")
		}
	})
	t.Run("repository pass", func(t *testing.T) {
		t.Parallel()
		a := newRepoPassFixture(t)
		root, build := a.mergedWithBuild("agent-1", "worktree-agent-1")
		a.store.cleanupErr = errors.New("database is locked")
		res, err := a.run(time.Now())
		if err != nil || res.RepoFailed != 1 || res.RepoChanged != 0 {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if !a.listsWorktree(root) || !exists(build) {
			t.Fatal("something went without the settings")
		}
	})
}

// TestProj18_OwnerReadFailureUsesNoSettings (F10): the owners cannot be
// read; the repository pass removes nothing rather than guess a mode.
func TestProj18_OwnerReadFailureUsesNoSettings(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.store.ownersFailAt = 1
	if res, err := a.run(time.Now()); err != nil || res.RepoChanged != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || !a.branchExists("worktree-agent-1") {
		t.Fatal("the worktree went without its owners")
	}
}

// TestProj18_LeaveOverTheWindowIsCleanedByTheRepositoryPass (P21, pin): a
// session ended under leave is never applied; once the owner switches back
// and the session has left the candidates' window, the repository pass
// takes its merged worktree.
func TestProj18_LeaveOverTheWindowIsCleanedByTheRepositoryPass(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.record(root, "worktree-agent-1")
	a.setMode(testWorkbench, db.CleanupLeave)
	now := time.Now()
	a.quietSession(now.Add(-30 * time.Hour))

	if res, err := a.run(now); err != nil || res.Failed != 0 || res.RepoChanged != 0 {
		t.Fatalf("under leave: res %+v, err %v", res, err)
	}
	if !a.listsWorktree(root) || a.results.body != "" {
		t.Fatal("a leave workbench's session was cleaned")
	}

	a.setMode(testWorkbench, db.CleanupRemoveMerged)
	a.cands = nil
	if res, err := a.run(now.Add(autoWindow)); err != nil || res.RepoChanged != 1 {
		t.Fatalf("after the switch: res %+v, err %v", res, err)
	}
	if !a.gone(root) || a.branchExists("worktree-agent-1") {
		t.Fatal("the repository pass left the merged worktree")
	}
}

// TestLeftWork_CleanupSettingIsRetried: a keep for the cleanup setting
// is left work — the session is applied again, so a switch back to
// remove_merged inside the window cleans it.
func TestLeftWork_CleanupSettingIsRetried(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(Result{Plan: Plan{Items: []Item{{Kind: KindWorktree, Key: "worktree:/r/wt",
		Action: ActionKeep, Reason: ReasonCleanupSetting, Detail: string(db.CleanupCachesOnly)}}}})
	if err != nil {
		t.Fatal(err)
	}
	if !leftWork(string(body)) {
		t.Fatal("a cleanup_setting keep counts as settled")
	}
}

// TestProj18_SweepJudgesAWorktreeByItsOwnersWorkbench (§3.1, D12, fix
// round 1 I1): two workbenches share the repository; a session of the
// other one owns a worktree whose ignored node_modules that workbench
// switched off. The owner's sweep of this workbench keeps it for its
// ignored files instead of offering it under this workbench's list.
func TestProj18_SweepJudgesAWorktreeByItsOwnersWorkbench(t *testing.T) {
	t.Parallel()
	f, root := ignoredFixture(t)
	writeFile(t, filepath.Join(root, "node_modules", "pkg", "index.js"), "js\n")
	wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionRemove, "")

	f.store.ledgerOwners = map[string][]int64{root: {41}}
	f.store.activity = append(f.store.activity, SessionActivity{ID: 41, WorkbenchID: otherWorkbench,
		Title: "owner", Finished: true, LastActive: time.Now().Add(-30 * 24 * time.Hour)})
	f.store.cleanupRowsOf = map[int64][]db.CacheFolderRow{otherWorkbench: {offRow("node_modules")}}
	wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
}

// TestProj18_SweepUnownedWorktreeFollowsTheOwnersWorkbenches (D12, fix
// round 1 I1): a worktree no session recorded follows every workbench the
// sweep sees in the repository — its own and those of the sessions that
// recorded another worktree of it: a kind both switched off is an ignored
// file.
func TestProj18_SweepUnownedWorktreeFollowsTheOwnersWorkbenches(t *testing.T) {
	t.Parallel()
	f, root := ignoredFixture(t)
	writeFile(t, filepath.Join(root, "node_modules", "pkg", "index.js"), "js\n")
	other := f.worktree("wt-2", "feat/y")
	f.store.ledgerOwners = map[string][]int64{other: {41}}
	f.store.activity = append(f.store.activity, SessionActivity{ID: 41, WorkbenchID: otherWorkbench,
		Title: "owner", Finished: true, LastActive: time.Now().Add(-30 * 24 * time.Hour)})
	f.store.cleanupRowsOf = map[int64][]db.CacheFolderRow{testWorkbench: {offRow("node_modules")}}
	// Off in this workbench alone: the union keeps it a cache.
	wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionRemove, "")
	f.store.cleanupRowsOf[otherWorkbench] = []db.CacheFolderRow{offRow("node_modules")}
	wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
}

// TestProj18_IncompleteDiscoveryLeavesTheRepositoryAlone (fix round 1 C2):
// the other workbench's folders cannot be read, so the repository's list of
// workbenches may miss one (here a leave one); an unowned worktree, which
// follows them all, stays, while one owned by this workbench's session
// still goes. The failure is counted.
func TestProj18_IncompleteDiscoveryLeavesTheRepositoryAlone(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	a.store.folders[otherWorkbench] = a.repo
	a.benches = []int64{testWorkbench, otherWorkbench}
	owned := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	unowned := a.mergedClaudeWork("agent-2", "worktree-agent-2")
	a.ownedBy(owned, 41, testWorkbench)
	a.setMode(otherWorkbench, db.CleanupLeave)
	a.store.benchErrOf = map[int64]error{otherWorkbench: errors.New("database is locked")}

	res, err := a.run(time.Now())
	if err != nil || res.RepoFailed != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.listsWorktree(unowned) || !a.branchExists("worktree-agent-2") {
		t.Fatal("the unowned worktree went with a workbench of the repository unread")
	}
	if !a.gone(owned) || a.branchExists("worktree-agent-1") {
		t.Fatal("the owned worktree stayed")
	}
}

// TestProj18_RemovedWorktreesBranchFollowsItsOwnerWorkbench (fix round 1
// C3): the repository pass removes a worktree a session of a workbench with
// no folder in the repository owns; its branch's re-check reads that
// workbench's settings too, so the branch goes as well instead of falling
// back to leave.
func TestProj18_RemovedWorktreesBranchFollowsItsOwnerWorkbench(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-1", "worktree-agent-1")
	a.ownedBy(root, 41, 99)

	res, err := a.run(time.Now())
	if err != nil || res.RepoFailed != 0 || res.Failed != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.gone(root) || a.branchExists("worktree-agent-1") {
		t.Fatalf("worktree gone %v, branch left %v", a.gone(root), a.branchExists("worktree-agent-1"))
	}
}

// TestProj18_OtherRepositoryPlaceholderReadsNoSettings (fix round 2, P2):
// the owner names a worktree of another repository too (a not_in_plan
// placeholder here) whose owner's workbench settings cannot be read; the
// re-checks of this repository's worktree and branch never read them, so
// both still go.
func TestProj18_OtherRepositoryPlaceholderReadsNoSettings(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	elsewhere := filepath.Join(t.TempDir(), "elsewhere-wt")
	f.store.ledgerOwners = map[string][]int64{elsewhere: {41}}
	f.store.activity = append(f.store.activity, SessionActivity{ID: 41, WorkbenchID: 99, Title: "owner",
		Finished: true, LastActive: time.Now().Add(-30 * 24 * time.Hour)})
	f.store.cleanupErrOf = map[int64]error{99: errors.New("database is locked")}

	res := f.apply(Request{Sweep: true}, []string{"worktree:" + root, "branch:feat/x", "worktree:" + elsewhere}, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	wantResultItem(t, res, "branch:feat/x", ActionRemove, "", true)
	wantResultItem(t, res, "worktree:"+elsewhere, ActionKeep, ReasonNotInPlan, false)
}

// placedSession is a Watchtower-placed session whose worktree and wt/
// branch are pushed: its plan removes both under remove_merged.
func (f *fixture) placedSession() string {
	f.t.Helper()
	root := f.placedWork("p")
	f.sessionCreated = time.Now().Add(time.Minute) // the row was inserted after the worktree
	f.place(root, "wt/p")
	return root
}

// TestProj18_PlacedExitCleanupFollowsTheMode (#2987 §3.1): the Desktop's
// cleanup when a placed session's agent exits is automatic
// (Request.Automatic): under caches_only and leave the worktree and branch
// are kept as cleanup_setting; under the default they go as before.
func TestProj18_PlacedExitCleanupFollowsTheMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []db.WorktreeCleanupMode{db.CleanupCachesOnly, db.CleanupLeave} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.placedSession()
			f.setMode(testWorkbench, mode)

			p := f.plan(Request{Automatic: true})
			if it := wantItem(t, p, "worktree:"+root, ActionKeep, ReasonCleanupSetting); it.Detail != string(mode) {
				t.Fatalf("worktree item %+v", it)
			}
			// Its worktree stays, so the branch is kept as checked out there.
			wantItem(t, p, "branch:wt/p", ActionKeep, ReasonCheckedOut)

			res := f.apply(Request{Automatic: true}, []string{"worktree:" + root, "branch:wt/p"}, nil)
			if !f.listsWorktree(root) || !f.branchExists("wt/p") {
				t.Fatalf("the automatic apply removed under %s: %+v", mode, res.Plan.Items)
			}
		})
	}
	t.Run("remove_merged", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		root := f.placedSession()
		p := f.plan(Request{Automatic: true})
		wantItem(t, p, "worktree:"+root, ActionRemove, "")
		wantItem(t, p, "branch:wt/p", ActionRemove, "")
	})
}

// TestProj18_PlacedCleanupWithoutAutomaticIgnoresTheMode (D6, pin): the
// same session planned by the owner (no Automatic) removes under leave.
func TestProj18_PlacedCleanupWithoutAutomaticIgnoresTheMode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.placedSession()
	f.setMode(testWorkbench, db.CleanupLeave)

	p := f.plan(Request{})
	wantItem(t, p, "worktree:"+root, ActionRemove, "")
	wantItem(t, p, "branch:wt/p", ActionRemove, "")
}

// TestProj18_PlacedExitApplyRereadsTheMode (F6): the plan run saw
// remove_merged; the owner switches to leave before the apply run, which
// re-reads the mode and removes nothing.
func TestProj18_PlacedExitApplyRereadsTheMode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.placedSession()
	p := f.plan(Request{Automatic: true})
	wantItem(t, p, "worktree:"+root, ActionRemove, "")

	f.setMode(testWorkbench, db.CleanupLeave)
	f.apply(Request{Automatic: true}, []string{"worktree:" + root, "branch:wt/p"}, nil)
	if !f.listsWorktree(root) || !f.branchExists("wt/p") {
		t.Fatal("the apply removed after the switch to leave")
	}
}

// TestProj18_PlacedApplyFailsClosedOnUnreadableSettings (F7, pin): a
// session apply reads the workbench's settings in its evaluation whether
// or not it is automatic, so settings that cannot be read fail the apply
// run before any removal. This pins the session path's existing
// fail-closed read, which the automatic exit cleanup relies on; the
// automatic-only halt (a prune's re-check, haltOnLiveUnreadable) needs an
// unnamed apply, which --automatic refuses.
func TestProj18_PlacedApplyFailsClosedOnUnreadableSettings(t *testing.T) {
	t.Parallel()
	for _, automatic := range []bool{true, false} {
		t.Run(fmt.Sprintf("automatic=%v", automatic), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.placedSession()
			f.store.cleanupErr = errors.New("database is locked")

			_, err := Apply(context.Background(), f.deps(),
				Request{SessionID: testSession, Automatic: automatic}, []string{"worktree:" + root, "branch:wt/p"})
			if !errors.Is(err, errSettingsUnreadable) {
				t.Fatalf("err = %v, want the settings read error", err)
			}
			if !f.listsWorktree(root) || !f.branchExists("wt/p") {
				t.Fatal("removed with the settings unreadable")
			}
		})
	}
}
