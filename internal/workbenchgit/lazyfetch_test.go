package workbenchgit

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// objectFiles are the names below the folder's object store.
func objectFiles(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	require.NoError(t, filepath.Walk(filepath.Join(dir, ".git", "objects"), func(path string, _ os.FileInfo, err error) error {
		names = append(names, path)
		return err
	}))
	return names
}

func TestWithoutLazyFetch_ReadsOnlyWhatIsHere(t *testing.T) {
	for _, filter := range []string{"blob:none", "tree:0"} {
		t.Run(filter, func(t *testing.T) {
			f := newRecipeRepo(t)
			addFile(t, f.dir, recipeRel, "one\n", 0o644)
			gitIn(t, f.dir, "push", "-q", Remote, "main")
			gitIn(t, f.origin, "config", "uploadpack.allowFilter", "true")
			gitIn(t, f.origin, "config", "uploadpack.allowAnySHA1InWant", "true")
			full := f.dir
			f.dir = filepath.Join(filepath.Dir(full), "partial")
			gitIn(t, filepath.Dir(full), "clone", "-q", "--filter="+filter, "file://"+f.origin, f.dir)
			addFile(t, full, recipeRel, "two\n", 0o644)
			gitIn(t, full, "push", "-q", Remote, "main")
			main := f.fetch(t)
			before := objectFiles(t, f.dir)

			ctx := WithoutLazyFetch(context.Background())
			_, _, err := RecipeOnMain(ctx, f.options(nil), recipeRel, main)
			require.ErrorIs(t, err, ErrNotOnThisMac)
			got, err := ReadFolderRecipes(ctx, f.options(nil), []string{filepath.Base(recipeRel)}, main)
			if filter == "tree:0" {
				require.ErrorIs(t, err, ErrNotOnThisMac)
			} else {
				require.NoError(t, err)
				assert.Equal(t, gitIn(t, full, "rev-parse", "HEAD:"+recipeRel), got.Main[filepath.Base(recipeRel)])
			}
			assert.Equal(t, before, objectFiles(t, f.dir))

			canceled, cancel := context.WithCancel(ctx)
			cancel()
			_, _, err = RecipeOnMain(canceled, f.options(nil), recipeRel, main)
			require.ErrorIs(t, err, context.Canceled)
			require.NotErrorIs(t, err, ErrNotOnThisMac)

			blob, text, err := RecipeOnMain(context.Background(), f.options(nil), recipeRel, main)
			require.NoError(t, err)
			assert.Equal(t, gitIn(t, full, "rev-parse", "HEAD:"+recipeRel), blob)
			assert.Equal(t, "two\n", string(text))
			blob, text, err = RecipeOnMain(ctx, f.options(nil), "none.md", main)
			require.NoError(t, err)
			assert.Empty(t, blob)
			assert.Nil(t, text)
		})
	}
}
