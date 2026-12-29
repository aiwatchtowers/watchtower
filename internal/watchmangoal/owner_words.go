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
	// blank line, in tidy text. A single line break ends none: the words before
	// it may turn the ones after it round.
	sentenceEndRe = regexp.MustCompile(`[.!` + questionMarks + `]+["'”’»)\]]*\s+|\n *\n\s*`)
	// abbreviationRe is a last word whose full stop ends no sentence.
	abbreviationRe = regexp.MustCompile(`(?i)^[^\pL\pN]*((\pL\.)+|(etc|vs|cf|incl|excl|approx|resp|напр|др|см)\.)$`)
	// numberedRe tells a text that numbers its parts, on lines or in a row: the
	// full stop of a bare number ends no sentence there.
	numberedRe = regexp.MustCompile(`(?:^|\s)1\.\s|(?:^|\n) *\d+\.\s`)
	numberRe   = regexp.MustCompile(`^\d+\.$`)
	// itemRe is a line that starts a list item; looseItemRe is one after blank
	// lines, which belongs to the text before them.
	itemRe      = regexp.MustCompile(`^ *(?:[-*•]|\d+[.)])(?: |$)`)
	looseItemRe = regexp.MustCompile(`\n[ \n]*\n( *(?:[-*•]|\d+[.)])[ \n])`)
	wordRe      = regexp.MustCompile(`[^ \n]+`)
)

const (
	skillLineLead = "Use skill "
	skillLineTail = ": load it with load_skill first."
	refLineLead   = "REFERENCED: "
	answersLine   = "Answers:"
	answerArrow   = " → "
	otherAnswer   = "Other: " // before what the owner typed instead of an option
	questionMarks = "?？؟"
	// quoteCut stands in ownerWords for a cut inline quote, so the words on
	// its two sides do not join.
	quoteCut = "\uFFFC"
	// blockCut stands for a cut block or line of the app until the inline
	// quotes are cut, so one that runs across it is cut whole.
	blockCut = "\uFFFD"
	// left is journalLine's mark for words left out between two others.
	left = "…"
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
	lines := strings.Split(withoutPastes(plainText(text)), "\n")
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
	for _, line := range lines {
		l := strings.TrimSpace(line)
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
			own = append(own, line)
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
// an answer. An answer that is one of the options is taken as it is, any other,
// and one the owner may have typed, without its inline quotes. There are none without a card, and none when a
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
		rest, ok := strings.CutPrefix(body, "- "+plainText(q.Question)+answerArrow)
		if !ok {
			break
		}
		var answer string
		answer, body, _ = strings.Cut(rest, "\n")
		answer = strings.TrimSpace(answer)
		if strings.Contains(answer, otherAnswer) ||
			!slices.ContainsFunc(q.Options, func(o chat.QuestionOption) bool { return plainText(o.Label) == answer }) {
			answer = cutQuotes(answer)
		}
		out = appendPart(out, answer)
	}
	return out
}

func appendPart(out []string, part string) []string {
	if strings.TrimSpace(part) != "" {
		out = append(out, strings.Trim(part, "\n")) // a list's first line keeps its indent
	}
	return out
}

// plainText is s with Unix line ends and a space for each character that marks
// a cut here.
func plainText(s string) string {
	return strings.NewReplacer("\r\n", "\n", quoteCut, " ", blockCut, " ").Replace(strings.ToValidUTF8(s, blockCut))
}

// sentence is one sentence of a part: the bytes from start to end, with the
// space after it. opens marks the first one of a paragraph.
type sentence struct {
	start, end int
	opens      bool
}

// sentences splits part. In doubt (an abbreviation, an ellipsis, a number that may
// open the next part) it does not split: a longer sentence keeps more of what the owner said.
func sentences(part string) []sentence {
	var out []sentence
	start, opens, numbered := 0, true, numberedRe.MatchString(part)
	for _, at := range sentenceEndRe.FindAllStringIndex(part, -1) {
		end := part[at[0]:at[1]]
		blank := strings.Count(end, "\n") > 1
		if !blank && strings.HasPrefix(end, ".") && !strings.ContainsAny(end, "!"+questionMarks) {
			words := strings.Fields(part[start : at[0]+1])
			last := words[len(words)-1]
			if strings.HasPrefix(end, "..") || abbreviationRe.MatchString(last) || (numbered && numberRe.MatchString(last)) {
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

// ownerContext is what the journal keeps for a quote that parts hold, on one
// line, so that a "not" the quote left out is kept: its list item with what
// leads to it (itemContext), else the owner's paragraph around it, or its
// sentence when the paragraph has more than most runes. It refuses a quote that
// stands in two places that differ, one from a question, and one whose sentence
// or item is too long to keep.
func ownerContext(parts []string, quote string, most int) (string, error) {
	q := strings.Fields(sessionfeed.NormalizeQuote(quote))
	var said, kept string
	asked := false
	for _, part := range parts {
		if sessionfeed.MatchOwnerQuote(quote, []string{part}) != nil {
			continue
		}
		part = tidy(part)
		var words []string
		var at [][]int // where each word stands
		for _, loc := range wordRe.FindAllStringIndex(part, -1) {
			for _, w := range strings.Fields(sessionfeed.NormalizeQuote(part[loc[0]:loc[1]])) {
				words, at = append(words, w), append(at, loc)
			}
		}
		for i := 0; i+len(q) <= len(words); i++ {
			if !slices.Equal(words[i:i+len(q)], q) {
				continue
			}
			from, to := at[i][0], at[i+len(q)-1][1]
			own, around, question := itemContext(part, from, to)
			if own == "" {
				own, around = sentenceContext(part, from, to)
				question = isQuestion(own)
			}
			if said != "" && (own != said || around != kept) {
				return "", errUnclearQuote
			}
			said, kept, asked = own, around, question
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

// tidy is part with only plain spaces and line breaks, and without the blank
// lines before a list item.
func tidy(part string) string {
	part = strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, part)
	return looseItemRe.ReplaceAllString(part, "\n$1")
}

// sentenceContext is the sentence of part that holds the bytes from..to (all of
// them, when it runs over more), and its paragraph.
func sentenceContext(part string, from, to int) (own, around string) {
	all := sentences(part)
	a, b := 0, len(all)-1
	for a+1 < len(all) && all[a+1].start <= from {
		a++
	}
	for b > a && all[b-1].end >= to {
		b--
	}
	own = journalLine(part[all[a].start:all[b].end])
	for !all[a].opens {
		a--
	}
	for b+1 < len(all) && !all[b+1].opens {
		b++
	}
	return own, journalLine(part[all[a].start:all[b].end])
}

// itemContext is the list item of part that holds the bytes from..to, "" when
// they start in none, after what leads to it: the text right before the list,
// the items it is nested in, and a line between the items that may lead the
// rest. Other items are left out, so a question in one does not count, with
// one exception: under a lead that ends no sentence, a question mark in the
// last item may be the lead's.
func itemContext(part string, from, to int) (own, around string, question bool) {
	lines := strings.Split(part, "\n")
	first, last, offset := 0, 0, 0
	for i, l := range lines {
		if offset <= from {
			first = i
		}
		if offset < to {
			last = i
		}
		offset += len(l) + 1
	}
	blank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }
	indent := func(i int) int { return len(lines[i]) - len(strings.TrimLeft(lines[i], " ")) }
	top, list := first, -1
	for ; top >= 0 && !blank(top); top-- {
		if itemRe.MatchString(lines[top]) {
			list = top
		}
	}
	if list < 0 {
		return "", "", false
	}
	top++
	for !itemRe.MatchString(lines[first]) {
		first--
	}
	last++
	for last < len(lines) && !blank(last) && !itemRe.MatchString(lines[last]) {
		last++
	}

	keep := make([]bool, first)
	for i, in := first-1, indent(first); i >= list; i-- {
		if itemRe.MatchString(lines[i]) && indent(i) < in {
			keep[i], in = true, indent(i)
		}
	}
	for i, item := list, list; i < first; i++ {
		if itemRe.MatchString(lines[i]) {
			item = i
		} else {
			keep[i] = keep[item] || indent(i) <= indent(item)
		}
	}
	var said []string
	open := false
	if top < list {
		lead := strings.Join(lines[top:list], "\n")
		start := len(lead) - len(strings.TrimLeft(lines[list-1], " "))
		all := sentences(lead)
		a := len(all) - 1
		for all[a].start > start {
			a--
		}
		said = append(said, lead[all[a].start:])
		open = !strings.ContainsAny(lead[len(strings.TrimRight(lead, " .!")):], ".!")
	}
	for i := list; i < first; i++ {
		switch {
		case keep[i]:
			said = append(said, lines[i])
		case len(said) > 0 && said[len(said)-1] != left:
			said = append(said, left)
		}
	}
	own = journalLine(strings.Join(append(said, lines[first:last]...), " "))

	end := last
	for i := last; open && i < len(lines) && !blank(i); i++ {
		if itemRe.MatchString(lines[i]) {
			last = i
		}
		end = i + 1
	}
	return own, own, isQuestion(own) || isQuestion(strings.Join(lines[last:end], " "))
}

// isQuestion reports whether s holds a question mark, one inside a link or a
// path aside.
func isQuestion(s string) bool {
	return slices.ContainsFunc(strings.Fields(s), func(w string) bool {
		if strings.ContainsAny(w, "/=") {
			w = w[len(strings.TrimRightFunc(w, func(r rune) bool { return !wordRune(r) })):]
		}
		return strings.ContainsAny(w, questionMarks)
	})
}

// journalLine is s as the journal shows it, “…” for a cut inline quote.
func journalLine(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), quoteCut, "“…”")
}

// quoteMarks are the marks that open an inline quote.
const quoteMarks = "“«„\"`"

// cutQuotes puts quoteCut in place of each inline quote of s: "…", “…”, «…»,
// „…“ and `…`. A mark that never closes is an ordinary character. The quotes
// are looked for in reading order and again for each mark alone, and a word in
// any of them is cut: an open mark that closes on one inside another quote
// does not bare the rest of it.
func cutQuotes(s string) string {
	r := []rune(s)
	quoted := make([]bool, len(r))
	for _, marks := range append(strings.Split(quoteMarks, ""), quoteMarks) {
		for i := 0; i < len(r); {
			n := markRun(r, i)
			end := i + n
			if strings.ContainsRune(marks, r[i]) {
				if e := quoteEnd(r, i, n); e > 0 {
					end = e
					for j := i; j < end; j++ {
						quoted[j] = true
					}
				}
			}
			i = end
		}
	}
	var b strings.Builder
	for i, c := range r {
		switch {
		case !quoted[i]:
			if i > 0 && quoted[i-1] && wordRune(c) {
				b.WriteByte(' ')
			}
			b.WriteRune(c)
		case i == 0 || !quoted[i-1]:
			if i > 0 && wordRune(r[i-1]) {
				b.WriteByte(' ')
			}
			b.WriteString(quoteCut)
		}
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
