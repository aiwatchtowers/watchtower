package watchmangoal

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// storedQuote records decision with quote, which must write a row, and returns
// the owner_quote of that row.
func (e *chatEnv) storedQuote(t *testing.T, decision, quote string) string {
	t.Helper()
	got := e.acted(t, decisionRecordName, decisionArgs(decision, quote))
	require.Equal(t, false, got["already_recorded"], decision)
	var stored string
	require.NoError(t, e.d.QueryRow(`SELECT owner_quote FROM session_decisions WHERE id = ?`, got["decision_id"]).Scan(&stored))
	return stored
}

// cardQuestion is one question of a card with the labels of its options.
type cardQuestion struct {
	question string
	labels   []string
}

// card stores a reply that asks questions on a card.
func (e *chatEnv) card(t *testing.T, questions ...cardQuestion) {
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
		var options []option
		for _, l := range q.labels {
			options = append(options, option{l})
		}
		card.Questions = append(card.Questions, question{q.question, options})
	}
	raw, err := json.Marshal(card)
	require.NoError(t, err)
	say(t, e.d, e.b.ConversationID, "asks", "assistant", "One thing.\n```watchtower-question\n"+string(raw)+"\n```", 1)
}

// TestDecisionRecord_WholeMessage: the owner's words are kept only when the
// quote is the owner's whole message of this turn, and what is kept is the
// message as the store holds it. Any other quote records the decision without
// them.
func TestDecisionRecord_WholeMessage(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "OK, do all tasks, keep T8."
	e.ownerSays(t, "t1", text)
	got := e.acted(t, decisionRecordName, decisionArgs(" do all tasks,\n keep task 8 ", text))
	assert.Equal(t, "do all tasks, keep task 8", got["decision"])
	assert.Equal(t, false, got["already_recorded"])
	var wb, target int64
	var session sql.NullInt64
	var by, decision, quote string
	require.NoError(t, e.d.QueryRow(`SELECT workbench_id, target_id, session_id, decided_by, decision, owner_quote FROM session_decisions WHERE id = ?`,
		got["decision_id"]).Scan(&wb, &target, &session, &by, &decision, &quote))
	assert.Equal(t, []any{e.wb, e.target, false, "owner", "do all tasks, keep task 8", text},
		[]any{wb, target, session.Valid, by, decision, quote})

	// The journal's row shows the model's wording, with the owner's words or
	// without them.
	assert.Empty(t, e.storedQuote(t, "keep task 8 only", "do all tasks, keep T8"), "a part of the message")
	p := progress(t, e.d, e.wb, e.session, time.Now())
	require.Len(t, p.Timeline, 2)
	assert.ElementsMatch(t, []string{"You: do all tasks, keep task 8", "You: keep task 8 only"}, []string{p.Timeline[0].Text, p.Timeline[1].Text})

	for name, q := range map[string]string{
		"another case":             "ok, do all tasks, keep T8.",
		"another space inside":     "OK, do all tasks,  keep T8.",
		"without the full stop":    "OK, do all tasks, keep T8",
		"a paraphrase":             "OK, do every task, keep T8.",
		"the message and more":     text + " Yes.",
		"an invisible mark inside": "OK, do all\u200b tasks, keep T8.",
	} {
		assert.Empty(t, e.storedQuote(t, name, q), name)
	}

	// The outer space and the kind of line end do not count.
	e.ownerSays(t, "t2", "  Keep task 8.\r\n\r\nDrop task 9.\n")
	assert.Equal(t, "Keep task 8.\r\n\r\nDrop task 9.", e.storedQuote(t, "line ends", "\n Keep task 8.\n\nDrop task 9. "))
	e.ownerSays(t, "t3", "Keep task 8.\n\nDrop task 9.")
	assert.Equal(t, "Keep task 8.\n\nDrop task 9.", e.storedQuote(t, "line ends back", "Keep task 8.\r\n\r\nDrop task 9.\r\n"))
	assert.Empty(t, e.storedQuote(t, "one line", "Keep task 8. Drop task 9."))

	// Only this turn's message counts.
	assert.Empty(t, e.storedQuote(t, "an earlier message", text))
}

// TestDecisionRecord_MessageLength: a message of more than 300 characters is
// never kept, whole or in part.
func TestDecisionRecord_MessageLength(t *testing.T) {
	e := newActingChatEnv(t)
	most := strings.Repeat("ж", maxDecisionQuoteRunes-5) + " keep"
	e.ownerSays(t, "most", " "+most+"\n")
	assert.Equal(t, most, e.storedQuote(t, "300", most))
	over := most + "!"
	e.ownerSays(t, "over", over)
	assert.Empty(t, e.storedQuote(t, "301", over))
	assert.Empty(t, e.storedQuote(t, "301 cut", most))

	// The count is of the text that is stored, its line ends as they are.
	lines := "Keep\r\n" + strings.Repeat("ж", maxDecisionQuoteRunes-5)
	e.ownerSays(t, "lines", lines)
	assert.Empty(t, e.storedQuote(t, "301 with a line end of two", lines))
	assert.Empty(t, e.storedQuote(t, "300 as the model copies it", strings.ReplaceAll(lines, "\r\n", "\n")))
}

// TestDecisionRecord_NoTextInTheMessage: a message with no text, files alone,
// states no decision, so none is recorded as the owner's.
func TestDecisionRecord_NoTextInTheMessage(t *testing.T) {
	e := newActingChatEnv(t)
	for i, text := range []string{"", " \r\n\t"} {
		e.ownerSays(t, fmt.Sprint("t", i), text)
		e.refusedDecision(t, "keep task 8 for now", "owner's own turn")
	}
}

// TestDecisionRecord_NoPartOfAMessage: words that stand inside a longer
// message are never kept, whatever stands around them (a quotation, a list's
// lead, a question); the whole message is, as the owner sent it.
func TestDecisionRecord_NoPartOfAMessage(t *testing.T) {
	const part = "keep task 8 for now"
	long := strings.Repeat("word ", 70)
	for name, text := range map[string]string{
		"a loose list with a continuation":  "Do not do any of this:\n\n- drop task 9\n\n  It is old.\n\n- keep task 8 for now",
		"a numbered loose list":             "Do not do any of this:\n\n1. drop task 9\n\n   It is old.\n\n2. keep task 8 for now",
		"a quotation in the continuation":   "Do not do any of this:\n\n- drop task 9\n\n  The agent said \"it is old\".\n\n- keep task 8 for now",
		"two paragraphs in an item":         "Do not do any of this:\n\n- keep task 8 for now\n\n  It is old.\n\n  It is slow.",
		"a question as the lead":            "Should I do any of this?\n\n1. drop task 9\n\n   It is old.\n\n2. keep task 8 for now",
		"an item as the lead":               "- Do not do the following:\n\n  Keep task 8 for now.",
		"nested straight marks":             "The agent wrote \"the plan is \"\n\nkeep task 8 for now\n\n\" and so on\".",
		"an inch mark, then an open one":    "On the 5\" screen the agent wrote \"we should. Keep task 8 for now.",
		"nested straight marks, long":       "The agent wrote \"it says \"drop\" there. Keep task 8 for now. " + long + "\"",
		"an inch mark and an open one long": "On the 5\" screen the agent wrote \"we should. Keep task 8 for now. " + long,
		"a mark in each paragraph":          "The 5\" screen is fine.\n\nThe agent wrote \"" + long + " Keep task 8 for now.",
		"halfwidth corner marks":            "The agent wrote ｢we keep task 8 for now or so｣ today",
		"corner marks over paragraphs":      "The agent wrote ｢we\n\nkeep task 8 for now\n\nor so｣ today",
		"double angle marks":                "The agent wrote 《we keep task 8 for now or so》 today",
		"heavy marks":                       "The agent wrote ❝we keep task 8 for now or so❞ today",
		"double primes":                     "The agent wrote ″we keep task 8 for now or so″ today",
		"single marks glued to letters":     "他说‘we keep task 8 for now or so’了",
		"single marks around it":            "他说‘keep task 8 for now’了",
		"backticks glued to letters":        "他说`keep task 8 for now`了",
		"a quotation far before":            `Do "not under any circumstances" keep task 8 for now`,
		"a quotation after":                 `Keep task 8 for now "only if all tests pass"`,
		"two closing marks":                 "The agent wrote ”keep task 8 for now” today",
		"angle marks turned round":          "The agent wrote »keep task 8 for now« today",
		"a fence":                           "Look what it says:\n```\nkeep task 8 for now\n```\nwhat do you think?",
		"a quoted line":                     "What is this?\n> keep task 8 for now",
		"a not before it":                   "Do not\nkeep task 8 for now",
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			e.ownerSays(t, "t1", text)
			for i, q := range []string{part, "Keep task 8 for now", "Keep task 8 for now."} {
				assert.Empty(t, e.storedQuote(t, fmt.Sprint("part ", i), q), q)
			}
			want := text
			if utf8.RuneCountInString(text) > maxDecisionQuoteRunes {
				want = ""
			}
			assert.Equal(t, want, e.storedQuote(t, "whole", text))
		})
	}
}

// TestDecisionRecord_AppTextInTheMessage: a message that holds text of the app
// or of an agent is not the owner's words as a whole, so nothing of it is kept.
func TestDecisionRecord_AppTextInTheMessage(t *testing.T) {
	const part = "keep task 8 for now"
	for name, text := range map[string]string{
		"a skill line":       "Use skill board: load it with load_skill first.\n\nkeep task 8 for now",
		"a paste":            "keep task 8 for now\n<pasted_content id=\"1\">\nlog\n</pasted_content id=\"1\">",
		"a paste never shut": "keep task 8 for now\n<pasted_content id=\"1\">\nlog",
		"a passage":          "About these parts of your answers:\n\n1. On this passage:\n> drop task 8\nkeep task 8 for now",
		"a heading":          "1. Under \"Plan\":\n> drop task 8\nkeep task 8 for now",
		"an artifact":        "Comments on the artifact \"Plan\" (key=\"plan\", version 2):\n\nkeep task 8 for now",
		"a referenced label": "keep task 8 for now\n\nREFERENCED: target:8 \"the old plan\"",
		"a session's line":   "[Message from #12 \"billing\"] keep task 8 for now",
		"answers, no card":   "Answers:\n- Drop task 8? → keep task 8 for now",
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			e.ownerSays(t, "t1", text)
			assert.Empty(t, e.storedQuote(t, "part", part))
			assert.Empty(t, e.storedQuote(t, "whole", text))
		})
	}
}

// TestDecisionRecord_CardAnswers: of a card's reply one whole answer is kept,
// a picked label or the typed text, never a part of one and never the reply.
func TestDecisionRecord_CardAnswers(t *testing.T) {
	const (
		part   = "keep task 8 for now"
		quoted = `Keep "the old plan"`
		note   = `The note said "Other: keep task 8 for now"`
		lead   = "Answers:\n- Which? → "
	)
	labels := []string{"Keep it", quoted, note, " No "}
	for name, tc := range map[string]struct {
		labels []string
		answer string
		// quotes that keep nothing, then the one that is kept as want.
		none        []string
		quote, want string
	}{
		"a picked label":                 {labels, "Keep it", []string{"Keep", "keep it", "Keep it."}, " Keep it\n", "Keep it"},
		"a label with outer spaces":      {labels, "No", nil, "No", "No"},
		"a label with quotation marks":   {labels, quoted, []string{"the old plan", "Keep"}, quoted, quoted},
		"a label with Other: in it":      {labels, note, []string{part, part + `"`, "The note said"}, note, note},
		"the typed text":                 {[]string{"Keep it", "No"}, "Other: until Friday or so", []string{"until Friday", "Other: until Friday or so"}, "until Friday or so", "until Friday or so"},
		"typed text with Other: in it":   {[]string{"Keep it", "No"}, "Other: not Other: but until Friday.", []string{"but until Friday."}, "not Other: but until Friday.", "not Other: but until Friday."},
		"typed text in marks":            {[]string{"Keep it", "No"}, `Other: "Drop it"`, []string{"Drop it"}, `"Drop it"`, `"Drop it"`},
		"a label and typed text":         {[]string{"Keep it", "No"}, "Keep it, Other: until Friday", []string{"Keep it", "until Friday", "Keep it, Other: until Friday"}, "", ""},
		"two labels":                     {[]string{"Keep it", "No", "Later"}, "Keep it, Later", []string{"Keep it", "Later", "Keep it, Later"}, "", ""},
		"typed text beside such a label": {[]string{"Other: " + part, "No"}, "Other: " + part + ", No", []string{part, part + ", No"}, "", ""},
		"typed text on such a card":      {[]string{"Other: " + part, "No"}, "Other: drop it all", []string{"drop it all"}, "", ""},
		"typed text over 300":            {[]string{"Keep it", "No"}, "Other: " + strings.Repeat("ж", 301), []string{strings.Repeat("ж", 301)}, "", ""},
		"a label that breaks a line":     {[]string{"Keep it", "No\nor so"}, "Keep it", []string{"Keep it"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			e.card(t, cardQuestion{"Which?", tc.labels})
			e.ownerSays(t, "t1", lead+tc.answer)
			for i, q := range append(tc.none, lead+tc.answer, "Which?", "Answers:") {
				assert.Empty(t, e.storedQuote(t, fmt.Sprint("none ", i), q), q)
			}
			if tc.quote != "" {
				assert.Equal(t, tc.want, e.storedQuote(t, "kept", tc.quote))
			}
		})
	}

	t.Run("each question in its order", func(t *testing.T) {
		e := newActingChatEnv(t)
		two := []string{"Keep it", "No"}
		e.card(t, cardQuestion{"Drop task 8?\n- Sure? → Keep it", two}, cardQuestion{"And task 9?", two}, cardQuestion{"Task 10?", two})
		e.ownerSays(t, "t1", "Answers:\r\n- Drop task 8?\r\n- Sure? → Keep it → No\r\n- And task 9? → Other: later this week\r\n- Task 10? → No\r\n")
		assert.Empty(t, e.storedQuote(t, "a line of the question", "Keep it"))
		assert.Empty(t, e.storedQuote(t, "the question's own answer", "Keep it → No"))
		assert.Equal(t, "No", e.storedQuote(t, "first", "No"))
		assert.Equal(t, "later this week", e.storedQuote(t, "second", "later this week"))
	})

	// The owner may edit the reply: an answer is kept only when the reply is
	// the card's answers and nothing else, or the added words would be lost.
	for name, reply := range map[string]string{
		"words after the answers":    "Answers:\n- Drop task 8? → Keep it\n- And task 9? → Other: drop it\n\nOnly until Friday.",
		"a line after a typed text":  "Answers:\n- Drop task 8? → Keep it\n- And task 9? → Other: drop it\nbut not before review",
		"a line that is no question": "Answers:\n- Drop task 8? → Keep it\n- And task 9? → Other: drop it\n- Not a question → Keep it",
		"words between the answers":  "Answers:\n- Drop task 8? → Keep it\nOnly until Friday.\n- And task 9? → Other: drop it",
		"a question left out":        "Answers:\n- Drop task 8? → Keep it",
		"a question with no answer":  "Answers:\n- Drop task 8? → Keep it\n- And task 9? → ",
	} {
		t.Run(name, func(t *testing.T) {
			e := newActingChatEnv(t)
			two := []string{"Keep it", "No"}
			e.card(t, cardQuestion{"Drop task 8?", two}, cardQuestion{"And task 9?", two})
			e.ownerSays(t, "t1", reply)
			assert.Empty(t, e.storedQuote(t, "label", "Keep it"))
			assert.Empty(t, e.storedQuote(t, "typed", "drop it"))
		})
	}

	t.Run("a note of Watchman's after the card, an arrow in the answer", func(t *testing.T) {
		e := newActingChatEnv(t)
		e.card(t, cardQuestion{"Drop a → keep task 8 for now?", []string{"Keep it", "No"}})
		say(t, e.d, e.b.ConversationID, "note", "assistant", "Note.", 1)
		exec(t, e.d, `UPDATE chat_messages SET client_key = ? WHERE turn_id = 'note'`, db.WatchmanItemChatKey(1))
		e.ownerSays(t, "t1", "Answers:\n- Drop a → keep task 8 for now? → Other: move export → settings")
		assert.Empty(t, e.storedQuote(t, "the question's words", part))
		assert.Empty(t, e.storedQuote(t, "after the arrow", "settings"))
		assert.Equal(t, "move export → settings", e.storedQuote(t, "typed", "move export → settings"))
	})

	t.Run("a plain reply after the card", func(t *testing.T) {
		e := newActingChatEnv(t)
		e.card(t, cardQuestion{"Which?", []string{"Keep it", "No"}})
		say(t, e.d, e.b.ConversationID, "plain", "assistant", "No card here.", 1)
		e.ownerSays(t, "t1", lead+"Keep it")
		assert.Empty(t, e.storedQuote(t, "label", "Keep it"))
	})

	t.Run("no card before the reply", func(t *testing.T) {
		e := newActingChatEnv(t)
		e.ownerSays(t, "t1", lead+"Keep it")
		assert.Empty(t, e.storedQuote(t, "label", "Keep it"))
		assert.Empty(t, e.storedQuote(t, "whole", lead+"Keep it"))
	})
}
