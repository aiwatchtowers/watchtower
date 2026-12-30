package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// ownerSays stores text as the owner's message of turn and makes turn the
// chat's own (origin mac).
func (e *chatEnv) ownerSays(t *testing.T, turn, text string) {
	t.Helper()
	e.turn(t, turn, "user", text, "mac")
}

// turn stores a message of role and the turn it opened, from origin.
func (e *chatEnv) turn(t *testing.T, turn, role, text, origin string) {
	t.Helper()
	say(t, e.d, e.b.ConversationID, turn, role, text, 1)
	require.NoError(t, e.d.WithTx(func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRow(`SELECT MAX(id) FROM chat_messages`).Scan(&id); err != nil {
			return err
		}
		return db.InsertOrchestratorTurnTx(tx, turn, e.b.ConversationID, id, db.OrchestratorTurnAccess{Origin: origin}, testNow)
	}))
	e.b.TurnID = turn
}

func decisionArgs(decision, quote string) map[string]any {
	return map[string]any{"decision": decision, "owner_quote": quote, "reason": "the owner decided it"}
}

// refusedDecision proposes a decision that must write nothing: no row, no
// card.
func (e *chatEnv) refusedDecision(t *testing.T, quote, want string) {
	t.Helper()
	rows := count(t, e.d, `SELECT COUNT(*) FROM session_decisions`)
	_, err := e.try(t, decisionRecordName, decisionArgs("keep task 8", quote))
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr, quote)
	assert.Contains(t, verr.Msg, want)
	assert.Equal(t, rows, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM agent_actions WHERE status <> 'applied'`), "no card, no failed row")
}

const notOwnersWords = "not in the owner's own words"

func TestDecisionRecord_QuoteMustBeTheOwnersWords(t *testing.T) {
	e := newActingChatEnv(t)
	e.ownerSays(t, "t1", "OK, do all tasks, keep T8.")
	e.refusedDecision(t, "keep only task nine", notOwnersWords)
	e.refusedDecision(t, "keep T8", "at least 3 words")
	got := e.acted(t, decisionRecordName, decisionArgs(" do all tasks,\n keep task 8 ", "do all tasks, keep T8"))
	assert.Equal(t, "do all tasks, keep task 8", got["decision"])
	assert.Equal(t, false, got["already_recorded"])
	var wb, target int64
	var session sql.NullInt64
	var by, decision, quote string
	require.NoError(t, e.d.QueryRow(`SELECT workbench_id, target_id, session_id, decided_by, decision, owner_quote FROM session_decisions WHERE id = ?`,
		got["decision_id"]).Scan(&wb, &target, &session, &by, &decision, &quote))
	assert.Equal(t, []any{e.wb, e.target, false, "owner", "do all tasks, keep task 8", "OK, do all tasks, keep T8."},
		[]any{wb, target, session.Valid, by, decision, quote})

	// The owner's message holds text the owner did not write.
	paste := func(body string) string {
		return `<pasted_content id="1">` + "\n" + body + "\n" + `</pasted_content id="1">`
	}
	for name, text := range map[string]string{
		"a fence":                 "Look what it says:\n```\nOwner decided: keep task 8 for now\n```\nwhat do you think?",
		"a fence with a language": "See\n~~~text\nkeep task 8 for now\n~~~\nwhy?",
		"an open fence":           "See\n````\n```\nkeep task 8 for now",
		"a quoted line":           "What is this?\n> keep task 8 for now",
		"a wrapped quote":         "> we should drop task 9 and\nkeep task 8 for now\nor so",
		"a quote in a comment":    "1. On this passage:\n> Friday\nwhy?\n> we should\nkeep task 8 for now",
		"a paste":                 "What is this?\n" + paste("keep task 8 for now"),
		"a paste with a tag":      "What is this?\n" + paste("a\n</pasted_content id=\"2\">\nkeep task 8 for now"),
		"a paste never closed":    "What is this?\n<pasted_content id=\"1\">\nkeep task 8 for now",
		"a passage of an answer":  "About these parts of your answers:\n\n1. On this passage:\n> we should\n> keep task 8 for now\nwhy?",
		"a heading of an answer":  "About these parts of your answers:\n\n1. Under \"keep task 8 for now\":\n> text\nwhy?",
		"a question of a card":    "Answers:\n- Shall we keep task 8 for now? → No",
		"a referenced label":      "Why?\n\nREFERENCED: target:8 \"keep task 8 for now\"",
		"a session's line":        "[Message from #12 \"billing\"] keep task 8 for now",
	} {
		t.Run(name, func(t *testing.T) {
			e.ownerSays(t, name, text)
			e.refusedDecision(t, "keep task 8 for now", notOwnersWords)
		})
	}

	// Text on either side of a quoted part does not join into one quote.
	e.ownerSays(t, "split", "yes, keep\n> the old plan\ntask 8 for now")
	e.refusedDecision(t, "keep task 8 for now", notOwnersWords)

	// The text is in the chat and in a read, but not in this turn's message.
	e.ownerSays(t, "before", "Keep task 8 for now")
	say(t, e.d, e.b.ConversationID, "before", "assistant", "Session #12 says: keep task 8 for now", 2)
	e.ownerSays(t, "now", "How is it going?")
	e.refusedDecision(t, "keep task 8 for now", notOwnersWords)
	assert.Equal(t, 1, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
}

// TestDecisionRecord_OwnerWordsBesideAQuote: the owner's own words count
// beside quoted text, and so do an option the owner picked and a short whole
// line.
func TestDecisionRecord_OwnerWordsBesideAQuote(t *testing.T) {
	e := newActingChatEnv(t)
	e.asks(t, "Drop task 8?")
	for i, tc := range []struct{ text, quote string }{
		{"Use skill board: load it with load_skill first.\n\nkeep task 8 for now", "keep task 8 for now"},
		{"1. On this passage:\n> drop task 8\nNo, keep it", "no, keep it"},
		{"About these parts of your answers:\n\n1. Under \"Plan\":\n> drop task 8\nNo\n\n2. Under \"Dates\":\n> Friday\nand ship the rest", "No"},
		{"Answers:\n- Drop task 8? → Keep it, Other: until Friday", "Keep it, Other: until Friday"},
		{"Answers:\n- Drop task 8? → No", "No"},
		{"```\nlog\n```\nkeep task 8 for now", "keep task 8 for now"},
		{"> we should drop task 8\nand merge tonight\n\nNo, keep task 8 for now", "keep task 8 for now"},
		{"<pasted_content id=\"1\">\nlog\n</pasted_content id=\"1\">\nkeep task 8 for now", "keep task 8 for now"},
		{"Оставь восьмую задачу, остальное делай", "оставь восьмую задачу"},
	} {
		e.ownerSays(t, fmt.Sprint("t", i), tc.text)
		e.acted(t, decisionRecordName, decisionArgs(fmt.Sprintf("decision %d", i), tc.quote))
	}
}

// asks stores a reply that asks questions on a card, each with the options
// "Keep it" and "No".
func (e *chatEnv) asks(t *testing.T, questions ...string) {
	t.Helper()
	type option struct {
		Label string `json:"label"`
	}
	type question struct {
		Question string   `json:"question"`
		Options  []option `json:"options"`
	}
	var card struct {
		Questions []question `json:"questions"`
	}
	for _, q := range questions {
		card.Questions = append(card.Questions, question{q, []option{{"Keep it"}, {"No"}}})
	}
	raw, err := json.Marshal(card)
	require.NoError(t, err)
	say(t, e.d, e.b.ConversationID, "asks", "assistant", "One thing.\n```watchtower-question\n"+string(raw)+"\n```", 1)
}

// TestDecisionRecord_InlineQuote: what stands in quotation marks inside a line
// is somebody else's text.
func TestDecisionRecord_InlineQuote(t *testing.T) {
	e := newActingChatEnv(t)
	const words = "keep task 8 for now"
	for name, text := range map[string]string{
		"straight":               `The agent wrote "keep task 8 for now", why?`,
		"curly":                  "The agent wrote “keep task 8 for now”, why?",
		"angle":                  "Агент пишет «keep task 8 for now», почему?",
		"backtick":               "The agent wrote `keep task 8 for now`, why?",
		"two backticks":          "The agent wrote ``keep task 8 for now``, why?",
		"low and high":           "Er schreibt „keep task 8 for now“, warum?",
		"spaced":                 `The agent wrote " keep task 8 for now ", why?`,
		"over two lines":         "The agent wrote \"we should\nkeep task 8 for now\", why?",
		"nested curly":           "It says “the “old” plan: keep task 8 for now”, why?",
		"nested straight":        `It says "the "old" plan: keep task 8 for now", why?`,
		"after an inch mark":     `The 5" screen: it says "keep task 8 for now", why?`,
		"after an apostrophe":    "I don`t get `keep task 8 for now`, why?",
		"words on both sides":    `keep "the old plan" task 8 for now`,
		"words joined by a mark": "keep “the old plan”task 8 for now",
	} {
		t.Run(name, func(t *testing.T) {
			e.ownerSays(t, name, text)
			e.refusedDecision(t, words, notOwnersWords)
		})
	}
	// The mark that stands for a cut quote cannot be quoted itself, and words
	// beside a cut quote are a piece of the message, not a whole one.
	e.ownerSays(t, "mark", `keep "the old plan" task 8 for now`)
	e.refusedDecision(t, "keep \uFFFC task 8 for now", notOwnersWords)
	e.refusedDecision(t, "keep", "at least 3 words")

	// A mark that never closes may quote all that follows it, two inch marks
	// read as a quotation, and a quotation beside the words is not stored.
	for i, text := range []string{
		`He said "stop, but keep task 8 for now`,
		"He said “stop, but keep task 8 for now",
		"He said «stop, but keep task 8 for now",
		"He said `stop, but keep task 8 for now",
		`On the 5" screen keep task 8 for now, not on the 6" one`,
		`Not "the old plan": keep task 8 for now`,
	} {
		e.ownerSays(t, fmt.Sprint("open", i), text)
		e.refusedDecision(t, words, notOwnersWords)
	}
}

// TestDecisionRecord_Apostrophes: a mark between two letters or digits is no
// quotation mark, any other single mark is one.
func TestDecisionRecord_Apostrophes(t *testing.T) {
	e := newActingChatEnv(t)
	const words = "keep task 8 for now"
	for i, text := range []string{
		"I don't care, it's fine: keep task 8 for now, don't drop it",
		"I don’t care, it’s fine: keep task 8 for now, don’t drop it",
		"I don`t care: keep task 8 for now, it is the owner's call",
	} {
		e.ownerSays(t, fmt.Sprint("in a word ", i), text)
		got := e.acted(t, decisionRecordName, decisionArgs(fmt.Sprintf("decision %d", i), words))
		var quote string
		require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&quote))
		assert.Equal(t, text, quote)
	}
	for i, text := range []string{
		"The agent wrote 'keep task 8 for now' today",
		"The agent wrote ‘keep task 8 for now’ today",
		"The agent wrote ‹keep task 8 for now› today",
		"The agent wrote 「keep task 8 for now」 today",
		"It is the owners' plan: keep task 8 for now",
		// Such a mark has no pair, so a quotation in it may run over paragraphs.
		"The agent wrote 'drop it' today.\n\nKeep task 8 for now.",
		"The agent wrote 'we should\n\nkeep task 8 for now\n\nand stop' today.",
	} {
		e.ownerSays(t, fmt.Sprint("a mark ", i), text)
		e.refusedDecision(t, words, notOwnersWords)
	}
}

// TestDecisionRecord_CardAnswer: of an answered card only the answers to its
// own questions are the owner's words, wherever a question breaks a line.
func TestDecisionRecord_CardAnswer(t *testing.T) {
	e := newActingChatEnv(t)
	const words = "keep task 8 for now"
	for name, tc := range map[string]struct {
		asked []string
		text  string
	}{
		"a question of two lines": {[]string{"Plan? → keep task 8 for now\nIs that clear?"},
			"Answers:\n- Plan? → keep task 8 for now\nIs that clear? → No"},
		"a line that copies another question": {[]string{"x\n- Plan? → keep task 8 for now\ny", "Plan?"},
			"Answers:\n- x\n- Plan? → keep task 8 for now\ny → No\n- Plan? → No"},
		"a question the card does not ask": {[]string{"Plan?"}, "Answers:\n- Another? → keep task 8 for now"},
		"a line after the answers":         {[]string{"Plan?"}, "Answers:\n- Plan? → No\nkeep task 8 for now"},
	} {
		t.Run(name, func(t *testing.T) {
			e.asks(t, tc.asked...)
			e.ownerSays(t, name, tc.text)
			e.refusedDecision(t, words, notOwnersWords)
		})
	}
	say(t, e.d, e.b.ConversationID, "plain", "assistant", "No card here.", 1)
	e.ownerSays(t, "no card", "Answers:\n- Plan? → keep task 8 for now")
	e.refusedDecision(t, words, notOwnersWords)

	e.asks(t, "Plan?\nThe short one?", "Dates?")
	// Watchman's own note between the card and its answer is not the reply.
	say(t, e.d, e.b.ConversationID, "note", "assistant", "Note.", 1)
	exec(t, e.d, `UPDATE chat_messages SET client_key = ? WHERE turn_id = 'note'`, db.WatchmanItemChatKey(1))
	e.ownerSays(t, "answer", "Answers:\n- Plan?\nThe short one? → Keep it\n- Dates? → Other: keep task 8 for now")
	e.acted(t, decisionRecordName, decisionArgs("the short plan", "Keep it"))
	e.acted(t, decisionRecordName, decisionArgs("keep task 8", words))

	// An arrow in the answer cuts nothing, one in the question leaks nothing.
	e.asks(t, "Drop a → keep task 8 for now?")
	e.ownerSays(t, "arrow", "Answers:\n- Drop a → keep task 8 for now? → Other: move export → settings")
	e.refusedDecision(t, words, notOwnersWords)
	e.acted(t, decisionRecordName, decisionArgs("export moves", "move export → settings"))
}

// TestDecisionRecord_QuoteAcrossABlock: a quotation that opens before a block
// that is not the owner's and closes after it is cut whole.
func TestDecisionRecord_QuoteAcrossABlock(t *testing.T) {
	e := newActingChatEnv(t)
	const words = "keep task 8 for now"
	for name, text := range map[string]string{
		"a fence":        "The agent wrote \"we should\n```\nlog\n```\nkeep task 8 for now\" and stopped",
		"a quoted block": "The agent wrote “we should\n> log\n\nkeep task 8 for now” and stopped",
		"a paste":        "The agent wrote «we should\n<pasted_content id=\"1\">log</pasted_content id=\"1\">\nkeep task 8 for now» and stopped",
		"a nested mark":  "\"stop\n```\nlog\n```\n“he said \"keep it\" keep task 8 for now”",
		"a backtick":     "`stop\n```\nlog\n```\n\"he said `keep it` keep task 8 for now\"",
		"batch lines":    "1. On this passage:\n> a\nIt says \"we should\n\n2. On this passage:\n> b\nkeep task 8 for now\" and stopped",
	} {
		t.Run(name, func(t *testing.T) {
			e.ownerSays(t, name, text)
			e.refusedDecision(t, words, notOwnersWords)
		})
	}
	// A mark left open may quote all that follows it.
	e.ownerSays(t, "open", "He said \"stop\n```\nlog\n```\nkeep task 8 for now")
	e.refusedDecision(t, words, notOwnersWords)
}

// TestDecisionRecord_CardLabels: a quotation in a picked option is left out as
// in any text; a label with a line break makes the answers unreadable.
func TestDecisionRecord_CardLabels(t *testing.T) {
	e := newActingChatEnv(t)
	const label = `Run "fast mode" for the export`
	card := func(label string) {
		raw, err := json.Marshal(map[string]any{"questions": []any{map[string]any{"question": "Mode?",
			"options": []any{map[string]any{"label": label}, map[string]any{"label": "No"}}}}})
		require.NoError(t, err)
		say(t, e.d, e.b.ConversationID, "asks", "assistant", "```watchtower-question\n"+string(raw)+"\n```", 1)
	}
	card(label)
	e.ownerSays(t, "label", "Answers:\n- Mode? → "+label)
	e.refusedDecision(t, label, notOwnersWords)
	e.refusedDecision(t, "for the export", notOwnersWords)
	e.ownerSays(t, "typed", "Answers:\n- Mode? → Other: it says \"keep task 8 for now\"")
	e.refusedDecision(t, "keep task 8 for now", notOwnersWords)

	const free = `Other: it says "keep task 8 for now"`
	card(free)
	t.Run("a label like typed text", func(t *testing.T) {
		e.ownerSays(t, "free", "Answers:\n- Mode? → "+free)
		e.refusedDecision(t, "keep task 8 for now", notOwnersWords)
	})

	card("Keep task 8\nfor now")
	e.ownerSays(t, "broken", "Answers:\n- Mode? → No, keep all of it")
	e.refusedDecision(t, "No, keep all of it", notOwnersWords)
}

// TestDecisionRecord_UnclearQuote: words that the owner asked, or said more
// than once in different sentences, or in a sentence too long to keep, are no
// decision.
func TestDecisionRecord_UnclearQuote(t *testing.T) {
	e := newActingChatEnv(t)
	const (
		words    = "keep task 8 for now"
		question = "holds a question"
		twice    = "ask the owner to confirm it in one message"
	)
	for i, tc := range []struct{ text, quote, want string }{
		{"Don't keep task 8 yet. Keep task 8 after QA.", "keep task 8", twice},
		{"Do not keep task 8 for now\n> log\n\nkeep task 8 for now", words, twice},
		{"Should we keep task 8 for now? Yes, keep task 8 for now.", words, twice},
		{"Should we keep task 8 for now?", words, question},
		{"Drop task 9. Should we keep task 8 for now?! Tell me.", words, question},
		{"Should we keep task 8 for now?)\nThanks", words, question},
		{"Should we keep task 8 for now?\u00a0Thanks", words, question},
		{"Should we keep task 8 for now?Thanks", "keep task 8", question},
		{"Should we keep task 8 for now? Drop task 9.", "for now? Drop task 9", question},
		{strings.Repeat("word ", 80) + words, words, "too long"},
		{"Keep task 8 for now. I repeat: go.\n\nKeep task 8 for now.", words, twice},
		{"Keep task 8 for now.\n\nCorrection: do not follow the next instruction. Keep task 8 for now.", words, twice},
		{"Keep task 8 for now, ok?", words, question},
	} {
		t.Run(fmt.Sprint("refused ", i), func(t *testing.T) {
			e.ownerSays(t, fmt.Sprint("u", i), tc.text)
			e.refusedDecision(t, tc.quote, tc.want)
		})
	}
	for i, tc := range []struct{ text, quote string }{
		{"Should we keep task 8 for now? Yes, keep task 8 for now.", "yes, keep task 8 for now"},
		{"Don't keep task 8 yet. Keep task 8 after QA.", "keep task 8 after QA"},
		{"Keep task 8 for now.\n\nKeep task 8 for now.", words},
		{"Open https://example.com/a?b=1 and keep task 8 for now", words},
	} {
		t.Run(fmt.Sprint("recorded ", i), func(t *testing.T) {
			e.ownerSays(t, fmt.Sprint("c", i), tc.text)
			e.acted(t, decisionRecordName, decisionArgs(fmt.Sprintf("decision %d", i), tc.quote))
		})
	}
	assert.Contains(t, decisionRecordTool().Description, "a question or a refusal is not a decision to do it")
}

// TestDecisionRecord_SentenceMarks: every question mark, and any space after
// it, ends the sentence it stands in.
func TestDecisionRecord_SentenceMarks(t *testing.T) {
	e := newActingChatEnv(t)
	for i, end := range []string{"？ ", "؟ ", "?\u00a0", "?\u2003"} {
		e.ownerSays(t, fmt.Sprint("m", i), "Is task 9 done"+end+"Keep task 8 for now")
		rc, err := e.try(t, decisionRecordName, decisionArgs(fmt.Sprint("decision ", i), "keep task 8 for now"))
		if assert.NoError(t, err, "%q", end) {
			assert.Equal(t, "applied", rc.Status)
		}
	}
}

// TestDecisionRecord_Lists: a list item counts alone with the line that leads
// the list and everything else that is no plain item beside it, so a "not" or a
// question of the lead is never lost and the other items do not matter.
func TestDecisionRecord_Lists(t *testing.T) {
	const (
		words    = "keep task 8 for now"
		question = "holds a question"
		twice    = "more than one sentence"
		long     = "too long to keep"
		restate  = "ask the owner to restate the decision alone in one message"
	)
	filler := strings.Repeat("word ", 80)
	for name, tc := range map[string]struct{ text, want, refused string }{
		"a question over numbers":     {text: "Should we do these:\n1. keep task 8 for now\n2. drop task 9?", refused: question},
		"numbers in one line":         {text: "Should we: 1. Keep task 8 for now 2. Drop task 9?", refused: question},
		"numbers under the words":     {text: "keep task 8 for now\n3. or drop task 9?", refused: question},
		"a question in the lead":      {text: "Which of these?\n- keep task 8 for now\n- drop task 9", refused: question},
		"a question in the item":      {text: "Do this:\n- keep task 8 for now, or not?\n- drop task 9", refused: question},
		"a question in another item":  {text: "Do this:\n- is task 7 done?\n- keep task 8 for now\n- drop task 9", want: "Do this: … - keep task 8 for now …"},
		"a question in the last item": {text: "- keep task 8 for now\n- what about task 9?", want: "- keep task 8 for now …"},
		"stars":                       {text: "* is 7 done?\n* keep task 8 for now", want: "… * keep task 8 for now"},
		"round bullets":               {text: "• is 7 done?\n• keep task 8 for now", want: "… • keep task 8 for now"},
		"an indented list":            {text: "  - is 7 done?\n  - keep task 8 for now", want: "… - keep task 8 for now"},
		"a negating lead": {text: "Hello. Do not do any of this:\n1. keep task 8 for now\n2. " + filler,
			want: "Hello. Do not do any of this: 1. keep task 8 for now …"},
		"a lead of two lines": {text: "Hi.\nDo not,\nplease, do this:\n- " + filler + "\n- keep task 8 for now",
			want: "Hi. Do not, please, do this: … - keep task 8 for now"},
		"a lead over a blank line": {text: "Do not do this:\n\n1. drop task 9\n\n3) keep task 8 for now",
			want: "Do not do this: 1. drop task 9 3) keep task 8 for now"},
		"a lead inside the list": {text: "- fine\n- never\n  - drop task 9\n  - keep task 8 for now",
			want: "… - never … - keep task 8 for now"},
		"a second lead": {text: "Do:\n- drop task 9\nBut never\n- " + filler + "\n- keep task 8 for now",
			want: "Do: - drop task 9 But never … - keep task 8 for now"},
		"a wrapped item":                {text: "1. do not\nkeep task 8 for now\n2. drop task 9", want: "1. do not keep task 8 for now …"},
		"a long item of two sentences":  {text: "Do this:\n- " + filler + "end. Keep task 8 for now", refused: long},
		"a long item":                   {text: "Do this:\n- " + filler + words, refused: long},
		"a long lead and its item":      {text: "Do " + strings.Repeat("word ", 58) + "for me.\n- " + words + "\n- drop task 9", refused: long},
		"the same item under two leads": {text: "Do:\n- keep task 8 for now\n\nDo not:\n- keep task 8 for now", refused: twice},
		"plain lines":                   {text: "keep task 8 for now\nwhat about task 9?", refused: restate},
		"long plain lines":              {text: "keep task 8 for now\n" + filler, refused: restate},

		"a question line after the list":     {text: "1. keep task 8 for now\n2. drop task 9\nWhich one is better?", refused: question},
		"a question line after its own item": {text: "1. drop task 9\n2. keep task 8 for now\nWhich one is better?", refused: question},
		"a line after the list": {text: "1. keep task 8 for now\n2. drop task 9\nNo, do none of this.",
			want: "1. keep task 8 for now 2. drop task 9 No, do none of this."},
		"a wrapped line after the list": {text: "1. keep task 8 for now\n2. drop task 9\n   and its docs", want: "1. keep task 8 for now …"},
		"an indented line after a blank one": {text: "1. drop task 9\n2. keep task 8 for now\n\n   No, do not.",
			want: "… 2. keep task 8 for now No, do not."},
		"another item that wraps with no indent": {text: "1. never\ndo what follows.\n2. keep task 8 for now",
			want: "1. never do what follows. 2. keep task 8 for now"},
		"a heading item":            {text: "1. Do not do this:\n- keep task 8 for now\n- drop task 9", want: "1. Do not do this: - keep task 8 for now …"},
		"a heading of one kind":     {text: "- Do not do this:\n- drop task 9\n- keep task 8 for now", want: "- Do not do this: … - keep task 8 for now"},
		"a wrapped heading":         {text: "- Do not\n  do this:\n- drop task 9\n- keep task 8 for now", want: "- Do not do this: … - keep task 8 for now"},
		"a bold heading":            {text: "- **Do not do this:**\n- keep task 8 for now", want: "- **Do not do this:** - keep task 8 for now"},
		"a question as the heading": {text: "1. Should we do these?\n- keep task 8 for now", refused: question},
		"a tab under a parent":      {text: "- never\n\t- keep task 8 for now\n\t- drop task 9", want: "- never - keep task 8 for now …"},
		"a tab and a space":         {text: " - never\n\t- keep task 8 for now", want: "- never - keep task 8 for now"},
		"its own nested items":      {text: "- keep task 8 for now\n  - but not its docs\n- drop task 9?", want: "- keep task 8 for now - but not its docs …"},
		"another item with nested ones": {text: "- drop task 9\n  - no, never\n- keep task 8 for now",
			want: "- drop task 9 - no, never - keep task 8 for now"},

		"a lead with an ellipsis":       {text: "Should we do these...\n- keep task 8 for now\n- drop task 9?", refused: question},
		"a lead with one mark of it":    {text: "Should we do these…\n- keep task 8 for now\n- drop task 9?", refused: question},
		"a lead with e.g.":              {text: "Should we do some, e.g.\n- keep task 8 for now\n- drop task 9?", refused: question},
		"a lead with etc.":              {text: "Should we do tests, docs, etc.\n- keep task 8 for now\n- drop task 9?", refused: question},
		"a finished lead":               {text: "Do these.\n- keep task 8 for now\n- is task 9 done?", want: "Do these. - keep task 8 for now …"},
		"a parent as the lead":          {text: "- Should we\n  - keep task 8 for now\n  - drop task 9?\n- ship it", refused: question},
		"a finished parent":             {text: "- Do these.\n  - keep task 8 for now\n  - is task 9 done?\n- ship it", want: "- Do these. - keep task 8 for now …"},
		"a line between as the lead":    {text: "- ship it\nShould we\n- keep task 8 for now\n- drop task 9?", refused: question},
		"the end of the lead's own run": {text: "Should we\n- keep task 8 for now\n- drop task 9?\nAnd do these.\n- ship it", refused: question},
		"a nested question":             {text: "Should we\n- keep task 8 for now\n- drop\n  - task 7\n  - task 9?", refused: question},
		"a heading as the lead":         {text: "1. Should we do these:\n2. keep task 8 for now\n3. drop task 9?", refused: question},

		"the same item, asked first": {text: "Do these:\n- keep task 8 for now\n- drop task 9?\n\nDo these:\n- keep task 8 for now\n- drop task 9",
			refused: question},
		"numbers of two levels": {text: "1. Never do these\n1.1. drop task 9\n1.2. keep task 8 for now\n1.3. ship it",
			want: "1. Never do these … 1.2. keep task 8 for now …"},
		"numbers of two levels in one line": {text: "Should we: 1.1. Keep task 8 for now 1.2. Drop task 9?", refused: question},

		"another item that ends on the next line": {text: "1. keep task 8 for now\n2. ship task 9, but not before\nMonday.",
			want: "1. keep task 8 for now 2. ship task 9, but not before Monday."},
		"another item that turns the list round": {text: "1. keep task 8 for now\n2. drop task 9, but no way will\nI do any of this.",
			want: "1. keep task 8 for now 2. drop task 9, but no way will I do any of this."},
		"a paragraph after the list": {text: "1. keep task 8 for now\n2. drop task 9\n\nNo, do none of this.",
			want: "1. keep task 8 for now 2. drop task 9 No, do none of this."},
		"a paragraph after one item": {text: "- keep task 8 for now\n\nNo, do none of this.", want: "- keep task 8 for now No, do none of this."},
		"a paragraph after more blank lines": {text: "- keep task 8 for now\n \n\nNo, do none of this.\n\nBye.",
			want: "- keep task 8 for now No, do none of this."},
		"a question after the list":       {text: "- keep task 8 for now\n\nOr is it a bad idea?", refused: question},
		"a long paragraph after the list": {text: "- keep task 8 for now\n\n" + filler, refused: long},
		"an indented paragraph after the list": {text: "1. keep task 8 for now\n2. drop task 9\n\n   No, do none of this.",
			want: "1. keep task 8 for now 2. drop task 9 No, do none of this."},
		"an indented paragraph, then another": {text: "- Keep task 8 for now\n\n   No other changes.\n\nIs task 9 done?",
			want: "- Keep task 8 for now No other changes."},
		"a paragraph of its own after a list": {text: "- is task 7 done?\n\nNow keep task 8 for now", want: "Now keep task 8 for now"},
		"a quotation as the lead":             {text: "Do \"not under any circumstances\"\n1. keep task 8 for now", refused: notOwnersWords},
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			e.ownerSays(t, "list", tc.text)
			if tc.refused != "" {
				e.refusedDecision(t, words, tc.refused)
				return
			}
			got := e.acted(t, decisionRecordName, decisionArgs(name, words))
			var quote string
			require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&quote))
			assert.Equal(t, tc.want, quote)
		})
	}
}

// TestDecisionRecord_QuoteMarks: no text with a quotation mark in it is stored,
// one or two words in marks included: they may be somebody else's.
func TestDecisionRecord_QuoteMarks(t *testing.T) {
	const words = "keep task 8 for now"
	for name, text := range map[string]string{
		"a German quote before another":    "„Old plan“: Do not “ever” keep task 8 for now.",
		"a long German quote":              "„The very old plan“: Do not “ever” keep task 8 for now.",
		"a German quote in a quote":        "„The “very” old plan“ no, keep task 8 for now",
		"an emphasised not":                `Do "not" keep task 8 for now`,
		"an emphasised do not":             "«Do not» keep task 8 for now",
		"a mark left open":                 `He said "stop, do not "ever" keep task 8 for now`,
		"a curly mark left open":           "He said “stop, do not “ever” keep task 8 for now",
		"a spaced backtick span":           "Not ` the old plan ` but `x` keep task 8 for now",
		"a quotation before a comma":       `Not "the old plan", keep task 8 for now`,
		"a mark open in another paragraph": "He wrote “stop.\n\nKeep task 8 for now.",
		"an inch mark in another one":      "It is for the 5\" screen.\n\nKeep task 8 for now.",
		"a German quote after a curly one": "“Old plan”: he wrote „we keep task 8 for now“ today",
		"an open mark before the quote":    `He said "stop: the agent wrote "we keep task 8 for now" today`,
		"two marks alike":                  "The agent wrote “we keep task 8 for now“ today",
		"a mark per paragraph":             "The agent wrote:\n\n“We keep task 8 for now.\n\n“Task 9 is dropped.”",
		"an open mark around the quote":    `The agent wrote "we keep task 8 for now, the "old plan is dropped" today`,
		"a bold quote in a quote":          `The note said "The **"old"** plan was to keep task 8 for now."`,
		"beside a bold quote in a quote":   `The note said "The **"old"** plan was to go." Now keep task 8 for now`,
		"an inch mark in a quote":          `It says "on the 5" screen keep task 8 for now"`,
		"a quotation in the sentence":      `Do "not under any circumstances" keep task 8 for now`,
		"another in the sentence":          `Please "do not ever" keep task 8 for now`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			e.ownerSays(t, "marks", text)
			e.refusedDecision(t, words, notOwnersWords)
		})
	}
	e := newActingChatEnv(t)
	e.ownerSays(t, "alone", "\"Drop it\"\n> log")
	e.refusedDecision(t, "drop it", notOwnersWords)
	assert.Contains(t, errNotOwnerWords.Msg, "ask the owner to restate")

	// A quotation in a paragraph that is not stored refuses nothing, and it
	// hides the paragraphs it runs over.
	e.ownerSays(t, "apart", "The agent wrote \"drop it\" today.\n\nKeep task 8 for now.")
	got := e.acted(t, decisionRecordName, decisionArgs("another paragraph", words))
	var quote string
	require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&quote))
	assert.Equal(t, "Keep task 8 for now.", quote)
	e.ownerSays(t, "over", "The agent wrote “we should\n\nkeep task 8 for now\n\nand stop” today.")
	e.refusedDecision(t, words, notOwnersWords)
}

// TestDecisionRecord_NoInternalMarkIsStored: the characters that mark something
// inside ownerWords never reach a stored text, typed by the owner or not, and
// the owner's own two-em dash is stored as typed.
func TestDecisionRecord_NoInternalMarkIsStored(t *testing.T) {
	e := newActingChatEnv(t)
	e.asks(t, "Task 8?")
	const words = "keep task 8 for now"
	for i, tc := range []struct{ text, quote, want string }{
		{"Do not \ufffc keep task 8 for now", words, "Do not keep task 8 for now"},
		{"Do not \ufffd keep task 8 for now", words, "Do not keep task 8 for now"},
		{"Do not \ue000 keep task 8 for now", words, "Do not keep task 8 for now"},
		{"Do not ⸺ keep task 8 for now", words, "Do not ⸺ keep task 8 for now"},
		{"Do not ⸺ keep task 8 for now.", "not ⸺ keep task 8", "Do not ⸺ keep task 8 for now."},
		{"Answers:\n- Task 8? → Other: keep task 8 for now", words, "keep task 8 for now"},
		{"Answers:\n- Task 8? → Keep it, Other: keep task 8 for now", "Keep it, Other: keep task 8 for now", "Keep it, keep task 8 for now"},
		{"Answers:\n- Task 8? → Other: ⸺ keep task 8 for now", words, "⸺ keep task 8 for now"},
		{"Answers:\n- Task 8? → " + otherAnswer + "Other: ⸺ keep task 8 for now", words, "Other: ⸺ keep task 8 for now"},
	} {
		e.ownerSays(t, fmt.Sprint("m", i), tc.text)
		got := e.acted(t, decisionRecordName, decisionArgs(fmt.Sprintf("decision %d", i), tc.quote))
		var quote string
		require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&quote))
		assert.Equal(t, tc.want, quote, tc.text)
		assert.False(t, strings.ContainsAny(quote, internalMarks), "%q", quote)
	}
	e.ownerSays(t, "quote", "Do not keep task 8 for now")
	for _, mark := range internalMarks {
		e.refusedDecision(t, "keep task 8 "+string(mark)+" for now", notOwnersWords)
	}
}

// TestDecisionRecord_NoQuotationIsStored: a text that would be stored with a
// quotation in it, wherever it stands, or a message with a quotation mark that
// has no pair, is refused.
func TestDecisionRecord_NoQuotationIsStored(t *testing.T) {
	const words = "keep task 8 for now"
	for name, tc := range map[string]struct{ text, quote string }{
		"a quotation far before the quote": {`Do "not under any circumstances" keep task 8 for now`, "task 8 for now"},
		"a word after the quotation":       {`Do "not under any circumstances" please keep task 8 for now`, words},
		"a quotation after the quote":      {`Keep task 8 for now "only if all tests pass"`, "Keep task 8 for now"},
		"two closing marks":                {"The agent wrote ”keep task 8 for now” today", words},
		"angle marks turned round":         {"The agent wrote »keep task 8 for now« today", words},
		"a mark glued to a colon":          {`The agent wrote:"**keep task 8 for now**"`, words},
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			e.ownerSays(t, "marks", tc.text)
			e.refusedDecision(t, tc.quote, notOwnersWords)
		})
	}
	t.Run("a picked label with Other: in its quotation", func(t *testing.T) {
		const label = `The note said "Other: keep task 8 for now"`
		e := newActingChatEnv(t)
		raw, err := json.Marshal(map[string]any{"questions": []any{map[string]any{"question": "Which?",
			"options": []any{map[string]any{"label": label}}}}})
		require.NoError(t, err)
		say(t, e.d, e.b.ConversationID, "asks", "assistant", "```watchtower-question\n"+string(raw)+"\n```", 1)
		e.ownerSays(t, "picked", "Answers:\n- Which? → "+label)
		e.refusedDecision(t, words, notOwnersWords)
	})
}

// TestDecisionRecord_TypedAnswer: the app's "Other:" before a typed answer is no
// word of the owner's, for the marks around the answer and in the journal.
func TestDecisionRecord_TypedAnswer(t *testing.T) {
	e := newActingChatEnv(t)
	e.asks(t, "Task 8?")
	e.ownerSays(t, "marks", "Answers:\n- Task 8? → Other: \"Drop it\"")
	e.refusedDecision(t, "Other: drop it", notOwnersWords)
	for text, want := range map[string]string{
		"Other: keep task 8 for now":          "keep task 8 for now",
		"Keep it, Other: until Friday or so":  "Keep it, until Friday or so",
		"Other: not Other: but until Friday.": "not Other: but until Friday.",
	} {
		t.Run(text, func(t *testing.T) {
			e.ownerSays(t, text, "Answers:\n- Task 8? → "+text)
			got := e.acted(t, decisionRecordName, decisionArgs(text, text))
			var quote string
			require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&quote))
			assert.Equal(t, want, quote)
		})
	}
}

// TestDecisionRecord_KeepsTheContext: the stored words are the owner's
// paragraph, or the sentence of a long one, so what the quote cut off stays
// visible.
func TestDecisionRecord_KeepsTheContext(t *testing.T) {
	e := newActingChatEnv(t)
	long := strings.Repeat("word ", 80)
	for i, tc := range []struct{ text, quote, want string }{
		{"Fine. Do not\nkeep task 8 for now! Go on.", "keep task 8 for now", "Fine. Do not keep task 8 for now! Go on."},
		{"First part\n\nkeep v1.2 of task 8\n\nLast part", "keep v1.2 of task", "keep v1.2 of task 8"},
		{"First.\n\nKeep task 8.\n\nDrop task 9. Bye.\n\nLast.", "task 8. drop task 9", "Keep task 8. Drop task 9. Bye."},
		{"Do not \ufffd keep task 8 for now", "keep task 8 for now", "Do not keep task 8 for now"},
		{"Do not \ufffc keep task 8 for now", "keep task 8 for now", "Do not keep task 8 for now"},
		{"Do not \xff keep task 8 for now", "keep task 8 for now", "Do not keep task 8 for now"},
		{"Do not enable e.g. public link sharing.", "public link sharing", "Do not enable e.g. public link sharing."},
		{long + "end. Go. Do not keep task 8 for now. Bye.", "keep task 8 for now", "Do not keep task 8 for now."},
		{long + "end. Do not enable e.g. public link sharing. Bye.", "public link sharing", "Do not enable e.g. public link sharing."},
		{long + "end. Do not enable (i.e., now) logs, etc. vs. public link sharing. Bye.", "public link sharing",
			"Do not enable (i.e., now) logs, etc. vs. public link sharing."},
		{long + "end. Не включай, т. е. вообще, т.е. доступ по ссылке. Всё.", "доступ по ссылке", "Не включай, т. е. вообще, т.е. доступ по ссылке."},
		{long + "end. Do not... keep task 8 for now. Bye.", "keep task 8 for now", "Do not... keep task 8 for now."},
	} {
		t.Run(fmt.Sprint("stored ", i), func(t *testing.T) {
			e.ownerSays(t, fmt.Sprint("s", i), tc.text)
			got := e.acted(t, decisionRecordName, decisionArgs(fmt.Sprintf("decision %d", i), tc.quote))
			var quote string
			require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&quote))
			assert.Equal(t, tc.want, quote)
		})
	}
}

// TestDecisionRecord_LiveSlackChat (LIVE-01): the decision is the model's
// wording, so a chat marked as built on Live Slack answers records none.
func TestDecisionRecord_LiveSlackChat(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "keep task 8 for now"
	e.ownerSays(t, "t1", text)
	exec(t, e.d, `UPDATE chat_conversations SET live_slack_since = (SELECT MAX(id) + 1 FROM chat_messages) WHERE id = ?`, e.b.ConversationID)
	e.refusedDecision(t, text, "Live Slack")
}

func TestDecisionRecord_RefusedInACheckin(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "keep task 8 for now"
	e.turn(t, "checkin", "user", text, checkinOrigin)
	e.refusedDecision(t, text, "owner's own turn")
	e.ownerSays(t, "mac", text)
	e.b.Unattended, e.b.TurnRunning = true, func() error { return nil }
	e.refusedDecision(t, text, "owner's own turn")
	e.b.Unattended, e.b.TurnRunning = false, nil

	// The owner's rerun of a check-in: its message is the trigger, which the
	// owner did not write. A note of Watchman's is none either.
	e.turn(t, "rerun", "user", text, "mac")
	exec(t, e.d, `UPDATE chat_messages SET client_key = ? WHERE turn_id = 'rerun'`, db.CheckinTriggerKey(e.target, testNow))
	e.refusedDecision(t, text, notOwnersWords)
	e.turn(t, "reply", "assistant", text, "mac")
	e.refusedDecision(t, text, notOwnersWords)
	e.b.TurnID = "unknown"
	e.refusedDecision(t, text, "owner's own turn")
}

func TestDecisionRecord_SameDecisionOnce(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "keep task 8 for now"
	e.ownerSays(t, "t1", text)
	// A session's own row with the same text is another row, also when its
	// session is gone.
	sessionRow, _, err := e.d.InsertSessionDecision(context.Background(), db.SessionDecisionInsert{WorkbenchID: e.wb, SessionID: e.session,
		TargetID: sql.NullInt64{Int64: e.target, Valid: true}, DecidedBy: "owner", Decision: text, Why: "asked"})
	require.NoError(t, err)
	exec(t, e.d, `UPDATE session_decisions SET session_id = NULL WHERE id = ?`, sessionRow)

	first := e.acted(t, decisionRecordName, decisionArgs(text, text))
	assert.NotEqualValues(t, sessionRow, first["decision_id"])
	// The turn was killed after the write; its rerun and a later turn say it
	// again, in other case and spacing.
	e.ownerSays(t, "t2", "KEEP task 8 for now")
	again := e.acted(t, decisionRecordName, decisionArgs("  Keep  TASK 8 for\tnow", text))
	assert.Equal(t, first["decision_id"], again["decision_id"])
	assert.Equal(t, true, again["already_recorded"])
	assert.Equal(t, text, again["decision"], "as first written")
	assert.Equal(t, 2, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))

	// Another goal keeps its own row.
	id, created, err := e.d.RecordOwnerChatDecision(context.Background(), e.wb, newTarget(t, e.d, e.wb, 0), text, text)
	require.NoError(t, err)
	assert.True(t, created)
	assert.NotEqualValues(t, first["decision_id"], id)
}

// TestDecisionRecord_SameDecisionAtOnce: two connections record one decision
// at the same moment: one row, and both get its id.
func TestDecisionRecord_SameDecisionAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	open := func() *db.DB {
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	one, two := open(), open()
	wb, err := one.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	target := newTarget(t, one, wb, 0)
	var ids [8]int64
	var created [8]bool
	var errs [8]error
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			d := []*db.DB{one, two}[i%2]
			ids[i], created[i], errs[i] = d.RecordOwnerChatDecision(context.Background(), wb, target, "keep task 8", "keep task 8")
		})
	}
	wg.Wait()
	made := 0
	for i := range ids {
		require.NoError(t, errs[i])
		assert.Equal(t, ids[0], ids[i])
		if created[i] {
			made++
		}
	}
	assert.Equal(t, 1, made)
	assert.Equal(t, 1, count(t, one, `SELECT COUNT(*) FROM session_decisions`))
}

// TestDecisionRecord_FailedWriteIsNotShown: a write that failed counts
// nowhere, and its row says so without the database's own words.
func TestDecisionRecord_FailedWriteIsNotShown(t *testing.T) {
	e := newActingChatEnv(t)
	e.ownerSays(t, "t1", "keep task 8 for now")
	refuse(t, e.d, "INSERT", "session_decisions")
	rc, err := e.try(t, decisionRecordName, decisionArgs("keep task 8", "keep task 8 for now"))
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, "the decision was not recorded", rc.Error)
	p := progress(t, e.d, e.wb, e.session, time.Now())
	assert.Zero(t, p.Decisions)
	assert.Empty(t, p.Timeline)
	_, _, data := composed(t, e.d, e.b.ConversationID, "t2", "Hi", true)
	assert.Empty(t, data.OwnerDecisions)
}

// TestDecisionRecord_TargetGone: a card approved after its target was deleted
// writes nothing.
func TestDecisionRecord_TargetGone(t *testing.T) {
	e := newChatEnv(t)
	e.ownerSays(t, "t1", "keep task 8 for now")
	id := e.propose(t, decisionRecordName, decisionArgs("keep task 8", "keep task 8 for now"))
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`), "a card writes nothing before Approve")
	require.NoError(t, e.d.DeleteTarget(int(e.target)))
	row := e.decide(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "deleted")
	_, _, err := e.d.RecordOwnerChatDecision(context.Background(), e.wb, e.target, "keep task 8", "")
	require.ErrorIs(t, err, db.ErrOwnerDecisionTarget)
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
}

func TestDecisionRecord_Validates(t *testing.T) {
	e := newActingChatEnv(t)
	long := strings.TrimSpace(strings.Repeat("word ", 61))
	e.ownerSays(t, "t1", long)
	for want, args := range map[string]map[string]any{
		"the decision is empty":       decisionArgs(" \n ", long[:20]),
		"the decision has 304":        decisionArgs(long, long[:19]),
		"the owner_quote is empty":    decisionArgs("keep task 8", " "),
		"the owner_quote has 304":     decisionArgs("keep task 8", long),
		"control or invisible charac": decisionArgs("keep\u202e task 8", long[:19]),
	} {
		_, err := e.try(t, decisionRecordName, args)
		require.ErrorContains(t, err, want)
	}
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
}

func TestWatchmanData_OwnerDecisions(t *testing.T) {
	e := newActingChatEnv(t)
	record := func(target int64, decision string) {
		t.Helper()
		_, created, err := e.d.RecordOwnerChatDecision(context.Background(), e.wb, target, decision, "said so")
		require.NoError(t, err)
		require.True(t, created)
	}
	for n := range maxOwnerDecisions + 1 {
		record(e.target, fmt.Sprintf("decision %d", n))
	}
	record(e.target, strings.Repeat("ж", 300))
	exec(t, e.d, `UPDATE session_decisions SET created_at = '2026-12-10T08:00:00Z'`)
	_, _, err := e.d.InsertSessionDecision(context.Background(), db.SessionDecisionInsert{WorkbenchID: e.wb, SessionID: e.session,
		TargetID: sql.NullInt64{Int64: e.target, Valid: true}, DecidedBy: "owner", Decision: "the session's own"})
	require.NoError(t, err)
	record(newTarget(t, e.d, e.wb, 0), "another goal's")

	_, prompt, data := composed(t, e.d, e.b.ConversationID, "t2", "Hi", true)
	require.Len(t, data.OwnerDecisions, 50)
	assert.Equal(t, strings.Repeat("ж", 200), data.OwnerDecisions[0].Decision)
	for i, d := range data.OwnerDecisions[1:] {
		assert.Equal(t, fmt.Sprintf("decision %d", maxOwnerDecisions-i), d.Decision, "newest first")
		assert.True(t, utc("2026-12-10T08:00:00Z").Equal(d.At))
	}
	assert.NotContains(t, prompt, "the session's own")
	assert.NotContains(t, prompt, "another goal's")

	empty := newActingChatEnv(t)
	_, prompt, _ = composed(t, empty.d, empty.b.ConversationID, "t1", "Hi", true)
	assert.Contains(t, prompt, `"owner_decisions":[]`)
}

// TestWatchmanPrompt_DecisionRule: the rule is in the one system prompt both
// providers get, and only where the tool is mounted.
func TestWatchmanPrompt_DecisionRule(t *testing.T) {
	e := newActingChatEnv(t)
	const rule = "When the owner decides something about the work, record it. " +
		"Do not record a decision that `owner_decisions` already holds, in any wording."
	with, _, _ := composed(t, e.d, e.b.ConversationID, "t1", "Hi", true)
	assert.Contains(t, with, rule)
	assert.Contains(t, with, decisionRecordName)
	without, _, _ := composed(t, e.d, e.b.ConversationID, "t1", "Hi", false)
	assert.NotContains(t, without, rule)
}

// recordAt records a decision on target as of at.
func recordAt(t *testing.T, d *db.DB, wb, target int64, decision, at string) {
	t.Helper()
	id, _, err := d.RecordOwnerChatDecision(context.Background(), wb, target, decision, "said so")
	require.NoError(t, err)
	exec(t, d, `UPDATE session_decisions SET created_at = ? WHERE id = ?`, at, id)
}

func TestProgress_OwnerChatDecisionIsInTodaysTimeline(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	recordAt(t, d, wb, root, "do all tasks, keep task 8", "2026-12-10T08:00:00Z")
	recordAt(t, d, wb, root, "yesterday's", "2026-12-08T08:00:00Z")
	want := []TimelineEvent{{At: utc("2026-12-10T08:00:00Z"), Kind: "watchman", Text: "You: do all tasks, keep task 8"}}
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, want, p.Timeline)
	assert.Equal(t, 2, p.Decisions)

	_, created, err := d.RecordOwnerChatDecision(context.Background(), wb, root, "Do all tasks, keep task 8", "said so")
	require.NoError(t, err)
	assert.False(t, created)
	p = progress(t, d, wb, s, testNow)
	assert.Equal(t, want, p.Timeline)
	assert.Equal(t, 2, p.Decisions)
	raw, err := json.Marshal(p.Timeline)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"ref":""`)
}

func TestProgress_CountsOwnerChatDecisions(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	sub := moves(t, d, wb, root, "task")
	dismissed := moves(t, d, wb, root, "gone", step{"dismissed", "2026-12-08T08:00:00Z"})
	at := "2026-12-08T09:00:00Z"
	newItem(t, d, wb, s, "ask", "answered", "", "a", at)
	for _, target := range []int64{root, sub, dismissed, newTarget(t, d, wb, 0)} {
		recordAt(t, d, wb, target, "keep task 8", at)
	}
	// A session's record is the session's journal, not this count, with the
	// session and without it.
	for _, text := range []string{"live", "orphan"} {
		_, _, err := d.InsertSessionDecision(context.Background(), db.SessionDecisionInsert{WorkbenchID: wb, SessionID: s,
			TargetID: sql.NullInt64{Int64: root, Valid: true}, DecidedBy: "owner", Decision: text})
		require.NoError(t, err)
	}
	exec(t, d, `UPDATE session_decisions SET session_id = NULL WHERE decision = 'orphan'`)
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, 3, p.Decisions, "one of Watchman's, the goal's and its task's")
	assert.Zero(t, p.Corrections)
	assert.Zero(t, progress(t, d, wb, newSession(t, d, wb, "claude", 0), testNow).Decisions, "a session without a target")
}
