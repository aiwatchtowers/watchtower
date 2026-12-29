package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

var (
	pasteOpenRe = regexp.MustCompile(`<pasted_content\b[^<>]*>`)
	// The lines chatstore writes around the passages the owner comments on
	// (commentBatch); a passage itself is a "> " quote.
	itemLineRe  = regexp.MustCompile(`^\d+\. (On this passage:|Under ".*":)$`)
	batchLineRe = regexp.MustCompile(`^(About these parts of your answers:` +
		`|Comments on the artifact ".*, version \d+\):|Please reply with a new version of this artifact under the same key.*)$`)
	// sentenceEndRe is the end of a sentence with the space after it, or a
	// blank line. A single line break ends none: the words before it may turn
	// the ones after it round.
	sentenceEndRe = regexp.MustCompile(`[.!?]+["'”’»)\]]*\s+|\n[^\S\n]*\n\s*`)
	// abbreviationRe is a last word whose full stop ends no sentence.
	abbreviationRe = regexp.MustCompile(`(?i)^[^\pL\pN]*((\pL\.)+|(etc|vs|cf|incl|excl|approx|resp|напр|др|см)\.)$`)
)

const (
	skillLineLead = "Use skill "
	skillLineTail = ": load it with load_skill first."
	refLineLead   = "REFERENCED: "
	answersLine   = "Answers:"
	answerArrow   = " → "
	// quoteCut stands in ownerWords for a cut inline quote, so the words on
	// its two sides do not join.
	quoteCut = "\uFFFC"
	// blockCut stands for a cut block or line of the app until the inline
	// quotes are cut, so one that runs across it is cut whole.
	blockCut = "\uFFFD"
)

// ownerWords are the parts of an owner's chat message that the owner wrote,
// each a run of lines with nothing between them: without marked pastes, fenced
// blocks, quoted lines, inline quotes (quoteCut in their place) and the lines
// the app puts around them. Of an answer to a question card only the answers
// to card's questions count (cardAnswers). A message that holds a line of
// Watchtower's or of another agent has none. A few words of the owner's lost
// this way are the accepted cost; text pasted with no mark at all, as the
// chat's composer sends a paste, cannot be told from typing.
func ownerWords(text string, card *chat.QuestionCard) []string {
	if sessionfeed.TypedByOthers(text) {
		return nil
	}
	lines := strings.Split(withoutPastes(unixLines(text)), "\n")
	if strings.HasPrefix(lines[0], skillLineLead) && strings.HasSuffix(lines[0], skillLineTail) {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == answersLine {
		return cardAnswers(strings.Join(lines[1:], "\n"), card)
	}
	var own []string
	cut := func() { own = append(own, blockCut) }
	// A ">" block runs to the next blank line, as in Markdown. The app marks
	// each line of a passage and puts the owner's comment right under it, so
	// the block under an itemLineRe line is only its marked lines.
	const (
		noQuote = iota
		quoteBlock
		itemQuote
	)
	fence, quote := "", noQuote
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, refLineLead) {
			break // the message's last block
		}
		mark := fenceMark(l)
		switch {
		case fence != "":
			if mark == l && strings.HasPrefix(mark, fence) {
				fence = ""
			}
		case mark != "":
			cut()
			fence, quote = mark, noQuote
		case itemLineRe.MatchString(l):
			cut()
			quote = itemQuote
		case strings.HasPrefix(l, ">"):
			cut()
			if quote == noQuote {
				quote = quoteBlock
			}
		case batchLineRe.MatchString(l):
			cut()
		case quote == quoteBlock && l != "":
			// a line of the quote that lost its ">"
		default:
			quote = noQuote
			own = append(own, l)
		}
	}
	var out []string
	for _, part := range strings.Split(cutQuotes(strings.Join(own, "\n")), blockCut) {
		out = appendPart(out, part)
	}
	return out
}

// cardAnswers are the owner's answers in body, the lines under "Answers:". The
// app writes "- <question> → <answer>" for each of card's questions in order
// (ChatQuestionAnswer.format), the question as the agent wrote it, line breaks
// too. So the questions are read off in that order, and the first text that
// does not follow it ends the answers: a line inside a question may look like
// an answer. An answer that is one of the options is taken as it is, any other
// without its inline quotes. There are none without a card, and none when a
// label of the card breaks a line: its rest would read as an answer.
func cardAnswers(body string, card *chat.QuestionCard) (out []string) {
	if card == nil {
		return nil
	}
	for _, q := range card.Questions {
		if slices.ContainsFunc(q.Options, func(o chat.QuestionOption) bool { return strings.ContainsAny(o.Label, "\r\n") }) {
			return nil
		}
	}
	for _, q := range card.Questions {
		rest, ok := strings.CutPrefix(body, "- "+unixLines(q.Question)+answerArrow)
		if !ok {
			break
		}
		var answer string
		answer, body, _ = strings.Cut(rest, "\n")
		answer = strings.TrimSpace(answer)
		if !slices.ContainsFunc(q.Options, func(o chat.QuestionOption) bool { return o.Label == answer }) {
			answer = cutQuotes(answer)
		}
		out = appendPart(out, answer)
	}
	return out
}

func appendPart(out []string, part string) []string {
	if part = strings.TrimSpace(part); part != "" {
		out = append(out, part)
	}
	return out
}

func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// sentence is one sentence of a part: the bytes from start to end, with the
// space after it. opens marks the first one of a paragraph.
type sentence struct {
	start, end int
	opens      bool
}

// sentences splits part. In doubt (an abbreviation, an ellipsis) it does not
// split: a longer sentence keeps more of what the owner said.
func sentences(part string) []sentence {
	var out []sentence
	start, opens := 0, true
	for _, at := range sentenceEndRe.FindAllStringIndex(part, -1) {
		end := part[at[0]:at[1]]
		blank := strings.Count(end, "\n") > 1
		if !blank && strings.HasPrefix(end, ".") && !strings.ContainsAny(end, "!?") {
			words := strings.Fields(part[start : at[0]+1])
			if strings.HasPrefix(end, "..") || abbreviationRe.MatchString(words[len(words)-1]) {
				continue
			}
		}
		out = append(out, sentence{start, at[1], opens})
		start, opens = at[1], blank
	}
	if start < len(part) {
		out = append(out, sentence{start, len(part), opens})
	}
	return out
}

// ownerContext is what the journal keeps for a quote that parts hold: the
// owner's paragraph around it on one line, or its sentence when the paragraph
// has more than most runes, so that a "not" the quote left out is kept. It
// refuses a quote that stands in two different sentences, one from a question,
// and one whose sentence is too long to keep.
func ownerContext(parts []string, quote string, most int) (string, error) {
	q := strings.Fields(sessionfeed.NormalizeQuote(quote))
	var said, kept string
	asked := false
	for _, part := range parts {
		if sessionfeed.MatchOwnerQuote(quote, []string{part}) != nil {
			continue
		}
		all := sentences(part)
		var words []string
		var in []int // the sentence of each word
		for i, s := range all {
			for _, w := range strings.Fields(sessionfeed.NormalizeQuote(part[s.start:s.end])) {
				words, in = append(words, w), append(in, i)
			}
		}
		for i := 0; i+len(q) <= len(words); i++ {
			if !slices.Equal(words[i:i+len(q)], q) {
				continue
			}
			from, to := in[i], in[i+len(q)-1]
			own := part[all[from].start:all[to].end]
			line := journalLine(own)
			if said != "" {
				if line != said {
					return "", errUnclearQuote
				}
				continue
			}
			said, asked = line, isQuestion(own)
			for !all[from].opens {
				from--
			}
			for to+1 < len(all) && !all[to+1].opens {
				to++
			}
			kept = journalLine(part[all[from].start:all[to].end])
		}
	}
	switch {
	case said == "":
		return "", errNotOwnerWords
	case asked:
		return "", errQuestionQuote
	case utf8.RuneCountInString(kept) <= most:
		return kept, nil
	case utf8.RuneCountInString(said) <= most:
		return said, nil
	}
	return "", errLongSentence
}

// isQuestion reports whether s holds a question mark, one inside a link or a
// path aside.
func isQuestion(s string) bool {
	return slices.ContainsFunc(strings.Fields(s), func(w string) bool {
		if strings.ContainsAny(w, "/=") {
			w = w[len(strings.TrimRightFunc(w, func(r rune) bool { return !wordRune(r) })):]
		}
		return strings.ContainsAny(w, "?？؟")
	})
}

// journalLine is s as the journal shows it, “…” for a cut inline quote.
func journalLine(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), quoteCut, "“…”")
}

// cutQuotes puts quoteCut in place of each inline quote of s: "…", “…”, «…»,
// „…“ and `…`. A mark that never closes is an ordinary character.
func cutQuotes(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i := 0; i < len(r); {
		n := markRun(r, i)
		end := quoteEnd(r, i, n)
		if end == 0 {
			b.WriteString(string(r[i : i+n]))
			i += n
			continue
		}
		if i > 0 && wordRune(r[i-1]) {
			b.WriteByte(' ')
		}
		b.WriteString(quoteCut)
		if end < len(r) && wordRune(r[end]) {
			b.WriteByte(' ')
		}
		i = end
	}
	return b.String()
}

// markRun is how many runes the mark at i has: a run of backticks is one mark.
func markRun(r []rune, i int) int {
	n := 1
	for r[i] == '`' && i+n < len(r) && r[i+n] == '`' {
		n++
	}
	return n
}

// quoteEnd is the index after the inline quote that the mark of n runes at i
// opens, 0 when it opens none.
func quoteEnd(r []rune, i, n int) int {
	switch r[i] {
	case '“':
		return pairEnd(r, i, "”")
	case '«':
		return pairEnd(r, i, "»")
	case '„':
		return pairEnd(r, i, "“”")
	case '"', '`':
		return sameMarkEnd(r, i, n)
	}
	return 0
}

// pairEnd is the index after the mark that closes the one at i, past nested
// pairs of the same kind; with an inner mark left open, after the last closing
// one.
func pairEnd(r []rune, i int, closing string) int {
	depth, last := 0, 0
	for j := i; j < len(r); j++ {
		switch {
		case r[j] == r[i]:
			depth++
		case strings.ContainsRune(closing, r[j]):
			last = j + 1
			if depth--; depth == 0 {
				return last
			}
		}
	}
	return last
}

// sameMarkEnd is quoteEnd for a mark that closes with itself. One right after
// a word opens nothing (5", an apostrophe typed as a backtick), but a straight
// one between two words does. It closes at the next mark that stands at the
// end of a word, past nested straight pairs; with an inner one left open, after
// the last such mark; with none, at the next mark.
func sameMarkEnd(r []rune, i, n int) int {
	wordAt := func(j int) bool { return j >= 0 && j < len(r) && wordRune(r[j]) }
	if wordAt(i-1) && (r[i] == '`' || !wordAt(i+n)) {
		return 0
	}
	depth, first, last := 1, 0, 0
	for j := i + n; j < len(r); j += markRun(r, j) {
		m := markRun(r, j)
		if r[j] != r[i] || m != n {
			continue
		}
		switch {
		case !unicode.IsSpace(r[j-1]) && !wordAt(j+m):
			last = j + m
			if depth--; depth == 0 {
				return last
			}
		case r[j] == '"' && !wordAt(j-1) && wordAt(j+m):
			depth++
		}
		if first == 0 {
			first = j + m
		}
	}
	return max(first, last)
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// withoutPastes puts a quoted line in place of each <pasted_content …> block.
// The closing tag carries the opening one's attributes, so a paste that holds
// another closing tag stays whole; a block that never closes runs to the end.
func withoutPastes(text string) string {
	var b strings.Builder
	for {
		loc := pasteOpenRe.FindStringIndex(text)
		if loc == nil {
			return b.String() + text
		}
		b.WriteString(text[:loc[0]] + "\n>\n\n")
		closing := "</" + text[loc[0]+1:loc[1]]
		end := strings.Index(text[loc[1]:], closing)
		if end < 0 {
			return b.String()
		}
		text = text[loc[1]+end+len(closing):]
	}
}

// fenceMark is the run of three or more backticks or tildes l starts with, ""
// when it starts with none.
func fenceMark(l string) string {
	for _, c := range []string{"`", "~"} {
		if n := len(l) - len(strings.TrimLeft(l, c)); n >= 3 {
			return l[:n]
		}
	}
	return ""
}

// answeredCard is the question card of the reply that the owner's message msg
// of chat conv answers, the newest one before it on its branch without
// Watchman's own notes; nil when there is none or it asks nothing.
func answeredCard(ctx context.Context, d *db.DB, conv, msg int64) (*chat.QuestionCard, error) {
	path, err := db.ChatPathTx(ctx, d, conv, msg)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the chat
	}
	on, args := path.OnPathSQL()
	var reply string
	err = d.QueryRowContext(ctx, `SELECT m.text FROM chat_messages m WHERE m.conversation_id = ? AND m.id < ? AND m.role = 'assistant'
		AND `+db.NotWatchmanNoteSQL+` AND `+on+` ORDER BY m.id DESC LIMIT 1`, append([]any{conv, msg}, args...)...).Scan(&reply)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // no card is a plain answer
	}
	if err != nil {
		return nil, fmt.Errorf("reading the reply before message %d: %w", msg, err)
	}
	_, card := chat.ParseQuestionCard(reply, true)
	return card, nil
}
