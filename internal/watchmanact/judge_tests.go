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

// currentRuns are the runs that speak for the code as it is: in one of
// roots, with no edit of that checkout seen since the run began and nothing
// unread after it. A commit alone changes no file and ages no run.
func currentRuns(ev sessionfeed.TestEvidence, roots []string) []sessionfeed.TestRun {
	known := map[string]string{}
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
		known[path] = best
		return best
	}
	edited := map[string]time.Time{}
	for _, e := range ev.Edits {
		if root := rootOf(e.Path); e.At.After(edited[root]) {
			edited[root] = e.At
		}
	}
	var out []sessionfeed.TestRun
	for _, run := range ev.Runs {
		if root := rootOf(run.Dir); root != "" && !edited[root].After(run.At) && !ev.Unread.After(run.At) {
			out = append(out, run)
		}
	}
	return out
}

// shownRuns is what the model sees of runs: the newest that fit.
func shownRuns(runs []sessionfeed.TestRun) []judgeTest {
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

var (
	passMarkRe = regexp.MustCompile(`^(?:--- PASS: |[✓✔])`)
	failMarkRe = regexp.MustCompile(`^(?:--- (?:FAIL|SKIP): |[✕✗✘×❌↓○])`)
	// passed, as the first word of a line or the last before a timing.
	passedRe  = regexp.MustCompile(`(?i)^passed\s|\bpassed\b(?:\s+(?:after|at|in|on)\b.*|\s*[(\[].*|[\s.]*)$`)
	failedRe  = regexp.MustCompile(`(?i)\b(?:fail(?:ed|ures?|ing|s)?|not|never|skip(?:ped)?|errors?|panic(?:ked)?)\b`)
	logLineRe = regexp.MustCompile(`^\S+\.\w+:\d+: `) // a test's own log
	okLineRe  = regexp.MustCompile(`^ok\s+(\S+)\s`)
	// statusWords stand in any test output and name no test.
	statusWords = map[string]bool{"ok": true, "pass": true, "passed": true, "fail": true, "failed": true, "run": true,
		"skip": true, "skipped": true, "test": true, "tests": true, "testing": true, "suite": true}
)

// testEvidence reports whether a run names the test (or package) in its
// output; with met, the last run that names it must say it passed, and
// nowhere that it did not. A line that stands in the command itself is not
// the runner's and says nothing.
func testEvidence(runs []sessionfeed.TestRun, name string, met bool) bool {
	if len(name) < 3 || statusWords[strings.ToLower(name)] || strings.Contains(name, "\n") {
		return false
	}
	for _, run := range slices.Backward(runs) {
		named, passed, failed := false, false, false
		for line := range strings.Lines(run.Output) {
			line = strings.TrimSpace(line)
			rest, ok := cutName(line, name)
			if !ok || strings.Contains(run.Command, line) {
				continue
			}
			named = true
			switch {
			case passMarkRe.MatchString(line):
				passed = true
			case failMarkRe.MatchString(line):
				failed = true
			case logLineRe.MatchString(line):
			case okLineRe.MatchString(line):
				pkg := okLineRe.FindStringSubmatch(line)[1]
				passed = passed || (pkg == name || strings.HasSuffix(pkg, "/"+name)) && !strings.Contains(line, "[no tests to run]")
			case failedRe.MatchString(rest):
				failed = true
			case passedRe.MatchString(rest):
				passed = true
			}
		}
		if named {
			return !met || passed && !failed
		}
	}
	return false
}

// cutName takes name, as a whole, out of line. "TestA/b" and "TestA-b" are
// other names than "TestA".
func cutName(line, name string) (rest string, ok bool) {
	word := func(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }
	for from := 0; ; {
		i := strings.Index(line[from:], name)
		if i < 0 {
			return "", false
		}
		start, end := from+i, from+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(line[:start])
		after, _ := utf8.DecodeRuneInString(line[end:])
		if !word(before) && !word(after) && after != '/' && after != '-' {
			return line[:start] + line[end:], true
		}
		from = end
	}
}
