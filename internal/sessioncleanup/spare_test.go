package sessioncleanup

import (
	"testing"
	"time"

	"watchtower/internal/workbenchgit"
)

// readySpare adds a ready spare of the test workbench: spare-<id> under
// .claude/worktrees on wt/spare-<id>, locked with the ready marker.
func (f *fixture) readySpare() string {
	f.t.Helper()
	root := f.rootedWorktree(".claude/worktrees/"+workbenchgit.SpareName(testWorkbench), "wt/"+workbenchgit.SpareName(testWorkbench))
	gitIn(f.t, f.repo, "worktree", "lock", "--reason", workbenchgit.SpareReadyReason(testWorkbench), root)
	return root
}

// TestSPARE05_ReadySpareSurvivesCleanup: a ready spare (locked, no commit
// of its own, however long idle) is kept by the repository pass of the
// automatic cleanup and by a session's own cleanup, and the owner's sweep
// lists it as origin "spare", kept.
func TestSPARE05_ReadySpareSurvivesCleanup(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	spare := a.readySpare()
	branch := "wt/" + workbenchgit.SpareName(testWorkbench)

	// Idle clock far past 72 h: the fixture's clock is idleFor + 24 h ahead.
	if _, err := a.run(time.Now()); err != nil {
		t.Fatal(err)
	}
	if !exists(spare) || !a.listsWorktree(spare) || !a.branchExists(branch) {
		t.Fatal("the repository pass removed the ready spare")
	}

	// The session's own cleanup does not list it and removes nothing of it.
	if p := a.plan(Request{}); hasItem(p, "worktree:"+spare) {
		t.Fatal("the session plan lists the spare")
	}
	a.apply(Request{}, nil, nil)
	if !exists(spare) || !a.branchExists(branch) {
		t.Fatal("the session cleanup removed the ready spare")
	}

	// The owner's sweep names it: origin spare, no owner, kept as locked.
	it := wantItem(t, a.plan(Request{Sweep: true}), "worktree:"+spare, ActionKeep, ReasonLocked)
	if it.Origin != string(workbenchgit.OriginSpare) {
		t.Fatalf("origin = %q, want spare", it.Origin)
	}
	if it.Owner != nil && !it.Owner.Unknown {
		t.Fatalf("owner = %+v", it.Owner)
	}
}
