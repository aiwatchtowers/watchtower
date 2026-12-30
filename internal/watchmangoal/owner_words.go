package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

var (
	pasteOpenRe = regexp.MustCompile(`<pasted_content\b[^<>]*>`)
	// appLineRe is a line the app writes into an owner's message: around the
	// passages the owner comments on (chatstore's commentBatch), before a
	// skill's name and before the things the message refers to.
	appLineRe = regexp.MustCompile(`(?m)^[ \t]*(\d+\. (On this passage:|Under ".*":)` +
		`|About these parts of your answers:` +
		`|Comments on the artifact ".*, version \d+\):|Please reply with a new version of this artifact under the same key.*` +
		`|Use skill .*: load it with load_skill first\.|REFERENCED: .*)[ \t]*$`)
)

const (
	answersLine = "Answers:"
	answerArrow = " → "
	otherAnswer = "Other: " // before what the owner typed instead of an option
)

// ownerQuote is what the journal keeps as the owner's words for quote, "" when
// it keeps none. text is the owner's message of the turn and card the question
// card it answers. Only a quote equal to the whole message is kept, or in a
// card's reply one equal to a whole answer (cardAnswers): the outer space and
// the kind of line end aside, nothing is folded. So no part of a longer
// message is ever kept, and nothing has to tell a quotation, a list's lead or
// a "not" beside the quote. Kept is the store's text, of at most
// maxDecisionQuoteRunes. A message that holds a line of the app's, a marked
// paste or a line of another agent is not the owner's as a whole and keeps
// nothing; text pasted with no mark, as the chat's composer sends a paste,
// cannot be told from typing.
func ownerQuote(quote, text string, card *chat.QuestionCard) string {
	if sessionfeed.TypedByOthers(text) {
		return ""
	}
	quote, text = strings.TrimSpace(unixLines(quote)), strings.TrimSpace(text)
	said := unixLines(text)
	if quote == "" || pasteOpenRe.MatchString(said) || appLineRe.MatchString(said) {
		return ""
	}
	if first, body, _ := strings.Cut(said, "\n"); strings.TrimSpace(first) == answersLine {
		for _, answer := range cardAnswers(body, card) {
			if answer == quote && fits(answer) {
				return answer
			}
		}
		return ""
	}
	if said != quote || !fits(text) { // the cap is on what is stored, its line ends as they are
		return ""
	}
	return text
}

func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func fits(s string) bool { return utf8.RuneCountInString(s) <= maxDecisionQuoteRunes }

// cardAnswers are the owner's whole answers in body, the lines under
// "Answers:": a picked option's label, or the text the owner typed instead of
// one. The app writes "- <question> → <answer>" for each of card's questions in
// order (ChatQuestionAnswer.format), the question as the agent wrote it, line
// breaks too, and what the owner typed on one line. So the questions are read
// off in that order, and there are no answers unless body is that and nothing
// else: a line inside a question may look like an answer, and the owner may
// edit the reply, so words added to it would be lost from what is kept. An
// answer that is one option's label is that label, whatever
// it holds. Any other one is typed text only when it starts with the app's
// otherAnswer and no label of its question holds those words; several picked
// options, or options beside typed text, are joined by the app and give no
// answer. There are none without a card, and none when a label of the card
// breaks a line: its rest would read as an answer.
func cardAnswers(body string, card *chat.QuestionCard) []string {
	if card == nil {
		return nil
	}
	has := func(q chat.Question, match func(label string) bool) bool {
		return slices.ContainsFunc(q.Options, func(o chat.QuestionOption) bool { return match(o.Label) })
	}
	for _, q := range card.Questions {
		if has(q, func(l string) bool { return strings.ContainsAny(l, "\r\n") }) {
			return nil
		}
	}
	var answers []string
	for _, q := range card.Questions {
		rest, ok := strings.CutPrefix(body, "- "+unixLines(q.Question)+answerArrow)
		if !ok {
			return nil
		}
		var answer string
		answer, body, _ = strings.Cut(rest, "\n")
		answer = strings.TrimSpace(answer)
		switch {
		case answer == "":
			return nil
		case has(q, func(l string) bool { return strings.TrimSpace(l) == answer }):
			answers = append(answers, answer)
		case has(q, func(l string) bool { return strings.Contains(l, otherAnswer) }):
		default:
			if typed, ok := strings.CutPrefix(answer, otherAnswer); ok && strings.TrimSpace(typed) != "" {
				answers = append(answers, strings.TrimSpace(typed))
			}
		}
	}
	if strings.TrimSpace(body) != "" {
		return nil
	}
	return answers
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
