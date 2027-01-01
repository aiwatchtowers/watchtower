package docscheck

import (
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

var schemeRe = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:|//)`)

func markdownFile(f string) bool { return path.Ext(f) == ".md" && !inTestdata(f) }

func inTestdata(f string) bool { return slices.Contains(strings.Split(f, "/"), "testdata") }

// history says whether a document is dated and kept as written. Its links into
// the code were true on its day, and the code moved on.
func history(f string) bool { return under(f, "docs/superpowers", "docs/research", "docs/incidents") }

func leavesDocs(file, target string) bool {
	return !under(path.Join(path.Dir(file), target), "docs")
}

// Links checks that the relative links and #anchors of every document lead
// somewhere, and that its last code block ends.
func (r *Repo) Links() ([]Finding, error) {
	return r.each("links", markdownFile, func(file string) ([]Finding, error) {
		doc, err := r.document(file)
		if err != nil {
			return nil, err
		}
		var out []Finding
		if doc.openFence > 0 {
			out = append(out, Finding{file, doc.openFence, "", "the code block that starts here is never closed"})
		}
		for _, l := range doc.links {
			if schemeRe.MatchString(l.text) || history(file) && leavesDocs(file, l.text) {
				continue
			}
			msg, err := r.resolveLink(file, l.text)
			if err != nil {
				return out, err
			}
			if msg != "" {
				out = append(out, Finding{file, l.line, l.text, msg})
			}
		}
		return out, nil
	})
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
	ok, err := r.anchorExists(dest, fragment)
	if err != nil || ok {
		return "", err
	}
	return fmt.Sprintf("link %q: %s has no heading or id for #%s", target, dest, fragment), nil
}

func (r *Repo) anchorExists(page, fragment string) (bool, error) {
	if fragment == "" || path.Ext(page) != ".md" || !r.exists(page) {
		return true, nil
	}
	doc, err := r.document(page)
	if err != nil {
		return false, err
	}
	if u, err := url.PathUnescape(fragment); err == nil {
		fragment = u
	}
	return doc.anchors[fragment], nil
}

// Paths: a repo path in backticks must exist.

var pathRoots = []string{
	"cmd", "internal", "WatchtowerDesktop", "WatchtowerKit", "WatchtowerMobile", "WatchtowerInterface",
	"WatchtowerChat", "WatchtowerChatText", "scripts", "docs", ".claude", "streamdeck",
	".github/workflows", ".github/ISSUE_TEMPLATE", "packaging",
}

// livingDoc leaves out what is history (specs, lessons) or outside the repo's
// own state (the user guide, mockups).
func livingDoc(f string) bool {
	return markdownFile(f) && (under(f, "docs/features", "docs/inventory", "docs/security", "docs/appstore",
		".claude/skills", ".claude/agents", ".claude/commands") || slices.Contains([]string{
		"docs/modules.md", "docs/development.md", "docs/README.md", "docs/review/review-rules.md",
		"docs/design/desktop-style-guide.md", "CLAUDE.md", "README.md", "CONTRIBUTING.md",
	}, f))
}

// Paths checks the repo paths the living documents name in backticks.
func (r *Repo) Paths() ([]Finding, error) {
	return r.each("paths", livingDoc, func(file string) ([]Finding, error) {
		doc, err := r.document(file)
		if err != nil {
			return nil, err
		}
		var out []Finding
		limit := changelogLine(file, doc)
		for _, code := range doc.code {
			if code.line > limit {
				break
			}
			for _, word := range strings.Fields(code.text) {
				for _, w := range expand(word) {
					if p := repoPath(w); p != "" && !r.pathExists(p) {
						out = append(out, Finding{file, code.line, p, fmt.Sprintf("path `%s` does not exist", p)})
					}
				}
			}
		}
		return out, nil
	})
}

// changelogLine is where a contract's changelog starts: history, which names
// what is gone. It is the last section; other documents have none.
func changelogLine(file string, doc *document) int {
	for _, h := range doc.headings {
		if h.text == "Changelog" && under(file, "docs/inventory") {
			return h.line
		}
	}
	return len(doc.lines)
}

// Folders that builds and runs write; Git does not track them.
var outputDirs = []string{"build", ".build", "DerivedData", "dist", "node_modules"}

var braceRe = regexp.MustCompile(`^(.*)\{([^{}]*,[^{}]*)\}(.*)$`)

// expand returns the words a {a,b} list stands for, or the word itself.
func expand(word string) []string {
	m := braceRe.FindStringSubmatch(word)
	if m == nil {
		return []string{word}
	}
	var out []string
	for _, name := range strings.Split(m[2], ",") {
		out = append(out, expand(m[1]+name+m[3])...)
	}
	return out
}

// repoPath cuts a word down to the path that can be checked, or "". Of an
// example (`internal/<pkg>/x.go`) that is the folder before the unknown part;
// a `*` or `?` stays, to be matched.
func repoPath(word string) string {
	word = strings.TrimPrefix(strings.TrimLeft(word, `"'([`), "./")
	if !under(word, pathRoots...) {
		return ""
	}
	// path:line, path::Test, path#anchor, path.(*T), a list of paths, a quote.
	if i := strings.IndexAny(word, ":#,;\"'()="); i >= 0 {
		word = word[:i]
	}
	if i := strings.IndexAny(strings.ReplaceAll(word, "...", "…"), "<>{}[]$%|\\…"); i >= 0 {
		word = word[:strings.LastIndex(word[:i], "/")+1]
	}
	word = strings.TrimRight(word, "./")
	if slices.ContainsFunc(strings.Split(word, "/"), func(d string) bool { return slices.Contains(outputDirs, d) }) {
		return ""
	}
	// Of .claude/ the repo holds these; the rest (settings, worktrees, rules, the
	// watchtower-… skills) is what the app or the owner writes in any folder.
	if strings.HasPrefix(word, ".claude") && (!under(word, ".claude/skills", ".claude/agents", ".claude/commands") ||
		strings.HasPrefix(word, ".claude/skills/watchtower-")) {
		return ""
	}
	return word
}

var sourceExts = []string{
	"c", "cjs", "css", "entitlements", "go", "h", "html", "icns", "js", "json", "jxa", "md", "mjs", "pbxproj", "plist", "png",
	"py", "sh", "sql", "svg", "swift", "toml", "ts", "txt", "xcconfig", "xcodeproj", "xcprivacy", "yaml", "yml",
}

// pathExists also takes `path.Symbol` (internal/db.Open; a suffix that is a file
// extension is no symbol) and a Swift module's folder, WatchtowerKit/Copy for
// WatchtowerKit/Sources/WatchtowerKit/Copy.
func (r *Repo) pathExists(p string) bool {
	if strings.ContainsAny(p, "*?") {
		re := regexp.MustCompile("^" + strings.NewReplacer(`\*\*/`, "(.*/)?", `\*\*`, ".*", `\*`, "[^/]*", `\?`, "[^/]").Replace(regexp.QuoteMeta(p)) + "$")
		return slices.ContainsFunc(slices.Collect(maps.Keys(r.known)), re.MatchString)
	}
	root, _, _ := strings.Cut(p, "/")
	if r.exists(p) || r.exists(path.Join(root, "Sources", p)) {
		return true
	}
	name, symbol, _ := strings.Cut(path.Base(p), ".")
	symbol, _, _ = strings.Cut(symbol, ".")
	return symbol != "" && name != "" && !slices.Contains(sourceExts, symbol) && r.exists(path.Join(path.Dir(p), name))
}

// FeatureIndex: docs/features/README.md and the folder say the same.

const (
	featuresDir = "docs/features"
	// MaxNoteBytes is the most a feature note may hold: an agent reads it whole.
	MaxNoteBytes = 25 * 1024
)

var indexLineRe = regexp.MustCompile(`^\s*[-*] \[[^\]]+\]\(([^)#:]+\.md)\)(: \S)?`)

// FeatureIndex checks that each note has one index line, that the line has a
// summary, and that no note is too long. A line with no note is a dead link.
func (r *Repo) FeatureIndex() ([]Finding, error) {
	index := featuresDir + "/README.md"
	doc, err := r.document(index)
	if err != nil {
		return nil, err
	}
	var found []Finding
	first := map[string]int{}
	for _, l := range doc.links {
		m := indexLineRe.FindStringSubmatch(doc.lines[l.line-1])
		if m == nil || m[1] != l.text {
			continue
		}
		note := path.Join(featuresDir, l.text)
		if !under(note, featuresDir) {
			continue
		}
		switch {
		case first[note] == 0:
			first[note] = l.line
			if m[2] == "" {
				found = append(found, Finding{index, l.line, note, fmt.Sprintf("the line for %s has no summary; write `- [Title](%s): summary.`", note, l.text)})
			}
		case first[note] != l.line:
			found = append(found, Finding{index, l.line, note, fmt.Sprintf("%s is already listed on line %d; keep one line", note, first[note])})
		}
	}
	notes, err := r.each("feature notes", func(f string) bool {
		return markdownFile(f) && under(f, featuresDir) && f != index
	}, func(file string) ([]Finding, error) {
		text, err := r.read(file)
		if err != nil {
			return nil, err
		}
		var out []Finding
		if first[file] == 0 {
			out = append(out, Finding{file, 1, file, fmt.Sprintf("the note has no line in %s; add `- [Title](%s): summary.`", index, strings.TrimPrefix(file, featuresDir+"/"))})
		}
		if len(text) > MaxNoteBytes {
			out = append(out, Finding{file, 1, file, fmt.Sprintf("the note is %d bytes, over the limit of %d; move a part to its own file", len(text), MaxNoteBytes)})
		}
		return out, nil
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
	for i, c := range f + "/" {
		p := f[:i]
		if c != '/' || p == "docs" {
			continue
		}
		if covered[p] {
			return ""
		}
		if !slices.ContainsFunc(slices.Collect(maps.Keys(covered)), func(row string) bool { return under(row, p) }) {
			return p
		}
	}
	return f
}

var (
	folderTableRe = regexp.MustCompile(`(?m)^\| *Folder *\|.*\n(?:\|.*(?:\n|$))*`)
	codeCellRe    = regexp.MustCompile("`([^`]+)`")
)

// folderRows returns the paths in the first column of the folder table, and
// the line of its header.
func folderRows(text string) (rows []span, header int) {
	at := folderTableRe.FindStringIndex(text)
	if at == nil {
		return nil, 0
	}
	header = 1 + strings.Count(text[:at[0]], "\n")
	for i, line := range strings.Split(strings.TrimSpace(text[at[0]:at[1]]), "\n") {
		for _, m := range codeCellRe.FindAllStringSubmatch(strings.Split(line, "|")[1], -1) {
			rows = append(rows, span{header + i, path.Join("docs", m[1])})
		}
	}
	return rows, header
}

// Citations: code, scripts, workflows, skills and agents that name a document.

var (
	// What may stand before docs/: nothing, ./ and ../, a shell variable, or
	// this repository's own address.
	citationRe = regexp.MustCompile(`(?:^|[^\w./-])(?:\$\w+|https://github\.com/aiwatchtowers/watchtower/(?:blob|tree|raw)/main)?/?(?:\.\.?/)*` +
		`(docs/[\w./+-]*?[\w+-]\.(?:md|html|json|png|svg))\b(?:#((?:[\p{L}\p{N}\p{M}_.-]|%[0-9A-Fa-f]{2})*(?:[\p{L}\p{N}\p{M}_-]|%[0-9A-Fa-f]{2})))?`)

	slashComment = regexp.MustCompile(`(?m)(?:^|\s)(?://|/\*).*`)
	hashComment  = regexp.MustCompile(`(?m)(?:^|\s)#.*`)
	comments     = map[string]*regexp.Regexp{
		".go": slashComment, ".swift": slashComment, ".js": slashComment, ".cjs": slashComment, ".mjs": slashComment, ".ts": slashComment,
		".sh": hashComment, ".py": hashComment, ".yml": hashComment, ".yaml": hashComment,
	}
)

// citing says whether the rule reads a file: not the documents (Links and
// Paths do), not applied migrations (never edited), not test data.
func citing(f string) bool {
	if under(f, "docs", "internal/db/migrations") || inTestdata(f) {
		return false
	}
	ext := strings.TrimPrefix(path.Ext(f), ".")
	return ext == "" || slices.Contains(sourceExts, ext) && ext != "png"
}

func testFile(f string) bool {
	if strings.HasSuffix(f, "_test.go") || strings.Contains(f, ".test.") {
		return true
	}
	return slices.ContainsFunc(strings.Split(path.Dir(f), "/"), func(d string) bool {
		return d == "Tests" || d == "tests" || d == "test"
	})
}

// Citations checks the docs/… files named outside docs/. In a test only
// comments count: its strings are made-up files.
func (r *Repo) Citations() ([]Finding, error) {
	return r.each("citations", citing, func(file string) ([]Finding, error) {
		text, err := r.read(file)
		if err != nil || !strings.Contains(text, "docs/") {
			return nil, err
		}
		var out []Finding
		parts := [][]int{{0, len(text)}}
		if testFile(file) {
			comment := comments[path.Ext(file)]
			if comment == nil {
				return nil, nil
			}
			parts = comment.FindAllStringIndex(text, -1)
		}
		for _, part := range parts {
			for _, m := range citationRe.FindAllStringSubmatchIndex(text[part[0]:part[1]], -1) {
				p, fragment := text[part[0]+m[2]:part[0]+m[3]], ""
				if m[4] >= 0 {
					fragment = text[part[0]+m[4] : part[0]+m[5]]
				}
				msg := ""
				if ok, err := r.anchorExists(p, fragment); err != nil {
					return out, err
				} else if !r.exists(p) {
					msg = "cites " + p + ", which does not exist"
				} else if !ok {
					msg = fmt.Sprintf("cites %s#%s, a heading or id the page does not have", p, fragment)
				}
				if msg != "" {
					out = append(out, Finding{file, 1 + strings.Count(text[:part[0]+m[2]], "\n"), p, msg})
				}
			}
		}
		return out, nil
	})
}
