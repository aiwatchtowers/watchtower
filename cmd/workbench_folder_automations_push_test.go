package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

// inGitRecipe saves slug.md into dir's recipe folder and returns its row. A
// confirmed one is left with no push row: the recipe the owner approved before
// the queue existed (D10).
func (f folderFixture) inGitRecipe(t *testing.T, dir, slug string, confirm bool) *db.Automation {
	t.Helper()
	require.NoError(t, os.MkdirAll(automations.WorkbenchDir(dir), 0o755))
	text := strings.Replace(autoCLIRecipeText(`return 1`), "name: CLI test", "name: "+slug, 1)
	src := writeRecipe(t, t.TempDir(), "draft", text)
	args := []string{"save", "--file", src, "--path", filepath.Join(automations.WorkbenchDir(dir), slug+".md")}
	saved := runAutomationsJSON(t, args...)
	if confirm {
		saved = runAutomationsJSON(t, append(args, "--confirm-hash", saved["approval_hash"].(string))...)
	}
	_, err := f.database.Exec(`DELETE FROM automation_pushes`)
	require.NoError(t, err)
	a, err := f.database.GetAutomation(int64(saved["automation_id"].(float64)))
	require.NoError(t, err)
	require.Equal(t, confirm, a.Confirmed())
	return a
}

func (f folderFixture) pushRows(t *testing.T) []db.AutomationPush {
	t.Helper()
	rows, err := f.database.ListAutomationPushes()
	require.NoError(t, err)
	return rows
}

func candidatesOf(recipes ...*db.Automation) []pushCandidateJSON {
	out := []pushCandidateJSON{}
	for _, a := range recipes {
		out = append(out, pushCandidateJSON{Path: a.Path, Name: a.Name})
	}
	return out
}

func TestSetGit_QueuesOnlyNamedRecipes(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	weekly := f.inGitRecipe(t, repo, "weekly", true)

	res := f.readAutomations(t, id, "--set", "git", "--push", weekly.Path, "--push", weekly.Path)
	assert.Equal(t, string(workbenchgit.AutomationsGit), res.State)
	assert.Equal(t, []string{weekly.Path}, res.Queued)
	assert.Equal(t, candidatesOf(daily, weekly), res.PushCandidates)

	rows := f.pushRows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, weekly.Path, rows[0].Path)
	assert.Equal(t, weekly.RecipeText, rows[0].RecipeText)
	assert.Equal(t, db.PushOpWrite, rows[0].Op)
	assert.Equal(t, db.PushPending, rows[0].State)
	assert.True(t, rows[0].SavedHere)
	head, err := workbenchgit.HeadCommit(t.Context(), workbenchgit.Options{Folder: repo})
	require.NoError(t, err)
	require.NotEmpty(t, head)
	assert.Equal(t, head, string(rows[0].BaseCommit))
	assert.Equal(t, int64(1), rows[0].Generation, "a path named twice is queued once")
}

func TestSetGit_WithoutPushQueuesNothing(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	weekly := f.inGitRecipe(t, repo, "weekly", true)

	out, err := f.automations(t, id, "--set", "git")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"queued": []`)
	assert.False(t, ourAutomationsLine(t, repo))
	res := f.readAutomations(t, id)
	assert.Equal(t, string(workbenchgit.AutomationsGit), res.State)
	assert.Equal(t, candidatesOf(daily, weekly), res.PushCandidates)
	assert.Empty(t, f.pushRows(t))
}

func TestSetGit_PushOfANonCandidateIsRefused(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	good := f.inGitRecipe(t, repo, "good", true)
	tracked := f.inGitRecipe(t, repo, "tracked", true)
	gitIn(t, repo, "add", "-f", ".watchtower/automations/tracked.md")
	gitIn(t, repo, "commit", "-q", "-m", "recipe")
	unconfirmed := f.inGitRecipe(t, repo, "unconfirmed", false)
	elsewhere := f.inGitRecipe(t, f.app, "elsewhere", true)
	gone := f.inGitRecipe(t, repo, "gone", true)
	require.NoError(t, os.Remove(gone.Path))
	broken := f.inGitRecipe(t, repo, "broken", true)
	require.NoError(t, os.WriteFile(broken.Path, []byte("not a recipe\n"), 0o644))
	out, err := runAutomations(t, "rescan", "--workbench", f.id())
	require.NoError(t, err, out)
	f.readAutomations(t, id, "--set", "local")
	_, err = f.database.Exec(`DELETE FROM automation_pushes`)
	require.NoError(t, err)
	assert.Equal(t, candidatesOf(good), f.readAutomations(t, id).PushCandidates)

	for name, path := range map[string]string{
		"tracked": tracked.Path, "unconfirmed": unconfirmed.Path, "another folder": elsewhere.Path,
		"file gone": gone.Path, "parse error": broken.Path,
	} {
		res := f.refusedAutomations(t, id, "--set", "git", "--push", good.Path, "--push", path)
		assert.Equal(t, folderCodeBadArgs, res.ErrorCode, name)
		assert.Contains(t, res.Error, path, name)
		assert.True(t, ourAutomationsLine(t, repo), "%s: the setting is unchanged", name)
		assert.Empty(t, f.pushRows(t), name)
	}
	for _, args := range [][]string{{"--push", good.Path}, {"--set", "local", "--push", good.Path}, {"--untrack", "--push", good.Path}} {
		res := f.refusedAutomations(t, id, args...)
		assert.Equal(t, folderCodeBadArgs, res.ErrorCode, "%v", args)
		assert.Empty(t, f.pushRows(t), "%v", args)
	}
}

func TestFolderAutomations_ReadListsCandidatesWhileLocal(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)

	res := f.readAutomations(t, id)
	assert.Equal(t, string(workbenchgit.AutomationsLocal), res.State)
	assert.Equal(t, []pushCandidateJSON{{Path: daily.Path, Name: "daily"}}, res.PushCandidates)
	out, err := f.automations(t, id)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"queued": []`)
	assert.Empty(t, f.pushRows(t))
}

// Without git nobody can say what git tracks: nothing is offered or queued.
func TestFolderAutomations_ReadWithoutGitListsNoCandidates(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	daily := f.inGitRecipe(t, repo, "daily", true)
	f.readAutomations(t, id, "--set", "local")
	prev := folderAutomationsOptions
	t.Cleanup(func() { folderAutomationsOptions = prev })
	folderAutomationsOptions = func(folder string) workbenchgit.Options {
		return workbenchgit.Options{Folder: folder, Locate: func() (string, bool) { return "", false }}
	}

	out, err := f.automations(t, id)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"push_candidates": []`)
	res := f.refusedAutomations(t, id, "--set", "git", "--push", daily.Path)
	assert.Equal(t, folderCodeGitMissing, res.ErrorCode)
	assert.True(t, ourAutomationsLine(t, repo))
	assert.Empty(t, f.pushRows(t))
}

// confirmInApp confirms the text the index holds, as the recipe's card does.
func (f folderFixture) confirmInApp(t *testing.T, id int64) *db.Automation {
	t.Helper()
	a, err := f.database.GetAutomation(id)
	require.NoError(t, err)
	out, err := runAutomations(t, "confirm", idArg(id), "--hash", a.ApprovalHash, "--content-hash", a.ContentHash)
	require.NoError(t, err, out)
	return a
}

// The description is not part of the approval hash: an edit of it outside the
// app leaves the recipe confirmed, but its text was never approved.
func TestSetGit_EditedSinceTheAppApprovedIsNoCandidate(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	f.confirmInApp(t, daily.ID)
	edited := strings.Replace(daily.RecipeText, "A CLI test recipe.", "Another description.", 1)
	require.NoError(t, os.WriteFile(daily.Path, []byte(edited), 0o644))
	out, err := runAutomations(t, "rescan", "--workbench", f.id())
	require.NoError(t, err, out)
	a, err := f.database.GetAutomation(daily.ID)
	require.NoError(t, err)
	require.True(t, a.Confirmed())
	before := f.pushRows(t)

	assert.Empty(t, f.readAutomations(t, id).PushCandidates)
	res := f.refusedAutomations(t, id, "--set", "git", "--push", daily.Path)
	assert.Equal(t, folderCodeBadArgs, res.ErrorCode)
	assert.True(t, ourAutomationsLine(t, repo))
	assert.Equal(t, before, f.pushRows(t))

	f.confirmInApp(t, daily.ID)
	assert.Equal(t, candidatesOf(daily), f.readAutomations(t, id).PushCandidates)
}

// The index has not read the file's text yet: the owner has not seen it.
func TestSetGit_UnscannedEditIsNoCandidate(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	require.NoError(t, os.WriteFile(daily.Path, []byte(daily.RecipeText+"\n"), 0o644))
	assert.Empty(t, f.readAutomations(t, id).PushCandidates)
	res := f.refusedAutomations(t, id, "--set", "git", "--push", daily.Path)
	assert.Equal(t, folderCodeBadArgs, res.ErrorCode)
	assert.Empty(t, f.pushRows(t))
}

func TestSetGit_IgnoredElsewhereQueuesNothing(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".watchtower/\n"), 0o644))

	res := f.readAutomations(t, id, "--set", "git", "--push", daily.Path)
	assert.Equal(t, string(workbenchgit.AutomationsIgnoredElsewhere), res.State)
	assert.Equal(t, []string{}, res.Queued)
	assert.Empty(t, f.pushRows(t))
}

// onSecondGitRead runs then when git is located for the second time: in a
// --set run, after the exclude change and before the queue. then's result is
// whether git is found.
func onSecondGitRead(t *testing.T, then func() bool) {
	t.Helper()
	prev := folderAutomationsOptions
	t.Cleanup(func() { folderAutomationsOptions = prev })
	reads := 0
	folderAutomationsOptions = func(folder string) workbenchgit.Options {
		return workbenchgit.Options{Folder: folder, Locate: func() (string, bool) {
			reads++
			if reads == 2 && !then() {
				return "", false
			}
			return gitbin.Locate()
		}}
	}
}

func TestSetGit_UnverifiedAfterTheChangeQueuesNothing(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	onSecondGitRead(t, func() bool { return false })

	_, err := f.automations(t, id, "--set", "git", "--push", daily.Path)
	require.ErrorContains(t, err, "run the command again")
	assert.False(t, ourAutomationsLine(t, repo))
	assert.Empty(t, f.pushRows(t))
}

func TestSetGit_QueuedNamesOnlyWhatWasWritten(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	weekly := f.inGitRecipe(t, repo, "weekly", true)
	onSecondGitRead(t, func() bool {
		// A rescan of another process took daily's confirmation away.
		_, err := f.database.Exec(`UPDATE automations SET confirmed_hash = '' WHERE id = ?`, daily.ID)
		assert.NoError(t, err)
		return true
	})

	res := f.readAutomations(t, id, "--set", "git", "--push", daily.Path, "--push", weekly.Path)
	assert.Equal(t, []string{weekly.Path}, res.Queued)
	require.Len(t, f.pushRows(t), 1)
}

func TestSetGit_DiesBeforeTheQueue(t *testing.T) {
	f := newFolderFixture(t)
	repo, id := f.gitRepoOnBench(t)
	f.readAutomations(t, id, "--set", "local")
	daily := f.inGitRecipe(t, repo, "daily", true)
	_, err := f.database.Exec(`CREATE TRIGGER fail_push BEFORE INSERT ON automation_pushes
		BEGIN SELECT RAISE(ABORT, 'no room'); END`)
	require.NoError(t, err)

	_, err = f.automations(t, id, "--set", "git", "--push", daily.Path)
	require.ErrorContains(t, err, "queueing")
	require.ErrorContains(t, err, "no room")
	assert.False(t, ourAutomationsLine(t, repo), "the exclude line is already gone")
	assert.Empty(t, f.pushRows(t))

	_, err = f.database.Exec(`DROP TRIGGER fail_push`)
	require.NoError(t, err)
	res := f.readAutomations(t, id, "--set", "git", "--push", daily.Path)
	assert.Equal(t, []string{daily.Path}, res.Queued)
	require.Len(t, f.pushRows(t), 1)
}
