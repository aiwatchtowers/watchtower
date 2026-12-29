package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

const testRecipe = ".watchtower/automations/release.md"

// runAutomations runs `workbench folder automations` on folder ref of the
// fixture's bench with --json, plus args.
func (f folderFixture) automations(t *testing.T, ref string, args ...string) (string, error) {
	t.Helper()
	out, errOut, err := runFolder(t, append([]string{"automations", "--workbench", f.id(), "--folder", ref, "--json"}, args...)...)
	if err != nil {
		return errOut, err
	}
	return out, nil
}

// readAutomations is a successful call's decoded answer.
func (f folderFixture) readAutomations(t *testing.T, ref string, args ...string) folderAutomationsJSON {
	t.Helper()
	out, err := f.automations(t, ref, args...)
	require.NoError(t, err, out)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	require.NotContains(t, raw, "ok", "a success carries no ok: %s", out)
	var res folderAutomationsJSON
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	return res
}

// refusedAutomations is a refusal's decoded answer (exit 0, ok:false).
func (f folderFixture) refusedAutomations(t *testing.T, ref string, args ...string) folderResultJSON {
	t.Helper()
	out, err := f.automations(t, ref, args...)
	require.NoError(t, err, out)
	res := decodeFolderResult(t, out)
	require.False(t, res.OK, out)
	return res
}

// gitRepoOnBench puts a fresh repository (gitBranchRepo) on the fixture's
// bench and returns its path and folder id.
func (f folderFixture) gitRepoOnBench(t *testing.T) (string, string) {
	t.Helper()
	repo := gitBranchRepo(t)
	res := f.add(t, repo)
	require.True(t, res.OK, res.Error)
	return repo, strconv.FormatInt(res.Folder.ID, 10)
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	bin, ok := gitbin.Locate()
	require.True(t, ok)
	c := exec.Command(bin, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}

// commitRecipe commits .watchtower/automations/release.md in repo.
func commitRecipe(t *testing.T, repo string) {
	t.Helper()
	writeTestRecipe(t, repo)
	gitIn(t, repo, "add", "-f", testRecipe)
	gitIn(t, repo, "commit", "-q", "-m", "recipe")
}

func writeTestRecipe(t *testing.T, repo string) {
	t.Helper()
	p := filepath.Join(repo, filepath.FromSlash(testRecipe))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte("# release\n"), 0o644))
}

func ourAutomationsLine(t *testing.T, dir string) bool {
	t.Helper()
	has, err := devpack.HasOwnGitExclude(dir, devpack.AutomationsExcludeLine)
	require.NoError(t, err)
	return has
}

func excludeText(t *testing.T, repo string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	require.NoError(t, err)
	return string(b)
}

func TestFolderAutomations_ReadOnly(t *testing.T) {
	f := newFolderFixture(t)
	_, id := f.gitRepoOnBench(t)
	out, err := f.automations(t, id)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"state": "git"`)
	assert.Contains(t, out, `"tracked": []`)
	assert.Contains(t, out, `"staged_removal": []`)
	assert.Contains(t, out, `"untracked": []`)
	assert.NotContains(t, out, `"ignored_by"`)
	assert.NotContains(t, out, `"warning"`)
	res := f.readAutomations(t, id)
	assert.Equal(t, strconv.FormatInt(res.FolderID, 10), id)
}

func TestFolderAutomations_SetLocalThenGit(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	res := f.readAutomations(t, id, "--set", "local")
	assert.Equal(t, string(workbenchgit.AutomationsLocal), res.State)
	assert.Contains(t, excludeText(t, repo), "\n/.watchtower/automations/\n", "the anchored line is in the block")
	assert.True(t, ourAutomationsLine(t, repo))

	res = f.readAutomations(t, id, "--set", "git")
	assert.Equal(t, string(workbenchgit.AutomationsGit), res.State)
	assert.NotContains(t, excludeText(t, repo), "/.watchtower/automations/")
}

func TestFolderAutomations_FlagErrors(t *testing.T) {
	f := newFolderFixture(t)
	_, id := f.gitRepoOnBench(t)
	_, err := f.automations(t, id, "--set", "local", "--untrack")
	assert.ErrorContains(t, err, "--set and --untrack")
	res := f.refusedAutomations(t, id, "--set", "somewhere")
	assert.Equal(t, folderCodeBadArgs, res.ErrorCode)
	res = f.refusedAutomations(t, id, "--set=")
	assert.Equal(t, folderCodeBadArgs, res.ErrorCode, "an empty --set is no read")
	_, err = f.automations(t, id, "--set=", "--untrack")
	assert.ErrorContains(t, err, "--set and --untrack")
	_, _, err = runFolder(t, "automations", "--workbench", f.id(), "--json")
	assert.ErrorContains(t, err, "--folder is required")
}

func TestFolderAutomations_RefusedUnderAgent(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	before := excludeText(t, repo)
	t.Setenv("CLAUDECODE", "1")
	for _, args := range [][]string{{"--set", "local"}, {"--untrack"}} {
		_, err := f.automations(t, id, args...)
		assert.ErrorContains(t, err, "only the owner and the Desktop", args[0])
	}
	assert.Equal(t, before, excludeText(t, repo), "nothing written")
	assert.Equal(t, string(workbenchgit.AutomationsGit), f.readAutomations(t, id).State, "the read is allowed")
}

func TestFolderAutomations_SetRefusedWhenIgnoredElsewhere(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".watchtower/\n"), 0o644))
	before := excludeText(t, repo)
	for _, mode := range []string{"local", "git"} {
		res := f.refusedAutomations(t, id, "--set", mode)
		assert.Equal(t, "ignored_elsewhere", res.ErrorCode)
		assert.Contains(t, res.Error, "ignored_elsewhere: ")
		assert.Contains(t, res.Error, ".gitignore:1:.watchtower/")
	}
	assert.Equal(t, before, excludeText(t, repo), "nothing written")
}

func TestFolderAutomations_NotGit(t *testing.T) {
	f := newFolderFixture(t)
	res := f.add(t, plainDir(t, "notes"))
	require.True(t, res.OK, res.Error)
	id := strconv.FormatInt(res.Folder.ID, 10)
	got := f.readAutomations(t, id)
	assert.Equal(t, string(workbenchgit.AutomationsNotGit), got.State)
	assert.Equal(t, []string{}, got.Tracked)
	for _, args := range [][]string{{"--set", "local"}, {"--set", "git"}, {"--untrack"}} {
		r := f.refusedAutomations(t, id, args...)
		assert.Equal(t, "not_git", r.ErrorCode, args)
	}
	_, err := os.Stat(filepath.Join(res.Folder.Path, ".git"))
	assert.True(t, os.IsNotExist(err), "no .git made")
}

func TestFolderAutomations_MissingFolder(t *testing.T) {
	f := newFolderFixture(t)
	res := f.refusedAutomations(t, "nope")
	assert.Equal(t, "not_found", res.ErrorCode)
	res = f.refusedAutomations(t, "9999", "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)

	// A bench folder gone from disk reads as not_found too.
	repo, id := f.gitRepoOnBench(t)
	require.NoError(t, os.RemoveAll(repo))
	res = f.refusedAutomations(t, id)
	assert.Equal(t, "not_found", res.ErrorCode)
}

func TestFolderAutomations_UntrackOnlyWhenIgnored(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	commitRecipe(t, repo)

	res := f.refusedAutomations(t, id, "--untrack")
	assert.Equal(t, "not_ignored", res.ErrorCode)

	got := f.readAutomations(t, id, "--set", "local")
	assert.Equal(t, string(workbenchgit.AutomationsLocal), got.State)
	assert.Equal(t, []string{testRecipe}, got.Tracked)

	got = f.readAutomations(t, id, "--untrack")
	assert.Equal(t, []string{testRecipe}, got.StagedRemoval)
	assert.Equal(t, []string{}, got.Tracked)
	_, err := os.Stat(filepath.Join(repo, filepath.FromSlash(testRecipe)))
	assert.NoError(t, err, "the file stays on disk")
}

func TestFolderAutomations_ReportsStagedRemoval(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	commitRecipe(t, repo)
	f.readAutomations(t, id, "--set", "local")
	f.readAutomations(t, id, "--untrack")

	// A relaunch: a plain read, nothing written.
	got := f.readAutomations(t, id)
	assert.Equal(t, string(workbenchgit.AutomationsLocal), got.State)
	assert.Equal(t, []string{testRecipe}, got.StagedRemoval)
}

func TestFolderAutomations_JSONStates(t *testing.T) {
	cases := []struct {
		state     workbenchgit.AutomationsState
		setup     func(t *testing.T, f folderFixture) string
		ignoredBy bool
	}{
		{workbenchgit.AutomationsGit, func(t *testing.T, f folderFixture) string {
			_, id := f.gitRepoOnBench(t)
			return id
		}, false},
		{workbenchgit.AutomationsLocal, func(t *testing.T, f folderFixture) string {
			_, id := f.gitRepoOnBench(t)
			f.readAutomations(t, id, "--set", "local")
			return id
		}, false},
		{workbenchgit.AutomationsOverridden, func(t *testing.T, f folderFixture) string {
			repo, id := f.gitRepoOnBench(t)
			writeTestRecipe(t, repo)
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("!.watchtower/automations/\n"), 0o644))
			f.readAutomations(t, id, "--set", "local")
			return id
		}, true},
		{workbenchgit.AutomationsIgnoredElsewhere, func(t *testing.T, f folderFixture) string {
			repo, id := f.gitRepoOnBench(t)
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".watchtower/\n"), 0o644))
			return id
		}, true},
		{workbenchgit.AutomationsNotGit, func(t *testing.T, f folderFixture) string {
			res := f.add(t, plainDir(t, "notes"))
			require.True(t, res.OK, res.Error)
			return strconv.FormatInt(res.Folder.ID, 10)
		}, false},
	}
	for _, c := range cases {
		t.Run(string(c.state), func(t *testing.T) {
			f := newFolderFixture(t)
			id := c.setup(t, f)
			out, err := f.automations(t, id)
			require.NoError(t, err, out)
			var raw map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
			assert.Equal(t, string(c.state), raw["state"])
			_, has := raw["ignored_by"]
			assert.Equal(t, c.ignoredBy, has, out)
			_, has = raw["main_branch"]
			assert.Equal(t, c.state != workbenchgit.AutomationsNotGit, has, out)
			for _, key := range []string{"tracked", "staged_removal", "untracked"} {
				assert.IsType(t, []any{}, raw[key], "%s is an array: %s", key, out)
			}
		})
	}
}

// The question In Git asks names the branch the recipes go to, so a folder
// says it before it has a push.
func TestFolderAutomations_NamesTheDefaultBranch(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	assert.Equal(t, "main", f.readAutomations(t, id).MainBranch, "never fetched")

	gitIn(t, repo, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	gitIn(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	res := f.readAutomations(t, id)
	assert.Equal(t, string(workbenchgit.AutomationsGit), res.State)
	assert.Equal(t, "trunk", res.MainBranch, "In Git, no recipes")
	assert.Equal(t, "trunk", f.readAutomations(t, id, "--set", "local").MainBranch, "a write's answer")
	res = f.readAutomations(t, id)
	assert.Equal(t, string(workbenchgit.AutomationsLocal), res.State)
	assert.Equal(t, "trunk", res.MainBranch, "Only on This Mac")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".watchtower/\n"), 0o644))
	assert.Equal(t, "trunk", f.readAutomations(t, id).MainBranch, "ignored elsewhere")

	broken := filepath.Join(repo, ".git", "refs", "remotes", "origin", "HEAD")
	require.NoError(t, os.WriteFile(broken, []byte("not a ref\n"), 0o644))
	assert.Equal(t, "main", f.readAutomations(t, id).MainBranch, "a name that cannot be read is main")
}

func TestFolderAutomations_PerFolderOnAMultiFolderBench(t *testing.T) {
	f := newFolderFixture(t)
	_, a := f.gitRepoOnBench(t)
	_, b := f.gitRepoOnBench(t)
	_, c := f.gitRepoOnBench(t)
	assert.Equal(t, string(workbenchgit.AutomationsLocal), f.readAutomations(t, b, "--set", "local").State)
	assert.Equal(t, string(workbenchgit.AutomationsGit), f.readAutomations(t, a).State)
	assert.Equal(t, string(workbenchgit.AutomationsGit), f.readAutomations(t, c).State)
}

func TestFolderAutomations_LinkedWorktreeSharesState(t *testing.T) {
	f := newFolderFixture(t)
	repo, main := f.gitRepoOnBench(t)
	wt := gitWorktree(t, repo, "second")
	res := f.add(t, wt)
	require.True(t, res.OK, res.Error)
	linked := strconv.FormatInt(res.Folder.ID, 10)

	f.readAutomations(t, linked, "--set", "local")
	assert.Equal(t, string(workbenchgit.AutomationsLocal), f.readAutomations(t, main).State)
	assert.Equal(t, string(workbenchgit.AutomationsLocal), f.readAutomations(t, linked).State)
}

func TestFolderAutomations_NoGitBinaryStillToggles(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	prev := folderAutomationsOptions
	folderAutomationsOptions = func(folder string) workbenchgit.Options {
		return workbenchgit.Options{Folder: folder, Locate: func() (string, bool) { return "", false }}
	}
	t.Cleanup(func() { folderAutomationsOptions = prev })

	got := f.readAutomations(t, id, "--set", "local")
	assert.Equal(t, string(workbenchgit.AutomationsLocal), got.State)
	assert.Contains(t, got.Warning, "git is not available")
	assert.Equal(t, "main", got.MainBranch, "no git to ask")
	assert.Equal(t, []string{}, got.Tracked)
	assert.Equal(t, []string{}, got.StagedRemoval)
	assert.True(t, ourAutomationsLine(t, repo))

	got = f.readAutomations(t, id, "--set", "git")
	assert.Equal(t, string(workbenchgit.AutomationsGit), got.State)
	assert.False(t, ourAutomationsLine(t, repo))
}

// The owner's own copy of the anchored line outside our block makes the
// write a no-op; with a negation un-ignoring the directory the state stays
// git, and the verb says nothing was applied instead of answering "git".
func TestFolderAutomations_SetLocalNotApplied(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	ex, err := os.OpenFile(exclude, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = ex.WriteString("/.watchtower/automations/\n")
	require.NoError(t, err)
	require.NoError(t, ex.Close())
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("!.watchtower/automations/\n"), 0o644))
	writeTestRecipe(t, repo)
	before := excludeText(t, repo)

	res := f.refusedAutomations(t, id, "--set", "local")
	assert.Equal(t, folderCodeNotApplied, res.ErrorCode)
	assert.Contains(t, res.Error, "outside Watchtower's block")
	assert.Equal(t, before, excludeText(t, repo))
	assert.False(t, ourAutomationsLine(t, repo))
}

// A bench folder whose path is a symlink now (stored paths are resolved on
// add) has moved: refused before any write.
func TestFolderAutomations_SymlinkAtThePathIsMoved(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	elsewhere := gitBranchRepo(t)
	require.NoError(t, os.RemoveAll(repo))
	require.NoError(t, os.Symlink(elsewhere, repo))
	before := excludeText(t, elsewhere)

	res := f.refusedAutomations(t, id, "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)
	assert.Contains(t, res.Error, "Move the link out of the way")
	assert.Equal(t, before, excludeText(t, elsewhere), "nothing written through the link")
}

// --folder <A's path> where A's path is now a link to bench folder B: the
// stored path matches A exactly, so the write never lands in B.
func TestFolderAutomations_PathOfALinkToAnotherBenchFolder(t *testing.T) {
	f := newFolderFixture(t)
	a, _ := f.gitRepoOnBench(t)
	b, bID := f.gitRepoOnBench(t)
	require.NoError(t, os.RemoveAll(a))
	require.NoError(t, os.Symlink(b, a))
	before := excludeText(t, b)

	res := f.refusedAutomations(t, a, "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)
	assert.Contains(t, res.Error, "reaches this folder through a link")
	assert.Equal(t, before, excludeText(t, b), "B untouched")
	assert.Equal(t, string(workbenchgit.AutomationsGit), f.readAutomations(t, bID).State)
}

// A write through a path that is a link and no stored path is refused.
func TestFolderAutomations_WriteThroughALinkPathRefused(t *testing.T) {
	f := newFolderFixture(t)
	b, _ := f.gitRepoOnBench(t)
	link := filepath.Join(plainDir(t, "links"), "to-b")
	require.NoError(t, os.Symlink(b, link))
	before := excludeText(t, b)

	res := f.refusedAutomations(t, link, "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)
	assert.Contains(t, res.Error, "reaches this folder through a link")
	assert.Equal(t, before, excludeText(t, b))
}

// A link loop at the stored path is the moved refusal, not a process error.
func TestFolderAutomations_LinkLoopAtThePath(t *testing.T) {
	f := newFolderFixture(t)
	a, id := f.gitRepoOnBench(t)
	require.NoError(t, os.RemoveAll(a))
	require.NoError(t, os.Symlink(a, a))

	res := f.refusedAutomations(t, id, "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)
	assert.Contains(t, res.Error, "Move the link out of the way")
	res = f.refusedAutomations(t, id)
	assert.Equal(t, "not_found", res.ErrorCode)
}

// A folder that cannot be looked at is an error, not "not found".
func TestFolderAutomations_UnreadableParentIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	f := newFolderFixture(t)
	gitBranchRepo(t) // the owner's git config kept out
	parent := plainDir(t, "locked")
	repo := filepath.Join(parent, "repo")
	require.NoError(t, os.Mkdir(repo, 0o755))
	gitIn(t, repo, "init", "-q")
	added := f.add(t, repo)
	require.True(t, added.OK, added.Error)
	id := strconv.FormatInt(added.Folder.ID, 10)
	require.NoError(t, os.Chmod(parent, 0))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	out, err := f.automations(t, id)
	require.Error(t, err, out)
	assert.ErrorContains(t, err, "looking at")
}

// --untrack without git is refused git_missing before any state-based
// refusal: the state git did not verify never says not_ignored.
func TestFolderAutomations_UntrackWithoutGit(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	commitRecipe(t, repo)
	prev := folderAutomationsOptions
	folderAutomationsOptions = func(folder string) workbenchgit.Options {
		return workbenchgit.Options{Folder: folder, Locate: func() (string, bool) { return "", false }}
	}
	t.Cleanup(func() { folderAutomationsOptions = prev })

	res := f.refusedAutomations(t, id, "--untrack")
	assert.Equal(t, folderCodeGitMissing, res.ErrorCode, "never not_ignored from an unverified state")
	f.readAutomations(t, id, "--set", "local")
	res = f.refusedAutomations(t, id, "--untrack")
	assert.Equal(t, folderCodeGitMissing, res.ErrorCode)
	assert.Equal(t, "git_missing: git is not available on this Mac.", res.Error)
}

// --untrack from overridden names the rule to change, not the picker.
func TestFolderAutomations_UntrackOverriddenNamesTheRule(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	writeTestRecipe(t, repo)
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("!.watchtower/automations/\n"), 0o644))
	got := f.readAutomations(t, id, "--set", "local")
	require.Equal(t, string(workbenchgit.AutomationsOverridden), got.State)

	res := f.refusedAutomations(t, id, "--untrack")
	assert.Equal(t, folderCodeNotIgnored, res.ErrorCode)
	assert.Contains(t, res.Error, ".gitignore:1:!.watchtower/automations/")
	assert.Contains(t, res.Error, "Change that rule first")
	assert.NotContains(t, res.Error, "Only on This Mac")

	// --set git from overridden drops our now-useless line.
	got = f.readAutomations(t, id, "--set", "git")
	assert.Equal(t, string(workbenchgit.AutomationsGit), got.State)
	assert.False(t, ourAutomationsLine(t, repo))
}

// A bare relative alias in the working directory reaches B through a link:
// refused for a write, B untouched; the read still answers.
func TestFolderAutomations_RelativeAliasRefused(t *testing.T) {
	f := newFolderFixture(t)
	b, _ := f.gitRepoOnBench(t)
	cwd := plainDir(t, "cwd")
	require.NoError(t, os.Symlink(b, filepath.Join(cwd, "alias")))
	t.Chdir(cwd)
	before := excludeText(t, b)

	res := f.refusedAutomations(t, "alias", "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)
	assert.Contains(t, res.Error, "alias reaches this folder through a link")
	assert.Equal(t, before, excludeText(t, b))
	assert.Equal(t, string(workbenchgit.AutomationsGit), f.readAutomations(t, "alias").State)
}

// `~/<alias>` expands as Resolve expands it, and still reaches B only
// through a link.
func TestFolderAutomations_HomeAliasRefused(t *testing.T) {
	f := newFolderFixture(t)
	b, _ := f.gitRepoOnBench(t)
	// HOME is TestMain's temp home (the workspace config lives under it).
	link := filepath.Join(os.Getenv("HOME"), "alias-"+strconv.FormatInt(f.pid, 10)+"-"+filepath.Base(b))
	require.NoError(t, os.Symlink(b, link))
	t.Cleanup(func() { _ = os.Remove(link) })
	ref := "~/" + filepath.Base(link)
	before := excludeText(t, b)

	res := f.refusedAutomations(t, ref, "--untrack")
	assert.Equal(t, "not_found", res.ErrorCode)
	res = f.refusedAutomations(t, ref, "--set", "local")
	assert.Equal(t, "not_found", res.ErrorCode)
	assert.Equal(t, before, excludeText(t, b))
}

// The stored path in another case is the same folder on a case-insensitive
// volume: allowed. The id and the name work too.
func TestFolderAutomations_WriteByIDNameAndCaseVariant(t *testing.T) {
	f := newFolderFixture(t)
	b, id := f.gitRepoOnBench(t)
	assert.Equal(t, string(workbenchgit.AutomationsLocal), f.readAutomations(t, id, "--set", "local").State)
	name := filepath.Base(b)
	assert.Equal(t, string(workbenchgit.AutomationsGit), f.readAutomations(t, name, "--set", "git").State)

	upper := strings.ToUpper(b)
	if _, err := os.Stat(upper); err != nil {
		t.Skip("the temp volume is case-sensitive; no case variant to try")
	}
	assert.Equal(t, string(workbenchgit.AutomationsLocal), f.readAutomations(t, upper, "--set", "local").State)
	assert.True(t, ourAutomationsLine(t, b))
}

// sameEntry matches one directory entry, never a link to it; on a
// case-sensitive volume two folders whose names differ by case are two.
func TestFolderAutomations_SameEntry(t *testing.T) {
	root := t.TempDir()
	lower := filepath.Join(root, "repo")
	require.NoError(t, os.Mkdir(lower, 0o755))
	link := filepath.Join(root, "alias")
	require.NoError(t, os.Symlink(lower, link))

	assert.True(t, sameEntry(lower, lower))
	assert.False(t, sameEntry(link, lower), "a link is its own entry")
	assert.False(t, sameEntry(filepath.Join(root, "absent"), lower))

	upper := filepath.Join(root, "REPO")
	if err := os.Mkdir(upper, 0o755); err != nil {
		require.ErrorIs(t, err, os.ErrExist)
		assert.True(t, sameEntry(upper, lower), "a case variant on a case-insensitive volume is the same folder")
		t.Skip("the temp volume is case-insensitive; no second folder differing by case only")
	}
	assert.False(t, sameEntry(upper, lower), "two folders differing by case are two on a case-sensitive volume")
}

// A link in a parent directory reaches the very folder stored on the row:
// the write is allowed and lands in that folder.
func TestFolderAutomations_ParentDirectoryAliasAllowed(t *testing.T) {
	f := newFolderFixture(t)
	b, _ := f.gitRepoOnBench(t)
	link := filepath.Join(plainDir(t, "aliases"), "parent")
	require.NoError(t, os.Symlink(filepath.Dir(b), link))
	ref := filepath.Join(link, filepath.Base(b))

	assert.Equal(t, string(workbenchgit.AutomationsLocal), f.readAutomations(t, ref, "--set", "local").State)
	assert.True(t, ourAutomationsLine(t, b))
}
