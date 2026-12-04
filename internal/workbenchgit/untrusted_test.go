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
	const fetch = "-c credential.helper= -c core.alternateRefsCommand=true -c http.lowSpeedLimit=1 -c http.lowSpeedTime=10 "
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
		// one (spec 2026-12-02 §2a) runs no credential helper either and
		// keeps its caller's -c pair in front of the guard (this fake git
		// lists no filter driver to blank).
		{args: "worktree add -b wt/x p HEAD", want: read},
		{args: "worktree add --no-checkout -b wt/x p HEAD", want: read + fetch, unattended: true},
		{args: lead + "worktree add -b b p origin/b", want: read},
		{args: "worktree add --no-checkout -b b p origin/b", want: lead + read + fetch, unattended: true},
		{args: "--git-dir=/a --work-tree=/w read-tree -m -u HEAD", want: read},
		{args: "read-tree -m -u HEAD", want: read + fetch + "--git-dir=/a --work-tree=/w ", unattended: true},
	} {
		ctx := context.Background()
		args := tc.args
		if tc.unattended {
			ctx = WithUnattendedCheckout(ctx)
			if strings.HasPrefix(tc.want, lead) {
				args = lead + args
			}
			if strings.HasSuffix(tc.want, "--work-tree=/w ") {
				args = "--git-dir=/a --work-tree=/w " + args
			}
		}
		out, _, err := execRunner(ctx, t.TempDir(), nil, bin, strings.Fields(args)...)
		require.NoError(t, err)
		assert.Equal(t, tc.want+tc.args, strings.TrimSpace(string(out)), args)
	}
	// An unattended worktree add that would check out (listed from the
	// folder, not from the new worktree) is refused before git runs.
	_, _, err := execRunner(WithUnattendedCheckout(context.Background()), t.TempDir(), nil, bin, strings.Fields("worktree add -b wt/x p HEAD")...)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pinned populate")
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
// shared config includes only under cond (an includeIf condition true in a
// new worktree, never in the folder itself), with the attributes routing
// every file to it. The returned marker appears when git runs it.
func plantIncludedFilter(t *testing.T, dir, cond string) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.Join(t.TempDir(), "planted")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755))
	inc := filepath.Join(t.TempDir(), "planted.inc")
	require.NoError(t, os.WriteFile(inc, []byte("[filter \"planted\"]\n\tclean = "+script+"\n\tsmudge = "+script+
		"\n\tprocess = "+script+"\n\trequired = true\n"), 0o644))
	gitIn(t, dir, "config", "includeIf."+cond+".path", inc)
	common := gitIn(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	require.NoError(t, os.MkdirAll(filepath.Join(common, "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(common, "info", "attributes"), []byte("* filter=planted\n"), 0o644))
	return marker
}

// A filter an includeIf of the shared config brings in only inside the new
// worktree (onbranch:<its branch>, gitdir:**/worktrees/**) never runs in an
// unattended add: the populate's listing reads the new worktree's own admin
// dir. CreateWorktree and BranchWorktree, files written.
func TestUnattendedAdd_IncludedFilterNeverRuns(t *testing.T) {
	ctx := WithUnattendedCheckout(context.Background())
	for _, tc := range []struct{ name, cond string }{
		{"create onbranch", "onbranch:wt/x"},
		{"create gitdir", "gitdir:**/worktrees/**"},
		{"branch onbranch", "onbranch:feature"},
		{"branch gitdir", "gitdir:**/worktrees/**"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := newRepo(t)
			marker := plantIncludedFilter(t, dir, tc.cond)
			var res WorktreeResult
			if strings.HasPrefix(tc.name, "create") {
				res = CreateWorktree(ctx, options(dir, &recorder{}), WorktreeRequest{Slug: "x"})
			} else {
				res = BranchWorktree(ctx, options(dir, &recorder{}), "feature")
				assert.Equal(t, "feature\n", readFile(t, res.Path, "feature.txt"))
			}
			require.True(t, res.Created, "%+v", res)
			assert.Equal(t, "hello\n", readFile(t, res.Path, "README.md"))
			assert.Empty(t, gitIn(t, res.Path, "-c", "filter.planted.clean=", "-c", "filter.planted.process=",
				"-c", "filter.planted.required=false", "status", "--porcelain"), "the checkout is complete")
			assert.NoFileExists(t, marker, "the included filter driver ran")
		})
	}
}

// An unattended populate that fails takes its half-made worktree back:
// nothing stays registered, on disk or as a branch, and the error reaches
// the caller.
func TestUnattendedAdd_PopulateFailureLeavesNoWorktree(t *testing.T) {
	ctx := WithUnattendedCheckout(context.Background())
	t.Run("create", func(t *testing.T) {
		dir := newRepo(t)
		rec := &recorder{fail: "--git-dir="}
		res := CreateWorktree(ctx, options(dir, rec), WorktreeRequest{Slug: "x"})
		assert.False(t, res.Created, "%+v", res)
		assert.Contains(t, res.Error, "writing the worktree's files")
		assert.NoDirExists(t, res.Path)
		assert.NotContains(t, gitIn(t, dir, "worktree", "list", "--porcelain"), res.Path)
		assert.Empty(t, gitIn(t, dir, "branch", "--list", "wt/x"), "the branch the add made is gone")
	})
	t.Run("branch from origin", func(t *testing.T) {
		origin := newRepo(t)
		clone := filepath.Join(t.TempDir(), "clone")
		gitIn(t, filepath.Dir(clone), "clone", "-q", origin, clone)
		res := BranchWorktree(ctx, options(clone, &recorder{fail: "--git-dir="}), "feature")
		assert.False(t, res.Created, "%+v", res)
		assert.NoDirExists(t, res.Path)
		assert.NotContains(t, gitIn(t, clone, "worktree", "list", "--porcelain"), res.Path)
		assert.Empty(t, gitIn(t, clone, "branch", "--list", "feature"), "the local branch the add made is gone")
	})
	t.Run("existing branch kept", func(t *testing.T) {
		dir := newRepo(t)
		res := BranchWorktree(ctx, options(dir, &recorder{fail: "--git-dir="}), "feature")
		assert.False(t, res.Created, "%+v", res)
		assert.NoDirExists(t, res.Path)
		assert.Equal(t, "feature", gitIn(t, dir, "branch", "--list", "--format=%(refname:short)", "feature"), "the owner's branch stays")
	})
}
