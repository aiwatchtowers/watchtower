package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"os"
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

	want := RecipeVersions{Main: blob("main\n"), Head: blob("head\n"), MergeBase: blob("base\n"),
		Index: blob("index\n"), File: blob("file\r\n"), MergeBaseCommit: base, HeadCommit: head}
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
	assert.Equal(t, RecipeVersions{MergeBaseCommit: base, HeadCommit: head}, got)

	text, err := RecipeText(ctx, f.options(nil), want.Main)
	require.NoError(t, err)
	assert.Equal(t, "main\n", string(text))
	_, err = RecipeText(ctx, f.options(nil), "")
	assert.Error(t, err)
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
	assert.Equal(t, RecipeVersions{MergeBaseCommit: main.Commit, HeadCommit: main.Commit}, got)

	gitIn(t, f.dir, "switch", "-q", "--orphan", "fresh")
	got, err = ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, RecipeVersions{}, got)

	commit(t, f.dir, "alone.txt", "alone\n", "no common history")
	got, err = ReadRecipeVersions(ctx, f.options(nil), recipeRel, main)
	require.NoError(t, err)
	assert.Equal(t, RecipeVersions{HeadCommit: gitIn(t, f.dir, "rev-parse", "HEAD")}, got)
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
	got, err := RecipeText(context.Background(), f.options(nil), blob)
	require.NoError(t, err)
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
	gitIn(t, f.dir, "config", "user.useConfigOnly", "true")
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
	log = filepath.Join(t.TempDir(), "log")
	addFile(t, f.dir, "scripts/hooks/pre-push",
		fmt.Sprintf("#!/bin/sh\npwd -P >> '%s'\nls README.md >> '%s'\necho checked >&2\nexit %d\n", log, log, code), 0o755)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "-c", "old", "HEAD^")
	gitIn(t, f.dir, "config", "core.hooksPath", hooksPath)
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
		assert.NotContains(t, argv, "worktree", "a checkout nobody needs")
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
