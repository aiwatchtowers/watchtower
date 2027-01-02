package docscheck

import (
	"bytes"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
)

// span is a piece of text and the 1-based line it starts on.
type span struct {
	line int
	text string
}

// document is what the rules read of a Markdown file.
type document struct {
	lines                 []string
	links, code, headings []span // code holds one span per line of inline code
	// anchors are the #fragments the page answers to on GitHub.
	anchors map[string]bool
	// openFence is the line of a code block that runs to the end of the file
	// because nothing closes it, or 0.
	openFence int
}

// endLine is no text a document has.
const endLine = "docscheck-end"

var (
	markdown     = goldmark.New(goldmark.WithExtensions(extension.Table))
	commentRe    = regexp.MustCompile(`(?s)<!--.*?(?:-->|$)`)
	lastIndentRe = regexp.MustCompile(`(?:^|\n)([ \t>]*)((?:[-*+]|\d+[.)])[ \t]+)?[^\n]*$`)
	tagRe        = regexp.MustCompile(`(?is)<(?:a|img|source)\b[^>]*?\s(?:href|src)\s*=\s*(?:"([^"]+)"|'([^']+)')`)
	idRe         = regexp.MustCompile(`(?is)<[a-z][^>]*?\s(?:id|name)\s*=\s*["']([^"']+)["']`)
)

func parseMarkdown(raw string) *document {
	// A last line of our own, indented as the one before it: it lands in a code
	// block only when nothing closed that block.
	raw = strings.TrimRight(raw, "\r\n\t ")
	m := lastIndentRe.FindStringSubmatch(raw)
	src := []byte(raw + "\n" + m[1] + strings.Repeat(" ", len(m[2])) + endLine)
	d := &document{lines: strings.Split(raw, "\n"), anchors: map[string]bool{}}
	lineAt := func(offset int) int { return 1 + bytes.Count(src[:offset], []byte("\n")) }
	offset := 0                                        // of the last text seen: inline nodes carry no position
	seen, taken := map[string]int{}, map[string]bool{} // heading slugs
	rawHTML := func(start, stop int) {
		tags := commentRe.ReplaceAllStringFunc(string(src[start:stop]), func(c string) string {
			return strings.Repeat("\n", strings.Count(c, "\n"))
		})
		for _, m := range tagRe.FindAllStringSubmatchIndex(tags, -1) {
			d.links = append(d.links, span{lineAt(start) + strings.Count(tags[:m[0]], "\n"), tags[max(m[2], m[4]):max(m[3], m[5])]})
		}
		for _, m := range idRe.FindAllStringSubmatch(tags, -1) {
			d.anchors[m[1]] = true
		}
	}
	// The walk only fails when the function does.
	_ = ast.Walk(markdown.Parser().Parse(text.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
			offset = n.Lines().At(0).Start
		}
		switch n := n.(type) {
		case *ast.Text:
			offset = n.Segment.Start
			if n.Parent().Kind() == ast.KindCodeSpan {
				d.code = append(d.code, span{lineAt(offset), string(n.Segment.Value(src))})
			}
		case *ast.Link:
			d.links = append(d.links, span{lineAt(firstText(n, offset)), string(n.Destination)})
		case *ast.Image:
			d.links = append(d.links, span{lineAt(firstText(n, offset)), string(n.Destination)})
		case *ast.RawHTML:
			rawHTML(n.Segments.At(0).Start, n.Segments.At(n.Segments.Len()-1).Stop)
		case *ast.HTMLBlock:
			// The line that ends a comment of several lines is kept apart.
			rawHTML(offset, max(n.Lines().At(n.Lines().Len()-1).Stop, n.ClosureLine.Stop))
		case *ast.FencedCodeBlock:
			if end := n.Lines().Len(); end > 0 && n.Lines().At(end-1).Stop == len(src) {
				d.openFence = lineAt(offset) - 1
			}
		case *ast.Heading:
			title := headingText(n, src)
			d.headings = append(d.headings, span{lineAt(offset), title})
			slug := slugify(title)
			// As GitHub does: a number that another heading holds is skipped.
			unique := slug
			for taken[unique] {
				seen[slug]++
				unique = slug + "-" + strconv.Itoa(seen[slug])
			}
			taken[unique] = true
			d.anchors[unique] = true
		}
		return ast.WalkContinue, nil
	})
	return d
}

// firstText is where the text of a link starts, or the fallback for none.
func firstText(n ast.Node, fallback int) int {
	for c := n.FirstChild(); c != nil; c = c.FirstChild() {
		if t, ok := c.(*ast.Text); ok {
			return t.Segment.Start
		}
	}
	return fallback
}

// headingText is the heading as the page shows it: no markup, tags or images.
func headingText(n ast.Node, src []byte) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			b.WriteString(html.UnescapeString(string(t.Segment.Value(src))))
		case *ast.Image:
		default:
			b.WriteString(headingText(c, src))
		}
	}
	return b.String()
}

func slugify(heading string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r):
			return unicode.ToLower(r)
		}
		return -1
	}, strings.TrimSpace(heading))
}
