// Package plantask reads an implementation plan: the file and task a board
// target names in its intent, a task's text, and the plan's tasks with what
// each depends on. It reads files only, inside a root the caller names.
package plantask

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// maxPlanBytes is how much of a plan file Read returns.
const maxPlanBytes = 512 << 10

const (
	// maxDependsRange bounds a "Tasks 1–9" range; a longer one is not a list
	// of real tasks and names nothing.
	maxDependsRange = 200
	// maxTaskNumber is the largest task a "Depends on:" line can name.
	maxTaskNumber = 1_000_000
)

// ErrNotRegular refuses a plan path that is not a regular file.
var ErrNotRegular = errors.New("the plan is not a regular file")

// Task is one "### Task N: Title" of a plan. DependsOn is what its
// "Depends on:" line names, nil when it names no task or is missing; All, that
// the line says "all", and then the tasks share one list, so do not write to
// it. Unread is the text of a line that says something, but not "none", and
// from which no task was read.
type Task struct {
	N         int
	Title     string
	DependsOn []int
	All       bool
	Unread    string
}

var (
	// refRe matches "<path>.md — Task <n>" (an em dash, an en dash or a
	// hyphen; the path may be backticked).
	refRe  = regexp.MustCompile("`?([^\\s`]+\\.md)`?\\s*(?:—|–|-)\\s*Task\\s+(\\d+)")
	headRe = regexp.MustCompile(`^### Task (\d+):\s*(.*)$`)
	// dependsRe matches a line that opens with "Depends on:" (a bullet and
	// bold markers allowed), or holds it in bold after other fields; the same
	// words quoted in backticks are a sample.
	dependsRe = regexp.MustCompile("(?:^(?:- )?\\**|[^`]\\*\\*)Depends on:\\**\\s*(.*)$")

	depTaskRe = regexp.MustCompile(`^(Tasks?)\s+(\d+)\b(?:\s*[–—-]\s*(?:Task\s+)?(\d+)\b)?`)
	depMoreRe = regexp.MustCompile(`^(\d+)\b(?:\s*[–—-]\s*(\d+)\b)?`)
	// depAllRe matches a line that opens with "all", "all tasks", "all above"
	// or "all previous tasks" and names nothing more.
	depAllRe = regexp.MustCompile(`(?i)^all(?:\s+(?:previous|above))?(?:\s+tasks)?(?:\s+above)?\s*(?:[.;*]|$)`)
	// depNoneRe matches a line that says there is no such task and ends there or
	// goes on after a mark ("none. Task 19 waits for it", "none (first)"), or
	// says nothing. "No deploy until Task 3 is done" is no such line.
	depNoneRe = regexp.MustCompile(`(?i)^(?:none|nothing(?:\s+new)?|n/a|no(?:\s+(?:other|further|earlier|previous))?(?:\s+(?:tasks?|dependenc(?:y|ies)))?)` +
		`\s*(?:[.,;:(*·—–|]|-\s|$)|^[^\pL\pN]*$`)
	depSplitRe = regexp.MustCompile(`^\s*(?:\([^)]*\)\s*)?(?:,\s*and\b|,|and\b)\s*`)
)

// Ref reads the plan file and the task number a target's intent names
// ("<path>.md — Task <n>").
func Ref(intent string) (path string, task int, ok bool) {
	m := refRe.FindStringSubmatch(intent)
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return m[1], n, true
}

// Block is the text of "### Task <n>:" in planText, up to the next heading
// of the same or a higher level or a "---" rule; "" when the plan has no
// such task.
func Block(planText string, task int) string {
	head := "### Task " + strconv.Itoa(task) + ":"
	lines := strings.Split(planText, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), head) })
	if start < 0 {
		return ""
	}
	end := len(lines)
	if i := slices.IndexFunc(lines[start+1:], endsBlock); i >= 0 {
		end = start + 1 + i
	}
	return strings.TrimSpace(strings.Join(lines[start:end], "\n"))
}

// endsBlock reports whether line closes the task block above it.
func endsBlock(line string) bool {
	l := strings.TrimSpace(line)
	return l == "---" || strings.HasPrefix(l, "### ") || strings.HasPrefix(l, "## ") || strings.HasPrefix(l, "# ")
}

// Tasks is every task of planText in file order; of two with one number the
// first counts, as in Block. A task depends on what the first "Depends on:"
// line of its block names; "all" is every task of the plan with a lower number.
func Tasks(planText string) []Task {
	var out []Task
	seen := map[int]bool{}
	inTask := false // in a task's block, its "Depends on:" not read yet
	for _, raw := range strings.Split(planText, "\n") {
		l := strings.TrimSpace(raw)
		if endsBlock(l) {
			inTask = false
			m := headRe.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			n, err := strconv.Atoi(m[1])
			if err != nil || n <= 0 || seen[n] {
				continue
			}
			seen[n], inTask = true, true
			out = append(out, Task{N: n, Title: strings.TrimSpace(m[2])})
			continue
		}
		if !inTask {
			continue
		}
		if m := dependsRe.FindStringSubmatch(l); m != nil {
			t := &out[len(out)-1]
			var read bool
			t.DependsOn, read = dependsOn(m[1], t.N)
			t.All = depAllRe.MatchString(m[1])
			if !read && !t.All && !depNoneRe.MatchString(m[1]) {
				t.Unread = m[1]
			}
			inTask = false
		}
	}
	numbers := make([]int, 0, len(out))
	for _, t := range out {
		numbers = append(numbers, t.N)
	}
	slices.Sort(numbers)
	for i := range out {
		if !out[i].All {
			continue
		}
		if lower, _ := slices.BinarySearch(numbers, out[i].N); lower > 0 {
			out[i].DependsOn = numbers[:lower:lower]
		}
	}
	return out
}

// dependsOn reads the list s opens with: "Task 3, Task 5", "Tasks 1, 2 and
// 4", "Tasks 1–3", a remark in parentheses after a task skipped. It stops at
// the first other text, so "none" and prose name nothing. self is left out;
// read says that a task was named at all.
func dependsOn(s string, self int) (out []int, read bool) {
	seen := map[int]bool{self: true}
	plural := false // after "Tasks", a bare number is a task too
	for {
		var from, to string
		if m := depTaskRe.FindStringSubmatch(s); m != nil {
			plural, from, to, s = m[1] == "Tasks", m[2], m[3], s[len(m[0]):]
		} else if m := depMoreRe.FindStringSubmatch(s); plural && m != nil {
			from, to, s = m[1], m[2], s[len(m[0]):]
		} else {
			return out, read
		}
		lo, err := strconv.Atoi(from)
		if err != nil || lo > maxTaskNumber {
			return out, read
		}
		hi := lo
		if to != "" {
			if hi, err = strconv.Atoi(to); err != nil || hi > maxTaskNumber || hi-lo > maxDependsRange {
				return out, read
			}
		}
		for n := lo; n <= hi; n++ {
			read = read || n > 0
			if n > 0 && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		sep := depSplitRe.FindString(s)
		if sep == "" {
			return out, read
		}
		s = s[len(sep):]
	}
}

// Read reads the plan file rel inside root: opened through an os.Root (no
// "..", absolute path or symlink leaves it), a regular file only — checked
// before a non-blocking open and again on the open file —, at most 512 KB.
func Read(root, rel string) (string, error) { return ReadLimit(root, rel, maxPlanBytes) }

// ReadLimit is Read with the caller's own limit in bytes.
func ReadLimit(root, rel string, limit int64) (string, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	name := filepath.FromSlash(rel)
	// The type is checked before the open, and the open never blocks: a FIFO
	// (or a device) named as the plan would hold the caller on open.
	if st, err := dir.Stat(name); err != nil {
		return "", err
	} else if !st.Mode().IsRegular() {
		return "", ErrNotRegular
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", ErrNotRegular // swapped after the check
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	return string(b), err
}
