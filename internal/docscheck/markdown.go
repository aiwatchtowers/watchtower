package docscheck

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// span is a piece of text and the 1-based line it starts on.
type span struct {
	line int
	text string
}

// document is a Markdown file split into what the rules read: its prose with
// code blanked out (line numbers kept), and its inline code.
type document struct {
	prose []string
	code  []span
	// headings hold inline code, which prose does not.
	headings []string
}

var (
	fenceRe   = regexp.MustCompile("^[ \t>]*(`{3,}|~{3,})(.*)$")
	headingRe = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
)

func parseMarkdown(raw string) document {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var doc document
	fence := ""
	for i, line := range lines {
		m := fenceRe.FindStringSubmatch(line)
		switch {
		case fence != "":
			if m != nil && strings.HasPrefix(m[1], fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
			}
			lines[i] = ""
		case m != nil && (m[1][0] == '~' || !strings.Contains(m[2], "`")):
			fence = m[1]
			lines[i] = ""
		default:
			if h := headingRe.FindStringSubmatch(line); h != nil {
				doc.headings = append(doc.headings, h[1])
			}
		}
	}
	prose, code := splitInlineCode(strings.Join(lines, "\n"))
	doc.prose, doc.code = strings.Split(prose, "\n"), code
	return doc
}

// splitInlineCode blanks the `code` spans of text and returns them. As in
// CommonMark, a span ends at a run of as many backticks and may wrap over
// lines, but not over an empty one; a run with no partner is plain text.
func splitInlineCode(text string) (string, []span) {
	var prose strings.Builder
	var spans []span
	line := 1
	for i := 0; i < len(text); {
		if text[i] != '`' || (i > 0 && text[i-1] == '\\') {
			if text[i] == '\n' {
				line++
			}
			prose.WriteByte(text[i])
			i++
			continue
		}
		run := backtickRun(text[i:])
		end := closingRun(text[i+run:], run)
		if end < 0 {
			prose.WriteString(text[i : i+run])
			i += run
			continue
		}
		body := text[i+run : i+run+end]
		spans = append(spans, span{line, body})
		newlines := strings.Count(body, "\n")
		prose.WriteString("`" + strings.Repeat("\n", newlines) + "`")
		line += newlines
		i += run + end + run
	}
	return prose.String(), spans
}

func backtickRun(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }

// closingRun finds the next run of exactly n backticks in the paragraph.
func closingRun(s string, n int) int {
	for i := 0; i < len(s); {
		switch s[i] {
		case '`':
			run := backtickRun(s[i:])
			if run == n {
				return i
			}
			i += run
		case '\n':
			rest, _, _ := strings.Cut(s[i+1:], "\n")
			if strings.TrimSpace(rest) == "" {
				return -1
			}
			i++
		default:
			i++
		}
	}
	return -1
}

var (
	linkTextRe = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	htmlIDRe   = regexp.MustCompile(`<[a-z0-9]+ [^>]*?(?:id|name)="([^"]+)"`)
)

// anchors returns every #fragment the page answers to on GitHub.
func anchors(raw string) map[string]bool {
	out := map[string]bool{}
	doc := parseMarkdown(raw)
	for _, line := range doc.prose {
		for _, m := range htmlIDRe.FindAllStringSubmatch(line, -1) {
			out[m[1]] = true
		}
	}
	seen := map[string]int{}
	for _, h := range doc.headings {
		slug := slugify(linkTextRe.ReplaceAllString(h, "$1"))
		if n := seen[slug]; n > 0 {
			out[slug+"-"+strconv.Itoa(n)] = true
		} else {
			out[slug] = true
		}
		seen[slug]++
	}
	return out
}

func slugify(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(heading)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}
