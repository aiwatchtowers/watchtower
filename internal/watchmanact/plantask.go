package watchmanact

import (
	"regexp"
	"strings"

	"watchtower/internal/plantask"
)

// A leaf made from a plan names its plan file and task in its intent
// ("<path> — Task <n>"); the relevance check reads that task's text and the
// paths its **Files** block names (spec 2026-12-01-watchman-autofinish §3).

// planRef reads the plan file and the task number an intent names.
func planRef(intent string) (path string, task int, ok bool) { return plantask.Ref(intent) }

// planTaskBlock is the text of task in planText; "" when the plan has none.
func planTaskBlock(planText string, task int) string { return plantask.Block(planText, task) }

// planTaskPaths are the backticked paths of task's **Files** block in
// planText: the "**Files:**" line itself, with or without a verb ("**Files:**
// Create `a`, `b`." or "**Files:** create `a`; `b`"), and every bullet under
// it ("- Create:", "- modify:", "- Test:", any other) up to a line that is
// not a bullet or a checklist step ("- [ ]"); ":line" suffixes stripped, in
// order, without duplicates.
func planTaskPaths(planText string, task int) []string {
	block := planTaskBlock(planText, task)
	if block == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(line string) {
		for _, p := range backtickedPaths(line) {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	inFiles := false
	for _, raw := range strings.Split(block, "\n") {
		l := strings.TrimSpace(raw)
		if len(l) >= len(filesMark) && strings.EqualFold(l[:len(filesMark)], filesMark) {
			inFiles = true
			add(l[len(filesMark):])
			continue
		}
		if !inFiles || l == "" {
			continue
		}
		item, ok := strings.CutPrefix(l, "- ")
		if !ok || strings.HasPrefix(item, "[ ]") || strings.HasPrefix(strings.ToLower(item), "[x]") {
			inFiles = false // the block ended
			continue
		}
		add(item)
	}
	return out
}

const filesMark = "**Files:**"

// rootFiles are the file names a plan may name bare that live at the
// repository root; any other bare name (`relevance_test.go`, `defaults.go`)
// is relative to a directory the line names elsewhere, so it is not a
// pathspec of its own.
var rootFiles = map[string]bool{
	"Makefile": true, "Dockerfile": true, "LICENSE": true, "go.mod": true, "go.sum": true, "Package.swift": true,
	"package.json": true, "README.md": true, "CLAUDE.md": true, "AGENTS.md": true, ".gitignore": true,
}

var (
	pathChars  = regexp.MustCompile(`^[A-Za-z0-9_./@+-]+$`)
	lineSuffix = regexp.MustCompile(`:[0-9][0-9,-]*$`)
	backticked = regexp.MustCompile("`([^`]+)`")
)

// backtickedPaths are the path tokens between backticks in s: a relative
// path with a slash (no "..", no leading "-" or "/"), a path the plan wrote
// as "./<name>" (a root file it means explicitly), or a known root file.
// An identifier (`WatchmanItem`, `j.fail`, `watchman.relevance`) or a bare
// file name is not one.
func backtickedPaths(s string) []string {
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(s, -1) {
		p := lineSuffix.ReplaceAllString(strings.TrimSpace(m[1]), "")
		p, explicit := strings.CutPrefix(p, "./")
		if p == "" || !pathChars.MatchString(p) || strings.HasPrefix(p, "-") || strings.HasPrefix(p, "/") ||
			strings.Contains(p, "..") || (!explicit && !strings.Contains(p, "/") && !rootFiles[p]) {
			continue
		}
		out = append(out, p)
	}
	return out
}
