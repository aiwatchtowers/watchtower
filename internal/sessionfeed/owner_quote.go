package sessionfeed

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Refusals of MatchOwnerQuote.
var (
	ErrQuoteNotFound = errors.New("owner_quote is not in the owner's messages of this session")
	ErrQuoteTooShort = errors.New("owner_quote is shorter than 3 words and is not a whole owner message")
)

// minQuoteWords is how many words a quote needs to count as a fragment of a
// longer owner message; a shorter one counts only as a whole message.
const minQuoteWords = 3

// Prose punctuation around a word that a quote may drop or keep: opening
// quotes and brackets before it, closing ones and sentence marks after it.
// A sign that changes a word's meaning (- + ! / ` …) before it is kept, so
// "-1" is never "1".
const (
	quoteLeadingPunct  = "\"'«»“”„‘’([{"
	quoteTrailingPunct = ".,;:?!…\"'«»“”„‘’)]}"
)

// quoteWords is s case-folded and split on whitespace. A token that holds a
// letter or digit is stripped of the prose punctuation around it ("да," is
// "да"). Any other token is kept verbatim — "*?" is never "*", "<"
// never ">" — except a dash-only token (isDashToken: "—", "--", "‐", "…"),
// which is prose and dropped.
func quoteWords(s string) []string {
	var out []string
	for _, w := range strings.Fields(strings.ToLower(s)) {
		switch {
		case hasWordRune(w):
			out = append(out, strings.TrimRight(strings.TrimLeft(w, quoteLeadingPunct), quoteTrailingPunct))
		case !isDashToken(w):
			out = append(out, w)
		}
	}
	return out
}

// isDashToken reports whether every rune of w is a Unicode dash (category
// Pd) or an ellipsis. U+2212 "−" is a math sign (Sm), so "−1" stays a word.
func isDashToken(w string) bool {
	return !strings.ContainsFunc(w, func(r rune) bool { return r != '…' && !unicode.Is(unicode.Pd, r) })
}

func hasWordRune(w string) bool {
	return strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// wordCount is how many of tokens hold a letter or a digit: an operator
// token is matched but is no word toward minQuoteWords.
func wordCount(tokens []string) int {
	n := 0
	for _, w := range tokens {
		if hasWordRune(w) {
			n++
		}
	}
	return n
}

// containsRun reports whether words holds run as a contiguous sequence of
// whole words.
func containsRun(words, run []string) bool {
	for i := 0; i+len(run) <= len(words); i++ {
		if slices.Equal(words[i:i+len(run)], run) {
			return true
		}
	}
	return false
}

// MatchOwnerQuote reports whether quote, case-folded and split into tokens
// (quoteWords), is in one of the owner's turns: a run of whole tokens
// holding at least minQuoteWords words (wordCount), or the whole turn (so a
// word cut in half never matches). nil when matched; ErrQuoteTooShort when it is only a short run
// inside a longer turn; ErrQuoteNotFound otherwise.
func MatchOwnerQuote(quote string, ownerTurns []string) error {
	q := quoteWords(quote)
	if len(q) == 0 {
		return ErrQuoteTooShort
	}
	long := wordCount(q) >= minQuoteWords
	fragment := false
	for _, turn := range ownerTurns {
		t := quoteWords(turn)
		if slices.Equal(t, q) || (long && containsRun(t, q)) {
			return nil
		}
		if containsRun(t, q) {
			fragment = true
		}
	}
	if fragment {
		return ErrQuoteTooShort
	}
	return ErrQuoteNotFound
}

// OwnerTurn is one owner message of a transcript: its conversation (agent
// session id), its position among that conversation's owner messages, and
// its text.
type OwnerTurn struct {
	Conversation string
	Index        int
	Text         string
}

// OwnerTurns reads the owner's messages from the main transcript of every
// conversation, in order, with Parse / ParseCodex: owner entries only, never
// agent, Watchtower, brief, peer, event or ask-answer lines, and never a
// subagent transcript. A conversation with no path, or whose file is gone or
// not a regular file, is listed in missing by its agent session id; err is
// only a read or decode failure of a file that exists.
func OwnerTurns(convs []Conversation) (turns []OwnerTurn, missing []string, err error) {
	for _, c := range convs {
		if c.Path == "" {
			missing = append(missing, c.AgentSessionID)
			continue
		}
		res, err := parseFile(c, 0)
		if err != nil {
			return nil, nil, err
		}
		if res == nil {
			missing = append(missing, c.AgentSessionID)
			continue
		}
		if res.Unknown["<zstd>"] > 0 || res.Unknown["<zstd-too-large>"] > 0 {
			return nil, nil, fmt.Errorf("transcript %s: the compressed rollout could not be read", filepath.Base(c.Path))
		}
		n := 0
		for _, e := range res.Entries {
			if e.Kind == KindOwner {
				turns = append(turns, OwnerTurn{Conversation: c.AgentSessionID, Index: n, Text: e.Text})
				n++
			}
		}
	}
	return turns, missing, nil
}

// NormalizeQuote is s as the quote matcher sees it: its words, case-folded
// and stripped of prose punctuation, joined by single spaces.
func NormalizeQuote(s string) string {
	return strings.Join(quoteWords(s), " ")
}
