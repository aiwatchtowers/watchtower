package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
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
	sentenceEndRe = regexp.MustCompile(`[.!?…]\s+|\n[^\S\n]*\n\s*`)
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
	var out, part []string
	flush := func() {
		out = appendPart(out, strings.Join(part, "\n"))
		part = nil
	}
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
			flush()
			fence, quote = mark, noQuote
		case itemLineRe.MatchString(l):
			flush()
			quote = itemQuote
		case strings.HasPrefix(l, ">"):
			flush()
			if quote == noQuote {
				quote = quoteBlock
			}
		case batchLineRe.MatchString(l):
			flush()
		case quote == quoteBlock && l != "":
			// a line of the quote that lost its ">"
		default:
			quote = noQuote
			part = append(part, l)
		}
	}
	flush()
	return out
}

// cardAnswers are the owner's answers in body, the lines under "Answers:". The
// app writes "- <question> → <answer>" for each of card's questions in order
// (ChatQuestionAnswer.format), the question as the agent wrote it, line breaks
// too. So the questions are read off in that order, and the first text that
// does not follow it ends the answers: a line inside a question may look like
// an answer. Without a card there are none.
func cardAnswers(body string, card *chat.QuestionCard) (out []string) {
	if card == nil {
		return nil
	}
	for _, q := range card.Questions {
		rest, ok := strings.CutPrefix(body, "- "+unixLines(q.Question)+answerArrow)
		if !ok {
			break
		}
		var answer string
		answer, body, _ = strings.Cut(rest, "\n")
		out = appendPart(out, answer)
	}
	return out
}

func appendPart(out []string, part string) []string {
	if part = strings.TrimSpace(cutQuotes(part)); part != "" {
		out = append(out, part)
	}
	return out
}

func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// ownerSentence is the owner's sentence, or run of sentences, in parts that
// holds the matched quote, on one line, so that a "not" or a question mark the
// quote left out is kept. A sentence of more than most runes gives the quote.
func ownerSentence(parts []string, quote string, most int) string {
	for _, part := range parts {
		holds := func(s string) bool { return sessionfeed.MatchOwnerQuote(quote, []string{s}) == nil }
		if !holds(part) {
			continue
		}
		cuts := []int{0}
		for _, at := range sentenceEndRe.FindAllStringIndex(part, -1) {
			cuts = append(cuts, at[1])
		}
		if last := len(cuts) - 1; cuts[last] != len(part) {
			cuts = append(cuts, len(part))
		}
		n := len(cuts) - 1
		end := cuts[1+sort.Search(n-1, func(i int) bool { return holds(part[:cuts[i+1]]) })]
		start := cuts[n-1-sort.Search(n-1, func(i int) bool {
			from := cuts[n-1-i]
			return from < end && holds(part[from:end])
		})]
		s := strings.ReplaceAll(strings.Join(strings.Fields(part[start:end]), " "), quoteCut, "“…”")
		if utf8.RuneCountInString(s) <= most {
			return s
		}
		break
	}
	return quote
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
