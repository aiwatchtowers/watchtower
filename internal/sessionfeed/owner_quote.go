package sessionfeed

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Refusals of MatchOwnerQuote.
var (
	ErrQuoteNotFound = errors.New("owner_quote is not in the owner's messages of this session")
	ErrQuoteTooShort = errors.New("owner_quote is shorter than 3 words and is not a whole owner message")
)

// minQuoteWords is how many words a quote needs to count as a fragment of a
// longer owner message; a shorter one counts only as a whole message.
const minQuoteWords = 3

// normalizeQuote collapses whitespace runs to single spaces, trims and
// case-folds s.
func normalizeQuote(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// MatchOwnerQuote reports whether quote, whitespace-normalized and
// case-folded, is in one of the owner's turns: a substring of at least
// minQuoteWords words, or the whole turn. nil when matched; ErrQuoteTooShort
// when it is only a short fragment of a turn; ErrQuoteNotFound otherwise.
func MatchOwnerQuote(quote string, ownerTurns []string) error {
	q := normalizeQuote(quote)
	if q == "" {
		return ErrQuoteTooShort
	}
	long := len(strings.Fields(q)) >= minQuoteWords
	fragment := false
	for _, turn := range ownerTurns {
		t := normalizeQuote(turn)
		if t == q || (long && strings.Contains(t, q)) {
			return nil
		}
		if strings.Contains(t, q) {
			fragment = true
		}
	}
	if fragment {
		return ErrQuoteTooShort
	}
	return ErrQuoteNotFound
}

// OwnerTurns reads the owner's messages from the main transcript of every
// conversation, in order, with Parse / ParseCodex: owner entries only, never
// agent, Watchtower, brief, peer, event or ask-answer lines, and never a
// subagent transcript. A conversation with no path, or whose file is gone or
// not a regular file, is listed in missing by its agent session id; err is
// only a read or decode failure of a file that exists.
func OwnerTurns(convs []Conversation) (turns []string, missing []string, err error) {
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
		for _, e := range res.Entries {
			if e.Kind == KindOwner {
				turns = append(turns, e.Text)
			}
		}
	}
	return turns, missing, nil
}
