package sessioncleanup

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/gitbin"
	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all" // the registry the program runs with
)

// cacheRepo is a fresh git repository in a temp folder with files (path →
// content) committed; ignore, when given, is its .gitignore.
func cacheRepo(t *testing.T, ignore string, files ...string) string {
	t.Helper()
	if _, ok := gitbin.Locate(); !ok {
		t.Skip("git is not available")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	gitIn(t, base, "init", "-q", "-b", "main", "repo")
	if ignore != "" {
		files = append(files, ".gitignore", ignore)
	}
	for i := 0; i+1 < len(files); i += 2 {
		writeFile(t, filepath.Join(repo, filepath.FromSlash(files[i])), files[i+1])
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	return repo
}

func wantRefusal(t *testing.T, got *CacheFolderRefusal, code string) {
	t.Helper()
	if got == nil {
		t.Fatalf("no refusal, want %s", code)
	}
	if got.Code != code {
		t.Fatalf("refusal = %s (%q), want %s", got.Code, got.Message, code)
	}
}

func TestCacheFolderPath_RefusesAbsoluteDotDotAndEmpty(t *testing.T) {
	t.Parallel()
	for raw, code := range map[string]string{
		"":          RefusalEmpty,
		"  ":        RefusalEmpty,
		".":         RefusalEmpty,
		"./":        RefusalEmpty,
		"/tmp/x":    RefusalAbsolute,
		"a/../../b": RefusalOutside,
		"a/../b":    RefusalOutside,
		"..":        RefusalOutside,
	} {
		_, r := CleanCacheFolderPath(raw)
		wantRefusal(t, r, code)
	}
	_, r := CleanCacheFolderPath("")
	if r.Message != "Give a folder inside the worktree, like .cache." {
		t.Fatalf("empty text = %q", r.Message)
	}
	_, r = CleanCacheFolderPath("/tmp/x")
	if r.Message != "Give a folder inside the worktree, like .cache — not an absolute path." {
		t.Fatalf("absolute text = %q", r.Message)
	}
	_, r = CleanCacheFolderPath("a/../../b")
	if r.Message != "A cache folder stays inside the worktree: “..” is not allowed." {
		t.Fatalf("outside text = %q", r.Message)
	}
}

func TestCacheFolderPath_RefusesProtectedNames(t *testing.T) {
	t.Parallel()
	for raw, name := range map[string]string{
		".env.local":       ".env.local",
		"x/.git/y":         ".git",
		".superpowers":     ".superpowers",
		".claude/z":        ".claude",
		"a/.codex":         ".codex",
		".watchtower/tmp":  ".watchtower",
		"conf/.env":        ".env",
		"build/.envrc/out": ".envrc",
	} {
		_, r := CleanCacheFolderPath(raw)
		wantRefusal(t, r, RefusalProtected)
		if want := name + " is never a cache: it can hold unsaved work."; r.Message != want {
			t.Fatalf("%s: text = %q, want %q", raw, r.Message, want)
		}
	}
}

// Every registered session agent's settings directory is protected, a new
// agent's with no line here.
func TestCacheFolderPath_RefusesEveryAgentsSettingsDirs(t *testing.T) {
	t.Parallel()
	var dirs []string
	for _, h := range harness.All() {
		p, ok := harness.As[harness.Presenter](h)
		if !ok || p.Presentation().Session == nil {
			continue
		}
		dirs = append(dirs, p.Presentation().Session.SettingsDirs...)
	}
	if !slices.Contains(dirs, ".opencode") {
		t.Fatalf("the registry's settings directories = %v, want .opencode among them", dirs)
	}
	for _, dir := range dirs {
		_, r := CleanCacheFolderPath("a/" + dir + "/z")
		wantRefusal(t, r, RefusalProtected)
	}
}

func TestCacheFolderPath_CleansSpellings(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"./.cache/":       ".cache",
		"a//b":            "a/b",
		" .derived-dd ":   ".derived-dd",
		"apps/./web/.tmp": "apps/web/.tmp",
	} {
		got, r := CleanCacheFolderPath(raw)
		if r != nil || got != want {
			t.Fatalf("%q = %q, %v; want %q", raw, got, r, want)
		}
	}
	_, r := CleanCacheFolderPath("./node_modules/")
	wantRefusal(t, r, RefusalAlreadyDetected)
	if r.Message != "node_modules is already a detected cache folder." {
		t.Fatalf("already_detected text = %q", r.Message)
	}
}

func TestCacheFolderAdd_RefusesTrackedOrUnignored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tracking := cacheRepo(t, "", "src/generated/a.txt", "x\n")
	r := CheckCacheFolderAdd(ctx, SystemGit{}, []string{tracking}, "src/generated")
	wantRefusal(t, r, RefusalTracked)
	if want := "git tracks files in src/generated. Only folders git ignores can be caches."; r.Message != want {
		t.Fatalf("tracked text = %q", r.Message)
	}

	ignoring := cacheRepo(t, "src/generated/\n.cache/\n", "README.md", "hi\n")
	wantRefusal(t, CheckCacheFolderAdd(ctx, SystemGit{}, []string{ignoring}, ".derived"), RefusalNotIgnored)
	if r := CheckCacheFolderAdd(ctx, SystemGit{}, []string{ignoring}, "./.cache/"); r != nil {
		t.Fatalf("an ignored, untracked folder was refused: %+v", r)
	}
	// Ignored in one folder, tracked in another: tracked wins.
	wantRefusal(t, CheckCacheFolderAdd(ctx, SystemGit{}, []string{ignoring, tracking}, "src/generated"), RefusalTracked)
	// Ignored in one folder and not in another is enough.
	if r := CheckCacheFolderAdd(ctx, SystemGit{}, []string{tracking, ignoring}, ".cache"); r != nil {
		t.Fatalf("ignored in one folder was refused: %+v", r)
	}
	wantRefusal(t, CheckCacheFolderAdd(ctx, SystemGit{}, []string{ignoring}, "node_modules"), RefusalAlreadyDetected)

	// The path is the worktree root's, whichever subfolder the workbench is.
	sub := filepath.Join(ignoring, "apps", "web")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := CheckCacheFolderAdd(ctx, SystemGit{}, []string{sub}, ".cache"); r != nil {
		t.Fatalf("a subfolder workbench refused the root's ignored folder: %+v", r)
	}
}

func TestCacheFolderAdd_NoRepositoryRefuses(t *testing.T) {
	t.Parallel()
	if _, ok := gitbin.Locate(); !ok {
		t.Skip("git is not available")
	}
	plain, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := CheckCacheFolderAdd(context.Background(), SystemGit{}, []string{plain, filepath.Join(plain, "gone")}, ".cache")
	wantRefusal(t, r, RefusalNoRepository)
	if want := "None of this workbench's folders is a git repository, so nothing can be a cache."; r.Message != want {
		t.Fatalf("no_repository text = %q", r.Message)
	}
	wantRefusal(t, CheckCacheFolderAdd(context.Background(), SystemGit{}, nil, ".cache"), RefusalNoRepository)
}

// erringGit finds git but every run fails with err.
type erringGit struct{ err error }

func (erringGit) GitBinary() (string, bool) { return "git", true }

func (g erringGit) RunGit(context.Context, string, string, ...string) ([]byte, int, error) {
	return nil, -1, g.err
}

func TestCacheFolderAdd_GitFailureRefusesAndWritesNothing(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, ".cache/\n", "README.md", "hi\n")
	r := CheckCacheFolderAdd(context.Background(), erringGit{err: errors.New("git timed out")}, []string{repo}, ".cache")
	wantRefusal(t, r, RefusalCheckFailed)
	if want := "git could not be asked whether .cache is ignored: git timed out. Nothing was saved."; !strings.Contains(r.Message, "git timed out") || r.Message != want {
		t.Fatalf("check_failed text = %q, want %q", r.Message, want)
	}
	// The tracked and ignore checks themselves failing (exit 128) refuse too.
	wantRefusal(t, CheckCacheFolderAdd(context.Background(), failGitOn("check-ignore"), []string{repo}, ".cache"), RefusalCheckFailed)
	wantRefusal(t, CheckCacheFolderAdd(context.Background(), failGitOn("ls-files"), []string{repo}, ".cache"), RefusalCheckFailed)
	wantRefusal(t, CheckCacheFolderAdd(context.Background(), noGit{t: t}, []string{repo}, ".cache"), RefusalCheckFailed)
}

func detectedNames(t *testing.T, folder string) []string {
	t.Helper()
	got, err := DetectCacheKinds(context.Background(), SystemGit{}, folder)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, d := range got {
		names = append(names, d.Name)
	}
	return names
}

func TestDetectCacheKinds_FromTrackedMarkersAtAnyDepth(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, "vendor/\n", "apps/web/package.json", "{}\n", "Package.swift", "// swift\n")
	writeFile(t, filepath.Join(repo, "vendor", "x", "pyproject.toml"), "")
	got, err := DetectCacheKinds(context.Background(), SystemGit{}, repo)
	if err != nil {
		t.Fatal(err)
	}
	want := []DetectedKind{{Name: ".build", Marker: "Package.swift"}, {Name: "DerivedData", Marker: "Package.swift"},
		{Name: "node_modules", Marker: "package.json"}}
	if !slices.Equal(got, want) {
		t.Fatalf("detected = %+v, want %+v", got, want)
	}

	ignoredOnly := cacheRepo(t, "vendor/\n", "README.md", "hi\n")
	writeFile(t, filepath.Join(ignoredOnly, "vendor", "x", "package.json"), "{}\n")
	if names := detectedNames(t, ignoredOnly); len(names) != 0 {
		t.Fatalf("an ignored marker detected %v", names)
	}

	xcode := cacheRepo(t, "", "ios/App.xcodeproj/project.pbxproj", "x\n")
	if names := detectedNames(t, xcode); !slices.Equal(names, []string{"DerivedData"}) {
		t.Fatalf("an Xcode project detected %v", names)
	}
}

func TestDetectCacheKinds_NonGitFolderDetectsNothing(t *testing.T) {
	t.Parallel()
	if _, ok := gitbin.Locate(); !ok {
		t.Skip("git is not available")
	}
	plain, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(plain, "package.json"), "{}\n")
	if names := detectedNames(t, plain); len(names) != 0 {
		t.Fatalf("a plain folder detected %v", names)
	}
	if names := detectedNames(t, filepath.Join(plain, "gone")); len(names) != 0 {
		t.Fatalf("a missing folder detected %v", names)
	}
}

func TestDetectCacheKinds_GitFailureIsAnError(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, "", "package.json", "{}\n")
	if _, err := DetectCacheKinds(context.Background(), failGitOn("ls-files"), repo); err == nil {
		t.Fatal("a failing git detected without an error")
	}
	if _, err := DetectCacheKinds(context.Background(), noGit{t: t}, repo); !errors.Is(err, ErrNoGit) {
		t.Fatalf("no git: err = %v", err)
	}
}

func TestDetectCacheKinds_NextAndMaven(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, "", "web/next.config.mjs", "export default {}\n", "server/pom.xml", "<project/>\n")
	if names := detectedNames(t, repo); !slices.Equal(names, []string{"target", ".next"}) {
		t.Fatalf("detected %v", names)
	}
	for _, k := range CacheKinds() {
		if k.Name == "dist" || k.Name == "out" {
			t.Fatalf("%s is a cache kind", k.Name)
		}
	}
}

func TestCacheKindProven_SiblingMarkerOrContent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mk := func(rel string) {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("app/node_modules")
	mk("lib/node_modules")
	writeFile(t, filepath.Join(dir, "app", "package.json"), "{}\n")
	if k, ok := cacheKindProven(filepath.Join(dir, "app"), "node_modules"); !ok || k.Name != "node_modules" {
		t.Fatalf("node_modules beside package.json: %+v, %v", k, ok)
	}
	if _, ok := cacheKindProven(filepath.Join(dir, "lib"), "node_modules"); ok {
		t.Fatal("node_modules without package.json was proven")
	}
	// A marker that is a directory or a symlink proves nothing.
	mk("lib/package.json")
	if _, ok := cacheKindProven(filepath.Join(dir, "lib"), "node_modules"); ok {
		t.Fatal("a package.json directory proved node_modules")
	}
	// A repository of that name is never a cache.
	mk("app/node_modules/.git")
	if _, ok := cacheKindProven(filepath.Join(dir, "app"), "node_modules"); ok {
		t.Fatal("a repository named node_modules was proven")
	}
	// .build is proven by its content, as the prune does today.
	mk("pkg/.build")
	writeFile(t, filepath.Join(dir, "pkg", "Package.swift"), "")
	if _, ok := cacheKindProven(filepath.Join(dir, "pkg"), ".build"); ok {
		t.Fatal(".build without workspace-state.json was proven")
	}
	writeFile(t, filepath.Join(dir, "pkg", ".build", "workspace-state.json"), "{}")
	if k, ok := cacheKindProven(filepath.Join(dir, "pkg"), ".build"); !ok || k.Name != ".build" {
		t.Fatalf(".build with its state: %+v, %v", k, ok)
	}
	// target: Rust or Maven; dist is no kind.
	mk("svc/target")
	mk("svc/dist")
	writeFile(t, filepath.Join(dir, "svc", "Cargo.toml"), "")
	if _, ok := cacheKindProven(filepath.Join(dir, "svc"), "target"); !ok {
		t.Fatal("target beside Cargo.toml was not proven")
	}
	if _, ok := cacheKindProven(filepath.Join(dir, "svc"), "dist"); ok {
		t.Fatal("dist was proven")
	}
	if _, ok := cacheKindProven(filepath.Join(dir, "svc"), "missing"); ok {
		t.Fatal("an unknown name was proven")
	}
}

func TestCacheKinds_TableIsACopy(t *testing.T) {
	t.Parallel()
	a := CacheKinds()
	a[0].Markers[0] = "changed"
	a[0].Name = "changed"
	if b := CacheKinds(); b[0].Name == "changed" || b[0].Markers[0] == "changed" {
		t.Fatal("CacheKinds hands out the table itself")
	}
}

// Fix round 1: case-insensitive volumes, pathspec magic, a root ending in a
// space.

func TestCacheFolderPath_ProtectedNamesIgnoreCase(t *testing.T) {
	t.Parallel()
	for raw, name := range map[string]string{
		".Claude/z":    ".Claude",
		"x/.GIT/y":     ".GIT",
		".ENV.local":   ".ENV.local",
		".SuperPowers": ".SuperPowers",
	} {
		_, r := CleanCacheFolderPath(raw)
		wantRefusal(t, r, RefusalProtected)
		if want := name + " is never a cache: it can hold unsaved work."; r.Message != want {
			t.Fatalf("%s: text = %q, want %q", raw, r.Message, want)
		}
	}
}

func TestCacheFolderAdd_TrackedInOtherCaseRefuses(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, "", "Generated/a.txt", "x\n")
	// Ignored after it was tracked: only the tracked check can refuse it.
	writeFile(t, filepath.Join(repo, ".gitignore"), "generated/\nGenerated/\n")
	gitIn(t, repo, "add", ".gitignore")
	gitIn(t, repo, "commit", "-q", "-m", "ignore")
	if out := gitIn(t, repo, "ls-files", "Generated"); out != "Generated/a.txt" {
		t.Fatalf("setup: tracked = %q", out)
	}
	wantRefusal(t, CheckCacheFolderAdd(context.Background(), SystemGit{}, []string{repo}, "generated"), RefusalTracked)
}

func TestCacheFolderAdd_ColonNameIsNoPathspecMagic(t *testing.T) {
	t.Parallel()
	repo := cacheRepo(t, ":gen/\n", "README.md", "hi\n")
	if r := CheckCacheFolderAdd(context.Background(), SystemGit{}, []string{repo}, ":gen"); r != nil {
		t.Fatalf("an ignored folder named :gen was refused: %+v", r)
	}
	wantRefusal(t, CheckCacheFolderAdd(context.Background(), SystemGit{}, []string{repo}, ":other"), RefusalNotIgnored)
}

func TestCacheFolderAdd_CheckoutRootEndingInASpace(t *testing.T) {
	t.Parallel()
	if _, ok := gitbin.Locate(); !ok {
		t.Skip("git is not available")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, base, "init", "-q", "-b", "main", "top ")
	repo := filepath.Join(base, "top ")
	writeFile(t, filepath.Join(repo, ".gitignore"), ".cache/\n")
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "init")
	if r := CheckCacheFolderAdd(context.Background(), SystemGit{}, []string{repo}, ".cache"); r != nil {
		t.Fatalf("a checkout root ending in a space was refused: %+v", r)
	}
}

// A kind's name matches in any ASCII case, as the rows' NOCASE column
// does: an agent's "Node_Modules" row would otherwise shadow the owner's
// node_modules switch. Only ASCII folds, as in SQLite.
func TestCacheFolderPath_KindNamesFoldASCIICase(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"Node_Modules", "./NODE_MODULES/", ".Build"} {
		_, r := CleanCacheFolderPath(raw)
		wantRefusal(t, r, RefusalAlreadyDetected)
		if !IsCacheKind(path.Clean(raw)) {
			t.Fatalf("IsCacheKind(%q) = false", raw)
		}
	}
	if IsCacheKind("node_modules2") {
		t.Fatal("node_modules2 is no kind")
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{".Cache", ".cache", true},
		{"apps/WEB/.tmp", "apps/web/.TMP", true},
		{".caché", ".CACHÉ", false}, // É is not ASCII: NOCASE leaves it
		{".caché", ".cachÉ", false},
		{".caché", ".CACHé", true},
		{"Keep", "keep", false}, // KELVIN SIGN folds to k only in Unicode
		{".cache", ".cache2", false},
	} {
		if got := SameCacheFolderPath(c.a, c.b); got != c.same {
			t.Fatalf("SameCacheFolderPath(%q, %q) = %v, want %v", c.a, c.b, got, c.same)
		}
	}
}

// Fix round 2: only settings paths fold. A folder on disk is its kind by
// its exact name, as the owner's on/off choices are keyed, so a
// "Node_Modules" folder beside a package.json is no kind (and is never
// pruned under node_modules' switch).
func TestCacheKindProven_OnDiskNameIsExact(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "Node_Modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "package.json"), "{}\n")
	if k, ok := cacheKindProven(dir, "Node_Modules"); ok {
		t.Fatalf("Node_Modules on disk was proven as %+v", k)
	}
	if _, ok := cacheKindNamed("Node_Modules"); ok {
		t.Fatal("cacheKindNamed folded the case of an on-disk name")
	}
	if !IsCacheKind("Node_Modules") {
		t.Fatal("the settings path Node_Modules must still be the kind")
	}
}
