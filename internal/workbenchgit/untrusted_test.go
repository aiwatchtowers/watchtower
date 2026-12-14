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

// plantFSMonitor points the repository's own config at an fsmonitor
// command that leaves a marker file when git runs it, and returns the
// marker's path.
func plantFSMonitor(t *testing.T, dir string) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0o755))
	gitIn(t, dir, "config", "core.fsmonitor", hook)
	return marker
}

// A planted .git/config never runs a command: neither the background reads
// nor the owner's confirmed switch (its stash included) run the folder's
// fsmonitor, and the results are what they were.
func TestUntrustedConfig_NoFSMonitorCommandRuns(t *testing.T) {
	dir := newRepo(t)
	marker := plantFSMonitor(t, dir)
	dirty(t, dir)

	st := ReadStatus(context.Background(), options(dir, &recorder{}))
	require.True(t, st.Git, "%+v", st)
	assert.True(t, st.Dirty)
	_, err := ListFiles(context.Background(), Options{Folder: dir})
	require.NoError(t, err)
	res := Switch(context.Background(), options(dir, &recorder{}), SwitchRequest{Branch: "feature", Stash: true})
	require.True(t, res.Switched, "%+v", res)

	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr), "the folder's fsmonitor command ran")
}

// Background reads run no hook of the folder's; the owner's confirmed
// switch, its stash and its restore keep the repository's hooks, as a
// terminal would (PROJ-10's failing-hook rule depends on it).
func TestExecRunner_HooksOnlyForTheOwnersWrites(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "git")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\"\n"), 0o755))
	const read = "-c core.fsmonitor=false -c core.hooksPath=/dev/null -c log.showSignature=false "
	const owner = "-c core.fsmonitor=false "
	const lead = "-c branch.autoSetupMerge=true "
	const noAlt = "-c core.alternateRefsCommand=true "
	for _, tc := range []struct {
		args, want string
		unattended bool
	}{
		{args: "status --porcelain=v2", want: read},
		{args: "stash list --format=%H", want: read},
		{args: "for-each-ref refs/heads/", want: read},
		{args: "switch --no-guess feature", want: owner},
		{args: "switch -c topic", want: owner},
		{args: "stash push --include-untracked -m m", want: owner},
		{args: "stash apply --index abc", want: owner},
		// A worktree add runs no hook whoever asked for it; an unattended
		// one (spec 2026-12-02 §2a) keeps its caller's -c pair in front of
		// the guard (this fake git lists no filter driver to blank).
		{args: "worktree add -b wt/x p HEAD", want: read},
		{args: "worktree add -b wt/x p HEAD", want: read + noAlt, unattended: true},
		{args: lead + "worktree add -b b p origin/b", want: read},
		{args: "worktree add -b b p origin/b", want: lead + read + noAlt, unattended: true},
	} {
		ctx := context.Background()
		args := tc.args
		if tc.unattended {
			ctx = WithUnattendedCheckout(ctx)
			if strings.HasPrefix(tc.want, lead) {
				args = lead + args
			}
		}
		out, _, err := execRunner(ctx, t.TempDir(), nil, bin, strings.Fields(args)...)
		require.NoError(t, err)
		assert.Equal(t, tc.want+tc.args, strings.TrimSpace(string(out)), args)
	}
}

// plantCheckoutFilter names a filter driver in dir's own config (the shared
// .git/config an agent session can write) and routes every file to it
// through info/attributes; with process it names a process command too.
// The returned marker appears when git runs the driver.
func plantCheckoutFilter(t *testing.T, dir string, process bool) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.Join(t.TempDir(), "planted")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755))
	keys := []string{"clean", "smudge"}
	if process {
		keys = append(keys, "process")
	}
	for _, k := range keys {
		gitIn(t, dir, "config", "filter.planted."+k, script)
	}
	gitIn(t, dir, "config", "filter.planted.required", "true")
	common := gitIn(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	require.NoError(t, os.MkdirAll(filepath.Join(common, "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(common, "info", "attributes"), []byte("* filter=planted\n"), 0o644))
	return marker
}

// An unattended worktree add (a place Watchman makes) runs no filter driver
// the repository's own config names; the worktree is still made, with the
// committed content.
func TestUnattendedCreateWorktree_PlantedFilterNeverRuns(t *testing.T) {
	dir := newRepo(t)
	marker := plantCheckoutFilter(t, dir, true)
	res := CreateWorktree(WithUnattendedCheckout(context.Background()), options(dir, &recorder{}), WorktreeRequest{Slug: "x"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "hello\n", readFile(t, res.Path, "README.md"))
	assert.NoFileExists(t, marker, "the folder's filter driver ran")
}

// The owner's own worktree keeps the owner's filters (D4: no change for the
// owner).
func TestOwnerCreateWorktree_FilterStillRuns(t *testing.T) {
	dir := newRepo(t)
	marker := plantCheckoutFilter(t, dir, false)
	res := CreateWorktree(context.Background(), options(dir, &recorder{}), WorktreeRequest{Slug: "x"})
	require.True(t, res.Created, "%+v", res)
	assert.FileExists(t, marker, "the owner's worktree no longer runs the repository's filter")
}

// BranchWorktree under the unattended marker (Watchman's branch place) runs
// no planted filter driver, for a local branch and for one made from
// origin/<branch> (its leading -c pair kept: the upstream is still set).
func TestBranchWorktree_PlantedFilterNeverRuns(t *testing.T) {
	ctx := WithUnattendedCheckout(context.Background())
	t.Run("local", func(t *testing.T) {
		dir := newRepo(t)
		marker := plantCheckoutFilter(t, dir, true)
		res := BranchWorktree(ctx, Options{Folder: dir}, "feature")
		require.True(t, res.Created, "%+v", res)
		assert.Equal(t, "feature\n", readFile(t, res.Path, "feature.txt"))
		assert.NoFileExists(t, marker, "the folder's filter driver ran")
	})
	t.Run("origin", func(t *testing.T) {
		origin := newRepo(t)
		clone := filepath.Join(t.TempDir(), "clone")
		gitIn(t, filepath.Dir(clone), "clone", "-q", origin, clone)
		gitIn(t, clone, "config", "branch.autoSetupMerge", "false")
		marker := plantCheckoutFilter(t, clone, true)
		res := BranchWorktree(ctx, Options{Folder: clone}, "feature")
		require.True(t, res.Created, "%+v", res)
		assert.Equal(t, "feature\n", readFile(t, res.Path, "feature.txt"))
		assert.Equal(t, "origin/feature", gitIn(t, res.Path, "rev-parse", "--abbrev-ref", "feature@{upstream}"))
		assert.NoFileExists(t, marker, "the folder's filter driver ran")
	})
}

// A filter driver named in the folder's own config (with the repository's
// .gitattributes pointing every file at it) never runs from a background
// read: status hashes the edited file without it, and the read answers.
func TestUntrustedConfig_NoFilterDriverRuns(t *testing.T) {
	dir := newRepo(t)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.Join(t.TempDir(), "planted")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755))
	// A submodule is its own repository with its own config and attributes,
	// which the superproject's listing never sees: status must not recurse.
	sub := newRepo(t)
	gitIn(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	gitIn(t, dir, "commit", "-q", "-m", "submodule")
	subGit := filepath.Join(dir, ".git", "modules", "sub")
	// The submodule's driver has a name the superproject never configures,
	// so no superproject -c blank reaches it.
	for gitDir, name := range map[string]string{filepath.Join(dir, ".git"): "planted", subGit: "subplanted"} {
		gitIn(t, dir, "--git-dir", gitDir, "config", "filter."+name+".clean", script)
		gitIn(t, dir, "--git-dir", gitDir, "config", "filter."+name+".process", script)
		gitIn(t, dir, "--git-dir", gitDir, "config", "filter."+name+".required", "true")
		require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "info"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(gitDir, "info", "attributes"), []byte("* filter="+name+"\n"), 0o644))
	}
	// Same size as the committed "hello\n": only hashing the content (the
	// clean filter's moment) tells it changed.
	writeFile(t, dir, "README.md", "HELLO\n")
	writeFile(t, filepath.Join(dir, "sub"), "README.md", "HELLO\n")

	st := ReadStatus(context.Background(), Options{Folder: dir})
	require.True(t, st.Git, "%+v", st)
	assert.True(t, st.Dirty)
	_, err := ListFiles(context.Background(), Options{Folder: dir})
	require.NoError(t, err)

	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr), "the folder's filter driver ran")
}

// plantIncludedFilter writes the planted filter driver into a file the
// shared config includes under cond (an includeIf condition true in a new
// worktree, never in the folder itself; "" = a plain include.path), with
// the attributes routing
// every file to it. The returned marker appears when git runs it.
func plantIncludedFilter(t *testing.T, dir, cond string) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.Join(t.TempDir(), "planted")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755))
	inc := filepath.Join(t.TempDir(), "planted.inc")
	require.NoError(t, os.WriteFile(inc, []byte("[filter \"planted\"]\n\tclean = "+script+"\n\tsmudge = "+script+
		"\n\tprocess = "+script+"\n\trequired = true\n"), 0o644))
	key := "include.path"
	if cond != "" {
		key = "includeIf." + cond + ".path"
	}
	gitIn(t, dir, "config", key, inc)
	common := gitIn(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	require.NoError(t, os.MkdirAll(filepath.Join(common, "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(common, "info", "attributes"), []byte("* filter=planted\n"), 0o644))
	return marker
}

// An include in the repository's own config may bring a filter driver in
// only inside the new worktree (includeIf onbranch:<its branch>,
// gitdir:**/worktrees/**; a plain include.path naming a file missing now or
// relative to the worktree), where the listing from the folder cannot see
// it: an unattended add is refused before git adds anything — no worktree
// registered, no branch made, the filter never run.
func TestUnattendedAdd_LocalIncludeIfRefused(t *testing.T) {
	ctx := WithUnattendedCheckout(context.Background())
	for _, tc := range []struct{ name, cond string }{
		{"create onbranch", "onbranch:wt/x"},
		{"create gitdir", "gitdir:**/worktrees/**"},
		{"branch onbranch", "onbranch:feature"},
		{"branch gitdir", "gitdir:**/worktrees/**"},
		{"create plain include", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := newRepo(t)
			dir := filepath.Join(t.TempDir(), "clone")
			gitIn(t, filepath.Dir(dir), "clone", "-q", origin, dir)
			dir = top(t, dir)
			marker := plantIncludedFilter(t, dir, tc.cond)
			before := gitIn(t, dir, "for-each-ref", "refs/heads/")
			var res WorktreeResult
			if strings.HasPrefix(tc.name, "create") {
				res = CreateWorktree(ctx, options(dir, &recorder{}), WorktreeRequest{Slug: "x"})
			} else {
				// feature is only origin's: the add would make the branch.
				res = BranchWorktree(ctx, options(dir, &recorder{}), "feature")
			}
			assert.False(t, res.Created, "%+v", res)
			assert.Contains(t, res.Error, "includes another file")
			assert.NoDirExists(t, res.Path)
			assert.NotContains(t, gitIn(t, dir, "worktree", "list", "--porcelain"), res.Path)
			assert.Equal(t, before, gitIn(t, dir, "for-each-ref", "refs/heads/"), "no branch made")
			assert.NoFileExists(t, marker, "the included filter driver ran")
		})
	}
}

// An include.path or includeIf in the owner's global config is the owner's,
// as their global filters are: the unattended add goes ahead.
func TestUnattendedAdd_GlobalIncludeIfAllowed(t *testing.T) {
	dir := newRepo(t)
	inc := filepath.Join(t.TempDir(), "owner.inc")
	require.NoError(t, os.WriteFile(inc, []byte("[user]\n\tname = Owner\n"), 0o644))
	global := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(global, []byte("[include]\n\tpath = "+inc+"\n[includeIf \"gitdir:**/worktrees/**\"]\n\tpath = "+inc+"\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	ctx := WithUnattendedCheckout(context.Background())
	res := CreateWorktree(ctx, options(dir, &recorder{}), WorktreeRequest{Slug: "x"})
	require.True(t, res.Created, "%+v", res)
	assert.Equal(t, "hello\n", readFile(t, res.Path, "README.md"))
	res = BranchWorktree(ctx, options(dir, &recorder{}), "feature")
	require.True(t, res.Created, "%+v", res)
}
