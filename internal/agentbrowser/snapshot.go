package agentbrowser

import (
	"fmt"
	"strconv"
	"strings"
)

// The child's accessibility snapshot, filtered in Go. It is @playwright/mcp's
// YAML aria snapshot: one element per line, `- role "name" [attr] [ref=eN]`
// with an optional `: text` and a trailing `:` when children follow, two
// spaces of indentation per level; property lines (`- /url: ...`) and
// text nodes carry no ref.

// maxFindResults bounds what browser_find lists.
const maxFindResults = 30

// interactiveRoles are the roles browser_find and the default
// browser_snapshot keep: what an action can target.
var interactiveRoles = map[string]bool{
	"button": true, "checkbox": true, "combobox": true, "link": true, "listbox": true,
	"menuitem": true, "menuitemcheckbox": true, "menuitemradio": true, "option": true,
	"radio": true, "searchbox": true, "slider": true, "spinbutton": true, "switch": true,
	"tab": true, "textbox": true, "treeitem": true,
}

// snapLine is one parsed snapshot line.
type snapLine struct {
	indent  int    // leading spaces
	content string // after "- "
	role    string
	ref     string // "" when the element has none
}

// parseSnapLine reads the element header of a line: role, then an
// optional quoted name (which may hold anything, "[ref=" included), then
// [..] attributes up to the first ":".
func parseSnapLine(line string) (snapLine, bool) {
	trimmed := strings.TrimLeft(line, " ")
	content, ok := strings.CutPrefix(trimmed, "- ")
	if !ok {
		return snapLine{}, false
	}
	content = unquoteKey(content)
	sl := snapLine{indent: len(line) - len(trimmed), content: content}
	rest := content
	end := strings.IndexAny(rest, " :")
	if end < 0 {
		end = len(rest)
	}
	sl.role, rest = rest[:end], rest[end:]
	if r, ok := strings.CutPrefix(rest, ` "`); ok {
		rest = skipQuoted(r)
	}
	for {
		r, ok := strings.CutPrefix(rest, " [")
		if !ok {
			break
		}
		closing := strings.IndexByte(r, ']')
		if closing < 0 {
			break
		}
		if ref, ok := strings.CutPrefix(r[:closing], "ref="); ok {
			sl.ref = ref
		}
		rest = r[closing+1:]
	}
	return sl, true
}

// unquoteKey decodes a YAML-quoted key at the start of content (Playwright
// quotes a whole key whose name holds ": " and the like): single quotes
// with ” for a quote, or double quotes with backslash escapes. What
// follows the key (":", ": text") is kept as is.
func unquoteKey(content string) string {
	if content == "" {
		return content
	}
	switch content[0] {
	case '\'':
		var b strings.Builder
		for i := 1; i < len(content); i++ {
			if content[i] != '\'' {
				b.WriteByte(content[i])
				continue
			}
			if i+1 < len(content) && content[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return b.String() + content[i+1:]
		}
	case '"':
		rest := skipQuoted(content[1:])
		if key, err := strconv.Unquote(content[:len(content)-len(rest)]); err == nil {
			return key + rest
		}
	}
	return content
}

// skipQuoted returns what follows the closing quote of a string whose
// opening quote is already consumed ("" when it never closes).
func skipQuoted(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return s[i+1:]
		}
	}
	return ""
}

// interactiveLine is an interactive element's line, flat and without the
// trailing ":" of its children.
func interactiveLine(sl snapLine) string {
	return "- " + strings.TrimSuffix(sl.content, ":")
}

func snapLines(text string) []string {
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}

// filterSnapshot cuts a snapshot down: to the subtree of the element with
// scopeRef (all of it when ""), to depth levels below that root (all when
// 0), and to interactive elements only (a flat list) when interactiveOnly.
func filterSnapshot(text, scopeRef string, depth int, interactiveOnly bool) (string, error) {
	lines := snapLines(text)
	start, end, base := 0, len(lines), 0
	if scopeRef != "" {
		start = -1
		for i, line := range lines {
			if sl, ok := parseSnapLine(line); ok && sl.ref == scopeRef {
				start, base = i, sl.indent
				break
			}
		}
		if start < 0 {
			return "", fmt.Errorf("no element with ref %q in the snapshot", scopeRef)
		}
		for end = start + 1; end < len(lines); end++ {
			if indentOf(lines[end]) <= base {
				break
			}
		}
	}
	var out []string
	for _, line := range lines[start:end] {
		ind := indentOf(line)
		if depth > 0 && (ind-base)/2 > depth {
			continue
		}
		if interactiveOnly {
			if sl, ok := parseSnapLine(line); ok && sl.ref != "" && interactiveRoles[sl.role] {
				out = append(out, interactiveLine(sl))
			}
			continue
		}
		out = append(out, line[min(base, ind):])
	}
	return strings.Join(out, "\n"), nil
}

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

// findInSnapshot lists the interactive elements whose line (role, name,
// text) contains query, case ignored; "" when none.
func findInSnapshot(text, query string) string {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []string
	more := 0
	for _, line := range snapLines(text) {
		sl, ok := parseSnapLine(line)
		if !ok || sl.ref == "" || !interactiveRoles[sl.role] || !strings.Contains(strings.ToLower(sl.content), q) {
			continue
		}
		if len(out) == maxFindResults {
			more++
			continue
		}
		out = append(out, interactiveLine(sl))
	}
	if more > 0 {
		out = append(out, fmt.Sprintf("(%d more matches not shown; narrow the query)", more))
	}
	return strings.Join(out, "\n")
}

// snapshotChanges is a line diff of two snapshots: removed lines ("- "),
// then added ones ("+ "), indentation dropped; a line that only moved is
// no change.
func snapshotChanges(prev, next string) string {
	norm := func(text string) []string {
		var out []string
		for _, line := range snapLines(text) {
			line = strings.TrimSpace(line)
			line = strings.TrimPrefix(line, "- ")
			if line != "" {
				out = append(out, line)
			}
		}
		return out
	}
	removed, added := lineDiff(norm(prev), norm(next))
	if len(removed)+len(added) == 0 {
		return "no changes"
	}
	out := make([]string, 0, len(removed)+len(added))
	for _, l := range removed {
		out = append(out, "- "+l)
	}
	for _, l := range added {
		out = append(out, "+ "+l)
	}
	return strings.Join(out, "\n")
}

// lineDiff is a multiset difference, each side in its own order: the
// lines of prev with no match left in next, and of next with none in prev.
func lineDiff(prev, next []string) (removed, added []string) {
	unmatched := func(from, against []string) []string {
		left := map[string]int{}
		for _, l := range against {
			left[l]++
		}
		var out []string
		for _, l := range from {
			if left[l] > 0 {
				left[l]--
				continue
			}
			out = append(out, l)
		}
		return out
	}
	return unmatched(prev, next), unmatched(next, prev)
}
