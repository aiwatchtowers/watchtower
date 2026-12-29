package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/workbenchgit"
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

	t.Run("a flag that is not the window's text is refused without a window", func(t *testing.T) {
		c := newAutoCLI(t)
		old := c.indexRecipe(t, "digest", text)
		a := c.indexRecipe(t, "digest", edited)
		got := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
		for _, hash := range []string{old.ContentHash, ""} {
			_, err := runAutomations(t, "confirm", idArg(a.ID), "--hash", a.ApprovalHash, "--content-hash", hash)
			require.ErrorIs(t, err, db.ErrHashMismatch, "content hash %q", hash)
			assert.Contains(t, err.Error(), changed)
		}
		assert.Empty(t, *got, "the owner is not asked")
	})

	t.Run("a failed read before the window is what the owner is told", func(t *testing.T) {
		c := newAutoCLI(t)
		a := c.indexRecipe(t, "digest", text)
		_, err := c.d.Exec(`UPDATE automations SET next_run_at = 'broken' WHERE id = ?`, a.ID)
		require.NoError(t, err)
		orig := askOwnerDesktop
		t.Cleanup(func() { askOwnerDesktop = orig })
		asked := false
		askOwnerDesktop = func(context.Context, string, ownerconfirm.Request) (ownerconfirm.Reply, error) {
			asked = true // the read works again by the time the owner clicks
			_, err := c.d.Exec(`UPDATE automations SET next_run_at = NULL WHERE id = ?`, a.ID)
			return ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, err
		}
		_, err = runAutomations(t, "confirm", idArg(a.ID), "--hash", a.ApprovalHash)
		require.ErrorContains(t, err, "next_run_at")
		assert.NotContains(t, err.Error(), changed)
		assert.False(t, asked)
	})
}

// A deletion queues the indexed text, so Restore would lose an edit the index
// has not seen yet.
func TestAutomationsDelete_RefusesAFileTheIndexHasNotSeen(t *testing.T) {
	c := newAutoCLI(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := c.d.CreateWorkbench("beta", folder)
	require.NoError(t, err)
	src := writeRecipe(t, t.TempDir(), "draft", autoCLIRecipeText(`return 1`))
	target := filepath.Join(automations.WorkbenchDir(folder), "wb.md")
	saved := runAutomationsJSON(t, "save", "--file", src, "--path", target)
	id := int64(saved["automation_id"].(float64))
	newer := autoCLIRecipeText(`return 2`)
	require.NoError(t, os.WriteFile(target, []byte(newer), 0o644))

	_, err = runAutomations(t, "delete", idArg(id))
	require.ErrorContains(t, err, "the recipe changed on disk")
	assert.Contains(t, err.Error(), "`watchtower automations rescan --workbench "+idArg(wb)+"` and try again")
	onDisk, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, newer, string(onDisk))
	_, err = c.d.GetAutomation(id)
	require.NoError(t, err, "the row stays")
	pushes, err := c.d.ListAutomationPushes()
	require.NoError(t, err)
	assert.Empty(t, pushes)

	// The rescan named in the refusal is enough to delete it, newer text kept.
	out, err := runAutomations(t, "rescan", "--workbench", idArg(wb))
	require.NoError(t, err, out)
	out, err = runAutomations(t, "delete", idArg(id))
	require.NoError(t, err, out)
	assert.NoFileExists(t, target)
	p, err := c.d.GetAutomationPush(target)
	require.NoError(t, err)
	assert.Equal(t, newer, p.RecipeText)
}

// A pull and a rescan while the delete dialog is open: the colleague's text is
// not deleted here and then on main.
func TestAutomationsDelete_ContentHashFlag(t *testing.T) {
	c := newAutoCLI(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := c.d.CreateWorkbench("beta", folder)
	require.NoError(t, err)
	src := writeRecipe(t, t.TempDir(), "draft", autoCLIRecipeText(`return 1`))
	target := filepath.Join(automations.WorkbenchDir(folder), "wb.md")
	id := int64(runAutomationsJSON(t, "save", "--file", src, "--path", target)["automation_id"].(float64))
	shown, err := c.d.GetAutomation(id)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(target, []byte(autoCLIRecipeText(`return 2`)), 0o644))
	out, err := runAutomations(t, "rescan", "--workbench", idArg(wb))
	require.NoError(t, err, out)

	for _, hash := range []string{shown.ContentHash, ""} {
		_, err = runAutomations(t, "delete", idArg(id), "--content-hash", hash)
		require.ErrorIs(t, err, db.ErrHashMismatch)
		assert.Contains(t, err.Error(), "the recipe changed since you reviewed it")
	}
	assert.FileExists(t, target)
	pushes, err := c.d.ListAutomationPushes()
	require.NoError(t, err)
	assert.Empty(t, pushes)

	now, err := c.d.GetAutomation(id)
	require.NoError(t, err)
	out, err = runAutomations(t, "delete", idArg(id), "--content-hash", now.ContentHash)
	require.NoError(t, err, out)
	assert.NoFileExists(t, target)
}

// A personal deletion is never queued for main, so there is no text to lose
// track of: an edit the index has not read, or a file that cannot be read,
// does not stop it.
func TestAutomationsDelete_PersonalRecipeIgnoresAnUnscannedEdit(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, path string){
		"unscanned edit": func(t *testing.T, path string) {
			require.NoError(t, os.WriteFile(path, []byte(autoCLIRecipeText(`return 2`)), 0o644))
		},
		"unreadable file": func(t *testing.T, path string) {
			require.NoError(t, os.Chmod(path, 0))
			t.Cleanup(func() {
				if _, err := os.Lstat(path); err == nil {
					assert.NoError(t, os.Chmod(path, 0o644))
				}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newAutoCLI(t)
			a := c.indexRecipe(t, "digest", autoCLIRecipeText(`return 1`))
			spoil(t, a.Path)
			out, err := runAutomations(t, "delete", idArg(a.ID))
			require.NoError(t, err, out)
			assert.NoFileExists(t, a.Path)
			_, err = c.d.GetAutomation(a.ID)
			require.ErrorIs(t, err, db.ErrAutomationNotFound)
		})
	}
}

func TestAutomationsDelete_TakesAMissingFile(t *testing.T) {
	c := newAutoCLI(t)
	a := c.indexRecipe(t, "digest", autoCLIRecipeText(`return 1`))
	require.NoError(t, os.Remove(a.Path))
	out, err := runAutomations(t, "delete", idArg(a.ID))
	require.NoError(t, err, out)
	_, err = c.d.GetAutomation(a.ID)
	require.ErrorIs(t, err, db.ErrAutomationNotFound)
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

// Each approval of a workbench recipe carries the commit its folder's HEAD
// named (spec 2026-12-27 D17).
func TestAutomationsCLI_ApprovalsCarryTheFoldersHead(t *testing.T) {
	c := newAutoCLI(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = c.d.CreateWorkbench("beta", folder)
	require.NoError(t, err)
	gitIn(t, folder, "init", "-q", "-b", "main")
	head := func() string {
		t.Helper()
		gitIn(t, folder, "-c", "user.name=Acme", "-c", "user.email=acme@example.com", "commit", "-q", "--allow-empty", "-m", "work")
		commit, err := workbenchgit.HeadCommit(context.Background(), workbenchgit.Options{Folder: folder})
		require.NoError(t, err)
		return commit
	}
	target := filepath.Join(automations.WorkbenchDir(folder), "wb.md")
	args := []string{"save", "--file", writeRecipe(t, t.TempDir(), "draft", autoCLIRecipeText(`return 1`)), "--path", target}
	saved := runAutomationsJSON(t, args...)
	id, hash := idArg(int64(saved["automation_id"].(float64))), saved["approval_hash"].(string)

	want := head()
	runAutomationsJSON(t, append(args, "--confirm-hash", hash)...)
	assert.Equal(t, want, string(pushRow(t, c.d, target).BaseCommit), "save")
	want = head()
	_, err = runAutomations(t, "confirm", id, "--hash", hash)
	require.NoError(t, err)
	assert.Equal(t, want, string(pushRow(t, c.d, target).BaseCommit), "confirm")

	// A pull brought another text, and the owner still sees the old one.
	require.NoError(t, os.WriteFile(target, []byte(autoCLIRecipeText(`return 2`)), 0o644))
	_, err = runAutomations(t, "confirm", id, "--hash", hash)
	require.NoError(t, err)
	assert.Empty(t, pushRow(t, c.d, target).BaseCommit, "confirm of a text the folder no longer holds")
	require.NoError(t, os.WriteFile(target, []byte(autoCLIRecipeText(`return 1`)), 0o644))

	want = head()
	_, err = runAutomations(t, "delete", id)
	require.NoError(t, err)
	assert.Equal(t, want, string(pushRow(t, c.d, target).BaseCommit), "delete")
}
