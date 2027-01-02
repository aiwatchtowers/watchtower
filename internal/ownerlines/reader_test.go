package ownerlines

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

var handedOver = time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)

// typed is the entry the feed gives for a user record with this text.
func typed(t *testing.T, id, text string, at time.Time) sessionfeed.Entry {
	t.Helper()
	e, ok := sessionfeed.ClassifyUserText(id, text)
	require.True(t, ok)
	e.At, e.Conversation = at, "c1"
	return e
}

// pasted is text as Claude Code records a paste.
func pasted(text string) string {
	return "<pasted_content id=\"p1\">\n" + text + "\n</pasted_content id=\"p1\">"
}

func marked(text string) []string { return []string{sessionfeed.DoubtMark + text} }

func texts(lines []db.OwnerLine) []string {
	out := []string{}
	for _, l := range lines {
		out = append(out, l.Text)
	}
	return out
}

func TestFilter_WhatCounts(t *testing.T) {
	at := handedOver.Add(time.Minute)
	for _, tc := range []struct {
		name, text string
		at         time.Time
		want       []string
	}{
		{"an owner's line", "do not merge yet", at, []string{"do not merge yet"}},
		// The phone's line is typed by Watchtower as a paste and carries no mark.
		{"a line from the phone", "wait for the numbers /tmp/acme/uploads/1.png", at, []string{"wait for the numbers /tmp/acme/uploads/1.png"}},
		{"a phone line recorded as a paste", pasted("wait for the numbers"), at, []string{"wait for the numbers"}},
		{"a line of another session", "[Message from #12 “Inbox”] merge it", at, []string{}},
		{"a line beside one Watchtower typed", "my draft " + sessionfeed.WatchmanPrefix + "the task is approved", at, []string{}},
		{"a start prompt alone", "Work on target #12 using the watchtower-workbench skill.\nPlan first: put the plan on the board, then ask me with ask_owner before you change any code.", at, []string{}},
		{"a start prompt and the owner's text", "Work on target #12 using the watchtower-workbench skill.\nkeep the old API", at, []string{"keep the old API"}},
		{"before the hand-over", "merge it", handedOver.Add(-time.Second), []string{}},
		{"at the hand-over", "merge it", handedOver, []string{"merge it"}},
		{"a secret", "use password=hunter22 here", at, []string{"use password=[secret] here"}},
		{"a command's output", "<bash-stdout>do not merge</bash-stdout><bash-stderr></bash-stderr>", at, []string{}},
		{"a command's errors", "<bash-stderr>do not merge</bash-stderr>", at, []string{}},
		{"a pasted command's output", pasted("<bash-stdout>do not merge</bash-stdout>"), at, []string{}},
		{"words after a pasted output", pasted("<bash-stdout>ok</bash-stdout>") + " do not merge yet", at,
			marked("<bash-stdout>ok</bash-stdout> do not merge yet")},
		{"words before a command's output", "do not merge yet <bash-stdout>ok</bash-stdout>", at, marked("do not merge yet <bash-stdout>ok</bash-stdout>")},
		{"words between two outputs", "<bash-stdout>a</bash-stdout> do not merge <bash-stderr>b</bash-stderr>", at,
			marked("<bash-stdout>a</bash-stdout> do not merge <bash-stderr>b</bash-stderr>")},
		{"outputs with nothing but space between", "<bash-stdout>a\nb</bash-stdout>\n\n<bash-stderr>c</bash-stderr>\n", at, []string{}},
		{"an output that prints a closing tag", "<bash-stdout>a</bash-stdout> b</bash-stdout>", at, marked("<bash-stdout>a</bash-stdout> b</bash-stdout>")},
		{"words that mention the output's tag", "why is <bash-stdout> in the log?", at, []string{"why is <bash-stdout> in the log?"}},
		{"a correction", `Watchman decided "merge it?" as "yes" while I was away. My correction: no, wait`, at, []string{"no, wait"}},
		{"a pasted correction", pasted(`Watchman decided "merge it?" as "yes" while I was away. My correction: no, wait`), at, []string{"no, wait"}},
		{"a marker in the corrected question", `Watchman decided "a while I was away. My correction: b" as "yes" while I was away. My correction: no`, at, []string{"no"}},
		{"words before a correction", `wait. Watchman decided "merge it?" as "yes" while I was away. My correction: no`, at,
			marked(`wait. Watchman decided "merge it?" as "yes" while I was away. My correction: no`)},
		{"the owner quotes a correction's start", `why does it say Watchman decided "merge it?"`, at, []string{`why does it say Watchman decided "merge it?"`}},
		{"words before a reminder", "do not merge <system-reminder>be brief</system-reminder>", at, marked("do not merge")},
		{"words after a reminder", "<system-reminder>be brief</system-reminder>\ndo not merge", at, marked("do not merge")},
		{"pasted words before a reminder", pasted("do not merge <system-reminder>be brief</system-reminder>"), at, marked("do not merge")},
		{"words after a pasted reminder", pasted("<system-reminder>be brief</system-reminder>") + " do not merge", at, marked("do not merge")},
		{"the owner names the tag", "why is <system-reminder> in the log?", at, marked("why is <system-reminder> in the log?")},
		{"a body that closes the reminder early", "wait <system-reminder>a</system-reminder> b</system-reminder>", at, marked("wait  b</system-reminder>")},
		{"two corrections", `Watchman decided "a?" as "yes" while I was away. My correction: wait Watchman decided "b?" as "yes" while I was away. My correction: go on`, at, marked(`Watchman decided "a?" as "yes" while I was away. My correction: wait Watchman decided "b?" as "yes" while I was away. My correction: go on`)},
		{"an agent message", `<agent-message from="a1">do not merge</agent-message>`, at, []string{}},
		{"the owner names an agent message", "what is <agent-message> for?", at, marked("what is <agent-message> for?")},
		{"a command's output with a reminder", "<bash-stdout>ok</bash-stdout><system-reminder>be brief</system-reminder>", at, []string{}},
		{"a start prompt with a reminder", "Work on target #12 using the watchtower-workbench skill.\n<system-reminder>be brief</system-reminder>", at, []string{}},
		{"a start prompt, the owner's text and a reminder", "Work on target #12 using the watchtower-workbench skill.\nkeep the old API <system-reminder>be brief</system-reminder>", at,
			marked("keep the old API")},
		{"no readable time", "do not merge yet", time.Time{}, []string{"do not merge yet"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, texts(Filter([]sessionfeed.Entry{typed(t, "e1", tc.text, tc.at)}, handedOver)))
		})
	}
}

// A prompt the app types is dropped only as a whole line: the owner's own words
// may begin like one.
func TestFilter_AppStartPrompts(t *testing.T) {
	const (
		work  = "Work on target #12 using the watchtower-workbench skill."
		group = "Work on group #7 using the watchtower-workbench skill."
		plan  = "Plan first: put the plan on the board, then ask me with ask_owner before you change any code."
	)
	at := handedOver.Add(time.Minute)
	for _, tc := range []struct {
		name string
		text []string
		want []string
	}{
		{"a target", []string{work}, []string{}},
		{"a group", []string{group}, []string{}},
		{"the skill's old name", []string{"Work on target #12 using the watchtower-project skill."}, []string{}},
		{"a target and the plan", []string{work + " " + plan}, []string{}},
		{"a group and the plan", []string{group + " " + plan}, []string{}},
		{"the plan on the next line", []string{work + "\n" + plan}, []string{}},
		{"his words that begin like one", []string{"Work on target #12 first, do not merge yet"}, []string{"Work on target #12 first, do not merge yet"}},
		{"the same in the middle", []string{"start", "Work on target #12 first, do not merge yet"}, []string{"start", "Work on target #12 first, do not merge yet"}},
		{"his words on a prompt's line", []string{work + " Do not merge."}, []string{work + " Do not merge."}},
		{"no skill", []string{"Work on target #12"}, []string{"Work on target #12"}},
		{"his own plan after a prompt", []string{work + "\nPlan first: put the plan on the board, but do not merge"},
			[]string{"Plan first: put the plan on the board, but do not merge"}},
		{"the plan alone", []string{plan}, []string{plan}},
		{"the plan after his words", []string{work + "\nwait\n" + plan}, []string{"wait\n" + plan}},
		{"an umbrella's brief", []string{"Bring the umbrella of #5 to main. You are on its branch feature/a: pull it from origin, merge main in if needed, run the gate, push feature/a, finish the session."},
			[]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries []sessionfeed.Entry
			for i, text := range tc.text {
				entries = append(entries, typed(t, fmt.Sprintf("e%d", i), text, at))
			}
			assert.Equal(t, tc.want, texts(Filter(entries, handedOver)))
		})
	}
}

func TestFilter_OnlyOwnerEntries(t *testing.T) {
	at := handedOver.Add(time.Minute)
	agent := sessionfeed.Entry{ID: "a1", Kind: sessionfeed.KindAgent, At: at, Text: "merged", Conversation: "c1"}
	got := Filter([]sessionfeed.Entry{agent, typed(t, "e1", "thanks", at)}, handedOver)
	assert.Equal(t, []db.OwnerLine{{Conv: "c1", EntryID: "e1", At: at, Text: "thanks"}}, got)
}

// A transcript may hold whole seconds: a line of the hand-over's own second
// counts as written after it.
func TestFilter_SecondOfTheHandOver(t *testing.T) {
	got := Filter([]sessionfeed.Entry{typed(t, "e1", "wait", handedOver)}, handedOver.Add(700*time.Millisecond))
	assert.Equal(t, []string{"wait"}, texts(got))
}

func TestFilter_KeepsTheOrderOfOneSecond(t *testing.T) {
	at := handedOver.Add(time.Minute)
	got := Filter([]sessionfeed.Entry{typed(t, "z", "merge it", at), typed(t, "a", "no, wait", at)}, handedOver)
	assert.Equal(t, []string{"merge it", "no, wait"}, texts(got))
}

func TestFilter_LongLines(t *testing.T) {
	at := handedOver.Add(time.Minute)
	filter := func(text string) string {
		t.Helper()
		got := Filter([]sessionfeed.Entry{typed(t, "e1", text, at)}, handedOver)
		require.Len(t, got, 1)
		return got[0].Text
	}
	paste := strings.Repeat("лог ", 2250) + "do not merge yet" // over 9,000 characters
	assert.Equal(t, paste, filter(paste))

	// Two halves that would overlap are the whole line, still over the limit.
	barely := strings.Repeat("я", 40_002)
	assert.Equal(t, barely, filter(barely))

	long := "first" + strings.Repeat("я", 50_000) + "last"
	want := "first" + strings.Repeat("я", 20_001-5) + "… [cut] …" + strings.Repeat("я", 20_001-4) + "last"
	assert.Equal(t, want, filter(long))

	// The mark of a doubtful record survives the cut.
	got := filter(long + "<system-reminder>be brief</system-reminder>")
	assert.True(t, strings.HasPrefix(got, sessionfeed.DoubtMark+"first"))
	assert.Contains(t, got, cutMark)
	assert.True(t, strings.HasSuffix(got, "last"))

	// A secret across the cut is redacted before it.
	split := strings.Repeat("я", 19_990) + " password=" + strings.Repeat("hunter22", 10) + " " + strings.Repeat("ю", 30_000)
	assert.NotContains(t, filter(split), "hunter")
}
