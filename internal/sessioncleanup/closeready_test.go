package sessioncleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCloseReady (spec 2026-12-29-watchman-manager D17, §4.6): whether an
// unattended close would lose or leave work is known while the session's
// own agent still runs, and the check removes nothing.
func TestCloseReady(t *testing.T) {
	cases := []struct {
		name string
		// arrange returns the approved heads the merges landed.
		arrange func(t *testing.T, f *fixture, root string) []string
		want    string // "" = ready
	}{
		{name: "merged by its approved head, its own agent running", arrange: func(t *testing.T, _ *fixture, root string) []string {
			return []string{gitIn(t, root, "rev-parse", "HEAD")}
		}},
		{name: "merged into the default branch", arrange: func(t *testing.T, f *fixture, _ string) []string {
			gitIn(t, f.repo, "merge", "-q", "--no-ff", "feat/x")
			return nil
		}},
		{name: "one of several merges holds it", arrange: func(t *testing.T, f *fixture, root string) []string {
			return []string{gitIn(t, f.repo, "rev-parse", "main"), gitIn(t, root, "rev-parse", "HEAD")}
		}},
		{name: "pushed, not merged", want: "not merged", arrange: func(*testing.T, *fixture, string) []string { return nil }},
		{name: "a commit after the merge", want: "not merged", arrange: func(t *testing.T, f *fixture, root string) []string {
			head := gitIn(t, root, "rev-parse", "HEAD")
			f.commit(root, "later.txt", "more\n")
			gitIn(t, root, "push", "-q", "origin", "feat/x")
			return []string{head}
		}},
		{name: "unsaved changes", want: "uncommitted changes", arrange: func(t *testing.T, _ *fixture, root string) []string {
			writeFile(t, filepath.Join(root, "draft.txt"), "wip")
			return []string{gitIn(t, root, "rev-parse", "HEAD")}
		}},
		{name: "another session works in it", want: "session", arrange: func(t *testing.T, f *fixture, root string) []string {
			f.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench, Title: "colleague A", AgentCwd: root, ReportedAt: time.Now()})
			return []string{gitIn(t, root, "rev-parse", "HEAD")}
		}},
		{name: "an approved head git does not know", want: "could not be checked", arrange: func(*testing.T, *fixture, string) []string {
			return []string{strings.Repeat("a", 40)}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			root := f.pushedWork("wt", "feat/x")
			f.record(root, "feat/x")
			f.store.activity = []SessionActivity{{ID: testSession, WorkbenchID: testWorkbench, Title: "own", AgentCwd: root, ReportedAt: time.Now()}}
			heads := tc.arrange(t, f, root)
			wantBlocks(t, f, heads, tc.want)
			if !exists(root) || !f.branchExists("feat/x") {
				t.Fatal("the check removed something")
			}
		})
	}
}

// TestCloseReady_WorkedElsewhere: a worktree the session works in counts
// though the cleanup would never remove it (not the session's own, or the
// main folder): stopping the agent there strands its work all the same.
func TestCloseReady_WorkedElsewhere(t *testing.T) {
	cases := []struct {
		name  string
		where func(f *fixture) string
		dirty bool
		want  string
	}{
		{name: "main folder, clean", where: func(f *fixture) string { return f.repo }},
		{name: "main folder, unsaved changes", dirty: true, want: "uncommitted changes", where: func(f *fixture) string { return f.repo }},
		{name: "a foreign worktree, not merged", want: "not merged", where: func(f *fixture) string { return f.pushedWork("wt", "feat/x") }},
		{name: "another repository", want: "outside", where: func(f *fixture) string { return f.otherRepo("other") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			cwd := tc.where(f)
			if tc.dirty {
				writeFile(t, filepath.Join(cwd, "draft.txt"), "wip")
			}
			f.store.activity = []SessionActivity{{ID: testSession, WorkbenchID: testWorkbench, Title: "own", AgentCwd: cwd}}
			wantBlocks(t, f, nil, tc.want)
		})
	}
}

// TestCloseReady_UnknownPlace: a close that cannot say where the agent works
// is not ready: no hook has reported its folder, or the session was started in
// a plain folder, whose agent may work in any repository.
func TestCloseReady_UnknownPlace(t *testing.T) {
	t.Run("no folder reported", func(t *testing.T) {
		f := newFixture(t)
		f.pushedWork("wt", "feat/x") // not the session's own: no item judges it
		f.store.activity = []SessionActivity{{ID: testSession, WorkbenchID: testWorkbench, Title: "own"}}
		wantBlocks(t, f, nil, "where the session works is not known")
	})
	t.Run("a plain folder", func(t *testing.T) {
		f := newFixture(t)
		plain := filepath.Join(f.base, "plain")
		if err := os.MkdirAll(plain, 0o755); err != nil {
			t.Fatal(err)
		}
		f.store.folders[testWorkbench] = plain
		f.store.activity = []SessionActivity{{ID: testSession, WorkbenchID: testWorkbench, Title: "own", AgentCwd: f.repo}}
		wantBlocks(t, f, nil, "not in a repository")
	})
}

// wantBlocks runs CloseReady with the session's own terminal live and wants
// no block (want "") or one that says want.
func wantBlocks(t *testing.T, f *fixture, heads []string, want string) {
	t.Helper()
	blocks, err := CloseReady(context.Background(), f.deps(),
		Request{SessionID: testSession, WorkbenchID: testWorkbench, LiveSessions: []int64{testSession}}, heads)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(blocks, "; ")
	if (want == "") != (got == "") || !strings.Contains(got, want) {
		t.Fatalf("blocks = %q, want %q", got, want)
	}
}
