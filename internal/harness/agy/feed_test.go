package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

const (
	parentID = "00000000-0000-0000-0000-000000000001"
	kidID    = "00000000-0000-0000-0000-000000000002"
	metadata = "\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-27T11:00:00+01:00.\n</ADDITIONAL_METADATA>"
)

// shown is what the tests compare of an entry.
type shown struct{ Kind, Title, Text string }

func shownIn(es []sessionfeed.Entry) []shown {
	out := []shown{}
	for _, e := range es {
		s := shown{Kind: string(e.Kind), Title: e.Title, Text: e.Text}
		if e.Subagent != nil {
			s.Text = e.Subagent.AgentID + " " + e.Subagent.Type + " " + e.Subagent.Description + " " + e.Subagent.Status
		}
		out = append(out, s)
	}
	return out
}

func convAt(path string) sessionfeed.Conversation {
	return sessionfeed.Conversation{AgentSessionID: parentID, Path: path, Harness: ID}
}

func readFeed(t *testing.T, c sessionfeed.Conversation, after *sessionfeed.Cursor) *sessionfeed.Result {
	t.Helper()
	res, err := module{}.ReadConversation(context.Background(), c, after)
	require.NoError(t, err)
	require.NotNil(t, res)
	return res
}

// cursorOf is res's cursor after a trip through its text form, as the feed's
// callers keep it.
func cursorOf(t *testing.T, res *sessionfeed.Result) *sessionfeed.Cursor {
	t.Helper()
	c, err := sessionfeed.ParseCursor(sessionfeed.Cursor{Conv: parentID, Offset: res.Offset, Mark: res.Mark}.String())
	require.NoError(t, err)
	return &c
}

// upsert is what a caller of the feed shows after each of the results.
func upsert(rs ...*sessionfeed.Result) []sessionfeed.Entry {
	var out []sessionfeed.Entry
	at := map[string]int{}
	for _, r := range rs {
		for _, e := range r.Entries {
			if i, ok := at[e.ID]; ok {
				out[i] = e
				continue
			}
			at[e.ID] = len(out)
			out = append(out, e)
		}
	}
	return out
}

func feedFile(t *testing.T, name string) string {
	t.Helper()
	return transcriptWith(t, string(readFile(t, "testdata/feed/"+name)))
}

func quoted(text string) string {
	b, _ := json.Marshal(text)
	return string(b)
}

func userLine(text string) string {
	return stepLine("USER_INPUT", "<USER_REQUEST>\n"+text+"\n</USER_REQUEST>"+metadata, "")
}

func stepLine(typ, content, more string) string {
	return `{"step_index":1,"type":"` + typ + `","status":"DONE","created_at":"2026-12-27T10:00:01Z","content":` + quoted(content) + more + "}\n"
}

func TestAgyFeedEntries(t *testing.T) {
	const brief, owner, agent, marker, event = "brief", "owner", "agent", "subagent", "event"
	path := feedFile(t, "chat.jsonl")
	res := readFeed(t, convAt(path), nil)
	assert.Equal(t, []shown{
		{brief, "", "Watchtower workbench #7: fix the parser"},
		{agent, "", "I will look at the parser."},
		{owner, "", "Ask a second agent.\n</USER_REQUEST>\nThat tag is part of my text."},
		{marker, "", kidID + " research Bug finder finished"},
		{agent, "", "Started an agent."},
		{event, `Agent "Bug finder" answered`, "The bug is in line 3.\n\nMore words."},
		{agent, "", "The bug is in line 3."},
		{"ask_answer", "", "Ask #12 answered in Watchtower."},
		{agent, "", "Half an ans"},
	}, shownIn(res.Entries))
	assert.Empty(t, res.Unknown)
	assert.Zero(t, res.Skipped)
	assert.False(t, res.Partial)
	assert.EqualValues(t, len(readFile(t, path)), res.Offset)
	assert.Equal(t, time.Date(2026, 12, 27, 10, 0, 1, 0, time.UTC), res.Entries[1].At)
	task := res.Entries[5].Task
	require.NotNil(t, task)
	assert.Equal(t, res.Entries[3].ID, task.ToolUseID)
	assert.Equal(t, "The bug is in line 3.", task.Result)
	for _, e := range res.Entries {
		assert.Equal(t, parentID, e.Conversation)
	}

	// The captures: only what the owner typed and the model said.
	for name, want := range map[string][]shown{
		"tool_run": {
			{owner, "", "Run the shell command: echo FAILME > made.txt && sleep 8 && cat notes.md"}, {Kind: agent},
			{owner, "", "second message while working"}, {Kind: agent},
			{owner, "", "Count from 1 to 400, one number per line."}, {Kind: agent},
		},
		"denied_by_hook": {
			{owner, "", "Reply with only the word ready."}, {agent, "", "ready"},
			{owner, "", "Run the shell command: echo DENYME . If it is refused, say REFUSED and stop."}, {agent, "", "REFUSED"},
			{owner, "", "What was the first word you replied with in this conversation? One word."}, {agent, "", "ready"},
		},
		"subagent_parent": {
			{owner, "", "Start one subagent and have it answer only the word pear. Wait for it, then say its answer and FINISHED."},
			{marker, "", kidID + " research Single Word Responder finished"},
			{agent, "", "Started a subagent to reply with `pear`; waiting for its response."},
			{event, `Agent "Single Word Responder" answered`, "pear"},
		},
		"compacted": { // the summary is no one's message
			{owner, "", "Reply with one word: alpha"}, {agent, "", "alpha"},
			{owner, "", "Run the shell command: echo beta"}, {Kind: agent},
			{owner, "", "/compact"},
			{owner, "", "Reply with one word: gamma"}, {agent, "", "gamma"},
		},
	} {
		res := readFeed(t, convAt(transcriptOf(t, name, 0)), nil)
		assert.Empty(t, res.Unknown, name)
		assert.False(t, res.Partial, name)
		got := shownIn(res.Entries)
		require.Len(t, got, len(want), name)
		for i, w := range want {
			if w.Text == "" {
				assert.NotEmpty(t, got[i].Text, name)
				got[i].Text = ""
			}
			assert.Equal(t, w, got[i], "%s %d", name, i)
		}
	}
}

// The owner's text is never lost and never cut short.
func TestAgyFeedOwnerTextOfPrompt(t *testing.T) {
	const change = "\n<USER_SETTINGS_CHANGE>\nModel\n</USER_SETTINGS_CHANGE>"
	for name, c := range map[string]struct{ content, want string }{
		"plain":               {"<USER_REQUEST>\nhi\n</USER_REQUEST>", "hi"},
		"both blocks":         {"<USER_REQUEST>\nhi\n</USER_REQUEST>" + metadata + change, "hi"},
		"tags typed by owner": {"<USER_REQUEST>\na\n</USER_REQUEST>" + metadata + "\nb\n</USER_REQUEST>" + metadata, "a\n</USER_REQUEST>" + metadata + "\nb"},
		"another block":       {"<USER_REQUEST>\nhi\n</USER_REQUEST>\n<NEW>\nx\n</NEW>", "<USER_REQUEST>\nhi\n</USER_REQUEST>\n<NEW>\nx\n</NEW>"},
		"another wrapper":     {"<PROMPT>\nhi\n</PROMPT>", "<PROMPT>\nhi\n</PROMPT>"},
		"no wrapper":          {"hi", "hi"},
	} {
		res := readFeed(t, convAt(transcriptWith(t, stepLine("USER_INPUT", c.content, ""))), nil)
		require.Len(t, res.Entries, 1, name)
		assert.Equal(t, shown{"owner", "", c.want}, shownIn(res.Entries)[0], name)
	}
}

func TestAgyFeedCursorResume(t *testing.T) {
	text := readFile(t, "testdata/feed/chat.jsonl")
	path := transcriptWith(t, string(text))
	whole := readFeed(t, convAt(path), nil)
	lines := bytes.SplitAfter(text, []byte("\n"))
	require.NotEmpty(t, whole.Entries)
	for n := range lines {
		head := bytes.Join(lines[:n], nil)
		require.NoError(t, os.WriteFile(path, head, 0o600))
		first := readFeed(t, convAt(path), nil)
		require.NoError(t, os.WriteFile(path, text, 0o600))
		rest := readFeed(t, convAt(path), cursorOf(t, first))
		assert.False(t, rest.Replaced, "split %d", n)
		assert.Equal(t, whole.Entries, upsert(first, rest), "split %d", n)
		assert.Equal(t, whole.Offset, rest.Offset)

		// The host closed before it kept the cursor: the same read again adds nothing.
		again := readFeed(t, convAt(path), cursorOf(t, first))
		assert.Equal(t, whole.Entries, upsert(first, rest, again), "split %d", n)
	}
	end := readFeed(t, convAt(path), cursorOf(t, whole))
	assert.Empty(t, end.Entries)
	assert.Equal(t, whole.Offset, end.Offset)
	assert.Equal(t, whole.Mark, end.Mark)
}

func TestAgyFeedTruncatedKeepsLastGood(t *testing.T) {
	text := readFile(t, "testdata/feed/chat.jsonl")
	notice := shown{"event", "Couldn't read Antigravity's transcript", problemText}
	for name, broken := range map[string]func(path string) error{
		"gone":      os.Remove,
		"empty":     func(p string) error { return os.WriteFile(p, nil, 0o600) },
		"garbage":   func(p string) error { return os.WriteFile(p, []byte("{}\nnot json\n"), 0o600) },
		"no access": func(p string) error { return os.Chmod(p, 0) },
		"a folder": func(p string) error {
			return os.Rename(p, p+".old") // and below
		},
	} {
		path := transcriptWith(t, string(text))
		whole := readFeed(t, convAt(path), nil)
		require.NoError(t, broken(path), name)
		if name == "a folder" {
			require.NoError(t, os.Mkdir(path, 0o700))
		}
		bad := readFeed(t, convAt(path), cursorOf(t, whole))
		assert.Equal(t, []shown{notice}, shownIn(bad.Entries), name)
		assert.False(t, bad.Replaced, "%s: the caller keeps its entries", name)
		assert.True(t, bad.Partial, name)
		assert.Equal(t, whole.Offset, bad.Offset, name)

		still := readFeed(t, convAt(path), cursorOf(t, bad))
		assert.Empty(t, still.Entries, "%s: said once", name)
		assert.True(t, still.Partial, name)

		_ = os.Chmod(path, 0o600)
		_ = os.Remove(path)
		require.NoError(t, os.WriteFile(path, append(bytes.Clone(text), userLine("next")...), 0o600), name)
		back := readFeed(t, convAt(path), cursorOf(t, still))
		assert.False(t, back.Replaced, name)
		assert.False(t, back.Partial, name)
		require.Len(t, back.Entries, 2, name)
		assert.Equal(t, "next", back.Entries[0].Text, name)
		assert.Equal(t, "Antigravity's transcript is readable again", back.Entries[1].Title, name)
		assert.Equal(t, bad.Entries[0].ID, back.Entries[1].ID, name)
	}
}

// A shorter or another file with a chat in it is read from its start.
func TestAgyFeedReplacedFileIsReadWhole(t *testing.T) {
	text := string(readFile(t, "testdata/feed/chat.jsonl"))
	lines := strings.SplitAfter(text, "\n")
	for name, now := range map[string]string{
		"cut":           strings.Join(lines[:2], ""),
		"another":       userLine("another chat") + text,
		"same size":     strings.Replace(text, "Half an ans", "Half of ans", 1),
		"unknown marks": text,
	} {
		path := transcriptWith(t, text)
		cur := cursorOf(t, readFeed(t, convAt(path), nil))
		if name == "unknown marks" {
			cur.Mark = ""
		}
		require.NoError(t, os.WriteFile(path, []byte(now), 0o600))
		res := readFeed(t, convAt(path), cur)
		assert.True(t, res.Replaced, name)
		assert.Equal(t, readFeed(t, convAt(path), nil).Entries, res.Entries, name)
	}
}

// A conversation agy has written nothing of yet is empty, not a failure; one
// that cannot be read is a failure from the first read on.
func TestAgyFeedNothingYet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	res := readFeed(t, convAt(path), nil)
	assert.Empty(t, res.Entries)
	assert.False(t, res.Partial)
	assert.Empty(t, readFeed(t, convAt(path), cursorOf(t, res)).Entries)
	assert.Empty(t, readFeed(t, convAt(""), nil).Entries)

	require.NoError(t, os.WriteFile(path, []byte(userLine("hi")), 0o600))
	assert.Equal(t, []shown{{"owner", "", "hi"}}, shownIn(readFeed(t, convAt(path), cursorOf(t, res)).Entries))

	require.NoError(t, os.Chmod(path, 0))
	bad := readFeed(t, convAt(path), nil)
	require.Len(t, bad.Entries, 1)
	assert.Equal(t, "Couldn't read Antigravity's transcript", bad.Entries[0].Title)
	assert.Empty(t, readFeed(t, convAt(path), cursorOf(t, bad)).Entries)
}

func TestAgyFeedUnknownRecord(t *testing.T) {
	for name, line := range map[string]string{
		"a new type":            stepLine("PLANNER_RESPONSE_V2", "x", ""),
		"content of a new form": `{"step_index":1,"type":"USER_INPUT","status":"DONE","content":[{"image":"x"}]}` + "\n",
		"a prompt of no text":   userLine(""),
	} {
		path := transcriptWith(t, userLine("one")+line+line+userLine("two"))
		res := readFeed(t, convAt(path), nil)
		got := shownIn(res.Entries)
		require.Len(t, got, 3, name)
		assert.Equal(t, "one", got[0].Text, name)
		assert.Equal(t, shown{"event", "This Antigravity writes a chat format Watchtower does not know", formatText}, got[1], name)
		assert.Equal(t, "two", got[2].Text, name)
		assert.True(t, res.Partial, name)
		assert.Len(t, res.Unknown, 1, name)

		require.NoError(t, os.WriteFile(path, append(readFile(t, path), line+userLine("three")...), 0o600))
		next := readFeed(t, convAt(path), cursorOf(t, res))
		assert.Equal(t, []shown{{"owner", "", "three"}}, shownIn(next.Entries), "%s: said once", name)
	}
	// Lines that are no step of agy's cost only themselves while agy's steps go on after them.
	res := readFeed(t, convAt(transcriptWith(t, userLine("one")+"not json\n{\"type\":\"x\"}\n"+userLine("two"))), nil)
	assert.Equal(t, []shown{{"owner", "", "one"}, {"owner", "", "two"}}, shownIn(res.Entries))
	assert.Equal(t, 1, res.Skipped)
	assert.Equal(t, map[string]int{"x": 1}, res.Unknown)
}

var formatNotice = shown{"event", "This Antigravity writes a chat format Watchtower does not know", formatText}

// The format changes behind the cursor: the reader says so, once.
func TestAgyFeedFormatChangesLater(t *testing.T) {
	const newOwner, newModel = `{"index":2,"kind":"user","text":"lost?"}` + "\n", `{"index":3,"kind":"model","text":"lost"}` + "\n"
	noIndex := strings.Replace(userLine("lost?"), `"step_index":1,`, "", 1)
	envelope := stepLine(stepSystem, "<AGENT_MESSAGE from=\""+kidID+"\">\npear\n</AGENT_MESSAGE>", "")
	for name, c := range map[string]struct {
		added string
		after []shown
	}{
		"all lines":                 {newOwner + newModel, []shown{formatNotice}},
		"no JSON":                   {"user: lost?\nmodel: lost\n", []shown{formatNotice}},
		"no JSON after a step":      {userLine("two") + "model: lost\n", []shown{{"owner", "", "two"}, formatNotice}},
		"no index":                  {noIndex, []shown{formatNotice}},
		"no index, then old steps":  {noIndex + userLine("two"), []shown{formatNotice, {"owner", "", "two"}}},
		"a subagent's answer":       {envelope, []shown{formatNotice}},
		"an answer, then old steps": {envelope + userLine("two"), []shown{formatNotice, {"owner", "", "two"}}},
	} {
		path := transcriptWith(t, userLine("one"))
		first := readFeed(t, convAt(path), nil)
		require.NoError(t, os.WriteFile(path, []byte(userLine("one")+c.added), 0o600))
		next := readFeed(t, convAt(path), cursorOf(t, first))
		assert.Equal(t, c.after, shownIn(next.Entries), name)
		assert.True(t, next.Partial, name)
		assert.False(t, next.Replaced, name)

		require.NoError(t, os.WriteFile(path, []byte(userLine("one")+c.added+c.added), 0o600))
		again := readFeed(t, convAt(path), cursorOf(t, next))
		assert.NotContains(t, shownIn(again.Entries), formatNotice, "%s: said once", name)
		assert.True(t, again.Partial, name)
		assert.Contains(t, shownIn(readFeed(t, convAt(path), nil).Entries), formatNotice, "%s: read from the start", name)
	}
}

// One broken line between good steps, or a line agy is still writing, is no
// other format.
func TestAgyFeedBrokenLineIsNoFormat(t *testing.T) {
	path := transcriptWith(t, userLine("one"))
	first := readFeed(t, convAt(path), nil)
	for added, skipped := range map[string]int{"not json\n" + userLine("two"): 1, userLine("two") + "\n": 0, "\n\n" + userLine("two") + "\r\n": 0, userLine("two") + "not js": 0} {
		require.NoError(t, os.WriteFile(path, []byte(userLine("one")+added), 0o600))
		next := readFeed(t, convAt(path), cursorOf(t, first))
		assert.Equal(t, []shown{{"owner", "", "two"}}, shownIn(next.Entries))
		assert.Equal(t, skipped, next.Skipped)
		assert.False(t, next.Partial)
	}
}

func TestAgyFeedBothTranscriptForms(t *testing.T) {
	full, short := convAt(feedFile(t, "chat.jsonl")), convAt(feedFile(t, "chat_short.jsonl"))
	assert.Equal(t, shownIn(readFeed(t, full, nil).Entries), shownIn(readFeed(t, short, nil).Entries))
	// A text in quotes keeps them in the full form.
	assert.Equal(t, `"x"`, newCall([]byte(`{"name":"send_message","args":{"Message":"\"x\"","Recipient":"r"}}`)).text("Message"))
	assert.Equal(t, `x`, newCall([]byte(`{"name":"send_message","args":{"Message":"\"x\"","Recipient":"\"r\""}}`)).text("Message"))
}

func TestAgyFeedPartialLastLine(t *testing.T) {
	line := userLine("two")
	path := transcriptWith(t, userLine("one")+line[:len(line)-1])
	res := readFeed(t, convAt(path), nil)
	assert.Equal(t, []shown{{"owner", "", "one"}}, shownIn(res.Entries))
	assert.EqualValues(t, len(userLine("one")), res.Offset)
	assert.Equal(t, res.Offset, readFeed(t, convAt(path), cursorOf(t, res)).Offset)
	require.NoError(t, os.WriteFile(path, []byte(userLine("one")+line), 0o600))
	assert.Equal(t, []shown{{"owner", "", "two"}}, shownIn(readFeed(t, convAt(path), cursorOf(t, res)).Entries))
}

func TestAgyFeedLongLineIsSkipped(t *testing.T) {
	long := userLine(strings.Repeat("x", sessionfeed.MaxLineBytes))
	path := transcriptWith(t, userLine("one")+long+userLine("two"))
	res := readFeed(t, convAt(path), nil)
	assert.Equal(t, []shown{
		{"owner", "", "one"},
		{"event", "A part of this chat is too long to show here", formatText},
		{"owner", "", "two"},
	}, shownIn(res.Entries))
	assert.Equal(t, 1, res.Skipped)
	assert.True(t, res.Partial)

	require.NoError(t, os.WriteFile(path, append(readFile(t, path), long...), 0o600))
	next := readFeed(t, convAt(path), cursorOf(t, res))
	assert.Empty(t, next.Entries, "said once")
	assert.True(t, next.Partial)
}

func TestAgyFeedStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := module{}.ReadConversation(ctx, convAt(feedFile(t, "chat.jsonl")), nil)
	assert.ErrorIs(t, err, context.Canceled)
}

// The reader opens the file read-only: a file and folder without write
// permission read the same, and nothing about them changes.
func TestFeed01_AgyReaderLeavesTranscriptUntouched(t *testing.T) {
	brain, path := brainWith(t)
	before := readFile(t, path)
	old := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(path, old, old))
	require.NoError(t, os.Chmod(path, 0o400))
	dir := filepath.Dir(path)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	c := convAt(path)
	res := readFeed(t, c, nil)
	require.NotEmpty(t, res.Entries)
	readFeed(t, c, cursorOf(t, res))
	_, err := module{}.ReadSubagent(context.Background(), c, markerPrefix+kidID)
	require.NoError(t, err)
	_, err = sessionfeed.LiveOf(c, false, time.Now())
	require.NoError(t, err)

	assert.Equal(t, before, readFile(t, path))
	st, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, st.ModTime().Equal(old))
	names, err := os.ReadDir(brain)
	require.NoError(t, err)
	assert.Len(t, names, 2, "no file is added")
}

// brainWith is agy's folder with a parent and its child, and the parent's
// transcript.
func brainWith(t *testing.T) (brain, parent string) {
	t.Helper()
	brain = filepath.Join(t.TempDir(), "brain")
	put := func(id, capture string) string {
		path := filepath.Join(brain, id, ".system_generated", "logs", "transcript_full.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, readFile(t, "testdata/l0/tui-1.6.4/transcript_"+capture+".golden.jsonl"), 0o600))
		return path
	}
	put(kidID, "subagent_child")
	return brain, put(parentID, "subagent_parent")
}

func TestAgyFeedSubagentChat(t *testing.T) {
	ctx := context.Background()
	brain, path := brainWith(t)
	c := convAt(path)
	res, err := module{}.ReadSubagent(ctx, c, markerPrefix+kidID)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, []shown{{"brief", "", "Reply with only the single word: pear"}, {"agent", "", "pear"}}, shownIn(res.Entries))

	other := convAt(filepath.Join(brain, rootID, ".system_generated", "logs", "transcript_full.jsonl"))
	other.AgentSessionID = rootID
	for name, ask := range map[string]struct {
		c  sessionfeed.Conversation
		id string
	}{
		"another parent's": {other, markerPrefix + kidID},
		"no prefix":        {c, kidID},
		"a path":           {c, markerPrefix + "../" + kidID},
		"no child of its":  {c, markerPrefix + parentID},
	} {
		res, err := module{}.ReadSubagent(ctx, ask.c, ask.id)
		require.NoError(t, err, name)
		assert.Nil(t, res, name)
	}

	// A link in the child's place is not followed.
	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.Rename(filepath.Join(brain, kidID), outside))
	require.NoError(t, os.Symlink(outside, filepath.Join(brain, kidID)))
	_, err = module{}.ReadSubagent(ctx, c, markerPrefix+kidID)
	assert.ErrorIs(t, err, errSubagent)
	require.NoError(t, os.Remove(filepath.Join(brain, kidID)))
	_, err = module{}.ReadSubagent(ctx, c, markerPrefix+kidID)
	assert.ErrorIs(t, err, errSubagent)
}

// Only the result of an invoke_subagent call makes a marker, and results that
// do not match the calls break nothing.
func TestAgyFeedSubagentNeedsItsCall(t *testing.T) {
	created := "Created At: x\nCompleted At: y\nCreated the following subagent:\n{\n  \"conversationId\":  \"" + kidID + "\"\n}\nThe subagent will"
	call := func(names ...string) string {
		var cs []string
		for _, n := range names {
			cs = append(cs, `{"name":"`+n+`","args":{"Role":"r","TypeName":"t"}}`)
		}
		return stepLine(stepModel, "", `,"tool_calls":[`+strings.Join(cs, ",")+`]`)
	}
	result := func(text string) string { return stepLine("GENERIC", text, "") }
	failed := strings.Replace(result("no such agent"), `"DONE"`, `"ERROR"`, 1)
	for name, c := range map[string]struct {
		text    string
		markers int
	}{
		"its call":       {call("invoke_subagent") + result(created), 1},
		"second of two":  {call("read_file", "invoke_subagent") + result("text") + result(created), 1},
		"another tool's": {call("read_file") + result(created), 0},
		"no call":        {result(created), 0},
		"more results":   {call("invoke_subagent") + result("failed") + result(created), 1},
		// A known limit: nothing tells this text from a late result of the first call.
		"failed, then a text":  {call("invoke_subagent", "read_file") + failed + result(created), 1},
		"failed, then its own": {call("invoke_subagent", "invoke_subagent") + failed + result(created), 1},
		"after a later call's": {call("invoke_subagent", "read_file") + result("text") + result(created), 1},
		"said twice":           {call("invoke_subagent") + result(created) + result(strings.Replace(created, kidID, rootID, 1)), 1},
		"an id that is none":   {call("invoke_subagent") + result(strings.Replace(created, kidID, "../x", 1)), 0},
	} {
		res := readFeed(t, convAt(transcriptWith(t, c.text+userLine("end"))), nil)
		n := 0
		for _, e := range res.Entries {
			if e.Kind == sessionfeed.KindSubagent {
				n++
			}
		}
		assert.Equal(t, c.markers, n, name)
		assert.Equal(t, "end", res.Entries[len(res.Entries)-1].Text, name)
	}
}

// A subagent the parent writes to works again; a restart of agy stops all.
func TestAgyFeedSubagentStatus(t *testing.T) {
	chat := strings.SplitAfter(string(readFile(t, "testdata/feed/chat.jsonl")), "\n")
	start, answer, restart := strings.Join(chat[5:7], ""), chat[8], chat[12]
	again := stepLine(stepModel, "", `,"tool_calls":[{"name":"send_message","args":{"Recipient":"`+kidID+`","Message":"go on"}}]`)
	for name, c := range map[string]struct {
		text string
		want string
	}{
		"started":  {start, sessionfeed.StatusRunning},
		"answered": {start + answer, sessionfeed.StatusFinished},
		"asked":    {start + answer + again, sessionfeed.StatusRunning},
		"restart":  {start + answer + again + restart, sessionfeed.StatusFinished},
	} {
		c1 := convAt(transcriptWith(t, c.text))
		es := readFeed(t, c1, nil).Entries
		require.NotEmpty(t, es, name)
		assert.Equal(t, c.want, es[0].Subagent.Status, name)
		live, err := sessionfeed.LiveOf(c1, false, time.Now())
		require.NoError(t, err, name)
		require.Len(t, live.Agents, 1, name)
		assert.Equal(t, c.want, live.Agents[0].Ref.Status, name)
		assert.Equal(t, "Bug finder", live.Agents[0].Ref.Description, name)
		assert.True(t, live.Agents[0].CanOpen, name)
	}
}

func TestAgyFeedLive(t *testing.T) {
	type now struct {
		active                bool
		current, latest, tool string
	}
	for name, c := range map[string]struct {
		path string
		want now
	}{
		"prompt":           {transcriptOf(t, "tool_run", 1), now{active: true}},
		"command runs":     {transcriptOf(t, "tool_run", 2), now{active: true, current: "Write made.txt and read notes.md", tool: "Bash"}},
		"command ended":    {transcriptOf(t, "tool_run", 3), now{active: true, latest: "Write made.txt and read notes.md"}},
		"answered":         {transcriptOf(t, "tool_run", 4), now{}},
		"interrupted":      {transcriptOf(t, "interrupted_tool", 0), now{}},
		"answer canceled":  {transcriptOf(t, "interrupted_answer", 2), now{}},
		"declined":         {transcriptOf(t, "declined_tool", 3), now{}},
		"denied by a hook": {transcriptOf(t, "denied_by_hook", 5), now{active: true, latest: "Run echo DENYME command"}},
		"compacted":        {transcriptOf(t, "compacted", 10), now{}},
		"compacted midway": {transcriptWith(t, answerWith("run_command", "read_file")+exited("0")+checkpointLine("x")),
			now{active: true, current: "Read", tool: "Read", latest: "Bash"}},
		"child answered":     {transcriptOf(t, "subagent_parent", 5), now{active: true}},
		"MCP tool":           {transcriptWith(t, stepLine(stepModel, "", `,"tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"wt","ToolName":"ping"}}]`)), now{active: true, current: "ping · wt", tool: "mcp__wt__ping"}},
		"first of two":       {transcriptOf(t, "parallel_declined", 2), now{active: true, current: "Read par1.txt", tool: "Bash"}},
		"read ended, run on": {transcriptWith(t, strings.Join(strings.SplitAfter(string(readFile(t, "testdata/feed/chat.jsonl")), "\n")[:3], "")), now{active: true, current: "Run the tests", tool: "Bash", latest: "parser.go"}},
	} {
		live, err := sessionfeed.LiveOf(convAt(c.path), false, time.Now())
		require.NoError(t, err, name)
		got := now{active: live.TurnActive}
		if live.Current != nil {
			got.current, got.tool = live.Current.Summary, live.Current.Tool
		}
		if live.Latest != nil {
			got.latest = live.Latest.Summary
			assert.False(t, live.Latest.CompletedAt.IsZero(), name)
		}
		assert.Equal(t, c.want, got, name)
	}
	live, err := sessionfeed.LiveOf(convAt(transcriptOf(t, "tool_run", 3)), false, time.Now())
	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, live.Latest.CompletedAt.Sub(time.Date(2026, 12, 27, 11, 21, 46, 0, time.UTC)))
}

func TestAgyConversations(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	r, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id) VALUES (?, ?, 'T', '/tmp/acme', ?)`, wb, string(ID), parentID)
	require.NoError(t, err)
	id, err := r.LastInsertId()
	require.NoError(t, err)
	e := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return home }}}}
	path := filepath.Join(home, "brain", parentID, ".system_generated", "logs", "transcript_full.jsonl")
	row := &db.TerminalSession{ID: id}
	row.AgentSessionID.String, row.AgentSessionID.Valid = parentID, true

	// Nothing written yet: the reader is asked, and says there is nothing.
	convs, err := adapter{}.Conversations(ctx, d, id, "", "", e)
	require.NoError(t, err)
	want := []sessionfeed.Conversation{{AgentSessionID: parentID, Path: path, Harness: ID}}
	assert.Equal(t, want, convs)
	model, err := adapter{}.SessionModel(ctx, d, row, e)
	require.NoError(t, err)
	assert.Empty(t, model)

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, readFile(t, "testdata/feed/chat.jsonl"), 0o600))
	model, err = adapter{}.SessionModel(ctx, d, row, e)
	require.NoError(t, err)
	assert.Equal(t, "gemini-helium-high", model)

	// An id that names no folder has no path.
	_, err = d.SwitchTerminalAgentSessionID(id, wb, "..")
	require.NoError(t, err)
	convs, err = adapter{}.Conversations(ctx, d, id, "", "", e)
	require.NoError(t, err)
	assert.Equal(t, want, convs)
	convs, err = adapter{}.AllConversations(ctx, d, id, "", "", e)
	require.NoError(t, err)
	assert.Len(t, convs, 2)
}

func TestAgyOwnerText(t *testing.T) {
	path := feedFile(t, "chat.jsonl")
	dir := filepath.Join(filepath.Dir(path), parentID)
	require.NoError(t, os.Mkdir(dir, 0o700))
	moved := filepath.Join(dir, "transcript_full.jsonl")
	require.NoError(t, os.Rename(path, moved))
	text := func(row sessionagent.Row) string {
		t.Helper()
		row.SessionID, row.TranscriptPath = parentID, moved
		s, err := adapter{}.Transcript(row).OwnerText(1000)
		require.NoError(t, err)
		return s
	}
	assert.Equal(t, "Ask a second agent.\n</USER_REQUEST>\nThat tag is part of my text.", text(sessionagent.Row{}), "not the brief, not Watchtower's line")

	require.NoError(t, os.WriteFile(moved, []byte(userLine("launch prompt")+userLine("typed")), 0o600))
	assert.Equal(t, "typed", text(sessionagent.Row{Briefed: true}))
	assert.Equal(t, "launch prompt\ntyped", text(sessionagent.Row{}))

	require.NoError(t, os.Remove(moved))
	_, err := adapter{}.Transcript(sessionagent.Row{SessionID: parentID, TranscriptPath: moved}).OwnerText(10)
	assert.ErrorIs(t, err, terminal.ErrNoTranscript)
}

// A main-thread read opens the parent's transcript only: a child named by a
// message alone is not looked up in its own file, which here cannot be opened.
func TestAgyFeedMainReadOpensNoChild(t *testing.T) {
	brain, path := brainWith(t)
	require.NoError(t, os.WriteFile(path, []byte(messageLine(kidID, "pear")), 0o600))
	child := filepath.Join(brain, kidID, ".system_generated", "logs", "transcript_full.jsonl")
	denyAccess(t, child)
	full := readFeed(t, convAt(path), nil)
	require.True(t, full.Partial, "the full read opens it")

	entries, err := sessionfeed.ReadMain(context.Background(), convAt(path))
	require.NoError(t, err)
	assert.Equal(t, []shown{{"event", "Message from another agent", "pear"}}, shownIn(entries))
}

// A main-thread read says that a part is missing: a transcript that cannot be
// opened is no agent with nothing to say.
func TestAgyFeedMainReadUnreadable(t *testing.T) {
	_, path := brainWith(t)
	require.NoError(t, os.RemoveAll(path))
	require.NoError(t, os.Mkdir(path, 0o700)) // there, and no file
	entries, err := sessionfeed.ReadMain(t.Context(), convAt(path))
	require.ErrorIs(t, err, sessionfeed.ErrPartial)
	require.Len(t, entries, 1)
	assert.Equal(t, sessionfeed.KindEvent, entries[0].Kind)
}
