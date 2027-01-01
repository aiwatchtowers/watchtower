package docscheck

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Links: a relative link or #anchor must lead somewhere.

var linkRes = []*regexp.Regexp{
	regexp.MustCompile(`\]\(\s*(?:<([^>]+)>|([^)\s]+))`),
	regexp.MustCompile(`^ {0,3}\[[^\]^][^\]]*\]:\s+(?:<([^>]+)>|(\S+))`),
	regexp.MustCompile(`<(?:a|img|source)\b[^>]*?\b(?:href|src|srcset)=(?:"([^"]+)"|'([^']+)')`),
}

var schemeRe = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:|//)`)

func linkedDoc(f string) bool {
	return path.Ext(f) == ".md" && (under(f, "docs", ".claude/skills", ".claude/agents") ||
		slices.Contains([]string{"CLAUDE.md", "README.md", "CONTRIBUTING.md"}, f))
}

// history says whether a document is dated and kept as written. Its links into
// the code were true on its day, and the code moved on.
func history(f string) bool { return under(f, "docs/superpowers", "docs/research", "docs/incidents") }

func leavesDocs(file, target string) bool {
	return !strings.HasPrefix(target, "#") && !under(path.Join(path.Dir(file), target), "docs")
}

// Links checks the relative links of the documents.
func (r *Repo) Links() ([]Finding, error) {
	var errs []error
	found, err := r.each("links", linkedDoc, func(file, text string) []Finding {
		var out []Finding
		for i, line := range parseMarkdown(text).prose {
			for _, re := range linkRes {
				for _, m := range re.FindAllStringSubmatch(line, -1) {
					target := m[1] + m[2]
					if schemeRe.MatchString(target) || history(file) && leavesDocs(file, target) {
						continue
					}
					msg, err := r.resolveLink(file, target)
					if err != nil {
						errs = append(errs, err)
					}
					if msg != "" {
						out = append(out, Finding{file, i + 1, target, msg})
					}
				}
			}
		}
		return out
	})
	return found, joinErrs(err, errs)
}

// resolveLink says what is wrong with a relative link, or "".
func (r *Repo) resolveLink(file, target string) (string, error) {
	rel, fragment, _ := strings.Cut(target, "#")
	rel, _, _ = strings.Cut(rel, "?")
	if u, err := url.PathUnescape(rel); err == nil {
		rel = u
	}
	dest := file
	switch {
	case strings.HasPrefix(rel, "/"):
		dest = path.Clean(rel[1:])
	case rel != "":
		dest = path.Join(path.Dir(file), rel)
	}
	if !r.exists(dest) {
		return fmt.Sprintf("link %q leads to %s, which does not exist", target, dest), nil
	}
	if fragment == "" || path.Ext(dest) != ".md" {
		return "", nil
	}
	if r.pages[dest] == nil {
		text, err := r.read(dest)
		if err != nil {
			return "", err
		}
		r.pages[dest] = anchors(text)
	}
	if u, err := url.PathUnescape(fragment); err == nil {
		fragment = u
	}
	if !r.pages[dest][fragment] {
		return fmt.Sprintf("link %q: %s has no heading or id for #%s", target, dest, fragment), nil
	}
	return "", nil
}

// Paths: a repo path in backticks must exist.

var pathRoots = []string{
	"cmd", "internal", "WatchtowerDesktop", "WatchtowerKit", "WatchtowerMobile", "WatchtowerInterface",
	"WatchtowerChat", "WatchtowerChatText", "scripts", "docs", ".claude", "streamdeck",
}

var livingFiles = []string{
	"docs/modules.md", "docs/development.md", "docs/README.md", "docs/review/review-rules.md", "CLAUDE.md",
}

func livingDoc(f string) bool {
	return path.Ext(f) == ".md" && (under(f, "docs/features", "docs/inventory", "docs/security") || slices.Contains(livingFiles, f))
}

// Paths checks the repo paths the living documents name in backticks.
func (r *Repo) Paths() ([]Finding, error) {
	return r.each("paths", livingDoc, func(file, text string) []Finding {
		var out []Finding
		limit := changelogLine(file, text)
		for _, code := range parseMarkdown(text).code {
			if code.line > limit {
				break
			}
			for i, line := range strings.Split(code.text, "\n") {
				for _, word := range strings.Fields(line) {
					if p := repoPath(word); p != "" && !r.pathExists(p) {
						out = append(out, Finding{file, code.line + i, p, fmt.Sprintf("path `%s` does not exist", p)})
					}
				}
			}
		}
		return out
	})
}

// changelogLine is where a contract's changelog starts: history, which names
// what is gone. It is the last section; other documents have none.
func changelogLine(file, text string) int {
	lines := strings.Split(text, "\n")
	if under(file, "docs/inventory") {
		if i := slices.Index(lines, "## Changelog"); i >= 0 {
			return i
		}
	}
	return len(lines)
}

// Folders that builds and runs write; Git does not track them.
var outputDirs = []string{"build", ".build", "DerivedData", "dist", "node_modules"}

// repoPath returns the path a word of inline code names, cut down to the part
// that can be checked, or "" when it names none. Of a pattern or an example
// (`internal/<pkg>/x.go`, `docs/**`) that is the folder before the first
// unknown part.
func repoPath(word string) string {
	word = strings.TrimLeft(word, `"'([`)
	word = strings.TrimPrefix(word, "./")
	root, _, ok := strings.Cut(word, "/")
	if !ok || !slices.Contains(pathRoots, root) {
		return ""
	}
	if i := strings.IndexAny(word, "<>*?{}[]$%|\\…"); i >= 0 {
		word = word[:strings.LastIndex(word[:i], "/")+1]
	}
	if i := strings.Index(word, "..."); i >= 0 {
		word = word[:strings.LastIndex(word[:i], "/")+1]
	}
	// path:line, path::Test, path#anchor, a list of paths, a closing quote.
	if i := strings.IndexAny(word, ":#,;\"')="); i >= 0 {
		word = word[:i]
	}
	word = strings.TrimRight(word, "./")
	for _, part := range strings.Split(word, "/") {
		if slices.Contains(outputDirs, part) {
			return ""
		}
	}
	// Of .claude/ the repo holds these; the rest (settings, worktrees, rules, the
	// watchtower-… skills) is what the app or the owner writes in any folder.
	if root == ".claude" && (!under(word, ".claude/skills", ".claude/agents", ".claude/commands") ||
		strings.HasPrefix(word, ".claude/skills/watchtower-")) {
		return ""
	}
	return word
}

var sourceExts = []string{
	"c", "cjs", "css", "entitlements", "go", "h", "html", "icns", "js", "json", "jxa", "md", "mjs", "pbxproj", "plist", "png",
	"py", "sh", "sql", "svg", "swift", "toml", "ts", "txt", "xcconfig", "xcodeproj", "yaml", "yml",
}

// pathExists also takes `path.Symbol` (internal/db.Open; a suffix that is a file
// extension is no symbol) and a Swift module's folder, WatchtowerKit/Copy for
// WatchtowerKit/Sources/WatchtowerKit/Copy.
func (r *Repo) pathExists(p string) bool {
	root, _, _ := strings.Cut(p, "/")
	if r.exists(p) || r.exists(path.Join(root, "Sources", p)) {
		return true
	}
	base := path.Base(p)
	for i := range len(base) {
		if i == 0 || base[i] != '.' {
			continue
		}
		suffix, _, _ := strings.Cut(base[i+1:], ".")
		if !slices.Contains(sourceExts, suffix) && r.exists(path.Join(path.Dir(p), base[:i])) {
			return true
		}
	}
	return false
}

// FeatureIndex: docs/features/README.md and the folder say the same.

const (
	featuresDir = "docs/features"
	// MaxNoteBytes is the most a feature note may hold: an agent reads it whole.
	MaxNoteBytes = 25 * 1024
)

var (
	indexLineRe = regexp.MustCompile(`^\s*- \[[^\]]+\]\(([^)#:]+\.md)\): \S`)
	indexLinkRe = regexp.MustCompile(`^\s*[-*] \[[^\]]+\]\(([^)#:]+\.md)\)`)
)

// FeatureIndex checks that each note has one index line, each line a note, and
// that no note is too long.
func (r *Repo) FeatureIndex() ([]Finding, error) {
	index := featuresDir + "/README.md"
	text, err := r.read(index)
	if err != nil {
		return nil, err
	}
	var found []Finding
	first := map[string]int{}
	for i, line := range strings.Split(text, "\n") {
		m := indexLinkRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		note := path.Join(featuresDir, m[1])
		switch {
		case !under(note, featuresDir):
			continue
		case !indexLineRe.MatchString(line):
			found = append(found, Finding{index, i + 1, note, fmt.Sprintf("the line for %s has no summary; write `- [Title](%s): summary.`", note, m[1])})
		case !r.exists(note):
			found = append(found, Finding{index, i + 1, note, fmt.Sprintf("the line names %s, which does not exist", note)})
		case first[note] > 0:
			found = append(found, Finding{index, i + 1, note, fmt.Sprintf("%s is already listed on line %d; keep one line", note, first[note])})
		}
		if first[note] == 0 {
			first[note] = i + 1
		}
	}
	notes, err := r.each("feature notes", func(f string) bool {
		return path.Ext(f) == ".md" && under(f, featuresDir) && f != index
	}, func(file, text string) []Finding {
		var out []Finding
		if first[file] == 0 {
			out = append(out, Finding{file, 1, file, fmt.Sprintf("the note has no line in %s; add `- [Title](%s): summary.`", index, strings.TrimPrefix(file, featuresDir+"/"))})
		}
		if len(text) > MaxNoteBytes {
			out = append(out, Finding{file, 1, file, fmt.Sprintf("the note is %d bytes, over the limit of %d; move a part to its own file", len(text), MaxNoteBytes)})
		}
		return out
	})
	return append(found, notes...), err
}

// DocsTable: docs/README.md says what each folder is for.

const docsReadme = "docs/README.md"

// DocsTable checks that each folder and top-level file of docs/ has a row in
// the table "Folder | Holds | …", and each row a folder. A folder whose rows
// are about its subfolders needs one for each of them.
func (r *Repo) DocsTable() ([]Finding, error) {
	text, err := r.read(docsReadme)
	if err != nil {
		return nil, err
	}
	rows, header := folderRows(text)
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s: found no table whose first column is `Folder`, or it has no rows", docsReadme)
	}
	var found []Finding
	covered := map[string]bool{}
	for _, row := range rows {
		if !r.exists(row.text) {
			found = append(found, Finding{docsReadme, row.line, row.text, fmt.Sprintf("the table has a row for %s, which does not exist", row.text)})
		}
		covered[row.text] = true
	}
	reported := map[string]bool{docsReadme: true}
	for _, f := range r.files {
		if !under(f, "docs") {
			continue
		}
		p := uncoveredPart(f, covered)
		if p == "" || reported[p] {
			continue
		}
		reported[p] = true
		found = append(found, Finding{docsReadme, header, p, fmt.Sprintf("%s has no row in the table of this file", p)})
	}
	return found, nil
}

// uncoveredPart returns the highest folder (or the file) on the way to f that
// no row covers, or "". A folder that only has rows further down is passed.
func uncoveredPart(f string, covered map[string]bool) string {
	parts := strings.Split(f, "/")
	for i := 2; i <= len(parts); i++ {
		p := strings.Join(parts[:i], "/")
		if covered[p] {
			return ""
		}
		below := false
		for row := range covered {
			below = below || under(row, p)
		}
		if !below {
			return p
		}
	}
	return f
}

var codeCellRe = regexp.MustCompile("`([^`]+)`")

// folderRows returns the paths in the first column of the folder table, and
// the line of its header.
func folderRows(text string) ([]span, int) {
	var rows []span
	header := 0
	for i, line := range strings.Split(text, "\n") {
		cells := strings.Split(strings.TrimSpace(line), "|")
		if len(cells) < 3 || cells[0] != "" {
			if header > 0 {
				break
			}
			continue
		}
		if header == 0 {
			if strings.TrimSpace(cells[1]) == "Folder" {
				header = i + 1
			}
			continue
		}
		for _, m := range codeCellRe.FindAllStringSubmatch(cells[1], -1) {
			rows = append(rows, span{i + 1, path.Join("docs", m[1])})
		}
	}
	return rows, header
}

// Citations: code, scripts, workflows, skills and agents that name a document.

var (
	citationRe = regexp.MustCompile(`(^|[^\w./-]|\.\./|\./|blob/main/)(docs/[\w./+-]*?[\w+-]\.md)\b`)
	codeExts   = []string{".go", ".swift", ".sh", ".py", ".js", ".cjs", ".mjs", ".ts", ".jxa", ".sql", ".yml", ".yaml", ".md", ".html", ".json", ".toml", ".xcconfig", ".plist"}
	commentRe  = regexp.MustCompile(`^\s*(?://|#|\*|/\*|--)|\s(?://|#) `)
)

// citing says whether the rule reads a file: not the documents (Links and
// Paths do), not applied migrations (never edited), not test data.
func citing(f string) bool {
	if under(f, "docs", "internal/db/migrations") || slices.Contains(strings.Split(f, "/"), "testdata") {
		return false
	}
	return slices.Contains(codeExts, path.Ext(f)) || path.Ext(f) == "" && path.Base(f) != "LICENSE"
}

func testFile(f string) bool {
	if strings.HasSuffix(f, "_test.go") || strings.Contains(f, ".test.") {
		return true
	}
	return slices.ContainsFunc(strings.Split(path.Dir(f), "/"), func(d string) bool {
		return d == "Tests" || d == "tests" || d == "test"
	})
}

// Citations checks the docs/….md paths named outside docs/. In a test only
// comments count: its strings are made-up files.
func (r *Repo) Citations() ([]Finding, error) {
	return r.each("citations", citing, func(file, text string) []Finding {
		if !strings.Contains(text, "docs/") {
			return nil
		}
		var out []Finding
		test := testFile(file)
		for i, line := range strings.Split(text, "\n") {
			if test {
				at := commentRe.FindStringIndex(line)
				if at == nil {
					continue
				}
				line = line[at[0]:]
			}
			for _, m := range citationRe.FindAllStringSubmatch(line, -1) {
				if p := path.Clean(m[2]); !r.exists(p) {
					out = append(out, Finding{file, i + 1, p, fmt.Sprintf("cites %s, which does not exist", p)})
				}
			}
		}
		return out
	})
}
