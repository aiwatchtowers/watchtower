package workbenchgit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/devpack"
	"watchtower/internal/workbenchcheck"
)

const recipe = ".watchtower/automations/release.md"

// setLocal puts the automations line into our block of dir's exclude.
func setLocal(t *testing.T, dir string) {
	t.Helper()
	if _, err := devpack.EnsureGitExclude(t.Context(), dir, []string{devpack.AutomationsExcludeLine}); err != nil {
		t.Fatal(err)
	}
}

func setGit(t *testing.T, dir string) {
	t.Helper()
	if err := devpack.RemoveGitExclude(t.Context(), dir, []string{devpack.AutomationsExcludeLine}); err != nil {
		t.Fatal(err)
	}
}

func readAutomations(t *testing.T, dir string) FolderAutomations {
	t.Helper()
	fa, err := ReadFolderAutomations(t.Context(), Options{Folder: dir})
	if err != nil {
		t.Fatalf("ReadFolderAutomations: %v", err)
	}
	return fa
}

func writeRecipe(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".watchtower", "automations"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, recipe, "# release\n")
}

func wantPaths(t *testing.T, what string, got, want []string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s is nil, want a non-nil list", what)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

func TestAutomationsState_Git(t *testing.T) {
	gitBin(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	fa := readAutomations(t, dir)
	if fa.State != AutomationsGit || fa.IgnoredBy != "" {
		t.Fatalf("got %+v, want git with no IgnoredBy", fa)
	}
	wantPaths(t, "Tracked", fa.Tracked, []string{})
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{})
	wantPaths(t, "Untracked", fa.Untracked, []string{})
}

func TestAutomationsState_Local(t *testing.T) {
	dir := newRepo(t)
	setLocal(t, dir)
	fa := readAutomations(t, dir)
	if fa.State != AutomationsLocal || fa.IgnoredBy != "" {
		t.Fatalf("got %+v, want local with no IgnoredBy", fa)
	}
}

func TestAutomationsState_NegationOverridesOurLine(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	gitIn(t, dir, "add", recipe)
	gitIn(t, dir, "commit", "-q", "-m", "recipe")
	setLocal(t, dir)
	writeFile(t, dir, ".gitignore", "!.watchtower/automations/\n")
	fa := readAutomations(t, dir)
	if fa.State != AutomationsOverridden {
		t.Fatalf("state = %q, want overridden", fa.State)
	}
	if !strings.Contains(fa.IgnoredBy, ".gitignore:1:!.watchtower/automations/") {
		t.Fatalf("IgnoredBy = %q, want the negation", fa.IgnoredBy)
	}
	if err := UntrackAutomations(t.Context(), Options{Folder: dir}); err == nil {
		t.Fatal("UntrackAutomations under a negation succeeded")
	}
	if got := gitIn(t, dir, "ls-files", "--", recipe); got != recipe {
		t.Fatalf("index changed: ls-files = %q", got)
	}
}

func TestAutomationsState_OurLineAndGitignoreBoth(t *testing.T) {
	dir := newRepo(t)
	setLocal(t, dir)
	writeFile(t, dir, ".gitignore", ".watchtower/\n")
	if fa := readAutomations(t, dir); fa.State != AutomationsLocal || fa.IgnoredBy != "" {
		t.Fatalf("got %+v, want local", fa)
	}
	setGit(t, dir)
	fa := readAutomations(t, dir)
	if fa.State != AutomationsIgnoredElsewhere {
		t.Fatalf("state = %q, want ignored_elsewhere", fa.State)
	}
	if !strings.HasPrefix(fa.IgnoredBy, ".gitignore:1:") {
		t.Fatalf("IgnoredBy = %q, want .gitignore:1:…", fa.IgnoredBy)
	}
}

func TestAutomationsState_NotGit(t *testing.T) {
	dir := t.TempDir()
	o := Options{
		Folder: dir,
		Run: func(context.Context, string, []byte, string, ...string) ([]byte, int, error) {
			t.Fatal("a git process ran outside a work tree")
			return nil, 0, nil
		},
	}
	fa, err := ReadFolderAutomations(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if fa.State != AutomationsNotGit {
		t.Fatalf("state = %q, want not_git", fa.State)
	}
	wantPaths(t, "Tracked", fa.Tracked, []string{})
	if err := UntrackAutomations(t.Context(), o); err == nil {
		t.Fatal("UntrackAutomations outside a work tree succeeded")
	}
}

func commitCount(t *testing.T, dir string) string {
	t.Helper()
	return gitIn(t, dir, "rev-list", "--count", "HEAD")
}

func TestAutomationsState_TrackedAndStaged(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	gitIn(t, dir, "add", recipe)
	gitIn(t, dir, "commit", "-q", "-m", "recipe")
	setLocal(t, dir)
	fa := readAutomations(t, dir)
	if fa.State != AutomationsLocal {
		t.Fatalf("state = %q, want local", fa.State)
	}
	wantPaths(t, "Tracked", fa.Tracked, []string{recipe})
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{})

	before := commitCount(t, dir)
	if err := UntrackAutomations(t.Context(), Options{Folder: dir}); err != nil {
		t.Fatalf("UntrackAutomations: %v", err)
	}
	fa = readAutomations(t, dir)
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{recipe})
	wantPaths(t, "Tracked", fa.Tracked, []string{})
	if _, err := os.Stat(filepath.Join(dir, recipe)); err != nil {
		t.Fatalf("the recipe left the disk: %v", err)
	}
	if after := commitCount(t, dir); after != before {
		t.Fatalf("commit count %s -> %s: untrack committed", before, after)
	}
}

func TestAutomationsState_UntrackedAfterCommitAndBackToGit(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	gitIn(t, dir, "add", recipe)
	gitIn(t, dir, "commit", "-q", "-m", "recipe")
	setLocal(t, dir)
	if err := UntrackAutomations(t.Context(), Options{Folder: dir}); err != nil {
		t.Fatal(err)
	}
	if fa := readAutomations(t, dir); len(fa.Untracked) != 0 {
		t.Fatalf("Untracked = %q while ignored, want none", fa.Untracked)
	}
	gitIn(t, dir, "commit", "-q", "-m", "untrack recipes")
	setGit(t, dir)
	fa := readAutomations(t, dir)
	if fa.State != AutomationsGit {
		t.Fatalf("state = %q, want git", fa.State)
	}
	wantPaths(t, "Tracked", fa.Tracked, []string{})
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{})
	wantPaths(t, "Untracked", fa.Untracked, []string{recipe})
}

func TestAutomationsState_Subfolder(t *testing.T) {
	repo := newRepo(t)
	app := filepath.Join(repo, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRecipe(t, app)
	gitIn(t, app, "add", recipe)
	gitIn(t, app, "commit", "-q", "-m", "recipe")
	// A recipe of the repository's top is not the folder's.
	writeRecipe(t, repo)
	gitIn(t, repo, "add", recipe)
	gitIn(t, repo, "commit", "-q", "-m", "top recipe")

	setLocal(t, app)
	fa := readAutomations(t, app)
	if fa.State != AutomationsLocal {
		t.Fatalf("state = %q, want local", fa.State)
	}
	wantPaths(t, "Tracked", fa.Tracked, []string{recipe})
	if top := readAutomations(t, repo); top.State != AutomationsGit {
		t.Fatalf("the top's state = %q, want git (the line is the subfolder's)", top.State)
	}

	if err := UntrackAutomations(t.Context(), Options{Folder: app}); err != nil {
		t.Fatal(err)
	}
	fa = readAutomations(t, app)
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{recipe})
	if got := gitIn(t, repo, "ls-files", "--", recipe); got != recipe {
		t.Fatalf("the top's recipe left the index: ls-files = %q", got)
	}
}

func TestUntrackAutomations_IndexLocked(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	gitIn(t, dir, "add", recipe)
	gitIn(t, dir, "commit", "-q", "-m", "recipe")
	setLocal(t, dir)
	lock := filepath.Join(dir, ".git", "index.lock")
	writeFile(t, dir, filepath.Join(".git", "index.lock"), "")
	err := UntrackAutomations(t.Context(), Options{Folder: dir})
	if err == nil || !strings.Contains(err.Error(), "index.lock") {
		t.Fatalf("err = %v, want one naming index.lock", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	fa := readAutomations(t, dir)
	wantPaths(t, "Tracked", fa.Tracked, []string{recipe})
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{})
}

func TestAutomationsState_NoGitBinary(t *testing.T) {
	dir := newRepo(t)
	setLocal(t, dir)
	var run workbenchcheck.Runner = func(context.Context, string, []byte, string, ...string) ([]byte, int, error) {
		t.Fatal("git ran without a located binary")
		return nil, 0, nil
	}
	o := Options{Folder: dir, Run: run, Locate: func() (string, bool) { return "", false }}
	fa, err := ReadFolderAutomations(t.Context(), o)
	if !errors.Is(err, ErrGitMissing) {
		t.Fatalf("err = %v, want ErrGitMissing", err)
	}
	if fa.State != AutomationsLocal {
		t.Fatalf("state = %q, want local from our line alone", fa.State)
	}
	setGit(t, dir)
	if fa, _ := ReadFolderAutomations(t.Context(), o); fa.State != AutomationsGit {
		t.Fatalf("state = %q, want git from our line alone", fa.State)
	}
	if err := UntrackAutomations(t.Context(), o); !errors.Is(err, ErrGitMissing) {
		t.Fatalf("untrack err = %v, want ErrGitMissing", err)
	}
}

// A per-file negation inside an ignored directory sends that recipe to git:
// the directory does not count as ignored.
func TestAutomationsState_PerFileNegationInsideAnIgnoredDir(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	gitIn(t, dir, "add", recipe)
	gitIn(t, dir, "commit", "-q", "-m", "recipe")
	writeFile(t, dir, ".gitignore", ".watchtower/automations/*\n!.watchtower/automations/release.md\n")
	fa := readAutomations(t, dir)
	if fa.State != AutomationsGit || fa.IgnoredBy != "" {
		t.Fatalf("got %+v, want git", fa)
	}
	if err := UntrackAutomations(t.Context(), Options{Folder: dir}); err == nil {
		t.Fatal("UntrackAutomations succeeded while a recipe is not ignored")
	}
	if got := gitIn(t, dir, "ls-files", "--", recipe); got != recipe {
		t.Fatalf("index changed: ls-files = %q", got)
	}

	setLocal(t, dir) // the directory itself is now ignored: release.md cannot be re-included
	if fa := readAutomations(t, dir); fa.State != AutomationsLocal {
		t.Fatalf("with our line: got %+v, want local", fa)
	}
}

// git reports no negation for a directory that does not exist: overridden
// with no IgnoredBy.
func TestAutomationsState_NegationWithTheDirAbsent(t *testing.T) {
	dir := newRepo(t)
	setLocal(t, dir)
	writeFile(t, dir, ".gitignore", "!.watchtower/automations/\n")
	fa := readAutomations(t, dir)
	if fa.State != AutomationsOverridden || fa.IgnoredBy != "" {
		t.Fatalf("got %+v, want overridden with no IgnoredBy", fa)
	}
}

// StagedRemoval lists only removals whose file is still on disk.
func TestAutomationsState_StagedRemovalOnlyKeptFiles(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	writeFile(t, dir, ".watchtower/automations/gone.md", "# gone\n")
	gitIn(t, dir, "add", ".watchtower")
	gitIn(t, dir, "commit", "-q", "-m", "recipes")
	setLocal(t, dir)
	gitIn(t, dir, "rm", "-q", ".watchtower/automations/gone.md")
	gitIn(t, dir, "rm", "-q", "--cached", recipe)
	fa := readAutomations(t, dir)
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{recipe})

	// A parent replaced by a file: that removal's file is gone too.
	if err := os.RemoveAll(filepath.Join(dir, ".watchtower")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, ".watchtower", "now a file\n")
	fa = readAutomations(t, dir)
	wantPaths(t, "StagedRemoval", fa.StagedRemoval, []string{})
}

// A folder inside the repository's git dir is not a work tree.
func TestAutomationsState_FolderInsideGitDir(t *testing.T) {
	dir := newRepo(t)
	o := Options{
		Folder: filepath.Join(dir, ".git", "info"),
		Run: func(context.Context, string, []byte, string, ...string) ([]byte, int, error) {
			t.Fatal("a git process ran inside the git dir")
			return nil, 0, nil
		},
	}
	fa, err := ReadFolderAutomations(t.Context(), o)
	if err != nil || fa.State != AutomationsNotGit {
		t.Fatalf("got %+v, %v; want not_git", fa, err)
	}
}

// An untracked recipe an exception rule leaves visible to `git add .`
// makes the directory count as not ignored.
func TestAutomationsState_UntrackedExceptionIsNotIgnored(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	writeFile(t, dir, ".gitignore", ".watchtower/automations/*\n!.watchtower/automations/release.md\n")
	fa := readAutomations(t, dir)
	if fa.State != AutomationsGit || fa.IgnoredBy != "" {
		t.Fatalf("got %+v, want git", fa)
	}
	wantPaths(t, "Untracked", fa.Untracked, []string{recipe})
	wantPaths(t, "Tracked", fa.Tracked, []string{})

	// With our line the directory itself is ignored and git cannot
	// re-include a file under it: local.
	setLocal(t, dir)
	if fa := readAutomations(t, dir); fa.State != AutomationsLocal || len(fa.Untracked) != 0 {
		t.Fatalf("with our line: got %+v, want local", fa)
	}
}

// The untracked recipes are probed with the tracked ones, so a negation
// that re-includes one is named.
func TestAutomationsVerdict_NamesAnUntrackedRecipesNegation(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	writeFile(t, dir, ".gitignore", ".watchtower/automations/*\n!.watchtower/automations/release.md\n")
	r, err := open(Options{Folder: dir})
	if err != nil {
		t.Fatal(err)
	}
	source, ignoring, err := r.automationsVerdict(t.Context(), []string{}, []string{recipe})
	if err != nil || ignoring || source != ".gitignore:2:!.watchtower/automations/release.md" {
		t.Fatalf("got %q, %v, %v; want the negation, not ignoring", source, ignoring, err)
	}
}

// A recipe directory ls-files cannot read fails the read instead of an
// empty untracked list passing for "everything ignored".
func TestAutomationsState_UnreadableRecipeDirFails(t *testing.T) {
	dir := newRepo(t)
	writeRecipe(t, dir)
	writeFile(t, dir, ".gitignore", ".watchtower/automations/*\n!.watchtower/automations/release.md\n")
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0311 directory")
	}
	rd := filepath.Join(dir, ".watchtower", "automations")
	if err := os.Chmod(rd, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rd, 0o755) })
	fa, err := ReadFolderAutomations(t.Context(), Options{Folder: dir})
	if err == nil {
		t.Fatalf("got %+v with no error, want the unreadable directory reported", fa)
	}
}

// A recipe directory that is a link is never listed: git does not descend
// into a link, so there is nothing to read, and the state comes from git
// (the unreadable target would fail any read through the link).
func TestAutomationsState_LinkedRecipeDirIsNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0o000 directory")
	}
	dir := newRepo(t)
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".watchtower"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, ".watchtower", "automations")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(target, 0o755) })
	fa, err := ReadFolderAutomations(t.Context(), Options{Folder: dir})
	if err != nil {
		t.Fatalf("got %v, want the link left unread", err)
	}
	if fa.State != AutomationsGit || len(fa.Tracked) != 0 || len(fa.Untracked) != 0 {
		t.Fatalf("got %+v, want git with nothing listed", fa)
	}
}

// A file (not a directory) at the recipe path is not ignored by our
// directory-only line: git status still shows it, so the state is never
// local, tracked or untracked.
func TestAutomationsState_FileAtTheRecipePathIsNotLocal(t *testing.T) {
	for _, tracked := range []bool{true, false} {
		dir := newRepo(t)
		if err := os.MkdirAll(filepath.Join(dir, ".watchtower"), 0o755); err != nil {
			t.Fatal(err)
		}
		if tracked {
			commit(t, dir, ".watchtower/automations", "not a folder\n", "a file")
		} else {
			writeFile(t, dir, ".watchtower/automations", "not a folder\n")
		}
		setLocal(t, dir)
		fa, err := ReadFolderAutomations(t.Context(), Options{Folder: dir})
		if err != nil {
			t.Fatal(err)
		}
		if fa.State != AutomationsOverridden {
			t.Fatalf("tracked=%v: got %+v, want overridden (our line does not ignore a file)", tracked, fa)
		}
		if st := gitIn(t, dir, "status", "--porcelain", "--", ".watchtower/automations"); !tracked && st == "" {
			t.Fatal("git status should show the untracked file")
		}
	}
}
