package askanswer

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// The checks an answer from outside the Mac's ask view passes before it is
// stored: the phone's ask_answer and the orchestrator chat's answer_ask
// read, normalise and validate it the same way.

// DecodeAnswer reads an answer object (the phone's, the orchestrator chat's
// answer_ask). A JSON error, an unknown verdict or an unknown item state is
// "could not be read" (Swift's typed decoding refuses them); every other
// rule is AnswerProblem's.
func DecodeAnswer(raw json.RawMessage) (asks.Answer, error) {
	var a asks.Answer
	if err := json.Unmarshal(raw, &a); err != nil {
		return asks.Answer{}, err
	}
	switch a.Verdict {
	case "", asks.VerdictApproved, asks.VerdictChanges:
	default:
		return asks.Answer{}, fmt.Errorf("verdict: must be approved or changes")
	}
	for i, c := range a.Checklist {
		switch c.State {
		case asks.StateOK, asks.StateBroken, asks.StateSkipped:
		default:
			return asks.Answer{}, fmt.Errorf("checklist[%d].state: must be ok, broken or skipped", i)
		}
	}
	return a, nil
}

// NormalizeAnswer is OwnerAskAnswer.normalized: text trimmed, and each check
// item the answer leaves out marked skipped after the ones it marks. A
// dismissal marks nothing: its note alone is trimmed. Lists are never nil, so
// the stored JSON has [] where Swift writes [].
func NormalizeAnswer(a asks.Answer, p asks.Payload) asks.Answer {
	out := asks.Answer{
		Answers: []asks.QuestionAnswer{}, Checklist: []asks.CheckAnswer{}, Comments: []asks.Comment{},
		Dismissed: a.Dismissed, Note: strings.TrimSpace(a.Note), Verdict: a.Verdict,
	}
	if a.Dismissed {
		out.Answers = nonNilAnswers(a.Answers)
		out.Checklist = append(out.Checklist, a.Checklist...)
		out.Comments = append(out.Comments, a.Comments...)
		return out
	}
	for _, q := range a.Answers {
		labels := q.Labels
		if labels == nil {
			labels = []string{}
		}
		out.Answers = append(out.Answers, asks.QuestionAnswer{ID: q.ID, Labels: labels, Other: strings.TrimSpace(q.Other)})
	}
	marked := map[string]bool{}
	for _, c := range a.Checklist {
		marked[c.ID] = true
		out.Checklist = append(out.Checklist, asks.CheckAnswer{ID: c.ID, Note: strings.TrimSpace(c.Note), State: c.State})
	}
	for _, item := range p.Checklist {
		if !marked[item.ID] {
			out.Checklist = append(out.Checklist, asks.CheckAnswer{ID: item.ID, State: asks.StateSkipped})
		}
	}
	for _, c := range a.Comments {
		c.Body = strings.TrimSpace(c.Body)
		out.Comments = append(out.Comments, c)
	}
	return out
}

func nonNilAnswers(in []asks.QuestionAnswer) []asks.QuestionAnswer {
	out := make([]asks.QuestionAnswer, 0, len(in))
	for _, q := range in {
		if q.Labels == nil {
			q.Labels = []string{}
		}
		out = append(out, q)
	}
	return out
}

// AnswerProblem is the first rule for which Go's reader (asks.ParseAnswer
// then asks.ValidateAnswer) would refuse a as the answer to an ask of kind,
// stored docType and payload p: an answer with a problem is never written,
// or get_ask would fail on it for good.
func AnswerProblem(kind, docType string, p asks.Payload, a asks.Answer) error {
	if kind == db.AskKindFolder {
		// A folder suggestion's answer acts on the Mac (put the folder on
		// the bench, quiet, decline); a bare note from the phone would close
		// it with none of that done. The phone still lists it.
		return errors.New("Answer this one on the Mac.") //nolint:staticcheck // ST1005: the owner-facing sentence, shown as is
	}
	encoded, err := EncodeAnswer(a)
	if err != nil {
		return err
	}
	parsed, err := asks.ParseAnswer([]byte(encoded))
	if err != nil {
		return err
	}
	return asks.ValidateAnswer(kind, docType, p, parsed)
}
