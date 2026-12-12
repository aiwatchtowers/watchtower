package sessioncleanup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

const outcomeGroupsFixture = "testdata/outcome_groups.json"

// TestCloseOutcomeGroupsCoverEveryReasonCode: testdata/outcome_groups.json —
// read by the Desktop's SessionAutoCleanupOutcome twin test too — gives
// every reason code of reason_codes.json a group, names no other code, and
// GroupOf answers each code's group from it.
func TestCloseOutcomeGroupsCoverEveryReasonCode(t *testing.T) {
	var codes struct {
		ReasonCodes []string `json:"reason_codes"`
	}
	readJSON(t, reasonCodesFixture, &codes)
	groups := map[string]CloseGroup{}
	readJSON(t, outcomeGroupsFixture, &groups)
	if len(groups) != len(codes.ReasonCodes) {
		t.Fatalf("%s has %d codes, %s %d", outcomeGroupsFixture, len(groups), reasonCodesFixture, len(codes.ReasonCodes))
	}
	for _, code := range codes.ReasonCodes {
		g, ok := groups[code]
		if !ok {
			t.Fatalf("%s gives %s no group", outcomeGroupsFixture, code)
		}
		if !slices.Contains([]CloseGroup{GroupKeptOnPurpose, GroupNotOurs, GroupCouldNot}, g) {
			t.Fatalf("%s: unknown group %q", code, g)
		}
		if got := GroupOf(code); got != g {
			t.Errorf("GroupOf(%s) = %s, the fixture says %s", code, got, g)
		}
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestGroupOfUnknownIsCouldNot(t *testing.T) {
	for _, code := range []string{"", "a_code_of_a_later_version"} {
		if g := GroupOf(code); g != GroupCouldNot {
			t.Errorf("GroupOf(%q) = %s, want could_not", code, g)
		}
	}
}

// Removed items and items that were never the session's leave a close
// clean, with nothing listed as kept.
func TestCloseOutcome_CleanWhenOnlyNotOurs(t *testing.T) {
	res := Result{Plan: Plan{Items: []Item{
		{Kind: KindWorktree, Name: "/w/a", Action: ActionRemove, Done: true},
		{Kind: KindBranch, Name: "main", Action: ActionKeep, Reason: ReasonDefaultBranch},
		{Kind: KindWorktree, Name: "/w/b", Action: ActionKeep, Reason: ReasonNotThisSession},
	}}}
	clean, kept := CloseOutcome(res)
	if !clean || len(kept) != 0 {
		t.Fatalf("clean %v, kept %+v", clean, kept)
	}
}

// Kept-on-purpose and could-not items are listed, in plan order; not-ours
// and removed ones are left out. An error is could not even on a done item,
// and a removal left pending is could not.
func TestCloseOutcome_KeptListsKeptOnPurposeAndCouldNot(t *testing.T) {
	res := Result{Plan: Plan{Items: []Item{
		{Kind: KindWorktree, Name: "/w/dirty", Action: ActionKeep, Reason: ReasonUncommittedChanges, Detail: "2 files"},
		{Kind: KindBranch, Name: "main", Action: ActionKeep, Reason: ReasonDefaultBranch},
		{Kind: KindBranch, Name: "feat/x", Action: ActionRemove, Reason: ReasonGitRefused, Error: "branch is locked"},
		{Kind: KindBranch, Name: "feat/y", Action: ActionRemove, Done: true, Error: "config section stayed"},
		{Kind: KindWorktree, Name: "/w/pending", Action: ActionRemove},
		{Kind: KindWorktree, Name: "/w/gone", Action: ActionRemove, Done: true},
	}}}
	clean, kept := CloseOutcome(res)
	want := []KeptItem{
		// Free-form detail and errors stay on the tower (phoneDetail).
		{Kind: "worktree", Name: "/w/dirty", Reason: ReasonUncommittedChanges},
		{Kind: "branch", Name: "feat/x", Reason: ReasonGitRefused},
		{Kind: "branch", Name: "feat/y"},
		{Kind: "worktree", Name: "/w/pending"},
	}
	if clean || !slices.Equal(kept, want) {
		t.Fatalf("clean %v, kept %+v, want %+v", clean, kept, want)
	}
	if clean, _ := CloseOutcome(Result{Plan: Plan{Items: []Item{}}}); !clean {
		t.Fatal("an empty result is not clean")
	}
	onlyPurpose := Result{Plan: Plan{Items: []Item{{Kind: KindWorktree, Name: "/w", Action: ActionKeep, Reason: ReasonUnpushedCommits}}}}
	if clean, kept := CloseOutcome(onlyPurpose); clean || len(kept) != 1 {
		t.Fatalf("a kept-on-purpose item: clean %v, kept %+v", clean, kept)
	}
}

// ApplyClose re-reads the host's live runs at the re-check: a session the
// host started after LiveSessions was read keeps its worktree, and nothing
// of it is removed. The request is the Desktop's: no item filter, terminate
// on, RequireEnded off.
func TestApplyClose_RechecksLiveRuns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	f.store.activity = []SessionActivity{{ID: testSession, WorkbenchID: testWorkbench, Title: "Ship it", AgentCwd: root, Finished: true}}
	var reads atomic.Int32
	liveNow := func(context.Context) ([]int64, error) {
		reads.Add(1)
		return []int64{testSession}, nil
	}
	res, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, liveNow)
	if err != nil {
		t.Fatalf("ApplyClose: %v", err)
	}
	if reads.Load() == 0 {
		t.Fatal("the apply never re-read the live runs")
	}
	it := findItem(t, res.Plan, "worktree:"+root)
	if it.Done || it.Action != ActionKeep || (it.Reason != ReasonSessionInIt && it.Reason != ReasonProcessRunning) {
		t.Fatalf("worktree %+v, want kept for the live session", it)
	}
	if !exists(root) {
		t.Fatal("the live session's worktree was removed")
	}
	if clean, kept := CloseOutcome(res); clean || len(kept) == 0 {
		t.Fatalf("clean %v, kept %+v", clean, kept)
	}
}

// ApplyClose with nobody live removes the session's pushed work: the plan
// runs without an item filter.
func TestApplyClose_RemovesCleanWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	none := func(context.Context) ([]int64, error) { return nil, nil }
	res, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, none)
	if err != nil {
		t.Fatalf("ApplyClose: %v", err)
	}
	if exists(root) {
		t.Fatalf("the pushed worktree stayed: %+v", res.Plan.Items)
	}
	if clean, kept := CloseOutcome(res); !clean {
		t.Fatalf("kept %+v", kept)
	}
}

// TestLiveRows_HostNotRunningIsNoRun: only a host with no socket file or
// nothing listening is no live run.
func TestLiveRows_HostNotRunningIsNoRun(t *testing.T) {
	for name, cause := range map[string]error{
		"no socket file":    &net.OpError{Op: "dial", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ENOENT}},
		"nothing listening": &net.OpError{Op: "dial", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}},
	} {
		live, err := LiveRows(nil, fmt.Errorf("%w: dial session host: %w", sessionstart.ErrHostNotRunning, cause))
		if err != nil || len(live) != 0 {
			t.Fatalf("%s: %v, %v", name, live, err)
		}
	}
}

// TestLiveRows_OtherFailuresAreErrors: any other failure, a host's own
// included, is an error (the caller then applies nothing).
func TestLiveRows_OtherFailuresAreErrors(t *testing.T) {
	for name, err := range map[string]error{
		"handshake timeout":  fmt.Errorf("%w: session host hello: %w", sessionstart.ErrHostNotRunning, context.DeadlineExceeded),
		"protocol refusal":   fmt.Errorf("%w: %w", sessionstart.ErrHostNotRunning, sessionhost.ErrHostV1),
		"list failed":        errors.New("listing the session host: broken"),
		"refusal not a dial": fmt.Errorf("listing the session host: %w", syscall.ECONNREFUSED),
	} {
		if _, got := LiveRows(nil, err); got == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestLiveRows_RunsBecomeRows.
func TestLiveRows_RunsBecomeRows(t *testing.T) {
	live, err := LiveRows(map[int64]time.Time{4: {}, 9: {}}, nil)
	if err != nil || !live[4] || !live[9] || len(live) != 2 {
		t.Fatalf("runs: %v, %v", live, err)
	}
}

// ApplyClose prunes the build output of the worktrees it keeps for their
// work, as the Desktop delete's unnamed apply does: the closed row is
// being deleted, so the session ended (PROJ-18 build prune).
func TestApplyClose_PrunesKeptWorktreesBuild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root, builds := f.unpushedWithBuild()
	writeFile(t, filepath.Join(root, "notes.txt"), "untracked\n")
	f.store.activity = append(f.store.activity, SessionActivity{ID: testSession, WorkbenchID: testWorkbench,
		Title: "the session", DeleteRequested: true})
	none := func(context.Context) ([]int64, error) { return nil, nil }

	res, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, none)

	if err != nil {
		t.Fatalf("ApplyClose: %v", err)
	}
	it := wantResultItem(t, res, "worktree:"+root, ActionKeep, ReasonUncommittedChanges, false)
	if len(it.BuildsRemoved) != len(builds) {
		t.Fatalf("builds removed %v, want %v", it.BuildsRemoved, builds)
	}
	for _, b := range builds {
		if exists(b) {
			t.Fatalf("%s is still there", b)
		}
	}
	if !exists(filepath.Join(root, "notes.txt")) {
		t.Fatal("the kept work went")
	}
}

// A kept item's detail reaches the phone only as a fixed tag: a process's
// executable path, a catch's error text and an item's Error never do.
func TestCloseOutcome_DetailIsOnlyAFixedTag(t *testing.T) {
	const exe = "/Users/someone/repo/.build/debug/App" // leak-check:allow
	res := Result{Plan: Plan{Items: []Item{
		{Kind: KindProcess, Name: "App", Detail: exe, Action: ActionRemove, Error: "exec: \"kill\": executable file not found in $PATH"},
		{Kind: KindWorktree, Name: "wt", Action: ActionKeep, Reason: ReasonCheckFailed,
			Detail: "exit status 128: fatal: not a git repository: " + exe},
		{Kind: KindLeftover, Name: "notes", Action: ActionKeep, Reason: ReasonCheckFailed, Detail: detailLeftoverReplaced},
		{Kind: KindLeftover, Name: "old", Action: ActionKeep, Reason: ReasonCheckFailed, Detail: leftoverDir},
	}}}

	_, kept := CloseOutcome(res)

	want := []string{"", "", detailLeftoverReplaced, leftoverDir}
	if len(kept) != len(want) {
		t.Fatalf("kept %+v", kept)
	}
	for i, k := range kept {
		if k.Detail != want[i] {
			t.Errorf("item %d detail %q, want %q", i, k.Detail, want[i])
		}
	}
}

// A session of a workbench whose folder is outside any git repository, with
// no worktree placed or recorded, has nothing to clean: ApplyClose is clean
// (the hub deletes the row), not the planner's "not in a git repository"
// error after the agent was stopped. A folder that is missing, a placed
// worktree or a recorded one still fails closed.
func TestApplyClose_NonGitFolderIsClean(t *testing.T) {
	t.Parallel()
	none := func(context.Context) ([]int64, error) { return nil, nil }
	plain := func(t *testing.T, f *fixture) string {
		t.Helper()
		dir := filepath.Join(f.base, "notes")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		f.store.folders[testWorkbench] = dir
		return dir
	}
	t.Run("clean", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		plain(t, f)
		res, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, none)
		if err != nil {
			t.Fatalf("ApplyClose: %v", err)
		}
		if clean, kept := CloseOutcome(res); !clean {
			t.Fatalf("kept %+v", kept)
		}
	})
	t.Run("clean without git", func(t *testing.T) {
		// A plain folder needs no git binary (spec §4.3 step 6).
		t.Parallel()
		f := newFixture(t)
		plain(t, f)
		f.git = noGit{t}
		res, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, none)
		if err != nil {
			t.Fatalf("ApplyClose: %v", err)
		}
		if clean, kept := CloseOutcome(res); !clean {
			t.Fatalf("kept %+v", kept)
		}
	})
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture, dir string)
	}{
		{"missing folder", func(t *testing.T, f *fixture, dir string) {
			f.store.folders[testWorkbench] = filepath.Join(dir, "gone")
		}},
		{"placed worktree", func(t *testing.T, f *fixture, dir string) {
			f.store.session.PlacedCwd, f.store.session.PlacedBranch = filepath.Join(dir, "wt"), "feat/x"
		}},
		{"recorded worktree", func(t *testing.T, f *fixture, dir string) {
			f.record(filepath.Join(dir, "wt"), "feat/x")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.setup(t, f, plain(t, f))
			if _, err := ApplyClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench}, none); err == nil {
				t.Fatal("ApplyClose cleaned a scope it could not verify")
			}
		})
	}
}

// A .git lookup that fails for any reason but "does not exist" (EACCES, a
// broken mount) is not proof of no repository: the folder is not plain.
func TestPlainFolder_LookupErrorIsNotPlain(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	absent := func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist }
	if !plainFolder(dir, absent) {
		t.Fatal("a folder with no .git anywhere is plain")
	}
	denied := func(p string) (os.FileInfo, error) {
		if filepath.Dir(p) == filepath.Dir(dir) {
			return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.EACCES}
		}
		return nil, fs.ErrNotExist
	}
	if plainFolder(dir, denied) {
		t.Fatal("an unreadable .git above the folder read as no repository")
	}
	if plainFolder(filepath.Join(dir, "gone"), absent) {
		t.Fatal("a missing folder is not plain")
	}
}

// The saved folder is a link to a directory inside the repository: the
// repository is found through the link, so the close plans it instead of
// answering clean.
func TestNonGitClose_SymlinkIntoARepositoryIsNotPlain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sub := filepath.Join(f.repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.base, "linked")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	f.store.folders[testWorkbench] = link
	ok, err := nonGitClose(context.Background(), f.deps(), Request{SessionID: testSession, WorkbenchID: testWorkbench})
	if err != nil {
		t.Fatalf("nonGitClose: %v", err)
	}
	if ok {
		t.Fatal("a link into a repository read as a plain folder")
	}
}
