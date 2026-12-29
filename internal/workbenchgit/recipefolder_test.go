package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadFolderRecipes(t *testing.T) {
	f := newRecipeRepo(t)
	ctx := context.Background()
	blob := func(text string) string {
		t.Helper()
		id, err := RecipeBlobID(ctx, f.options(nil), []byte(text))
		require.NoError(t, err)
		return id
	}
	addFile(t, f.dir, recipeRel, "base\n", 0o644)
	addFile(t, f.dir, automationsDir+"below/deep.md", "deep\n", 0o644)
	gitIn(t, f.dir, "switch", "-q", "-c", "feature")
	addFile(t, f.dir, recipeRel, "head\n", 0o644)
	gitIn(t, f.dir, "switch", "-q", "main")
	addFile(t, f.dir, recipeRel, "main\n", 0o644)
	require.NoError(t, os.Symlink("acme.yml", filepath.Join(f.dir, automationsDir, "link.md")))
	gitIn(t, f.dir, "add", automationsDir+"link.md")
	gitIn(t, f.dir, "commit", "-q", "-m", "link")
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	main := f.fetch(t)
	gitIn(t, f.dir, "switch", "-q", "feature")
	gitIn(t, f.dir, "config", "core.autocrlf", "input") // a filter would hash "file\n"
	writeFile(t, f.dir, recipeRel, "file\r\n")
	writeFile(t, f.dir, automationsDir+"new.md", "new\n")

	want := FolderRecipes{
		Main:      map[string]string{"acme.yml": blob("main\n"), "link.md": notAFile, "below": notAFile},
		Head:      map[string]string{"acme.yml": blob("head\n"), "below": notAFile},
		MergeBase: map[string]string{"acme.yml": blob("base\n"), "below": notAFile},
		Files:     map[string]string{"acme.yml": blob("file\r\n"), "new.md": blob("new\n")},
	}
	got, err := ReadFolderRecipes(ctx, f.options(nil), []string{"new.md", "acme.yml"}, main)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	_, err = ReadFolderRecipes(ctx, f.options(nil), []string{"none.md"}, main)
	require.Error(t, err)
	got, err = ReadFolderRecipes(ctx, f.options(nil), nil, main)
	require.NoError(t, err)
	assert.Empty(t, got.Files)
}

// A bench folder below the repository's top level has its own recipes.
func TestReadFolderRecipes_BelowTheTopLevel(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "top\n", 0o644)
	addFile(t, f.dir, "app/"+recipeRel, "app\n", 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	main := f.fetch(t)
	sub := f.options(nil)
	sub.Folder = filepath.Join(f.dir, "app")
	got, err := ReadFolderRecipes(context.Background(), sub, []string{"acme.yml"}, main)
	require.NoError(t, err)
	want := map[string]string{"acme.yml": gitIn(t, f.dir, "rev-parse", "HEAD:app/"+recipeRel)}
	assert.Equal(t, FolderRecipes{Main: want, Head: want, MergeBase: want, Files: want}, got)
}
