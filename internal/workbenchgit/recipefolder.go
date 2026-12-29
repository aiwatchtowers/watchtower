package workbenchgit

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"watchtower/internal/gitbin"
)

// notAFile stands for an entry in a commit that is no regular file: no blob
// id, so it equals no version of a recipe.
const notAFile = "not a regular file"

// FolderRecipes are the blob ids of a folder's recipes by file name, an
// entry missing where there is no file.
type FolderRecipes struct {
	Main, Head, MergeBase, Files map[string]string
}

// ReadFolderRecipes reads every recipe of the folder on main, in HEAD and in
// their merge base, and the files called names on disk, which must be regular
// ones. The number of git calls does not depend on the number of recipes.
func ReadFolderRecipes(ctx context.Context, o Options, names []string, main MainRef) (f FolderRecipes, err error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, _, err := openTop(ctx, o)
	if err != nil {
		return f, err
	}
	dir, err := recipePath(ctx, o, automationsDir)
	if err != nil {
		return f, err
	}
	var v RecipeVersions
	if err := readHead(ctx, r, main, &v); err != nil {
		return f, err
	}
	shared := ""
	if v.HeadCommit != "" {
		if shared, err = mergeBase(ctx, r, v.HeadCommit, main.Commit); err != nil {
			return f, err
		}
	}
	for _, at := range []struct {
		commit string
		blobs  *map[string]string
	}{{main.Commit, &f.Main}, {v.HeadCommit, &f.Head}, {shared, &f.MergeBase}} {
		if at.commit == "" {
			continue
		}
		if *at.blobs, err = recipesAt(ctx, r, at.commit, dir); err != nil {
			return f, err
		}
	}
	f.Files, err = hashFiles(ctx, o, names)
	return f, err
}

// recipesAt are the entries of dir in a commit, by name.
func recipesAt(ctx context.Context, r *repo, commit, dir string) (map[string]string, error) {
	out, err := r.readObject(ctx, "--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	blobs := map[string]string{}
	for _, line := range splitNUL(out) {
		entry, file, _ := strings.Cut(line, "\t") // <mode> <type> <id>\t<path>
		blob := notAFile
		if f := strings.Fields(entry); len(f) == 3 && regularMode(f[0]) {
			blob = f[2]
		}
		blobs[path.Base(file)] = blob
	}
	return blobs, nil
}

// hashFiles are the blob ids of the recipe files called names, their bytes as
// they are.
func hashFiles(ctx context.Context, o Options, names []string) (map[string]string, error) {
	blobs := map[string]string{}
	if len(names) == 0 {
		return blobs, nil
	}
	r, err := openRecipe(o)
	if err != nil {
		return nil, err
	}
	var in strings.Builder
	for _, name := range names {
		// git reads a relative one from the top level, not from the folder.
		in.WriteString(filepath.Join(o.Folder, automationsDir, name) + "\n")
	}
	out, _, err := r.o.Run(ctx, r.o.Folder, []byte(in.String()), r.bin, "hash-object", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	if len(ids) != len(names) {
		return nil, fmt.Errorf("git hash-object: %d ids for %d recipes", len(ids), len(names))
	}
	for i, name := range names {
		blobs[name] = ids[i]
	}
	return blobs, nil
}
