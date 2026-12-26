package skills

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// Section returns the text of the "## <heading>" section of a skill body,
// from its heading line to the next "## " heading, trimmed. The heading is
// matched case-insensitively, ignoring surrounding spaces. Headings are read
// with a Markdown parser, so a "## " line inside a code block or a list item
// is text.
func Section(body, heading string) (string, bool) {
	want := strings.TrimSpace(heading)
	hs := headings(body)
	for i, h := range hs {
		if !strings.EqualFold(h.title, want) {
			continue
		}
		end := len(body)
		if i+1 < len(hs) {
			end = hs[i+1].start
		}
		return strings.TrimSpace(body[h.start:end]), true
	}
	return "", false
}

// SectionHeadings lists the "## " headings of a skill body, in order.
func SectionHeadings(body string) []string {
	var out []string
	for _, h := range headings(body) {
		out = append(out, h.title)
	}
	return out
}

type sectionHeading struct {
	title string
	start int // byte offset of the heading line
}

// headings are the top-level "## " (ATX, level 2) headings of body.
func headings(body string) []sectionHeading {
	src := []byte(body)
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	var out []sectionHeading
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		h, ok := n.(*ast.Heading)
		if !ok || h.Level != 2 || h.Lines().Len() == 0 {
			continue
		}
		seg := h.Lines().At(0)
		start := bytes.LastIndexByte(src[:seg.Start], '\n') + 1
		line := string(src[start:seg.Stop])
		title, ok := strings.CutPrefix(line, "## ")
		if !ok {
			continue // a setext heading or an indented ATX one
		}
		out = append(out, sectionHeading{title: strings.TrimSpace(title), start: start})
	}
	return out
}
