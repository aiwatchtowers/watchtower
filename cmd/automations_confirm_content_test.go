package cmd

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
)

func TestAutomationsConfirm_ContentHashFlag(t *testing.T) {
	const changed = "the recipe changed since you reviewed it"
	confirmedHash := func(t *testing.T, c *autoCLI, id int64) string {
		t.Helper()
		a, err := c.d.GetAutomation(id)
		require.NoError(t, err)
		return a.ConfirmedHash
	}
	text := autoCLIRecipeText(`return 1`)
	// The description is not part of the approval hash, only of the content hash.
	edited := strings.Replace(text, "A CLI test recipe.", "Another description.", 1)

	t.Run("the flag names the reviewed text", func(t *testing.T) {
		c := newAutoCLI(t)
		old := c.indexRecipe(t, "digest", text)
		a := c.indexRecipe(t, "digest", edited)
		require.Equal(t, old.ApprovalHash, a.ApprovalHash)
		for _, hash := range []string{old.ContentHash, ""} {
			_, err := runAutomations(t, "confirm", idArg(a.ID), "--hash", a.ApprovalHash, "--content-hash", hash)
			require.ErrorIs(t, err, db.ErrHashMismatch, "content hash %q", hash)
			assert.Contains(t, err.Error(), changed)
			assert.Empty(t, confirmedHash(t, c, a.ID))
		}
		out, err := runAutomations(t, "confirm", idArg(a.ID), "--hash", a.ApprovalHash, "--content-hash", a.ContentHash)
		require.NoError(t, err, out)
		assert.Equal(t, a.ApprovalHash, confirmedHash(t, c, a.ID))
	})

	t.Run("without the flag an edit behind the owner's window is refused", func(t *testing.T) {
		c := newAutoCLI(t)
		a := c.indexRecipe(t, "digest", text)
		orig := askOwnerDesktop
		t.Cleanup(func() { askOwnerDesktop = orig })
		askOwnerDesktop = func(_ context.Context, _ string, req ownerconfirm.Request) (ownerconfirm.Reply, error) {
			assert.Contains(t, req.Detail, "A CLI test recipe.")
			row := *a
			row.RecipeText, row.ContentHash = edited, "another"
			_, err := c.d.UpsertAutomationIndex(row)
			return ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, err
		}
		_, err := runAutomations(t, "confirm", idArg(a.ID), "--hash", a.ApprovalHash)
		require.ErrorIs(t, err, db.ErrHashMismatch)
		assert.Contains(t, err.Error(), changed)
		assert.Empty(t, confirmedHash(t, c, a.ID))
	})
}

// Only a confirming save in the app marks the queued text as saved here; a
// bare confirm of a text that came from outside does not.
func TestAutomationsCLI_QueuesWorkbenchRecipePush(t *testing.T) {
	c := newAutoCLI(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = c.d.CreateWorkbench("beta", folder)
	require.NoError(t, err)
	target := filepath.Join(automations.WorkbenchDir(folder), "wb.md")
	save := func(script string, confirm bool) *db.Automation {
		t.Helper()
		src := writeRecipe(t, t.TempDir(), "draft", autoCLIRecipeText(script))
		args := []string{"save", "--file", src, "--path", target}
		saved := runAutomationsJSON(t, args...)
		if confirm {
			saved = runAutomationsJSON(t, append(args, "--confirm-hash", saved["approval_hash"].(string))...)
		}
		a, err := c.d.GetAutomation(int64(saved["automation_id"].(float64)))
		require.NoError(t, err)
		return a
	}
	push := func(path string) *db.AutomationPush {
		t.Helper()
		p, err := c.d.GetAutomationPush(path)
		require.NoError(t, err)
		return p
	}

	a := save(`return 1`, true)
	p := push(a.Path)
	assert.Equal(t, autoCLIRecipeText(`return 1`), p.RecipeText)
	assert.True(t, p.SavedHere)

	a = save(`return 2`, false)
	assert.Equal(t, int64(1), push(a.Path).Generation, "an unconfirmed save queues nothing")
	out, err := runAutomations(t, "confirm", idArg(a.ID), "--hash", a.ApprovalHash)
	require.NoError(t, err, out)
	p = push(a.Path)
	assert.Equal(t, a.RecipeText, p.RecipeText)
	assert.False(t, p.SavedHere)

	out, err = runAutomations(t, "delete", idArg(a.ID))
	require.NoError(t, err, out)
	assert.Equal(t, db.PushOpDelete, push(a.Path).Op)
}
