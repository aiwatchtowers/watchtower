package sessionfeed

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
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

// quoteWords is s split on whitespace. A token that holds a letter or digit
// is stripped of the prose punctuation around it ("да," is "да") and
// Unicode case-folded (cases.Fold: "STRASSE" and "Straße" fold alike). Any
// other token is kept verbatim, case included — "Ⓐ" is never "ⓐ", "*?" never
// "*", "<" never ">" — except a dash-only token (isDashToken: "—", "--",
// "‐", "…"), which is prose and dropped.
func quoteWords(s string) []string {
	var out []string
	fold := cases.Fold() // a Caser keeps state: one per call
	for _, w := range strings.Fields(s) {
		switch {
		case hasWordRune(w):
			out = append(out, fold.String(strings.TrimRight(strings.TrimLeft(w, quoteLeadingPunct), quoteTrailingPunct)))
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
// session id), its position among that conversation's owner messages, its
// whole text as the feed shows it, and the part of it that counts as the
// owner's words for a quote (ownerEvidence; "" = none). A launch prompt is
// recognised by Text, never by Evidence, and only Evidence is quoted.
type OwnerTurn struct {
	Conversation string
	Index        int
	Text         string
	Evidence     string
}

// OwnerTurns reads the owner's messages from the main transcript of every
// conversation, in order, with Parse / ParseCodex: owner entries only, never
// agent, Watchtower, brief, peer, event or ask-answer lines, and never a
// subagent transcript. Every owner entry is listed, with Evidence empty or
// cut to the owner's words when it holds text the owner did not type
// (ownerEvidence) — the feed still shows it whole. A conversation with no path, or whose file is gone or
// not a regular file, is listed in missing by its agent session id; err is
// only a read or decode failure of a file that exists.
func OwnerTurns(convs []Conversation) (turns []OwnerTurn, missing []string, err error) {
	return OwnerTurnsContext(context.Background(), convs)
}

// OwnerTurnsContext is OwnerTurns under ctx, as BuildContext. A conversation
// its PulledFeed read only in part gives its turns and is in missing too.
func OwnerTurnsContext(ctx context.Context, convs []Conversation) (turns []OwnerTurn, missing []string, err error) {
	for _, c := range convs {
		if c.Path == "" {
			missing = append(missing, c.AgentSessionID)
			continue
		}
		res, err := readConversation(ctx, c, nil)
		if err != nil {
			return nil, nil, err
		}
		if res == nil {
			missing = append(missing, c.AgentSessionID)
			continue
		}
		if res.Unknown[unreadZstd] > 0 || res.Unknown[tooLargeZstd] > 0 {
			return nil, nil, fmt.Errorf("transcript %s: the compressed rollout could not be read", filepath.Base(c.Path))
		}
		if res.Partial {
			missing = append(missing, c.AgentSessionID)
		}
		n := 0
		for _, e := range res.Entries {
			if e.Kind != KindOwner {
				continue
			}
			evidence := ""
			if !e.harnessContent {
				evidence, _ = ownerEvidence(e.Text)
			}
			turns = append(turns, OwnerTurn{Conversation: c.AgentSessionID, Index: n, Text: e.Text, Evidence: evidence})
			n++
		}
	}
	return turns, missing, nil
}

// Owner entries the feed shows on the owner's side whose text is not all
// the owner's typing (besides typedByOthers' markers, which also catch a
// teammate envelope the parser kept whole).
const (
	// The output of a command the owner ran with "!" (Claude Code writes it
	// as a user line): whatever the command printed, files the agent wrote
	// included.
	bashStdout = "<bash-stdout>"
	bashStderr = "<bash-stderr>"
	// The Watchman journal's Correct… line (WatchmanJournalCopy.correctionLine):
	// `Watchman decided "<question>" as "<choice>" while I was away. My
	// correction: <owner's text>`. The question and the choice come from an
	// agent's ask; only the text after the last marker is the owner's (a
	// marker inside the question cannot move the cut past the owner's words,
	// which come last).
	correctionLead   = `Watchman decided "`
	correctionMarker = " while I was away. My correction: "
)

// ownerEvidence is the part of an owner entry's text that counts as the
// owner's words for a quote; ok is false when none of it does. The text is
// read with its pastes unwrapped (a bracketed paste of another's line is
// still that line), and the whole record is left out when it holds, ANYWHERE,
// a marker of someone else's words (typedByOthers: Watchtower's lines are
// pasted at the cursor beside the owner's draft, with no line break), a
// teammate envelope, a "!" command's output, or a Watchman correction that
// does not open the record. The one cut: a record that opens with a
// correction and holds no other marker keeps only the owner's words after
// its last marker. False refusals are the accepted cost.
func ownerEvidence(text string) (string, bool) {
	flat := unwrapPasted(text)
	// A harness tag cut across a paste boundary is whole only once unwrapped.
	if hasHarnessContent(flat) || typedByOthers(flat) || strings.Contains(flat, mateEnvelopeLead) ||
		strings.Contains(flat, bashStdout) || strings.Contains(flat, bashStderr) {
		return "", false
	}
	if !strings.HasPrefix(flat, correctionLead) {
		if strings.Contains(flat, correctionLead) || strings.Contains(flat, correctionMarker) {
			return "", false
		}
		return flat, true
	}
	if strings.Count(flat, correctionLead) > 1 {
		return "", false
	}
	i := strings.LastIndex(flat, correctionMarker)
	if i < 0 {
		return "", false
	}
	words := strings.TrimSpace(flat[i+len(correctionMarker):])
	return words, words != ""
}

// DoubtMark opens a text of OwnerWords that may hold words that are not the
// owner's: the harness's, or an agent's beside a correction.
const DoubtMark = "[part of this message may not be the owner's] "

// OwnerWords is what the owner wrote in an owner entry, for a reader that must
// not lose a line of his: unlike ownerEvidence it drops a record only when all
// of it is someone else's ("" then): a "!" command's output, or one that opens
// as a teammate envelope or an agent message. A record that holds a harness
// marker, or more than one Watchman correction, is kept whole behind DoubtMark,
// as nothing tells whose each part is. One correction that opens the record
// gives the words after its last marker. Any other text stays as it is, also
// one that mentions a correction or an output tag. Lines typed by others are
// TypedByOthers'.
func OwnerWords(e Entry) string {
	flat := strings.TrimSpace(unwrapPasted(e.Text))
	switch {
	case flat == "", isBashOutput(flat), strings.HasPrefix(flat, mateEnvelopeLead), strings.HasPrefix(flat, agentMessageOpen):
		return ""
	case e.harnessContent, hasHarnessContent(flat), strings.Count(flat, correctionLead) > 1:
		return DoubtMark + e.Text
	case strings.HasPrefix(flat, correctionLead):
		if i := strings.LastIndex(flat, correctionMarker); i >= 0 {
			return strings.TrimSpace(flat[i+len(correctionMarker):])
		}
	}
	return flat
}

// isBashOutput reports whether text, trimmed, runs from an output tag of a "!"
// command to the close of one: words typed after a pasted output are not it.
func isBashOutput(text string) bool {
	opens := strings.HasPrefix(text, bashStdout) || strings.HasPrefix(text, bashStderr)
	return opens && (strings.HasSuffix(text, closeTag(bashStdout)) || strings.HasSuffix(text, closeTag(bashStderr)))
}

func closeTag(open string) string { return "</" + strings.TrimPrefix(open, "<") }

// NormalizeQuote is s as the quote matcher sees it: its tokens (quoteWords),
// joined by single spaces.
func NormalizeQuote(s string) string {
	return strings.Join(quoteWords(s), " ")
}
