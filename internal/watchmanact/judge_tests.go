package watchmanact

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
)

// Which test runs count for a goal, and what one says about a test.

const (
	judgeTestsMax   = 30000 // of all the runs the model sees
	judgeOutputMax  = 10000 // of one run's output, its end
	judgeCommandMax = 4000
)

// checkouts are the roots a run may count in: the repositories of the goal's
// folders with all their worktrees, and the checkouts its sessions were
// started in, also when those are gone.
func (r *judgeRun) checkouts(ctx context.Context, dirs []string, sessions []db.WatchmanGoalSession) []string {
	var roots []string
	add := func(dir string) {
		if dir = realPath(dir); !slices.Contains(roots, dir) {
			roots = append(roots, dir)
		}
	}
	seen := map[string]bool{}
	top := func(dir string) {
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		if _, err := os.Stat(dir); err == nil {
			if out, err := r.Read(ctx, dir, "git", "rev-parse", "--show-toplevel"); err == nil {
				dir = strings.TrimRight(string(out), "\n")
			}
		}
		add(dir)
	}
	for _, dir := range dirs {
		top(dir)
		if out, err := r.Read(ctx, dir, "git", "worktree", "list", "--porcelain", "-z"); err == nil {
			for _, field := range strings.Split(string(out), "\x00") {
				if path, ok := strings.CutPrefix(field, "worktree "); ok {
					add(path)
				}
			}
		}
	}
	for _, s := range sessions {
		top(s.FolderPath)
	}
	return roots
}

// realPath is path with the symlinks of its existing part resolved: a
// worktree that is gone still compares equal.
func realPath(path string) string {
	path = filepath.Clean(path)
	for head, rest := path, ""; ; {
		if resolved, err := filepath.EvalSymlinks(head); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(head)
		if parent == head {
			return path
		}
		head, rest = parent, filepath.Join(filepath.Base(head), rest)
	}
}

// currentRun is a run that counts, and the checkout it ran in.
type currentRun struct {
	sessionfeed.TestRun
	root string
}

// scratchDirs are the folders of a checkout that hold no code of it: notes,
// settings of tools, worktrees.
var scratchDirs = []string{".superpowers", ".claude", ".worktrees", ".git", ".idea", ".vscode"}

// currentRuns are the runs that speak for the code as it is: in one of
// roots, with no edit of that checkout seen since the run began and nothing
// unread after it. A commit alone changes no file and ages no run.
func currentRuns(ev sessionfeed.TestEvidence, roots []string) []currentRun {
	known := map[string]string{}
	// rootOf is the checkout a file belongs to; none for one in a
	// scratch folder of it (a worktree that is gone included).
	rootOf := func(path string) string {
		if path == "" {
			return ""
		}
		best, ok := known[path]
		if ok {
			return best
		}
		full := realPath(path)
		for _, root := range roots { // the innermost: a worktree may lie in its repository
			if len(root) > len(best) && (full == root || strings.HasPrefix(full, strings.TrimSuffix(root, "/")+"/")) {
				best = root
			}
		}
		rel, _ := filepath.Rel(best, full)
		if top, _, ok := strings.Cut(rel, "/"); ok && slices.Contains(scratchDirs, top) {
			best = ""
		}
		known[path] = best
		return best
	}
	edited := map[string]time.Time{}
	for _, e := range ev.Edits {
		if root := rootOf(e.Path); e.At.After(edited[root]) {
			edited[root] = e.At
		}
	}
	var out []currentRun
	for _, run := range ev.Runs {
		if run.Dir == "" {
			continue
		}
		if root := rootOf(filepath.Join(run.Dir, "x")); root != "" && !edited[root].After(run.At) && !ev.Unread.After(run.At) {
			out = append(out, currentRun{run, root})
		}
	}
	return out
}

// shownRuns is what the model sees of runs: the newest that fit.
func shownRuns(runs []currentRun) []judgeTest {
	out := []judgeTest{}
	left := judgeTestsMax
	for _, run := range slices.Backward(runs) {
		t := judgeTest{At: judgeStamp(run.At), Dir: run.Dir, Command: watchman.Clip(run.Command, judgeCommandMax)}
		if left -= len(t.Command); left <= 0 {
			break
		}
		if t.Output = tail(run.Output, min(left, judgeOutputMax)); t.Output == "" && run.Output != "" {
			break
		}
		left -= len(t.Output)
		out = append(out, t)
	}
	slices.Reverse(out)
	return out
}

// tail is the last limit bytes of s, from the start of a line.
func tail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	s = s[len(s)-limit:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// A status is read only where a runner puts it: at the head of the line, or
// right behind the name.
var (
	passMarkRe = regexp.MustCompile(`^(?:--- PASS: |[✓✔])`)
	failMarkRe = regexp.MustCompile(`^(?:--- (?:FAIL|SKIP): |[✕✗✘×❌↓○])`)
	headRe     = regexp.MustCompile(`^(?:\[gw\d+\] )?(?:\[ *\d+%\] )?(PASSED|FAILED|FAIL|ERROR|SKIPPED|XFAIL|XPASS)\s+(.*)$`)
	// behind the name: a parameter id, the end of a quoted name, the status,
	// the device, a timing or a reason.
	tailRe    = regexp.MustCompile(`^(?:\[.*\])?(?:\(\))?(?:\]?'|:)?\s+(PASSED|FAILED|ERROR|SKIPPED|XFAIL|XPASS|passed|failed|skipped|started)(?: on '.*')?[\s.]*(?:[(\[].*|(?:after|at|in) .*)?$`)
	logLineRe = regexp.MustCompile(`^\S+\.\w+:\d+: `) // a test's own log
	okLineRe  = regexp.MustCompile(`^ok\s+(\S+)\s`)
	// statusWords stand in any test output and name no test.
	statusWords = map[string]bool{"ok": true, "pass": true, "passed": true, "fail": true, "failed": true, "run": true,
		"skip": true, "skipped": true, "test": true, "tests": true, "testing": true, "suite": true}
)

// testEvidence reports whether a run names the test (or package) in its
// output; with met, the last run with a status for it must say it passed, and
// nowhere that it did not. No later run of that checkout may leave it in doubt:
// name the test without a status, or end badly. A line that stands in the
// command itself is not the runner's and says nothing.
func testEvidence(runs []currentRun, name string, met bool) bool {
	if len(name) < 3 || statusWords[strings.ToLower(name)] || strings.Contains(name, "\n") {
		return false
	}
	doubt := map[string]bool{} // by checkout
	for _, run := range slices.Backward(runs) {
		seen, passed, failed, unclear := false, false, false, run.Failed
		for line := range strings.Lines(run.Output) {
			line = strings.TrimSpace(line)
			behind := behindName(line, name)
			if len(behind) == 0 || strings.Contains(run.Command, line) {
				continue
			}
			if !met {
				return true
			}
			switch testStatus(line, name, behind) {
			case "":
				unclear = true
				continue
			case "none":
				continue
			case "passed":
				passed = true
			case "started": // again: the result before it is not the last
				passed = false
			default:
				failed = true
			}
			seen = true
		}
		if seen {
			return passed && !failed && !doubt[run.root]
		}
		doubt[run.root] = doubt[run.root] || unclear
	}
	return false
}

// testStatus is what line says of name: passed, started, another word for
// any other result, none when its package had nothing to run, "" when it
// names it and no more.
func testStatus(line, name string, behind []string) string {
	switch {
	case passMarkRe.MatchString(line):
		return "passed"
	case failMarkRe.MatchString(line):
		return "failed"
	case strings.HasPrefix(line, "=== RUN "):
		return "started"
	case logLineRe.MatchString(line):
		return ""
	}
	if m := okLineRe.FindStringSubmatch(line); m != nil {
		if strings.Contains(line, "[no tests to run]") {
			return "none"
		}
		if m[1] == name || strings.HasSuffix(m[1], "/"+name) {
			return "passed"
		}
		return ""
	}
	if m := headRe.FindStringSubmatch(line); m != nil {
		if subject, _, _ := strings.Cut(m[2], " - "); len(behindName(subject, name)) > 0 { // a reason may follow
			return strings.ToLower(m[1])
		}
		return ""
	}
	for _, rest := range behind {
		if m := tailRe.FindStringSubmatch(rest); m != nil {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

var (
	// nodeRe matches a pytest node id: the file, the names, a parameter id.
	nodeRe = regexp.MustCompile(`([^\s:]+\.\w+::)[\w:]+(\[.*?\](?:\s|$))?`)
	// extRe matches what makes the name before it a source file's.
	extRe = regexp.MustCompile(`^(?:\.\w+)*\.(?:py|[cm]?[jt]sx?|go|swift|rs|rb|php|java|kt|cs)\b`)
)

// behindName is what follows name in line, for each place it stands as a
// whole. "TestA/b" and "TestA-b" are other names than "TestA". In a pytest
// node id a plain name is none of the file's and none of the parameters', and
// nowhere is it a source file's name without the extension.
func behindName(line, name string) []string {
	word := func(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }
	var nodes [][]int
	plain := !strings.Contains(name, "::") && !strings.Contains(name, "/")
	if plain {
		nodes = nodeRe.FindAllStringSubmatchIndex(line, -1)
	}
	beside := func(at int) bool {
		return slices.ContainsFunc(nodes, func(n []int) bool { return at >= n[2] && at < n[3] || at >= n[4] && at < n[5] })
	}
	var out []string
	for from := 0; ; {
		i := strings.Index(line[from:], name)
		if i < 0 {
			return out
		}
		start, end := from+i, from+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(line[:start])
		after, _ := utf8.DecodeRuneInString(line[end:])
		if !word(before) && !word(after) && after != '/' && after != '-' && !beside(start) && !(plain && extRe.MatchString(line[end:])) {
			out = append(out, line[end:])
		}
		from = end
	}
}
