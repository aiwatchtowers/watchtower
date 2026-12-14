package cmd

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// The CLI's one-line text helpers: the brief's lines, the ask guard's
// recorded question and the escalated ask's title.

// briefClip collapses whitespace to single spaces and cuts s to n runes.
func briefClip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// oneLine collapses every run of whitespace, line breaks included, to one
// space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// inlineMarks are the inline Markdown marks plainInline drops.
var inlineMarks = strings.NewReplacer("`", "", "**", "")

// headingMark is a Markdown heading's lead at the start of a text.
var headingMark = regexp.MustCompile(`^#{1,6}[ \t]+`)

// plainInline is s without inline Markdown marks (code spans, bold) and
// without the marks of a heading on its first line.
func plainInline(s string) string {
	return inlineMarks.Replace(headingMark.ReplaceAllString(strings.TrimSpace(s), ""))
}

// clipRunes cuts s to at most n runes.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}
