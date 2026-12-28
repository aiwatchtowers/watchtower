package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi" //nolint:gosec // G504 is about Go before 1.6.3; a local test server only
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/proctest"
)

const (
	recipeRel  = ".watchtower/automations/acme.yml"
	recipeText = "name: Acme\nsteps: []\n"
)

// recipeRepo is a checkout of main whose origin is a bare repository on
// disk; both hold one commit.
type recipeRepo struct {
	dir, origin, scratch string
}

func newRecipeRepo(t *testing.T) *recipeRepo { return newRecipeRepoOn(t, "main") }

func newRecipeRepoOn(t *testing.T, branch string) *recipeRepo {
	t.Helper()
	gitBin(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := &recipeRepo{dir: filepath.Join(root, "work"), origin: filepath.Join(root, "origin.git"),
		scratch: filepath.Join(root, "automation-push")}
	gitIn(t, root, "init", "-q", "--bare", "-b", branch, f.origin)
	gitIn(t, root, "init", "-q", "-b", branch, f.dir)
	gitIn(t, f.dir, "remote", "add", Remote, f.origin)
	commit(t, f.dir, "README.md", "hello\n", "init")
	gitIn(t, f.dir, "push", "-q", Remote, branch)
	return f
}

func (f *recipeRepo) options(r *recorder) Options {
	o := Options{Folder: f.dir, Scratch: f.scratch}
	if r != nil {
		o.Run = r.run
	}
	return o
}

func (f *recipeRepo) fetch(t *testing.T) MainRef {
	t.Helper()
	main, err := FetchMain(context.Background(), f.options(nil))
	require.NoError(t, err)
	return main
}

// build is a commit of recipeText at recipeRel on top of origin's main.
func (f *recipeRepo) build(t *testing.T) (string, MainRef) {
	t.Helper()
	main := f.fetch(t)
	c, _, err := BuildRecipeCommit(context.Background(), f.options(nil),
		RecipeCommit{Rel: recipeRel, Slug: "acme", Text: []byte(recipeText), Main: main})
	require.NoError(t, err)
	return c, main
}

func (f *recipeRepo) originMain(t *testing.T) string {
	t.Helper()
	return gitIn(t, f.origin, "rev-parse", "refs/heads/main")
}

// colleaguePushes puts a commit on origin's main that the checkout has not
// fetched.
func (f *recipeRepo) colleaguePushes(t *testing.T) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, filepath.Dir(other), "clone", "-q", f.origin, other)
	commit(t, other, "theirs.txt", "theirs\n", "theirs")
	gitIn(t, other, "push", "-q", Remote, "main")
	return gitIn(t, other, "rev-parse", "HEAD")
}

// addFile writes name below dir, making its folders, and commits it.
func addFile(t *testing.T, dir, name, content string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), mode))
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "-q", "-m", "add "+name)
}

func script(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755))
}

// prePush installs body as the checkout's own pre-push hook.
func (f *recipeRepo) prePush(t *testing.T, body string) {
	t.Helper()
	hooks := filepath.Join(f.dir, ".git", "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	script(t, filepath.Join(hooks, "pre-push"), body)
}

func (f *recipeRepo) assertScratchEmpty(t *testing.T) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(f.scratch, "*"))
	require.NoError(t, err)
	assert.Empty(t, left, "scratch files left behind")
	assert.NotContains(t, gitIn(t, f.dir, "worktree", "list", "--porcelain"), f.scratch, "a scratch worktree is still registered")
}

// afterConfig is before called with args without their leading -c pairs.
func afterConfig(before func([]string)) func([]string) {
	return func(args []string) {
		for len(args) > 1 && args[0] == "-c" {
			args = args[2:]
		}
		before(args)
	}
}

// --- reading ---

func TestFetchMain_ReadsDefaultBranchName(t *testing.T) {
	f := newRecipeRepoOn(t, "trunk")
	gitIn(t, f.dir, "push", "-q", Remote, "trunk:main") // a branch main that is not the default one
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, f.dir, "clone", "-q", f.origin, other)
	commit(t, other, "new.txt", "new\n", "new")
	gitIn(t, other, "push", "-q", Remote, "trunk")

	want := MainRef{Branch: "trunk", Commit: gitIn(t, other, "rev-parse", "HEAD")}
	assert.Equal(t, want, f.fetch(t))
	assert.Equal(t, want.Commit, gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/trunk"))
}

func TestFetchMain_EmptyOrigin(t *testing.T) {
	f := newRecipeRepo(t)
	empty := filepath.Join(t.TempDir(), "empty.git")
	gitIn(t, f.dir, "init", "-q", "--bare", empty)
	gitIn(t, f.dir, "remote", "set-url", Remote, empty)
	_, err := FetchMain(context.Background(), f.options(nil))
	assert.ErrorIs(t, err, ErrNoDefaultBranch)
}

func TestFetchMain_ForkPushURL(t *testing.T) {
	f := newRecipeRepo(t)
	rec := &recorder{}
	gitIn(t, f.dir, "remote", "set-url", "--push", Remote, "https://example.com/acme/fork.git")
	_, err := FetchMain(context.Background(), f.options(rec))
	require.ErrorIs(t, err, ErrForkPushURL)
	assert.NotContains(t, err.Error(), "example.com", "a URL may carry a token")

	// A second push address is one more repository the push would reach.
	gitIn(t, f.dir, "remote", "set-url", "--push", Remote, f.origin)
	gitIn(t, f.dir, "remote", "set-url", "--push", "--add", Remote, "https://example.com/acme/fork.git")
	_, err = FetchMain(context.Background(), f.options(rec))
	require.ErrorIs(t, err, ErrForkPushURL)
	assert.False(t, rec.ran("ls-remote"), "the network was used")
}

func TestFetchMain_HoldsTheWorktreeLock(t *testing.T) {
	f := newRecipeRepo(t)
	w := newLockWatch(filepath.Join(f.dir, ".git"))
	_, err := FetchMain(context.Background(), f.options(&recorder{before: afterConfig(w.before)}))
	require.NoError(t, err)
	w.assertHeld(t, "fetch")
}

func TestFetchMain_LeavesOriginHeadAlone(t *testing.T) {
	f := newRecipeRepo(t)
	const head = "refs/remotes/origin/HEAD"
	f.fetch(t)
	assert.Empty(t, gitIn(t, f.dir, "for-each-ref", head), "origin/HEAD was made")

	gitIn(t, f.dir, "push", "-q", Remote, "main:other")
	gitIn(t, f.dir, "symbolic-ref", head, "refs/remotes/origin/other")
	gitIn(t, f.dir, "config", "remote.origin.followRemoteHEAD", "always")
	f.fetch(t)
	assert.Equal(t, "refs/remotes/origin/other", gitIn(t, f.dir, "symbolic-ref", head))
}

func TestLocalMain_Order(t *testing.T) {
	f := newRecipeRepo(t)
	first := gitIn(t, f.dir, "rev-parse", "HEAD")
	local := func(remembered string) (MainRef, bool) {
		t.Helper()
		rec := &recorder{}
		main, ok, err := LocalMain(context.Background(), f.options(rec), remembered)
		require.NoError(t, err)
		assert.False(t, rec.ran("fetch") || rec.ran("ls-remote"), "LocalMain used the network")
		return main, ok
	}
	gitIn(t, f.dir, "update-ref", "-d", "refs/remotes/origin/main")
	_, ok := local("main")
	assert.False(t, ok, "a name without its ref does not count")

	set := func(branch string) MainRef {
		t.Helper()
		c := gitIn(t, f.dir, "commit-tree", "HEAD^{tree}", "-p", first, "-m", branch)
		gitIn(t, f.dir, "update-ref", "refs/remotes/origin/"+branch, c)
		return MainRef{Branch: branch, Commit: c}
	}
	for _, branch := range []string{"master", "main"} { // the later one wins
		want := set(branch)
		got, ok := local("")
		assert.True(t, ok)
		assert.Equal(t, want, got)
	}
	trunk := set("team/trunk")
	gitIn(t, f.dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/team/trunk")
	got, _ := local("")
	assert.Equal(t, trunk, got, "origin/HEAD goes before main")
	release := set("release")
	got, _ = local("release")
	assert.Equal(t, release, got, "the server's name goes first")
	got, _ = local("gone")
	assert.Equal(t, trunk, got, "a remembered name without its ref falls through")
	got, _ = local("team")
	assert.Equal(t, trunk, got, "a folder of refs is no branch")
}

func TestReadVersions(t *testing.T) {
	f := newRecipeRepo(t)
	ctx := context.Background()
	blob := func(text string) string {
		t.Helper()
		id, err := RecipeBlobID(ctx, f.options(nil), []byte(text))
		require.NoError(t, err)
		return id
	}
	addFile(t, f.dir, recipeRel, "base\n", 0o644)
	base := gitIn(t, f.dir, "rev-parse", "HEAD")
	gitIn(t, f.dir, "switch", "-q", "-c", "feature")
	addFile(t, f.dir, recipeRel, "head\n", 0o644)
	head := gitIn(t, f.dir, "rev-parse", "HEAD")
	gitIn(t, f.dir, "switch", "-q", "main")
	addFile(t, f.dir, recipeRel, "main\n", 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	main := f.fetch(t)
	got, err := ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.True(t, got.OnMain)
	gitIn(t, f.dir, "switch", "-q", "feature")
	writeFile(t, f.dir, recipeRel, "index\n")
	gitIn(t, f.dir, "add", recipeRel)
	gitIn(t, f.dir, "config", "core.autocrlf", "input") // a filter would hash "file\n"
	writeFile(t, f.dir, recipeRel, "file\r\n")

	want := RecipeVersions{Main: blob("main\n"), Head: blob("head\n"),
		Index: blob("index\n"), File: blob("file\r\n"), HeadCommit: head}
	got, err = ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	// The same from a bench folder below the top level.
	sub := f.options(nil)
	sub.Folder = filepath.Join(f.dir, ".watchtower")
	got, err = ReadRecipeVersions(ctx, sub, "automations/acme.yml", main)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	got, err = ReadRecipeVersions(ctx, f.options(nil), ".watchtower/automations/none.yml", main)
	require.NoError(t, err)
	assert.Equal(t, RecipeVersions{HeadCommit: head}, got)

	built, err := ReadRecipeBase(ctx, sub, "automations/acme.yml", head, main)
	require.NoError(t, err)
	assert.Equal(t, RecipeBase{Own: blob("head\n"), Merge: blob("base\n"), MergeCommit: base}, built)

	onMain, text, err := RecipeOnMain(ctx, sub, "automations/acme.yml", main)
	require.NoError(t, err)
	assert.Equal(t, want.Main, onMain)
	assert.Equal(t, "main\n", string(text))
}

// An index entry in conflict equals no version, so nobody takes it for
// HEAD's (stage 2 is).
func TestReadVersions_UnmergedIndex(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "head\n", 0o644)
	blob := gitIn(t, f.dir, "rev-parse", "HEAD:"+recipeRel)
	r, err := open(f.options(nil))
	require.NoError(t, err)
	_, _, err = r.o.Run(context.Background(), f.dir,
		fmt.Appendf(nil, "0 %s\t%s\n100644 %s 2\t%s\n", strings.Repeat("0", 40), recipeRel, blob, recipeRel),
		r.bin, "update-index", "--index-info")
	require.NoError(t, err)
	got, err := ReadRecipeVersions(context.Background(), f.options(nil), recipeRel, f.fetch(t))
	require.NoError(t, err)
	assert.Equal(t, blob, got.Head)
	assert.Equal(t, unmergedIndex, got.Index)
}

func TestReadVersions_UnbornAndDetachedHead(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.fetch(t)
	ctx := context.Background()
	gitIn(t, f.dir, "switch", "-q", "--detach")
	got, err := ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, RecipeVersions{HeadCommit: main.Commit}, got)

	gitIn(t, f.dir, "switch", "-q", "--orphan", "fresh")
	got, err = ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, RecipeVersions{}, got)

	commit(t, f.dir, "alone.txt", "alone\n", "no common history")
	got, err = ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, RecipeVersions{HeadCommit: gitIn(t, f.dir, "rev-parse", "HEAD")}, got)
}

func TestReadRecipeBase_Unknown(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "head\n", 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	main := f.fetch(t)
	for name, base := range map[string]string{
		"none": "", "gone": strings.Repeat("a", 40), "no commit": gitIn(t, f.dir, "rev-parse", "HEAD:"+recipeRel),
	} {
		got, err := ReadRecipeBase(context.Background(), f.options(nil), recipeRel, base, main)
		require.NoError(t, err, name)
		assert.Equal(t, RecipeBase{}, got, name)
	}
	gitIn(t, f.dir, "switch", "-q", "--orphan", "fresh")
	addFile(t, f.dir, recipeRel, "alone\n", 0o644)
	got, err := ReadRecipeBase(context.Background(), f.options(nil), recipeRel, gitIn(t, f.dir, "rev-parse", "HEAD"), main)
	require.NoError(t, err)
	assert.Equal(t, RecipeBase{Own: gitIn(t, f.dir, "rev-parse", "HEAD:"+recipeRel)}, got, "no common history")
}

func TestReadVersions_SymlinkOnMain(t *testing.T) {
	f := newRecipeRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, filepath.Dir(recipeRel)), 0o755))
	require.NoError(t, os.Symlink("../../README.md", filepath.Join(f.dir, recipeRel)))
	gitIn(t, f.dir, "add", recipeRel)
	gitIn(t, f.dir, "commit", "-q", "-m", "link")
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	main := f.fetch(t)
	gitIn(t, f.dir, "switch", "-q", "--detach", "HEAD^")
	_, err := ReadRecipeVersions(context.Background(), f.options(nil), recipeRel, main)
	require.ErrorIs(t, err, ErrNotRegularFile)
	_, _, err = BuildRecipeCommit(context.Background(), f.options(nil),
		RecipeCommit{Rel: recipeRel, Slug: "acme", Text: []byte(recipeText), Main: main})
	assert.ErrorIs(t, err, ErrNotRegularFile)
}

func TestIsAncestor(t *testing.T) {
	f := newRecipeRepo(t)
	first := gitIn(t, f.dir, "rev-parse", "HEAD")
	commit(t, f.dir, "b.txt", "b\n", "b")
	second := gitIn(t, f.dir, "rev-parse", "HEAD")
	for _, c := range []struct {
		commit, of string
		want       bool
	}{
		{first, second, true}, {first, first, true}, {second, first, false},
		{strings.Repeat("a", 40), second, false}, {first, strings.Repeat("a", 40), false},
		{"", second, false}, {first, "", false},
	} {
		got, err := IsAncestor(context.Background(), f.options(nil), c.commit, c.of)
		require.NoError(t, err)
		assert.Equal(t, c.want, got, "%q in %q", c.commit, c.of)
	}
}

// --- building ---

func TestBuildRecipeCommit_FolderBelowTopLevel(t *testing.T) {
	f := newRecipeRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "apps", "acme"), 0o755))
	o := f.options(nil)
	o.Folder = filepath.Join(f.dir, "apps", "acme")
	main := f.fetch(t)
	c, blob, err := BuildRecipeCommit(context.Background(), o,
		RecipeCommit{Rel: recipeRel, Slug: "acme", Text: []byte(recipeText), Main: main})
	require.NoError(t, err)
	assert.Equal(t, "apps/acme/"+recipeRel, gitIn(t, f.dir, "diff-tree", "--no-commit-id", "--name-only", "-r", c))
	assert.Equal(t, blob, gitIn(t, f.dir, "rev-parse", c+":apps/acme/"+recipeRel))
	assert.Equal(t, main.Commit, gitIn(t, f.dir, "rev-parse", c+"^"))

	_, _, err = BuildRecipeCommit(context.Background(), o,
		RecipeCommit{Rel: "../acme.yml", Slug: "acme", Text: []byte(recipeText), Main: main})
	assert.Error(t, err, "a path outside the folder")
}

func TestBuildRecipeCommit_KeepsBytesUnderAutocrlf(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "config", "core.autocrlf", "true")
	const text = "name: Acme\r\nsteps: []\n\r\n"
	c, blob, err := BuildRecipeCommit(context.Background(), f.options(nil),
		RecipeCommit{Rel: recipeRel, Slug: "acme", Text: []byte(text), Main: f.fetch(t)})
	require.NoError(t, err)
	assert.Equal(t, blob, gitIn(t, f.dir, "rev-parse", c+":"+recipeRel))
	onMain, got, err := RecipeOnMain(context.Background(), f.options(nil), recipeRel, MainRef{Commit: c})
	require.NoError(t, err)
	assert.Equal(t, blob, onMain)
	assert.Equal(t, text, string(got))
	id, err := RecipeBlobID(context.Background(), f.options(nil), []byte(text))
	require.NoError(t, err)
	assert.Equal(t, blob, id)
}

func TestBuildRecipeCommit_KeepsMode(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "old\n", 0o755)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	c, _ := f.build(t)
	assert.True(t, strings.HasPrefix(gitIn(t, f.dir, "ls-tree", c, "--", recipeRel), "100755 blob "))
}

func TestBuildRecipeCommit_Delete(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "old\n", 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	c, blob, err := BuildRecipeCommit(context.Background(), f.options(nil),
		RecipeCommit{Rel: recipeRel, Slug: "acme", Delete: true, Main: f.fetch(t)})
	require.NoError(t, err)
	assert.Empty(t, blob)
	assert.Equal(t, "D\t"+recipeRel, gitIn(t, f.dir, "diff-tree", "--no-commit-id", "--name-status", "-r", c))
}

func TestBuildRecipeCommit_Message(t *testing.T) {
	f := newRecipeRepo(t)
	message := func(c RecipeCommit) string {
		t.Helper()
		c.Rel, c.Slug, c.Main = recipeRel, "acme", f.fetch(t)
		id, _, err := BuildRecipeCommit(context.Background(), f.options(nil), c)
		require.NoError(t, err)
		return gitIn(t, f.dir, "log", "-1", "--format=%B", id)
	}
	assert.Equal(t, "automations: add acme", message(RecipeCommit{Text: []byte(recipeText)}))
	addFile(t, f.dir, recipeRel, "old\n", 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	assert.Equal(t, "automations: update acme", message(RecipeCommit{Text: []byte(recipeText)}))
	assert.Equal(t, "automations: delete acme", message(RecipeCommit{Delete: true}))
}

func TestBuildRecipeCommit_NoIdentity(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.fetch(t)
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		require.NoError(t, os.Unsetenv(k)) // gitBin's t.Setenv puts it back
	}
	_, _, err := BuildRecipeCommit(context.Background(), f.options(nil),
		RecipeCommit{Rel: recipeRel, Slug: "acme", Text: []byte(recipeText), Main: main})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Please tell me who you are")
	assert.False(t, IsNetworkError(err))
	f.assertScratchEmpty(t)
}

func TestBuildRecipeCommit_ReusesALeftoverIndexFile(t *testing.T) {
	f := newRecipeRepo(t)
	index := recipeScratch(f.scratch, "recipe-index", filepath.Join(f.dir, ".git"))
	require.NoError(t, os.MkdirAll(f.scratch, 0o700))
	for _, name := range []string{index, index + ".lock"} { // a run killed while it wrote the index
		require.NoError(t, os.WriteFile(name, []byte("half an index"), 0o600))
	}
	c, _ := f.build(t)
	assert.Equal(t, recipeRel, gitIn(t, f.dir, "diff-tree", "--no-commit-id", "--name-only", "-r", c))
	f.assertScratchEmpty(t)
}

// --- pushing ---

func TestPush_LeavesFolderUntouched(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "switch", "-q", "-c", "feature")
	commit(t, f.dir, "feature.txt", "feature\n", "unpushed")
	writeFile(t, f.dir, "staged.txt", "staged\n")
	gitIn(t, f.dir, "add", "staged.txt")
	writeFile(t, f.dir, "README.md", "dirty\n")
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, filepath.Dir(recipeRel)), 0o755))
	writeFile(t, f.dir, recipeRel, "edited after the approval\n")
	t.Setenv("GIT_OPTIONAL_LOCKS", "0") // the test's own status leaves the index alone
	state := func() map[string]string {
		return map[string]string{
			"index": readFile(t, f.dir, ".git/index"), "HEAD": readFile(t, f.dir, ".git/HEAD"),
			"status": gitIn(t, f.dir, "status", "--porcelain", "-uall"),
			"branch": gitIn(t, f.dir, "for-each-ref", "refs/heads"),
			"file":   readFile(t, f.dir, recipeRel),
		}
	}
	before := state()
	c, main := f.build(t)
	assert.Equal(t, before, state(), "after the build")
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushOutcome{Verdict: PushOK}, res)
	assert.Equal(t, before, state(), "after the push")
	assert.Equal(t, c, f.originMain(t))
	assert.Equal(t, strings.TrimSpace(recipeText), gitIn(t, f.origin, "show", c+":"+recipeRel))
	assert.Equal(t, recipeRel, gitIn(t, f.origin, "diff", "--name-only", main.Commit, c))
	f.assertScratchEmpty(t)
}

func TestPush_HookRunsInFolder(t *testing.T) {
	f := newRecipeRepo(t)
	log := filepath.Join(t.TempDir(), "log")
	f.prePush(t, "{ pwd -P; cat; } > '"+log+"'")
	c, main := f.build(t)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushOK, res.Verdict)
	raw, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("%s\n%s %s refs/heads/main %s\n", f.dir, c, c, main.Commit), string(raw))
}

func TestPush_NeverForces(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "config", "remote.origin.push", "+refs/heads/*:refs/heads/*")
	c, main := f.build(t)
	theirs := f.colleaguePushes(t)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushRaced, res.Verdict)
	assert.Equal(t, theirs, f.originMain(t))
}

func TestPush_RemoteRefusal(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	script(t, filepath.Join(f.origin, "hooks", "pre-receive"), "echo 'main is protected' >&2\nexit 1")
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushOutcome{Verdict: PushRemoteRefused, Detail: "remote: main is protected"}, res)
	assert.Equal(t, main.Commit, f.originMain(t))
}

func TestPush_RefLockIsARace(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	writeFile(t, f.origin, "refs/heads/main.lock", "") // somebody else's push holds the ref
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushRaced, res.Verdict)
}

// Each server words the same lost race its own way.
func TestPushVerdict_RemoteRejections(t *testing.T) {
	for summary, want := range map[string]PushVerdict{
		"[rejected] (fetch first)": PushRaced,
		"[remote rejected] (cannot lock ref 'refs/heads/main': is at 1 but expected 2)": PushRaced,
		"[remote rejected] (failed to update ref)":                                      PushRaced,
		"[remote rejected] (incorrect old value provided)":                              PushRaced,
		"[remote rejected] (reference already exists)":                                  PushRaced,
		"[remote rejected] (protected branch hook declined)":                            PushRemoteRefused,
		"[remote failure] (remote failed to report status)":                             PushFailed,
	} {
		assert.Equal(t, want, refVerdict(summary), summary)
	}
}

func TestPush_HookDetailWithoutGitLines(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	push := func() PushOutcome {
		t.Helper()
		res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
		require.NoError(t, err)
		assert.Equal(t, main.Commit, f.originMain(t))
		return res
	}
	f.prePush(t, "echo 'acme.yml:1: a secret' >&2\necho 'error: the check failed' >&2\nexit 1")
	assert.Equal(t, PushOutcome{Verdict: PushHookRefused, Detail: "acme.yml:1: a secret\nerror: the check failed"}, push())

	f.prePush(t, "echo first >&2\nprintf '%03000d\\nlast' 0 >&2\necho >&2\nexit 1")
	res := push()
	assert.Len(t, []rune(res.Detail), 2000)
	assert.True(t, strings.HasSuffix(res.Detail, "0\nlast"), "the last lines are kept")

	f.prePush(t, "echo 'only on stdout'\nexit 1") // git passes a pre-push hook's stdout through
	assert.Equal(t, PushOutcome{Verdict: PushHookRefused, Detail: "only on stdout"}, push())

	assert.Equal(t, "why", withoutGitLines("why\nerror: failed to push some refs to 'x'\nhint: one\nhint: two"))
}

func TestPush_HookPrintsAFakeRefLine(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	f.prePush(t, `printf '!\t%s:refs/heads/main\t[rejected] (fetch first)\n' `+main.Commit+`
printf '!\tHEAD:refs/heads/main\t[remote rejected] (no)\n'
exit 1`)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushHookRefused, res.Verdict)
}

func TestPush_KillsHangingHook(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	fifo := filepath.Join(t.TempDir(), "pids")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	f.prePush(t, "sleep 1000000 &\necho $$ $! > '"+fifo+"'\nwait")

	ctx, cancel := context.WithCancel(context.Background())
	o := f.options(nil)
	o.PushContext = func(context.Context) (context.Context, context.CancelFunc) { return ctx, cancel }
	type result struct {
		res PushOutcome
		err error
	}
	done, got := make(chan struct{}), result{}
	go func() {
		defer close(done)
		got.res, got.err = PushRecipeCommit(context.Background(), o, c, main)
	}()
	t.Cleanup(func() { cancel(); <-done })
	opened := make(chan []byte, 1)
	go func() {
		raw, _ := os.ReadFile(fifo) // opens once the hook does
		opened <- raw
	}()
	var raw []byte
	select {
	case raw = <-opened:
	case <-done:
		t.Fatalf("the push ended before its hook ran: %+v, %v", got.res, got.err)
	}
	var pids []int
	for _, s := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(s)
		require.NoError(t, err)
		pids = append(pids, pid)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	}
	require.Len(t, pids, 2)
	cancel() // the limit
	<-done
	require.NoError(t, got.err)
	assert.Equal(t, PushTimedOut, got.res.Verdict)
	for _, pid := range pids {
		proctest.WaitProcessExit(t, pid)
	}
	assert.Equal(t, main.Commit, f.originMain(t))
}

// The caller going away is no verdict on the push.
func TestPush_CallerCanceled(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &recorder{before: func(args []string) {
		if args[0] == "push" {
			cancel()
		}
	}}
	_, err := PushRecipeCommit(ctx, f.options(rec), c, main)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, main.Commit, f.originMain(t))
}

// hookOnlyOnMain gives main a tracked pre-push hook that logs its folder
// and exits with code, and leaves the checkout on a branch without it.
func (f *recipeRepo) hookOnlyOnMain(t *testing.T, hooksPath string, code int) (log string) {
	t.Helper()
	log = f.checkOnlyOnMain(t, "scripts/hooks/pre-push", code)
	gitIn(t, f.dir, "config", "core.hooksPath", hooksPath)
	return log
}

// checkOnlyOnMain is hookOnlyOnMain with the script at name and no config.
func (f *recipeRepo) checkOnlyOnMain(t *testing.T, name string, code int) (log string) {
	t.Helper()
	log = filepath.Join(t.TempDir(), "log")
	addFile(t, f.dir, name,
		fmt.Sprintf("#!/bin/sh\npwd -P >> '%s'\nls README.md >> '%s'\necho checked >&2\nexit %d\n", log, log, code), 0o755)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "-c", "old", "HEAD^")
	return log
}

func TestPush_MissingHookRunsFromMainCheckout(t *testing.T) {
	for _, c := range []struct {
		name             string
		absolute, sparse bool
		code             int
		want             PushOutcome
	}{
		{name: "passes", want: PushOutcome{Verdict: PushOK}},
		{name: "refuses", code: 1, want: PushOutcome{Verdict: PushHookRefused, Detail: "checked"}},
		{name: "absolute hooksPath", absolute: true, code: 1, want: PushOutcome{Verdict: PushHookRefused, Detail: "checked"}},
		{name: "sparse checkout", sparse: true, code: 1, want: PushOutcome{Verdict: PushHookRefused, Detail: "checked"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			hooksPath := "scripts/hooks"
			if c.absolute {
				hooksPath = filepath.Join(f.dir, hooksPath)
			}
			log := f.hookOnlyOnMain(t, hooksPath, c.code)
			if c.sparse {
				gitIn(t, f.dir, "sparse-checkout", "set", "docs")
			}
			id, main := f.build(t)
			w := newLockWatch(filepath.Join(f.dir, ".git"))
			res, err := PushRecipeCommit(context.Background(), f.options(&recorder{before: afterConfig(w.before)}), id, main)
			require.NoError(t, err)
			assert.Equal(t, c.want, res)
			w.assertHeld(t, "worktree add", "worktree remove")
			raw, err := os.ReadFile(log)
			require.NoError(t, err)
			ranIn := recipeScratch(f.scratch, "recipe-main", filepath.Join(f.dir, ".git"))
			assert.Equal(t, ranIn+"\nREADME.md\n", string(raw), "the hook runs once, in a full checkout of main")
			want := main.Commit
			if c.code == 0 {
				want = id
			}
			assert.Equal(t, want, f.originMain(t))
			f.assertScratchEmpty(t)
		})
	}
}

func TestPush_MissingHookNeverSkipsCheck(t *testing.T) {
	for _, c := range []struct {
		name   string
		broken func(t *testing.T, f *recipeRepo, rec *recorder)
	}{
		{"no scratch folder", func(t *testing.T, f *recipeRepo, _ *recorder) {
			require.NoError(t, os.RemoveAll(f.scratch))
			require.NoError(t, os.WriteFile(f.scratch, nil, 0o600))
		}},
		{"git cannot add the worktree", func(_ *testing.T, _ *recipeRepo, rec *recorder) {
			rec.fail = "-c core.sparseCheckout=false worktree add"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			f.hookOnlyOnMain(t, "scripts/hooks", 0)
			id, main := f.build(t)
			rec := &recorder{}
			c.broken(t, f, rec)
			_, err := PushRecipeCommit(context.Background(), f.options(rec), id, main)
			require.Error(t, err)
			assert.Equal(t, main.Commit, f.originMain(t))
			for _, argv := range rec.argv() {
				assert.NotContains(t, argv, "push")
			}
		})
	}
}

func TestPush_ScratchLeftoverIsRemovedByTheNextRun(t *testing.T) {
	for _, needsCheckout := range []bool{true, false} {
		t.Run(fmt.Sprintf("needs checkout %v", needsCheckout), func(t *testing.T) {
			f := newRecipeRepo(t)
			if needsCheckout {
				f.hookOnlyOnMain(t, "scripts/hooks", 0)
			}
			id, main := f.build(t)
			// What a run killed in the middle of its push leaves.
			left := recipeScratch(f.scratch, "recipe-main", filepath.Join(f.dir, ".git"))
			gitIn(t, f.dir, "worktree", "add", "-q", "--detach", left, "HEAD")
			res, err := PushRecipeCommit(context.Background(), f.options(nil), id, main)
			require.NoError(t, err)
			assert.Equal(t, PushOK, res.Verdict)
			f.assertScratchEmpty(t)
		})
	}
}

func TestPush_RemoteWithoutHook(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "config", "core.hooksPath", "scripts/hooks") // neither the branch nor main has the file
	c, main := f.build(t)
	rec := &recorder{}
	res, err := PushRecipeCommit(context.Background(), f.options(rec), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushOK, res.Verdict)
	assert.Equal(t, c, f.originMain(t))
	for _, argv := range rec.argv() {
		assert.NotContains(t, strings.Join(argv, " "), "worktree add", "a checkout nobody needs")
	}
}

func TestPush_UnreachableRemoteFails(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	gitIn(t, f.dir, "remote", "set-url", Remote, filepath.Join(f.origin, "gone"))
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushFailed, res.Verdict)
	assert.Contains(t, res.Detail, "does not appear to be a git repository")
}

func TestIsNetworkError(t *testing.T) {
	failed := func(stderr string) error {
		return fmt.Errorf("reading main: %w", &runError{args: []string{"fetch"}, err: errors.New("exit status 128"), stderr: stderr})
	}
	for _, s := range []string{
		"fatal: unable to access 'https://example.com/acme.git/': Could not resolve host: example.com",
		"ssh: Could not resolve hostname example.com: nodename nor servname provided, or not known",
		"fatal: unable to access 'https://example.com/acme.git/': Failed to connect to example.com port 443 after 3 ms: Couldn't connect to server",
		"ssh: connect to host example.com port 22: Operation timed out",
		"ssh: connect to host example.com port 22: Network is unreachable",
		"ssh: connect to host example.com port 22: Connection refused",
		"kex_exchange_identification: read: Connection reset by peer",
	} {
		assert.True(t, IsNetworkError(failed(s)), s)
	}
	for _, s := range []string{
		"git@example.com: Permission denied (publickey).\nfatal: Could not read from remote repository.", // leak-check:allow: a fake ssh user
		"fatal: could not read Username for 'https://example.com': terminal prompts disabled",
		"remote: Repository not found.",
	} {
		assert.False(t, IsNetworkError(failed(s)), s)
	}
	assert.True(t, IsNetworkError(&runError{args: []string{"fetch"}, err: context.DeadlineExceeded}), "the budget")
	assert.False(t, IsNetworkError(&runError{args: []string{"fetch"}, err: context.Canceled}))
	assert.False(t, IsNetworkError(ErrNoDefaultBranch))
	assert.False(t, IsNetworkError(nil))
}

// --- a pre-push hook of main's the folder does not show ---

// pushChecked pushes from folder and wants the refusal of main's hook.
func (f *recipeRepo) pushChecked(t *testing.T, folder string) {
	t.Helper()
	id, main := f.build(t)
	o := f.options(nil)
	o.Folder = folder
	res, err := PushRecipeCommit(context.Background(), o, id, main)
	require.NoError(t, err)
	assert.Equal(t, PushOutcome{Verdict: PushHookRefused, Detail: "checked"}, res)
	assert.Equal(t, main.Commit, f.originMain(t))
	f.assertScratchEmpty(t)
}

// pushNotTried wants an error and no push; it returns the error's text.
func (f *recipeRepo) pushNotTried(t *testing.T) string {
	t.Helper()
	id, main := f.build(t)
	rec := &recorder{}
	_, err := PushRecipeCommit(context.Background(), f.options(rec), id, main)
	require.Error(t, err)
	assert.Equal(t, main.Commit, f.originMain(t))
	for _, argv := range rec.argv() {
		assert.NotContains(t, argv, "push")
	}
	f.assertScratchEmpty(t)
	return fmt.Sprint(err)
}

func (f *recipeRepo) pushLands(t *testing.T) {
	t.Helper()
	id, main := f.build(t)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), id, main)
	require.NoError(t, err)
	assert.Equal(t, PushOutcome{Verdict: PushOK}, res)
	assert.Equal(t, id, f.originMain(t))
}

func TestPush_HookInAnotherWorktree(t *testing.T) {
	t.Run("on a branch without it", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.hookOnlyOnMain(t, filepath.Join(f.dir, "scripts/hooks"), 1)
		wt := filepath.Join(filepath.Dir(f.dir), "wt")
		gitIn(t, f.dir, "worktree", "add", "-q", "--detach", wt, "main")
		f.pushChecked(t, wt)
	})
	t.Run("deleted but registered", func(t *testing.T) {
		f := newRecipeRepo(t)
		wt := filepath.Join(filepath.Dir(f.dir), "wt")
		f.hookOnlyOnMain(t, filepath.Join(wt, "scripts/hooks"), 1)
		gitIn(t, f.dir, "worktree", "add", "-q", "--detach", wt, "main")
		require.NoError(t, os.RemoveAll(wt))
		f.pushChecked(t, f.dir)
	})
}

func TestPush_HookNotExecutableInTheFolder(t *testing.T) {
	f := newRecipeRepo(t)
	f.hookOnlyOnMain(t, "scripts/hooks", 1)
	addFile(t, f.dir, "scripts/hooks/pre-push", "#!/bin/sh\n", 0o644)
	f.pushChecked(t, f.dir)
}

func TestPush_HooksPathLeadsNowhere(t *testing.T) {
	for _, c := range []struct{ name, wt string }{
		{"a removed worktree", "../gone"},
		{"a removed worktree inside the checkout", ".worktrees/gone"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			f.hookOnlyOnMain(t, filepath.Join(f.dir, c.wt, "scripts/hooks"), 1)
			f.pushNotTried(t)
		})
	}
	t.Run("a folder without the hook is no reason to stop", func(t *testing.T) {
		f := newRecipeRepo(t)
		gitIn(t, f.dir, "config", "core.hooksPath", t.TempDir())
		f.pushLands(t)
	})
}

func TestPush_HookBehindADanglingLink(t *testing.T) {
	link := func(t *testing.T, f *recipeRepo, target, name string) {
		t.Helper()
		path := filepath.Join(f.dir, ".git", name)
		require.NoError(t, os.RemoveAll(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.Symlink(target, path))
	}
	t.Run("the file", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/hooks/pre-push", 1)
		link(t, f, "../../scripts/hooks/pre-push", "hooks/pre-push")
		f.pushChecked(t, f.dir)
	})
	t.Run("the folder", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/hooks/pre-push", 1)
		link(t, f, "../scripts/hooks", "hooks")
		f.pushChecked(t, f.dir)
	})
	t.Run("a file of another name", func(t *testing.T) {
		f := newRecipeRepo(t)
		log := f.checkOnlyOnMain(t, "scripts/check.sh", 1)
		link(t, f, "../../scripts/check.sh", "hooks/pre-push")
		f.pushChecked(t, f.dir)
		raw, err := os.ReadFile(log)
		require.NoError(t, err)
		assert.Contains(t, string(raw), "README.md", "it ran in a full checkout of main")
	})
	t.Run("a loop", func(t *testing.T) {
		f := newRecipeRepo(t)
		link(t, f, "pre-push", "hooks/pre-push")
		f.pushNotTried(t)
	})
	t.Run("out of the repository", func(t *testing.T) {
		f := newRecipeRepo(t)
		link(t, f, filepath.Join(t.TempDir(), "gone.sh"), "hooks/pre-push")
		f.pushNotTried(t)
	})
	t.Run("a file main does not have", func(t *testing.T) {
		f := newRecipeRepo(t)
		link(t, f, "../../scripts/removed.sh", "hooks/pre-push")
		f.pushLands(t)
	})
}

// On this branch the configured folder is a link, on main a real one.
func TestPush_HooksFolderIsALinkOnThisBranch(t *testing.T) {
	f := newRecipeRepo(t)
	f.hookOnlyOnMain(t, "scripts/hooks", 1)
	addFile(t, f.dir, "tools/README", "no hook here\n", 0o644)
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "scripts"), 0o755))
	require.NoError(t, os.Symlink("../tools", filepath.Join(f.dir, "scripts", "hooks")))
	f.pushChecked(t, f.dir)
}

// main itself reaches its hook through links.
func TestPush_HookIsALinkOnMain(t *testing.T) {
	t.Run("the folder", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "tools/hooks/pre-push", 1)
		gitIn(t, f.dir, "switch", "-q", "main")
		require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "scripts"), 0o755))
		require.NoError(t, os.Symlink("../tools/hooks", filepath.Join(f.dir, "scripts", "hooks")))
		gitIn(t, f.dir, "add", "scripts")
		gitIn(t, f.dir, "commit", "-q", "-m", "link")
		gitIn(t, f.dir, "push", "-q", Remote, "main")
		gitIn(t, f.dir, "switch", "-q", "old")
		gitIn(t, f.dir, "config", "core.hooksPath", "scripts/hooks")
		f.pushChecked(t, f.dir)
	})
	for name, target := range map[string]string{"to nothing": "gone.sh", "in a loop": "pre-push", "out of the repository": "/nonexistent/hook"} {
		t.Run(name, func(t *testing.T) {
			f := newRecipeRepo(t)
			path := filepath.Join(f.dir, "scripts/hooks/pre-push")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.Symlink(target, path))
			gitIn(t, f.dir, "add", "scripts")
			gitIn(t, f.dir, "commit", "-q", "-m", "link")
			gitIn(t, f.dir, "push", "-q", Remote, "main")
			gitIn(t, f.dir, "switch", "-q", "-c", "old", "HEAD^")
			gitIn(t, f.dir, "config", "core.hooksPath", "scripts/hooks")
			f.pushNotTried(t)
		})
	}
}

// The disk ignores case, main's tree does not.
func TestPush_HooksPathInAnotherCase(t *testing.T) {
	f := newRecipeRepo(t)
	if out, _ := exec.Command(gitBin(t), "-C", f.dir, "config", "core.ignorecase").Output(); strings.TrimSpace(string(out)) != "true" {
		t.Skip("the disk tells case apart")
	}
	f.hookOnlyOnMain(t, "Scripts/Hooks", 1)
	f.pushChecked(t, f.dir)
}

func TestPush_HooksPathInASubmoduleOfMain(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("a", 40)+",tools")
	gitIn(t, f.dir, "commit", "-q", "-m", "tools")
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "-c", "old", "HEAD^")
	gitIn(t, f.dir, "config", "core.hooksPath", "tools/hooks")
	f.pushNotTried(t)
}

// --- fix round 2 ---

// otherHook makes the configured folder in dir, without the hook.
func otherHook(t *testing.T, dir string) {
	t.Helper()
	hooks := filepath.Join(dir, "scripts", "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	script(t, filepath.Join(hooks, "commit-msg"), "exit 0")
}

// separate moves the git dir to store/work beside the checkout.
func (f *recipeRepo) separate(t *testing.T) {
	t.Helper()
	store := filepath.Join(filepath.Dir(f.dir), "store")
	require.NoError(t, os.MkdirAll(store, 0o755))
	gitIn(t, f.dir, "init", "-q", "--separate-git-dir", filepath.Join(store, "work"))
}

// submodule makes f.dir a checkout of origin inside another repository, on
// a branch one commit behind main.
func (f *recipeRepo) submodule(t *testing.T) {
	t.Helper()
	super := filepath.Join(filepath.Dir(f.dir), "super")
	gitIn(t, f.dir, "init", "-q", "-b", "main", super)
	gitIn(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", f.origin, "sub")
	f.dir = filepath.Join(super, "sub")
	gitIn(t, f.dir, "switch", "-q", "-c", "old", "HEAD^")
}

// linkedWorktree makes f.dir a new linked worktree of itself.
func (f *recipeRepo) linkedWorktree(t *testing.T) {
	t.Helper()
	wt := filepath.Join(filepath.Dir(f.origin), "linked")
	gitIn(t, f.dir, "worktree", "add", "-q", "--detach", wt, "old")
	f.dir = wt
}

// `git worktree list` does not name these folders' own top level.
func TestPush_FolderGitDoesNotListAsAWorktree(t *testing.T) {
	t.Run("a separate git dir", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.hookOnlyOnMain(t, "scripts/hooks", 1)
		otherHook(t, f.dir)
		f.separate(t)
		f.pushChecked(t, f.dir)
	})
	t.Run("a separate git dir and no hook on main", func(t *testing.T) {
		f := newRecipeRepo(t)
		gitIn(t, f.dir, "config", "core.hooksPath", ".husky/_")
		f.separate(t)
		f.pushLands(t)
	})
	t.Run("a submodule", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/hooks/pre-push", 1)
		f.submodule(t)
		gitIn(t, f.dir, "config", "core.hooksPath", "scripts/hooks")
		otherHook(t, f.dir)
		f.pushChecked(t, f.dir)
	})
	t.Run("a worktree moved by hand", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.hookOnlyOnMain(t, "scripts/hooks", 1)
		wt := filepath.Join(filepath.Dir(f.dir), "wt")
		gitIn(t, f.dir, "worktree", "add", "-q", "--detach", wt, "old")
		require.NoError(t, os.Rename(wt, wt+"2"))
		f.dir = wt + "2"
		otherHook(t, f.dir)
		f.pushChecked(t, f.dir)
	})
}

// The store of a bare repository is no work tree: its hooks/pre-push is not
// the tracked file of that name.
func TestPush_BareStoreIsNoWorktree(t *testing.T) {
	f := newRecipeRepo(t)
	f.checkOnlyOnMain(t, "hooks/pre-push", 1)
	bare := filepath.Join(filepath.Dir(f.dir), "bare.git")
	gitIn(t, f.dir, "clone", "-q", "--bare", f.origin, bare)
	wt := filepath.Join(bare, "wt")
	gitIn(t, bare, "worktree", "add", "-q", "--detach", wt, "main^")
	f.dir = wt
	f.pushLands(t)
	gitIn(t, f.origin, "update-ref", "refs/heads/main", "main^")
	// The same store, now with hooks that lead into its work tree.
	require.NoError(t, os.RemoveAll(filepath.Join(bare, "hooks")))
	require.NoError(t, os.Symlink("wt/hooks", filepath.Join(bare, "hooks")))
	f.pushChecked(t, f.dir)
}

// linkOnMain puts a link and whatever is staged on main, and goes to a
// branch without them.
func (f *recipeRepo) linkOnMain(t *testing.T, name, target string) {
	t.Helper()
	gitIn(t, f.dir, "switch", "-q", "main")
	path := filepath.Join(f.dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.Symlink(target, path))
	gitIn(t, f.dir, "add", name)
	gitIn(t, f.dir, "commit", "-q", "-m", "link "+name)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "old")
}

func TestPush_RemovedNestedWorktreeWithLinkedHooks(t *testing.T) {
	gone := func(f *recipeRepo, name string) string { return filepath.Join(f.dir, ".worktrees/gone", name) }
	t.Run("the folder is a link on main", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "tools/hooks/pre-push", 1)
		f.linkOnMain(t, "scripts/hooks", "../tools/hooks")
		gitIn(t, f.dir, "config", "core.hooksPath", gone(f, "scripts/hooks"))
		f.pushNotTried(t)
	})
	t.Run("the installed link has another name", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/check.sh", 1)
		require.NoError(t, os.MkdirAll(filepath.Join(f.dir, ".git/hooks"), 0o755))
		require.NoError(t, os.Symlink(gone(f, "scripts/check.sh"), filepath.Join(f.dir, ".git/hooks/pre-push")))
		assert.Contains(t, f.pushNotTried(t), "scripts/check.sh")
	})
}

// `..` after a link is the parent of where the link leads.
func TestPush_DotDotAfterALink(t *testing.T) {
	t.Run("in the hooks link", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "tools/hooks/pre-push", 1)
		require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "tools", "current"), 0o755))
		require.NoError(t, os.Symlink("tools/current", filepath.Join(f.dir, "current")))
		require.NoError(t, os.RemoveAll(filepath.Join(f.dir, ".git", "hooks")))
		require.NoError(t, os.Symlink("../current/../hooks", filepath.Join(f.dir, ".git", "hooks")))
		f.pushChecked(t, f.dir)
	})
	t.Run("in core.hooksPath", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "tools/hooks/pre-push", 1)
		gitIn(t, f.dir, "config", "core.hooksPath", "current/../hooks")
		require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "tools", "current"), 0o755))
		require.NoError(t, os.Symlink("tools/current", filepath.Join(f.dir, "current")))
		f.pushChecked(t, f.dir)
	})
	t.Run("in a link on main", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "tools/hooks/pre-push", 1)
		gitIn(t, f.dir, "switch", "-q", "main")
		addFile(t, f.dir, "tools/current/README", "x\n", 0o644)
		gitIn(t, f.dir, "switch", "-q", "old")
		f.linkOnMain(t, "current", "tools/current")
		f.linkOnMain(t, "scripts/hooks", "../current/../hooks")
		gitIn(t, f.dir, "config", "core.hooksPath", "scripts/hooks")
		f.pushChecked(t, f.dir)
	})
}

// main has a file named pre-push that is not at the hook's place.
func TestPush_MainHasAPrePushElsewhere(t *testing.T) {
	const onMain = ".husky/pre-push"
	config := func(path string) func(*testing.T, *recipeRepo) {
		return func(t *testing.T, f *recipeRepo) { gitIn(t, f.dir, "config", "core.hooksPath", path) }
	}
	for _, c := range []struct {
		name    string
		onMain  string
		prepare func(*testing.T, *recipeRepo)
		refused bool
	}{
		{"nothing installed", onMain, func(*testing.T, *recipeRepo) {}, false},
		{"nothing installed, no hooks folder", onMain, func(t *testing.T, f *recipeRepo) {
			require.NoError(t, os.RemoveAll(filepath.Join(f.dir, ".git/hooks")))
		}, false},
		{"the git dir is a link", onMain, func(t *testing.T, f *recipeRepo) {
			store := filepath.Join(filepath.Dir(f.dir), "store.git")
			require.NoError(t, os.Rename(filepath.Join(f.dir, ".git"), store))
			require.NoError(t, os.Symlink(store, filepath.Join(f.dir, ".git")))
		}, false},
		{"hooks of the home folder", onMain, func(t *testing.T, f *recipeRepo) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			require.NoError(t, os.Mkdir(filepath.Join(home, ".githooks"), 0o755))
			config("~/.githooks")(t, f)
		}, false},
		{"hooks off", onMain, config("/dev/null"), false},
		{"git's own folder by name", onMain, func(t *testing.T, f *recipeRepo) {
			require.NoError(t, os.MkdirAll(filepath.Join(f.dir, ".git/hooks"), 0o755))
			config(".git/hooks")(t, f)
		}, false},
		{"git's own folder by name, missing", onMain, func(t *testing.T, f *recipeRepo) {
			require.NoError(t, os.RemoveAll(filepath.Join(f.dir, ".git/hooks")))
			config(".git/hooks")(t, f)
		}, false},
		{"git's own folder by its full path, missing", onMain, func(t *testing.T, f *recipeRepo) {
			require.NoError(t, os.RemoveAll(filepath.Join(f.dir, ".git/hooks")))
			config(filepath.Join(f.dir, ".git/hooks"))(t, f)
		}, false},
		{"the root of the disk", onMain, config("/"), false},
		{"an outside folder, from a linked worktree", onMain, func(t *testing.T, f *recipeRepo) {
			f.linkedWorktree(t)
			config(t.TempDir())(t, f)
		}, false},
		{"an outside folder, in a checkout with a separate git dir", onMain, func(t *testing.T, f *recipeRepo) {
			f.separate(t)
			config(t.TempDir())(t, f)
		}, false},
		{"nothing installed, linked worktree of a separate git dir", onMain, func(t *testing.T, f *recipeRepo) {
			f.separate(t)
			f.linkedWorktree(t)
		}, false},
		{"hooks off, linked worktree of a separate git dir", onMain, func(t *testing.T, f *recipeRepo) {
			f.separate(t)
			f.linkedWorktree(t)
			config("/dev/null")(t, f)
		}, false},
		{"a tracked folder, main has no pre-push", "scripts/check.sh", func(t *testing.T, f *recipeRepo) {
			addFile(t, f.dir, "tools/hooks/commit-msg", "#!/bin/sh\n", 0o755)
			config("tools/hooks")(t, f)
		}, false},
		{"no such file on main", "scripts/check.sh", config(".husky/_"), false},
		{"husky not set up here", onMain, config(".husky/_"), true},
		{"a link into the checkout", onMain, func(t *testing.T, f *recipeRepo) {
			hooks := filepath.Join(f.dir, ".git/hooks")
			require.NoError(t, os.RemoveAll(hooks))
			require.NoError(t, os.Symlink("../tools", hooks))
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			f.checkOnlyOnMain(t, c.onMain, 1)
			c.prepare(t, f)
			if c.refused {
				assert.Contains(t, f.pushNotTried(t), c.onMain)
				return
			}
			f.pushLands(t)
		})
	}
}

// --- fix round 3 ---

// On this branch a folder of the configured path is a link into the git
// store, on main a real one.
func TestPush_HooksPathThroughALinkIntoTheStore(t *testing.T) {
	t.Run("to the store", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "x/hooks/pre-push", 1)
		require.NoError(t, os.MkdirAll(filepath.Join(f.dir, ".git/hooks"), 0o755))
		require.NoError(t, os.Symlink(".git", filepath.Join(f.dir, "x")))
		gitIn(t, f.dir, "config", "core.hooksPath", "x/hooks")
		f.pushChecked(t, f.dir)
	})
	t.Run("to a folder above it", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "x/work/hooks/pre-push", 1)
		f.separate(t)
		store := filepath.Join(filepath.Dir(f.dir), "store")
		require.NoError(t, os.MkdirAll(filepath.Join(store, "work/hooks"), 0o755))
		require.NoError(t, os.Symlink(store, filepath.Join(f.dir, "x")))
		gitIn(t, f.dir, "config", "core.hooksPath", "x/work/hooks")
		f.pushChecked(t, f.dir)
	})
}

// husky's generated hook runs, and passes when the script it stands for is
// not there.
func TestPush_HuskyStub(t *testing.T) {
	stub := func(t *testing.T, f *recipeRepo) {
		t.Helper()
		dir := filepath.Join(f.dir, ".husky/_")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		script(t, filepath.Join(dir, "pre-push"),
			`s=$(dirname "$(dirname "$0")")/pre-push; [ ! -f "$s" ] && exit 0; sh "$s" "$@"`)
		gitIn(t, f.dir, "config", "core.hooksPath", ".husky/_")
	}
	t.Run("this branch has no hook yet", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, ".husky/pre-push", 1)
		stub(t, f)
		msg := f.pushNotTried(t)
		assert.Contains(t, msg, ".husky/pre-push")
		assert.Contains(t, msg, "this branch does not have it yet")
	})
	t.Run("up to date", func(t *testing.T) {
		f := newRecipeRepo(t)
		log := f.checkOnlyOnMain(t, ".husky/pre-push", 0)
		gitIn(t, f.dir, "switch", "-q", "main")
		stub(t, f)
		f.pushLands(t)
		assert.FileExists(t, log, "the hook ran")
	})
	t.Run("main has none", func(t *testing.T) {
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/hooks/pre-push", 1)
		stub(t, f)
		f.pushLands(t)
	})
}

// git lists the store where the main checkout should be.
func TestPush_HookInAMainCheckoutGitDoesNotList(t *testing.T) {
	t.Run("a submodule", func(t *testing.T) { // core.worktree names the checkout
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/hooks/pre-push", 1)
		f.submodule(t)
		otherHook(t, f.dir)
		gitIn(t, f.dir, "config", "core.hooksPath", filepath.Join(f.dir, "scripts/hooks"))
		f.linkedWorktree(t)
		f.pushChecked(t, f.dir)
	})
	t.Run("a separate git dir", func(t *testing.T) { // nothing does
		f := newRecipeRepo(t)
		f.checkOnlyOnMain(t, "scripts/hooks/pre-push", 1)
		otherHook(t, f.dir)
		f.separate(t)
		gitIn(t, f.dir, "config", "core.hooksPath", filepath.Join(f.dir, "scripts/hooks"))
		f.linkedWorktree(t)
		assert.Contains(t, f.pushNotTried(t), "scripts/hooks/pre-push")
	})
}

// main holds no file named pre-push, but its hooks folder may.
func TestPush_RemovedNestedWorktreeWithHooksOutOfTheTree(t *testing.T) {
	for name, stage := range map[string]func(*testing.T, *recipeRepo){
		"in a submodule": func(t *testing.T, f *recipeRepo) {
			gitIn(t, f.dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("a", 40)+",tools")
		},
		"behind an absolute link": func(t *testing.T, f *recipeRepo) {
			require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "tools"), 0o755))
			require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(f.dir, "tools/hooks")))
			gitIn(t, f.dir, "add", "tools")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecipeRepo(t)
			stage(t, f)
			gitIn(t, f.dir, "commit", "-q", "-m", "tools")
			gitIn(t, f.dir, "push", "-q", Remote, "main")
			gitIn(t, f.dir, "config", "core.hooksPath", filepath.Join(f.dir, ".worktrees/gone/tools/hooks"))
			f.pushNotTried(t)
		})
	}
}

func TestPush_ScratchFollowsALinkInTheOriginsPath(t *testing.T) {
	f := newRecipeRepo(t)
	f.hookOnlyOnMain(t, "scripts/hooks", 0)
	id, main := f.build(t)
	far := filepath.Join(filepath.Dir(f.dir), "far")
	require.NoError(t, os.MkdirAll(filepath.Join(far, "sub"), 0o755))
	theirs, decoy := filepath.Join(far, "origin.git"), filepath.Join(f.dir, "origin.git")
	gitIn(t, f.dir, "clone", "-q", "--bare", f.origin, theirs)
	gitIn(t, f.dir, "clone", "-q", "--bare", f.origin, decoy)
	require.NoError(t, os.Symlink(filepath.Join(far, "sub"), filepath.Join(f.dir, "mirror")))
	gitIn(t, f.dir, "config", "remote.origin.url", "mirror/../origin.git")
	res, err := PushRecipeCommit(context.Background(), f.options(nil), id, main)
	require.NoError(t, err)
	assert.Equal(t, PushOutcome{Verdict: PushOK}, res)
	assert.Equal(t, id, gitIn(t, theirs, "rev-parse", "refs/heads/main"))
	assert.Equal(t, main.Commit, gitIn(t, decoy, "rev-parse", "refs/heads/main"), "another repository was pushed to")
}

// From the scratch checkout a relative address would name another place.
func TestPush_ScratchPushesToTheFoldersOrigin(t *testing.T) {
	for _, key := range []string{"remote.origin.url", "remote.origin.pushurl"} {
		t.Run(key, func(t *testing.T) {
			f := newRecipeRepo(t)
			f.hookOnlyOnMain(t, "scripts/hooks", 0)
			id, main := f.build(t)
			gitIn(t, f.dir, "config", key, "../origin.git")
			decoy := filepath.Join(f.scratch, "origin.git")
			gitIn(t, f.dir, "clone", "-q", "--bare", f.origin, decoy)
			res, err := PushRecipeCommit(context.Background(), f.options(nil), id, main)
			require.NoError(t, err)
			assert.Equal(t, PushOutcome{Verdict: PushOK}, res)
			assert.Equal(t, id, f.originMain(t))
			assert.Equal(t, main.Commit, gitIn(t, decoy, "rev-parse", "refs/heads/main"), "another repository was pushed to")
		})
	}
}

// --- fix round 1: verdicts, addresses, tokens ---

func TestPush_DroppedConnectionIsNoHookRefusal(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	gitIn(t, f.origin, "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: filepath.Join(gitIn(t, f.dir, "--exec-path"), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(f.origin), "GIT_HTTP_EXPORT_ALL=1"}}
	for name, tc := range map[string]struct {
		breakOff func(http.ResponseWriter)
		want     PushVerdict
	}{
		"dropped": {func(w http.ResponseWriter) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}, PushUnreachable},
		"503": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }, PushFailed},
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "git-receive-pack") {
					_, _ = io.Copy(io.Discard, r.Body)
					tc.breakOff(w)
					return
				}
				backend.ServeHTTP(w, r)
			}))
			t.Cleanup(s.Close) // waits for the backend of every request
			gitIn(t, f.dir, "remote", "set-url", Remote, s.URL+"/origin.git")
			res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.Verdict, res.Detail)
			assert.Contains(t, res.Detail, "RPC failed")
		})
	}
}

func TestRecipeCalls_HideTheTokenOfARemoteURL(t *testing.T) {
	const token = "FAKETOKEN"
	f := newRecipeRepo(t)
	c, main := f.build(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="acme"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(s.Close)
	origin := gitIn(t, f.dir, "remote", "get-url", Remote)
	gitIn(t, f.dir, "remote", "set-url", Remote, strings.Replace(s.URL, "://", "://"+token+"@", 1)+"/acme.git")
	_, err := FetchMain(context.Background(), f.options(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "could not read Password for 'http://127.0.0.1")
	assert.NotContains(t, err.Error(), token)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushFailed, res.Verdict)
	assert.Contains(t, res.Detail, "could not read Password for 'http://127.0.0.1")
	assert.NotContains(t, res.Detail, token)

	gitIn(t, f.dir, "remote", "set-url", Remote, origin)
	for _, stream := range []string{"", " >&2"} { // what the hook prints itself
		f.prePush(t, "echo 'pushing to https://user:"+token+"@example.com/acme.git'"+stream+"\nexit 1")
		res, err = PushRecipeCommit(context.Background(), f.options(nil), c, main)
		require.NoError(t, err)
		assert.Equal(t, "pushing to https://example.com/acme.git", res.Detail)
	}
}

// git exited 0 and only a process the hook left behind still held its
// output: the push landed.
func TestPush_LeftoverHookProcessIsNoFailure(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	o := f.options(nil)
	o.Run = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		out, code, err := execRunner(ctx, dir, stdin, name, args...)
		if err == nil && args[0] == "push" {
			return nil, -1, exec.ErrWaitDelay
		}
		return out, code, err
	}
	res, err := PushRecipeCommit(context.Background(), o, c, main)
	require.NoError(t, err)
	assert.Equal(t, PushOutcome{Verdict: PushOK}, res)
	assert.Equal(t, c, f.originMain(t))
}

func TestRefLine_OnlyARejection(t *testing.T) {
	const spec = "abc:refs/heads/main"
	summary, ok := refLine("To x\n!\t"+spec+"\t[rejected] (fetch first)\nDone\n", spec)
	assert.True(t, ok)
	assert.Equal(t, "[rejected] (fetch first)", summary)
	for _, flag := range []string{"", " ", "*", "=", "+"} {
		_, ok := refLine(flag+"\t"+spec+"\t[rejected] (fetch first)\n", spec)
		assert.False(t, ok, "flag %q", flag)
	}
}

func TestFetchMain_ForkPushURLOnAnotherPort(t *testing.T) {
	for _, c := range []struct {
		from, to string
		fork     bool
	}{
		{"https://example.com:8443/acme/app.git", "https://example.com/acme/app.git", true},
		{"ssh://git@example.com:2222/acme/app.git", "git@example.com:acme/app.git", true},
		{"https://example.com:443/acme/app.git", "https://example.com/acme/app.git", false},
		{"https://example.com:8443/acme/app.git", "ssh://git@example.com/acme/app.git", false},
	} {
		f := newRecipeRepo(t)
		gitIn(t, f.dir, "remote", "set-url", Remote, c.from)
		gitIn(t, f.dir, "remote", "set-url", "--push", Remote, c.to)
		_, err := FetchMain(context.Background(), f.options(&recorder{fail: "ls-remote"})) // no network
		require.Error(t, err)
		assert.Equal(t, c.fork, errors.Is(err, ErrForkPushURL), "%s and %s", c.from, c.to)
	}
}

func TestFetchMain_LeavesTheOwnersMappingsAlone(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "config", "--add", "remote.origin.fetch", "+refs/heads/main:refs/heads/mirror")
	old := f.fetch(t)
	assert.Empty(t, gitIn(t, f.dir, "for-each-ref", "refs/heads/mirror"), "mirror was created")
	gitIn(t, f.dir, "branch", "mirror", old.Commit)
	theirs := f.colleaguePushes(t)
	assert.Equal(t, theirs, f.fetch(t).Commit)
	assert.Equal(t, old.Commit, gitIn(t, f.dir, "rev-parse", "refs/heads/mirror"), "mirror was moved")
}

// --- what makes every accepted push a fast-forward by one commit ---

// The lease lets git push to anything; the parent makes it a fast-forward.
func TestPush_RefusesACommitNotBuiltOnMainAlone(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	next := gitIn(t, f.dir, "commit-tree", c+"^{tree}", "-p", c, "-m", "two commits ahead")
	merge := gitIn(t, f.dir, "commit-tree", c+"^{tree}", "-p", main.Commit, "-p", c, "-m", "a merge")
	root := gitIn(t, f.dir, "commit-tree", c+"^{tree}", "-m", "no parent")
	for name, commit := range map[string]string{"ahead": next, "merge": merge, "root": root, "main itself": main.Commit} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			_, err := PushRecipeCommit(context.Background(), f.options(rec), commit, main)
			assert.ErrorContains(t, err, "is not one commit on top of")
			assert.False(t, rec.ran("push"))
			assert.Equal(t, main.Commit, f.originMain(t))
		})
	}
}

// Somebody took the newest commits off main, a leaked file for one.
func TestPush_MainResetIsARace(t *testing.T) {
	f := newRecipeRepo(t)
	before := f.originMain(t)
	f.colleaguePushes(t)
	c, main := f.build(t)
	require.NotEqual(t, before, main.Commit)
	gitIn(t, f.origin, "update-ref", "refs/heads/main", before)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	assert.Equal(t, PushRaced, res.Verdict, res.Detail)
	assert.Equal(t, before, f.originMain(t))
}

func TestPush_AsksBeforeGitPushStarts(t *testing.T) {
	for _, needsCheckout := range []bool{true, false} {
		t.Run(fmt.Sprintf("needs checkout %v", needsCheckout), func(t *testing.T) {
			f := newRecipeRepo(t)
			if needsCheckout {
				f.hookOnlyOnMain(t, "scripts/hooks", 0)
			}
			id, main := f.build(t)
			rec := &recorder{}
			o := f.options(rec)
			refused := errors.New("not in git any more")
			asked := 0
			o.BeforePush = func(context.Context) error {
				asked++
				_, err := os.Stat(recipeScratch(f.scratch, "recipe-main", filepath.Join(f.dir, ".git")))
				assert.Equal(t, needsCheckout, err == nil, "after the checkout")
				return refused
			}
			_, err := PushRecipeCommit(context.Background(), o, id, main)
			require.ErrorIs(t, err, refused)
			assert.Equal(t, 1, asked)
			for _, argv := range rec.argv() {
				assert.NotContains(t, argv, "push")
			}
			assert.Equal(t, main.Commit, f.originMain(t))
			f.assertScratchEmpty(t)
		})
	}
}

func TestRefusedPush_Unreachable(t *testing.T) {
	for stderr, want := range map[string]PushVerdict{
		"fatal: unable to access 'https://example.com/acme.git/': Could not resolve host: example.com":                                       PushUnreachable,
		"ssh: connect to host example.com port 22: Connection refused\nfatal: Could not read from remote repository.":                        PushUnreachable,
		"remote: mirror: connection refused\nfatal: unable to access 'https://example.com/acme.git/': The requested URL returned error: 403": PushFailed,
		"fatal: Authentication failed for 'https://example.com/acme.git/'":                                                                   PushFailed,
	} {
		err := &runError{args: []string{"push"}, err: errors.New("exit status 128"), stderr: stderr}
		assert.Equal(t, want, refusedPush("", 128, err, "abc:refs/heads/main").Verdict, stderr)
	}
}

// A connection that broke is no answer of the server; an HTTP status is one.
func TestRefusedPush_BrokenConnection(t *testing.T) {
	const disconnect = "send-pack: unexpected disconnect while reading sideband packet\n"
	const hungUp = "fatal: the remote end hung up unexpectedly"
	for _, tc := range []struct {
		code   int
		stderr string
		want   PushVerdict
	}{
		{1, disconnect + hungUp, PushUnreachable},
		{128, hungUp, PushUnreachable},
		{1, "client_loop: send disconnect: Broken pipe\n" + disconnect + hungUp, PushUnreachable},
		{1, "error: RPC failed; curl 52 Empty reply from server\n" + disconnect + hungUp, PushUnreachable},
		{1, "error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403\n" + disconnect + hungUp, PushFailed},
		{1, "error: RPC failed; HTTP 504 curl 22 Operation timed out\n" + disconnect + hungUp, PushFailed},
	} {
		err := &runError{args: []string{"push"}, err: errors.New("exit status"), stderr: tc.stderr}
		assert.Equal(t, tc.want, refusedPush("", tc.code, err, "abc:refs/heads/main").Verdict, tc.stderr)
	}
}

func TestPush_GitThatDidNotStartIsAnError(t *testing.T) {
	f := newRecipeRepo(t)
	c, main := f.build(t)
	o := f.options(nil)
	o.Run = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		if args[0] == "push" {
			return nil, -1, &os.PathError{Op: "fork/exec", Path: name, Err: syscall.EAGAIN}
		}
		return execRunner(ctx, dir, stdin, name, args...)
	}
	res, err := PushRecipeCommit(context.Background(), o, c, main)
	require.ErrorIs(t, err, syscall.EAGAIN)
	assert.Empty(t, res)
}
