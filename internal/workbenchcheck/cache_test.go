package workbenchcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/gitbin"
)

// cutBranch makes branch name off main with one commit per file, and goes
// back to main.
func cutBranch(t *testing.T, dir, name string, files ...string) {
	t.Helper()
	gitRun(t, dir, "checkout", "-q", "-b", name, "main")
	for _, f := range files {
		commitFile(t, dir, f, f+"\n", f)
	}
	gitRun(t, dir, "checkout", "-q", "main")
}

// addCacheBranches adds the branches the cache tests move the base against:
//
//	sq2     — two commits main lacks (squashed into main by a test)
//	rb      — two commits (cherry-picked onto main by a test: a rebase merge)
//	partial — two commits (main merges the first: the fork moves)
//	gone    — one commit (deleted by a test)
//	open2   — one commit (merged with a merge commit by a test)
func addCacheBranches(t *testing.T, dir string) {
	t.Helper()
	gitRun(t, dir, "checkout", "-q", "-b", "sq2", "main")
	commitFile(t, dir, "s.txt", "s1\n", "s1")
	commitFile(t, dir, "s.txt", "s1\ns2\n", "s2")
	gitRun(t, dir, "checkout", "-q", "main")
	cutBranch(t, dir, "rb", "r1.txt", "r2.txt")
	cutBranch(t, dir, "partial", "p1.txt", "p2.txt")
	cutBranch(t, dir, "gone", "gone.txt")
	cutBranch(t, dir, "open2", "o2.txt")
}

// smallRepo is main, open (one commit), fresh (none) and addCacheBranches',
// with main one commit past their fork.
func smallRepo(t *testing.T) string {
	t.Helper()
	gitEnv(t)
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	commitFile(t, dir, "README.md", "hello\n", "init")
	cutBranch(t, dir, "open", "c.txt")
	addCacheBranches(t, dir)
	commitFile(t, dir, "m.txt", "m\n", "main moves on")
	gitRun(t, dir, "branch", "fresh")
	return dir
}

// emptyCommits puts n empty commits on main with one git fast-import.
func emptyCommits(t *testing.T, dir string, n int) {
	t.Helper()
	tip := strings.TrimSpace(gitOut(t, dir, "rev-parse", "main"))
	var b strings.Builder
	at := testNow.Unix() + 3600
	for i := range n {
		msg := fmt.Sprintf("empty %d\n", i)
		fmt.Fprintf(&b, "commit refs/heads/main\ncommitter Test <test@example.com> %d +0000\ndata %d\n%s", at+int64(i), len(msg), msg)
		if i == 0 {
			fmt.Fprintf(&b, "from %s\n", tip)
		}
		b.WriteString("\n")
	}
	c := exec.Command("git", "fast-import", "--quiet")
	c.Dir = dir
	c.Stdin = strings.NewReader(b.String())
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("fast-import: %v\n%s", err, out)
	}
}

// recordGit runs ExecRunner and records each git call's arguments.
func recordGit(calls *[]string) Runner {
	return func(ctx context.Context, d string, in []byte, name string, args ...string) ([]byte, int, error) {
		if name == "git" {
			*calls = append(*calls, strings.Join(args, " "))
		}
		return ExecRunner(ctx, d, in, name, args...)
	}
}

// perBranch is the calls that read one branch's merge state: none of them
// runs for a branch whose verdict the cache answers. The filter-guard probe
// (diff --quiet, once per run) is not one of them. With a git before 2.41
// (no %(ahead-behind)) every not-contained branch's ahead is counted per
// run (rev-list --count), so there those calls alone are exempt.
func perBranch(t *testing.T, dir string, calls []string) []string {
	t.Helper()
	counted := hasAheadBehind(t, dir)
	var out []string
	for _, c := range calls {
		f := strings.Fields(c)
		switch {
		case f[0] == "diff" && !slices.Contains(f, "--quiet"),
			f[0] == "cherry", f[0] == "patch-id", f[0] == "reflog",
			f[0] == "merge-base" && f[1] != "--is-ancestor",
			f[0] == "rev-list" && f[1] == "--count" && counted,
			f[0] == "log" && f[1] == "-p":
			out = append(out, c)
		}
	}
	return out
}

// hasAheadBehind: the git the check runs knows %(ahead-behind) (2.41+).
func hasAheadBehind(t *testing.T, dir string) bool {
	t.Helper()
	_, _, err := ExecRunner(context.Background(), dir, nil, "git", "for-each-ref", "--count=1", "--format=%(ahead-behind:HEAD)")
	return err == nil
}

func hasCall(calls []string, prefix string) bool {
	return slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// warmEqualsCold runs the check with cacheDir (recording its git calls in
// calls, when set) and without any cache, and fails unless both reports are
// equal; it returns the report.
func warmEqualsCold(t *testing.T, dir, cacheDir string, board []db.BoardNode, calls *[]string) Report {
	t.Helper()
	o := Options{Folder: dir, Now: testNow, CacheDir: cacheDir}
	if calls != nil {
		o.Run = recordGit(calls)
	}
	warm := Check(context.Background(), 1, board, o)
	cold := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow})
	if !reflect.DeepEqual(warm, cold) {
		t.Fatalf("a run with the cache differs from one without it:\nwarm %+v\ncold %+v", warm, cold)
	}
	return warm
}

// cacheFiles is the cache directory's .json files.
func cacheFiles(t *testing.T, cacheDir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(cacheDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// readCacheFile is the directory's one cache file.
func readCacheFile(t *testing.T, cacheDir string) (string, cacheFile) {
	t.Helper()
	files := cacheFiles(t, cacheDir)
	if len(files) != 1 {
		t.Fatalf("want one cache file, got %v", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("cache file: %v\n%s", err, b)
	}
	return files[0], f
}

func writeCacheFile(t *testing.T, path string, f cacheFile) {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustKinds(t *testing.T, r Report, want map[int][]string) {
	t.Helper()
	if got := kinds(r); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
}

// Every branch kind, after each way the base moves: the warm cache's report
// equals a report without a cache (the spec's invariant).
func TestDriftCache_WarmEqualsCold(t *testing.T) {
	dir := newRepo(t)
	addCacheBranches(t, dir)
	board, _ := gitRulesBoard()
	board = append(board,
		node(30, "in_progress", "sq2", time.Hour), node(31, "in_progress", "rb", time.Hour),
		node(32, "done", "partial", time.Hour), node(33, "in_progress", "gone", time.Hour),
		node(34, "in_progress", "open2", time.Hour), node(35, "in_progress", "ffnew", time.Hour))
	cacheDir := t.TempDir()
	warmEqualsCold(t, dir, cacheDir, board, nil) // fills the cache
	var calls []string
	warmEqualsCold(t, dir, cacheDir, board, &calls)
	if got := perBranch(t, dir, calls); len(got) != 0 {
		t.Fatalf("nothing moved, yet the warm run read branches: %q", got)
	}
	moves := []struct {
		name string
		move func()
	}{
		{"main gains a commit", func() { commitFile(t, dir, "w1.txt", "w\n", "unrelated") }},
		{"part of a branch merged", func() { gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge p1", "partial~1") }},
		{"squash", func() {
			gitRun(t, dir, "merge", "-q", "--squash", "sq2")
			gitRun(t, dir, "commit", "-q", "-m", "squash sq2")
		}},
		{"rebase merge", func() { gitRun(t, dir, "cherry-pick", "rb~1", "rb") }},
		{"merge commit", func() { gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge open2", "open2") }},
		{"fast-forward", func() {
			cutBranch(t, dir, "ffnew", "ffnew.txt")
			gitRun(t, dir, "merge", "-q", "--ff-only", "ffnew")
		}},
		{"branch deleted", func() { gitRun(t, dir, "branch", "-q", "-D", "gone") }},
		{"base jumps 201 commits", func() { emptyCommits(t, dir, 201) }},
		{"base rewritten", func() {
			gitRun(t, dir, "reset", "-q", "--hard", "main~210")
			commitFile(t, dir, "w2.txt", "w\n", "rewritten")
		}},
	}
	for _, m := range moves {
		m.move()
		r := warmEqualsCold(t, dir, cacheDir, board, nil)
		t.Logf("%s: %v", m.name, kinds(r))
		warmEqualsCold(t, dir, cacheDir, board, nil) // and warm again, unmoved
	}
}

func TestDriftCache_TipMovedRecomputes(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "open", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	gitRun(t, dir, "checkout", "-q", "open")
	commitFile(t, dir, "c2.txt", "c2\n", "c2")
	gitRun(t, dir, "checkout", "-q", "main")
	var calls []string
	r := warmEqualsCold(t, dir, cacheDir, board, &calls)
	mustKinds(t, r, map[int][]string{1: {KindDoneUnmerged}})
	if !hasCall(calls, "cherry ") || !hasCall(calls, "diff ") {
		t.Fatalf("a moved tip must be read in full: %q", calls)
	}
	_, f := readCacheFile(t, cacheDir)
	if tip := strings.TrimSpace(gitOut(t, dir, "rev-parse", "open")); f.Refs["refs/heads/open"].Tip != tip {
		t.Fatalf("entry tip %q, want %q", f.Refs["refs/heads/open"].Tip, tip)
	}
}

func TestDriftCache_ForkMovedRecomputes(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "partial", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge p1", "partial~1")
	var calls []string
	r := warmEqualsCold(t, dir, cacheDir, board, &calls)
	mustKinds(t, r, map[int][]string{1: {KindDoneUnmerged}})
	if !slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, "merge-base ") && !strings.Contains(c, "--is-ancestor")
	}) {
		t.Fatalf("a lower ahead count must read the fork again: %q", calls)
	}
	_, f := readCacheFile(t, cacheDir)
	if b := f.Refs["refs/heads/partial"].Bases["refs/heads/main"]; b == nil || b.Ahead != 1 {
		t.Fatalf("entry %+v, want ahead 1", b)
	}
}

// The rebase-merged branch's cherry-picks vanish from a rewritten main while
// its ahead count stays 2: the stored "merged" must not survive.
func TestDriftCache_BaseRewrittenDropsEntries(t *testing.T) {
	dir := newRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(13, "in_progress", "rebase", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{13: {KindMergedOpen}})
	before := strings.Fields(gitOut(t, dir, "log", "--format=%H", "--grep=^main moves on$", "main"))
	gitRun(t, dir, "reset", "-q", "--hard", before[0])
	commitFile(t, dir, "z.txt", "z\n", "rewritten")
	var calls []string
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, &calls), map[int][]string{})
	if !hasCall(calls, "merge-base --is-ancestor ") || !hasCall(calls, "cherry ") {
		t.Fatalf("a rewritten base must be noticed and read in full: %q", calls)
	}
}

func TestDriftCache_NewSquashFoundWarm(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{})
	gitRun(t, dir, "merge", "-q", "--squash", "sq2")
	gitRun(t, dir, "commit", "-q", "-m", "squash sq2")
	var calls []string
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, &calls), map[int][]string{1: {KindMergedOpen}})
	// The branch's diff and fork are not read again: the stored patch id is
	// compared with the commits main gained.
	if slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "diff ") && !strings.Contains(c, "--quiet") }) ||
		slices.ContainsFunc(calls, func(c string) bool {
			return strings.HasPrefix(c, "merge-base ") && !strings.Contains(c, "--is-ancestor")
		}) {
		t.Fatalf("the squash must be found from the stored patch id: %q", calls)
	}
}

// A squash match that falls out of the newest 200 commits counts no more,
// exactly as without the cache.
func TestDriftCache_SquashWindowSameAsCold(t *testing.T) {
	dir := smallRepo(t)
	gitRun(t, dir, "merge", "-q", "--squash", "sq2")
	gitRun(t, dir, "commit", "-q", "-m", "squash sq2")
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}})
	emptyCommits(t, dir, squashWindow+1)
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{})
}

// 200 or more new commits at once: the window is read again.
func TestDriftCache_BigBaseJumpFullPath(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{})
	_, f := readCacheFile(t, cacheDir)
	fork := f.Refs["refs/heads/sq2"].Bases["refs/heads/main"].Fork
	emptyCommits(t, dir, squashWindow)
	gitRun(t, dir, "merge", "-q", "--squash", "sq2")
	gitRun(t, dir, "commit", "-q", "-m", "squash sq2")
	var calls []string
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, &calls), map[int][]string{1: {KindMergedOpen}})
	if fork == "" || !hasCall(calls, "rev-list --no-merges --max-count=200 "+fork+"..") {
		t.Fatalf("the squash window must be read again from the fork %q: %q", fork, calls)
	}
}

func TestDriftCache_RebaseMergeFoundWarm(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "rb", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{})
	gitRun(t, dir, "cherry-pick", "rb~1", "rb")
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}})
}

func TestDriftCache_MergeCommitFoundWarm(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "open", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{})
	gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge open", "open")
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}})
}

// A reflog that changed at the same tip — grown, or rewritten to the same
// size with another mtime — is read again.
func TestDriftCache_ReflogChangeRereads(t *testing.T) {
	dir := smallRepo(t)
	cutBranch(t, dir, "ffb", "ffb.txt")
	gitRun(t, dir, "merge", "-q", "--ff-only", "ffb")
	// Cut from a merged tip with no commit of their own: not merged.
	gitRun(t, dir, "branch", "x1", "ffb")
	gitRun(t, dir, "branch", "x2", "ffb")
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "x1", time.Hour), node(2, "in_progress", "x2", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{})
	var calls []string
	warmEqualsCold(t, dir, cacheDir, board, &calls)
	if hasCall(calls, "reflog ") {
		t.Fatalf("an unchanged reflog is not read again: %q", calls)
	}

	// x1: a commit recorded at the same tip grows the file (git logs no
	// update that leaves the ref where it was, so the line is appended).
	x1Log := filepath.Join(dir, ".git", "logs", "refs", "heads", "x1")
	lines, err := os.ReadFile(x1Log)
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(lines), "\t")
	f, err := os.OpenFile(x1Log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(head + "\tcommit: made here\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// x2: the same size, another subject, an mtime set by hand.
	logPath := filepath.Join(dir, ".git", "logs", "refs", "heads", "x2")
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	old := "branch: Created from ffb"
	if !bytes.Contains(b, []byte(old)) {
		t.Fatalf("reflog %q", b)
	}
	b = bytes.Replace(b, []byte(old), []byte("commit: "+strings.Repeat("x", len(old)-len("commit: "))), 1)
	st, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := st.ModTime().Add(-time.Hour)
	if err := os.Chtimes(logPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	calls = nil
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, &calls),
		map[int][]string{1: {KindMergedOpen}, 2: {KindMergedOpen}})
	if n := len(slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return !strings.HasPrefix(c, "reflog ") })); n != 2 {
		t.Fatalf("both reflogs must be read again: %q", calls)
	}
}

func TestDriftCache_DeletedBranchPruned(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "gone", time.Hour), node(2, "done", "open", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	if _, f := readCacheFile(t, cacheDir); f.Refs["refs/heads/gone"] == nil {
		t.Fatalf("no entry for gone: %+v", f.Refs)
	}
	gitRun(t, dir, "branch", "-q", "-D", "gone")
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil),
		map[int][]string{1: {KindBranchMissing}, 2: {KindDoneUnmerged}})
	_, f := readCacheFile(t, cacheDir)
	if f.Refs["refs/heads/gone"] != nil || f.Refs["refs/heads/open"] == nil {
		t.Fatalf("want gone pruned and open kept: %+v", f.Refs)
	}
}

// A hook's OpenOnly run does not ask about a closed target's branch, so its
// entry is kept and the next full run stays warm.
func TestDriftCache_OpenOnlyKeepsClosedEntries(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour), node(2, "done", "open", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	r := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow, CacheDir: cacheDir, OpenOnly: true})
	if len(r.Findings) != 0 || len(r.Notes) != 0 {
		t.Fatalf("OpenOnly run: %+v", r)
	}
	if _, f := readCacheFile(t, cacheDir); f.Refs["refs/heads/open"] == nil {
		t.Fatalf("the closed target's entry was dropped: %+v", f.Refs)
	}
	var calls []string
	warmEqualsCold(t, dir, cacheDir, board, &calls)
	if got := perBranch(t, dir, calls); len(got) != 0 {
		t.Fatalf("the full run after a hook run must stay warm: %q", got)
	}
}

func TestDriftCache_CaseFoldedBranchKept(t *testing.T) {
	dir := smallRepo(t)
	gitRun(t, dir, "checkout", "-q", "-b", "feature/x")
	commitFile(t, dir, "x.txt", "x\n", "x")
	gitRun(t, dir, "checkout", "-q", "main")
	if _, err := os.Stat(filepath.Join(dir, ".git", "refs", "heads", "Feature", "X")); err != nil {
		t.Skip("case-sensitive file system: git resolves refs by exact case")
	}
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "Feature/X", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindDoneUnmerged}})
	var calls []string
	warmEqualsCold(t, dir, cacheDir, board, &calls)
	// A ref only found in another case is resolved on its own every run, so
	// its ahead and behind are counted (rev-list --count): the key's check.
	if got := slices.DeleteFunc(perBranch(t, dir, calls), func(c string) bool { return strings.HasPrefix(c, "rev-list --count ") }); len(got) != 0 {
		t.Fatalf("the second run must be warm: %q", got)
	}
	if _, f := readCacheFile(t, cacheDir); f.Refs["refs/heads/Feature/X"] == nil {
		t.Fatalf("the entry did not survive: %+v", f.Refs)
	}
}

func TestDriftCache_CorruptFileIgnored(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "open", time.Hour), node(2, "in_progress", "sq2", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	path, _ := readCacheFile(t, cacheDir)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{[]byte("{not json"), good[:len(good)/2], []byte(`{"version":1,"refs":{"refs/heads/open":null}}`)} {
		if err := os.WriteFile(path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindDoneUnmerged}})
		if _, f := readCacheFile(t, cacheDir); f.Version != cacheVersion || f.Refs["refs/heads/open"] == nil {
			t.Fatalf("the file was not rewritten: %+v", f)
		}
	}
}

// A file of another version is discarded, even when its entries would match.
func TestDriftCache_VersionMismatchDiscards(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "open", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindDoneUnmerged}})
	path, f := readCacheFile(t, cacheDir)
	for _, b := range f.Refs["refs/heads/open"].Bases {
		b.Cherry = cherryMerged // a lie only the cache would tell
	}
	writeCacheFile(t, path, f)
	lied := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow, CacheDir: cacheDir})
	if len(lied.Findings) != 0 {
		t.Fatalf("the test's lie is not read from the cache: %v", kinds(lied))
	}
	f.Version = cacheVersion + 1
	writeCacheFile(t, path, f)
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindDoneUnmerged}})
	if _, f := readCacheFile(t, cacheDir); f.Version != cacheVersion {
		t.Fatalf("version %d", f.Version)
	}
}

func TestDriftCache_UnwritableDirStillReports(t *testing.T) {
	dir := smallRepo(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	board := []db.BoardNode{node(1, "done", "open", time.Hour), node(2, "in_progress", "gone", time.Hour)}
	r := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow, CacheDir: filepath.Join(blocker, "drift")})
	cold := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow})
	if !reflect.DeepEqual(r.Findings, cold.Findings) {
		t.Fatalf("findings %v, want %v", kinds(r), kinds(cold))
	}
	if len(r.Notes) != 1 || !strings.HasPrefix(r.Notes[0], "drift cache not saved: ") ||
		!strings.HasSuffix(r.Notes[0], "; every check runs in full") {
		t.Fatalf("notes %q", r.Notes)
	}
}

func TestDriftCache_WriteIsAtomic(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "open", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	path, _ := readCacheFile(t, cacheDir)
	// A writer killed mid-write leaves its temp file: ignored.
	stray := path + ".123.tmp"
	if err := os.WriteFile(stray, []byte(`{"version":1,"refs":{`), 0o600); err != nil {
		t.Fatal(err)
	}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A rename that fails leaves the old file as it was, and no new temp.
	prev := renameFile
	t.Cleanup(func() { renameFile = prev })
	renameFile = func(string, string) error { return errors.New("disk full") }
	commitFile(t, dir, "w.txt", "w\n", "main moves")
	r := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow, CacheDir: cacheDir})
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "disk full") {
		t.Fatalf("notes %q", r.Notes)
	}
	if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, old) {
		t.Fatalf("the old file changed (%v)", err)
	}
	temps, _ := filepath.Glob(filepath.Join(cacheDir, "*.tmp"))
	if len(temps) != 1 || temps[0] != stray {
		t.Fatalf("temp files %v", temps)
	}
}

// A deadline mid-walk stores the verdicts finished before it, never the cut
// one.
func TestDriftCache_DeadlineStoresFinishedOnly(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cherries := 0
	run := func(c context.Context, d string, in []byte, name string, args ...string) ([]byte, int, error) {
		if len(args) > 0 && args[0] == "cherry" {
			if cherries++; cherries == 2 {
				cancel()
				return nil, -1, context.Canceled
			}
		}
		return ExecRunner(c, d, in, name, args...)
	}
	board := []db.BoardNode{node(1, "in_progress", "open", time.Hour), node(2, "in_progress", "sq2", time.Hour)}
	r := Check(ctx, 1, board, Options{Folder: dir, Now: testNow, CacheDir: cacheDir, Run: run})
	if !r.Incomplete {
		t.Fatalf("want incomplete: %+v", r)
	}
	_, f := readCacheFile(t, cacheDir)
	if f.Refs["refs/heads/open"] == nil || f.Refs["refs/heads/sq2"] != nil {
		t.Fatalf("want open stored and sq2 not: %+v", f.Refs)
	}
	warmEqualsCold(t, dir, cacheDir, board, nil)
}

// Two runs that loaded the file before either wrote it: the file ends with
// both runs' entries.
func TestDriftCache_ConcurrentWritersMerge(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	ctx := context.Background()
	o := Options{Folder: dir, Now: testNow, Run: ExecRunner, CacheDir: cacheDir}
	g1, g2 := newGitState(ctx, o), newGitState(ctx, o)
	g1.wanted, g2.wanted = []string{"open"}, []string{"sq2"}
	g1.branchState(ctx, "open")
	g2.branchState(ctx, "sq2")
	if n1, n2 := g1.saveCache(), g2.saveCache(); n1 != "" || n2 != "" {
		t.Fatalf("notes %q %q", n1, n2)
	}
	_, f := readCacheFile(t, cacheDir)
	if f.Refs["refs/heads/open"] == nil || f.Refs["refs/heads/sq2"] == nil {
		t.Fatalf("want both runs' entries: %+v", f.Refs)
	}
}

// Files of the cache directory not written for 30 days go, and so do
// entries not used for 30 days.
func TestDriftCache_StaleFilesPruned(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	touch := func(name string, age time.Duration) string {
		p := filepath.Join(cacheDir, name)
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := testNow.Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}
	day := 24 * time.Hour
	oldFile, youngFile := touch("0000000000000000.json", 31*day), touch("1111111111111111.json", 29*day)
	oldTemp, other := touch("2222222222222222.json.9.tmp", 31*day), touch("notes.txt", 31*day)
	board := []db.BoardNode{node(1, "done", "open", time.Hour), node(2, "in_progress", "sq2", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	for p, kept := range map[string]bool{oldFile: false, youngFile: true, oldTemp: false, other: true} {
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) == kept {
			t.Fatalf("%s: kept=%v, want %v", filepath.Base(p), !kept, kept)
		}
	}
	files := slices.DeleteFunc(cacheFiles(t, cacheDir), func(p string) bool { return p == youngFile })
	if len(files) != 1 {
		t.Fatalf("cache files %v", files)
	}
	ourFile := files[0]
	b, err := os.ReadFile(ourFile)
	if err != nil {
		t.Fatal(err)
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	f.Refs["refs/heads/open"].LastUsed = testNow.Add(-31 * day)
	f.Refs["refs/heads/sq2"].LastUsed = testNow.Add(-29 * day)
	writeCacheFile(t, ourFile, f)
	// A run that reads neither branch keeps the 29-day entry only.
	Check(context.Background(), 1, []db.BoardNode{node(3, "in_progress", "fresh", time.Hour)},
		Options{Folder: dir, Now: testNow, CacheDir: cacheDir})
	b, err = os.ReadFile(ourFile)
	if err != nil {
		t.Fatal(err)
	}
	var got cacheFile
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Refs["refs/heads/open"] != nil || got.Refs["refs/heads/sq2"] == nil {
		t.Fatalf("want the 31-day entry dropped, the 29-day one kept: %+v", got.Refs)
	}
}

// Warm, with nothing moved, the check runs no per-branch git command: as
// many git processes for a board of 3 branches as for one of 30.
func TestDriftCache_WarmRunGitCalls(t *testing.T) {
	gitEnv(t)
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	commitFile(t, dir, "README.md", "hello\n", "init")
	var board []db.BoardNode
	for i := range 30 {
		name := fmt.Sprintf("b%02d", i)
		cutBranch(t, dir, name, name+".txt")
		if i%2 == 1 {
			gitRun(t, dir, "merge", "-q", "--ff-only", name) // merged: decided by the reflog
		}
		board = append(board, node(i+1, "in_progress", name, time.Hour))
	}
	warm := func(board []db.BoardNode) (cold, warm []string) {
		cacheDir := t.TempDir()
		warmEqualsCold(t, dir, cacheDir, board, &cold)
		warmEqualsCold(t, dir, cacheDir, board, &warm)
		return cold, warm
	}
	cold3, warm3 := warm(board[:3])
	cold30, warm30 := warm(board)
	if hasAheadBehind(t, dir) && len(warm3) != len(warm30) {
		t.Fatalf("warm runs: %d git calls for 3 branches, %d for 30:\n%q\n%q", len(warm3), len(warm30), warm3, warm30)
	}
	if got := perBranch(t, dir, warm30); len(got) != 0 {
		t.Fatalf("warm per-branch calls: %q", got)
	}
	t.Logf("git calls: 3 branches cold %d warm %d; 30 branches cold %d warm %d", len(cold3), len(warm3), len(cold30), len(warm30))

	// The drift fixture (newRepo, the git rules board), for the record.
	fixture := newRepo(t)
	fb, _ := gitRulesBoard()
	cacheDir := t.TempDir()
	var c, w []string
	warmEqualsCold(t, fixture, cacheDir, fb, &c)
	warmEqualsCold(t, fixture, cacheDir, fb, &w)
	t.Logf("drift fixture: cold %d git calls, warm %d: %q", len(c), len(w), w)
	if got := perBranch(t, fixture, w); len(got) != 0 {
		t.Fatalf("warm per-branch calls on the fixture: %q", got)
	}
}

// PROJ-07 with the cache on: the same read-only git subcommands (plus
// merge-base --is-ancestor), no object or ref written, and the only file
// written is the cache file inside CacheDir.
func TestProj07_ReadsNothingButGit_WithCache(t *testing.T) {
	dir := newRepo(t)
	cacheDir := t.TempDir()
	var names []string
	run := func(ctx context.Context, d string, in []byte, name string, args ...string) ([]byte, int, error) {
		names = append(names, name+" "+strings.Join(args, " "))
		return ExecRunner(ctx, d, in, name, args...)
	}
	board := []db.BoardNode{node(1, "in_progress", "squash", time.Hour), node(2, "done", "open", time.Hour),
		node(3, "in_progress", "rebase", time.Hour), node(4, "in_progress", "fresh", time.Hour),
		node(5, "in_progress", "nearsquash", time.Hour)}
	check := func() {
		before, refs, objects := snapshotFiles(t, dir), snapshotRefs(t, dir), countObjects(t, dir)
		Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow, Run: run, CacheDir: cacheDir})
		if after := snapshotFiles(t, dir); after != before {
			t.Fatalf("the check wrote into the repository:\n%s\n---\n%s", before, after)
		}
		if snapshotRefs(t, dir) != refs || countObjects(t, dir) != objects {
			t.Fatal("the check wrote refs or objects")
		}
	}
	check() // cold
	commitFile(t, dir, "w.txt", "w\n", "main moves")
	check() // warm, base moved: merge-base --is-ancestor
	readOnly := []string{"rev-parse", "symbolic-ref", "log", "rev-list", "merge-base", "diff", "patch-id", "cherry", "reflog", "for-each-ref"}
	ancestor := false
	for _, n := range names {
		f := strings.Fields(n)
		if f[0] != "git" || !slices.Contains(readOnly, f[1]) || (f[1] == "reflog" && f[2] != "show") ||
			(f[1] == "merge-base" && strings.HasPrefix(f[2], "-") && f[2] != "--is-ancestor") {
			t.Fatalf("the check runs only read-only git subcommands, ran %q", n)
		}
		ancestor = ancestor || (f[1] == "merge-base" && f[2] == "--is-ancestor")
	}
	if !ancestor {
		t.Fatalf("the warm run after a base move asks merge-base --is-ancestor: %q", names)
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatalf("the cache directory holds %v", entries)
	}
}

// snapshotFiles lists every file under dir with its size and mtime.
func snapshotFiles(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %d %d\n", p, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A filter driver the guard cannot blank, added after the cache was filled:
// with base unmoved, the stored squash answer is not used — the run says
// unknown with the guard's note, as a run without the cache does.
func TestDriftCache_FilterGuardSameAsCold(t *testing.T) {
	dir := smallRepo(t)
	gitRun(t, dir, "merge", "-q", "--squash", "sq2")
	gitRun(t, dir, "commit", "-q", "-m", "squash sq2")
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}})
	gitRun(t, dir, "config", "filter.a=b.clean", "cat")
	r := warmEqualsCold(t, dir, cacheDir, board, nil)
	mustKinds(t, r, map[int][]string{})
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "squash-merge checks skipped") }) {
		t.Fatalf("want the filter-guard note, got %q", r.Notes)
	}
	// Once the driver is gone, the stored answer stands again.
	gitRun(t, dir, "config", "--unset", "filter.a=b.clean")
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}})
}

// Two bench folders of one repository — its root and a subdirectory, with
// diff.relative, so their squash diffs differ — keep separate files and each
// gets its own answer warm.
func TestDriftCache_FilePerFolder(t *testing.T) {
	dir := smallRepo(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "sub/a.txt", "a\n", "sub")
	gitRun(t, dir, "merge", "-q", "--squash", "sq2")
	gitRun(t, dir, "commit", "-q", "-m", "squash sq2")
	gitRun(t, dir, "config", "diff.relative", "true")
	sub := filepath.Join(dir, "sub")
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour)}
	for range 2 {
		mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}})
		mustKinds(t, warmEqualsCold(t, sub, cacheDir, board, nil), map[int][]string{})
	}
	if files := cacheFiles(t, cacheDir); len(files) != 2 {
		t.Fatalf("want one file per folder, got %v", files)
	}
}

// A symbolic local branch's reflog may be its target's: never cached.
func TestDriftCache_SymbolicBranchReflogNotCached(t *testing.T) {
	dir := smallRepo(t)
	cutBranch(t, dir, "ffb", "ffb.txt")
	gitRun(t, dir, "merge", "-q", "--ff-only", "ffb")
	gitRun(t, dir, "symbolic-ref", "refs/heads/sym", "refs/heads/ffb")
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sym", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	var calls []string
	warmEqualsCold(t, dir, cacheDir, board, &calls)
	if !hasCall(calls, "reflog show --format=%H %gs refs/heads/sym") {
		t.Fatalf("a symbolic branch's reflog must be read every run: %q", calls)
	}
	if _, f := readCacheFile(t, cacheDir); f.Refs["refs/heads/sym"] != nil && f.Refs["refs/heads/sym"].Reflog != nil {
		t.Fatalf("stored a symbolic branch's reflog: %+v", f.Refs["refs/heads/sym"])
	}
}

// A run that loaded the file before another run pruned a ref, and never
// read that ref itself, does not bring the entry back.
func TestDriftCache_PrunedEntryNotResurrected(t *testing.T) {
	dir := smallRepo(t)
	cacheDir := t.TempDir()
	warmEqualsCold(t, dir, cacheDir, []db.BoardNode{node(1, "in_progress", "gone", time.Hour), node(2, "done", "open", time.Hour)}, nil)
	ctx := context.Background()
	o := Options{Folder: dir, Now: testNow, Run: ExecRunner, CacheDir: cacheDir}
	a, b := newGitState(ctx, o), newGitState(ctx, o)
	gitRun(t, dir, "branch", "-q", "-D", "gone")
	a.wanted, b.wanted = []string{"gone"}, []string{"open"}
	if tip := a.branchState(ctx, "gone"); tip.state != tipMissing {
		t.Fatalf("gone: %+v", tip)
	}
	if note := a.saveCache(); note != "" {
		t.Fatal(note)
	}
	b.branchState(ctx, "open")
	if note := b.saveCache(); note != "" {
		t.Fatal(note)
	}
	_, f := readCacheFile(t, cacheDir)
	if f.Refs["refs/heads/gone"] != nil || f.Refs["refs/heads/open"] == nil {
		t.Fatalf("want gone to stay pruned and open kept: %+v", f.Refs)
	}
}

// A symbolic branch written as a symlink (core.preferSymlinkRefs) or as
// "ref:" with no space is still symbolic: its reflog is never cached. (git
// resolves the symlink one but does not list it, so the check finds it
// missing: plainRef is asserted on it directly.)
func TestDriftCache_SymlinkAndTightSymbolicRefs(t *testing.T) {
	dir := smallRepo(t)
	cutBranch(t, dir, "ffb", "ffb.txt")
	gitRun(t, dir, "merge", "-q", "--ff-only", "ffb")
	heads := filepath.Join(dir, ".git", "refs", "heads")
	if err := os.Symlink("refs/heads/ffb", filepath.Join(heads, "slink")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(heads, "tight"), []byte("ref:refs/heads/ffb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(gitOut(t, dir, "rev-parse", "ffb"))
	for _, b := range []string{"slink", "tight"} {
		if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "refs/heads/"+b)); got != want {
			t.Fatalf("%s resolves to %s, want ffb's %s", b, got, want)
		}
	}
	c := &driftCache{commonDir: filepath.Join(dir, ".git")}
	for ref, plain := range map[string]bool{"refs/heads/slink": false, "refs/heads/tight": false,
		"refs/heads/ffb": true, "refs/heads/nowhere": true} {
		if c.plainRef(ref) != plain {
			t.Fatalf("plainRef(%s) = %v, want %v", ref, !plain, plain)
		}
	}
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "slink", time.Hour), node(2, "in_progress", "tight", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	var calls []string
	warmEqualsCold(t, dir, cacheDir, board, &calls)
	if !hasCall(calls, "reflog show --format=%H %gs refs/heads/tight") {
		t.Fatalf("tight's reflog must be read every run: %q", calls)
	}
	if _, f := readCacheFile(t, cacheDir); f.Refs["refs/heads/tight"] != nil && f.Refs["refs/heads/tight"].Reflog != nil {
		t.Fatalf("stored tight's reflog: %+v", f.Refs["refs/heads/tight"])
	}
}

// A content read refused mid-run (a filter driver appeared) after the
// probe passed: the next stored squash answer probes again and is unknown.
func TestDriftCache_RefusalMidRunProbesAgain(t *testing.T) {
	dir := smallRepo(t)
	gitRun(t, dir, "checkout", "-q", "-b", "sq3", "main~1")
	commitFile(t, dir, "q.txt", "q1\n", "q1")
	commitFile(t, dir, "q.txt", "q1\nq2\n", "q2")
	gitRun(t, dir, "checkout", "-q", "main")
	for _, b := range []string{"sq2", "sq3"} {
		gitRun(t, dir, "merge", "-q", "--squash", b)
		gitRun(t, dir, "commit", "-q", "-m", "squash "+b)
	}
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour), node(2, "in_progress", "open", time.Hour),
		node(3, "in_progress", "sq3", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}, 3: {KindMergedOpen}})
	gitRun(t, dir, "checkout", "-q", "open")
	commitFile(t, dir, "c2.txt", "c2\n", "c2") // open is read in full: a real diff
	gitRun(t, dir, "checkout", "-q", "main")
	refused, probes := false, 0
	run := func(ctx context.Context, d string, in []byte, name string, args ...string) ([]byte, int, error) {
		if name == "git" && len(args) > 0 && args[0] == "diff" {
			if slices.Contains(args, "--quiet") {
				probes++
			} else {
				refused = true
			}
			if refused {
				return nil, -1, fmt.Errorf("%w: a driver appeared", gitbin.ErrFilterGuard)
			}
		}
		return ExecRunner(ctx, d, in, name, args...)
	}
	r := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow, CacheDir: cacheDir, Run: run})
	mustKinds(t, r, map[int][]string{1: {KindMergedOpen}})
	if probes != 2 {
		t.Fatalf("want a probe before sq2 and again before sq3, got %d", probes)
	}
}

// The folder's identity resolves symlinks before "..": repo/link/.., with
// link → repo/sub/deeper, is repo/sub (where git runs), not repo.
func TestDriftCache_FolderIdentityResolvesLinksFirst(t *testing.T) {
	dir := smallRepo(t)
	deeper := filepath.Join(dir, "sub", "deeper")
	if err := os.MkdirAll(deeper, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(deeper, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	viaLink, err := folderIdentity(dir + "/link/..")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := folderIdentity(filepath.Join(dir, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if viaLink != sub {
		t.Fatalf("link/.. is %q, want %q", viaLink, sub)
	}
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "done", "open", time.Hour)}
	warmEqualsCold(t, dir+"/link/..", cacheDir, board, nil)
	warmEqualsCold(t, filepath.Join(dir, "sub"), cacheDir, board, nil)
	if files := cacheFiles(t, cacheDir); len(files) != 1 {
		t.Fatalf("repo/link/.. and repo/sub are one folder: %v", files)
	}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	if files := cacheFiles(t, cacheDir); len(files) != 2 {
		t.Fatalf("the repo root is another folder: %v", files)
	}
}

// A refusal in one folder of the run voids another folder's passed probe:
// two folder states of one repository (root and a subdirectory) share the
// run's refusal count.
func TestDriftCache_RefusalInOtherFolderProbesAgain(t *testing.T) {
	dir := smallRepo(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "sub/a.txt", "a\n", "sub")
	gitRun(t, dir, "checkout", "-q", "-b", "sq3", "main~1")
	commitFile(t, dir, "q.txt", "q1\n", "q1")
	commitFile(t, dir, "q.txt", "q1\nq2\n", "q2")
	gitRun(t, dir, "checkout", "-q", "main")
	for _, b := range []string{"sq2", "sq3"} {
		gitRun(t, dir, "merge", "-q", "--squash", b)
		gitRun(t, dir, "commit", "-q", "-m", "squash "+b)
	}
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "sq2", time.Hour), node(2, "in_progress", "sq3", time.Hour)}
	mustKinds(t, warmEqualsCold(t, dir, cacheDir, board, nil), map[int][]string{1: {KindMergedOpen}, 2: {KindMergedOpen}})

	refused, probesA := false, 0
	run := func(ctx context.Context, d string, in []byte, name string, args ...string) ([]byte, int, error) {
		if name == "git" && len(args) > 0 && args[0] == "diff" {
			if d == dir && slices.Contains(args, "--quiet") {
				probesA++
			}
			if refused {
				return nil, -1, fmt.Errorf("%w: a driver appeared", gitbin.ErrFilterGuard)
			}
		}
		return ExecRunner(ctx, d, in, name, args...)
	}
	ctx := context.Background()
	o := Options{Folder: dir, Now: testNow, Run: run, CacheDir: cacheDir, refusals: new(int)}
	a := newGitState(ctx, o)
	o.Folder = filepath.Join(dir, "sub")
	b := newGitState(ctx, o)
	if tip := a.branchState(ctx, "sq2"); tip.merge != merged {
		t.Fatalf("sq2 in A: %+v", tip)
	}
	refused = true
	if _, _, err := b.git(ctx, "diff", "--no-color", "main~1", "main"); !errors.Is(err, gitbin.ErrFilterGuard) {
		t.Fatalf("B's read: %v", err)
	}
	if tip := a.branchState(ctx, "sq3"); tip.merge != unknown || !tip.failed {
		t.Fatalf("sq3 in A after B's refusal: %+v", tip)
	}
	if probesA != 2 {
		t.Fatalf("want A to probe again after B's refusal, got %d probes", probesA)
	}
}

// A folder whose physical path cannot be resolved gets no cache (and the
// note): a lexical fallback could take link/.. for another folder.
func TestDriftCache_UnresolvedFolderNoCache(t *testing.T) {
	if _, err := folderIdentity(filepath.Join(t.TempDir(), "gone", "deeper")); err == nil {
		t.Fatal("a folder that does not resolve must be an error")
	}
	gitEnv(t)
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q", "-b", "main")
	commitFile(t, repo, "README.md", "hello\n", "init")
	common := filepath.Join(repo, ".git")
	g := &gitState{o: Options{Folder: filepath.Join(t.TempDir(), "gone"), CacheDir: t.TempDir(), refusals: new(int),
		Run: func(context.Context, string, []byte, string, ...string) ([]byte, int, error) {
			return []byte(common + "\n"), 0, nil
		}}}
	g.openCache(context.Background())
	if g.cache != nil || !strings.HasPrefix(g.cacheNote, "drift cache not saved: ") {
		t.Fatalf("cache %v note %q", g.cache, g.cacheNote)
	}
}

// A deadline that expires while the cache is being saved never voids the
// finished walk: the findings stay, nothing is marked incomplete.
func TestDriftCache_DeadlineDuringSaveKeepsFindings(t *testing.T) {
	dir := smallRepo(t)
	board := []db.BoardNode{node(1, "done", "open", time.Hour), node(2, "in_progress", "gone", time.Hour)}
	want := Check(context.Background(), 1, board, Options{Folder: dir, Now: testNow})
	if len(want.Findings) == 0 {
		t.Fatal("the fixture must carry a finding")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prev := renameFile
	t.Cleanup(func() { renameFile = prev })
	renameFile = func(a, b string) error { cancel(); return os.Rename(a, b) }
	r := Check(ctx, 1, board, Options{Folder: dir, Now: testNow, CacheDir: t.TempDir()})
	if ctx.Err() == nil {
		t.Fatal("the save path must have cancelled the run")
	}
	if r.Incomplete || !reflect.DeepEqual(r.Findings, want.Findings) {
		t.Fatalf("incomplete=%v findings %v, want %v", r.Incomplete, kinds(r), kinds(want))
	}
}

// A loose ref that turns into a FIFO between Lstat and open never blocks
// (the open is non-blocking, no wall-clock wait) and its reflog is not
// cached: the descriptor is no regular file, nor the one Lstat saw.
func TestDriftCache_RefTurnedFIFONotCached(t *testing.T) {
	dir := smallRepo(t)
	cutBranch(t, dir, "ffb", "ffb.txt")
	gitRun(t, dir, "merge", "-q", "--ff-only", "ffb")
	gitRun(t, dir, "branch", "x1", "ffb") // its verdict reads the reflog
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	prev := openRefFile
	t.Cleanup(func() { openRefFile = prev })
	opened := 0
	openRefFile = func(path string) (*os.File, error) {
		if strings.HasSuffix(path, filepath.Join(".git", "refs", "heads", "x1")) {
			opened++
			return prev(fifo) // the path now names a FIFO with no writer
		}
		return prev(path)
	}
	cacheDir := t.TempDir()
	board := []db.BoardNode{node(1, "in_progress", "x1", time.Hour)}
	warmEqualsCold(t, dir, cacheDir, board, nil)
	if opened == 0 {
		t.Fatal("the loose ref was never opened")
	}
	if _, f := readCacheFile(t, cacheDir); f.Refs["refs/heads/x1"] != nil && f.Refs["refs/heads/x1"].Reflog != nil {
		t.Fatalf("stored the reflog of a ref read through a FIFO: %+v", f.Refs["refs/heads/x1"])
	}

	// The path itself swapped for a FIFO after Lstat.
	common := t.TempDir()
	ref := filepath.Join(common, "refs", "heads", "swapped")
	if err := os.MkdirAll(filepath.Dir(ref), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ref, []byte("0123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	openRefFile = func(path string) (*os.File, error) {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			return nil, err
		}
		return prev(path)
	}
	if (&driftCache{commonDir: common}).plainRef("refs/heads/swapped") {
		t.Fatal("a ref swapped for a FIFO must not count as plain")
	}
}

// An old git that does not know --path-format echoes the option and a
// relative path with exit 0: the cache is off, with the note.
func TestDriftCache_OldGitCommonDirNoCache(t *testing.T) {
	gitEnv(t)
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q", "-b", "main")
	commitFile(t, repo, "README.md", "hello\n", "init")
	for _, out := range []string{"--path-format=absolute\n.git\n", ".git\n", "\n",
		filepath.Join(repo, "nowhere") + "\n"} {
		g := &gitState{o: Options{Folder: repo, CacheDir: t.TempDir(), refusals: new(int),
			Run: func(context.Context, string, []byte, string, ...string) ([]byte, int, error) {
				return []byte(out), 0, nil
			}}}
		g.openCache(context.Background())
		if g.cache != nil || !strings.HasPrefix(g.cacheNote, "drift cache not saved: ") {
			t.Fatalf("%q: cache %v note %q", out, g.cache, g.cacheNote)
		}
	}
}
