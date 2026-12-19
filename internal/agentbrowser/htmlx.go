package agentbrowser

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// The page's HTML, shaped in Go: everything below turns an element's
// outerHTML (or the document's) into what a model reads cheaply. Nodes a reader does not see are dropped
// first: scripts, styles, <head>, `hidden`, aria-hidden and inline
// display:none / visibility:hidden.

// maxOutlineHeadings bounds the headings an outline lists.
const maxOutlineHeadings = 40

// maxSpan bounds a cell's colspan and rowspan (a page could say
// colspan="100000"); browsers clamp colspan at 1000 too.
const maxSpan = 1000

// A table's expanded grid stops at maxTableCells cells or maxTableBytes
// bytes of cell text, whichever comes first: spans repeat a cell's text,
// so a small page can ask for a huge grid.
const (
	maxTableCells = 20000
	maxTableBytes = 1 << 20
)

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

// parseHTML parses a document or an element's outerHTML. A table part
// (a row, a cell, a section) is put back inside a table first: parsed on
// its own, its tags would be dropped and its cells run together. A parse
// failure (HTML nested past the parser's limit, which a page can build
// through the DOM) is the page's fault.
func parseHTML(s string) (*html.Node, error) {
	if pre, post, ok := tableContext(s); ok {
		s = pre + s + post
	}
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return nil, &pageFault{fmt.Sprintf("the page's HTML could not be parsed (%d bytes): %v", len(s), err)}
	}
	return doc, nil
}

// tableContext is the markup that has to surround s for s's first tag to
// parse as a table part.
func tableContext(s string) (pre, post string, ok bool) {
	t := strings.TrimLeft(s, " \t\r\n\f")
	if !strings.HasPrefix(t, "<") {
		return "", "", false
	}
	end := strings.IndexAny(t[1:], " \t\r\n\f/>")
	if end < 0 {
		return "", "", false
	}
	switch strings.ToLower(t[1 : 1+end]) {
	case "tr":
		return "<table><tbody>", "</tbody></table>", true
	case "td", "th":
		return "<table><tbody><tr>", "</tr></tbody></table>", true
	case "tbody", "thead", "tfoot", "caption", "colgroup":
		return "<table>", "</table>", true
	case "col":
		return "<table><colgroup>", "</colgroup></table>", true
	}
	return "", "", false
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
	plain       bool
	out         strings.Builder
	line        strings.Builder // inline text not written yet
	indent      string          // the current list item's indentation
	marker      string          // the list marker the item's first line still owes
	href        string          // a block anchor's link, owed to the next text written
	tables      tableBudget     // shared by the render's tables
	tablesNoted bool            // the cut note is written
	listDepth   int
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
	w.writeLine(w.linked(t))
}

// linked makes t the link of a block anchor being walked, once.
func (w *mdWriter) linked(t string) string {
	if w.href == "" {
		return t
	}
	t = "[" + t + "](" + w.href + ")"
	w.href = ""
	return t
}

// blockTags are the elements that end a line of text.
var blockTags = map[string]bool{
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "p": true, "div": true,
	"section": true, "article": true, "header": true, "footer": true, "main": true, "nav": true,
	"aside": true, "form": true, "figure": true, "figcaption": true, "blockquote": true, "dl": true,
	"dt": true, "dd": true, "address": true, "details": true, "summary": true, "fieldset": true,
	"li": true, "ul": true, "ol": true, "pre": true, "table": true, "hr": true, "br": true,
}

// hasBlock reports whether n holds a block element.
func hasBlock(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (blockTags[c.Data] || hasBlock(c)) {
			return true
		}
	}
	return false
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
			t = w.linked(t)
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
		href, _ := attr(n, "href")
		href = strings.TrimSpace(href)
		if w.plain || href == "" || strings.HasPrefix(strings.ToLower(href), "javascript:") {
			w.children(n)
			return
		}
		if hasBlock(n) {
			// A card: the link goes on the first text written inside it,
			// not on text pending before it.
			w.flush()
			saved := w.href
			w.href = href
			w.children(n)
			w.href = saved
			return
		}
		if t := w.capture(n); t != "" {
			w.text("[" + t + "](" + href + ")")
		}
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
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "caption" && !skipped(c) {
			if t := visibleText(c); t != "" {
				w.writeLine(t)
			}
		}
	}
	rows, note := tableRows(n, &w.tables)
	for i, row := range rows {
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
	if note != "" && !w.tablesNoted { // once: later tables get nothing
		w.tablesNoted = true
		w.writeLine("[" + note + "]")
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
	Note    string     `json:"note,omitempty"` // set when the grid was cut
}

type tableRow struct {
	cells  []string
	header bool // in <thead>, or every cell a <th>
}

// tableBudget is one render's allowance of table cells and cell text,
// shared by every table in it (a page could hold many large ones). steps
// counts the loop turns tableRows takes, for its linearity test.
type tableBudget struct {
	cells, bytes, steps int
	full                bool
}

// tableNote is what a table cut at the budget says.
var tableNote = fmt.Sprintf("table cut at %d cells or %d bytes of text", maxTableCells, maxTableBytes)

// tableRows are t's own rows (a nested table's rows stay its own) as a
// grid: a cell repeated over its colspan, and over its rowspan into the
// rows below within its row group (thead, tbody, tfoot); rowspan="0"
// reaches the group's end. A later row's cells go around the columns
// covered from above, as browsers place them. Past b, the grid stops and
// note says so.
func tableRows(t *html.Node, b *tableBudget) (rows []tableRow, note string) {
	if b.full {
		return nil, tableNote
	}
	for _, g := range rowGroups(t, b) {
		if b.full {
			break
		}
		rows = append(rows, groupRows(g.rows, g.head, b)...)
	}
	if b.full {
		note = tableNote
	}
	return rows, note
}

type rowGroup struct {
	rows []*html.Node
	head bool
}

// rowGroups are t's shown row groups in order; rows straight under t
// (the parser puts them in a tbody, a fragment may not) make their own.
func rowGroups(t *html.Node, b *tableBudget) []rowGroup {
	var groups []rowGroup
	var loose []*html.Node
	shown := func(c *html.Node, tag string) bool {
		return c.Type == html.ElementNode && c.Data == tag && !skipped(c)
	}
	for c := t.FirstChild; c != nil; c = c.NextSibling {
		b.steps++
		switch {
		case shown(c, "tr"):
			loose = append(loose, c)
		case shown(c, "thead"), shown(c, "tbody"), shown(c, "tfoot"):
			if len(loose) > 0 {
				groups = append(groups, rowGroup{rows: loose})
				loose = nil
			}
			g := rowGroup{head: c.Data == "thead"}
			for r := c.FirstChild; r != nil; r = r.NextSibling {
				if shown(r, "tr") {
					g.rows = append(g.rows, r)
				}
			}
			groups = append(groups, g)
		}
	}
	if len(loose) > 0 {
		groups = append(groups, rowGroup{rows: loose})
	}
	return groups
}

// groupRows lays out one row group. above holds, by column, the cell
// reaching down from an earlier row; it is trimmed after each row to its
// last live column, so a row only walks the columns it writes.
func groupRows(trs []*html.Node, inHead bool, b *tableBudget) []tableRow {
	var rows []tableRow
	var above []spanning
	for i, tr := range trs {
		row := tableRow{header: true}
		col := 0
		put := func(text string) bool {
			b.steps++
			if b.cells == maxTableCells || b.bytes+len(text) > maxTableBytes {
				b.full = true
				return false
			}
			b.cells++
			b.bytes += len(text)
			row.cells = append(row.cells, text)
			col++
			return true
		}
		// carry fills the columns covered from above, from col on.
		carry := func() bool {
			for col < len(above) && above[col].left > 0 {
				above[col].left--
				if !put(above[col].text) {
					return false
				}
			}
			return true
		}
		ok := true
		for cell := tr.FirstChild; cell != nil && ok; cell = cell.NextSibling {
			b.steps++
			if cell.Type != html.ElementNode || (cell.Data != "td" && cell.Data != "th") || skipped(cell) {
				continue
			}
			if cell.Data == "td" {
				row.header = false
			}
			text := visibleText(cell)
			left := span(cell, "rowspan") - 1
			if left < 0 { // rowspan="0": to the group's end
				left = len(trs) - i - 1
			}
			for range span(cell, "colspan") {
				if ok = carry(); !ok {
					break
				}
				for len(above) <= col {
					above = append(above, spanning{})
				}
				above[col] = spanning{text, left}
				if ok = put(text); !ok {
					break
				}
			}
		}
		// Past the row's own cells: columns still covered from above keep
		// their place, the gaps before them stay empty.
		for ok && col < len(above) {
			if above[col].left > 0 {
				ok = carry()
			} else {
				ok = put("")
			}
		}
		for len(above) > 0 && above[len(above)-1].left == 0 {
			b.steps++
			above = above[:len(above)-1]
		}
		row.header = inHead || (row.header && len(row.cells) > 0)
		if len(row.cells) > 0 {
			rows = append(rows, row)
		}
		if !ok {
			break
		}
	}
	return rows
}

// spanning is a cell reaching down from an earlier row.
type spanning struct {
	text string
	left int // rows still covered below
}

// span is a cell's colspan or rowspan, 1 when absent or not a number, at
// most maxSpan; a rowspan of 0 stays 0 (to the end of the row group).
func span(cell *html.Node, key string) int {
	v, ok := attr(cell, key)
	if !ok {
		return 1
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 1
	}
	if n == 0 && key == "rowspan" {
		return 0
	}
	return min(max(n, 1), maxSpan)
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
		return nil, &pageFault{fmt.Sprintf("no table at index %d (the page has %d)", index, len(tables))}
	}
	rows, note := tableRows(tables[index], &tableBudget{})
	t := &table{Rows: [][]string{}, Note: note}
	for i, row := range rows {
		if i == 0 && row.header {
			t.Columns = row.cells
			continue
		}
		t.Rows = append(t.Rows, row.cells)
	}
	return t, nil
}
