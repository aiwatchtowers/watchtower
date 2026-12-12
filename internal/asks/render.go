package asks

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Render is get_ask's answer_text: the answer as the agent reads it, in the
// ask's own order — the verdict (left out on a review answered without
// one, see VerdictOptional), each question `→ labels / Other: text`,
// each check item `→ Works / Doesn't work / Didn't check` with its note
// after a colon (the Desktop's labels, so the agent reads what the owner
// pressed), each comment as `> quote`, its
// heading and its body, then the note. Sections are separated by a blank
// line; an empty section is left out. A dismissal says so and what the
// agent does next, then the note.
func Render(kind string, p Payload, a Answer) string {
	var sections []string
	if a.Dismissed {
		sections = append(sections, DismissedText)
		if note := strings.TrimSpace(a.Note); note != "" {
			sections = append(sections, "Note: "+note)
		}
		return strings.Join(sections, "\n\n")
	}
	if kind == KindReview && a.Verdict != "" {
		sections = append(sections, "Verdict: "+verdictText(a.Verdict))
	}
	if len(p.Questions) > 0 {
		sections = append(sections, renderQuestions(p.Questions, a.Answers))
	}
	if len(p.Checklist) > 0 {
		sections = append(sections, renderChecklist(p.Checklist, a.Checklist))
	}
	if len(a.Comments) > 0 {
		sections = append(sections, renderComments(a.Comments))
	}
	if note := strings.TrimSpace(a.Note); note != "" {
		sections = append(sections, "Note: "+note)
	}
	return strings.Join(sections, "\n\n")
}

// DismissedText is get_ask's answer_text for a dismissed ask.
const DismissedText = "Dismissed: the owner closed this ask without answering — it is not a priority for them. " +
	"Do not ask it again and do not wait for it. Go on where the work allows, taking the default you would " +
	"recommend (say which one you took); leave aside what cannot be done without the answer."

func verdictText(verdict string) string {
	switch verdict {
	case VerdictApproved:
		return "approved"
	case VerdictChanges:
		return "changes requested"
	}
	return "none"
}

func renderQuestions(questions []Question, answers []QuestionAnswer) string {
	byID := make(map[string]QuestionAnswer, len(answers))
	for _, ans := range answers {
		byID[ans.ID] = ans
	}
	lines := []string{"Answers:"}
	for _, q := range questions {
		ans := byID[q.ID]
		value := strings.Join(ans.Labels, ", ")
		if other := strings.TrimSpace(ans.Other); other != "" {
			if value != "" {
				value += " / "
			}
			value += "Other: " + other
		}
		if value == "" {
			value = "(no answer)"
		}
		lines = append(lines, fmt.Sprintf("- %s → %s", q.Question, value))
	}
	return strings.Join(lines, "\n")
}

func renderChecklist(items []ChecklistItem, marks []CheckAnswer) string {
	byID := make(map[string]CheckAnswer, len(marks))
	for _, m := range marks {
		byID[m.ID] = m
	}
	counts := map[string]int{}
	steps := make([]string, 0, len(items))
	for _, c := range items {
		m := byID[c.ID]
		label := checkLabel(m.State)
		counts[label]++
		value := label
		if note := strings.TrimSpace(m.Note); note != "" {
			value += ": " + strings.ReplaceAll(note, "\n", "\n  ")
		}
		steps = append(steps, fmt.Sprintf("- %s → %s", c.Text, value))
	}
	header := make([]string, 0, 3)
	for _, state := range []string{StateOK, StateBroken, StateSkipped} {
		label := checkLabel(state)
		header = append(header, fmt.Sprintf("%s %d", label, counts[label]))
	}
	return strings.Join(append([]string{"Checklist: " + strings.Join(header, ", ")}, steps...), "\n")
}

// checkLabel is the Desktop's label of a check item state; an item with no
// state (a payload item the answer left out) reads as not checked, as the
// Desktop sends it.
func checkLabel(state string) string {
	switch state {
	case StateOK:
		return "Works"
	case StateBroken:
		return "Doesn't work"
	}
	return "Didn't check"
}

// checkCounts is the check's short form: `N ok, M broken, K skipped`. It
// keeps the stored state names on purpose, unlike Render's Desktop labels:
// it is the delivery line's `<short>`, pinned by PROJ-12 and the Swift
// `OwnerAskPrompt` twin (testdata/lines).
func checkCounts(marks []CheckAnswer) string {
	counts := map[string]int{}
	for _, m := range marks {
		counts[m.State]++
	}
	return fmt.Sprintf("%d ok, %d broken, %d skipped", counts[StateOK], counts[StateBroken], counts[StateSkipped])
}

func renderComments(comments []Comment) string {
	blocks := make([]string, 0, len(comments))
	for _, c := range comments {
		var lines []string
		if quote := strings.TrimSpace(c.Quote); quote != "" {
			lines = append(lines, indent(quote, "> "))
		}
		if heading := strings.TrimSpace(c.Heading); heading != "" {
			lines = append(lines, "Under: "+heading)
		}
		lines = append(lines, strings.TrimSpace(c.Body))
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return "Comments:\n" + strings.Join(blocks, "\n\n")
}

// indent prefixes every line of s.
func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// RenderStored is Render over an ask's stored payload and answer JSON: the
// answer is parsed and checked against its ask (of kind and stored doc_type)
// first, so a bad row is an error, never a partial text.
func RenderStored(kind, docType, payloadJSON, answerJSON string) (string, Answer, error) {
	var p Payload
	if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
		return "", Answer{}, fmt.Errorf("stored payload: %w", err)
	}
	a, err := ParseAnswer([]byte(answerJSON))
	if err == nil {
		err = ValidateAnswer(kind, docType, p, a)
	}
	if err != nil {
		return "", Answer{}, fmt.Errorf("stored answer: %w", err)
	}
	return Render(kind, p, a), a, nil
}
