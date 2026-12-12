package agentbrowser

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readFixture(t *testing.T, parts ...string) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(append([]string{wd, "testdata"}, parts...)...))
	require.NoError(t, err)
	return string(b)
}

func TestOutline(t *testing.T) {
	o, err := pageOutline(readFixture(t, "html", "article.html"))
	require.NoError(t, err)
	assert.Equal(t, "Acme Docs — Getting started", o.Title)
	assert.Equal(t, []heading{{1, "Getting started"}, {2, "Install"}, {2, "Features"}, {3, "Pricing"}}, o.Headings)
	// The aria-hidden nav's link is not counted; the javascript: link is.
	assert.Equal(t, 3, o.Links)
	assert.Equal(t, 1, o.Forms)
	assert.Equal(t, 1, o.Tables)

	text := o.String()
	assert.Contains(t, text, "Title: Acme Docs — Getting started")
	assert.Contains(t, text, "# Getting started\n## Install\n## Features\n### Pricing")
	assert.Contains(t, text, "3 links, 1 forms, 1 tables")
}

func TestOutlineDelta(t *testing.T) {
	before := outline{Title: "A", Headings: []heading{{1, "Home"}, {2, "News"}}, Links: 3}
	after := outline{Title: "B", Headings: []heading{{1, "Home"}, {2, "Cart"}}, Links: 5, Forms: 1}
	d := outlineDelta(&before, &after)
	assert.Contains(t, d, `title: "A" -> "B"`)
	assert.Contains(t, d, "+ ## Cart")
	assert.Contains(t, d, "- ## News")
	assert.Contains(t, d, "links 3 -> 5")
	assert.Contains(t, d, "forms 0 -> 1")
	assert.NotContains(t, d, "Home")

	assert.Equal(t, "outline unchanged", outlineDelta(&after, &after))
	// No earlier outline: the whole outline.
	assert.Equal(t, after.String(), outlineDelta(nil, &after))
}

func TestMarkdown(t *testing.T) {
	md, err := markdown(readFixture(t, "html", "article.html"), false, 0)
	require.NoError(t, err)

	for _, want := range []string{
		"# Getting started",
		"Welcome to Acme. Read the [full guide](https://example.com/guide) first.",
		"## Install",
		"```\nacme install --yes\nacme start\n```",
		"Then call `acme status` to check it.",
		"- Fast sync\n- Reports\n  - Daily\n  - Weekly",
		"1. Open the app\n2. Sign in",
		"### Pricing",
		"| Plan | Price |",
		"| Basic | $5 |",
		"[About](https://example.com/about)",
	} {
		assert.Contains(t, md, want)
	}
	for _, gone := range []string{
		"font-family", "tracking", // style, script
		"Skip navigation chrome", // aria-hidden
		"Secret hidden promo",    // hidden
		"Invisible inline text",  // display: none
		"Enable scripts please",  // noscript
		"javascript:",            // a script link keeps its text only
		"Acme Docs",              // head
	} {
		assert.NotContains(t, md, gone)
	}
	assert.Contains(t, md, "Menu")
	assert.NotContains(t, md, "\n\n\n")
}

func TestMarkdownPlainText(t *testing.T) {
	text, err := markdown(readFixture(t, "html", "article.html"), true, 0)
	require.NoError(t, err)
	assert.Contains(t, text, "Getting started\n")
	assert.Contains(t, text, "Read the full guide first.")
	assert.Contains(t, text, "acme install --yes\nacme start")
	assert.NotContains(t, text, "# ")
	assert.NotContains(t, text, "](")
	assert.NotContains(t, text, "```")
	assert.NotContains(t, text, "`")
}

func TestMarkdownMaxChars(t *testing.T) {
	full, err := markdown(readFixture(t, "html", "article.html"), false, 0)
	require.NoError(t, err)
	cut, err := markdown(readFixture(t, "html", "article.html"), false, 40)
	require.NoError(t, err)
	first, rest, ok := strings.Cut(cut, "\n[cut at 40 of ")
	require.True(t, ok, cut)
	assert.Equal(t, []rune(full)[:40], []rune(first))
	assert.Contains(t, rest, "chars]")

	// Multi-byte runes are never split.
	cut, err = markdown("<p>ééééé</p>", false, 3)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(cut, "ééé\n[cut at 3 of 5 chars]"), cut)
}

func TestTable(t *testing.T) {
	html := readFixture(t, "html", "tables.html")

	tbl, err := parseTable(html, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"Plan", "Limits", "Limits"}, tbl.Columns)
	assert.Equal(t, [][]string{{"Basic", "5 users", "1 GB"}, {"Team", "Unlimited", "Unlimited"}}, tbl.Rows)

	b, err := json.Marshal(tbl)
	require.NoError(t, err)
	assert.JSONEq(t, `{"columns":["Plan","Limits","Limits"],"rows":[["Basic","5 users","1 GB"],["Team","Unlimited","Unlimited"]]}`, string(b))

	// No th row: no columns; a nested table's rows stay its own.
	tbl, err = parseTable(html, 1)
	require.NoError(t, err)
	assert.Empty(t, tbl.Columns)
	assert.Equal(t, [][]string{{"Region", "Status"}, {"north", "ok nested cell"}}, tbl.Rows)
	b, err = json.Marshal(tbl)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "columns")

	tbl, err = parseTable(html, 2) // the nested table, in document order
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"nested cell"}}, tbl.Rows)

	_, err = parseTable(html, 3)
	require.EqualError(t, err, "no table at index 3 (the page has 3)")
	_, err = parseTable("<p>none</p>", 0)
	require.EqualError(t, err, "no table at index 0 (the page has 0)")
}

func TestTableColspanIsBounded(t *testing.T) {
	tbl, err := parseTable(`<table><tr><td colspan="100000">x</td></tr></table>`, 0)
	require.NoError(t, err)
	assert.Len(t, tbl.Rows[0], maxSpan)
	assert.Empty(t, tbl.Note)
}

// Spans multiply: many rows each spanning 100000 columns and rows stop at
// the cell cap, with a note, never building the whole grid.
func TestTableExpansionIsCapped(t *testing.T) {
	var b strings.Builder
	b.WriteString("<table>")
	for range 100 {
		b.WriteString(`<tr><td colspan="100000" rowspan="100000">x</td></tr>`)
	}
	b.WriteString("</table>")
	tbl, err := parseTable(b.String(), 0)
	require.NoError(t, err)
	cells := 0
	for _, r := range tbl.Rows {
		cells += len(r)
	}
	assert.LessOrEqual(t, cells, maxTableCells)
	assert.Equal(t, fmt.Sprintf("table cut at %d cells or %d bytes of text", maxTableCells, maxTableBytes), tbl.Note)

	// Long cell text repeated over a span stops at the byte cap.
	big := strings.Repeat("y", 4000)
	tbl, err = parseTable(`<table><tr><td colspan="1000">`+big+`</td></tr></table>`, 0)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(tbl.Rows[0])*len(big), maxTableBytes)
	assert.NotEmpty(t, tbl.Note)

	md, err := markdown(`<table><tr><td colspan="1000">`+big+`</td></tr></table>`, true, 0)
	require.NoError(t, err)
	assert.Contains(t, md, "[table cut at ")
}

func TestTableRowspan(t *testing.T) {
	tbl, err := parseTable(`<table><tr><th>Plan</th><th>Seats</th><th>Price</th></tr>
<tr><td rowspan="2">Team</td><td>5</td><td>$10</td></tr>
<tr><td>10</td><td>$18</td></tr>
<tr><td>Solo</td><td colspan="2">Free</td></tr></table>`, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"Plan", "Seats", "Price"}, tbl.Columns)
	assert.Equal(t, [][]string{{"Team", "5", "$10"}, {"Team", "10", "$18"}, {"Solo", "Free", "Free"}}, tbl.Rows)

	// A middle column spanning rows: the next row's cells go around it.
	tbl, err = parseTable(`<table><tr><td>a</td><td rowspan="2">B</td><td>c</td></tr><tr><td>d</td><td>e</td></tr></table>`, 0)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"a", "B", "c"}, {"d", "B", "e"}}, tbl.Rows)

	// A trailing column spanning rows fills a short row's end.
	tbl, err = parseTable(`<table><tr><td>a</td><td rowspan="2">B</td></tr><tr><td>d</td></tr></table>`, 0)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"a", "B"}, {"d", "B"}}, tbl.Rows)
}

// A selected row, cell or section is parsed inside a table, so its cells
// stay cells.
func TestTableFragments(t *testing.T) {
	tbl, err := parseTable(`<tr><td>Basic</td><td>$5</td></tr>`, 0)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"Basic", "$5"}}, tbl.Rows)

	tbl, err = parseTable(` <TBODY><tr><th>A</th></tr><tr><td>1</td></tr></TBODY>`, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, tbl.Columns)
	assert.Equal(t, [][]string{{"1"}}, tbl.Rows)

	md, err := markdown(`<tr><td>Basic</td><td>$5</td></tr>`, false, 0)
	require.NoError(t, err)
	assert.Equal(t, "| Basic | $5 |", md)
	md, err = markdown(`<td class="x">only</td>`, true, 0)
	require.NoError(t, err)
	assert.Equal(t, "only", md)
	md, err = markdown(`<caption>Prices</caption>`, true, 0)
	require.NoError(t, err)
	assert.Equal(t, "Prices", md)
}

// An anchor around block content keeps its destination on its first text.
func TestMarkdownBlockAnchor(t *testing.T) {
	src := `<a href="https://example.com/pricing"><h3>Pricing</h3><p>Plans from $5.</p></a>`
	md, err := markdown(src, false, 0)
	require.NoError(t, err)
	assert.Equal(t, "### [Pricing](https://example.com/pricing)\n\nPlans from $5.", md)

	md, err = markdown(`<a href="https://example.com/x"><div><p>Card text</p></div></a><p>After</p>`, false, 0)
	require.NoError(t, err)
	assert.Equal(t, "[Card text](https://example.com/x)\n\nAfter", md)

	md, err = markdown(src, true, 0)
	require.NoError(t, err)
	assert.Equal(t, "Pricing\n\nPlans from $5.", md)
}

// HTML nested past the parser's limit (a page can build it through the
// DOM) is the page's fault, not the session's.
func TestDeepHTMLIsAPageFault(t *testing.T) {
	deep := strings.Repeat("<div>", 600) + "x"
	var pf *pageFault
	_, err := markdown(deep, false, 0)
	require.ErrorAs(t, err, &pf)
	_, err = pageOutline(deep)
	require.ErrorAs(t, err, &pf)
	_, err = parseTable(deep, 0)
	require.ErrorAs(t, err, &pf)
}
