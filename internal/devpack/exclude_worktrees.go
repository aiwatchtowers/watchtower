package devpack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/gitdir"
)

// excludeStep runs before editGitExclude takes the exclude lock and before it
// writes. A test seam.
var excludeStep = func(step string) {}

const (
	excludeStepLock  = "lock"
	excludeStepWrite = "write"
)

// RemoveGoneGitExclude removes those of lines whose path is gone from dir and
// from every other worktree of its repository: they share one info/exclude.
// Worktrees that cannot be listed keep every line. The paths are looked at
// under the exclude lock, and once more after the write: an install that made
// its file in between may have found the line still there and left it so. Only
// a line this removed comes back.
func RemoveGoneGitExclude(ctx context.Context, dir string, lines []string) error {
	removed, err := removeGitExclude(ctx, dir, func() []string { return goneEverywhere(dir, lines) })
	if err != nil {
		return err
	}
	back := slices.DeleteFunc(slices.Clone(removed), func(l string) bool {
		return slices.Contains(goneEverywhere(dir, lines), l)
	})
	if len(back) == 0 {
		return nil
	}
	_, err = EnsureGitExclude(ctx, dir, back)
	return err
}

// goneEverywhere are those of lines with a path neither in folder nor at its
// place in another worktree; none when the worktrees are not known.
func goneEverywhere(folder string, lines []string) []string {
	others, err := OtherWorktrees(folder)
	if err != nil {
		return nil
	}
	gone := GoneExcludeLines(folder, lines)
	for _, dir := range others {
		gone = GoneExcludeLines(dir, gone)
	}
	return gone
}

// OtherWorktrees is folder's place in every other worktree of its repository,
// the main one included; none outside a repository. It reads files only. A
// worktree whose directory is gone is left out.
func OtherWorktrees(folder string) ([]string, error) {
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return nil, fmt.Errorf("resolving the folder: %w", err)
	}
	root, gitDir, found, err := gitdir.FindWorkTree(resolved)
	if err != nil || !found {
		return nil, err //nolint:wrapcheck // names the file
	}
	common, err := gitdir.CommonDir(gitDir)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the file
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return nil, fmt.Errorf("placing the folder in its worktree: %w", err)
	}
	var dotGits []string
	if filepath.Base(common) == ".git" {
		dotGits = append(dotGits, common)
	}
	admins := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(admins)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("listing the worktrees: %w", err)
	}
	for _, e := range entries {
		dotGit, err := backlink(filepath.Join(admins, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading a worktree's gitdir: %w", err)
		}
		dotGits = append(dotGits, dotGit)
	}
	var dirs []string
	for _, dotGit := range dotGits {
		// Not cleaned: a symlink before ".." resolves as the OS does.
		top, err := filepath.EvalSymlinks(strings.TrimSuffix(dotGit, ".git"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("resolving a worktree: %w", err)
		}
		if top != root {
			dirs = append(dirs, filepath.Join(top, rel))
		}
	}
	return dirs, nil
}

// backlink is the worktree's `.git` a worktree's admin dir names, not cleaned.
func backlink(adminDir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(adminDir, "gitdir"))
	if err != nil {
		return "", err //nolint:wrapcheck // its callers say what was read
	}
	got := strings.TrimSpace(string(b))
	if !filepath.IsAbs(got) { // worktree.useRelativePaths: relative to the admin dir
		got = adminDir + string(filepath.Separator) + got // uncleaned: a symlink before ".." resolves as the OS does
	}
	return got, nil
}
