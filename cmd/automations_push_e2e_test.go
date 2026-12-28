package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// TestAuto14_SaveReachesMainAndNothingElseMoves is the whole path of AUTO-14
// through the commands: a recipe saved on a feature branch with a dirty file
// and an unpushed commit reaches main as approved, an edit made afterwards
// stays here, and the deletion follows. Nothing else moves.
func TestAuto14_SaveReachesMainAndNothingElseMoves(t *testing.T) {
	c := newAutoCLI(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	origin := filepath.Join(t.TempDir(), "origin.git")
	notes := filepath.Join(dir, "notes.txt")
	gitAt(t, dir, "init", "-q", "-b", "main")
	gitAt(t, dir, "config", "user.name", "Acme")
	gitAt(t, dir, "config", "user.email", "acme@example.com")
	require.NoError(t, os.WriteFile(notes, []byte("one\n"), 0o644))
	gitAt(t, dir, "add", "notes.txt")
	gitAt(t, dir, "commit", "-q", "-m", "one")
	gitAt(t, dir, "init", "-q", "--bare", "-b", "main", origin)
	gitAt(t, dir, "remote", "add", "origin", origin)
	gitAt(t, dir, "push", "-q", "origin", "main")
	gitAt(t, dir, "checkout", "-q", "-b", "feature")
	require.NoError(t, os.WriteFile(notes, []byte("two\n"), 0o644))
	gitAt(t, dir, "commit", "-q", "-am", "not pushed")
	require.NoError(t, os.WriteFile(notes, []byte("dirty\n"), 0o644))
	bench, err := c.d.CreateWorkbench("acme", dir)
	require.NoError(t, err)

	head := gitAt(t, dir, "rev-parse", "HEAD")
	untouched := func() {
		t.Helper()
		assert.Equal(t, "feature", gitAt(t, dir, "symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, head, gitAt(t, dir, "rev-parse", "HEAD"))
		data, err := os.ReadFile(notes)
		require.NoError(t, err)
		assert.Equal(t, "dirty\n", string(data))
		assert.Equal(t, "notes.txt", gitAt(t, dir, "diff", "--name-only", "--", "notes.txt"), "the dirty file stays dirty")
		assert.Empty(t, gitAt(t, dir, "diff", "--cached", "--name-only", "--", "notes.txt"), "and unstaged")
	}
	mainCommits := func() int {
		t.Helper()
		n, err := strconv.Atoi(gitAt(t, origin, "rev-list", "--count", "main"))
		require.NoError(t, err)
		return n
	}
	onlyRecipeChanged := func() {
		t.Helper()
		assert.Equal(t, choiceRecipe, gitAt(t, origin, "diff-tree", "--no-commit-id", "--name-only", "-r", "main"))
	}

	approved := recipeSaying("approved")
	source := filepath.Join(t.TempDir(), "digest.md")
	require.NoError(t, os.WriteFile(source, []byte(approved), 0o644))
	recipe, err := automations.ParseRecipe("digest", []byte(approved),
		automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: bench})
	require.NoError(t, err)
	path := filepath.Join(dir, filepath.FromSlash(choiceRecipe))
	saved := runAutomationsJSON(t, "save", "--file", source, "--path", path,
		"--confirm-hash", automations.ApprovalHash(recipe))
	require.Equal(t, true, saved["confirmed"])
	require.NoError(t, os.WriteFile(path, []byte(recipeSaying("edited later")), 0o644))

	before := mainCommits()
	_, err = runAutomations(t, "push")
	require.NoError(t, err)
	row := pushRow(t, c.d, path)
	require.Equal(t, db.PushPushed, row.State, row.Detail)
	assert.Equal(t, before+1, mainCommits())
	onlyRecipeChanged()
	assert.Equal(t, gitAt(t, dir, "hash-object", "--no-filters", source),
		gitAt(t, origin, "rev-parse", "main:"+choiceRecipe), "main has the approved bytes")
	assert.Equal(t, "automations: add digest", gitAt(t, origin, "log", "-1", "--format=%B", "main"))
	untouched()
	// On another branch the recipe is left staged, as it is on main (§4).
	assert.Equal(t, gitAt(t, origin, "rev-parse", "main:"+choiceRecipe), gitAt(t, dir, "rev-parse", ":"+choiceRecipe))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, recipeSaying("edited later"), string(data), "the later edit stays on this Mac")

	recipes := runAutomationsJSON(t, "git-status")["recipes"].([]any)
	require.Len(t, recipes, 1)
	status := recipes[0].(map[string]any)
	assert.Equal(t, "In Git · not on main", status["line"])
	require.NotNil(t, status["banner"])
	assert.Equal(t, "Not on main yet", status["banner"].(map[string]any)["title"])

	// The list holds the text it last read; a delete wants the file's.
	_, err = runAutomations(t, "rescan", "--workbench", strconv.FormatInt(bench, 10))
	require.NoError(t, err)
	listed, err := c.d.ListAutomations(db.AutomationFilter{Scope: "workbench"})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	_, err = runAutomations(t, "delete", strconv.FormatInt(listed[0].ID, 10))
	require.NoError(t, err)
	_, err = runAutomations(t, "push")
	require.NoError(t, err)
	row = pushRow(t, c.d, path)
	require.Equal(t, db.PushPushed, row.State, row.Detail)
	assert.Equal(t, before+2, mainCommits())
	onlyRecipeChanged()
	assert.Empty(t, gitAt(t, origin, "ls-tree", "--name-only", "main", choiceRecipe), "main has no file")
	assert.Equal(t, "automations: delete digest", gitAt(t, origin, "log", "-1", "--format=%B", "main"))
	untouched()
	assert.Equal(t, "M notes.txt", gitAt(t, dir, "status", "--porcelain"), "nothing of the recipe is left behind")
}
