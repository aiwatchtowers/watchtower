package sessioncleanup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
)

// Tests of the cache set in the engine (#2987 T3): W10, the build prune and
// the idle clock read the workbench's detected kinds, switched-off kinds and
// added folders.

// addedRow and offRow are cache folder rows of the fake store.
func addedRow(path string) db.CacheFolderRow {
	return db.CacheFolderRow{Path: path, State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner}
}

func offRow(kind string) db.CacheFolderRow {
	return db.CacheFolderRow{Path: kind, State: db.CacheFolderOff, AddedBy: db.CacheAddedByOwner}
}

// doneWith is a worktree of the test session whose work is pushed (W10
// alone decides it), on a main carrying ignore as its .gitignore and files
// (path, content pairs) committed and pushed.
func (f *fixture) doneWith(ignore string, files ...string) string {
	f.t.Helper()
	f.commit(f.repo, ".gitignore", ignore)
	for i := 0; i+1 < len(files); i += 2 {
		f.commit(f.repo, files[i], files[i+1])
	}
	gitIn(f.t, f.repo, "push", "-q", "origin", "main")
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	return root
}

// keptWith is a worktree of the ended test session kept for its untracked
// notes.txt, so an apply with PruneBuilds reaches its cache folders; its
// branch commits ignore as .gitignore and files (unpushed).
func (f *fixture) keptWith(ignore string, files ...string) string {
	f.t.Helper()
	root := f.worktree("wt", "feat/x")
	f.commit(root, ".gitignore", ignore)
	for i := 0; i+1 < len(files); i += 2 {
		f.commit(root, files[i], files[i+1])
	}
	f.record(root, "feat/x")
	writeFile(f.t, filepath.Join(root, "notes.txt"), "untracked\n")
	f.endSession()
	return root
}

// pruned is an apply with PruneBuilds and the item of root.
func (f *fixture) pruned(root string, r Request) Item {
	f.t.Helper()
	r.PruneBuilds = true
	return findItem(f.t, f.apply(r, nil, nil).Plan, "worktree:"+root)
}

func wantRemoved(t *testing.T, it Item, paths ...string) {
	t.Helper()
	got := slices.Clone(it.BuildsRemoved)
	slices.Sort(got)
	want := slices.Clone(paths)
	slices.Sort(want)
	if !slices.Equal(got, want) || it.BuildError != "" {
		t.Fatalf("removed %v (error %q), want %v", got, it.BuildError, want)
	}
	for _, p := range paths {
		if exists(p) || len(trashIn(t, filepath.Dir(p))) > 0 {
			t.Fatalf("%s or its trash is still there", p)
		}
	}
}

func wantStays(t *testing.T, it Item, paths ...string) {
	t.Helper()
	if len(it.BuildsRemoved) > 0 {
		t.Fatalf("removed %v", it.BuildsRemoved)
	}
	for _, p := range paths {
		if !exists(p) {
			t.Fatalf("%s went", p)
		}
	}
}

func TestProj18_DetectedKindBesideItsMarkerIsACache(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		marker, cache string
	}{
		"node_modules at the root":   {"package.json", "node_modules"},
		"node_modules in apps/web":   {"apps/web/package.json", "apps/web/node_modules"},
		"Rust target":                {"Cargo.toml", "target"},
		"Maven target in a service":  {"svc/pom.xml", "svc/target"},
		"Next.js .next in apps/web":  {"apps/web/next.config.js", "apps/web/.next"},
		"Python .venv":               {"pyproject.toml", ".venv"},
		"Python .pytest_cache":       {"requirements.txt", ".pytest_cache"},
		"Gradle .gradle":             {"settings.gradle", ".gradle"},
		"Gradle build in a library":  {"lib/build.gradle.kts", "lib/build"},
		"Gradle build in a library2": {"lib/build.gradle", "lib/build"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			base := filepath.Base(tc.cache)
			root := f.doneWith(base+"/\n", tc.marker, "x\n")
			writeFile(t, filepath.Join(root, filepath.FromSlash(tc.cache), "pkg", "a.bin"), "bin\n")
			wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
		})
	}
}

// TestProj18_KindWithoutItsMarkerKeepsTheWorktree: a new kind's name with
// no marker beside it is work (controller ruling 1: the built-in names
// stay silent, the new ones need their marker).
func TestProj18_KindWithoutItsMarkerKeepsTheWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// A marker in another folder proves nothing here.
	root := f.doneWith("target/\n", "svc/Cargo.toml", "x\n")
	writeFile(t, filepath.Join(root, "target", "release", "app"), "bin\n")
	it := wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
	if !strings.Contains(it.Detail, "target/") {
		t.Fatalf("detail %q", it.Detail)
	}
}

func TestProj18_PruneDropsEveryDetectedKind(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		marker, cache string
	}{
		"node_modules":   {"package.json", "node_modules"},
		"Rust target":    {"Cargo.toml", "target"},
		"Maven target":   {"svc/pom.xml", "svc/target"},
		".next":          {"web/next.config.mjs", "web/.next"},
		".venv":          {"pyproject.toml", ".venv"},
		".pytest_cache":  {"pyproject.toml", ".pytest_cache"},
		".gradle":        {"settings.gradle.kts", ".gradle"},
		"Gradle build":   {"lib/build.gradle", "lib/build"},
		"Swift .build":   {"Package.swift", ".build"},
		"an added cache": {"README.txt", ".derived-mobile"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.store.cleanupRows = []db.CacheFolderRow{addedRow(".derived-mobile")}
			root := f.keptWith(filepath.Base(tc.cache)+"/\n", tc.marker, "x\n")
			cache := filepath.Join(root, filepath.FromSlash(tc.cache))
			if tc.cache == ".build" {
				swiftBuild(t, cache)
			} else {
				writeFile(t, filepath.Join(cache, "pkg", "a.bin"), "bin\n")
			}
			it := f.pruned(root, Request{})
			if it.Action != ActionKeep || it.Reason != ReasonUncommittedChanges {
				t.Fatalf("item %+v", it)
			}
			wantRemoved(t, it, cache)
			if !exists(filepath.Join(root, "notes.txt")) || !exists(filepath.Join(root, filepath.FromSlash(tc.marker))) {
				t.Fatal("the worktree's own files went")
			}
		})
	}
}

func TestProj18_DistIsNotACacheUnlessDeclared(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.doneWith("dist/\n", "package.json", "{}\n")
	writeFile(t, filepath.Join(root, "dist", "app.js"), "js\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow("dist")}
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")

	g := newFixture(t)
	kept := g.keptWith("dist/\n", "package.json", "{}\n")
	dist := filepath.Join(kept, "dist")
	writeFile(t, filepath.Join(dist, "app.js"), "js\n")
	wantStays(t, g.pruned(kept, Request{}), filepath.Join(dist, "app.js"))
	g.store.cleanupRows = []db.CacheFolderRow{addedRow("dist")}
	wantRemoved(t, g.pruned(kept, Request{}), dist)
}

func TestProj18_SwitchedOffKindKeepsTheWorktreeAndItsFolder(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"target", "node_modules"} {
		marker := map[string]string{"target": "Cargo.toml", "node_modules": "package.json"}[kind]
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.store.cleanupRows = []db.CacheFolderRow{offRow(kind)}
			root := f.doneWith(kind+"/\n", marker, "x\n")
			writeFile(t, filepath.Join(root, kind, "a.bin"), "bin\n")
			wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)

			g := newFixture(t)
			g.store.cleanupRows = []db.CacheFolderRow{offRow(kind)}
			kept := g.keptWith(kind+"/\n", marker, "x\n")
			writeFile(t, filepath.Join(kept, kind, "a.bin"), "bin\n")
			wantStays(t, g.pruned(kept, Request{}), filepath.Join(kept, kind, "a.bin"))
		})
	}
}

func TestProj18_AddedFolderIsACacheOnlyAtItsPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow(".derived-mobile")}
	root := f.doneWith(".derived-mobile/\n")
	writeFile(t, filepath.Join(root, ".derived-mobile", "Build", "a.o"), "o\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	writeFile(t, filepath.Join(root, "sub", ".derived-mobile", "a.o"), "o\n")
	it := wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
	if !strings.Contains(it.Detail, "sub/.derived-mobile") {
		t.Fatalf("detail %q", it.Detail)
	}

	g := newFixture(t)
	g.store.cleanupRows = []db.CacheFolderRow{addedRow(".derived-mobile")}
	kept := g.keptWith(".derived-mobile/\n")
	top := filepath.Join(kept, ".derived-mobile")
	writeFile(t, filepath.Join(top, "a.o"), "o\n")
	nested := filepath.Join(kept, "sub", ".derived-mobile", "a.o")
	writeFile(t, nested, "o\n")
	it = g.pruned(kept, Request{})
	wantRemoved(t, it, top)
	if !exists(nested) {
		t.Fatal("the folder of that name elsewhere went")
	}
}

func TestProj18_AddedFolderThroughASymlinkIsNotTouched(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]string{
		"the folder is a link": ".derived-mobile",
		"a parent is a link":   "out",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			row := ".derived-mobile"
			if link == "out" {
				row = "out/cache"
			}
			f.store.cleanupRows = []db.CacheFolderRow{addedRow(row)}
			root := f.keptWith(link + "\n")
			outside := filepath.Join(f.base, "outside")
			writeFile(t, filepath.Join(outside, "keep.txt"), "mine\n")
			writeFile(t, filepath.Join(outside, "cache", "keep.txt"), "mine\n")
			if err := os.Symlink(outside, filepath.Join(root, link)); err != nil {
				t.Fatal(err)
			}
			wantStays(t, f.pruned(root, Request{}), filepath.Join(outside, "keep.txt"),
				filepath.Join(outside, "cache", "keep.txt"), filepath.Join(root, link))
		})
	}
}

func TestProj18_AddedFolderGitTracksIsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow("gen")}
	root := f.keptWith("gen/*.o\n", "gen/keep.txt", "tracked\n")
	writeFile(t, filepath.Join(root, "gen", "a.o"), "o\n")
	wantStays(t, f.pruned(root, Request{}), filepath.Join(root, "gen", "keep.txt"), filepath.Join(root, "gen", "a.o"))
}

func TestProj18_AddedFolderHoldingAPlanLedgerIsKept(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow(".cache-x")}
	root := f.doneWith(".cache-x/\n")
	writeFile(t, filepath.Join(root, ".cache-x", "a.o"), "o\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	ledger := filepath.Join(root, ".cache-x", ".superpowers", "sdd", "p", "progress.md")
	writeFile(t, ledger, "Task 1: done\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)

	g := newFixture(t)
	g.store.cleanupRows = []db.CacheFolderRow{addedRow(".cache-x")}
	kept := g.keptWith(".cache-x/\n")
	ledger = filepath.Join(kept, ".cache-x", ".superpowers", "sdd", "p", "progress.md")
	writeFile(t, ledger, "Task 1: done\n")
	wantStays(t, g.pruned(kept, Request{}), ledger)
}

func TestProj18_UndeclaredJunkFolderKeepsTheWorktreeUntilDeclared(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.doneWith("junk/\n")
	writeFile(t, filepath.Join(root, "junk", "blob"), "x\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow("junk")}
	res := f.apply(Request{}, nil, nil)
	wantResultItem(t, res, "worktree:"+root, ActionRemove, "", true)
	if f.listsWorktree(root) {
		t.Fatal("the worktree stayed")
	}
}

// TestProj18_ListChangeIsSeenByTheNextRecheck: the kind is switched off
// between the evaluation and the fresh re-check before the folder (the
// owner's settings write racing the prune; the re-check's read wins).
func TestProj18_ListChangeIsSeenByTheNextRecheck(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\n", "Cargo.toml", "x\n")
	writeFile(t, filepath.Join(root, "target", "a.bin"), "bin\n")
	f.store.onCleanupRead = func(n int, s *fakeStore) {
		if n >= 2 {
			s.cleanupRows = []db.CacheFolderRow{offRow("target")}
		}
	}
	wantStays(t, f.pruned(root, Request{}), filepath.Join(root, "target", "a.bin"))
	if f.store.cleanupReads < 2 {
		t.Fatalf("settings read %d times: the re-check did not read them", f.store.cleanupReads)
	}
}

func TestProj18_ActivityInANewKindKeepsTheWorktreeBusy(t *testing.T) {
	t.Parallel()
	for name, fresh := range map[string]bool{"fresh": true, "old (control)": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.keptWith("target/\n", "Cargo.toml", "x\n")
			f.lock(root)
			target := filepath.Join(root, "target")
			writeFile(t, filepath.Join(target, "debug", "app"), "bin\n")
			f.clock = idleLater()
			if fresh {
				now := f.clock().Add(-time.Hour)
				if err := os.Chtimes(filepath.Join(target, "debug"), now, now); err != nil {
					t.Fatal(err)
				}
			}
			it := f.pruned(root, Request{RequireEnded: true})
			if fresh {
				wantStays(t, it, filepath.Join(target, "debug", "app"))
				return
			}
			wantRemoved(t, it, target)
		})
	}
}

// trashOf makes the leftover of an interrupted prune of name in dir, its
// marker naming kind.
func trashOf(t *testing.T, dir, name string, kind CacheKind) string {
	t.Helper()
	trash := filepath.Join(dir, name+trashInfix+"1")
	writeFile(t, filepath.Join(trash, name, "half"), "x\n")
	writeFile(t, filepath.Join(trash, trashMarker), trashMarkerOf(kind))
	return trash
}

func TestProj18_InterruptedPruneOfANewKindIsFinishedLater(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "package.json"), "{}\n")
	nm := filepath.Join(dir, "node_modules")
	writeFile(t, filepath.Join(nm, "pkg", "index.js"), "js\n")
	kind, _ := cacheKindNamed("node_modules")
	interrupted := errors.New("interrupted")
	if err := removeBuildDir(nm, kind, func(string) error { return interrupted }); !errors.Is(err, interrupted) {
		t.Fatalf("err %v", err)
	}
	trash := trashIn(t, dir)
	if len(trash) != 1 {
		t.Fatalf("trash %v", trash)
	}
	found, err := findBuildDirs(context.Background(), CacheSet{}, dir, time.Minute)
	if err != nil || len(found) != 1 || !found[0].trash || found[0].kind.Name != "node_modules" {
		t.Fatalf("found %+v, err %v", found, err)
	}

	f := newFixture(t)
	root := f.keptWith("node_modules*\n", "package.json", "{}\n")
	left := trashOf(t, root, "node_modules", kind)
	it := f.pruned(root, Request{})
	if !slices.Contains(it.BuildsRemoved, left) || exists(left) {
		t.Fatalf("item %+v; the leftover stays: %v", it, exists(left))
	}
}

// TestProj18_TrashOfARemovedRowIsStillFinished (F9): a leftover is finished
// whatever the list says now — its marker, not the row, made it trash.
func TestProj18_TrashOfARemovedRowIsStillFinished(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rows   []db.CacheFolderRow
		name   string
		kind   CacheKind
		ignore string
	}{
		"an added row removed": {nil, ".derived-mobile", addedKind, ".derived-mobile*\n"},
		"a kind switched off":  {[]db.CacheFolderRow{offRow("target")}, "target", cacheKindOf(t, "target"), "target*\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.store.cleanupRows = tc.rows
			root := f.keptWith(tc.ignore, "Cargo.toml", "x\n")
			left := trashOf(t, root, tc.name, tc.kind)
			it := f.pruned(root, Request{})
			if !slices.Contains(it.BuildsRemoved, left) || exists(left) {
				t.Fatalf("item %+v; the leftover stays: %v", it, exists(left))
			}
		})
	}
}

func cacheKindOf(t *testing.T, name string) CacheKind {
	t.Helper()
	k, ok := cacheKindNamed(name)
	if !ok {
		t.Fatalf("no kind %s", name)
	}
	return k
}

func TestProj18_BuildInANewKindKeepsItsFolder(t *testing.T) {
	t.Parallel()
	for name, busy := range map[string]bool{"a process in the worktree": true, "no process (control)": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.keptWith("node_modules/\n", "package.json", "{}\n")
			nm := filepath.Join(root, "node_modules")
			writeFile(t, filepath.Join(nm, "pkg", "index.js"), "js\n")
			if busy {
				f.procs.list = []Proc{{PID: 4242, PPID: 77, UID: os.Getuid(), Start: "s", Exe: "/usr/bin/node", Cwd: root}}
				wantStays(t, f.pruned(root, Request{}), filepath.Join(nm, "pkg", "index.js"))
				return
			}
			wantRemoved(t, f.pruned(root, Request{}), nm)
		})
	}
}

// TestProj18_BuildStartedDuringThePruneOfANewKindStops: a build touching
// the second target folder while the first is deleted keeps it.
func TestProj18_BuildStartedDuringThePruneOfANewKindStops(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\n", "Cargo.toml", "x\n", "svc/Cargo.toml", "x\n")
	f.lock(root)
	first := filepath.Join(root, "svc", "target") // svc/ is walked before target/
	second := filepath.Join(root, "target")
	writeFile(t, filepath.Join(first, "debug", "a"), "bin\n")
	writeFile(t, filepath.Join(second, "debug", "a"), "bin\n")
	f.clock = idleLater()
	f.git = &flipGit{at: 3, flip: func() {
		now := f.clock()
		if err := os.Chtimes(filepath.Join(second, "debug"), now, now); err != nil {
			t.Error(err)
		}
	}}
	it := f.pruned(root, Request{RequireEnded: true})
	if !slices.Equal(it.BuildsRemoved, []string{first}) {
		t.Fatalf("item %+v", it)
	}
	if !exists(filepath.Join(second, "debug", "a")) {
		t.Fatal("the target in use went")
	}
}

// TestProj18_SettingsReadFailureFailsTheExplicitApply (F7): a settings read
// failure fails the apply before anything is removed.
func TestProj18_SettingsReadFailureFailsTheExplicitApply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.doneWith("target/\n", "Cargo.toml", "x\n")
	f.store.cleanupErr = errors.New("database is locked")
	_, err := Apply(context.Background(), f.deps(), Request{SessionID: testSession, PruneBuilds: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "worktree cleanup settings") {
		t.Fatalf("err %v", err)
	}
	if !f.listsWorktree(root) || !f.branchExists("feat/x") {
		t.Fatal("the worktree or its branch went")
	}
	if _, err := PlanResult(context.Background(), f.deps(), Request{SessionID: testSession}); err == nil {
		t.Fatal("the plan read no settings")
	}
}

// TestCacheKindProven_DerivedDataByContent: DerivedData is proven by its
// content (info.plist and Build/), not by a marker beside it.
func TestCacheKindProven_DerivedDataByContent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "DerivedData"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := cacheKindProven(dir, "DerivedData"); ok {
		t.Fatal("an empty DerivedData was proven")
	}
	derivedData(t, filepath.Join(dir, "DerivedData"), "")
	if k, ok := cacheKindProven(dir, "DerivedData"); !ok || k.Name != "DerivedData" {
		t.Fatalf("DerivedData by content: %+v, %v", k, ok)
	}
	writeFile(t, filepath.Join(dir, "plain"), "x\n")
	if _, ok := cacheKindProven(dir, "plain"); ok {
		t.Fatal("a file was proven")
	}
}

// TestDetectCacheKinds_NonRepositoryNeedsNoGit: a folder outside any
// repository detects nothing even with no git binary.
func TestDetectCacheKinds_NonRepositoryNeedsNoGit(t *testing.T) {
	t.Parallel()
	plain := t.TempDir()
	writeFile(t, filepath.Join(plain, "package.json"), "{}\n")
	got, err := DetectCacheKinds(context.Background(), noGit{t: t}, plain)
	if err != nil || got != nil {
		t.Fatalf("got %v, err %v", got, err)
	}
}

// TestDetectCacheKinds_FileMarkerIsNotADirectory: a tracked file inside a
// folder named like a file marker does not detect its kind; a directory
// marker (*.xcodeproj) is found through its contents.
func TestDetectCacheKinds_FileMarkerIsNotADirectory(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, "", "Cargo.toml/readme", "x\n", "App.xcodeproj/project.pbxproj", "x\n")
	names := detectedNames(t, repo)
	if slices.Contains(names, "target") || !slices.Contains(names, "DerivedData") {
		t.Fatalf("detected %v", names)
	}
}

func TestCacheSetOf_UnionRule(t *testing.T) {
	t.Parallel()
	a := db.WorktreeCleanupSettings{Rows: []db.CacheFolderRow{offRow("target"), offRow("node_modules"),
		addedRow("./out/"), addedRow(".git/x"), offRow("dist")}}
	b := db.WorktreeCleanupSettings{Rows: []db.CacheFolderRow{offRow("target"), addedRow("gen")}}
	cs := cacheSetOf(a, b)
	if cs.kindOn("target") || !cs.kindOn("node_modules") || !cs.kindOn("dist") {
		t.Fatalf("off %v", cs.off)
	}
	if !slices.Equal(cs.added, []string{"gen", "out"}) {
		t.Fatalf("added %v", cs.added)
	}
	one := cacheSetOf(a)
	if one.kindOn("node_modules") || one.isAdded("gen") || !one.isAdded("out") {
		t.Fatalf("one workbench: %+v", one)
	}
	if zero := cacheSetOf(); !zero.kindOn("target") || len(zero.added) != 0 {
		t.Fatalf("no settings: %+v", zero)
	}
}

func TestWorkbenchDiskUsage_CountsWorktreesCachesAndIdle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\n", "Cargo.toml", "x\n")
	writeFile(t, filepath.Join(root, "target", "a.bin"), "bin\n")
	d := f.deps()
	d.Sizer = fixedSizer{}
	plain := t.TempDir()
	ctx := context.Background()
	u, err := WorkbenchDiskUsage(ctx, d, []string{f.repo, root, plain}, db.WorktreeCleanupSettings{}, DiskUsageBudget)
	if err != nil {
		t.Fatal(err)
	}
	if u != (DiskUsage{Worktrees: 1, CacheBytes: 42, TotalBytes: 42}) {
		t.Fatalf("usage %+v", u)
	}
	off := db.WorktreeCleanupSettings{Rows: []db.CacheFolderRow{offRow("target")}}
	if u, _ = WorkbenchDiskUsage(ctx, d, []string{f.repo}, off, DiskUsageBudget); u.CacheBytes != 0 {
		t.Fatalf("an off kind counted: %+v", u)
	}
	d.Clock = idleLater()
	if u, _ = WorkbenchDiskUsage(ctx, d, []string{f.repo}, db.WorktreeCleanupSettings{}, DiskUsageBudget); u.Idle != 1 {
		t.Fatalf("idle: %+v", u)
	}
	d.Sizer = nil
	if u, _ = WorkbenchDiskUsage(ctx, d, []string{f.repo}, db.WorktreeCleanupSettings{}, DiskUsageBudget); !u.Partial {
		t.Fatalf("no sizer: %+v", u)
	}
	d.Sizer = fixedSizer{}
	if u, _ = WorkbenchDiskUsage(ctx, d, []string{f.repo}, db.WorktreeCleanupSettings{}, -time.Second); !u.Partial {
		t.Fatalf("over budget: %+v", u)
	}
	if _, err = WorkbenchDiskUsage(ctx, Deps{Git: noGit{t: t}}, []string{f.repo}, db.WorktreeCleanupSettings{},
		DiskUsageBudget); !errors.Is(err, ErrNoGit) {
		t.Fatalf("no git: %v", err)
	}
}

// TestWorkbenchDiskUsage_CachesNeverWeighMoreThanTheWorktree: each size
// dedups hard links within its own folder only; the worktree's caches are
// clamped to its total (final review).
func TestWorkbenchDiskUsage_CachesNeverWeighMoreThanTheWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\n", "Cargo.toml", "x\n", "svc/Cargo.toml", "x\n")
	writeFile(t, filepath.Join(root, "target", "a.bin"), "bin\n")
	writeFile(t, filepath.Join(root, "svc", "target", "a.bin"), "bin\n")
	d := f.deps()
	d.Sizer = fixedSizer{} // 42 for each cache and 42 for the worktree
	u, err := WorkbenchDiskUsage(context.Background(), d, []string{f.repo}, db.WorktreeCleanupSettings{}, DiskUsageBudget)
	if err != nil {
		t.Fatal(err)
	}
	if u != (DiskUsage{Worktrees: 1, CacheBytes: 42, TotalBytes: 42}) {
		t.Fatalf("usage %+v", u)
	}
	// A worktree whose own size is unknown bounds nothing: its caches
	// count as measured.
	d.Sizer = rootUnknownSizer{root: root}
	if u, err = WorkbenchDiskUsage(context.Background(), d, []string{f.repo}, db.WorktreeCleanupSettings{},
		DiskUsageBudget); err != nil {
		t.Fatal(err)
	}
	if u != (DiskUsage{Worktrees: 1, CacheBytes: 84, TotalBytes: 0, Partial: true}) {
		t.Fatalf("usage with the worktree size unknown %+v", u)
	}
}

// rootUnknownSizer measures 42 for every path but root, whose size it
// cannot tell.
type rootUnknownSizer struct{ root string }

func (s rootUnknownSizer) Size(_ context.Context, path string, _ time.Duration) (int64, bool) {
	if path == s.root {
		return 0, false
	}
	return 42, true
}

// Fix round 1.

// TestProj18_KindWithoutItsMarkerSurvivesThePrune: at prune time too, a
// new kind's name with no marker beside it, and node_modules with no
// package.json, are not caches.
func TestProj18_KindWithoutItsMarkerSurvivesThePrune(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\nnode_modules/\n", "svc/Cargo.toml", "x\n")
	writeFile(t, filepath.Join(root, "target", "a.bin"), "bin\n")
	writeFile(t, filepath.Join(root, "node_modules", "pkg", "index.js"), "js\n")
	wantStays(t, f.pruned(root, Request{}), filepath.Join(root, "target", "a.bin"),
		filepath.Join(root, "node_modules", "pkg", "index.js"))
}

// TestProj18_ProtectedNameInANewKindKeepsIt: a new kind's folder holding a
// protected name (.env.local) is no cache — the prune keeps it and says so
// (BuildsKept), W10 keeps the worktree; a silent built-in keeps today's
// behaviour (controller ruling 1).
func TestProj18_ProtectedNameInANewKindKeepsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\nnode_modules/\n", "Cargo.toml", "x\n", "package.json", "{}\n")
	env := filepath.Join(root, "target", ".env.local")
	writeFile(t, env, "SECRET=1\n")
	nm := filepath.Join(root, "node_modules")
	writeFile(t, filepath.Join(nm, ".env"), "x\n")
	it := f.pruned(root, Request{})
	if !slices.Equal(it.BuildsKept, []string{filepath.Join(root, "target")}) || !exists(env) {
		t.Fatalf("item %+v; .env.local there: %v", it, exists(env))
	}
	if !slices.Equal(it.BuildsRemoved, []string{nm}) {
		t.Fatalf("node_modules (a silent built-in) not pruned: %+v", it)
	}

	g := newFixture(t)
	done := g.doneWith("target/\n", "Cargo.toml", "x\n")
	writeFile(t, filepath.Join(done, "target", "a.bin"), "bin\n")
	wantItem(t, g.plan(Request{}), "worktree:"+done, ActionRemove, "")
	writeFile(t, filepath.Join(done, "target", ".env.local"), "SECRET=1\n")
	wantItem(t, g.plan(Request{}), "worktree:"+done, ActionKeep, ReasonIgnoredFiles)
}

// TestProj18_SwitchedOffKindWithDerivedDataContentIsWork: a folder of a
// kind switched off is work in W10 even when it looks like DerivedData.
func TestProj18_SwitchedOffKindWithDerivedDataContentIsWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.doneWith("target/\n", "Cargo.toml", "x\n")
	derivedData(t, filepath.Join(root, "target"), "Logs")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	f.store.cleanupRows = []db.CacheFolderRow{offRow("target")}
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
}

// TestProj18_TrackedKindFolderIsNoCacheForItsIgnoredFile: a tracked
// lib/build beside lib/build.gradle holding one ignored file is not a
// cache: the marker exempts only a folder git ignores as a whole.
func TestProj18_TrackedKindFolderIsNoCacheForItsIgnoredFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.doneWith("signing.properties\n", "lib/build.gradle", "x\n", "lib/build/keep.txt", "tracked\n")
	writeFile(t, filepath.Join(root, "lib", "build", "signing.properties"), "key=1\n")
	it := wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
	if !strings.Contains(it.Detail, "signing.properties") {
		t.Fatalf("detail %q", it.Detail)
	}
}

// TestProj18_TrackedFileUnderAnotherCaseKeepsTheFolder: on a
// case-insensitive volume a file git tracks as gen/keep.txt is inside the
// folder the walk meets as GEN; the prune keeps it.
func TestProj18_TrackedFileUnderAnotherCaseKeepsTheFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow("GEN")}
	root := f.keptWith("*.o\n", "gen/keep.txt", "tracked\n")
	if _, err := os.Stat(filepath.Join(root, "GEN", "keep.txt")); err != nil {
		t.Skip("the temp volume is case-sensitive")
	}
	if err := os.Rename(filepath.Join(root, "gen"), filepath.Join(root, "GEN")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "GEN", "a.o"), "o\n")
	wantStays(t, f.pruned(root, Request{}), filepath.Join(root, "GEN", "keep.txt"))
}

// TestProj18_RecentWriteUnderTargetArtifactsIsActivity: the SwiftPM and
// Xcode package folders the idle clock skips are skipped only in those
// kinds; target/artifacts is cargo's own output.
func TestProj18_RecentWriteUnderTargetArtifactsIsActivity(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\n", "Cargo.toml", "x\n")
	f.lock(root)
	artifacts := filepath.Join(root, "target", "artifacts")
	writeFile(t, filepath.Join(artifacts, "lib.rlib"), "bin\n")
	f.clock = idleLater()
	now := f.clock().Add(-time.Hour)
	if err := os.Chtimes(artifacts, now, now); err != nil {
		t.Fatal(err)
	}
	wantStays(t, f.pruned(root, Request{RequireEnded: true}), filepath.Join(artifacts, "lib.rlib"))
}

// TestProj18_AddedFolderOfATrashLikeNameIsNeverMoved: a name the prune
// could not find again after an interrupted delete (the trash infix, a
// `*`) is refused at the add check, dropped from an older row, and never
// moved aside.
func TestProj18_AddedFolderOfATrashLikeNameIsNeverMoved(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a*b", "gen" + trashInfix + "x"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, refusal := CleanCacheFolderPath("out/" + name); refusal == nil || refusal.Code != RefusalTrashName {
				t.Fatalf("refusal %+v", refusal)
			}
			if _, refusal := CleanCacheFolderPath(name + "/inner"); refusal != nil {
				t.Fatalf("a parent of that name refused: %+v", refusal)
			}
			dir := t.TempDir()
			folder := filepath.Join(dir, name)
			writeFile(t, filepath.Join(folder, "a.o"), "o\n")
			if err := removeBuildDir(folder, addedKind, os.RemoveAll); err == nil {
				t.Fatal("moved aside")
			}
			if !exists(filepath.Join(folder, "a.o")) || len(trashIn(t, dir)) > 0 {
				t.Fatal("the folder was moved or a trash folder made")
			}

			f := newFixture(t)
			f.store.cleanupRows = []db.CacheFolderRow{addedRow(name)} // written before the rule
			root := f.keptWith("*.o\n")
			writeFile(t, filepath.Join(root, name, "a.o"), "o\n")
			wantStays(t, f.pruned(root, Request{}), filepath.Join(root, name, "a.o"))
		})
	}
}

// cancelSizer cancels the measure after its first worktree's root.
type cancelSizer struct {
	cancel context.CancelFunc
	roots  map[string]bool
}

func (s cancelSizer) Size(_ context.Context, path string, _ time.Duration) (int64, bool) {
	if s.roots[path] {
		s.cancel()
	}
	return 42, true
}

// TestWorkbenchDiskUsage_SpentBudgetStopsBeforeTheNextWorktree: once the
// budget is spent the next worktree is not scanned; the totals so far come
// back, partial.
func TestWorkbenchDiskUsage_SpentBudgetStopsBeforeTheNextWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.worktree("wa", "feat/a"), f.worktree("wb", "feat/b")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := f.deps()
	d.Sizer = cancelSizer{cancel: cancel, roots: map[string]bool{a: true, b: true}}
	u, err := WorkbenchDiskUsage(ctx, d, []string{f.repo}, db.WorktreeCleanupSettings{}, DiskUsageBudget)
	if err != nil || u.Worktrees != 1 || !u.Partial || u.TotalBytes != 42 {
		t.Fatalf("usage %+v, err %v", u, err)
	}
}

// TestProj18_AddedFolderOfDerivedDataContentHoldingAnEnvKeepsTheWorktree:
// an added folder that fails the protected scan is no cache in W10 even
// when its content looks like DerivedData (fix round 2).
func TestProj18_AddedFolderOfDerivedDataContentHoldingAnEnvKeepsTheWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow("xcout")}
	root := f.doneWith("xcout/\n")
	derivedData(t, filepath.Join(root, "xcout"), "Logs")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	writeFile(t, filepath.Join(root, "xcout", ".env.local"), "SECRET=1\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)
}

// TestProj18_TargetOfDerivedDataContentHoldingAnEnvIsKeptByThePrune: a
// shallow target with no marker beside it, found as DerivedData by its
// content, still gets the protected scan; a real DerivedData folder keeps
// today's behaviour (no scan).
func TestProj18_TargetOfDerivedDataContentHoldingAnEnvIsKeptByThePrune(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("target/\nDerivedData/\n")
	target := derivedData(t, filepath.Join(root, "target"), "Logs")
	env := filepath.Join(target, ".env")
	writeFile(t, env, "SECRET=1\n")
	dd := derivedData(t, filepath.Join(root, "DerivedData"), "Logs")
	writeFile(t, filepath.Join(dd, ".env"), "x\n")
	it := f.pruned(root, Request{})
	if !slices.Equal(it.BuildsKept, []string{target}) || !exists(env) {
		t.Fatalf("item %+v; .env there: %v", it, exists(env))
	}
	if !slices.Equal(it.BuildsRemoved, []string{dd}) {
		t.Fatalf("DerivedData (a silent built-in) not pruned: %+v", it)
	}
}

// TestProj18_ProtectedNameInAPackageCloneOfARenamedDerivedDataKeepsIt: the
// protected scan of a guarded find walks its managed folders too (only the
// package's own .git there is exempt); a real DerivedData keeps today's
// behaviour (fix round 3).
func TestProj18_ProtectedNameInAPackageCloneOfARenamedDerivedDataKeepsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("xcbuild/\nDerivedData/\n")
	xc := derivedData(t, filepath.Join(root, "xcbuild"), "Logs")
	env := filepath.Join(xc, "SourcePackages", "checkouts", "pkg", ".env.local")
	writeFile(t, env, "SECRET=1\n")
	writeFile(t, filepath.Join(xc, "SourcePackages", "checkouts", "pkg", ".git", "HEAD"), "ref\n")
	dd := derivedData(t, filepath.Join(root, "DerivedData"), "Logs")
	writeFile(t, filepath.Join(dd, "SourcePackages", "checkouts", "pkg", ".env.local"), "x\n")
	it := f.pruned(root, Request{})
	if !slices.Equal(it.BuildsKept, []string{xc}) || !exists(env) {
		t.Fatalf("item %+v; .env.local there: %v", it, exists(env))
	}
	if !slices.Equal(it.BuildsRemoved, []string{dd}) {
		t.Fatalf("DerivedData (a silent built-in) not pruned: %+v", it)
	}

	g := newFixture(t)
	done := g.doneWith("xcbuild/\n")
	xc = derivedData(t, filepath.Join(done, "xcbuild"), "Logs")
	writeFile(t, filepath.Join(xc, "SourcePackages", "checkouts", "pkg", "Package.swift"), "x\n")
	wantItem(t, g.plan(Request{}), "worktree:"+done, ActionRemove, "")
	writeFile(t, filepath.Join(xc, "SourcePackages", "checkouts", "pkg", ".env.local"), "SECRET=1\n")
	wantItem(t, g.plan(Request{}), "worktree:"+done, ActionKeep, ReasonIgnoredFiles)
}

// TestProj18_UnreadableEntryInAGuardedScanIsACheckFailure: a protected
// scan that cannot finish is a failed check (check_failed), not a folder
// judged as work (fix round 3). The unreadable folder sits in a package
// clone of a renamed DerivedData, which W9's nested scan skips, so only
// W10's protected scan meets it.
func TestProj18_UnreadableEntryInAGuardedScanIsACheckFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.doneWith("xcbuild/\n")
	xc := derivedData(t, filepath.Join(root, "xcbuild"), "Logs")
	locked := filepath.Join(xc, "SourcePackages", "checkouts", "pkg", "z")
	writeFile(t, filepath.Join(locked, "b.o"), "o\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	it := wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonCheckFailed)
	if !strings.Contains(it.Detail, "xcbuild") {
		t.Fatalf("detail %q", it.Detail)
	}
}

// TestProj18_GitDirectlyInAManagedFolderKeepsTheFind: only a package
// clone's own .git (<managed>/<pkg>/.git) is the tool's, and only in a
// guarded scan; a .git directly in SourcePackages/checkouts (checkouts
// itself a linked worktree of another repository) keeps the find, guarded
// or not (fix round 4).
func TestProj18_GitDirectlyInAManagedFolderKeepsTheFind(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := f.keptWith("xcbuild/\nDerivedData/\n")
	xc := derivedData(t, filepath.Join(root, "xcbuild"), "Logs")
	xcGit := filepath.Join(xc, "SourcePackages", "checkouts", ".git")
	writeFile(t, xcGit, "gitdir: /elsewhere/.git/worktrees/checkouts\n")
	dd := derivedData(t, filepath.Join(root, "DerivedData"), "Logs")
	ddGit := filepath.Join(dd, "SourcePackages", "checkouts", ".git")
	writeFile(t, ddGit, "gitdir: /elsewhere/.git/worktrees/checkouts\n")
	it := f.pruned(root, Request{})
	slices.Sort(it.BuildsKept)
	want := []string{dd, xc}
	slices.Sort(want)
	if !slices.Equal(it.BuildsKept, want) || len(it.BuildsRemoved) != 0 || !exists(xcGit) || !exists(ddGit) {
		t.Fatalf("item %+v", it)
	}

	// Control: a package clone's own .git in the guarded find is the tool's.
	c := newFixture(t)
	croot := c.keptWith("xcbuild/\n")
	cx := derivedData(t, filepath.Join(croot, "xcbuild"), "Logs")
	writeFile(t, filepath.Join(cx, "SourcePackages", "checkouts", "pkg", ".git"), "gitdir: x\n")
	if it := c.pruned(croot, Request{}); !slices.Equal(it.BuildsRemoved, []string{cx}) {
		t.Fatalf("package clone's .git kept the find: %+v", it)
	}

	g := newFixture(t)
	done := g.doneWith("xcbuild/\n")
	xc = derivedData(t, filepath.Join(done, "xcbuild"), "Logs")
	writeFile(t, filepath.Join(xc, "SourcePackages", "checkouts", "pkg", ".git"), "gitdir: x\n")
	wantItem(t, g.plan(Request{}), "worktree:"+done, ActionRemove, "")
	writeFile(t, filepath.Join(xc, "SourcePackages", "checkouts", ".git"), "gitdir: x\n")
	it = findItem(t, g.plan(Request{}), "worktree:"+done)
	if it.Action != ActionKeep {
		t.Fatalf("W10 removes the worktree: %+v", it)
	}
}

// Final review fixes.

// TestProj18_AddedPathOfASwitchedOffKindIsWork (spec §3): an added path
// whose last element is a kind the set switches off is no cache — the
// owner's off wins over the added row. W10 keeps the worktree for it, and
// the prune leaves the folder; with no off row the same added path is a
// cache.
func TestProj18_AddedPathOfASwitchedOffKindIsWork(t *testing.T) {
	t.Parallel()
	added := addedRow("crate/target")
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{added}
	root := f.doneWith("target/\n")
	writeFile(t, filepath.Join(root, "crate", "target", "a.bin"), "bin\n")
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionRemove, "")
	f.store.cleanupRows = []db.CacheFolderRow{added, offRow("target")}
	wantItem(t, f.plan(Request{}), "worktree:"+root, ActionKeep, ReasonIgnoredFiles)

	g := newFixture(t)
	g.store.cleanupRows = []db.CacheFolderRow{added, offRow("target")}
	kept := g.keptWith("target/\n")
	bin := filepath.Join(kept, "crate", "target", "a.bin")
	writeFile(t, bin, "bin\n")
	wantStays(t, g.pruned(kept, Request{}), bin)
}

// TestProj18_ProtectedFileAppearingBeforeThePruneKeepsTheFolder: a
// protected file that appears in a found folder after the first scan (here
// while git lists the folder before it) keeps that folder: the scan runs
// again right before each folder's delete.
func TestProj18_ProtectedFileAppearingBeforeThePruneKeepsTheFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.cleanupRows = []db.CacheFolderRow{addedRow("aa"), addedRow("bb")}
	root := f.keptWith("aa/\nbb/\n")
	first, second := filepath.Join(root, "aa"), filepath.Join(root, "bb") // aa is walked first
	writeFile(t, filepath.Join(first, "a.o"), "o\n")
	writeFile(t, filepath.Join(second, "b.o"), "o\n")
	env := filepath.Join(second, ".env")
	g := &flipOnGit{match: lsFilesOfABuild, flip: func() { writeFile(t, env, "SECRET=1\n") }}
	f.git = g
	it := f.pruned(root, Request{})
	if !g.done {
		t.Fatal("no build reached ls-files")
	}
	if !slices.Equal(it.BuildsRemoved, []string{first}) || !slices.Equal(it.BuildsKept, []string{second}) {
		t.Fatalf("removed %v, kept %v (error %q)", it.BuildsRemoved, it.BuildsKept, it.BuildError)
	}
	if !exists(env) {
		t.Fatal("the .env went")
	}
}
