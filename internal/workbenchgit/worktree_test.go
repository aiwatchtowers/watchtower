package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorktreeCreate_CutsBranchFromHEAD(t *testing.T) {
	dir := newRepo(t)
	res := CreateWorktree(context.Background(), options(dir, &recorder{}), WorktreeRequest{Slug: "229-worktrees"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "wt/229-worktrees", res.Branch)
	assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "229-worktrees"), res.Path)
	assert.Equal(t, res.Path, res.Cwd)
	assert.Equal(t, gitIn(t, dir, "rev-parse", "HEAD"), res.Base)
	assert.Equal(t, "main", res.BaseBranch)
	assert.Equal(t, "wt/229-worktrees", gitIn(t, res.Path, "branch", "--show-current"))
	assert.Empty(t, gitIn(t, dir, "status", "--porcelain"), "the worktree never shows in the main folder")
}

func TestWorktreeCreate_SuffixesTakenNames(t *testing.T) {
	dir := newRepo(t)
	gitIn(t, dir, "branch", "wt/x")
	o := options(dir, &recorder{})
	first := CreateWorktree(context.Background(), o, WorktreeRequest{Slug: "x"})
	second := CreateWorktree(context.Background(), o, WorktreeRequest{Slug: "x"})
	assert.Equal(t, "wt/x-2", first.Branch)
	assert.Equal(t, "wt/x-3", second.Branch)
}

func TestWorktreeCreate_ExcludeLineAddedOnce(t *testing.T) {
	dir := newRepo(t)
	o := options(dir, &recorder{})
	CreateWorktree(context.Background(), o, WorktreeRequest{Slug: "a"})
	CreateWorktree(context.Background(), o, WorktreeRequest{Slug: "b"})
	ex := readFile(t, filepath.Join(dir, ".git", "info"), "exclude")
	assert.Equal(t, 1, strings.Count(ex, "/.claude/worktrees/\n"))
}

func TestWorktreeCreate_SubfolderWorkbench(t *testing.T) {
	dir := newRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "app", "web"), 0o755))
	commit(t, filepath.Join(dir, "app", "web"), "index.js", "x\n", "web")
	res := CreateWorktree(context.Background(), options(filepath.Join(dir, "app", "web"), &recorder{}), WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "s"), res.Path, "the worktree is the whole repository")
	assert.Equal(t, filepath.Join(res.Path, "app", "web"), res.Cwd)
}

func TestWorktreeCreate_BaseDirty(t *testing.T) {
	dir := newRepo(t)
	writeFile(t, dir, "README.md", "edited\n")
	res := CreateWorktree(context.Background(), options(dir, &recorder{}), WorktreeRequest{Slug: "d"})
	require.True(t, res.Created)
	assert.True(t, res.BaseDirty)
	assert.Equal(t, "hello\n", readFile(t, res.Path, "README.md"), "uncommitted changes stay in the main folder")
}

func TestWorktreeCreate_DetachedHEAD(t *testing.T) {
	dir := newRepo(t)
	gitIn(t, dir, "switch", "-q", "--detach", "feature")
	res := CreateWorktree(context.Background(), options(dir, &recorder{}), WorktreeRequest{Slug: "det"})
	require.True(t, res.Created, "%+v", res)
	assert.Empty(t, res.BaseBranch)
	assert.Equal(t, gitIn(t, dir, "rev-parse", "feature"), res.Base)
}

func TestWorktreeCreate_Refusals(t *testing.T) {
	plain := t.TempDir()
	assert.Equal(t, RefusedNotGit, CreateWorktree(context.Background(), Options{Folder: plain}, WorktreeRequest{Slug: "a"}).Refused)
	noGit := Options{Folder: newRepo(t), Locate: func() (string, bool) { return "", false }}
	assert.Equal(t, RefusedGitUnavailable, CreateWorktree(context.Background(), noGit, WorktreeRequest{Slug: "a"}).Refused)
	unborn, _ := filepath.EvalSymlinks(t.TempDir())
	gitIn(t, unborn, "init", "-q", "-b", "main")
	assert.Equal(t, RefusedUnborn, CreateWorktree(context.Background(), Options{Folder: unborn}, WorktreeRequest{Slug: "a"}).Refused)
	assert.Equal(t, RefusedInvalidName, CreateWorktree(context.Background(), Options{Folder: newRepo(t)}, WorktreeRequest{Slug: "../x"}).Refused)
}

func TestWorktreeCreate_SkipsANameASessionRowStillHolds(t *testing.T) {
	dir := newRepo(t)
	o := options(dir, &recorder{})
	res := CreateWorktree(context.Background(), o, WorktreeRequest{Slug: "session-1", Taken: []string{"wt/session-1"}})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "wt/session-1-2", res.Branch, "a cleaned-up name whose row remains is never handed out again")
	assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "session-1-2"), res.Path)
}

func TestWorktreeCreate_SuffixKeepsTheSlugWithin40(t *testing.T) {
	dir := newRepo(t)
	o := options(dir, &recorder{})
	base := strings.Repeat("a", 38) + "-b" // 40, a dash at 39
	res := CreateWorktree(context.Background(), o, WorktreeRequest{Slug: base, Taken: []string{"wt/" + base}})
	require.True(t, res.Created, "%+v", res)
	slug := strings.TrimPrefix(res.Branch, "wt/")
	assert.LessOrEqual(t, len(slug), 40)
	assert.Equal(t, strings.Repeat("a", 38)+"-2", slug, "the base is trimmed, with no trailing dash, before the suffix")
}

func TestWorktreeCreate_SubfolderMissingFromHEADIsCreatedEmpty(t *testing.T) {
	dir := newRepo(t)
	sub := filepath.Join(dir, "app", "new")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	res := CreateWorktree(context.Background(), options(sub, &recorder{}), WorktreeRequest{Slug: "s"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, filepath.Join(res.Path, "app", "new"), res.Cwd)
	assert.DirExists(t, res.Cwd)
	assert.Contains(t, res.Warning, "the workbench folder app/new is not in the commit; created it empty")
}

// symlinkedWorktreesFolder makes link (".claude" or ".claude/worktrees") in
// dir a symlink to a fresh folder outside the repository, returned.
func symlinkedWorktreesFolder(t *testing.T, dir, link string) string {
	t.Helper()
	outside := t.TempDir()
	at := filepath.Join(top(t, dir), filepath.FromSlash(link))
	require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o755))
	require.NoError(t, os.Symlink(outside, at))
	return outside
}

// refusedThroughALink: the add was refused with the folder named, nothing
// was made through the link and no worktree add ran.
func refusedThroughALink(t *testing.T, res WorktreeResult, outside string, rec *recorder) {
	t.Helper()
	assert.False(t, res.Created, "%+v", res)
	assert.Contains(t, res.Error, "not a real folder")
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing made through the link")
	for _, c := range rec.argv() {
		assert.False(t, len(c) > 1 && c[0] == "worktree" && c[1] == "add", "no worktree add")
	}
}

// A placed worktree refuses a .claude or .claude/worktrees that is a
// symlink: git's mkdir -p would follow it out of the repository (spec
// 2026-12-02 §2b).
func TestPlaceWorktree_RefusesSymlinkedWorktreesFolder(t *testing.T) {
	for _, link := range []string{".claude", ".claude/worktrees"} {
		t.Run(link, func(t *testing.T) {
			dir := newRepo(t)
			outside := symlinkedWorktreesFolder(t, dir, link)
			rec := &recorder{}
			res := CreateWorktree(context.Background(), options(dir, rec), WorktreeRequest{Slug: "x"})
			refusedThroughALink(t, res, outside, rec)
		})
	}
}

func TestBranchWorktree_RefusesSymlinkedWorktreesFolder(t *testing.T) {
	for _, link := range []string{".claude", ".claude/worktrees"} {
		t.Run(link, func(t *testing.T) {
			dir := newRepo(t)
			outside := symlinkedWorktreesFolder(t, dir, link)
			rec := &recorder{}
			res := BranchWorktree(context.Background(), options(dir, rec), "feature")
			refusedThroughALink(t, res, outside, rec)
		})
	}
}

func TestEnsureWorktree_RefusesSymlinkedWorktreesFolder(t *testing.T) {
	for _, link := range []string{".claude", ".claude/worktrees"} {
		t.Run(link, func(t *testing.T) {
			dir := newRepo(t)
			gitIn(t, dir, "branch", "wt/x")
			outside := symlinkedWorktreesFolder(t, dir, link)
			rec := &recorder{}
			res := EnsureWorktree(context.Background(), options(dir, rec), filepath.Join(top(t, dir), ".claude", "worktrees", "x"), "wt/x")
			refusedThroughALink(t, res, outside, rec)
		})
	}
}

// A repository with no .claude yet: the check makes the folders, and the
// worktree lands under .claude/worktrees.
func TestBranchWorktree_NoClaudeFolderYet(t *testing.T) {
	dir := newRepo(t)
	require.NoDirExists(t, filepath.Join(dir, ".claude"))
	res := BranchWorktree(context.Background(), Options{Folder: dir}, "feature")
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, filepath.Join(dir, ".claude", "worktrees", "br-feature"), res.Path)
	info, err := os.Lstat(filepath.Join(dir, ".claude", "worktrees"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

// A .claude the check cannot read refuses the add; nothing is made.
func TestBranchWorktree_UnreadableClaudeRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 folder")
	}
	dir := newRepo(t)
	claude := filepath.Join(dir, ".claude")
	require.NoError(t, os.Mkdir(claude, 0o755))
	require.NoError(t, os.Chmod(claude, 0))
	t.Cleanup(func() { _ = os.Chmod(claude, 0o755) })
	rec := &recorder{}
	res := BranchWorktree(context.Background(), options(dir, rec), "feature")
	assert.False(t, res.Created, "%+v", res)
	assert.NotEmpty(t, res.Error)
	for _, c := range rec.argv() {
		assert.False(t, len(c) > 1 && c[0] == "worktree" && c[1] == "add", "no worktree add")
	}
	require.NoError(t, os.Chmod(claude, 0o755))
	entries, err := os.ReadDir(claude)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing created")
}
