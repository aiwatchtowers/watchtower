package skills

import "strings"

// Section returns the text of the "## <heading>" section of a skill body,
// from its heading line to the next "## " heading, trimmed. The heading is
// matched case-insensitively, ignoring surrounding spaces.
func Section(body, heading string) (string, bool) {
	want := strings.TrimSpace(heading)
	lines := strings.SplitAfter(body, "\n")
	start := -1
	for i, l := range lines {
		h, ok := strings.CutPrefix(strings.TrimRight(l, "\r\n"), "## ")
		if !ok {
			continue
		}
		if start >= 0 {
			return strings.TrimSpace(strings.Join(lines[start:i], "")), true
		}
		if strings.EqualFold(strings.TrimSpace(h), want) {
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
	for l := range strings.SplitSeq(body, "\n") {
		if h, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), "## "); ok {
			out = append(out, strings.TrimSpace(h))
		}
	}
	return out
}
