package automations

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"

	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

// HeadPushBase is the push base of the workbench recipe at path: the commit
// its folder's HEAD names now. Read it before the check that the file still is
// the text the owner was shown: a pull that lands in between then fails that
// check or leaves an older base, never a newer one. A base that cannot be read
// is an unknown one, the push asks the owner then; it never stops a save.
func HeadPushBase(ctx context.Context, scope ScopeKind, path string) db.PushBase {
	folder := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if scope != ScopeWorkbench || !gitbin.InsideRepository(folder) {
		return db.NoPushBase
	}
	commit, err := workbenchgit.HeadCommit(ctx, workbenchgit.Options{Folder: folder})
	if err != nil {
		log.Printf("automations: the commit a recipe was approved on could not be read: %v", err)
		return db.NoPushBase
	}
	return db.PushBase(commit)
}

// ShownPushBase is HeadPushBase of a recipe whose indexed text the owner was
// shown, or an unknown base when the folder holds another text of it: a pull
// may have brought that one, and the owner has not seen it.
func ShownPushBase(ctx context.Context, a *db.Automation) db.PushBase {
	base := HeadPushBase(ctx, ScopeKind(a.Scope), a.Path)
	if base == db.NoPushBase {
		return base
	}
	hash, err := recipeHashOn(ctx, a.Path, base)
	if err != nil {
		log.Printf("automations: the recipe of automation %d could not be compared with the approved text: %v", a.ID, err)
		return db.NoPushBase
	}
	if hash != a.ContentHash {
		return db.NoPushBase
	}
	return base
}

// recipeHashOn is the content hash of the recipe's file or, when that is gone,
// of its text in base.
func recipeHashOn(ctx context.Context, path string, base db.PushBase) (string, error) {
	_, hash, err := ReadRecipeFile(path)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return hash, err
	}
	dir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return "", fmt.Errorf("the recipe path %s: %w", path, err)
	}
	_, text, err := workbenchgit.RecipeOnMain(ctx, workbenchgit.Options{Folder: dir}, rel, workbenchgit.MainRef{Commit: string(base)})
	if err != nil {
		return "", err //nolint:wrapcheck // names the git call
	}
	return ContentHash(text), nil
}
