package workbenchgit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
)

const includeFile = ".worktreeinclude"

// IncludeFile names the list, at the repository's top level, of ignored
// paths every new session worktree gets a copy of.
const IncludeFile = includeFile

// IncludeSource is the checkout a session worktree made for the workbench
// folder in o gets its .worktreeinclude copies from: the top level of the
// checkout holding o.Folder (it may be a linked one), located by the same
// probe CreateWorktree and EnsureWorktree read it with (readStatus).
func IncludeSource(ctx context.Context, o Options) (string, error) {
	r, p, _, note, err := probe(ctx, o)
	switch {
	case r == nil:
		return "", errors.New(note)
	case err != nil:
		return "", err
	case p.topLevel == "":
		return "", errors.New("no top level for " + o.Folder)
	}
	return p.topLevel, nil
}

// IncludeListArgs is the `git ls-files` the include runs in the main work
// tree under rule ("--exclude-from=<list>" for what the list matches,
// "--exclude-standard" for what git ignores): untracked ignored paths,
// directories collapsed ("node_modules/"), NUL-separated.
func IncludeListArgs(rule string) []string {
	return []string{"ls-files", "-z", "--others", "--ignored", "--directory", rule}
}

// IncludedPaths is what the include copies, given the two listings: the
// matched paths git ignores (intersectCovered). The session cleanup's W10
// reads it to tell an unchanged copy from the agent's work (#1878).
func IncludedPaths(matched, ignored []string) []string { return intersectCovered(matched, ignored) }

// IncludeCovers reports whether rel (slash-separated, from the top level)
// is one of paths or inside one of its directories.
func IncludeCovers(paths []string, rel string) bool {
	for _, p := range paths {
		if rel == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(rel, p)) {
			return true
		}
	}
	return false
}

var errCloneUnsupported = errors.New("the volume does not support clones")

// cloneFile and copyFallbackLimit are package vars so tests can force the
// fallback and shrink its budget.
var (
	cloneFile               = clonefileNative
	copyFallbackLimit int64 = 1 << 30
)

// includeStagePrefix names the staging folders includeInto makes at a
// worktree's root (makeStage: the prefix and includeStageHex hex digits);
// includeStageExcludeLine (in info/exclude: anchored to the root, folders
// only, exactly that name format — no wider than isStageName) keeps a
// leftover one — a killed process — out of git status, and the spare's
// repair treats one as disposable (isStageName).
const (
	includeStagePrefix = ".watchtower-include-"
	includeStageHex    = 16
)

var includeStageExcludeLine = "/" + includeStagePrefix + strings.Repeat("[0-9a-f]", includeStageHex) + "/"

// isStageName: name has the format makeStage generates — exactly what
// includeStageExcludeLine matches. Upper-case hex is accepted too: with
// core.ignoreCase (macOS) git's match ignores case, and the judge must
// never call a folder git hides anything but disposable or work.
func isStageName(name string) bool {
	suffix, ok := strings.CutPrefix(name, includeStagePrefix)
	if !ok || len(suffix) != includeStageHex {
		return false
	}
	for _, c := range strings.ToLower(suffix) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// includeInto copies into dest every path of the main work tree that
// .worktreeinclude matches and git ignores (spec §6). It never fails the
// create: what could not be copied is a warning. An existing path at dest
// is left alone, or with replace (a spare's claim, #2544: the main work
// tree's copy may have changed since the build) replaced. Every write below
// dest goes through one os.Root on dest (copyInPlace), so a symlinked folder
// of the worktree never leads a write or a removal outside it.
func includeInto(ctx context.Context, r *repo, p paths, dest string, replace bool) (included, warnings []string) {
	included, warnings = []string{}, []string{}
	list, err := r.includePaths(ctx, p.topLevel)
	if err != nil {
		return included, []string{err.Error()}
	}
	if len(list) == 0 {
		return included, warnings
	}
	if err := ensureExcludeLine(ctx, p.commonDir, "include staging", includeStageExcludeLine); err != nil {
		warnings = append(warnings, clip("adding the exclude line: "+err.Error()))
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return included, append(warnings, clip("not copied: "+err.Error()))
	}
	defer func() {
		if err := root.Close(); err != nil {
			warnings = append(warnings, clip("closing "+dest+": "+err.Error()))
		}
	}()
	var budget int64
	head := &headPaths{r: r, dest: dest}
	if replace {
		// The paths a claim may replace: the ones already in the worktree,
		// asked of HEAD together (headPaths).
		for _, rel := range list {
			clean := filepath.FromSlash(strings.TrimSuffix(rel, "/"))
			if _, err := root.Lstat(clean); err == nil {
				head.candidates = append(head.candidates, filepath.ToSlash(clean))
			}
		}
	}
	for _, rel := range list {
		clean := filepath.FromSlash(strings.TrimSuffix(rel, "/"))
		src := filepath.Join(p.topLevel, clean)
		if info, err := os.Lstat(src); err == nil && info.IsDir() && holds(src, dest) {
			// `.claude/` included while worktrees live in .claude/worktrees:
			// a copy would walk into its own output. A symlink is copied as a
			// link, never walked, so it is no reason to skip.
			warnings = append(warnings, clip("not copied: "+rel+" (it holds the worktree)"))
			continue
		}
		if err := realParents(root, clean); err != nil {
			warnings = append(warnings, clip("not copied: "+rel+": "+err.Error()))
			continue
		}
		_, statErr := root.Lstat(clean)
		exists := statErr == nil
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			warnings = append(warnings, clip("not copied: "+rel+": "+statErr.Error()))
			continue
		}
		if exists && !replace {
			continue
		}
		if exists {
			// replace (a claim) re-copies an ignored path of the main work
			// tree, never one the worktree's own commit tracks.
			if tracked, err := head.tracks(ctx, clean); err != nil || tracked {
				why := "it is tracked in the worktree's commit"
				if err != nil {
					why = "reading whether the worktree's commit tracks it: " + gitError(err)
				}
				warnings = append(warnings, clip("not replaced: "+rel+" ("+why+")"))
				continue
			}
		}
		size, leftover, err := copyInPlace(root, dest, src, clean, exists, &budget)
		if leftover != nil {
			warnings = append(warnings, clip("left a staging folder in the worktree: "+leftover.Error()))
		}
		if errors.Is(err, errCloneUnsupported) {
			warnings = append(warnings, fmt.Sprintf("not copied: %s (%s, the volume does not support clones)", rel, humanSize(size)))
			continue
		} else if err != nil {
			warnings = append(warnings, clip("not copied: "+rel+": "+err.Error()))
			continue
		}
		included = append(included, rel)
	}
	return included, warnings
}

// headPaths answers "does HEAD of the worktree at dest track rel or a
// path below it" for one includeInto call, for the candidates it was made
// with (the include paths that exist in the worktree). On the first
// question it reads core.ignoreCase once, then HEAD once: in a repository
// that matches case, one `ls-tree -r -t` of the candidates as literal
// pathspecs (a candidate folder with a tracked child is listed as a tree;
// ignored include paths seldom hold tracked files, so it stays small); in one
// that ignores case (a case-insensitive volume), where a path differing
// only in case is the same file on disk and ls-tree takes no icase
// pathspec, all of HEAD's paths, compared by their simple-fold keys
// (foldKey, as strings.EqualFold matches). Later questions are answered
// from memory.
type headPaths struct {
	r          *repo
	dest       string
	candidates []string // slash-separated
	loaded     bool
	fold       bool
	set        map[string]bool
	err        error
}

func (h *headPaths) key(rel string) string {
	if h.fold {
		return foldKey(rel)
	}
	return rel
}

// tracks: HEAD tracks rel (a path of the worktree, one of the candidates)
// or a path below it.
func (h *headPaths) tracks(ctx context.Context, rel string) (bool, error) {
	if !h.loaded {
		h.loaded = true
		h.err = h.load(ctx)
	}
	if h.err != nil {
		return false, h.err
	}
	return h.set[h.key(filepath.ToSlash(rel))], nil
}

func (h *headPaths) load(ctx context.Context) error {
	in := h.r.in(h.dest)
	fold, code, err := in.run(ctx, "config", "--type=bool", "--get", "core.ignorecase")
	switch {
	case code == 1: // unset: git matches case
	case err != nil:
		return err
	default:
		h.fold = strings.TrimSpace(string(fold)) == "true"
	}
	h.set = map[string]bool{}
	if !h.fold {
		if len(h.candidates) == 0 {
			return nil
		}
		out, err := in.git(ctx, append([]string{"--literal-pathspecs", "ls-tree", "-r", "-t", "-z", "--name-only", "HEAD", "--"}, h.candidates...)...)
		if err != nil {
			return err
		}
		for name := range bytes.SplitSeq(out, []byte{0}) {
			if len(name) > 0 {
				h.set[string(name)] = true
			}
		}
		return nil
	}
	all, err := in.git(ctx, "ls-tree", "-r", "-z", "--name-only", "--full-tree", "HEAD")
	if err != nil {
		return err
	}
	for name := range bytes.SplitSeq(all, []byte{0}) {
		for p := foldKey(string(name)); p != "" && !h.set[p]; {
			h.set[p] = true
			i := strings.LastIndexByte(p, '/')
			if i < 0 {
				break
			}
			p = p[:i]
		}
	}
	return nil
}

// foldKey maps every rune of s to the smallest rune of its simple case-fold
// orbit (unicode.SimpleFold), so two strings strings.EqualFold matches have
// one key (Σ, σ and ς alike).
func foldKey(s string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, s)
}

// includePaths is what the include copies from the work tree at top: the
// paths .worktreeinclude matches that git ignores (none without the file).
// The spare's repair judges ignored files by the same list.
func (r *repo) includePaths(ctx context.Context, top string) ([]string, error) {
	list := filepath.Join(top, includeFile)
	if _, err := os.Stat(list); err != nil {
		return nil, nil //nolint:nilerr // no include file: nothing to copy
	}
	tr := r.in(top)
	matched, err := tr.lsIgnored(ctx, "--exclude-from="+list)
	if err != nil {
		return nil, errors.New(clip("reading " + includeFile + ": " + gitError(err)))
	}
	ignored, err := tr.lsIgnored(ctx, "--exclude-standard")
	if err != nil {
		return nil, errors.New(clip("reading the ignored files: " + gitError(err)))
	}
	return intersectCovered(matched, ignored), nil
}

// realParents makes sure every folder above rel in root is a real folder,
// checked one component at a time with root.Lstat and a missing one made
// with root.Mkdir. A symlink there — even one root would follow because it
// stays inside — or any other non-folder is an error: a write through it
// would land on some other path of the worktree, a tracked file included.
func realParents(root *os.Root, rel string) error {
	dir := filepath.Dir(rel)
	if dir == "." {
		return nil
	}
	prefix := ""
	for part := range strings.SplitSeq(dir, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(prefix, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if info, err = root.Lstat(prefix); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if !info.IsDir() { // Lstat: a symlink is not a folder
			return fmt.Errorf("%s is not a folder in the worktree", filepath.ToSlash(prefix))
		}
	}
	return nil
}

// renameInRoot is root.Rename; a test seam.
var renameInRoot = func(root *os.Root, from, to string) error { return root.Rename(from, to) }

// copyInPlace copies src to rel under root (the worktree at dest). The copy
// is made in a fresh staging folder at the worktree's root, as stage/new;
// an existing copy is moved to stage/bak, the new one renamed into place,
// and the staging folder removed — every step through root. Should placing
// the new copy fail, the old one is moved back; if that fails too the
// staging folder is kept (it holds the old copy) and named in the error.
// errCloneUnsupported with the size = the fallback copy is over its budget;
// leftover = the staging folder could not be removed.
func copyInPlace(root *os.Root, dest, src, rel string, exists bool, budget *int64) (size int64, leftover, err error) {
	stage, err := makeStage(root)
	if err != nil {
		return 0, nil, err
	}
	keepStage := false
	defer func() {
		if keepStage {
			return
		}
		if rmErr := root.RemoveAll(stage); rmErr != nil {
			leftover = fmt.Errorf("%s: %w", stage, rmErr)
		}
	}()
	newRel, bakRel := filepath.Join(stage, "new"), filepath.Join(stage, "bak")
	// The staging folder's only ancestor below dest is dest itself.
	target := filepath.Join(dest, newRel)
	err = cloneFile(src, target)
	if errors.Is(err, errCloneUnsupported) {
		var sizeErr error
		size, sizeErr = treeSize(src)
		if sizeErr != nil || *budget+size > copyFallbackLimit {
			return size, nil, errCloneUnsupported
		}
		*budget += size
		err = copyTree(src, target)
	}
	if err != nil {
		return 0, nil, err
	}
	if exists {
		if err := renameInRoot(root, rel, bakRel); err != nil {
			return 0, nil, err
		}
	}
	if err := renameInRoot(root, newRel, rel); err != nil {
		if exists {
			if backErr := renameInRoot(root, bakRel, rel); backErr != nil {
				keepStage = true
				return 0, nil, fmt.Errorf("%w; the old copy is kept in %s: %w", err, stage, backErr)
			}
		}
		return 0, nil, err
	}
	return 0, nil, nil
}

// makeStage makes a new staging folder at root's top: includeStagePrefix
// and includeStageHex random hex digits.
func makeStage(root *os.Root) (string, error) {
	for range 8 {
		var b [includeStageHex / 2]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		name := includeStagePrefix + hex.EncodeToString(b[:])
		err := root.Mkdir(name, 0o700)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("no free staging folder name")
}

// lsIgnored lists untracked ignored paths under the given exclude rule,
// directories collapsed ("node_modules/").
func (r *repo) lsIgnored(ctx context.Context, rule string) ([]string, error) {
	out, err := r.git(ctx, IncludeListArgs(rule)...)
	if err != nil {
		return nil, err
	}
	var found []string
	for b := range bytes.SplitSeq(out, []byte{0}) {
		if len(b) > 0 {
			found = append(found, string(b))
		}
	}
	return found, nil
}

// intersectCovered keeps the matched paths that are ignored: equal to an
// ignored entry or inside an ignored directory. Sorted, deduplicated, and a
// path inside another kept path dropped (the parent's copy covers it).
func intersectCovered(matched, ignored []string) []string {
	covered := func(path string) bool {
		for _, ig := range ignored {
			if path == ig || (strings.HasSuffix(ig, "/") && strings.HasPrefix(path, ig)) {
				return true
			}
		}
		return false
	}
	var keep []string
	for _, m := range matched {
		if covered(m) {
			keep = append(keep, m)
		}
	}
	sort.Strings(keep)
	var out []string
	for _, k := range keep {
		if n := len(out); n > 0 && (out[n-1] == k || (strings.HasSuffix(out[n-1], "/") && strings.HasPrefix(k, out[n-1]))) {
			continue
		}
		out = append(out, k)
	}
	return out
}

func treeSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// copyTree copies a file, symlink (as a link) or directory tree, keeping
// permission bits; nothing is followed. Every filesystem operation below the
// two top-level paths goes through os.Root handles, so a path swapped for a
// symlink mid-walk cannot escape either tree.
func copyTree(src, dst string) (err error) {
	srcRoot, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, srcRoot.Close()) }()
	dstRoot, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dstRoot.Close()) }()
	srcBase, dstBase := filepath.Base(src), filepath.Base(dst)
	info, err := srcRoot.Lstat(srcBase)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyEntry(srcRoot, dstRoot, srcBase, dstBase, info)
	}
	if err := copyEntry(srcRoot, dstRoot, srcBase, dstBase, info); err != nil {
		return err
	}
	outputs := ancestors(dst)
	return fs.WalkDir(srcRoot.FS(), srcBase, func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == srcBase {
			return nil
		}
		info, err := srcRoot.Lstat(rel)
		if err != nil {
			return err
		}
		// Unreachable through includeInto, which skips an include that holds
		// its worktree before it copies; kept for any other caller.
		if info.IsDir() && isAny(info, outputs) {
			return fs.SkipDir // never walk into the copy's own output
		}
		sub := strings.TrimPrefix(rel, srcBase+"/")
		return copyEntry(srcRoot, dstRoot, rel, dstBase+"/"+sub, info)
	})
}

// copyEntry copies one entry (not its children) between two roots.
func copyEntry(srcRoot, dstRoot *os.Root, from, to string, info fs.FileInfo) error {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := srcRoot.Readlink(from)
		if err != nil {
			return err
		}
		return dstRoot.Symlink(target, to)
	case info.IsDir():
		return dstRoot.Mkdir(to, info.Mode().Perm())
	case info.Mode().IsRegular():
		return copyRegular(srcRoot, dstRoot, from, to, info.Mode().Perm())
	}
	return nil // sockets, devices: skipped
}

func copyRegular(srcRoot, dstRoot *os.Root, from, to string, perm fs.FileMode) error {
	in, err := srcRoot.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dstRoot.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", n)
}

// holds reports whether path is dir or inside it: dir is path itself or
// one of its existing ancestors by filesystem identity (os.SameFile), so a
// case-insensitive volume's other spelling (.Claude for .claude) or a
// symlinked spelling of a folder counts too. A dir that cannot be read holds
// nothing.
func holds(dir, path string) bool {
	di, err := os.Stat(dir)
	return err == nil && di.IsDir() && isAny(di, ancestors(path))
}

// ancestors is path and every folder above it that exists, as stat reads
// them — along the path as given and along its symlink-resolved form, so a
// folder reached only through a symlinked component (/a/link → /b/c: /b/c
// and /b) is one of them too.
func ancestors(path string) []fs.FileInfo {
	clean := filepath.Clean(path)
	out := statChain(clean)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != clean {
		out = append(out, statChain(resolved)...)
	}
	return out
}

// statChain stats path and every folder above it, skipping what is missing.
func statChain(path string) []fs.FileInfo {
	var out []fs.FileInfo
	for cur := path; ; cur = filepath.Dir(cur) {
		if info, err := os.Stat(cur); err == nil {
			out = append(out, info)
		}
		if filepath.Dir(cur) == cur {
			return out
		}
	}
}

// isAny: info is one of infos by filesystem identity.
func isAny(info fs.FileInfo, infos []fs.FileInfo) bool {
	return slices.ContainsFunc(infos, func(a fs.FileInfo) bool { return os.SameFile(a, info) })
}
