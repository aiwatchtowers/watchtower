package agentbrowser

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// The page's HTML, shaped in Go: the child's evaluate only returns an
// element's outerHTML (or the document's), everything below turns it into
// what a model reads cheaply. Nodes a reader does not see are dropped
// first: scripts, styles, <head>, `hidden`, aria-hidden and inline
// display:none / visibility:hidden.

// maxOutlineHeadings bounds the headings an outline lists.
const maxOutlineHeadings = 40

// maxColspan bounds how many columns one cell can span (a page could say
// colspan="100000").
const maxColspan = 100

// skipped reports whether n and its subtree are not shown to a reader.
func skipped(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return n.Type == html.CommentNode
	}
	switch n.Data {
	case "head", "script", "style", "noscript", "template", "svg", "iframe", "object", "embed",
		"canvas", "video", "audio", "img", "picture", "select", "textarea", "input":
		return true
	}
	for _, a := range n.Attr {
		switch strings.ToLower(a.Key) {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(a.Val), "true") {
				return true
			}
		case "style":
			style := strings.ToLower(strings.Join(strings.Fields(a.Val), ""))
			if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") {
				return true
			}
		}
	}
	return false
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

// visibleText is n's shown text, whitespace collapsed.
func visibleText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
			return
		}
		if skipped(n) {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func parseHTML(s string) (*html.Node, error) {
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return nil, fmt.Errorf("parsing the page's HTML (%d bytes): %w", len(s), err)
	}
	return doc, nil
}

type heading struct {
	Level int
	Text  string
}

func (h heading) String() string { return strings.Repeat("#", h.Level) + " " + h.Text }

// outline is a page at a glance: what navigate returns and what an
// action's delta compares.
type outline struct {
	Title                string
	Headings             []heading
	Links, Forms, Tables int
}

// pageOutline is the outline of an HTML document.
func pageOutline(s string) (*outline, error) {
	doc, err := parseHTML(s)
	if err != nil {
		return nil, err
	}
	o := &outline{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "title" && o.Title == "" {
			o.Title = visibleText(n)
			return
		}
		if n.Type == html.ElementNode && n.Data == "head" {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			return
		}
		if skipped(n) {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "h1", "h2", "h3", "h4", "h5", "h6":
				if t := visibleText(n); t != "" {
					o.Headings = append(o.Headings, heading{int(n.Data[1] - '0'), t})
				}
			case "a":
				if _, ok := attr(n, "href"); ok {
					o.Links++
				}
			case "form":
				o.Forms++
			case "table":
				o.Tables++
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return o, nil
}

func (o *outline) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Title: %s\n", o.Title)
	for i, h := range o.Headings {
		if i == maxOutlineHeadings {
			fmt.Fprintf(&b, "(%d more headings)\n", len(o.Headings)-i)
			break
		}
		b.WriteString(h.String() + "\n")
	}
	fmt.Fprintf(&b, "%d links, %d forms, %d tables", o.Links, o.Forms, o.Tables)
	return b.String()
}

// outlineDelta is what changed from prev to next: the title, headings
// added (+) and removed (-), and the counts. With no prev it is the whole
// of next.
func outlineDelta(prev, next *outline) string {
	if prev == nil {
		return next.String()
	}
	var lines []string
	if prev.Title != next.Title {
		lines = append(lines, fmt.Sprintf("title: %q -> %q", prev.Title, next.Title))
	}
	headingLines := func(hs []heading) []string {
		out := make([]string, len(hs))
		for i, h := range hs {
			out[i] = h.String()
		}
		return out
	}
	removed, added := lineDiff(headingLines(prev.Headings), headingLines(next.Headings))
	for _, h := range removed {
		lines = append(lines, "- "+h)
	}
	for _, h := range added {
		lines = append(lines, "+ "+h)
	}
	for _, c := range []struct {
		name     string
		was, now int
	}{{"links", prev.Links, next.Links}, {"forms", prev.Forms, next.Forms}, {"tables", prev.Tables, next.Tables}} {
		if c.was != c.now {
			lines = append(lines, fmt.Sprintf("%s %d -> %d", c.name, c.was, c.now))
		}
	}
	if len(lines) == 0 {
		return "outline unchanged"
	}
	return strings.Join(lines, "\n")
}

// markdown is the shown text of an HTML document or element as Markdown
// (plain: as text, no Markdown syntax), cut at maxChars runes when
// maxChars > 0.
func markdown(s string, plain bool, maxChars int) (string, error) {
	doc, err := parseHTML(s)
	if err != nil {
		return "", err
	}
	w := &mdWriter{plain: plain}
	w.walk(doc)
	w.gap()
	out := strings.TrimSpace(w.out.String())
	if maxChars > 0 {
		if n := utf8.RuneCountInString(out); n > maxChars {
			out = string([]rune(out)[:maxChars]) + fmt.Sprintf("\n[cut at %d of %d chars]", maxChars, n)
		}
	}
	return out, nil
}

// mdWriter renders a tree: inline text gathers in line, block boundaries
// write it out with the current list indentation.
type mdWriter struct {
	plain     bool
	out       strings.Builder
	line      strings.Builder // inline text not written yet
	indent    string          // the current list item's indentation
	marker    string          // the list marker the item's first line still owes
	listDepth int
}

// text adds inline text, whitespace collapsed.
func (w *mdWriter) text(s string) {
	if s == "" {
		return
	}
	lead := s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r' || s[0] == '\f'
	trail := strings.TrimRight(s, " \t\n\r\f") != s
	words := strings.Fields(s)
	cur := w.line.String()
	if lead && cur != "" && !strings.HasSuffix(cur, " ") {
		w.line.WriteByte(' ')
	}
	w.line.WriteString(strings.Join(words, " "))
	if trail && len(words) > 0 {
		w.line.WriteByte(' ')
	}
}

// flush writes the pending inline text as one line.
func (w *mdWriter) flush() {
	t := strings.TrimSpace(w.line.String())
	w.line.Reset()
	if t == "" {
		return
	}
	w.writeLine(t)
}

func (w *mdWriter) writeLine(t string) {
	if w.marker != "" {
		w.out.WriteString(w.indent + w.marker + t + "\n")
		w.indent += strings.Repeat(" ", len(w.marker)) // the item's later lines line up
		w.marker = ""
		return
	}
	w.out.WriteString(w.indent + t + "\n")
}

// gap ends a block: a blank line after it, none inside a list.
func (w *mdWriter) gap() {
	w.flush()
	if w.listDepth > 0 {
		return
	}
	s := w.out.String()
	if s != "" && !strings.HasSuffix(s, "\n\n") {
		w.out.WriteByte('\n')
	}
}

// capture renders n's children as inline text and returns it, leaving the
// pending line as it was.
func (w *mdWriter) capture(n *html.Node) string {
	saved := w.line.String()
	w.line.Reset()
	w.children(n)
	t := strings.TrimSpace(w.line.String())
	w.line.Reset()
	w.line.WriteString(saved)
	return t
}

func (w *mdWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c)
	}
}

func (w *mdWriter) walk(n *html.Node) {
	if n.Type == html.TextNode {
		w.text(n.Data)
		return
	}
	if skipped(n) {
		return
	}
	if n.Type != html.ElementNode {
		w.children(n)
		return
	}
	switch n.Data {
	case "br":
		w.flush()
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.gap()
		t := w.capture(n)
		if t != "" {
			if !w.plain {
				t = strings.Repeat("#", int(n.Data[1]-'0')) + " " + t
			}
			w.writeLine(t)
		}
		w.gap()
	case "ul", "ol":
		w.list(n)
	case "pre":
		w.gap()
		raw := strings.TrimRight(rawText(n), "\n")
		if !w.plain {
			raw = "```\n" + raw + "\n```"
		}
		w.out.WriteString(raw + "\n")
		w.gap()
	case "code":
		if t := w.capture(n); t != "" {
			if !w.plain {
				t = "`" + t + "`"
			}
			w.text(t)
		}
	case "a":
		t := w.capture(n)
		href, _ := attr(n, "href")
		href = strings.TrimSpace(href)
		if w.plain || t == "" || href == "" || strings.HasPrefix(strings.ToLower(href), "javascript:") {
			w.text(t)
			return
		}
		w.text("[" + t + "](" + href + ")")
	case "table":
		w.table(n)
	case "hr":
		w.gap()
		if !w.plain {
			w.writeLine("---")
		}
		w.gap()
	case "p", "div", "section", "article", "header", "footer", "main", "nav", "aside", "form",
		"figure", "figcaption", "blockquote", "dl", "dt", "dd", "address", "details", "summary",
		"fieldset", "li", "body":
		w.gap()
		w.children(n)
		w.gap()
	default:
		w.children(n)
	}
}

func (w *mdWriter) list(n *html.Node) {
	w.gap()
	indent, marker := w.indent, w.marker // nested: under the parent item's text
	w.listDepth++
	i := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || c.Data != "li" || skipped(c) {
			continue
		}
		i++
		w.indent = indent
		w.marker = "- "
		if n.Data == "ol" {
			w.marker = strconv.Itoa(i) + ". "
		}
		w.children(c)
		w.flush()
	}
	w.listDepth--
	w.indent, w.marker = indent, marker
	w.gap()
}

func (w *mdWriter) table(n *html.Node) {
	w.gap()
	for i, row := range tableRows(n) {
		cells := row.cells
		if w.plain {
			w.writeLine(strings.Join(cells, " | "))
			continue
		}
		w.writeLine("| " + strings.Join(cells, " | ") + " |")
		if i == 0 && row.header {
			w.writeLine("|" + strings.Repeat(" --- |", len(cells)))
		}
	}
	w.gap()
}

// rawText is n's text with its whitespace kept (for <pre>).
func rawText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			return
		}
		if skipped(n) {
			return
		}
		if n.Type == html.ElementNode && n.Data == "br" {
			b.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// table is one HTML table as browser_table returns it.
type table struct {
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows"`
}

type tableRow struct {
	cells  []string
	header bool // in <thead>, or every cell a <th>
}

// tableRows are t's own rows (a nested table's rows stay its own), each
// cell repeated over its colspan.
func tableRows(t *html.Node) []tableRow {
	var rows []tableRow
	var walk func(n *html.Node, inHead bool)
	walk = func(n *html.Node, inHead bool) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || skipped(c) {
				continue
			}
			switch c.Data {
			case "table":
				continue
			case "tr":
				rows = append(rows, rowOf(c, inHead))
			default:
				walk(c, inHead || c.Data == "thead")
			}
		}
	}
	walk(t, false)
	return rows
}

func rowOf(tr *html.Node, inHead bool) tableRow {
	row := tableRow{header: true}
	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || (c.Data != "td" && c.Data != "th") || skipped(c) {
			continue
		}
		if c.Data == "td" {
			row.header = false
		}
		span := 1
		if v, ok := attr(c, "colspan"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				span = min(max(n, 1), maxColspan)
			}
		}
		text := visibleText(c)
		for range span {
			row.cells = append(row.cells, text)
		}
	}
	row.header = inHead || (row.header && len(row.cells) > 0)
	return row
}

// parseTable is the index-th shown table of an HTML document (0-based, in
// document order, nested ones included). Its first row is the columns
// when it is a header row.
func parseTable(s string, index int) (*table, error) {
	doc, err := parseHTML(s)
	if err != nil {
		return nil, err
	}
	var tables []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if skipped(n) {
			return
		}
		if n.Type == html.ElementNode && n.Data == "table" {
			tables = append(tables, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if index < 0 || index >= len(tables) {
		return nil, fmt.Errorf("no table at index %d (the page has %d)", index, len(tables))
	}
	t := &table{Rows: [][]string{}}
	for i, row := range tableRows(tables[index]) {
		if i == 0 && row.header {
			t.Columns = row.cells
			continue
		}
		t.Rows = append(t.Rows, row.cells)
	}
	return t, nil
}
