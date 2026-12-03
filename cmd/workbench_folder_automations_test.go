package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
			for _, key := range []string{"tracked", "staged_removal", "untracked"} {
				assert.IsType(t, []any{}, raw[key], "%s is an array: %s", key, out)
			}
		})
	}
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
	assert.Equal(t, []string{}, got.Tracked)
	assert.Equal(t, []string{}, got.StagedRemoval)
	assert.True(t, ourAutomationsLine(t, repo))

	got = f.readAutomations(t, id, "--set", "git")
	assert.Equal(t, string(workbenchgit.AutomationsGit), got.State)
	assert.False(t, ourAutomationsLine(t, repo))
}
