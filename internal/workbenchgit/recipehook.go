package workbenchgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// The pre-push hook a recipe push must not skip (spec 2026-12-27 D14). The
// hook file is often tracked and reached through core.hooksPath or a link,
// so on an older branch git finds nothing there and pushes unchecked. When
// it cannot be shown that main has no such hook, there is no push.

// prePush is the only file name git runs as the hook of a push.
const prePush = "pre-push"

// maxLinks bounds a chain of symlinks, as the kernel does.
const maxLinks = 40

// hookOnlyOnMain is the path, from the top level, of the pre-push hook main
// has where git finds none it can run for the folder; "" when the folder's
// own runs, or main has none either. An error: neither can be shown.
func hookOnlyOnMain(ctx context.Context, r *repo, p paths, main MainRef) (string, error) {
	// As the push itself: a background read has its hooks path blanked.
	out, err := r.git(withOwnerPush(ctx), "rev-parse", "--git-path", "hooks/"+prePush)
	if err != nil {
		return "", err
	}
	hook := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(hook) {
		hook = filepath.Join(p.topLevel, hook)
	}
	info, err := os.Stat(hook)
	if err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
		return "", nil
	}
	if err != nil && !isMissing(err) {
		return "", err
	}
	trail, err := linkTrail(hook)
	if err != nil {
		return "", err
	}
	roots, err := workTreeRoots(ctx, r)
	if err != nil {
		return "", err
	}
	tree := &hookTree{r: r, commit: main.Commit}
	for _, path := range trail { // as configured first: a link of this branch may be none of main's
		for _, rel := range belowRoots(path, roots) {
			if has, err := tree.has(ctx, rel); err != nil || has {
				return rel, err
			}
		}
	}
	return "", provenAbsent(ctx, r, tree, hook, trail, roots)
}

// provenAbsent is an error when the hook's place says it was in a work tree
// git no longer knows, or outside every one of them.
func provenAbsent(ctx context.Context, r *repo, tree *hookTree, hook string, trail, roots []string) error {
	config, code, err := r.run(withOwnerPush(ctx), "config", "--get", "core.hooksPath")
	if err != nil && code != 1 { // 1: not set
		return err
	}
	configured := strings.TrimSpace(string(config))
	last := trail[len(trail)-1]
	_, err = os.Stat(filepath.Dir(last))
	folderGone := err != nil
	info, err := os.Lstat(hook)
	dangling := err == nil && info.Mode()&fs.ModeSymlink != 0
	linked := len(trail) > 1
	if len(belowRoots(last, roots)) == 0 && (dangling || folderGone && (configured != "" || linked)) {
		return fmt.Errorf("the pre-push hook's place %s is gone", last)
	}
	if !folderGone || !linked && !strings.HasPrefix(configured, "/") && !strings.HasPrefix(configured, "~") {
		return nil
	}
	// A removed work tree inside another one: main's hook under a path that
	// only looks like the outer tree's.
	names, err := tree.names(ctx)
	if err != nil {
		return err
	}
	for name := range names {
		if strings.HasSuffix(tree.key(last), "/"+name) {
			return fmt.Errorf("the pre-push hook's place %s is gone, and main has %s", last, name)
		}
	}
	return nil
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP)
}

// linkTrail is path, then path after each symlink on the way to it is
// followed, whether or not the end exists.
func linkTrail(path string) ([]string, error) {
	trail := []string{filepath.Clean(path)}
	for len(trail) <= maxLinks {
		next, err := followFirstLink(trail[len(trail)-1])
		if err != nil {
			return nil, err
		}
		if next == "" {
			return trail, nil
		}
		trail = append(trail, next)
	}
	return nil, fmt.Errorf("too many links at %s", path)
}

// followFirstLink is the absolute path with its first symlink replaced by
// the target; "" when none of what exists of it is one.
func followFirstLink(path string) (string, error) {
	dir := "/"
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		at := filepath.Join(dir, part)
		info, err := os.Lstat(at)
		switch {
		case err != nil && isMissing(err):
			return "", nil
		case err != nil:
			return "", err
		case info.Mode()&fs.ModeSymlink == 0:
			dir = at
			continue
		}
		target, err := os.Readlink(at)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		return filepath.Join(append([]string{target}, parts[i+1:]...)...), nil
	}
	return "", nil
}

// workTreeRoots is every registered work tree, one whose folder is gone
// included, as registered and with its links followed.
func workTreeRoots(ctx context.Context, r *repo) ([]string, error) {
	out, err := r.git(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var roots []string
	for field := range bytes.SplitSeq(out, []byte{0}) {
		path, ok := strings.CutPrefix(string(field), "worktree ")
		if !ok {
			continue
		}
		trail, err := linkTrail(path)
		if err != nil {
			return nil, err
		}
		roots = append(roots, trail[0], trail[len(trail)-1])
	}
	return roots, nil
}

// belowRoots is path relative to each root that holds it. A folder is the
// root's by its spelling or by being the same folder on disk.
func belowRoots(path string, roots []string) []string {
	var rels []string
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		here, statErr := os.Stat(dir)
		for _, root := range roots {
			same := dir == root
			if info, err := os.Stat(root); !same && err == nil && statErr == nil {
				same = os.SameFile(here, info)
			}
			rel, err := filepath.Rel(dir, path)
			if same && err == nil && !slices.Contains(rels, rel) {
				rels = append(rels, rel)
			}
		}
		if dir == filepath.Dir(dir) {
			return rels
		}
	}
}

// hookTree looks paths up in main's tree as a checkout of it would show
// them: symlinks followed, and case ignored where the disk ignores it.
type hookTree struct {
	r       *repo
	commit  string
	fold    bool
	entries map[string]treeEntry // by key; nil until read
}

type treeEntry struct{ mode, id string }

func (t *hookTree) key(path string) string {
	if t.fold {
		return strings.ToLower(path)
	}
	return path
}

// names is every file, link and submodule of the tree, read once.
func (t *hookTree) names(ctx context.Context) (map[string]treeEntry, error) {
	if t.entries != nil {
		return t.entries, nil
	}
	fold, code, err := t.r.run(ctx, "config", "--type=bool", "--get", "core.ignorecase")
	if err != nil && code != 1 { // 1: not set
		return nil, err
	}
	t.fold = strings.TrimSpace(string(fold)) == "true"
	out, err := t.r.git(ctx, "ls-tree", "-r", "-z", "--full-tree", t.commit)
	if err != nil {
		return nil, err
	}
	entries := map[string]treeEntry{}
	for line := range bytes.SplitSeq(out, []byte{0}) {
		head, name, ok := strings.Cut(string(line), "\t") // <mode> <type> <id>\t<path>
		if f := strings.Fields(head); ok && len(f) == 3 {
			entries[t.key(name)] = treeEntry{mode: f[0], id: f[2]}
		}
	}
	t.entries = entries
	return entries, nil
}

// has reports whether a checkout of the tree holds a file at rel. true also
// for one that leads out of the tree: only the checkout can tell. An error
// for a place in a submodule and for a link to nothing.
func (t *hookTree) has(ctx context.Context, rel string) (bool, error) {
	if rel == ".git" || strings.HasPrefix(rel, ".git/") { // no tree holds one
		return false, nil
	}
	names, err := t.names(ctx)
	if err != nil {
		return false, err
	}
	fileLink := false // the hook's own entry is a link
	for range maxLinks {
		rel = t.key(rel) // at is cut from it below
		at, entry := firstEntry(names, rel)
		switch {
		case at == "" && fileLink:
			return false, fmt.Errorf("the pre-push hook on main is a link to %s, which main does not have", rel)
		case at == "":
			return false, nil
		case entry.mode == "160000":
			return false, fmt.Errorf("the pre-push hook's place is in the submodule %s", at)
		case entry.mode != "120000":
			return len(at) == len(rel), nil
		}
		fileLink = fileLink || len(at) == len(rel)
		target, err := t.r.git(ctx, "cat-file", "blob", entry.id)
		if err != nil {
			return false, err
		}
		if filepath.IsAbs(string(target)) {
			return true, nil
		}
		rel = filepath.Join(filepath.Dir(rel[:len(at)]), string(target), rel[len(at):])
		if !filepath.IsLocal(rel) {
			return true, nil
		}
	}
	return false, fmt.Errorf("too many links on main at %s", rel)
}

// firstEntry is the entry at path or at the first of its parents that is
// no folder; "" for none.
func firstEntry(names map[string]treeEntry, path string) (string, treeEntry) {
	for i := 0; i <= len(path); i++ {
		if i < len(path) && path[i] != '/' {
			continue
		}
		if entry, ok := names[path[:i]]; ok {
			return path[:i], entry
		}
	}
	return "", treeEntry{}
}

// scratchConfig is what a push from the scratch checkout s needs to run
// main's hook at rel and to reach the repositories the folder's push would.
func scratchConfig(ctx context.Context, r, s *repo, rel string) ([]string, error) {
	hooks, err := scratchHooks(ctx, s, rel)
	if err != nil {
		return nil, err
	}
	urls, err := pushURLs(ctx, r)
	if err != nil {
		return nil, err
	}
	config := []string{"-c", "core.hooksPath=" + hooks}
	for i, u := range urls {
		if relativeURL(u) { // git reads it from the work tree it runs in
			urls[i] = filepath.Join(r.o.Folder, u)
			config = append(config, "-c", "url."+urls[i]+".insteadOf="+u)
		}
	}
	got, err := pushURLs(ctx, s, config...)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(got, urls) {
		return nil, errors.New("the scratch checkout does not push to the folder's origin")
	}
	return config, nil
}

// scratchHooks is the hooks folder that holds main's hook at rel, a file in
// the checkout s. One under another name gets a folder of its own among the
// worktree's git files, which goes with the worktree.
func scratchHooks(ctx context.Context, s *repo, rel string) (string, error) {
	file := filepath.Join(s.o.Folder, rel)
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("main's pre-push hook is not in its checkout: %w", err)
	}
	if filepath.Base(file) == prePush {
		return filepath.Dir(file), nil
	}
	out, err := s.git(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	hooks := filepath.Join(strings.TrimSuffix(string(out), "\n"), "recipe-hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		return "", err
	}
	return hooks, os.Symlink(file, filepath.Join(hooks, prePush))
}

// pushURLs is every address a push to origin goes to.
func pushURLs(ctx context.Context, r *repo, config ...string) ([]string, error) {
	out, err := r.git(ctx, slices.Concat(config, []string{"remote", "get-url", "--push", "--all", Remote})...)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), nil
}

// relativeURL: git takes u for a path, and not an absolute one or one in a
// home folder.
func relativeURL(u string) bool {
	colon, slash := strings.Index(u, ":"), strings.Index(u, "/")
	return !filepath.IsAbs(u) && !strings.HasPrefix(u, "~") && (colon < 0 || slash >= 0 && slash < colon)
}
