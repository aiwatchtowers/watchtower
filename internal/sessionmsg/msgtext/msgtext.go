// Package msgtext is how an agent's text is cleaned before it is queued or
// posted: the rules sessionmsg (direct messages, finish lines) and agentbus
// (channel posts) share. It is a leaf so agentbus can use it while
// sessionmsg imports agentbus for the wake rule.
package msgtext

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
	"watchtower/internal/workbenchfolders"
)

// MaxTextRunes caps a message's text (after its control characters are
// stripped).
const MaxTextRunes = 4000

// Clean's refusal codes ("<code>: <sentence>", spec D42).
const (
	CodeTooLong = "too_long"
	CodeEmpty   = "empty"
)

// forgedPrefixes are the line starts only the deliverer writes; a sender's
// line that starts with one gets "> " in front. The owner chat's header is
// named on its own, so the guard holds even if "[Message from" ever narrows.
var forgedPrefixes = []string{sessionfeed.OwnerChatPrefix, "[Message from", "[Sub-session", "[Message to", "(Reply with", "[Channel"}

// Clean is text as it is queued: control characters stripped (line breaks
// kept as LF, tabs kept — what the host's paste keeps), surrounding space
// trimmed, at most MaxTextRunes, and every line that starts with a fixed
// prefix quoted. A quote before such a line does not count toward the limit,
// so cleaning cleaned text accepts it and changes nothing. Empty and
// over-long text are *workbenchfolders.Refusal.
func Clean(text string) (string, error) {
	s := strings.TrimSpace(sessionhost.PasteText(text, true, false))
	switch n := utf8.RuneCountInString(s) - quoteRunes(s); {
	case n == 0:
		return "", &workbenchfolders.Refusal{Code: CodeEmpty, Detail: "the message has no text."}
	case n > MaxTextRunes:
		return "", &workbenchfolders.Refusal{Code: CodeTooLong,
			Detail: fmt.Sprintf("the message is %d characters; at most %d.", n, MaxTextRunes)}
	}
	return QuoteForged(s), nil
}

// QuoteForged puts "> " before every line of s (already LF-only) that
// starts, after leading blanks, with a fixed prefix.
func QuoteForged(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if forged(l) {
			lines[i] = quote + l
		}
	}
	return strings.Join(lines, "\n")
}

// quote is what QuoteForged puts before a line.
const quote = "> "

// forged reports whether line starts, after leading blanks, with a fixed
// prefix.
func forged(line string) bool {
	t := strings.TrimLeft(line, " \t")
	return slices.ContainsFunc(forgedPrefixes, func(p string) bool { return strings.HasPrefix(t, p) })
}

// quoteRunes counts the characters of the quotes in s that stand where
// QuoteForged puts them.
func quoteRunes(s string) int {
	n := 0
	for l := range strings.SplitSeq(s, "\n") {
		if rest, ok := strings.CutPrefix(l, quote); ok && forged(rest) {
			n += len(quote)
		}
	}
	return n
}
