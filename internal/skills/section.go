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
// line, skipping lines inside ``` or ~~~ fences.
func headingLines(lines []string) func(yield func(int, string) bool) {
	return func(yield func(int, string) bool) {
		fence := ""
		for i, l := range lines {
			l = strings.TrimRight(l, "\r\n")
			if t := strings.TrimSpace(l); fence == "" && (strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")) {
				fence = t[:3]
				continue
			} else if fence != "" {
				if strings.HasPrefix(t, fence) {
					fence = ""
				}
				continue
			}
			if h, ok := strings.CutPrefix(l, "## "); ok && !yield(i, strings.TrimSpace(h)) {
				return
			}
		}
	}
}
