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
//
// Paths here are not cleaned: `..` after a link is the parent of the link's
// target, not of the link.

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
		hook = p.topLevel + "/" + hook
	}
	info, err := os.Stat(hook)
	if err != nil && !isMissing(err) {
		return "", err
	}
	runs := err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
	trail, err := linkTrail(hook)
	if err != nil {
		return "", err
	}
	if runs && !slices.ContainsFunc(trail, isStub) {
		return "", nil
	}
	trees, err := readWorkTrees(ctx, r, p)
	if err != nil {
		return "", err
	}
	tree := &hookTree{r: r, commit: main.Commit}
	if runs {
		return "", stubStandsAlone(ctx, tree, trees, trail)
	}
	return lookUpHook(ctx, tree, trees, hook, trail)
}

// lookUpHook is the path of main's hook for a place git finds none at.
func lookUpHook(ctx context.Context, tree *hookTree, trees workTrees, hook string, trail []string) (string, error) {
	inTree := false
	for _, path := range trail { // as configured first: a link of this branch may be none of main's
		for _, rel := range trees.below(path) {
			inTree = true
			if has, err := tree.has(ctx, rel); err != nil || has {
				return rel, err
			}
		}
	}
	last := trail[len(trail)-1]
	if inTree {
		if err := tree.lacksHook(ctx, last); err != nil {
			return "", err
		}
	}
	if rels := trees.below(last); len(rels) > 0 {
		return "", goneFolder(ctx, tree, last, rels[len(rels)-1])
	}
	return "", placeThere(ctx, tree, trees, hook, last)
}

// isStub: path is the hook husky generates in `_`. It runs the script of
// the same name one folder up, and passes when that is not there.
func isStub(path string) bool {
	dir, _ := splitPath(path)
	_, name := splitPath(dir)
	return name == "_"
}

// stubStandsAlone is an error when a stub on the trail has no script to run
// in the folder and main has one.
func stubStandsAlone(ctx context.Context, tree *hookTree, trees workTrees, trail []string) error {
	for _, path := range trail {
		if !isStub(path) {
			continue
		}
		stubs, _ := splitPath(path)
		dir, _ := splitPath(stubs)
		own := dir + "/" + prePush
		info, err := os.Stat(own)
		if err == nil && info.Mode().IsRegular() {
			return nil
		}
		if err != nil && !isMissing(err) {
			return err
		}
		for _, rel := range trees.below(own) {
			if has, err := tree.has(ctx, rel); err != nil {
				return err
			} else if has {
				return fmt.Errorf("main has the pre-push hook %s, and this branch does not have it yet", rel)
			}
		}
	}
	return nil
}

// goneFolder judges a hook that leads to last, at rel below a work tree. A
// folder that is gone may have been a nested work tree, so main is asked
// for the end of the path from every folder on.
func goneFolder(ctx context.Context, tree *hookTree, last, rel string) error {
	dir, _ := splitPath(last)
	if _, err := os.Stat(dir); err == nil || !isMissing(err) {
		return err
	}
	for more := true; more; _, rel, more = strings.Cut(rel, "/") {
		if has, err := tree.has(ctx, rel); err != nil {
			return err
		} else if has {
			return fmt.Errorf("the pre-push hook's place %s is gone, and main may have it at %s", last, rel)
		}
	}
	return nil
}

// placeThere judges a hook that leads to last, in no work tree. The folder
// being there without the file is an answer, unless it may be in a main
// checkout git does not name. An error when it is gone, or a link to the
// file is left: that may have been a work tree git no longer knows. git's
// own hooks folder may be missing.
func placeThere(ctx context.Context, tree *hookTree, trees workTrees, hook, last string) error {
	info, err := os.Lstat(hook)
	dangling := err == nil && info.Mode()&fs.ModeSymlink != 0
	dir, _ := splitPath(last)
	if up, name := splitPath(dir); !dangling && name == "hooks" && sameFolder(up, trees.store) {
		return nil
	}
	if folder, err := os.Stat(dir); err == nil && !dangling {
		if trees.unnamed && folder.IsDir() { // hooks off is /dev/null
			return tree.lacksHook(ctx, last)
		}
		return nil
	}
	return fmt.Errorf("the pre-push hook's place %s is gone", last)
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP)
}

// linkTrail is path, then path after each symlink on the way to it is
// followed, whether or not the end exists.
func linkTrail(path string) ([]string, error) {
	var trail []string
	for len(trail) <= maxLinks {
		here, next, err := followFirstLink(path)
		if err != nil {
			return nil, err
		}
		trail = append(trail, here)
		if next == "" {
			return trail, nil
		}
		path = next
	}
	return nil, fmt.Errorf("too many links at %s", path)
}

// followFirstLink is the absolute path with no `.` or `..` before its first
// symlink (here), and with that link replaced by its target (next); next is
// "" when none of what exists of path is one.
func followFirstLink(path string) (here, next string, err error) {
	dir := "/"
	parts := strings.Split(path, "/")
	for i, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		at := filepath.Join(dir, part)
		rest := strings.Join(append([]string{""}, parts[i+1:]...), "/")
		info, err := os.Lstat(at)
		switch {
		case err != nil && isMissing(err):
			return at + rest, "", nil
		case err != nil:
			return "", "", err
		case info.Mode()&fs.ModeSymlink == 0:
			dir = at
			continue
		}
		target, err := os.Readlink(at)
		if err != nil {
			return "", "", err
		}
		if !filepath.IsAbs(target) {
			target = dir + "/" + target
		}
		return at + rest, target + rest, nil
	}
	return dir, "", nil
}

// splitPath is a path's folder and last part, the folder as written.
func splitPath(path string) (dir, name string) {
	i := strings.LastIndex(path, "/")
	if i == 0 {
		return "/", path[1:]
	}
	return path[:max(i, 0)], path[i+1:]
}

// workTrees is where a repository's files are checked out.
type workTrees struct {
	roots   []string // as registered and with the links followed
	store   string   // the common git dir
	unnamed bool     // there is a main checkout, and git does not say where
}

// readWorkTrees takes every registered work tree, one whose folder is gone
// included, and the folder's own: git's list has not that one in a submodule,
// with a separate git dir or when a worktree was moved by hand.
func readWorkTrees(ctx context.Context, r *repo, p paths) (workTrees, error) {
	trees := workTrees{store: p.commonDir}
	out, err := r.git(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return trees, err
	}
	listed := []string{p.topLevel}
	bare := false
	for field := range bytes.SplitSeq(out, []byte{0}) {
		if path, ok := strings.CutPrefix(string(field), "worktree "); ok {
			listed = append(listed, path)
		}
		bare = bare || string(field) == "bare"
	}
	// The main checkout is listed first. The folder's own is that one when
	// its git dir is the store.
	if !bare && len(listed) > 1 && sameFolder(listed[1], p.commonDir) && !sameFolder(p.gitDir, p.commonDir) {
		checkout, err := mainCheckout(ctx, r, p.commonDir)
		if err != nil {
			return trees, err
		}
		if trees.unnamed = checkout == ""; !trees.unnamed {
			listed = append(listed, checkout)
		}
	}
	for _, path := range listed {
		trail, err := linkTrail(path)
		if err != nil {
			return trees, err
		}
		trees.roots = append(trees.roots, trail[0], trail[len(trail)-1])
	}
	return trees, nil
}

// mainCheckout is the main work tree that the store's own core.worktree
// names, as in a submodule; "" when it is not set.
func mainCheckout(ctx context.Context, r *repo, store string) (string, error) {
	out, code, err := r.run(ctx, "config", "--file", store+"/config", "--get", "core.worktree")
	if err != nil && code != 1 { // 1: not set
		return "", err
	}
	path := strings.TrimSuffix(string(out), "\n")
	if path != "" && !filepath.IsAbs(path) {
		path = store + "/" + path
	}
	return path, nil
}

// below is path relative to each root that holds it, the nearest first. What
// is in the store is in no tree: git lists the store itself as a work tree
// in some layouts. A path that enters the store through a link of a work
// tree is in that tree up to the link, and main may have a folder there.
func (w workTrees) below(path string) []string {
	var rels []string
	inStore := false
	for dir, rel := splitPath(path); ; {
		inStore = inStore || sameFolder(dir, w.store)
		isRoot := slices.ContainsFunc(w.roots, func(root string) bool { return sameFolder(dir, root) })
		if isRoot && !inStore && !strings.HasPrefix(rel, "../") {
			rels = append(rels, rel)
		}
		if dir == "" || dir == "/" {
			return rels
		}
		up, name := splitPath(dir)
		if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 && name != ".git" {
			inStore = false
		}
		dir, rel = up, name+"/"+rel
	}
}

// sameFolder: the same spelling, or the same folder on disk.
func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// hookTree looks paths up in main's tree as a checkout of it would show
// them: symlinks followed, and case ignored where the disk ignores it.
type hookTree struct {
	r       *repo
	commit  string
	fold    bool
	entries map[string]treeEntry // by key; nil until read
}

type treeEntry struct{ mode, id, name string }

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
			entries[t.key(name)] = treeEntry{mode: f[0], id: f[2], name: name}
		}
	}
	t.entries = entries
	return entries, nil
}

// lacksHook is the backstop behind has: an error when the tree holds a file
// with the hook's name anywhere. The hook was set up in a way the exact
// lookup could not follow, and that file may be it. last is the hook's place.
func (t *hookTree) lacksHook(ctx context.Context, last string) error {
	names, err := t.names(ctx)
	if err != nil {
		return err
	}
	_, target := splitPath(last)
	var found []string
	for key, entry := range names {
		if _, base := splitPath(key); base == prePush || base == t.key(target) {
			found = append(found, entry.name)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("the pre-push hook is missing at %s, and main has %s", last, slices.Min(found))
}

// has reports whether a checkout of the tree holds a file at rel. true also
// for one that leads out of the tree: only the checkout can tell. An error
// for a place in a submodule and for a link to nothing.
func (t *hookTree) has(ctx context.Context, rel string) (bool, error) {
	names, err := t.names(ctx)
	if err != nil {
		return false, err
	}
	at, parts, links := "", strings.Split(rel, "/"), 0
	fileLink := false // the hook's own entry is a link
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		switch {
		case part == "" || part == ".":
			continue
		case part == ".." && at == "":
			return true, nil
		case part == "..":
			at, _ = splitPath(at)
			continue
		}
		up := at
		at = strings.TrimPrefix(at+"/"+part, "/")
		entry, ok := names[t.key(at)]
		switch {
		case !ok: // a folder, or nothing
			continue
		case entry.mode == "160000":
			return false, fmt.Errorf("the pre-push hook's place is in the submodule %s", at)
		case entry.mode != "120000":
			return len(parts) == 0, nil
		}
		target, err := t.r.git(ctx, "cat-file", "blob", entry.id)
		if err != nil {
			return false, err
		}
		if filepath.IsAbs(string(target)) {
			return true, nil
		}
		if links++; links > maxLinks {
			return false, fmt.Errorf("too many links on main at %s", rel)
		}
		fileLink = fileLink || len(parts) == 0
		at, parts = up, append(strings.Split(string(target), "/"), parts...)
	}
	if fileLink {
		return false, fmt.Errorf("the pre-push hook on main is a link to %s, which main does not have", at)
	}
	return false, nil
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
			urls[i] = r.o.Folder + "/" + u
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
	file := s.o.Folder + "/" + rel
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("main's pre-push hook is not in its checkout: %w", err)
	}
	if dir, name := splitPath(file); name == prePush {
		return dir, nil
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
