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
	numberedRe = regexp.MustCompile(`(?:^|\s)1(?:\.\d+)*\.\s|(?:^|\n) *\d+(?:\.\d+)*\.\s`)
	numberRe   = regexp.MustCompile(`^\d+(?:\.\d+)*\.$`)
	// itemRe is a line that starts a list item, with its marker.
	itemRe = regexp.MustCompile(`^ *([-*•]|\d+(?:\.\d+)*[.)])(?: |$)`)
	// afterCutRe is text that ends in a cut quotation with no punctuation after
	// it, an item's marker aside.
	afterCutRe = regexp.MustCompile(quoteCut + `[^\pL\pN.,;:!?…–—]*(?:\n *\d+(?:\.\d+)*[.)] )?$`)
	wordRe     = regexp.MustCompile(`[^ \n]+`)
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
	// quoteDoubt stands for text whose quotation marks pair in no sure way: no
	// text that holds it is kept.
	quoteDoubt = "\uFFFE"
	// typedMark stands after otherAnswer of the app. A lone dash is no word in
	// sessionfeed's match.
	typedMark = "⸺ "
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
// chat's composer sends a paste, cannot be told from typing. sure is the same
// without the words that an unclosed quote may hold (cutQuotes).
func ownerWords(text string, card *chat.QuestionCard) (words, sure []string) {
	if sessionfeed.TypedByOthers(text) {
		return nil, nil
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
	all, certain := cutQuotes(strings.Join(own, "\n"))
	for _, part := range strings.Split(all, blockCut) {
		words = appendPart(words, part)
	}
	for _, part := range strings.Split(certain, blockCut) {
		sure = appendPart(sure, part)
	}
	return words, sure
}

// cardAnswers are the owner's answers in body, the lines under "Answers:". The
// app writes "- <question> → <answer>" for each of card's questions in order
// (ChatQuestionAnswer.format), the question as the agent wrote it, line breaks
// too. So the questions are read off in that order, and the first text that
// does not follow it ends the answers: a line inside a question may look like
// an answer. An answer that is one of the options is taken as it is, any other,
// and one the owner may have typed, without its inline quotes, what the owner
// typed apart from the app's words before it. There are none without a card, and
// none when a label of the card breaks a line: its rest would read as an answer.
func cardAnswers(body string, card *chat.QuestionCard) (words, sure []string) {
	if card == nil {
		return nil, nil
	}
	for _, q := range card.Questions {
		if slices.ContainsFunc(q.Options, func(o chat.QuestionOption) bool { return strings.ContainsAny(o.Label, "\r\n") }) {
			return nil, nil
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
		certain := answer
		if picked, typed, other := strings.Cut(answer, otherAnswer); other {
			picked, certain = cutQuotes(picked)
			typed, typedCertain := cutQuotes(typed)
			answer, certain = picked+otherAnswer+typedMark+typed, certain+otherAnswer+typedMark+typedCertain
		} else if !slices.ContainsFunc(q.Options, func(o chat.QuestionOption) bool { return plainText(o.Label) == answer }) {
			answer, certain = cutQuotes(answer)
		}
		words, sure = appendPart(words, answer), appendPart(sure, certain)
	}
	return words, sure
}

func appendPart(out []string, part string) []string {
	if strings.TrimSpace(part) != "" {
		out = append(out, strings.Trim(part, "\n")) // a list's first line keeps its indent
	}
	return out
}

// plainText is s with Unix line ends and without the characters that mark
// something here.
func plainText(s string) string {
	return strings.NewReplacer("\r\n", "\n", quoteCut, " ", blockCut, " ", quoteDoubt, " ", strings.TrimSpace(typedMark), "—").Replace(strings.ToValidUTF8(s, blockCut))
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
// line, so that a "not" the quote left out is kept: its list without the items
// beside its own (itemContext), else the owner's paragraph around it, or its
// sentence when the paragraph has more than most runes. It refuses a quote that
// stands in two places that differ, one from a question, and one whose sentence
// or item is too long to keep. Where it is not sure whose words the quote or the
// ones beside it are, it refuses too: a place that sure lacks, a cut quotation
// right before the quote (Do "not ever" keep it), and quoteDoubt in the text.
func ownerContext(parts, sure []string, quote string, most int) (string, error) {
	q := strings.Fields(sessionfeed.NormalizeQuote(quote))
	if places(parts, q) != places(sure, q) {
		return "", errNotOwnerWords
	}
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
			if m := afterCutRe.FindString(part[:from]); m != "" && !strings.Contains(m, "\n\n") {
				return "", errNotOwnerWords
			}
			own, question := itemContext(part, from, to)
			around := own
			switch {
			case own != "" && question:
				return "", errQuestionQuote // the list may be asked about in one place only
			case own == "":
				own, around = sentenceContext(part, from, to)
				question = isQuestion(own)
			}
			if said != "" && (own != said || around != kept) {
				return "", errUnclearQuote
			}
			said, kept, asked = own, around, asked || question
		}
	}
	switch {
	case said == "":
		return "", errNotOwnerWords
	case asked:
		return "", errQuestionQuote
	case utf8.RuneCountInString(kept) > most:
		kept = said
	}
	switch {
	case utf8.RuneCountInString(kept) > most:
		return "", errLongSentence
	case strings.Contains(kept, quoteDoubt):
		return "", errNotOwnerWords
	}
	return kept, nil
}

// places is in how many places of parts the words q stand.
func places(parts, q []string) (n int) {
	for _, part := range parts {
		words := strings.Fields(sessionfeed.NormalizeQuote(part))
		for i := 0; i+len(q) <= len(words); i++ {
			if slices.Equal(words[i:i+len(q)], q) {
				n++
			}
		}
	}
	return n
}

// tidy is part with only plain spaces and line breaks, the tabs that indent a
// line as spaces up to the next multiple of four, and one blank line for more.
// The blank lines before an item or an indented line go: it belongs to the text
// before them. An indented line that is no item loses its indent there under a
// list, as it may speak of the whole list.
func tidy(part string) string {
	var out []string
	gap, list := false, false // a blank line before this one; an item above it
	for _, l := range strings.Split(part, "\n") {
		text := strings.TrimLeftFunc(l, unicode.IsSpace)
		if text == "" {
			gap = len(out) > 0
			continue
		}
		indent := 0
		for _, r := range l[:len(l)-len(text)] {
			indent++
			if r == '\t' {
				indent = (indent + 3) / 4 * 4
			}
		}
		text = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return ' '
			}
			return r
		}, text)
		item := itemRe.MatchString(text)
		switch {
		case !gap || item:
		case indent == 0:
			out, list = append(out, ""), false
		case list:
			indent = 0
		}
		gap, list = false, list || item
		out = append(out, strings.Repeat(" ", indent)+text)
	}
	return strings.Join(out, "\n")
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

// listLine is one line of the block of text around a quote.
type listLine struct {
	text       string
	start, end int    // its bytes in the block
	indent     int    // in spaces
	marker     string // of an item, without its digits; "" for any other line
	item       int    // the line that starts the item it is in, -1 for none
}

// listBlock is the lines of part around the bytes from..to, up to a blank line
// on each side and with the paragraph after a list, with the first and the last
// line that hold them. A line belongs to the item above it when it is indented
// under it; one that is not may speak of the whole list.
func listBlock(part string, from, to int) (lines []listLine, first, last int) {
	start := 0
	if i := strings.LastIndex(part[:from], "\n\n"); i >= 0 {
		start = i + 2
	}
	end := len(part)
	if i := strings.Index(part[to:], "\n\n"); i >= 0 {
		end = to + i
		if slices.ContainsFunc(strings.Split(part[start:end], "\n"), itemRe.MatchString) {
			next := end + 2
			end = len(part)
			if i := strings.Index(part[next:], "\n\n"); i >= 0 {
				end = next + i
			}
		}
	}
	at, item := 0, -1
	for i, text := range strings.Split(part[start:end], "\n") {
		l := listLine{text: text, start: at, end: at + len(text), indent: len(text) - len(strings.TrimLeft(text, " "))}
		if m := itemRe.FindStringSubmatch(text); m != nil {
			l.marker = strings.Map(func(r rune) rune {
				if unicode.IsDigit(r) {
					return -1
				}
				return r
			}, m[1]) + " "
			item = i
		} else if item >= 0 && l.indent < lines[item].indent+2 {
			item = -1
		}
		l.item = item
		if start+at <= from {
			first = i
		}
		if start+at < to {
			last = i
		}
		at += len(text) + 1
		lines = append(lines, l)
	}
	return lines, first, last
}

// itemContext is what the journal keeps for the bytes from..to of part when
// they start in a list item or right under one, "" when they do not: all the
// text of its listBlock but the plain items beside it (plainItem), with left for
// what is cut. What is in doubt is kept, so a line that may turn the item round is
// never lost. question tells that a kept line has a question mark, or that a cut
// one may be the end of a kept question (openLead).
func itemContext(part string, from, to int) (kept string, question bool) {
	lines, first, last := listBlock(part, from, to)
	own := first
	for own >= 0 && lines[own].marker == "" {
		own--
	}
	if own < 0 {
		return "", false
	}
	// The item of the quote and those it is nested in: only an item beside one of
	// these can be cut.
	path := []listLine{lines[own]}
	for i := own - 1; i >= 0; i-- {
		if lines[i].marker != "" && lines[i].indent < path[len(path)-1].indent {
			path = append(path, lines[i])
		}
	}
	cut := make([]bool, len(lines))
	for i, l := range lines {
		switch {
		case l.item == i:
			cut[i] = i != own && lines[last].item != i && (i < first || i > last) &&
				slices.ContainsFunc(path, l.beside) && plainItem(lines, i)
		case l.item >= 0:
			cut[i] = cut[l.item]
		}
	}
	var said []string
	for i, l := range lines {
		switch {
		case !cut[i]:
			said = append(said, l.text)
		case len(said) == 0 || said[len(said)-1] != left:
			said = append(said, left)
		}
	}
	kept = journalLine(strings.Join(said, " "))
	return kept, isQuestion(kept) || openLead(lines, cut)
}

// beside reports whether two items are of one list: the same indent and the same
// kind of marker.
func (l listLine) beside(o listLine) bool {
	return l.marker != "" && l.marker == o.marker && l.indent == o.indent
}

// itemEnd is the line after the item that starts at i, without the items under
// it.
func itemEnd(lines []listLine, i int) int {
	end := i + 1
	for end < len(lines) && lines[end].item == i {
		end++
	}
	return end
}

// heading reports whether a line of the item that starts at i ends in a colon,
// marks after it aside.
func heading(lines []listLine, i int) bool {
	return slices.ContainsFunc(lines[i:itemEnd(lines, i)], func(l listLine) bool {
		return strings.ContainsAny(l.text[len(strings.TrimRightFunc(l.text, func(r rune) bool { return !wordRune(r) })):], ":：")
	})
}

// plainItem reports whether the item that starts at i says nothing of others: it
// is no heading, no other list follows under it, and the next line is an item,
// so it can not end this one's sentence.
func plainItem(lines []listLine, i int) bool {
	if heading(lines, i) {
		return false
	}
	end := itemEnd(lines, i)
	return end == len(lines) || lines[end].marker != "" && (lines[end].indent < lines[i].indent || lines[end].beside(lines[i]))
}

// openLead reports whether a question in a cut item may be that of a kept line
// before it: "Should we", or "Do these:", over a list whose last item ends in a
// question mark. A lead is the last line before an item that is not in one, is a
// heading or has the item under it; it is open when it ends no sentence. A list
// ends where no plain item follows, so each lead's own list counts.
func openLead(lines []listLine, cut []bool) bool {
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = l.text
	}
	starts := sentences(strings.Join(texts, "\n"))
	ends := func(i int) bool { // whether line i ends a sentence
		return slices.ContainsFunc(starts, func(s sentence) bool {
			return s.start > lines[i].end && s.start <= lines[i+1].start+lines[i+1].indent
		})
	}
	open := func(i, asked int) bool { // whether line i is an open lead of the item at asked
		if cut[i] || lines[i+1].marker == "" || ends(i) {
			return false
		}
		in := lines[i].item
		if in < 0 || heading(lines, in) {
			return true
		}
		lead, item := lines[in], lines[asked]
		return item.indent > lead.indent || item.indent == lead.indent && !item.beside(lead)
	}
	for asked := range lines {
		if !cut[asked] || lines[asked].item != asked {
			continue
		}
		end := itemEnd(lines, asked)
		if !isQuestion(strings.Join(texts[asked:end], " ")) ||
			end < len(lines) && lines[end].beside(lines[asked]) && !heading(lines, end) {
			continue
		}
		for i := range asked {
			if open(i, asked) {
				return true
			}
		}
	}
	return false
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

// journalLine is s as the journal shows it, “…” for a cut inline quote and
// without the app's words before a typed answer.
func journalLine(s string) string {
	return strings.NewReplacer(quoteCut, "“…”", otherAnswer+typedMark, "").Replace(strings.Join(strings.Fields(s), " "))
}

// maxEmphasis is how many words in quotation marks the owner's sentence may hold
// as the owner's own: Do "not" keep it.
const maxEmphasis = 2

// span is an inline quote with its marks: the first rune and the one after the
// last.
type span struct{ from, to int }

// cutQuotes puts quoteCut in place of each inline quote of s: "…", “…”, «…»,
// „…“ and `…`, and quoteDoubt where the marks pair in no sure way (quoteSpans). A
// mark with no pair is an ordinary character. One or two words in marks on a line
// that has others are the owner's emphasis and stay, marks included. sure is the
// same without the words that a mark left open may quote.
func cutQuotes(s string) (cut, sure string) {
	r := []rune(s)
	spans, unsure, open := quoteSpans(r)
	inQuote, marks := make([]bool, len(r)), make([]string, len(r))
	for _, q := range spans {
		for i := q.from; i < q.to; i++ {
			inQuote[i] = true
		}
	}
	put := func(q span, mark string) {
		for i := q.from; i < q.to; i++ {
			marks[i] = mark
		}
	}
	for _, q := range spans {
		if !emphasis(r, inQuote, q) {
			put(q, quoteCut)
		}
	}
	for _, q := range unsure {
		put(q, quoteDoubt)
	}
	cut = putMarks(r, marks)
	for _, q := range open {
		put(q, quoteDoubt)
	}
	return cut, putMarks(r, marks)
}

// putMarks is r with one mark in place of each run of runes that has it.
func putMarks(r []rune, marks []string) string {
	var b strings.Builder
	last := ""
	for i, c := range r {
		mark := marks[i]
		if mark != last && (mark == "" && wordRune(c) || last == "" && i > 0 && wordRune(r[i-1])) {
			b.WriteByte(' ')
		}
		switch {
		case mark == "":
			b.WriteRune(c)
		case mark != last:
			b.WriteString(mark)
		}
		last = mark
	}
	return b.String()
}

// emphasis reports whether q is at most maxEmphasis words of one line that has
// a word outside any quote.
func emphasis(r []rune, inQuote []bool, q span) bool {
	text := string(r[q.from:q.to])
	if strings.ContainsAny(text, "\n"+blockCut) || len(strings.Fields(sessionfeed.NormalizeQuote(text))) > maxEmphasis {
		return false
	}
	from, to := q.from, q.to
	for from > 0 && r[from-1] != '\n' {
		from--
	}
	for to < len(r) && r[to] != '\n' {
		to++
	}
	for i := from; i < to; i++ {
		if !inQuote[i] && wordRune(r[i]) {
			return true
		}
	}
	return false
}

// What a quotation mark may do where it stands.
type markSide int

const (
	noMark markSide = iota
	opensQuote
	closesQuote
	eitherSide
)

// quoteMarks is what quoteSpans has seen of one kind of mark.
type quoteMarks struct {
	count  int
	first  int   // the first mark that opened a quote, -1 before one
	last   int   // the end of the last mark
	closed int   // the end of the last mark that closed one
	open   []int // the marks that are open
	glued  bool  // one stands between two characters that tell nothing of its side
}

// quoteSpans pairs the quotation marks of r, each kind alone: a closing mark
// takes the nearest open one of its kind. unsure is where the pairs may be wrong:
// up to a closing mark with no pair after an opening one, and between all marks
// of a kind with a glued one. open is from a mark left open to the last closing
// one after it: a quote may run there, and what is outside is clear.
func quoteSpans(r []rune) (spans, unsure, open []span) {
	seen := map[string]*quoteMarks{}
	german := func(i int) bool { return r[i] == '„' }
	var n int
	for i := 0; i < len(r); i += n {
		n = markRun(r, i)
		kind, side := quoteMark(r, i, n)
		if side == noMark {
			continue
		}
		m := seen[kind]
		if m == nil {
			m = &quoteMarks{first: -1}
			seen[kind] = m
		}
		m.count, m.last = m.count+1, i+n
		m.glued = m.glued || side == eitherSide && i > 0 && !unicode.IsSpace(r[i-1])
		if r[i] == '“' && side == eitherSide && !slices.ContainsFunc(m.open, german) {
			side = opensQuote // “ closes „ and only seldom another “
		}
		switch {
		case len(m.open) > 0 && side != opensQuote:
			spans = append(spans, span{m.open[len(m.open)-1], i + n})
			m.open, m.closed = m.open[:len(m.open)-1], i+n
		case side != closesQuote || r[i] == '“':
			m.open = append(m.open, i)
			if m.first < 0 {
				m.first = i
			}
		case m.first >= 0:
			unsure = append(unsure, span{m.first, i + n})
		}
	}
	for _, m := range seen {
		if m.glued && m.count > 1 {
			unsure = append(unsure, span{max(m.first, 0), m.last})
		}
		for _, i := range m.open {
			if i < m.closed {
				open = append(open, span{i, m.closed})
			}
		}
	}
	return spans, unsure, open
}

// quoteMark is the kind of the mark of n runes at i, one for the marks that pair
// with each other, and what it may do there.
func quoteMark(r []rune, i, n int) (kind string, side markSide) {
	switch r[i] {
	case '„':
		return "“", opensQuote
	case '”':
		return "“", closesQuote
	case '«':
		return "«", opensQuote
	case '»':
		return "«", closesQuote
	case '“', '"', '`':
		side = sideOf(r, i, n)
		if r[i] == '`' && side == eitherSide && wordAt(r, i-1) {
			side = noMark // an apostrophe typed as a backtick
		}
		return string(r[i : i+n]), side
	}
	return "", noMark
}

// sideOf tells by the runes around the mark of n runes at i whether it opens a
// quote (a space before it, a word after it), closes one or may do either.
func sideOf(r []rune, i, n int) markSide {
	const opening = "([{<“«„\"`'‘"
	atStart := i == 0 || unicode.IsSpace(r[i-1])
	next := ' '
	if i+n < len(r) {
		next = r[i+n]
	}
	switch {
	case (atStart || strings.ContainsRune(opening+"-–—/", r[i-1])) &&
		!unicode.IsSpace(next) && !strings.ContainsRune(".,;:!?…)]}>”»", next):
		return opensQuote
	case !atStart && !wordRune(next):
		return closesQuote
	}
	return eitherSide
}

// markRun is how many runes the mark at i has: a run of backticks is one mark.
func markRun(r []rune, i int) int {
	n := 1
	for r[i] == '`' && i+n < len(r) && r[i+n] == '`' {
		n++
	}
	return n
}

func wordAt(r []rune, i int) bool { return i >= 0 && i < len(r) && wordRune(r[i]) }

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
