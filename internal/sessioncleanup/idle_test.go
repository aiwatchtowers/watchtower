package sessioncleanup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

var idleNow = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

// idleTree is a worktree root with a linked-worktree admin dir, every
// timestamp a week old.
type idleTree struct {
	t           *testing.T
	root, admin string
	store       *fakeStore
}

func newIdleTree(t *testing.T) *idleTree {
	t.Helper()
	base := t.TempDir()
	tr := &idleTree{t: t, root: filepath.Join(base, "wt"), admin: filepath.Join(base, "admin"), store: &fakeStore{}}
	for _, d := range []string{tr.root, filepath.Join(tr.admin, "logs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"HEAD", "index", "logs/HEAD"} {
		tr.write(filepath.Join(tr.admin, f), "x")
		tr.touch(filepath.Join(tr.admin, f), idleNow.Add(-7*24*time.Hour))
	}
	tr.touch(tr.root, idleNow.Add(-7*24*time.Hour))
	return tr
}

func (tr *idleTree) write(path, body string) {
	tr.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *idleTree) touch(path string, at time.Time) {
	tr.t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		tr.t.Fatal(err)
	}
}

// swiftBuild makes <root>/<rel> a SwiftPM build folder, old.
func (tr *idleTree) swiftBuild(rel string) string {
	tr.t.Helper()
	dir := filepath.Join(tr.root, rel)
	tr.write(filepath.Join(dir, "workspace-state.json"), "{}")
	tr.touch(dir, idleNow.Add(-7*24*time.Hour))
	return dir
}

func (tr *idleTree) deps() Deps {
	return Deps{DB: tr.store, Clock: func() time.Time { return idleNow }}
}

func (tr *idleTree) activity() time.Time {
	tr.t.Helper()
	at, err := lastActivity(context.Background(), tr.deps(), tr.root, tr.admin)
	if err != nil {
		tr.t.Fatalf("lastActivity: %v", err)
	}
	return at
}

func (tr *idleTree) idle() bool {
	return isIdle(context.Background(), tr.deps(), tr.root, tr.admin)
}

func TestIdle_QuietWorktreeIsIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	tr.swiftBuild("WatchtowerDesktop/.build")
	if !tr.idle() {
		t.Fatal("a week-old worktree is not idle")
	}
	if got, want := tr.activity(), idleNow.Add(-7*24*time.Hour); !got.Equal(want) {
		t.Fatalf("activity = %v, want %v", got, want)
	}
}

func TestIdle_EachAdminFileMovesActivity(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"HEAD", "index", "logs/HEAD"} {
		tr := newIdleTree(t)
		recent := idleNow.Add(-time.Hour)
		tr.touch(filepath.Join(tr.admin, f), recent)
		if tr.idle() || !tr.activity().Equal(recent) {
			t.Fatalf("%s moved to %v: idle=%v activity=%v", f, recent, tr.idle(), tr.activity())
		}
	}
}

func TestIdle_LedgerSightingMovesActivity(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	recent := idleNow.Add(-2 * time.Hour)
	tr.store.lastSeen = map[string]time.Time{tr.root: recent}
	if tr.idle() || !tr.activity().Equal(recent) {
		t.Fatalf("a ledger sighting at %v: idle=%v activity=%v", recent, tr.idle(), tr.activity())
	}
	tr.store.lastSeen = map[string]time.Time{tr.root: idleNow.Add(-10 * 24 * time.Hour)}
	if !tr.idle() {
		t.Fatal("an old ledger sighting keeps the worktree busy")
	}
}

func TestIdle_UnreadableLedgerIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	tr.store.seenErr = errors.New("database is locked")
	if tr.idle() {
		t.Fatal("an unreadable ledger read as idle")
	}
	if at, err := lastActivity(context.Background(), tr.deps(), tr.root, tr.admin); err == nil || !at.Equal(idleNow) {
		t.Fatalf("lastActivity = %v, %v; want now and an error", at, err)
	}
}

func TestIdle_BuildFolderAtAnyDepthMovesActivity(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild("WatchtowerDesktop/.build")
	recent := idleNow.Add(-time.Hour)
	tr.touch(build, recent)
	if tr.idle() || !tr.activity().Equal(recent) {
		t.Fatalf("a nested build folder touched: idle=%v activity=%v", tr.idle(), tr.activity())
	}
}

func TestIdle_NestedIncrementalBuildCountsAsActivity(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild("WatchtowerDesktop/.build")
	deep := filepath.Join(build, "x", "y", "z")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	old := idleNow.Add(-7 * 24 * time.Hour)
	for _, d := range []string{build, filepath.Join(build, "x"), filepath.Join(build, "x", "y")} {
		tr.touch(d, old)
	}
	recent := idleNow.Add(-26 * time.Hour)
	tr.touch(deep, recent)
	if tr.idle() || !tr.activity().Equal(recent) {
		t.Fatalf("yesterday's incremental build in .build/x/y/z: idle=%v activity=%v", tr.idle(), tr.activity())
	}
}

func TestIdle_BuildWalkStopsAtTheActivityDepth(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild(".build")
	dir := build
	for i := 1; i <= buildActivityDepth+1; i++ {
		dir = filepath.Join(dir, "d"+strconv.Itoa(i))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := idleNow.Add(-7 * 24 * time.Hour)
	// d1..d8 old; d9 (too deep) recent.
	for d := filepath.Dir(dir); d != build; d = filepath.Dir(d) {
		tr.touch(d, old)
	}
	tr.touch(build, old)
	tr.touch(dir, idleNow.Add(-time.Minute))
	if !tr.idle() {
		t.Fatal("a directory deeper than buildActivityDepth counted")
	}
	tr.touch(filepath.Dir(dir), idleNow.Add(-time.Minute))
	if tr.idle() {
		t.Fatalf("the directory at depth %d did not count", buildActivityDepth)
	}
}

func TestIdle_FetchedPackageDirsAreIgnored(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild(".build")
	for _, name := range []string{"checkouts", "repositories", "artifacts", "SourcePackages"} {
		d := filepath.Join(build, name, "pkg")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		tr.touch(d, idleNow.Add(-time.Minute))
		tr.touch(filepath.Dir(d), idleNow.Add(-time.Minute))
	}
	tr.touch(build, idleNow.Add(-7*24*time.Hour)) // creating the folders moved it
	if !tr.idle() {
		t.Fatal("a fetched-package directory counted as activity")
	}
}

func TestIdle_FilesInsideBuildAreNotStatted(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild(".build")
	f := filepath.Join(build, "log.txt")
	tr.write(f, "x")
	tr.touch(f, idleNow.Add(-time.Minute))
	tr.touch(build, idleNow.Add(-7*24*time.Hour))
	if !tr.idle() {
		t.Fatal("a file's mtime counted; only directories are stat-ed")
	}
}

func TestIdle_UnreadableStatIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	if err := os.Remove(filepath.Join(tr.admin, "HEAD")); err != nil {
		t.Fatal(err)
	}
	if tr.idle() {
		t.Fatal("a missing admin HEAD read as idle")
	}
	at, err := lastActivity(context.Background(), tr.deps(), tr.root, tr.admin)
	if err == nil || !at.Equal(idleNow) {
		t.Fatalf("lastActivity = %v, %v; want now and an error", at, err)
	}

	tr = newIdleTree(t)
	if os.Getuid() != 0 {
		build := tr.swiftBuild(".build")
		sub := filepath.Join(build, "x")
		if err := os.MkdirAll(filepath.Join(sub, "y"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sub, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })
		if tr.idle() {
			t.Fatal("an unreadable build sub-directory read as idle")
		}
	}
}

func TestIdle_MissingIndexAndLogAreNoActivity(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	for _, f := range []string{"index", "logs/HEAD"} {
		if err := os.Remove(filepath.Join(tr.admin, f)); err != nil {
			t.Fatal(err)
		}
	}
	if !tr.idle() {
		t.Fatal("a worktree with no index and no reflog is never idle")
	}
}

func TestIdle_BudgetOverrunIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild(".build")
	for i := 0; i < 2*nestedClockEvery; i++ {
		d := filepath.Join(build, "d"+strconv.Itoa(i))
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		tr.touch(d, idleNow.Add(-7*24*time.Hour))
	}
	at, err := lastActivityWithin(context.Background(), tr.deps(), tr.root, tr.admin, -time.Second)
	if err == nil || !at.Equal(idleNow) {
		t.Fatalf("over budget: %v, %v; want now and an error", at, err)
	}
	if _, err := lastActivity(context.Background(), tr.deps(), tr.root, tr.admin); err != nil {
		t.Fatalf("within budget: %v", err)
	}
}

func TestIdle_CancelledContextIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Enough entries for the walk to look at the context.
	build := tr.swiftBuild(".build")
	for i := 0; i < 2*nestedClockEvery; i++ {
		if err := os.Mkdir(filepath.Join(build, "d"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if isIdle(ctx, tr.deps(), tr.root, tr.admin) {
		t.Fatal("a cancelled walk read as idle")
	}
}

func TestIdle_IdleForBoundary(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	tr.touch(filepath.Join(tr.admin, "HEAD"), idleNow.Add(-idleFor+time.Second))
	if tr.idle() {
		t.Fatal("just under idleFor read as idle")
	}
	tr.touch(filepath.Join(tr.admin, "HEAD"), idleNow.Add(-idleFor))
	if !tr.idle() {
		t.Fatal("exactly idleFor is not idle")
	}
	tr.touch(filepath.Join(tr.admin, "HEAD"), idleNow.Add(time.Hour)) // clock skew: the future
	if tr.idle() {
		t.Fatal("a stamp in the future read as idle")
	}
}

func TestProj18_LanguageServerDoesNotKeepTheWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	uid := os.Getuid()
	servers := []Proc{
		{PID: 601, PPID: 77, UID: uid, Exe: "/opt/homebrew/bin/gopls", Cwd: root},
		{PID: 602, PPID: 1, UID: uid, Exe: filepath.Join(root, ".build", "bin", "sourcekit-lsp"), Cwd: root},
		{PID: 603, PPID: 1, UID: uid, Exe: "/usr/bin/clangd", Cwd: root},
		{PID: 604, PPID: 1, UID: uid, Exe: "/x/rust-analyzer", Cwd: root},
		{PID: 605, PPID: 1, UID: uid, Exe: "/x/jdtls", Cwd: root},
		{PID: 606, PPID: 1, UID: uid, Exe: "/x/lua-language-server", Cwd: root},
		{PID: 607, PPID: 1, UID: uid, Exe: "/x/zls", Cwd: root},
	}
	for _, p := range servers {
		f.procs.list = []Proc{p}
		wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
		f.procs.list = []Proc{p}
		wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionRemove, "")
	}
	f.procs.list = servers
	p := f.plan(Request{})
	for _, it := range p.Items {
		if it.Kind == KindProcess {
			t.Fatalf("a language server is planned for a signal: %+v", it)
		}
	}
	if len(f.procs.terminated) != 0 {
		t.Fatalf("a plan signalled %v", f.procs.terminated)
	}

	// Under node or python, or with an unknown executable, it still keeps the worktree.
	for _, p := range []Proc{
		{PID: 610, PPID: 1, UID: uid, Exe: "/usr/local/bin/node", Cwd: root, Name: "tsserver"},
		{PID: 611, PPID: 1, UID: uid, Exe: "/usr/bin/python3", Cwd: root, Name: "pylsp"},
		{PID: 612, PPID: 1, UID: uid, Name: "gopls", Cwd: root}, // comm alone is never trusted
	} {
		f.procs.list = []Proc{p}
		wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonProcessRunning)
	}
}

func TestProj18_LanguageServerIsNeverAnOrphanToSignal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	uid := os.Getuid()
	orphans, blockers := OrphansIn([]Proc{
		{PID: 1, PPID: 1, UID: uid, Exe: filepath.Join(root, "bin", "gopls"), Cwd: root},
	}, []string{root}, 99)
	if len(orphans) != 0 || len(blockers) != 0 {
		t.Fatalf("orphans %v blockers %v; want neither", orphans, blockers)
	}
}

// dtHub is DTServiceHub as ps spells it; dtHubLsof as the production scan
// (lsof txt) reports it, through the framework's Versions symlink.
const (
	dtHub     = "/Applications/Xcode.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Resources/DTServiceHub"
	dtHubLsof = "/Applications/Xcode.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Versions/A/Resources/DTServiceHub"
)

// #2693: an Xcode helper daemon left behind by xcodebuild (DTServiceHub,
// reparented to launchd with its cwd in the worktree) neither keeps the
// worktree nor is signalled; the same name outside Xcode's bundle still
// keeps it.
func TestProj18_XcodeHelperDoesNotKeepTheWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	uid := os.Getuid()
	helpers := []Proc{
		{PID: 701, PPID: 1, UID: uid, Exe: dtHub, Cwd: root},
		{PID: 703, PPID: 1, UID: uid, Exe: dtHubLsof, Cwd: root},
		// matched cleaned: `..` that lands in an Xcode bundle
		{PID: 704, PPID: 1, UID: uid, Exe: "/Applications/Acme.app/../Xcode.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Versions/A/Resources/DTServiceHub", Cwd: root},
		{PID: 702, PPID: 1, UID: uid, Exe: "/Applications/Xcode-beta.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Resources/DTServiceHub", Cwd: root},
	}
	for _, p := range helpers {
		f.procs.list = []Proc{p}
		wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
		f.procs.list = []Proc{p}
		wantItem(t, f.plan(Request{Sweep: true}), "worktree:"+root, ActionRemove, "")
	}
	f.procs.list = helpers
	for _, it := range f.plan(Request{}).Items {
		if it.Kind == KindProcess {
			t.Fatalf("an Xcode helper is planned for a signal: %+v", it)
		}
	}
	if len(f.procs.terminated) != 0 {
		t.Fatalf("a plan signalled %v", f.procs.terminated)
	}

	// Any other DTServiceHub follows the ordinary process rules: here each
	// is a blocker, so it keeps the worktree.
	for _, p := range []Proc{
		{PID: 710, PPID: 77, UID: uid, Exe: filepath.Join(root, "bin", "DTServiceHub"), Cwd: root},
		{PID: 711, PPID: 1, UID: uid, Exe: "/Applications/Xcode.app/Contents/Developer/usr/bin/xcodebuild", Cwd: root},
		{PID: 712, PPID: 1, UID: uid, Name: "DTServiceHub", Cwd: root},
		// a live parent: not left behind
		{PID: 713, PPID: 77, UID: uid, Exe: dtHubLsof, Cwd: root},
		// another app's bundle, or a look-alike path in an Xcode bundle
		{PID: 714, PPID: 1, UID: uid, Exe: "/Applications/Acme.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Resources/DTServiceHub", Cwd: root},
		{PID: 715, PPID: 1, UID: uid, Exe: "/Applications/Xcode.app/Contents/MacOS/DTServiceHub", Cwd: root},
		{PID: 717, PPID: 1, UID: uid, Exe: "/Applications/Xcode.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Versions/A/B/Resources/DTServiceHub", Cwd: root},
		// matched cleaned: `..` leaves the Xcode bundle for another
		{PID: 718, PPID: 1, UID: uid, Exe: "/Applications/Xcode.app/../Acme.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Versions/A/Resources/DTServiceHub", Cwd: root},
		// another user's helper is not the owner's leftover
		{PID: 721, PPID: 1, UID: uid + 1, Exe: dtHubLsof, Cwd: root},
		{PID: 719, PPID: 1, UID: uid, Exe: "/opt/Xcode/.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Versions/A/Resources/DTServiceHub", Cwd: root},
		// an Xcode bundle inside the worktree (with a parent, so a blocker, not an orphan)
		{PID: 716, PPID: 77, UID: uid, Exe: filepath.Join(root, "Xcode.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Resources/DTServiceHub"), Cwd: root},
	} {
		f.procs.list = []Proc{p}
		wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonProcessRunning)
	}
}

func TestProj18_XcodeHelperIsNeverAnOrphanToSignal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	uid := os.Getuid()
	orphans, blockers := OrphansIn([]Proc{
		{PID: 2, PPID: 1, UID: uid, Exe: dtHub, Cwd: root},
		{PID: 4, PPID: 1, UID: uid, Exe: dtHubLsof, Cwd: root},
	}, []string{root}, 99)
	if len(orphans) != 0 || len(blockers) != 0 {
		t.Fatalf("orphans %v blockers %v; want neither", orphans, blockers)
	}
	// Built or unpacked inside the worktree it is that worktree's own orphan.
	inside := Proc{PID: 3, PPID: 1, UID: uid, Exe: filepath.Join(root, "Xcode.app/Contents/SharedFrameworks/DVTInstrumentsFoundation.framework/Resources/DTServiceHub"), Cwd: root}
	if orphans, _ := OrphansIn([]Proc{inside}, []string{root}, 99); len(orphans) != 1 {
		t.Fatalf("orphans %v; want the in-worktree helper", orphans)
	}
}

// The automatic apply (NoTerminate) removes the worktree with the helper
// still alive in it and signals nothing.
func TestProj18_XcodeHelperDoesNotHoldTheAutomaticApply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	helper := Proc{PID: 720, PPID: 1, UID: os.Getuid(), Start: "Mon Dec  7 23:31:51 2026",
		Exe: dtHubLsof, Cwd: root}
	f.procs.list = []Proc{helper}
	res := f.apply(Request{NoTerminate: true}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	if exists(root) {
		t.Fatal("the worktree stays")
	}
	if len(f.procs.terminated) != 0 {
		t.Fatalf("the apply signalled %v", f.procs.terminated)
	}
}

func TestIdle_ExpiredBudgetOnATinyTreeIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	tr.swiftBuild(".build")
	at, err := lastActivityWithin(context.Background(), tr.deps(), tr.root, tr.admin, -time.Second)
	if err == nil || !at.Equal(idleNow) {
		t.Fatalf("expired budget: %v, %v; want now and an error", at, err)
	}
	if _, err := buildActivity(context.Background(), filepath.Join(tr.root, ".build"), -time.Second); err == nil {
		t.Fatal("buildActivity succeeded over an expired budget")
	}
}

func TestIdle_CancelledContextOnATinyTreeIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	tr.swiftBuild(".build")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if isIdle(ctx, tr.deps(), tr.root, tr.admin) {
		t.Fatal("a cancelled measure read as idle")
	}
}

func TestIdle_UnreadableDirectoryUnderTheWorktreeIsNotIdle(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	tr := newIdleTree(t)
	tr.swiftBuild(".build")
	sub := filepath.Join(tr.root, "pkg")
	if err := os.MkdirAll(filepath.Join(sub, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })
	if tr.idle() {
		t.Fatal("a directory that cannot be looked at read as idle")
	}
}

func TestIdle_ExpiredBudgetWithNoBuildFolderIsNotIdle(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	at, err := lastActivityWithin(context.Background(), tr.deps(), tr.root, tr.admin, -time.Second)
	if err == nil || !at.Equal(idleNow) {
		t.Fatalf("expired budget, no build folder: %v, %v; want now and an error", at, err)
	}
}

func TestIdle_CancelledContextIsCaughtByTheWalks(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	build := tr.swiftBuild(".build")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := activityNewest(ctx, tr.deps(), tr.root, tr.admin, time.Minute); err == nil {
		t.Fatal("activityNewest ignored a cancelled context")
	}
	if _, err := findBuilds(ctx, tr.root, time.Minute, true); err == nil {
		t.Fatal("a strict build search ignored a cancelled context")
	}
	if _, err := buildActivity(ctx, build, time.Minute); err == nil {
		t.Fatal("buildActivity ignored a cancelled context")
	}
}

func TestIdle_UnstattableBuildMarkerIsNotIdle(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	tr := newIdleTree(t)
	build := tr.swiftBuild("pkg/.build")
	// The marker cannot be looked at: its folder allows no search.
	if err := os.Chmod(build, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(build, 0o755) })
	if tr.idle() {
		t.Fatal("a build folder whose marker cannot be stat-ed read as idle")
	}
	// The prune's lenient reading is unchanged: it simply is not a build folder.
	if _, ok, err := buildDirKind(build, ".build", false); ok || err != nil {
		t.Fatalf("lenient buildDirKind = %v, %v; want false, nil", ok, err)
	}
}

func TestIdle_UnreadableCacheFolderIsNotAnError(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	tr := newIdleTree(t)
	nm := filepath.Join(tr.root, "node_modules")
	if err := os.MkdirAll(filepath.Join(nm, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	tr.touch(nm, idleNow.Add(-7*24*time.Hour))
	tr.touch(tr.root, idleNow.Add(-7*24*time.Hour))
	if err := os.Chmod(nm, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(nm, 0o755) })
	if !tr.idle() {
		t.Fatal("an unreadable node_modules, never entered, made the worktree busy")
	}
}

// TestPruneIdle_LockedOrSweepWaitsForIdle: the prune's idle check applies
// to a locked worktree, one an unlock of ours left marked, and any worktree
// in a sweep (the repository pass); an unlocked worktree of a session's
// prune does not wait (#2131).
func TestPruneIdle_LockedOrSweepWaitsForIdle(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file   string
		sweep  bool
		recent bool
		want   string
	}{
		"unlocked, session, active": {recent: true},
		"locked, active":            {file: lockFile, recent: true, want: reasonNotIdle},
		"marked, active":            {file: unlockMarker, recent: true, want: reasonNotIdle},
		"sweep, active":             {sweep: true, recent: true, want: reasonNotIdle},
		"locked, idle":              {file: lockFile},
		"sweep, idle":               {sweep: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := newIdleTree(t)
			if tc.file != "" {
				tr.write(filepath.Join(tr.admin, tc.file), "")
			}
			if tc.recent {
				tr.touch(filepath.Join(tr.admin, "HEAD"), idleNow.Add(-time.Hour))
			}
			b := &builder{deps: tr.deps(), req: Request{Sweep: tc.sweep},
				repo: &repoState{adminDirs: map[string]string{tr.root: tr.admin}}}
			reason, _, err := catchPruneIdle(context.Background(), b, worktree{Root: tr.root})
			if err != nil || reason != tc.want {
				t.Fatalf("reason %q, err %v; want %q", reason, err, tc.want)
			}
		})
	}
}

// TestIdle_DerivedDataInADotBuildCountsAsActivity (fix round 1, F8): a
// .build an Xcode build was pointed at (-derivedDataPath .build: no
// workspace-state.json) is a build folder by its content; its fresh output
// is activity, and the prune finds it.
func TestIdle_DerivedDataInADotBuildCountsAsActivity(t *testing.T) {
	t.Parallel()
	tr := newIdleTree(t)
	dir := filepath.Join(tr.root, "Pkg", "Sub", ".build")
	tr.write(filepath.Join(dir, "info.plist"), "<plist/>")
	tr.write(filepath.Join(dir, "Build", "Products", "App"), "x")
	tr.write(filepath.Join(dir, "Logs", "Build", "x"), "x")
	old := idleNow.Add(-7 * 24 * time.Hour)
	for _, d := range []string{"", "Build", "Logs", "Logs/Build"} {
		tr.touch(filepath.Join(dir, d), old)
	}
	recent := idleNow.Add(-time.Hour)
	tr.touch(filepath.Join(dir, "Build", "Products"), recent)
	if tr.idle() || !tr.activity().Equal(recent) {
		t.Fatalf("idle %v, activity %v, want %v", tr.idle(), tr.activity(), recent)
	}
	found, err := findBuildDirs(context.Background(), tr.root, time.Minute)
	if err != nil || len(found) != 1 || found[0].path != dir {
		t.Fatalf("found %+v, err %v", found, err)
	}
}
