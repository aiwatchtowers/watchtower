package skills

import "strings"

// Section returns the text of the "## <heading>" section of a skill body,
// from its heading line to the next "## " heading, trimmed. The heading is
// matched case-insensitively, ignoring surrounding spaces. A "## " line
// inside a fenced code block is not a heading.
func Section(body, heading string) (string, bool) {
	want := strings.TrimSpace(heading)
	lines := strings.SplitAfter(body, "\n")
	start := -1
	for i, h := range headingLines(lines) {
		if start >= 0 {
			return strings.TrimSpace(strings.Join(lines[start:i], "")), true
		}
		if strings.EqualFold(h, want) {
			start = i
		}
	}
	if start < 0 {
		return "", false
	}
	return strings.TrimSpace(strings.Join(lines[start:], "")), true
}

// SectionHeadings lists the "## " headings of a skill body, in order.
func SectionHeadings(body string) []string {
	var out []string
	for _, h := range headingLines(strings.SplitAfter(body, "\n")) {
		out = append(out, h)
	}
	return out
}

// headingLines yields the index and the trimmed text of each "## " heading
// line, skipping lines inside ``` or ~~~ fences. A fence closes on a run of
// its own character at least as long as the opening one, with nothing after
// it but spaces; a run indented four spaces or more is text, as in CommonMark.
func headingLines(lines []string) func(yield func(int, string) bool) {
	return func(yield func(int, string) bool) {
		fence := ""
		for i, l := range lines {
			l = strings.TrimRight(l, "\r\n")
			t := strings.TrimSpace(l)
			if indent := len(l) - len(strings.TrimLeft(l, " ")); indent > 3 || strings.HasPrefix(l[indent:], "\t") {
				t = "" // four columns in (a tab reaches them): indented text, never a fence
			}
			if fence != "" {
				if run := fenceRun(t); len(run) >= len(fence) && run[0] == fence[0] && strings.TrimSpace(t[len(run):]) == "" {
					fence = ""
				}
				continue
			}
			if run := fenceRun(t); run != "" {
				fence = run
				continue
			}
			if h, ok := strings.CutPrefix(l, "## "); ok && !yield(i, strings.TrimSpace(h)) {
				return
			}
		}
	}
}

// fenceRun is the leading run of ` or ~ of a line when it is 3 or longer.
func fenceRun(t string) string {
	if t == "" || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	n := len(t) - len(strings.TrimLeft(t, t[:1]))
	if n < 3 {
		return ""
	}
	return t[:n]
}
