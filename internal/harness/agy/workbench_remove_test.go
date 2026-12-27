package agy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
)

func remove(t *testing.T, o devpack.WorkbenchInstallOptions) {
	t.Helper()
	_, err := module{}.RemoveFolder(t.Context(), o)
	require.NoError(t, err)
}

// linkedWorktree is a second worktree of dir's repository.
func linkedWorktree(t *testing.T, dir string) string {
	t.Helper()
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "x")
	wt := filepath.Join(t.TempDir(), "linked")
	gitIn(t, dir, "worktree", "add", "-q", wt)
	return wt
}

// PROJ-04: a removal deletes only the files the install made; every other one
// stays, with an empty object where our entries were all it held.
func TestProj04_AgyRemovalKeepsOwnerFiles(t *testing.T) {
	t.Run("made by the install", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		install(t, o)
		remove(t, o)
		assert.NoDirExists(t, filepath.Join(dir, ".agents"))
		assert.NotContains(t, excluded(t, dir), ".agents")
	})
	t.Run("made by the install, outside git", func(t *testing.T) {
		dir := t.TempDir()
		o := devpack.WorkbenchInstallOptions{WorkbenchID: 7, Folder: dir, Bin: installBin}
		install(t, o)
		remove(t, o)
		assert.NoDirExists(t, filepath.Join(dir, ".agents"))
	})
	for name, before := range map[string]string{"an empty file": "", "an empty object": "{}\n", "an empty shell": `{"mcpServers": {}}`} {
		t.Run(name, func(t *testing.T) {
			dir, o := installFolder(t)
			writeFolderFile(t, mcpPath(dir), before)
			install(t, o)
			install(t, o)
			assert.NotContains(t, excluded(t, dir), mcpRel, "the owner's file is not hidden")
			remove(t, o)
			assert.Equal(t, "{}\n", folderText(t, mcpPath(dir)))
			assert.NoFileExists(t, hooksPath(dir))
		})
	}
	t.Run("nothing of ours is in it", func(t *testing.T) {
		dir, o := installFolder(t)
		writeFolderFile(t, mcpPath(dir), "")
		remove(t, o)
		assert.Empty(t, folderText(t, mcpPath(dir)), "not touched")
	})
	t.Run("committed since", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		gitIn(t, dir, "add", "-f", hooksRel)
		remove(t, o)
		assert.Equal(t, "{}\n", folderText(t, hooksPath(dir)))
		assert.NoFileExists(t, mcpPath(dir))
	})
	t.Run("replaced by a link since", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		shared := filepath.Join(dir, "shared.json")
		require.NoError(t, os.Rename(hooksPath(dir), shared))
		require.NoError(t, os.Symlink(shared, hooksPath(dir)))
		remove(t, o)
		assert.Equal(t, "{}\n", folderText(t, shared))
	})
	t.Run("made again by the owner", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		writeFolderFile(t, hooksPath(dir), "{}\n")
		install(t, o)
		remove(t, o)
		assert.Equal(t, "{}\n", folderText(t, hooksPath(dir)))
	})
	t.Run("the install's record is lost", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", ".watchtower-install.json"), []byte("{"), 0o644))
		remove(t, o)
		assert.Equal(t, "{}\n", folderText(t, hooksPath(dir)), "who made it is not known")
	})
	t.Run("a worktree with its own file beside one we made", func(t *testing.T) {
		dir, o := installFolder(t)
		wt := linkedWorktree(t, dir)
		install(t, o)
		o.Folder = wt
		writeFolderFile(t, hooksPath(wt), "{}\n")
		install(t, o)
		remove(t, o)
		assert.Equal(t, "{}\n", folderText(t, hooksPath(wt)))
	})
}

// The owner's entries in a file we made are his to see in git.
func TestInstallAgy_ForeignEntryUnhidesTheFile(t *testing.T) {
	dir, o := installFolder(t)
	install(t, o)
	require.Contains(t, excluded(t, dir), "/"+hooksRel+"\n")
	raw, err := setMember([]byte(folderText(t, hooksPath(dir))), "mine", map[string]any{"Stop": []any{}}, 0)
	require.NoError(t, err)
	writeFolderFile(t, hooksPath(dir), string(raw))

	install(t, o)
	assert.NotContains(t, excluded(t, dir), hooksRel)
	assert.Contains(t, excluded(t, dir), "/"+mcpRel+"\n")

	wt := linkedWorktree(t, dir)
	other := o
	other.Folder = wt
	install(t, other)
	assert.NotContains(t, excluded(t, dir), hooksRel, "one exclude file for every worktree: the owner's file stays seen")

	remove(t, o)
	assert.JSONEq(t, `{"mine":{"Stop":[]}}`, folderText(t, hooksPath(dir)))
}

// info/exclude is one file for every worktree: a line goes with the last file
// it hides.
func TestRemoveAgy_KeepsLinesOfOtherWorktrees(t *testing.T) {
	dir, o := installFolder(t)
	wt := linkedWorktree(t, dir)
	other := o
	other.Folder = wt
	install(t, o)
	install(t, other)

	remove(t, o)
	assert.NoFileExists(t, hooksPath(dir))
	for _, rel := range []string{hooksRel, mcpRel} {
		assert.Contains(t, excluded(t, dir), "/"+rel+"\n")
	}
	assert.Empty(t, gitIn(t, wt, "status", "--porcelain"))

	remove(t, other)
	assert.NotContains(t, excluded(t, dir), ".agents")
}

// The skills go with the last agent of the folder that reads them.
func TestRemoveAgy_Skills(t *testing.T) {
	skill := func(dir string) string {
		return filepath.Join(dir, ".agents", "skills", devpack.WorkbenchSkillName, "SKILL.md")
	}
	t.Run("brought by the install", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		remove(t, o)
		assert.NoFileExists(t, skill(dir))
	})
	t.Run("there before", func(t *testing.T) {
		dir, o := installFolder(t)
		_, _, _, errs := devpack.InstallAgentsSkills(o)
		require.Empty(t, errs)
		install(t, o)
		remove(t, o)
		assert.FileExists(t, skill(dir))
		assert.Contains(t, excluded(t, dir), "/.agents/skills/"+devpack.WorkbenchSkillName+"/\n")
	})
	t.Run("another workbench's folder now", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		o.WorkbenchID = 8
		remove(t, o)
		assert.FileExists(t, skill(dir))
	})
}

// A link pointed at another file while we merge is a folder that changed: the
// entries go where it leads now.
func TestInstallAgy_RepointedLink(t *testing.T) {
	const a, b = `{"a": {"Stop": []}}`, `{"b": {"Stop": []}}`
	dir, o := installFolder(t)
	writeFolderFile(t, filepath.Join(dir, "a.json"), a)
	writeFolderFile(t, filepath.Join(dir, "b.json"), b)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "a.json"), hooksPath(dir)))
	repointed := false
	seam(t, func(path string) error {
		if filepath.Base(path) == "a.json" && !repointed {
			repointed = true
			require.NoError(t, os.Remove(hooksPath(dir)))
			require.NoError(t, os.Symlink(filepath.Join(dir, "b.json"), hooksPath(dir)))
		}
		return nil
	})
	install(t, o)
	assert.True(t, repointed)
	assert.Equal(t, a, folderText(t, filepath.Join(dir, "a.json")), "no longer agy's")
	assert.Contains(t, folderText(t, filepath.Join(dir, "b.json")), hookInfix)
}

// A file git cannot answer for may be tracked: it is not deleted.
func TestRemoveAgy_KeepsTheFileWhenGitCannotTell(t *testing.T) {
	dir, o := installFolder(t)
	install(t, o)
	writeFolderFile(t, filepath.Join(dir, ".git", "index"), "not an index")
	remove(t, o)
	assert.Equal(t, "{}\n", folderText(t, hooksPath(dir)))
	assert.Equal(t, "{}\n", folderText(t, mcpPath(dir)))
}
