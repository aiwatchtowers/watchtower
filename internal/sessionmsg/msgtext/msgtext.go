// Package msgtext is how an agent's text is cleaned before it is queued or
// posted: the rules sessionmsg (direct messages, finish lines) and agentbus
// (channel posts) share. It is a leaf so agentbus can use it while
// sessionmsg imports agentbus for the wake rule.
package msgtext

import (
	"fmt"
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

// Clean is text as it is queued: Strip's text with every line that starts
// with a fixed prefix quoted. Clean it once, where it is stored: its quotes
// would count toward the limit the next time.
func Clean(text string) (string, error) {
	s, err := Strip(text)
	if err != nil {
		return "", err
	}
	return QuoteForged(s), nil
}

// Strip is the sender's own text: control characters stripped (line breaks
// kept as LF, tabs kept — what the host's paste keeps), surrounding space
// trimmed, at most MaxTextRunes. Text it returned passes it unchanged. Empty
// and over-long text are *workbenchfolders.Refusal.
func Strip(text string) (string, error) {
	s := strings.TrimSpace(sessionhost.PasteText(text, true, false))
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return "", &workbenchfolders.Refusal{Code: CodeEmpty, Detail: "the message has no text."}
	case n > MaxTextRunes:
		return "", &workbenchfolders.Refusal{Code: CodeTooLong,
			Detail: fmt.Sprintf("the message is %d characters; at most %d.", n, MaxTextRunes)}
	}
	return s, nil
}

// QuoteForged puts "> " before every line of s (already LF-only) that
// starts, after leading blanks, with a fixed prefix.
func QuoteForged(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		t := strings.TrimLeft(l, " \t")
		for _, p := range forgedPrefixes {
			if strings.HasPrefix(t, p) {
				lines[i] = "> " + l
				break
			}
		}
	}
	return strings.Join(lines, "\n")
}
