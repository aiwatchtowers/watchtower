package watchmanact

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// errUnmappable reports a twin reply that cannot be stored as an answer to
// the ask's questions.
var errUnmappable = errors.New("the twin's reply does not fit the ask's questions")

// RunYourselfAnswer is what the agent reads for watchman.ChoiceRunYourself.
const RunYourselfAnswer = "Run it yourself in this session. If it is stopped, do what the message says."

// questionOptions are the options Decide chooses among: those of an ask
// with exactly one single-choice question with options. Several questions,
// a multi-choice question or none with options answer in free text (decide
// v2: one "<question>: <answer>" line per question when there are several).
func questionOptions(p asks.Payload) []string {
	if len(p.Questions) != 1 || p.Questions[0].Multi || len(p.Questions[0].Options) == 0 {
		return nil
	}
	out := make([]string, 0, len(p.Questions[0].Options))
	for _, o := range p.Questions[0].Options {
		out = append(out, o.Label)
	}
	return out
}

// emptyAnswer has every list set, so the stored JSON carries [] (the
// canonical form the Desktop decodes), never null.
func emptyAnswer() asks.Answer {
	return asks.Answer{Answers: []asks.QuestionAnswer{}, Checklist: []asks.CheckAnswer{}, Comments: []asks.Comment{}}
}

// answerFromDecision maps the twin's choice onto a question ask's answer:
// one question takes the option it names, or the choice as its "Other"
// text; several take the "<question>: <answer>" lines of decide v2, each
// mapped back to its question the same way. A reply that leaves a question
// out, names one twice or names none is errUnmappable.
func answerFromDecision(p asks.Payload, dec watchman.Decision) (asks.Answer, error) {
	ans := emptyAnswer()
	choice := strings.TrimSpace(dec.Choice)
	switch len(p.Questions) {
	case 0:
		return asks.Answer{}, fmt.Errorf("%w: the ask has no question", errUnmappable)
	case 1:
		if choice == "" {
			return asks.Answer{}, fmt.Errorf("%w: the choice is empty", errUnmappable)
		}
		if foldAmbiguous(p.Questions[0], choice) {
			return asks.Answer{}, fmt.Errorf("%w: %q folds equal to several options", errUnmappable, choice)
		}
		if joinsRunYourself(p.Questions[0], choice) {
			return asks.Answer{}, fmt.Errorf("%w: %q beside another answer", errUnmappable, watchman.ChoiceRunYourself)
		}
		ans.Answers = append(ans.Answers, questionAnswer(p.Questions[0], choice))
	default:
		byQuestion, err := splitPerQuestion(p.Questions, choice)
		if err != nil {
			return asks.Answer{}, err
		}
		for _, q := range p.Questions {
			if foldAmbiguous(q, byQuestion[q.ID]) {
				return asks.Answer{}, fmt.Errorf("%w: %q folds equal to several options of %q",
					errUnmappable, byQuestion[q.ID], q.Question)
			}
			if joinsRunYourself(q, byQuestion[q.ID]) {
				return asks.Answer{}, fmt.Errorf("%w: %q beside another answer to %q", errUnmappable, watchman.ChoiceRunYourself, q.Question)
			}
			ans.Answers = append(ans.Answers, questionAnswer(q, byQuestion[q.ID]))
		}
	}
	if err := asks.ValidateAnswer(asks.KindQuestion, "", p, ans); err != nil {
		return asks.Answer{}, fmt.Errorf("%w: %w", errUnmappable, err)
	}
	return ans, nil
}

// joinsRunYourself reports an answer to a multi-choice question that puts
// watchman.ChoiceRunYourself, no option of q's own, beside another one.
func joinsRunYourself(q asks.Question, text string) bool {
	if _, whole := optionLabel(q, text); whole || !q.Multi {
		return false
	}
	parts := strings.Split(text, ",")
	return len(parts) > 1 && slices.ContainsFunc(parts, func(part string) bool {
		_, own := optionLabel(q, part)
		return !own && watchman.IsRunYourself(part)
	})
}

// saysRunYourself reports a choice with watchman.ChoiceRunYourself anywhere in
// it: the answer to one question of several, or an option of the ask's own.
func saysRunYourself(choice string) bool {
	return strings.Contains(strings.ToLower(choice), watchman.ChoiceRunYourself)
}

// questionAnswer is the option of q that text names (several, comma
// separated, on a multi-choice question), else text as the free answer:
// RunYourselfAnswer for watchman.ChoiceRunYourself.
func questionAnswer(q asks.Question, text string) asks.QuestionAnswer {
	if l, ok := optionLabel(q, text); ok {
		return asks.QuestionAnswer{ID: q.ID, Labels: []string{l}}
	}
	if q.Multi {
		var labels []string
		for _, part := range strings.Split(text, ",") {
			l, ok := optionLabel(q, part)
			if !ok {
				labels = nil
				break
			}
			labels = append(labels, l)
		}
		if len(labels) > 0 {
			return asks.QuestionAnswer{ID: q.ID, Labels: labels}
		}
	}
	if watchman.IsRunYourself(text) {
		text = RunYourselfAnswer
	}
	return asks.QuestionAnswer{ID: q.ID, Labels: []string{}, Other: text}
}

// optionLabel is the label of q's option text names (spaces around it
// ignored), in the label's own spelling: an exact match, else the single
// one equal in another case (watchman.OfferedOption).
func optionLabel(q asks.Question, text string) (string, bool) {
	labels := make([]string, 0, len(q.Options))
	for _, o := range q.Options {
		labels = append(labels, o.Label)
	}
	return watchman.OfferedOption(labels, text)
}

// foldAmbiguous reports an answer that names no option of q exactly but
// folds equal to several (spec 2026-12-08-watchman-held-handover §5a): a bad
// reply, refused rather than stored as "Other". On a multi-choice question
// a comma-separated list is refused when every part names an option and one
// of them is ambiguous; a part that names no option makes the reply free
// text, as before. textAnswer never asks: its park or hand-back text is never
// a short option label.
func foldAmbiguous(q asks.Question, text string) bool {
	if _, ok := optionLabel(q, text); ok {
		return false
	}
	if foldsToSeveral(q, text) {
		return true
	}
	if !q.Multi {
		return false
	}
	ambiguous := false
	for _, part := range strings.Split(text, ",") {
		if _, ok := optionLabel(q, part); ok {
			continue
		}
		if !foldsToSeveral(q, part) {
			return false
		}
		ambiguous = true
	}
	return ambiguous
}

// foldsToSeveral reports text equal, case folded, to two or more of q's
// option labels.
func foldsToSeveral(q asks.Question, text string) bool {
	text = strings.TrimSpace(text)
	n := 0
	for _, o := range q.Options {
		if strings.EqualFold(strings.TrimSpace(o.Label), text) {
			n++
		}
	}
	return n > 1
}

// answersOwner reports a reply to several questions whose answer to one of
// them is the owner choice ("Q1: owner"); a reply that does not split into
// the questions' answers says no (mapping refuses it later).
func answersOwner(p asks.Payload, choice string) bool {
	if len(p.Questions) < 2 {
		return false
	}
	byQuestion, err := splitPerQuestion(p.Questions, strings.TrimSpace(choice))
	if err != nil {
		return false
	}
	for _, a := range byQuestion {
		if isOwner(a) {
			return true
		}
	}
	return false
}

// splitPerQuestion reads the "<question>: <answer>" lines into the answer of
// each question by id. A line may start with a list marker; a question's
// text is matched whole (the longest that fits, so one question that
// prefixes another is told apart).
func splitPerQuestion(qs []asks.Question, choice string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(choice, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*•"))
		if line == "" {
			continue
		}
		best := -1
		for k, q := range qs {
			head := strings.TrimSpace(q.Question) + ":"
			if strings.HasPrefix(line, head) && (best < 0 || len(head) > len(strings.TrimSpace(qs[best].Question))+1) {
				best = k
			}
		}
		if best < 0 {
			return nil, fmt.Errorf("%w: line %d names no question", errUnmappable, i+1)
		}
		q := qs[best]
		if _, dup := out[q.ID]; dup {
			return nil, fmt.Errorf("%w: question %q is answered twice", errUnmappable, q.ID)
		}
		text := strings.TrimSpace(strings.TrimPrefix(line, strings.TrimSpace(q.Question)+":"))
		if text == "" {
			return nil, fmt.Errorf("%w: question %q has an empty answer", errUnmappable, q.ID)
		}
		out[q.ID] = text
	}
	for _, q := range qs {
		if _, ok := out[q.ID]; !ok {
			return nil, fmt.Errorf("%w: question %q has no answer", errUnmappable, q.ID)
		}
	}
	return out, nil
}

// textAnswer answers an ask of kind with one text — a park, a hand-back, the
// check answer or a handover choice: every question takes it (its option
// when one has that label, else as "Other"), a check marks every item
// skipped and carries it as the note. A review cannot be answered with a
// text (its verdict is the owner's, or Task 12's), nor a folder suggestion
// (its answer acts on the Mac, the owner's alone): false.
func textAnswer(kind string, p asks.Payload, text string) (asks.Answer, bool) {
	ans := emptyAnswer()
	switch kind {
	case asks.KindReview, db.AskKindFolder:
		return asks.Answer{}, false
	case asks.KindCheck:
		for _, c := range p.Checklist {
			ans.Checklist = append(ans.Checklist, asks.CheckAnswer{ID: c.ID, State: asks.StateSkipped})
		}
		ans.Note = text
	default:
		for _, q := range p.Questions {
			ans.Answers = append(ans.Answers, questionAnswer(q, text))
		}
		if len(p.Questions) == 0 {
			ans.Note = text
		}
	}
	return ans, true
}
