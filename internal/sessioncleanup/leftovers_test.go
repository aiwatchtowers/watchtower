package sessioncleanup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// leftoverNow is the leftover tests' clock: every mtime they set is
// relative to it, so L4 and modified_at never read the wall clock.
var leftoverNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// leftoverOld is an mtime well past leftoverQuiet.
var leftoverOld = leftoverNow.Add(-2 * time.Hour)

// newLeftoverFixture is a fixture on the leftover clock with an empty
// <repo>/.claude/worktrees; it returns that directory.
func newLeftoverFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	f.clock = func() time.Time { return leftoverNow }
	dir := filepath.Join(f.repo, ".claude", "worktrees")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return f, dir
}

// setMtime sets path's own mtime (a symlink's included) and, for a
// directory, every direct child's.
func setMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	ts := []unix.Timespec{unix.NsecToTimespec(at.UnixNano()), unix.NsecToTimespec(at.UnixNano())}
	set := func(p string) {
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, p, ts, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.IsDir() {
		des, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, de := range des {
			set(filepath.Join(path, de.Name()))
		}
	}
	set(path)
}

// leftoverDirAt makes dir/name holding one file, quiet since at.
func leftoverDirAt(t *testing.T, dir, name string, at time.Time) string {
	t.Helper()
	p := filepath.Join(dir, name)
	writeFile(t, filepath.Join(p, "notes.txt"), "kept by nobody\n")
	setMtime(t, p, at)
	return p
}

// formerWorktreeAt makes dir/name a former worktree: a .git file whose
// gitdir does not exist.
func formerWorktreeAt(t *testing.T, f *fixture, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	writeFile(t, filepath.Join(p, ".git"), "gitdir: "+filepath.Join(f.repo, ".git", "worktrees", name)+"\n")
	writeFile(t, filepath.Join(p, "work.txt"), "half done\n")
	setMtime(t, p, leftoverOld)
	return p
}

// leftoverOf is the plan's leftover item named name.
func leftoverOf(t *testing.T, p Plan, name string) Item {
	t.Helper()
	for _, it := range p.Items {
		if it.Kind == KindLeftover && it.Name == name {
			return it
		}
	}
	t.Fatalf("no leftover %s in %+v", name, p.Items)
	return Item{}
}

func leftoverCount(p Plan) int {
	n := 0
	for _, it := range p.Items {
		if it.Kind == KindLeftover {
			n++
		}
	}
	return n
}

func wantLeftover(t *testing.T, p Plan, name, action, reason, tag string) Item {
	t.Helper()
	it := leftoverOf(t, p, name)
	if it.Action != action || it.Reason != reason || it.Detail != tag {
		t.Fatalf("%s = %s/%s/%s, want %s/%s/%s", name, it.Action, it.Reason, it.Detail, action, reason, tag)
	}
	return it
}

func sweepPlan(t *testing.T, f *fixture) Plan {
	t.Helper()
	return f.plan(Request{Sweep: true})
}

// TestLeftovers_ListedWithTheirKinds: a folder and a file git does not
// list are offered with their tag, the newest mtime and the entry's
// identity in the key; a listed worktree, and the parent of a nested one,
// are no leftovers.
func TestLeftovers_ListedWithTheirKinds(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	wt := f.rootedWorktree(".claude/worktrees/agent-1", "wt/agent-1")
	nested := f.rootedWorktree(".claude/worktrees/group/wt", "wt/group")
	folder := leftoverDirAt(t, dir, "scratch", leftoverOld)
	newest := leftoverOld.Add(10 * time.Minute)
	setMtime(t, filepath.Join(folder, "notes.txt"), newest)
	file := filepath.Join(dir, "build.log")
	writeFile(t, file, "log\n")
	setMtime(t, file, leftoverOld)

	p := sweepPlan(t, f)
	if n := leftoverCount(p); n != 2 {
		t.Fatalf("%d leftovers, want 2: %+v", n, p.Items)
	}
	it := wantLeftover(t, p, "scratch", ActionRemove, ReasonLeftover, leftoverDir)
	if it.ModifiedAt != newest.Format(time.RFC3339) {
		t.Fatalf("modified_at %q, want the newest child's %s", it.ModifiedAt, newest.Format(time.RFC3339))
	}
	path, dev, ino, ok := parseLeftoverKey(it.Key)
	fi, err := os.Lstat(folder)
	if err != nil {
		t.Fatal(err)
	}
	wdev, wino, _ := identity(fi)
	if !ok || path != folder || dev != wdev || ino != wino {
		t.Fatalf("key %q, want %s with %d:%d", it.Key, folder, wdev, wino)
	}
	wantLeftover(t, p, "build.log", ActionRemove, ReasonLeftover, leftoverFile)
	for _, it := range p.Items {
		if it.Kind == KindLeftover && (it.Name == "agent-1" || it.Name == "group") {
			t.Fatalf("%s is git's: %+v", it.Name, it)
		}
	}
	wantItem(t, p, "worktree:"+wt, ActionRemove, "")
	wantItem(t, p, "worktree:"+nested, ActionRemove, "")
}

// TestLeftovers_KeyRoundTrip: the key carries device, inode and an
// absolute clean path (a ':' in it included); anything else is no key.
func TestLeftovers_KeyRoundTrip(t *testing.T) {
	t.Parallel()
	e := leftoverEntry{path: "/work/acme/.claude/worktrees/a:b", dev: 16777230, ino: 42}
	key := leftoverKey(e)
	if key != "leftover:16777230:42:/work/acme/.claude/worktrees/a:b" {
		t.Fatalf("key %q", key)
	}
	if path, dev, ino, ok := parseLeftoverKey(key); !ok || path != e.path || dev != e.dev || ino != e.ino {
		t.Fatalf("parsed %q %d %d %v", path, dev, ino, ok)
	}
	for _, bad := range []string{"worktree:/x", "leftover:/x", "leftover:1:2:relative", "leftover:a:2:/x",
		"leftover:1:2:/x/../y", "leftover:1:/x"} {
		if _, _, _, ok := parseLeftoverKey(bad); ok {
			t.Fatalf("%q parsed as a leftover key", bad)
		}
	}
}

// TestProj18_LeftoverWithGitDataIsKept (L2): a leftover with a .git
// folder, a .git file whose gitdir exists, or a .git file that cannot be
// parsed is kept, never offered.
func TestProj18_LeftoverWithGitDataIsKept(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	gitIn(t, dir, "init", "-q", "own-repo")
	setMtime(t, filepath.Join(dir, "own-repo"), leftoverOld)
	live := filepath.Join(dir, "points-home")
	writeFile(t, filepath.Join(live, ".git"), "gitdir: "+filepath.Join(f.repo, ".git")+"\n")
	setMtime(t, live, leftoverOld)
	rel := filepath.Join(dir, "points-relative")
	writeFile(t, filepath.Join(rel, ".git"), "gitdir: ../../../.git\n")
	setMtime(t, rel, leftoverOld)
	garbage := filepath.Join(dir, "garbage")
	writeFile(t, filepath.Join(garbage, ".git"), "not a gitdir line\n")
	setMtime(t, garbage, leftoverOld)

	p := sweepPlan(t, f)
	for _, name := range []string{"own-repo", "points-home", "points-relative", "garbage"} {
		wantLeftover(t, p, name, ActionKeep, ReasonLeftoverGitData, leftoverDir)
	}
}

// TestProj18_FormerWorktreeIsOffered: a worktree whose admin entry git
// pruned leaves a .git file pointing at nothing — offered, tagged as a
// former worktree.
func TestProj18_FormerWorktreeIsOffered(t *testing.T) {
	t.Parallel()
	f, _ := newLeftoverFixture(t)
	root := f.rootedWorktree(".claude/worktrees/agent-gone", "worktree-agent-gone")
	if err := os.RemoveAll(adminOf(t, root)); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.repo, "worktree", "prune")
	setMtime(t, root, leftoverOld)

	p := sweepPlan(t, f)
	wantLeftover(t, p, "agent-gone", ActionRemove, ReasonLeftover, leftoverFormer)
	if hasItem(p, "worktree:"+root) {
		t.Fatal("git still lists the pruned worktree")
	}
}

// TestLeftovers_KeptCatches: L1 a link, L3 a process or a session in it,
// L4 changed within the hour, L5 a FIFO — each kept with its reason.
func TestLeftovers_KeptCatches(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	target := leftoverDirAt(t, f.base, "elsewhere", leftoverOld)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	setMtime(t, link, leftoverOld)
	busy := leftoverDirAt(t, dir, "busy", leftoverOld)
	agent := leftoverDirAt(t, dir, "agent-in-it", leftoverOld)
	shell := leftoverDirAt(t, dir, "shell-in-it", leftoverOld)
	leftoverDirAt(t, dir, "fresh", leftoverNow.Add(-10*time.Minute))
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	setMtime(t, pipe, leftoverOld)
	f.procs.list = []Proc{{PID: 900, PPID: 1, UID: os.Getuid(), Start: "x", Exe: "/bin/zsh", Cwd: filepath.Join(busy, "sub")}}
	f.store.activity = []SessionActivity{
		{ID: 41, Title: "agent", AgentCwd: agent, ReportedAt: leftoverNow.Add(-time.Minute)},
		{ID: 42, Title: "shell", Kind: "shell", Folder: shell},
	}

	p := f.plan(Request{Sweep: true, LiveSessions: []int64{42}})
	wantLeftover(t, p, "link", ActionKeep, ReasonLeftoverSymlink, leftoverLink)
	wantLeftover(t, p, "busy", ActionKeep, ReasonProcessRunning, leftoverDir)
	wantLeftover(t, p, "agent-in-it", ActionKeep, ReasonSessionInIt, leftoverDir)
	wantLeftover(t, p, "shell-in-it", ActionKeep, ReasonSessionInIt, leftoverDir)
	wantLeftover(t, p, "fresh", ActionKeep, ReasonLeftoverRecent, leftoverDir)
	wantLeftover(t, p, "pipe", ActionKeep, ReasonLeftoverSpecial, leftoverFile)

	// A process of the owner whose cwd cannot be seen could be in any.
	f.procs.list = []Proc{{PID: 901, PPID: 1, UID: os.Getuid(), Start: "y", Exe: "/bin/zsh"}}
	f.store.activity = nil
	wantLeftover(t, sweepPlan(t, f), "busy", ActionKeep, ReasonProcessUnknown, leftoverDir)
}

// TestLeftovers_UnreadableDirIsANote: .claude/worktrees that cannot be
// read gives no leftover and a plan note; the worktrees are unaffected.
func TestLeftovers_UnreadableDirIsANote(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any directory")
	}
	f, dir := newLeftoverFixture(t)
	wt := f.worktree("hand-made", "feat/hand")
	leftoverDirAt(t, dir, "scratch", leftoverOld)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	p := sweepPlan(t, f)
	if n := leftoverCount(p); n != 0 {
		t.Fatalf("%d leftovers from an unreadable directory", n)
	}
	found := false
	for _, n := range p.Notes {
		found = found || strings.HasPrefix(n, "Couldn't read .claude/worktrees: ")
	}
	if !found {
		t.Fatalf("notes %q", p.Notes)
	}
	wantItem(t, p, "worktree:"+wt, ActionRemove, "")
}

// TestLeftovers_NoListingNoLeftovers: when `git worktree list` fails the
// plan cannot tell a leftover from a worktree: it fails, with no item.
func TestLeftovers_NoListingNoLeftovers(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	leftoverDirAt(t, dir, "scratch", leftoverOld)
	f.git = failGitOn("worktree", "list")
	res, err := PlanResult(context.Background(), f.deps(), Request{Sweep: true, WorkbenchID: testWorkbench})
	if err == nil || leftoverCount(res.Plan) != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

// recordingSizer answers each path from sizes (absent = unknown) and
// records the paths it was asked for.
type recordingSizer struct {
	mu    sync.Mutex
	sizes map[string]int64
	asked []string
}

func (s *recordingSizer) Size(_ context.Context, root string, _ time.Duration) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, root)
	n, ok := s.sizes[root]
	return n, ok
}

// TestLeftovers_SizeOverrunIsUnknown: a leftover is measured by its own
// path; a walk over budget leaves its size unknown and it is still
// offered. A kept leftover is not measured.
func TestLeftovers_SizeOverrunIsUnknown(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	small := leftoverDirAt(t, dir, "small", leftoverOld)
	leftoverDirAt(t, dir, "huge", leftoverOld)
	fresh := leftoverDirAt(t, dir, "fresh", leftoverNow)
	sizer := &recordingSizer{sizes: map[string]int64{small: 4096}}
	d := f.deps()
	d.Sizer = sizer
	res, err := PlanResult(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench})
	if err != nil {
		t.Fatal(err)
	}
	if it := leftoverOf(t, res.Plan, "small"); !it.BytesKnown || it.Bytes != 4096 {
		t.Fatalf("small %+v", it)
	}
	if it := wantLeftover(t, res.Plan, "huge", ActionRemove, ReasonLeftover, leftoverDir); it.BytesKnown {
		t.Fatalf("huge %+v", it)
	}
	for _, p := range sizer.asked {
		if p == fresh {
			t.Fatal("a kept leftover was measured")
		}
	}
	if !strings.Contains(res.Summary, "2 leftovers to remove") {
		t.Fatalf("summary %q", res.Summary)
	}
}

// TestProj18_LeftoversOnlyInTheSweep: a session's plan and the repository
// pass's evaluation never list a leftover; the owner's sweep does.
func TestProj18_LeftoversOnlyInTheSweep(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	leftoverDirAt(t, dir, "scratch", leftoverOld)
	if leftoverCount(sweepPlan(t, f)) != 1 {
		t.Fatal("the owner's sweep does not list the leftover")
	}
	for name, r := range map[string]Request{
		"session":    {SessionID: testSession},
		"repo pass":  {Sweep: true, repoPass: true},
		"pass batch": {Sweep: true, repoPass: true, onlyRoots: map[string]bool{}},
	} {
		if n := leftoverCount(f.plan(r)); n != 0 {
			t.Fatalf("%s: %d leftovers", name, n)
		}
	}
}

// TestProj18_AutomaticCleanupNeverRemovesALeftover: the automatic pass —
// its session part and its repository pass — removes a merged worktree
// under .claude/worktrees and leaves a quiet leftover beside it.
func TestProj18_AutomaticCleanupNeverRemovesALeftover(t *testing.T) {
	t.Parallel()
	a := newRepoPassFixture(t)
	root := a.mergedClaudeWork("agent-9f3c", "worktree-agent-9f3c")
	dir := filepath.Dir(root)
	old := a.clock().Add(-48 * time.Hour)
	folder := leftoverDirAt(t, dir, "scratch", old)
	file := filepath.Join(dir, "run.log")
	writeFile(t, file, "log\n")
	setMtime(t, file, old)
	a.endSession()
	now := time.Now()
	a.cands = []AutoCandidate{{SessionID: testSession, WorkbenchID: testWorkbench, FinishedAt: now.Add(-time.Minute)}}

	res, err := a.run(now)
	if err != nil || res.Applied != 1 || res.RepoChanged != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !a.gone(root) {
		t.Fatal("the merged worktree stayed: the pass did not run")
	}
	if !exists(folder) || !exists(file) {
		t.Fatal("the automatic cleanup removed a leftover")
	}
}

// TestLeftovers_ApplyRemovesTickedLeftovers: the ticked folder, file and
// former worktree go — no trash left, their sizes counted; an unticked one
// stays not_selected.
func TestLeftovers_ApplyRemovesTickedLeftovers(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	folder := leftoverDirAt(t, dir, "scratch", leftoverOld)
	file := filepath.Join(dir, "build.log")
	writeFile(t, file, "log\n")
	setMtime(t, file, leftoverOld)
	former := formerWorktreeAt(t, f, dir, "agent-gone")
	other := leftoverDirAt(t, dir, "other", leftoverOld)
	sizer := &recordingSizer{sizes: map[string]int64{folder: 1000, file: 10, former: 100, other: 1}}
	p := sweepPlan(t, f)
	keys := []string{leftoverOf(t, p, "scratch").Key, leftoverOf(t, p, "build.log").Key, leftoverOf(t, p, "agent-gone").Key}

	res := f.apply(Request{Sweep: true}, keys, func(d *Deps) { d.Sizer = sizer })
	for _, name := range []string{"scratch", "build.log", "agent-gone"} {
		if it := leftoverOf(t, res.Plan, name); !it.Done || it.Error != "" {
			t.Fatalf("%s %+v", name, it)
		}
	}
	for _, p := range []string{folder, file, former} {
		if exists(p) {
			t.Fatalf("%s stayed", p)
		}
	}
	wantLeftover(t, res.Plan, "other", ActionKeep, ReasonNotSelected, leftoverDir)
	if !exists(other) {
		t.Fatal("an unticked leftover went")
	}
	if left := leftoverTrashIn(t, dir); len(left) != 0 {
		t.Fatalf("trash left: %v", left)
	}
	if res.RemovedBytes != 1110 || !res.RemovedBytesKnown {
		t.Fatalf("removed %d known %v", res.RemovedBytes, res.RemovedBytesKnown)
	}
}

// leftoverTrashIn lists dir's entries with a trash name.
func leftoverTrashIn(t *testing.T, dir string) []string {
	t.Helper()
	names, err := readDirNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range names {
		if strings.Contains(n, trashInfix) {
			out = append(out, n)
		}
	}
	return out
}

// TestProj18_ReplacedLeftoverStays: the ticked key's device and inode are
// the owner's. An entry replaced before the tick (another inode at the
// path), or swapped in between the apply's re-check and its rename, stays
// as check_failed with the entry in place.
func TestProj18_ReplacedLeftoverStays(t *testing.T) {
	t.Parallel()
	t.Run("before the tick", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		path := leftoverDirAt(t, dir, "scratch", leftoverOld)
		key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
		replaceLeftover(t, path)

		res := f.apply(Request{Sweep: true}, []string{key}, nil)
		it := findItem(t, res.Plan, key)
		if it.Action != ActionKeep || it.Reason != ReasonCheckFailed || it.Detail != detailLeftoverReplaced || it.Done {
			t.Fatalf("%+v", it)
		}
		wantReplacement(t, path)
	})
	t.Run("between the re-check and the rename", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		path := leftoverDirAt(t, dir, "scratch", leftoverOld)
		key := leftoverOf(t, sweepPlan(t, f), "scratch").Key

		res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
			d.leftoverRenaming = func(p string) {
				if p == path {
					replaceLeftover(t, path)
				}
			}
		})
		it := findItem(t, res.Plan, key)
		if it.Action != ActionKeep || it.Reason != ReasonCheckFailed || it.Done || it.Error != "" {
			t.Fatalf("%+v", it)
		}
		wantReplacement(t, path)
		if left := leftoverTrashIn(t, dir); len(left) != 0 {
			t.Fatalf("trash left: %v", left)
		}
	})
}

// replaceLeftover puts another directory at path (another inode), quiet.
func replaceLeftover(t *testing.T, path string) {
	t.Helper()
	if err := os.Rename(path, path+"-moved-away"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(path, "someone-else.txt"), "new\n")
	setMtime(t, path, leftoverOld)
}

func wantReplacement(t *testing.T, path string) {
	t.Helper()
	if !exists(filepath.Join(path, "someone-else.txt")) || !exists(path+"-moved-away") {
		t.Fatal("the replacement or the original went")
	}
}

// onFirstRecheck is a Deps.rechecking that runs do once.
func onFirstRecheck(do func()) func() {
	var once sync.Once
	return func() { once.Do(do) }
}

// TestProj18_LeftoverThatBecameAWorktreeStays: a worktree git lists at the
// ticked path — added after the owner's plan, or between the apply's
// evaluation and its re-check — keeps the entry.
func TestProj18_LeftoverThatBecameAWorktreeStays(t *testing.T) {
	t.Parallel()
	for _, atRecheck := range []bool{false, true} {
		f, dir := newLeftoverFixture(t)
		path := filepath.Join(dir, "lane")
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		setMtime(t, path, leftoverOld)
		key := leftoverOf(t, sweepPlan(t, f), "lane").Key
		add := func() { gitIn(t, f.repo, "worktree", "add", "-q", "-b", "wt/lane", path, "main") }
		if !atRecheck {
			add()
		}
		res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
			if atRecheck {
				d.rechecking = onFirstRecheck(add)
			}
		})
		it := findItem(t, res.Plan, key)
		want := ReasonNotInPlan
		if atRecheck {
			want = ReasonCheckFailed
		}
		if it.Action != ActionKeep || it.Reason != want || it.Done {
			t.Fatalf("at re-check %v: %+v", atRecheck, it)
		}
		if !f.listsWorktree(path) || !exists(filepath.Join(path, "README.md")) {
			t.Fatalf("at re-check %v: the worktree went", atRecheck)
		}
	}
}

// TestProj18_LeftoverParentSwappedStays: .claude/worktrees turned into a
// link elsewhere after the plan — the ticked entry is not touched, nor is
// the one the link reaches.
func TestProj18_LeftoverParentSwappedStays(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	leftoverDirAt(t, dir, "scratch", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	moved := dir + "-real"
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.rechecking = onFirstRecheck(func() {
			if err := os.Rename(dir, moved); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(moved, dir); err != nil {
				t.Error(err)
			}
		})
	})
	it := findItem(t, res.Plan, key)
	if it.Action != ActionKeep || it.Reason != ReasonCheckFailed || it.Done {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(moved, "scratch", "notes.txt")) {
		t.Fatal("the entry went through the swapped parent")
	}
}

// TestProj18_LeftoverInUseAtApplyStays: a process started inside after the
// plan keeps the entry at the re-check (L3).
func TestProj18_LeftoverInUseAtApplyStays(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.rechecking = onFirstRecheck(func() {
			f.procs.list = []Proc{{PID: 77, PPID: 5, UID: os.Getuid(), Start: "s", Exe: "/usr/bin/make", Cwd: path}}
		})
	})
	it := findItem(t, res.Plan, key)
	if it.Action != ActionKeep || it.Reason != ReasonProcessRunning || it.Done {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(path, "notes.txt")) {
		t.Fatal("an entry in use went")
	}
}

// TestLeftovers_InterruptedRemovalIsOfferedAgain: a trash folder carrying
// the leftover marker, written a minute ago, is offered as an interrupted
// removal (exempt from L4); a trash-named folder without the marker, or
// with another body, is an ordinary leftover under L4.
func TestLeftovers_InterruptedRemovalIsOfferedAgain(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	minuteAgo := leftoverNow.Add(-time.Minute)
	trash := filepath.Join(dir, "scratch"+trashInfix+"0a1b2c3d4e5f6071")
	writeFile(t, filepath.Join(trash, "notes.txt"), "half deleted\n")
	writeFile(t, filepath.Join(trash, leftoverTrashMarker), leftoverTrashBody)
	setMtime(t, trash, minuteAgo)
	bare := filepath.Join(dir, "other"+trashInfix+"1111")
	writeFile(t, filepath.Join(bare, "notes.txt"), "x\n")
	setMtime(t, bare, minuteAgo)
	forged := filepath.Join(dir, "forged"+trashInfix+"2222")
	writeFile(t, filepath.Join(forged, leftoverTrashMarker), leftoverTrashBody+"extra\n")
	setMtime(t, forged, minuteAgo)

	p := sweepPlan(t, f)
	wantLeftover(t, p, filepath.Base(trash), ActionRemove, ReasonLeftover, leftoverInterrupted)
	wantLeftover(t, p, filepath.Base(bare), ActionKeep, ReasonLeftoverRecent, leftoverDir)
	wantLeftover(t, p, filepath.Base(forged), ActionKeep, ReasonLeftoverRecent, leftoverDir)

	key := leftoverOf(t, p, filepath.Base(trash)).Key
	res := f.apply(Request{Sweep: true}, []string{key}, nil)
	if it := findItem(t, res.Plan, key); !it.Done {
		t.Fatalf("%+v", it)
	}
	if exists(trash) || len(leftoverTrashIn(t, dir)) != 2 {
		t.Fatalf("trash %v", leftoverTrashIn(t, dir))
	}
}

// TestLeftovers_BuildTrashIsNotALeftoverTrash: the builds' trash marker
// does not make an interrupted leftover removal, and the build prune's
// recovery does not take a leftover's trash.
func TestLeftovers_BuildTrashIsNotALeftoverTrash(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	build := filepath.Join(dir, ".build"+trashInfix+"abc")
	writeFile(t, filepath.Join(build, trashMarker), trashMarkerOf(buildKinds[0]))
	setMtime(t, build, leftoverNow.Add(-time.Minute))
	wantLeftover(t, sweepPlan(t, f), filepath.Base(build), ActionKeep, ReasonLeftoverRecent, leftoverDir)

	ours := filepath.Join(dir, ".build"+trashInfix+"def")
	writeFile(t, filepath.Join(ours, leftoverTrashMarker), leftoverTrashBody)
	if _, _, ok := isTrashLeftover(ours, filepath.Base(ours), true); ok {
		t.Fatal("the build prune would take a leftover's trash")
	}
}

// TestLeftovers_FailedRenameLeavesTheEntry: a rename that fails (the
// folder is not writable) leaves the entry untouched and fails the item.
func TestLeftovers_FailedRenameLeavesTheEntry(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root renames anywhere")
	}
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	res := f.apply(Request{Sweep: true}, []string{key}, nil)
	it := findItem(t, res.Plan, key)
	if it.Done || !strings.HasPrefix(it.Error, "moving it aside: ") {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(path, "notes.txt")) || len(leftoverTrashIn(t, dir)) != 0 {
		t.Fatal("the entry was touched")
	}
}

// TestLeftovers_PartialRemoveFails: a delete that stops part-way fails the
// item and leaves the marked trash, which the next sweep offers again.
func TestLeftovers_PartialRemoveFails(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root deletes anything")
	}
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	locked := filepath.Join(path, "locked")
	writeFile(t, filepath.Join(locked, "file"), "x\n")
	setMtime(t, path, leftoverOld)
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	var trash string
	t.Cleanup(func() {
		if trash != "" {
			_ = os.Chmod(filepath.Join(trash, "locked"), 0o755)
		}
	})

	res := f.apply(Request{Sweep: true}, []string{key}, nil)
	it := findItem(t, res.Plan, key)
	if it.Done || !strings.HasPrefix(it.Error, "deleting: ") {
		t.Fatalf("%+v", it)
	}
	left := leftoverTrashIn(t, dir)
	if len(left) != 1 || exists(path) {
		t.Fatalf("trash %v", left)
	}
	trash = filepath.Join(dir, left[0])
	if !interruptedRemoval(trash) {
		t.Fatal("the trash carries no leftover marker")
	}
	wantLeftover(t, sweepPlan(t, f), left[0], ActionRemove, ReasonLeftover, leftoverInterrupted)
}

// TestLeftovers_SweepApplyOfAWorktreeLeavesLeftovers: naming only a
// worktree never reaches a leftover.
func TestLeftovers_SweepApplyOfAWorktreeLeavesLeftovers(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	wt := f.rootedWorktree(".claude/worktrees/agent-1", "wt/agent-1")
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	res := f.apply(Request{Sweep: true}, []string{"worktree:" + wt}, nil)
	wantLeftover(t, res.Plan, "scratch", ActionKeep, ReasonNotSelected, leftoverDir)
	if !exists(path) || exists(wt) {
		t.Fatal("the wrong item went")
	}
}

const leftoverPlanFixture = "testdata/leftover_plan.json"

// numberIdentities replaces each leftover key's device and inode with a
// stable placeholder numbered by first appearance (<dev1>, <ino1>, <ino2>,
// …): machine-independent, and two identities stay told apart.
func numberIdentities(s string) string {
	devs, inos := map[string]int{}, map[string]int{}
	number := func(m map[string]int, v string) int {
		if _, ok := m[v]; !ok {
			m[v] = len(m) + 1
		}
		return m[v]
	}
	return leftoverKeyIdentity.ReplaceAllStringFunc(s, func(k string) string {
		m := leftoverKeyIdentity.FindStringSubmatch(k)
		return fmt.Sprintf(`"leftover:<dev%d>:<ino%d>:`, number(devs, m[1]), number(inos, m[2]))
	})
}

var (
	leftoverKeyIdentity = regexp.MustCompile(`"leftover:(\d+):(\d+):`)
	fixtureCommitDate   = regexp.MustCompile(`"last_commit_at": "[^"]+"`)
)

// TestLeftoverPlanFixture writes the sweep plan the Desktop's leftover
// section decodes (testdata/leftover_plan.json, the Go↔Swift contract)
// from a real sweep over a test repository: one worktree under
// .claude/worktrees, a removable folder and file, a former worktree, an
// interrupted removal, and one kept leftover per catch L1–L5. The temp
// root reads <base>, the key identities <devN>/<inoN>, mtimes and the clock
// are fixed, sizes fixed or unknown; any other absolute path fails.
//
// Contract for the Desktop: on a plan row a leftover's detail is its tag
// (dir, file, link, former_worktree, interrupted_removal); on an apply's
// result rows it is words when the re-check kept it ("replaced since the
// check", "git lists a worktree there now", …) — the tag then comes from
// the plan row. The apply's stream shapes (listed, checked, sized,
// removing, removed, done) are pinned beside this file in
// leftover_apply.jsonl (cmd's TestCleanupCmd_LeftoverApplyStreamGolden).
//
//	go test ./internal/sessioncleanup -run TestLeftoverPlanFixture -update
func TestLeftoverPlanFixture(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	wt := f.rootedWorktree(".claude/worktrees/agent-live", "worktree-agent-live")
	setMtime(t, wt, leftoverOld)
	folder := leftoverDirAt(t, dir, "scratch", leftoverOld)
	file := filepath.Join(dir, "build.log")
	writeFile(t, file, "log\n")
	setMtime(t, file, leftoverOld)
	formerWorktreeAt(t, f, dir, "agent-gone")
	trash := filepath.Join(dir, "release-1"+trashInfix+"0a1b2c3d4e5f6071")
	writeFile(t, filepath.Join(trash, "notes.txt"), "half deleted\n")
	writeFile(t, filepath.Join(trash, leftoverTrashMarker), leftoverTrashBody)
	setMtime(t, trash, leftoverNow.Add(-time.Minute))
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	setMtime(t, link, leftoverOld)
	gitIn(t, dir, "init", "-q", "own-repo")
	setMtime(t, filepath.Join(dir, "own-repo"), leftoverOld)
	busy := leftoverDirAt(t, dir, "busy", leftoverOld)
	leftoverDirAt(t, dir, "fresh", leftoverNow.Add(-10*time.Minute))
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	setMtime(t, pipe, leftoverOld)
	f.procs.list = []Proc{{PID: 900, PPID: 1, UID: os.Getuid(), Start: "x", Exe: "/bin/zsh", Cwd: busy}}
	d := f.deps()
	d.Sizer = &recordingSizer{sizes: map[string]int64{wt: 2_000_000, folder: 120_000, file: 4096, trash: 900_000_000}}

	res, err := PlanResult(context.Background(), d, Request{Sweep: true, WorkbenchID: testWorkbench})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(string(body), f.base, "<base>")
	got = numberIdentities(got)
	got = fixtureCommitDate.ReplaceAllString(got, `"last_commit_at": "2026-11-01T10:00:00Z"`)
	got += "\n"
	if strings.Contains(got, `"/`) || strings.Contains(got, `:/`) {
		t.Fatalf("an absolute path was not normalised:\n%s", got)
	}
	if *updateReasonCodes {
		if err := os.WriteFile(leftoverPlanFixture, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(leftoverPlanFixture)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/sessioncleanup -run TestLeftoverPlanFixture -update)", err)
	}
	if string(want) != got {
		t.Fatalf("%s is stale: run go test ./internal/sessioncleanup -run TestLeftoverPlanFixture -update\ngot:\n%s", leftoverPlanFixture, got)
	}
}

// TestLeftovers_TrashSwappedForALinkDeletesNothingOutside: the moved
// folder replaced by a symlink to elsewhere right before its delete — the
// delete opens it without following, finds no folder, deletes nothing.
func TestLeftovers_TrashSwappedForALinkDeletesNothingOutside(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	leftoverDirAt(t, dir, "scratch", leftoverOld)
	outside := leftoverDirAt(t, f.base, "outside", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	var aside string
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.leftoverDeleting = func(trash string) {
			aside = trash + "-aside"
			if err := os.Rename(trash, aside); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(outside, trash); err != nil {
				t.Error(err)
			}
		}
	})
	it := findItem(t, res.Plan, key)
	if it.Done || !strings.HasPrefix(it.Error, "deleting: ") {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(outside, "notes.txt")) || !exists(filepath.Join(aside, "notes.txt")) {
		t.Fatal("the delete went through the swapped-in link")
	}
}

// TestLeftovers_DeleteNeverFollowsALink: a link inside a ticked leftover is
// unlinked; what it points at stays.
func TestLeftovers_DeleteNeverFollowsALink(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := filepath.Join(dir, "scratch")
	outside := leftoverDirAt(t, f.base, "outside", leftoverOld)
	writeFile(t, filepath.Join(path, "deep", "notes.txt"), "x\n")
	if err := os.Symlink(outside, filepath.Join(path, "deep", "out")); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	res := f.apply(Request{Sweep: true}, []string{key}, nil)
	if it := findItem(t, res.Plan, key); !it.Done {
		t.Fatalf("%+v", it)
	}
	if exists(path) || !exists(filepath.Join(outside, "notes.txt")) {
		t.Fatal("the leftover stayed, or what its link points at went")
	}
}

// registeringGit is the real git whose `git worktree list --porcelain`
// also reports extra once it is set: a `git worktree add` registering a
// path between the apply's re-check and its rename.
type registeringGit struct {
	SystemGit
	mu    sync.Mutex
	extra string
	// onList, when set, runs once on the next `git worktree list`.
	onList func()
}

func (g *registeringGit) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	listing := len(args) >= 3 && args[0] == "worktree" && args[1] == "list"
	g.mu.Lock()
	hook := g.onList
	if listing {
		g.onList = nil
	}
	g.mu.Unlock()
	if listing && hook != nil {
		hook()
	}
	out, code, err := g.SystemGit.RunGit(ctx, dir, bin, args...)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil && listing && g.extra != "" {
		out = append(out, g.extra...)
	}
	return out, code, err
}

// TestLeftovers_WorktreeAddedDuringTheRenameIsPutBack: git registers the
// path right before the rename — the moved entry goes back and is kept.
func TestLeftovers_WorktreeAddedDuringTheRenameIsPutBack(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "lane", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "lane").Key
	g := &registeringGit{}
	f.git = g
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.leftoverRenaming = func(string) {
			g.mu.Lock()
			defer g.mu.Unlock()
			// The case differs: git keeps the spelling it was given.
			g.extra = "worktree " + filepath.Join(dir, "LANE") + "\x00HEAD " + strings.Repeat("0", 40) + "\x00detached\x00\x00"
		}
	})
	it := findItem(t, res.Plan, key)
	if it.Action != ActionKeep || it.Reason != ReasonCheckFailed || it.Detail != detailLeftoverListed || it.Done {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(path, "notes.txt")) || len(leftoverTrashIn(t, dir)) != 0 {
		t.Fatal("the entry was not put back")
	}
}

// caseInsensitive: the filesystem under dir folds case (APFS's default).
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "case-probe")
	writeFile(t, probe, "x")
	defer os.Remove(probe)
	return exists(filepath.Join(dir, "CASE-PROBE"))
}

// TestLeftovers_CaseOnlyRenameStillKnowsTheWorktree: a nested worktree's
// group folder renamed in case only is still the parent git lists — never
// a leftover.
func TestLeftovers_CaseOnlyRenameStillKnowsTheWorktree(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	if !caseInsensitive(t, dir) {
		t.Skip("a case-sensitive filesystem")
	}
	f.rootedWorktree(".claude/worktrees/Lane/wt", "wt/lane")
	if err := os.Rename(filepath.Join(dir, "Lane"), filepath.Join(dir, "lane")); err != nil {
		t.Fatal(err)
	}
	setMtime(t, filepath.Join(dir, "lane"), leftoverOld)
	if n := leftoverCount(sweepPlan(t, f)); n != 0 {
		t.Fatalf("%d leftovers: the renamed parent was taken for one", n)
	}
}

// TestLeftovers_IdentityKnowsAnotherSpelling: a listed root spelled in
// another Unicode normalisation than the entry (equal on APFS, unequal as
// strings even ignoring case) is still the entry, by its identity.
func TestLeftovers_IdentityKnowsAnotherSpelling(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	nfc := filepath.Join(dir, "café")
	writeFile(t, filepath.Join(nfc, "wt", "x"), "x")
	nfd := filepath.Join(dir, "café")
	if !exists(nfd) {
		t.Skip("the filesystem does not fold Unicode normalisation")
	}
	fi, err := os.Lstat(nfc)
	if err != nil {
		t.Fatal(err)
	}
	list := []worktree{{Root: filepath.Join(nfd, "wt")}}
	k := newKnownPaths(list, os.Lstat)
	if k.spelled[nfc] {
		t.Fatal("the spellings compare equal as strings: the test proves nothing")
	}
	if !k.has(nfc, fi) {
		t.Fatal("the entry was not recognised as the listed root's parent")
	}
	if newKnownPaths([]worktree{{Root: filepath.Join(dir, "other", "wt")}}, os.Lstat).has(nfc, fi) {
		t.Fatal("an unrelated root matched")
	}
}

// TestLeftovers_GitdirIsReadAsGitReadsIt: the gitdir path runs to the end
// of the line, a trailing space included; a line without the exact
// "gitdir: " prefix is git data that cannot be parsed (L2).
func TestLeftovers_GitdirIsReadAsGitReadsIt(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	spaced := filepath.Join(f.base, "gd ")
	if err := os.Mkdir(spaced, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"space":    "gitdir: " + spaced + "\n",
		"no-space": "gitdir:" + filepath.Join(f.base, "missing") + "\n",
		"two-line": "gitdir: " + filepath.Join(f.base, "missing") + "\nmore\n",
	} {
		writeFile(t, filepath.Join(dir, name, ".git"), body)
		setMtime(t, filepath.Join(dir, name), leftoverOld)
	}
	crlf := filepath.Join(dir, "crlf")
	writeFile(t, filepath.Join(crlf, ".git"), "gitdir: "+filepath.Join(f.base, "missing")+"\r\n")
	setMtime(t, crlf, leftoverOld)

	p := sweepPlan(t, f)
	for _, name := range []string{"space", "no-space", "two-line"} {
		wantLeftover(t, p, name, ActionKeep, ReasonLeftoverGitData, leftoverDir)
	}
	wantLeftover(t, p, "crlf", ActionRemove, ReasonLeftover, leftoverFormer)
}

// TestLeftovers_FailedRemovalStopsTheApply: a leftover whose delete fails
// stops the apply, as a failed worktree removal does — the next ticked one
// is not attempted and stays.
func TestLeftovers_FailedRemovalStopsTheApply(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root deletes anything")
	}
	f, dir := newLeftoverFixture(t)
	first := filepath.Join(dir, "a-locked")
	writeFile(t, filepath.Join(first, "locked", "file"), "x\n")
	setMtime(t, first, leftoverOld)
	if err := os.Chmod(filepath.Join(first, "locked"), 0o555); err != nil {
		t.Fatal(err)
	}
	second := leftoverDirAt(t, dir, "b-next", leftoverOld)
	p := sweepPlan(t, f)
	keys := []string{leftoverOf(t, p, "a-locked").Key, leftoverOf(t, p, "b-next").Key}
	t.Cleanup(func() {
		for _, n := range leftoverTrashIn(t, dir) {
			_ = os.Chmod(filepath.Join(dir, n, "locked"), 0o755)
		}
	})

	res := f.apply(Request{Sweep: true}, keys, nil)
	if it := findItem(t, res.Plan, keys[0]); it.Done || !strings.HasPrefix(it.Error, "deleting: ") {
		t.Fatalf("first %+v", it)
	}
	if it := findItem(t, res.Plan, keys[1]); it.Done || it.Reason != ReasonNotAttempted {
		t.Fatalf("second %+v", it)
	}
	if !exists(filepath.Join(second, "notes.txt")) {
		t.Fatal("the apply went on after a failure")
	}
}

// TestLeftovers_TrashNameFitsTheNameLimit: the trash name stays within
// nameMax bytes, cut on a character boundary, its suffix whole.
func TestLeftovers_TrashNameFitsTheNameLimit(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"scratch", strings.Repeat("x", 250), strings.Repeat("é", 125)} {
		got := filepath.Base(trashName(filepath.Join("/work/acme", name)))
		if len(got) > nameMax || !utf8.ValidString(got) || !strings.Contains(got, trashInfix) {
			t.Fatalf("%d bytes %q", len(got), got)
		}
		if len(name) < 200 && !strings.HasPrefix(got, name+trashInfix) {
			t.Fatalf("a short name was cut: %q", got)
		}
	}
}

// TestLeftovers_LongNameIsRemovedAndRecovered: a 250-byte name is removed;
// one whose delete fails leaves a trash the next sweep still recognises.
func TestLeftovers_LongNameIsRemovedAndRecovered(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root deletes anything")
	}
	f, dir := newLeftoverFixture(t)
	long := leftoverDirAt(t, dir, strings.Repeat("a", 250), leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), filepath.Base(long)).Key
	if it := findItem(t, f.apply(Request{Sweep: true}, []string{key}, nil).Plan, key); !it.Done || exists(long) {
		t.Fatalf("%+v", it)
	}

	stuck := filepath.Join(dir, strings.Repeat("b", 250))
	writeFile(t, filepath.Join(stuck, "locked", "file"), "x\n")
	setMtime(t, stuck, leftoverOld)
	if err := os.Chmod(filepath.Join(stuck, "locked"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, n := range leftoverTrashIn(t, dir) {
			_ = os.Chmod(filepath.Join(dir, n, "locked"), 0o755)
		}
	})
	key = leftoverOf(t, sweepPlan(t, f), filepath.Base(stuck)).Key
	if it := findItem(t, f.apply(Request{Sweep: true}, []string{key}, nil).Plan, key); it.Error == "" {
		t.Fatalf("%+v", it)
	}
	left := leftoverTrashIn(t, dir)
	if len(left) != 1 {
		t.Fatalf("trash %v", left)
	}
	wantLeftover(t, sweepPlan(t, f), left[0], ActionRemove, ReasonLeftover, leftoverInterrupted)
}

// TestLeftovers_LinkedWorktreesDirIsANote: a .claude/worktrees that is a
// link lists nothing and says so in a note.
func TestLeftovers_LinkedWorktreesDirIsANote(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	target := leftoverDirAt(t, f.base, "elsewhere", leftoverOld)
	leftoverDirAt(t, target, "scratch", leftoverOld)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	p := sweepPlan(t, f)
	if leftoverCount(p) != 0 || !slices.Contains(p.Notes, noteLeftoversThroughLink) {
		t.Fatalf("items %+v notes %q", p.Items, p.Notes)
	}
}

// TestLeftovers_RelistKnowsAnotherSpellingAndALinkedPath: after the
// rename the re-list recognises the path in another Unicode normalisation
// or case, and through a symlinked parent; another name, or the same name
// in another directory, is not it.
func TestLeftovers_RelistKnowsAnotherSpellingAndALinkedPath(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	path := filepath.Join(dir, "café") // moved away: need not exist
	link := filepath.Join(filepath.Dir(dir), "linked-worktrees")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(dir), "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	for root, want := range map[string]bool{
		filepath.Join(dir, "café", "wt"): true,  // NFD, a parent of the root
		filepath.Join(dir, "CAFÉ"):        true,  // case
		filepath.Join(link, "café"):       true,  // through a link to the parent
		filepath.Join(dir, "cafe"):        false, // another name
		filepath.Join(other, "café"):      false, // another directory
	} {
		got, err := listedAt([]worktree{{Root: root}}, path, nil, false, os.Lstat)
		if err != nil || got != want {
			t.Fatalf("%q: %v (err %v), want %v", root, got, err, want)
		}
	}
}

// TestLeftovers_WorktreeAddedInAnotherNormalisationIsPutBack: git
// registers the path, spelled in NFD, right before the rename — the entry
// goes back.
func TestLeftovers_WorktreeAddedInAnotherNormalisationIsPutBack(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "café", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "café").Key
	g := &registeringGit{}
	f.git = g
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.leftoverRenaming = func(string) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.extra = "worktree " + filepath.Join(dir, "café") + "\x00HEAD " + strings.Repeat("0", 40) + "\x00detached\x00\x00"
		}
	})
	if it := findItem(t, res.Plan, key); it.Reason != ReasonCheckFailed || it.Detail != detailLeftoverListed {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(path, "notes.txt")) {
		t.Fatal("the entry was not put back")
	}
}

// TestLeftovers_FileSwappedDuringTheRelistStays: a loose file's trash
// replaced while `git worktree list` runs again is not unlinked.
func TestLeftovers_FileSwappedDuringTheRelistStays(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	file := filepath.Join(dir, "run.log")
	writeFile(t, file, "mine\n")
	setMtime(t, file, leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "run.log").Key
	g := &registeringGit{}
	f.git = g
	var trash, aside string
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.leftoverRenaming = func(string) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.onList = func() {
				names := leftoverTrashIn(t, dir)
				if len(names) != 1 {
					t.Errorf("trash %v", names)
					return
				}
				trash = filepath.Join(dir, names[0])
				aside = filepath.Join(f.base, "aside.log")
				if err := os.Rename(trash, aside); err != nil {
					t.Error(err)
				}
				writeFile(t, trash, "someone else's\n")
			}
		}
	})
	it := findItem(t, res.Plan, key)
	if it.Done || !strings.HasPrefix(it.Error, "deleting: ") {
		t.Fatalf("%+v", it)
	}
	if !exists(trash) || !exists(aside) {
		t.Fatal("the swapped-in file was unlinked")
	}
}

// TestLeftovers_ContainmentIsDecidedByIdentity: on a case-sensitive volume
// a registered Lane/wt is another folder than lane — simulated by an Lstat
// that gives Lane its own identity: lane is not known, Lane is.
func TestLeftovers_ContainmentIsDecidedByIdentity(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	lane := leftoverDirAt(t, dir, "lane", leftoverOld)
	distinct := leftoverDirAt(t, dir, "distinct", leftoverOld)
	registered := filepath.Join(dir, "Lane")
	lstat := func(p string) (fs.FileInfo, error) {
		if p == registered {
			return os.Lstat(distinct)
		}
		return os.Lstat(p)
	}
	k := newKnownPaths([]worktree{{Root: filepath.Join(registered, "wt")}}, lstat)
	fi, err := os.Lstat(lane)
	if err != nil {
		t.Fatal(err)
	}
	if k.has(lane, fi) {
		t.Fatal("a folder of another spelling and identity was taken for the registered one")
	}
	dfi, err := os.Lstat(distinct)
	if err != nil {
		t.Fatal(err)
	}
	if !k.has(registered, dfi) {
		t.Fatal("the registered folder was not known")
	}
	if q := filepath.Join(dir, "Other", "x"); insideByIdentity(q, resolvePath(q), lane, fi) {
		t.Fatal("a session folder elsewhere counted as inside")
	}
}

// TestLeftovers_SessionFolderInAnotherCaseIsInside: a live shell opened in
// the leftover, its folder spelled in another case, keeps it (L3) — by
// identity, on a filesystem that folds case.
func TestLeftovers_SessionFolderInAnotherCaseIsInside(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	if !caseInsensitive(t, dir) {
		t.Skip("a case-sensitive filesystem")
	}
	leftoverDirAt(t, dir, "shell-in-it", leftoverOld)
	f.store.activity = []SessionActivity{{ID: 42, Title: "shell", Kind: "shell", Folder: filepath.Join(dir, "SHELL-IN-IT", "sub")}}
	p := f.plan(Request{Sweep: true, LiveSessions: []int64{42}})
	wantLeftover(t, p, "shell-in-it", ActionKeep, ReasonSessionInIt, leftoverDir)
}

// TestLeftovers_EmptySealedFolderIsRemoved: an empty folder without any
// permission inside a ticked leftover is removed without being opened.
func TestLeftovers_EmptySealedFolderIsRemoved(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root opens anything")
	}
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	sealed := filepath.Join(path, "sealed")
	if err := os.Mkdir(sealed, 0o755); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	if err := os.Chmod(sealed, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, n := range leftoverTrashIn(t, dir) {
			_ = os.Chmod(filepath.Join(dir, n, "sealed"), 0o755)
		}
	})
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	if it := findItem(t, f.apply(Request{Sweep: true}, []string{key}, nil).Plan, key); !it.Done || exists(path) {
		t.Fatalf("%+v", it)
	}
}

// TestLeftovers_ForeignMarkerNamePutsTheEntryBack: a leftover holding its
// own entry of the marker's name cannot be marked — it goes back, nothing
// deleted, kept check_failed.
func TestLeftovers_ForeignMarkerNamePutsTheEntryBack(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	writeFile(t, filepath.Join(path, leftoverTrashMarker), "mine\n")
	setMtime(t, path, leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	it := findItem(t, f.apply(Request{Sweep: true}, []string{key}, nil).Plan, key)
	if it.Done || it.Error != "" || it.Reason != ReasonCheckFailed || it.Detail != detailMarkerTaken {
		t.Fatalf("%+v", it)
	}
	if !exists(filepath.Join(path, "notes.txt")) || !exists(filepath.Join(path, leftoverTrashMarker)) ||
		len(leftoverTrashIn(t, dir)) != 0 {
		t.Fatal("the entry was touched")
	}
}

// TestLeftovers_MountedVolumeInsideIsLeft: a child folder on another
// device is neither entered nor removed, and the delete fails saying so —
// simulated by giving removeAllAt another device for its folder.
func TestLeftovers_MountedVolumeInsideIsLeft(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	writeFile(t, filepath.Join(path, "volume", "data"), "x\n")
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino, _ := identity(fi)
	fd, err := openMovedDir(path, dev, ino)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	err = newAtDeleter().removeAllAt(fd, "scratch", false, dev+1)
	if !errors.Is(err, errMountInside) {
		t.Fatalf("err %v", err)
	}
	if !exists(filepath.Join(path, "volume", "data")) || exists(filepath.Join(path, "notes.txt")) {
		t.Fatal("the mount was entered, or the rest stayed")
	}
}

// TestLeftovers_BindMountIsNeverEntered: a child directory whose removal
// is refused other than for being non-empty (EBUSY: a mount point, a
// same-device bind mount) is neither opened nor emptied — the delete fails.
func TestLeftovers_BindMountIsNeverEntered(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	writeFile(t, filepath.Join(path, "bind", "data"), "x\n")
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino, _ := identity(fi)
	fd, err := openMovedDir(path, dev, ino)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	d := newAtDeleter()
	rmdir := d.rmdir
	d.rmdir = func(fd int, name string) error {
		if name == "bind" {
			return unix.EBUSY
		}
		return rmdir(fd, name)
	}
	if err := d.removeAllAt(fd, "scratch", false, dev); !errors.Is(err, unix.EBUSY) {
		t.Fatalf("err %v", err)
	}
	if !exists(filepath.Join(path, "bind", "data")) {
		t.Fatal("the busy directory was entered")
	}
}

// TestLeftovers_SessionFolderThroughALinkInAnotherCase: a live shell's
// folder reached through a symlinked prefix (another depth) and spelled in
// another case is inside the leftover, by the identity of its resolved
// path's ancestor.
func TestLeftovers_SessionFolderThroughALinkInAnotherCase(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	if !caseInsensitive(t, dir) {
		t.Skip("a case-sensitive filesystem")
	}
	entry := leftoverDirAt(t, dir, "shell-in-it", leftoverOld)
	if err := os.Mkdir(filepath.Join(entry, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.base, "L")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(link, "SHELL-IN-IT", "sub")
	fi, err := os.Lstat(entry)
	if err != nil {
		t.Fatal(err)
	}
	if pathWithin(folder, entry) || pathWithin(resolvePath(folder), entry) {
		t.Fatal("the spelling already matches: the test proves nothing")
	}
	if !insideByIdentity(folder, resolvePath(folder), entry, fi) {
		t.Fatal("the folder through the link was not found inside")
	}
}

// TestLeftovers_FoldNameFoldsCase: names compare by Unicode case folding,
// not by lowering — final sigma and long s fold too.
func TestLeftovers_FoldNameFoldsCase(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{"\u03c2", "\u03c3"}, {"\u017f", "s"}} {
		lowered := [2]string{strings.ToLower(pair[0]), strings.ToLower(pair[1])}
		if lowered[0] == lowered[1] {
			t.Fatalf("ToLower equates %q and %q: the test proves nothing", pair[0], pair[1])
		}
	}
	for _, pair := range [][2]string{{"\u03a3", "\u03c3"}, {"\u03c2", "\u03c3"}, {"\u017f", "s"}, {"Lane", "lane"},
		{"caf\u00e9", "CAFE\u0301"}} {
		if foldName(pair[0]) != foldName(pair[1]) {
			t.Fatalf("%q and %q do not fold together", pair[0], pair[1])
		}
	}
	if foldName("lane") == foldName("lame") {
		t.Fatal("different names folded together")
	}
}

// TestLeftovers_RelistOtherSpellingOfAnotherFolderIsNotIt: after the
// move, a registered Lane/wt dismisses the moved lane only on a
// case-sensitive volume and only when Lane was recorded before the move
// as an entry of its own and still is that entry. A Lane recreated after
// the move (never recorded, or recorded as another identity), any answer
// on a case-insensitive volume, or Lane absent stays "listed" (put back).
func TestLeftovers_RelistOtherSpellingOfAnotherFolderIsNotIt(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	other := leftoverDirAt(t, dir, "other", leftoverOld)
	recreated := leftoverDirAt(t, dir, "recreated", leftoverOld)
	ofi, err := os.Lstat(other)
	if err != nil {
		t.Fatal(err)
	}
	odev, oino, _ := identity(ofi)
	path := filepath.Join(dir, "lane")
	registered := filepath.Join(dir, "Lane")
	list := []worktree{{Root: filepath.Join(registered, "wt")}}
	as := func(target string) func(string) (fs.FileInfo, error) {
		return func(p string) (fs.FileInfo, error) {
			if p == registered {
				if target == "" {
					return nil, fs.ErrNotExist
				}
				return os.Lstat(target)
			}
			return os.Lstat(p)
		}
	}
	recorded := map[string][2]uint64{"Lane": {odev, oino}}
	for _, c := range []struct {
		name          string
		alternates    map[string][2]uint64
		caseSensitive bool
		lane          string
		want          bool
	}{
		{"recorded, still that entry, case-sensitive", recorded, true, other, false},
		{"recreated after the move: never recorded", nil, true, recreated, true},
		{"recreated after the move: another identity", recorded, true, recreated, true},
		{"case-insensitive volume", recorded, false, other, true},
		{"gone", recorded, true, "", true},
	} {
		got, err := listedAt(list, path, c.alternates, c.caseSensitive, as(c.lane))
		if err != nil || got != c.want {
			t.Fatalf("%s: %v (err %v), want %v", c.name, got, err, c.want)
		}
	}
}

// TestLeftovers_DistinctSpellingsAreRecorded: the entries of other
// spellings of a name are recorded with their identity; the entry itself
// and unrelated names are not. On a volume that folds case there are none.
func TestLeftovers_DistinctSpellingsAreRecorded(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	lane := leftoverDirAt(t, dir, "lane", leftoverOld)
	leftoverDirAt(t, dir, "lame", leftoverOld)
	fi, err := os.Lstat(lane)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino, _ := identity(fi)
	got, err := distinctSpellings(lane, dev, ino)
	if err != nil {
		t.Fatal(err)
	}
	if caseInsensitive(t, dir) {
		if len(got) != 0 {
			t.Fatalf("other spellings on a case-insensitive volume: %v", got)
		}
		return
	}
	upper := leftoverDirAt(t, dir, "Lane", leftoverOld)
	ufi, _ := os.Lstat(upper)
	udev, uino, _ := identity(ufi)
	if got, _ = distinctSpellings(lane, dev, ino); len(got) != 1 || got["Lane"] != [2]uint64{udev, uino} {
		t.Fatalf("recorded %v", got)
	}
}

// TestLeftovers_NameRecreatedAfterTheMoveKeepsTheTrash: git registers LANE
// and something recreates that name right after the move (a volume that
// folds case): the re-list never dismisses it, so the trash is not
// deleted — the move back is refused by the new entry and the item fails.
func TestLeftovers_NameRecreatedAfterTheMoveKeepsTheTrash(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	if !caseInsensitive(t, dir) {
		t.Skip("a case-sensitive filesystem")
	}
	leftoverDirAt(t, dir, "lane", leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "lane").Key
	g := &registeringGit{}
	f.git = g
	upper := filepath.Join(dir, "LANE")
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.leftoverRenaming = func(string) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.extra = "worktree " + filepath.Join(upper, "wt") + "\x00HEAD " + strings.Repeat("0", 40) + "\x00detached\x00\x00"
			g.onList = func() { writeFile(t, filepath.Join(upper, "wt", "README.md"), "new\n") }
		}
	})
	it := findItem(t, res.Plan, key)
	if it.Done {
		t.Fatalf("%+v", it)
	}
	left := leftoverTrashIn(t, dir)
	if len(left) != 1 || !exists(filepath.Join(dir, left[0], "notes.txt")) {
		t.Fatalf("the trash was deleted: %v", left)
	}
	if !exists(filepath.Join(upper, "wt", "README.md")) {
		t.Fatal("the recreated entry went")
	}
}

// TestLeftovers_MarkerIsWrittenWhole: the marker appears under its name
// only by a rename of the fully written temporary file — never partial —
// and no temporary file is left; an existing marker of ours is kept, a
// foreign one refused.
func TestLeftovers_MarkerIsWrittenWhole(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	fd, err := unix.Open(path, dirOpenFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	marker := filepath.Join(path, leftoverTrashMarker)
	err = markAt(fd, func() {
		if exists(marker) {
			t.Error("the marker name exists before the rename")
		}
		if tmp, _ := filepath.Glob(marker + ".tmp-*"); len(tmp) != 1 {
			t.Errorf("temporary files %v", tmp)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != leftoverTrashBody {
		t.Fatalf("marker %q, %v", body, err)
	}
	if tmp, _ := filepath.Glob(marker + ".tmp-*"); len(tmp) != 0 {
		t.Fatalf("temporary files left: %v", tmp)
	}
	if err := markAt(fd, nil); err != nil {
		t.Fatalf("our own marker refused: %v", err)
	}
	writeFile(t, marker, "someone's\n")
	if err := markAt(fd, nil); !errors.Is(err, errMarkerTaken) {
		t.Fatalf("a foreign marker: %v", err)
	}
}

// TestLeftovers_MountedVolumeInsideFailsTheItem: a ticked leftover with a
// mounted volume inside (the device seam) ends failed with "a mounted
// volume is inside"; the volume's content stays, the rest goes, and the
// marked trash is offered again.
func TestLeftovers_MountedVolumeInsideFailsTheItem(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "scratch", leftoverOld)
	writeFile(t, filepath.Join(path, "volume", "data"), "on the volume\n")
	writeFile(t, filepath.Join(path, "other", "x"), "x\n")
	setMtime(t, path, leftoverOld)
	key := leftoverOf(t, sweepPlan(t, f), "scratch").Key
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.leftoverMounted = func(rel string, _ unix.Stat_t, _ uint64) bool { return filepath.Base(rel) == "volume" }
	})
	it := findItem(t, res.Plan, key)
	if it.Done || !strings.Contains(it.Error, "a mounted volume is inside") {
		t.Fatalf("%+v", it)
	}
	left := leftoverTrashIn(t, dir)
	if len(left) != 1 {
		t.Fatalf("trash %v", left)
	}
	trash := filepath.Join(dir, left[0])
	if !exists(filepath.Join(trash, "volume", "data")) || !interruptedRemoval(trash) {
		t.Fatal("the volume's content or the marker went")
	}
	if exists(filepath.Join(trash, "notes.txt")) || exists(filepath.Join(trash, "other")) {
		t.Fatal("the rest of the leftover stayed")
	}
}

// TestLeftovers_SessionFolderIsResolvedOnce: a live session's folder is
// resolved once per evaluation, however many leftovers L3 looks at.
func TestLeftovers_SessionFolderIsResolvedOnce(t *testing.T) {
	t.Parallel()
	_, dir := newLeftoverFixture(t)
	first := leftoverDirAt(t, dir, "first", leftoverOld)
	second := leftoverDirAt(t, dir, "second", leftoverOld)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	b := &builder{}
	if got := b.resolvedFolder(42, link); got != first {
		t.Fatalf("resolved %q", got)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	if got := b.resolvedFolder(42, link); got != first {
		t.Fatalf("resolved again: %q", got)
	}
}

// TestLeftovers_WorkbenchFolderInItIsKept (final review F1): an entry that
// is a workbench folder, or holds one, is kept as W1 keeps a worktree — in
// the plan and in the apply's re-check of a ticked one.
func TestLeftovers_WorkbenchFolderInItIsKept(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	is := leftoverDirAt(t, dir, "bench-is-it", leftoverOld)
	holds := leftoverDirAt(t, dir, "bench-in-it", leftoverOld)
	writeFile(t, filepath.Join(holds, "proj", "main.go"), "package main\n")
	setMtime(t, holds, leftoverOld)
	f.store.extraFolders = []string{is, filepath.Join(holds, "proj")}
	p := sweepPlan(t, f)
	wantLeftover(t, p, "bench-is-it", ActionKeep, ReasonWorkbenchFolder, leftoverDir)
	wantLeftover(t, p, "bench-in-it", ActionKeep, ReasonWorkbenchFolder, leftoverDir)

	f.store.extraFolders = nil
	key := leftoverOf(t, sweepPlan(t, f), "bench-is-it").Key
	res := f.apply(Request{Sweep: true}, []string{key}, func(d *Deps) {
		d.rechecking = onFirstRecheck(func() { f.store.extraFolders = []string{is} })
	})
	if it := findItem(t, res.Plan, key); it.Done || it.Reason != ReasonWorkbenchFolder || !exists(is) {
		t.Fatalf("%+v", it)
	}
}

// TestLeftovers_ClaudeHomeIsKept (final review F1): an entry under the
// owner's ~/.claude, or one ~/.claude leads into, is kept claude_home; an
// unknown home directory keeps every entry check_failed.
func TestLeftovers_ClaudeHomeIsKept(t *testing.T) {
	t.Parallel()
	t.Run("the entry is under ~/.claude", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		leftoverDirAt(t, dir, "scratch", leftoverOld)
		f.home = func() (string, error) { return f.repo, nil } // ~/.claude is <repo>/.claude
		wantLeftover(t, sweepPlan(t, f), "scratch", ActionKeep, ReasonClaudeHome, leftoverDir)
	})
	t.Run("~/.claude is inside the entry", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		path := leftoverDirAt(t, dir, "scratch", leftoverOld)
		writeFile(t, filepath.Join(path, "dot-claude", "settings.json"), "{}\n")
		setMtime(t, path, leftoverOld)
		home := filepath.Join(f.base, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(path, "dot-claude"), filepath.Join(home, ".claude")); err != nil {
			t.Fatal(err)
		}
		f.home = func() (string, error) { return home, nil }
		wantLeftover(t, sweepPlan(t, f), "scratch", ActionKeep, ReasonClaudeHome, leftoverDir)
	})
	t.Run("the home directory is unknown", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		leftoverDirAt(t, dir, "scratch", leftoverOld)
		f.home = func() (string, error) { return "", errors.New("no home") }
		wantLeftover(t, sweepPlan(t, f), "scratch", ActionKeep, ReasonCheckFailed, leftoverDir)
	})
}

// TestLeftovers_WorktreePathWithANewlineIsKnown (final review F2): git
// lists a worktree whose path holds a newline — read whole (-z), it is a
// worktree, never a leftover.
func TestLeftovers_WorktreePathWithANewlineIsKnown(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	root := filepath.Join(dir, "two\nlines")
	gitIn(t, f.repo, "worktree", "add", "-q", "-b", "feat/nl", root, "main")
	setMtime(t, root, leftoverOld)
	p := sweepPlan(t, f)
	if n := leftoverCount(p); n != 0 {
		t.Fatalf("%d leftover(s): %+v", n, p.Items)
	}
	if !hasItem(p, "worktree:"+root) {
		t.Fatalf("the worktree is not listed whole: %+v", p.Items)
	}
}

// TestParseWorktrees_FailsClosed (final review F2): output that is not
// whole records yields no list at all.
func TestParseWorktrees_FailsClosed(t *testing.T) {
	t.Parallel()
	good := "worktree /r\x00HEAD " + strings.Repeat("a", 40) + "\x00branch refs/heads/main\x00\x00" +
		"worktree /r/.claude/worktrees/a\nb\x00HEAD " + strings.Repeat("b", 40) + "\x00locked why\nnot\x00\x00"
	list, err := parseWorktrees([]byte(good))
	if err != nil || len(list) != 2 || !list[0].Main || list[0].Branch != "main" ||
		list[1].Root != "/r/.claude/worktrees/a\nb" || !list[1].Locked {
		t.Fatalf("list %+v, err %v", list, err)
	}
	for name, bad := range map[string]string{
		"empty":             "",
		"cut mid-record":    good[:len(good)-1],
		"cut mid-field":     good[:len(good)-5],
		"newline format":    "worktree /r\nHEAD " + strings.Repeat("a", 40) + "\n\n",
		"field first":       "HEAD " + strings.Repeat("a", 40) + "\x00worktree /r\x00\x00",
		"relative root":     "worktree r\x00\x00",
		"record not closed": "worktree /r\x00worktree /s\x00\x00",
	} {
		if list, err := parseWorktrees([]byte(bad)); !errors.Is(err, errWorktreeListParse) || list != nil {
			t.Errorf("%s: list %+v, err %v", name, list, err)
		}
	}
}

// TestLeftovers_GitdirThroughALinkIsGitData (final review F4): a relative
// gitdir through a symlink and ".." is resolved as git resolves it (the
// link first): git data that exists there keeps the entry (L2), where a
// lexical join would have called it a former worktree.
func TestLeftovers_GitdirThroughALinkIsGitData(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	elsewhere := filepath.Join(f.base, "elsewhere")
	if err := os.MkdirAll(filepath.Join(elsewhere, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(elsewhere, "gd"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "lane")
	writeFile(t, filepath.Join(path, ".git"), "gitdir: l/../gd\n")
	if err := os.Symlink(filepath.Join(elsewhere, "sub"), filepath.Join(path, "l")); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	wantLeftover(t, sweepPlan(t, f), "lane", ActionKeep, ReasonLeftoverGitData, leftoverDir)

	// The same pointer whose target is gone everywhere is a former worktree.
	if err := os.Remove(filepath.Join(elsewhere, "gd")); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	wantLeftover(t, sweepPlan(t, f), "lane", ActionRemove, ReasonLeftover, leftoverFormer)
}

// TestLeftovers_AgentCwdInAnotherSpellingIsInside (final review F5): an
// agent whose reported cwd names the leftover in another case or Unicode
// normalisation keeps it (L3), as a live session's folder does.
func TestLeftovers_AgentCwdInAnotherSpellingIsInside(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	leftoverDirAt(t, dir, "agent-in-it", leftoverOld)
	leftoverDirAt(t, dir, "café", leftoverOld)
	f.store.activity = []SessionActivity{
		{ID: 41, Title: "agent", AgentCwd: filepath.Join(dir, "AGENT-IN-IT", "sub"), ReportedAt: leftoverNow.Add(-time.Minute)},
		{ID: 43, Title: "nfd", AgentCwd: filepath.Join(dir, "café"), ReportedAt: leftoverNow.Add(-time.Minute)},
	}
	p := sweepPlan(t, f)
	wantLeftover(t, p, "agent-in-it", ActionKeep, ReasonSessionInIt, leftoverDir)
	wantLeftover(t, p, "café", ActionKeep, ReasonSessionInIt, leftoverDir)
}

// TestLeftovers_UnmarkableTrashIsPutBack (final review F6): a trash folder
// the marker cannot be written into (any error, not only a foreign marker)
// is moved back untouched and kept check_failed — nothing is deleted.
func TestLeftovers_UnmarkableTrashIsPutBack(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	f, dir := newLeftoverFixture(t)
	path := filepath.Join(dir, "sealed")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	if err := os.Chmod(path, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(path, 0o755)
		for _, n := range leftoverTrashIn(t, dir) {
			_ = os.Chmod(filepath.Join(dir, n), 0o755)
		}
	})
	key := leftoverOf(t, sweepPlan(t, f), "sealed").Key
	it := findItem(t, f.apply(Request{Sweep: true}, []string{key}, nil).Plan, key)
	if it.Done || it.Error != "" || it.Reason != ReasonCheckFailed || !strings.HasPrefix(it.Detail, "marking it for removal: ") {
		t.Fatalf("%+v", it)
	}
	if !exists(path) || len(leftoverTrashIn(t, dir)) != 0 {
		t.Fatal("the entry was not put back")
	}
}

// TestLeftovers_ClaudeHomeInAnotherSpellingIsKept (residual R2): ~/.claude
// spelled in another case, or reached through a link to such a spelling,
// still holds the leftovers under it.
func TestLeftovers_ClaudeHomeInAnotherSpellingIsKept(t *testing.T) {
	t.Parallel()
	upper := func(f *fixture) string { return filepath.Join(f.base, strings.ToUpper(filepath.Base(f.repo))) }
	t.Run("another case", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		leftoverDirAt(t, dir, "scratch", leftoverOld)
		f.home = func() (string, error) { return upper(f), nil }
		wantLeftover(t, sweepPlan(t, f), "scratch", ActionKeep, ReasonClaudeHome, leftoverDir)
	})
	t.Run("a link to another case", func(t *testing.T) {
		t.Parallel()
		f, dir := newLeftoverFixture(t)
		if !caseInsensitive(t, dir) {
			t.Skip("a case-sensitive filesystem: the link to another case would dangle")
		}
		leftoverDirAt(t, dir, "scratch", leftoverOld)
		home := filepath.Join(f.base, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(upper(f), ".claude"), filepath.Join(home, ".claude")); err != nil {
			t.Fatal(err)
		}
		f.home = func() (string, error) { return home, nil }
		wantLeftover(t, sweepPlan(t, f), "scratch", ActionKeep, ReasonClaudeHome, leftoverDir)
	})
}

// TestLeftovers_WorkbenchFolderNowALinkIsKept (residual R3): a workbench
// folder inside a leftover that was moved away and replaced by a link
// keeps the leftover by its stored spelling.
func TestLeftovers_WorkbenchFolderNowALinkIsKept(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "lane", leftoverOld)
	moved := filepath.Join(f.base, "moved-proj")
	writeFile(t, filepath.Join(moved, "main.go"), "package main\n")
	if err := os.Symlink(moved, filepath.Join(path, "proj")); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	f.store.extraFolders = []string{filepath.Join(path, "proj")}
	wantLeftover(t, sweepPlan(t, f), "lane", ActionKeep, ReasonWorkbenchFolder, leftoverDir)
}

// TestLeftovers_AgentCwdThroughALinkIsInside (residual R4): an agent cwd
// reported inside a leftover through a link that leads out of it keeps the
// leftover by the spelling it reported.
func TestLeftovers_AgentCwdThroughALinkIsInside(t *testing.T) {
	t.Parallel()
	f, dir := newLeftoverFixture(t)
	path := leftoverDirAt(t, dir, "lane", leftoverOld)
	out := filepath.Join(f.base, "out", "deep", "er")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(path, "link")); err != nil {
		t.Fatal(err)
	}
	setMtime(t, path, leftoverOld)
	f.store.activity = []SessionActivity{
		{ID: 41, Title: "agent", AgentCwd: filepath.Join(path, "link"), ReportedAt: leftoverNow.Add(-time.Minute)},
	}
	wantLeftover(t, sweepPlan(t, f), "lane", ActionKeep, ReasonSessionInIt, leftoverDir)
}
