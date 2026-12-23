package sessioncleanup

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// gitTimeout bounds every git call of a plan (spec §4).
const gitTimeout = 30 * time.Second

// gitCmd is the located binary and the runner, bound to the repository.
type gitCmd struct {
	run GitRunner
	bin string
}

// output runs git in dir and returns its stdout; a non-zero exit is an error.
func (g gitCmd) output(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, _, err := g.run.RunGit(ctx, dir, g.bin, args...)
	return out, gitFailed(err)
}

// gitReadError marks an error as a failed run of git, with its own text: the
// listing of holders is an error on one (holders.go), and not on a file read
// or a walk out of budget.
type gitReadError struct{ err error }

func (e *gitReadError) Error() string { return e.err.Error() }
func (e *gitReadError) Unwrap() error { return e.err }

func gitFailed(err error) error {
	if err == nil {
		return nil
	}
	return &gitReadError{err: err}
}

// exitCode runs git in dir and returns its stdout and exit code; an error
// only when git could not run or exited with a code other than 0 or 1.
func (g gitCmd) exitCode(ctx context.Context, dir string, args ...string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, code, err := g.run.RunGit(ctx, dir, g.bin, args...)
	if code == 0 || code == 1 {
		return out, code, nil
	}
	if err == nil {
		err = fmt.Errorf("git %s: exit %d", strings.Join(args, " "), code)
	}
	return nil, code, gitFailed(err)
}

// worktree is one entry of `git worktree list --porcelain`.
type worktree struct {
	Root, Head, Branch string // Branch: short name, "" = detached
	Main, Bare         bool
	Locked, Prunable   bool
}

// branchRef is one local branch and its tip.
type branchRef struct{ Name, Sha string }

// repoState is the workbench repository as one evaluation sees it.
type repoState struct {
	// mu guards the caches below: worktrees are checked concurrently.
	mu            sync.Mutex
	git           gitCmd
	folder        string // the workbench folder, symlink-resolved
	commonDir     string
	defaultBranch string // "" = unknown: every branch is kept
	defaultErr    error  // why the default branch is unknown, when git failed
	worktrees     []worktree
	branches      []branchRef
	adminDirs     map[string]string // worktree root -> <common>/worktrees/<name>
	// locksBefore is each admin dir's lock file read just before `git
	// worktree list` (readLocksBefore): W3 judges only that very lock.
	locksBefore map[string]lockSeen
	contained   map[string]bool   // sha -> in the default branch or a remote ref
	tipDates    map[string]string // sha -> committer date, RFC 3339 UTC (display only)
	merged      map[string]bool   // sha in the default branch or origin's copy: every tip listed up front (true or false), others cached
	mergedRefs  []string          // the existing default refs merged is read against
	// renames is the branches' rename index (renamedAway), read once.
	renames     map[string]time.Time
	renamesOK   bool
	renamesRead bool
}

// readRepo inventories the repository holding folder; display reads the
// tips' dates and the merged set too (a re-check, which never reports,
// skips them). In the repository pass its repository-wide reads name the
// locked common dir (repositoryWideRead, deps.go): a new read here that
// such a pass decides on belongs in that list.
func readRepo(ctx context.Context, g gitCmd, folder string, display bool) (*repoState, error) {
	r := &repoState{git: g, folder: folder, contained: map[string]bool{}}
	out, err := g.output(ctx, folder, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, fmt.Errorf("locating the repository of %s: %w", folder, err)
	}
	r.commonDir = absFrom(folder, strings.TrimSpace(string(out)))
	if r.locksBefore, err = readLocksBefore(r.commonDir); err != nil {
		return nil, err
	}
	if out, err = g.output(ctx, folder, worktreeListArgs...); err != nil {
		return nil, fmt.Errorf("listing worktrees: %w", err)
	}
	if r.worktrees, err = parseWorktrees(out); err != nil {
		return nil, fmt.Errorf("listing worktrees: %w", err)
	}
	for i := range r.worktrees {
		r.worktrees[i].Root = resolvePath(r.worktrees[i].Root)
	}
	if r.branches, err = readBranches(ctx, g, folder); err != nil {
		return nil, err
	}
	r.defaultBranch, r.defaultErr = r.findDefaultBranch(ctx)
	if display {
		r.readDisplayFacts(ctx)
	}
	if r.adminDirs, err = readAdminDirs(r.commonDir); err != nil {
		return nil, err
	}
	return r, nil
}

func absFrom(dir, p string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return resolvePath(p)
}

// resolvePath is p absolute, cleaned and symlink-resolved when it exists.
func resolvePath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// worktreeListArgs is the one `git worktree list` the cleanup runs: NUL
// separated (-z), so a path holding a newline is read whole.
var worktreeListArgs = []string{"worktree", "list", "--porcelain", "-z"}

// errWorktreeListParse: `git worktree list --porcelain -z` output that is
// not whole records — nothing is judged on a list read in part.
var errWorktreeListParse = errors.New("the worktree list could not be read whole")

// parseWorktrees reads `git worktree list --porcelain -z` (worktreeListArgs):
// NUL-terminated fields, each record ending with an empty one; the first
// record is the main worktree. It fails closed: output that does not end a
// record, a field before any "worktree" line, an empty or relative root or
// no record at all is errWorktreeListParse and no list.
func parseWorktrees(out []byte) ([]worktree, error) {
	if len(out) == 0 || !bytes.HasSuffix(out, []byte{0, 0}) {
		return nil, fmt.Errorf("%w: it does not end a record", errWorktreeListParse)
	}
	var list []worktree
	var cur *worktree
	for _, field := range strings.Split(string(out[:len(out)-1]), "\x00") {
		if field == "" {
			cur = nil // the record's end
			continue
		}
		key, val, _ := strings.Cut(field, " ")
		if key == "worktree" {
			if cur != nil || val == "" || !filepath.IsAbs(val) {
				return nil, fmt.Errorf("%w: a record starts badly", errWorktreeListParse)
			}
			list = append(list, worktree{Root: filepath.Clean(val), Main: len(list) == 0})
			cur = &list[len(list)-1]
			continue
		}
		if cur == nil {
			return nil, fmt.Errorf("%w: a field outside any record", errWorktreeListParse)
		}
		cur.setField(key, val)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%w: no worktree", errWorktreeListParse)
	}
	return list, nil
}

func (w *worktree) setField(key, val string) {
	switch key {
	case "HEAD":
		w.Head = val
	case "branch":
		w.Branch = strings.TrimPrefix(val, "refs/heads/")
	case "bare":
		w.Bare = true
	case "locked":
		w.Locked = true
	case "prunable":
		w.Prunable = true
	}
}

func readBranches(ctx context.Context, g gitCmd, folder string) ([]branchRef, error) {
	// The full ref name, its prefix cut here: `%(refname:short)` would say
	// "heads/foo" for a branch a same-named tag shadows (#2414 fix round 3).
	out, err := g.output(ctx, folder, "for-each-ref", "--format=%(refname)%00%(objectname)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("listing branches: %w", err)
	}
	var list []branchRef
	// Only the final newline goes: a name may start or end with Unicode
	// whitespace, which git allows.
	for line := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		ref, sha, ok := strings.Cut(line, "\x00")
		if name, isBranch := strings.CutPrefix(ref, "refs/heads/"); ok && isBranch && name != "" {
			list = append(list, branchRef{Name: name, Sha: sha})
		}
	}
	return list, nil
}

// readDisplayFacts reads the tips' committer dates and the merged set for
// the Clean Up screen. They are display-only: a failing git call leaves
// them empty (unknown date, merged false) and never fails the plan.
func (r *repoState) readDisplayFacts(ctx context.Context) {
	r.tipDates, r.merged = map[string]string{}, map[string]bool{}
	out, err := r.git.output(ctx, r.folder, "for-each-ref", "--format=%(objectname)%00%(committerdate:iso-strict)", "refs/heads")
	if err == nil {
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			sha, date, ok := strings.Cut(line, "\x00")
			if !ok || sha == "" {
				continue
			}
			if t, perr := time.Parse(time.RFC3339, date); perr == nil {
				r.tipDates[sha] = t.UTC().Format(time.RFC3339)
			}
		}
	}
	if r.defaultBranch == "" {
		return
	}
	listed := true // every --merged listing answered: a tip absent from all is unmerged
	for _, ref := range []string{"refs/heads/" + r.defaultBranch, "refs/remotes/origin/" + r.defaultBranch} {
		if _, code, err := r.git.exitCode(ctx, r.folder, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil || code != 0 {
			continue
		}
		r.mergedRefs = append(r.mergedRefs, ref)
		out, err := r.git.output(ctx, r.folder, "for-each-ref", "--merged="+ref, "--format=%(objectname)", "refs/heads")
		if err != nil {
			listed = false
			continue
		}
		for sha := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			if sha != "" {
				r.merged[sha] = true
			}
		}
	}
	if !listed {
		return
	}
	for _, br := range r.branches {
		if !r.merged[br.Sha] {
			r.merged[br.Sha] = false
		}
	}
}

// isMerged: sha is an ancestor of the local or origin default branch. Branch
// tips are answered by the listing (merged or not); any other commit (a
// detached HEAD) by `merge-base --is-ancestor`, then cached. Display only: a
// failure reads as false.
func (r *repoState) isMerged(ctx context.Context, sha string) bool {
	r.mu.Lock()
	v, ok := r.merged[sha]
	r.mu.Unlock()
	if ok {
		return v
	}
	if sha == "" {
		return false
	}
	in := false
	for _, ref := range r.mergedRefs {
		if _, code, err := r.git.exitCode(ctx, r.folder, "merge-base", "--is-ancestor", sha, ref); err == nil && code == 0 {
			in = true
			break
		}
	}
	r.mu.Lock()
	r.merged[sha] = in
	r.mu.Unlock()
	return in
}

// commitDate is the committer date of sha: a branch tip's from the single
// listing, any other commit (a detached HEAD) by one `git log`; "" = unknown.
func (r *repoState) commitDate(ctx context.Context, sha string) string {
	r.mu.Lock()
	d, ok := r.tipDates[sha]
	r.mu.Unlock()
	if ok {
		return d
	}
	if sha == "" {
		return ""
	}
	out, err := r.git.output(ctx, r.folder, "log", "-1", "--format=%cI", sha)
	if err != nil {
		return ""
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(out)))
	if err != nil {
		return ""
	}
	d = t.UTC().Format(time.RFC3339)
	r.mu.Lock()
	r.tipDates[sha] = d
	r.mu.Unlock()
	return d
}

// mainRoot is the main worktree's root (the first listed entry).
func (r *repoState) mainRoot() string {
	if len(r.worktrees) == 0 {
		return r.folder
	}
	return r.worktrees[0].Root
}

// findDefaultBranch: origin/HEAD's target, else main, else master, else
// "" (unknown). Only "not a symbolic ref" (exit 1) falls through to main and
// master; any other symbolic-ref failure is returned with "".
func (r *repoState) findDefaultBranch(ctx context.Context) (string, error) {
	const originHead = "refs/remotes/origin/HEAD"
	out, code, err := r.git.exitCode(ctx, r.folder, "symbolic-ref", "--quiet", originHead)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", originHead, err)
	}
	if code == 0 {
		// Only git's newline goes: a branch name may end with Unicode
		// whitespace (#2484).
		target := strings.TrimSuffix(string(out), "\n")
		name, ok := strings.CutPrefix(target, "refs/remotes/origin/")
		if !ok || name == "" {
			return "", fmt.Errorf("%s points to %q", originHead, target)
		}
		return name, nil
	}
	for _, name := range []string{"main", "master"} {
		if _, ok := r.branchTip(name); ok {
			return name, nil
		}
	}
	return "", nil
}

func (r *repoState) branchTip(name string) (string, bool) {
	for _, b := range r.branches {
		if b.Name == name {
			return b.Sha, true
		}
	}
	return "", false
}

// readAdminDirs maps each linked worktree's root to its admin dir by
// reading <common>/worktrees/*/gitdir (the path of the worktree's .git,
// absolute or relative to the admin dir).
func readAdminDirs(commonDir string) (map[string]string, error) {
	base := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", base, err)
	}
	out := map[string]string{}
	for _, e := range entries {
		admin := filepath.Join(base, e.Name())
		if root, ok := adminRoot(admin); ok {
			out[root] = admin
		}
	}
	return out, nil
}

// adminRoot is the root (symlink-resolved) of the worktree whose admin dir
// is admin, read from its gitdir; false for a directory that is not a
// worktree admin dir, or a broken one git lists as prunable.
func adminRoot(admin string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		return "", false
	}
	// gitdir is relative to the admin dir under worktree.useRelativePaths.
	return resolvePath(filepath.Dir(absFrom(admin, strings.TrimSpace(string(b))))), true
}

// isContained reports whether sha is an ancestor of the default branch or
// contained in any refs/remotes/* ref. No fetch: what the remote refs say now.
func (r *repoState) isContained(ctx context.Context, sha string) (bool, error) {
	r.mu.Lock()
	v, ok := r.contained[sha]
	r.mu.Unlock()
	if ok {
		return v, nil
	}
	in, err := r.inDefault(ctx, sha)
	if err == nil && !in {
		in, err = r.onRemote(ctx, sha)
	}
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	r.contained[sha] = in
	r.mu.Unlock()
	return in, nil
}

func (r *repoState) inDefault(ctx context.Context, sha string) (bool, error) {
	if r.defaultBranch == "" {
		return false, nil
	}
	if _, ok := r.branchTip(r.defaultBranch); !ok {
		return false, nil
	}
	_, code, err := r.git.exitCode(ctx, r.folder, "merge-base", "--is-ancestor", sha, "refs/heads/"+r.defaultBranch)
	if err != nil {
		return false, fmt.Errorf("checking %s against %s: %w", short(sha), r.defaultBranch, err)
	}
	return code == 0, nil
}

func (r *repoState) onRemote(ctx context.Context, sha string) (bool, error) {
	out, err := r.git.output(ctx, r.folder, "for-each-ref", "--count=1", "--contains", sha,
		"--format=%(refname)", "refs/remotes")
	if err != nil {
		return false, fmt.Errorf("looking for %s on the remote refs: %w", short(sha), err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// isDirty: `git status --porcelain` in the worktree lists modified, staged
// or untracked files (ignored files are W10's, ignored.go). A submodule has its own
// config, which gitbin.ReadArgsIn never lists, so status does not recurse
// into one (--ignore-submodules=all); `git worktree remove` itself refuses a
// worktree holding a submodule.
func (r *repoState) isDirty(ctx context.Context, root string) (bool, error) {
	out, err := r.git.output(ctx, root, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil {
		return false, fmt.Errorf("reading the status of %s: %w", root, err)
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// operationMarkers are the files a merge, rebase, cherry-pick, revert or
// bisect in progress leaves in the worktree's git dir.
var operationMarkers = []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"}

// operationIn is the marker found in the worktree's git dir, "" for none.
func (r *repoState) operationIn(root string) (string, error) {
	gitDir, ok := r.adminDirs[root]
	if !ok {
		return "", fmt.Errorf("no git dir found for %s", root)
	}
	for _, m := range operationMarkers {
		_, err := os.Lstat(filepath.Join(gitDir, m))
		if err == nil {
			return m, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

// recordedHead is the commit the worktree's HEAD names. A prunable
// worktree's directory is gone, so its HEAD is read from its admin dir
// (falling back to the listed HEAD when there is no admin dir).
func (r *repoState) recordedHead(w worktree) (string, error) {
	admin, ok := r.adminDirs[w.Root]
	if !w.Prunable || !ok {
		if w.Head == "" {
			return "", fmt.Errorf("no HEAD listed for %s", w.Root)
		}
		return w.Head, nil
	}
	b, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	if err != nil {
		return "", fmt.Errorf("reading the HEAD of %s: %w", w.Root, err)
	}
	head := strings.TrimSpace(string(b))
	if ref, isRef := strings.CutPrefix(head, "ref: "); isRef {
		sha, found := r.branchTip(strings.TrimPrefix(ref, "refs/heads/"))
		if !found {
			return "", fmt.Errorf("the HEAD of %s names %s, which does not exist", w.Root, ref)
		}
		return sha, nil
	}
	if head == "" {
		return "", fmt.Errorf("the HEAD of %s is empty", w.Root)
	}
	return head, nil
}

// worktreeBirth is the birth time of the worktree's admin dir, set by
// `git worktree add` (spec §2), read by birth.
func (r *repoState) worktreeBirth(root string, birth func(string) (time.Time, bool)) (time.Time, bool) {
	admin, ok := r.adminDirs[root]
	if !ok {
		return time.Time{}, false
	}
	return birth(admin)
}

// branchBirth is the time of the first entry of the branch's reflog when
// that entry is the branch's creation; false when there is no reflog, it
// does not parse, or expiry has dropped the creation entry (the oldest
// remaining one is only some later update). The log is read only as a
// regular file (reflogFirstLine): a FIFO, symlink or other entry in its
// place is false at once, never a blocked read. Every caller takes false
// as "birth unknown", which owns nothing and keeps the item.
func (r *repoState) branchBirth(name string) (time.Time, bool) {
	line, ok := reflogFirstLine(filepath.Join(r.commonDir, "logs", "refs", "heads", filepath.FromSlash(name)))
	if !ok {
		return time.Time{}, false
	}
	return reflogCreation(line)
}

// maxReflogLine bounds the first line reflogFirstLine reads.
const maxReflogLine = 64 << 10

// reflogFirstLine is the first line of the log file at path when it is a
// regular file — Lstat'ed, opened without following a symlink and without
// blocking, and still the file Lstat saw — read through at most
// maxReflogLine bytes; false otherwise.
func reflogFirstLine(path string) (string, bool) {
	lfi, err := os.Lstat(path)
	if err != nil || !lfi.Mode().IsRegular() {
		return "", false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		return "", false
	}
	line, err := bufio.NewReader(io.LimitReader(f, maxReflogLine)).ReadString('\n')
	if err != nil && (line == "" || len(line) >= maxReflogLine) {
		return "", false
	}
	return line, true
}

// reflogCreation reads "<old> <new> <name> <email> <unix> <tz>\t<msg>" and
// returns its time when the entry created the ref (reflogBirth).
func reflogCreation(line string) (time.Time, bool) {
	_, at, created, ok := reflogBirth(line)
	return at, ok && created
}

// reflogBirth reads a ref log line: its new sha and time, and whether the
// entry created the ref — an all-zero old sha (`git update-ref`, `git
// fetch origin z:z`) or a "branch: Created from" message. ok is false when
// the line does not parse or either sha is no object id.
func reflogBirth(line string) (string, time.Time, bool, bool) {
	old, sha, at, msg, ok := parseReflogLine(line)
	if !ok || !isObjectID(old) || !isObjectID(sha) {
		return "", time.Time{}, false, false
	}
	return sha, at, strings.Trim(old, "0") == "" || strings.HasPrefix(msg, "branch: Created from"), true
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
