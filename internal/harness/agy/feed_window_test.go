package agy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionfeed"
)

const createdKid = "Created At: x\nCompleted At: y\nCreated the following subagent:\n{\n  \"conversationId\":  \"" + kidID + "\"\n}\nThe subagent will"

func resultLine(text string) string { return stepLine(stepResult, text, "") }

// callsLine is an answer that runs a command and starts a subagent.
func callsLine() string {
	return stepLine(stepModel, "", `,"tool_calls":[{"name":"run_command","args":{"CommandLine":"ls"}},{"name":"invoke_subagent","args":{"Role":"Bug finder","TypeName":"research"}}]`)
}

func messageLine(sender, text string) string {
	return stepLine(stepSystem, "x\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=t sender="+sender+" priority=P content="+text+"\n</SYSTEM_MESSAGE>", "")
}

// A result that is missing, unreadable or out of order costs no subagent.
func TestAgyFeedSubagentOfUnevenResults(t *testing.T) {
	array := `{"step_index":1,"type":"GENERIC","status":"DONE","content":[{"text":"x"}]}` + "\n"
	for name, results := range map[string][]string{
		"over the limit": {resultLine(strings.Repeat("x", sessionfeed.MaxLineBytes)), resultLine(createdKid)},
		"array content":  {array, resultLine(createdKid)},
		"no JSON":        {"not json\n", resultLine(createdKid)},
		"missing":        {resultLine(createdKid)},
		"reordered":      {resultLine(createdKid), resultLine("files")},
	} {
		lines := append([]string{userLine("go"), callsLine()}, results...)
		_, path := brainWith(t)
		require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600))
		marker := shown{"subagent", "", kidID + " research Bug finder running"}
		assert.Contains(t, shownIn(readFeed(t, convAt(path), nil).Entries), marker, name)
		for n := 1; n < len(lines); n++ {
			require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines[:n], "")), 0o600))
			first := readFeed(t, convAt(path), nil)
			require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600))
			want := marker
			if name == "over the limit" && n == 3 {
				want.Text = kidID + "   running" // the long line fills the look-back: its call is not seen
			}
			assert.Contains(t, shownIn(upsert(first, readFeed(t, convAt(path), cursorOf(t, first)))), want, "%s, split %d", name, n)
		}
		if live := lastLive(t, strings.Join(lines, "")); assert.Len(t, live, 1, name) {
			assert.Equal(t, "Bug finder", live[0].Ref.Description, name)
		}
	}
}

// lastLive is what LiveLines says of the subagents, over all lines: LiveOf's
// window does not hold a line over the limit.
func lastLive(t *testing.T, text string) []sessionfeed.LiveAgent {
	t.Helper()
	next := module{}.LiveLines(convAt(""))
	var out []sessionfeed.LiveAgent
	for line := range strings.Lines(text) {
		if len(line) > sessionfeed.MaxLineBytes {
			continue
		}
		e, err := next([]byte(strings.TrimSuffix(line, "\n")))
		require.NoError(t, err)
		out = append(out, e.Agents...)
	}
	return out
}

// readerAt is a transcript that counts what is read of it, and may fail
// before an offset or change once its end was read.
type readerAt struct {
	text, later []byte
	n           int64
	failBefore  int64
}

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	if off < r.failBefore {
		return 0, errors.New("disk")
	}
	n, err := bytes.NewReader(r.text).ReadAt(p, off)
	r.n += int64(n)
	if r.later != nil && off+int64(n) >= int64(len(r.text)) {
		r.text = r.later
	}
	return n, err //nolint:wrapcheck // a test reader
}

func readAt(t *testing.T, c sessionfeed.Conversation, f io.ReaderAt, size int, after *sessionfeed.Result) *sessionfeed.Result {
	t.Helper()
	var p position
	if after != nil {
		p = positionOf(cursorOf(t, after))
	}
	res, err := readChat(context.Background(), c, f, int64(size), p)
	require.NoError(t, err)
	return res
}

// filler is more transcript than a look-back takes.
func filler() string {
	return strings.Repeat(stepLine(stepModel, strings.Repeat("y", 1<<20), ""), lookback>>20+2)
}

// What a line refers back to is searched in the last lookback bytes only.
func TestAgyFeedLookBackIsBounded(t *testing.T) {
	c := convAt("")
	head := callsLine() + resultLine("files") + resultLine(createdKid) + filler()
	for name, added := range map[string]string{
		"a stranger's message": messageLine(rootID, "hi"),
		"the child's answer":   messageLine(kidID, "pear"),
		"a restart":            messageLine("system", stoppedNotice),
		"a created child":      resultLine(createdKid),
	} {
		before := readAt(t, c, strings.NewReader(head), len(head), nil)
		text := head + strings.Repeat(added, 3)
		f := &readerAt{text: []byte(text)}
		after := readAt(t, c, f, len(text), before)
		assert.EqualValues(t, len(text), after.Offset, name)
		assert.LessOrEqual(t, f.n, int64(lookback+len(text)-len(head)+tailBytes), name)
	}
}

// A child started before the look-back is known by its own transcript.
func TestAgyFeedChildBeforeTheLookBack(t *testing.T) {
	again := stepLine(stepModel, "", `,"tool_calls":[{"name":"send_message","args":{"Recipient":"`+kidID+`","Message":"go on"}}]`)
	started := callsLine() + resultLine("files") + resultLine(createdKid) + filler()
	for name, c := range map[string]struct {
		head, added string
		stranger    bool
		want        []shown
	}{
		"answers": {started, messageLine(kidID, "pear"), false, []shown{
			{"subagent", "", kidID + "   finished"}, {"event", "Agent answered", "pear"}}},
		"asked again":          {started, again, false, []shown{{"subagent", "", kidID + "   running"}}},
		"its call is too far":  {callsLine() + longResults(), resultLine(createdKid), false, []shown{{"subagent", "", kidID + "   running"}}},
		"another's child":      {started, messageLine(kidID, "pear"), true, []shown{{"event", "Message from another agent", "pear"}}},
		"another's child told": {longResults(), resultLine(createdKid), true, []shown{}},
	} {
		brain, path := brainWith(t)
		conv := convAt(path)
		if c.stranger {
			kid := filepath.Join(logsIn(brain, kidID), fullTranscript)
			require.NoError(t, os.WriteFile(kid, bytes.ReplaceAll(readFile(t, kid), []byte(parentID), []byte(rootID)), 0o600))
		}
		require.NoError(t, os.WriteFile(path, []byte(c.head), 0o600))
		before := readFeed(t, conv, nil)
		require.NoError(t, os.WriteFile(path, []byte(c.head+c.added), 0o600))
		after := readFeed(t, conv, cursorOf(t, before))
		assert.Equal(t, c.want, shownIn(after.Entries), name)
		for _, e := range after.Entries {
			assert.Equal(t, 2026, e.At.Year(), name)
		}
	}
}

// After an answer that cannot be read, its subagent's own transcript tells whose
// it is. It takes no earlier call's description, and one that has answered does
// not run again.
func TestAgyFeedChildOfAnUnreadableAnswer(t *testing.T) {
	unread := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":[1],"tool_calls":[{"name":"invoke_subagent","args":{"Role":"B"}}]}` + "\n"
	running := shown{"subagent", "", kidID + "   running"}
	for name, c := range map[string]struct {
		head     string
		stranger bool
		want     []shown
	}{
		"no call before":       {userLine("one") + unread, false, []shown{running}},
		"a call before":        {userLine("one") + answerWith("A") + unread, false, []shown{running}},
		"another's child":      {userLine("one") + unread, true, nil},
		"a child that answers": {callsLine() + resultLine("files") + resultLine(createdKid) + messageLine(kidID, "pear") + unread, false, []shown{{"subagent", "", kidID + " research Bug finder finished"}}},
	} {
		brain, path := brainWith(t)
		if c.stranger {
			kid := filepath.Join(logsIn(brain, kidID), fullTranscript)
			require.NoError(t, os.WriteFile(kid, bytes.ReplaceAll(readFile(t, kid), []byte(parentID), []byte(rootID)), 0o600))
		}
		markers := func(es []sessionfeed.Entry) (out []shown) {
			for _, e := range shownIn(es) {
				if e.Kind == "subagent" {
					out = append(out, e)
				}
			}
			return out
		}
		require.NoError(t, os.WriteFile(path, []byte(c.head), 0o600))
		first := readFeed(t, convAt(path), nil)
		require.NoError(t, os.WriteFile(path, []byte(c.head+resultLine(createdKid)), 0o600))
		assert.Equal(t, c.want, markers(readFeed(t, convAt(path), nil).Entries), name)
		assert.Equal(t, c.want, markers(upsert(first, readFeed(t, convAt(path), cursorOf(t, first)))), "%s, in two reads", name)
	}
}

// longResults are results without an answer, longer than a look-back.
func longResults() string {
	return strings.Repeat(resultLine(strings.Repeat("y", 1<<20)), lookback>>20+2)
}

// A look-back that fails leaves the caller where it is: the next read has all.
func TestAgyFeedLookBackFails(t *testing.T) {
	c := convAt("")
	pad := stepLine(stepModel, strings.Repeat("y", 3*tailBytes), "")
	head := callsLine() + resultLine("files") + resultLine(createdKid) + pad
	before := readAt(t, c, strings.NewReader(head), len(head), nil)
	text := head + messageLine(kidID, "pear")
	bad := readAt(t, c, &readerAt{text: []byte(text), failBefore: int64(len(head) - tailBytes)}, len(text), before)
	assert.Equal(t, []shown{{"event", "Couldn't read Antigravity's transcript", problemText}}, shownIn(bad.Entries))
	assert.Equal(t, before.Offset, bad.Offset)
	assert.True(t, bad.Partial)
	good := readAt(t, c, strings.NewReader(text), len(text), bad)
	assert.Contains(t, shownIn(good.Entries), shown{"event", `Agent "Bug finder" answered`, "pear"})
}

// The mark is of the bytes that were read, not of what the file has after.
func TestAgyFeedMarkIsOfWhatWasRead(t *testing.T) {
	c := convAt("")
	one, two := userLine("one"), strings.Repeat(userLine("two"), 40)
	was, now := one+two, one+strings.ReplaceAll(two, "two", "2nd")
	for name, start := range map[string]*sessionfeed.Result{
		"from the start": nil,
		"from a cursor":  readAt(t, c, strings.NewReader(one), len(one), nil),
	} {
		first := readAt(t, c, &readerAt{text: []byte(was), later: []byte(now)}, len(was), start)
		require.Equal(t, "two", first.Entries[len(first.Entries)-1].Text, name)
		next := readAt(t, c, strings.NewReader(now), len(now), first)
		require.True(t, next.Replaced, name)
		assert.Equal(t, "2nd", next.Entries[len(next.Entries)-1].Text, name)
	}
}

// The owner's refusal of one of the calls ends the turn, whatever its
// siblings' results say and in either order.
func TestAgyDeclinedSiblingEndsTheTurn(t *testing.T) {
	declined := `{"step_index":2,"type":"GENERIC","status":"ERROR","error":"user denied permission to run command","content":"x"}` + "\n"
	canceled := `{"step_index":2,"type":"GENERIC","status":"CANCELED","content":"x"}` + "\n"
	start, done := userLine("go")+callsLine(), resultLine("files")
	for name, c := range map[string]struct {
		text   string
		active bool
	}{
		"declined last":          {start + done + declined, false},
		"declined first":         {start + declined + done, false},
		"canceled first":         {start + canceled + done, false},
		"declined first of many": {start + declined + done + done + done, false},
		"then an answer":         {start + declined + done + callsLine(), true},
		"then a call's result":   {start + declined + done + callsLine() + done, true},
		"then a prompt":          {start + declined + done + userLine("next"), true},
		"then a message":         {start + declined + done + messageLine(kidID, "pear"), true},
		"none declined":          {start + done + done, true},
	} {
		path := transcriptWith(t, c.text)
		live, err := sessionfeed.LiveOf(convAt(path), false, time.Now())
		require.NoError(t, err, name)
		assert.Equal(t, c.active, live.TurnActive, name)
		if !c.active {
			assert.Nil(t, live.Current, name)
		}
		turn, err := lastTurn(path)
		require.NoError(t, err, name)
		assert.Equal(t, !c.active, turn.Aborted, name)
	}
	// A sibling that cannot be read does not count.
	turn, err := lastTurn(transcriptWith(t, start+declined+"not json\n"+done))
	require.NoError(t, err)
	assert.False(t, turn.Aborted)
}

// answerWith is an answer with the calls cs: a tool's name, or a subagent's role.
func answerWith(cs ...string) string {
	var out []string
	for _, c := range cs {
		if c == "run_command" || c == "read_file" {
			out = append(out, `{"name":"`+c+`","args":{}}`)
			continue
		}
		out = append(out, `{"name":"invoke_subagent","args":{"Role":"`+c+`"}}`)
	}
	return stepLine(stepModel, "", `,"tool_calls":[`+strings.Join(out, ",")+`]`)
}

// endedAs is a tool's result of that status.
func endedAs(status string) string {
	return strings.Replace(resultLine("x"), `"DONE"`, `"`+status+`"`, 1)
}

// Results that come in another order than the calls cost no subagent, in the
// chat and on the live line.
func TestAgyFeedLateSubagentResults(t *testing.T) {
	kid, other := resultLine(createdKid), resultLine(strings.Replace(createdKid, kidID, rootID, 1))
	array := `{"step_index":1,"type":"GENERIC","status":"DONE","content":[{"text":"x"}]}` + "\n"
	for name, c := range map[string]struct {
		text string
		want map[string]string // subagent -> role
	}{
		"ERROR first":              {answerWith("A", "run_command") + endedAs("ERROR") + kid, map[string]string{kidID: "A"}},
		"CANCELED first":           {answerWith("A", "run_command") + endedAs("CANCELED") + kid, map[string]string{kidID: "A"}},
		"DONE first":               {answerWith("A", "run_command") + endedAs("DONE") + kid, map[string]string{kidID: "A"}},
		"two, ERROR first":         {answerWith("A", "B", "run_command") + endedAs("ERROR") + kid + other, map[string]string{kidID: "B", rootID: "A"}},
		"first one's body unknown": {answerWith("A", "B", "read_file") + array + kid + endedAs("DONE"), map[string]string{kidID: "B"}},
	} {
		chat, live := map[string]string{}, map[string]string{}
		for _, e := range readFeed(t, convAt(transcriptWith(t, c.text)), nil).Entries {
			if e.Subagent != nil {
				chat[e.Subagent.AgentID] = e.Subagent.Description
			}
		}
		for _, a := range lastLive(t, c.text) {
			live[a.Ref.AgentID] = a.Ref.Description
		}
		assert.Equal(t, c.want, chat, name)
		assert.Equal(t, c.want, live, name)
	}
}

// lostLines are lines between an answer's calls and their results that are no
// step we can read. One without a type may have been a result.
var lostLines = map[string]struct {
	line string
	lost bool
}{
	"no JSON":        {"not json\n", true},
	"no type":        {`{"step_index":1}` + "\n", true},
	"too long":       {resultLine(strings.Repeat("x", sessionfeed.MaxLineBytes)), true},
	"a type to come": {stepLine("NEW_STEP", "x", ""), false},
	"a compaction":   {checkpointLine("x"), false},
	"an odd prompt":  {`{"type":"USER_INPUT","status":"DONE","content":[1]}` + "\n", false},
	"an empty line":  {"\n", false},
}

// After a line that may have been a result the chat does not say which of two
// calls started a subagent. After any other line it does.
func TestAgyFeedLostLineBeforeResults(t *testing.T) {
	for name, c := range lostLines {
		for _, two := range []bool{false, true} {
			head := answerWith("A") + c.line
			want := "A"
			if two {
				head = answerWith("A", "B") + c.line
				if c.lost {
					want = ""
				}
			}
			text := head + resultLine(createdKid)
			marker := shown{"subagent", "", kidID + "  " + want + " running"}
			path := transcriptWith(t, text)
			assert.Contains(t, shownIn(readFeed(t, convAt(path), nil).Entries), marker, "%s, two: %v", name, two)
			if name == "too long" {
				continue // fills the look-back, and the live window
			}
			if live := lastLive(t, text); assert.Len(t, live, 1, name) {
				assert.Equal(t, want, live[0].Ref.Description, "live: %s, two: %v", name, two)
			}
			require.NoError(t, os.WriteFile(path, []byte(head), 0o600))
			first := readFeed(t, convAt(path), nil)
			require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
			assert.Contains(t, shownIn(upsert(first, readFeed(t, convAt(path), cursorOf(t, first)))), marker, "%s, two: %v, in two reads", name, two)
		}
	}
}

// A result a subagent's creation comes after was another call's: no command
// stays in the live line when every call has its result.
func TestAgyLiveLateSubagentResults(t *testing.T) {
	kid, other := resultLine(createdKid), resultLine(strings.Replace(createdKid, kidID, rootID, 1))
	for name, text := range map[string]string{
		"DONE first":                     answerWith("A", "run_command") + endedAs("DONE") + kid,
		"ERROR first":                    answerWith("A", "run_command") + endedAs("ERROR") + kid,
		"CANCELED first":                 answerWith("A", "run_command") + endedAs("CANCELED") + kid,
		"in call order":                  answerWith("A", "run_command") + kid + endedAs("DONE"),
		"two, the command first":         answerWith("A", "B", "run_command") + endedAs("DONE") + kid + other,
		"two, the command in the middle": answerWith("A", "B", "run_command") + kid + endedAs("DONE") + other,
		"two, in call order":             answerWith("A", "B", "run_command") + kid + other + endedAs("DONE"),
	} {
		live, err := sessionfeed.LiveOf(convAt(transcriptWith(t, text)), false, time.Now())
		require.NoError(t, err, name)
		require.NotNil(t, live, name)
		assert.Empty(t, live.Current, name)
	}
	live, err := sessionfeed.LiveOf(convAt(transcriptWith(t, answerWith("A", "run_command")+kid)), false, time.Now())
	require.NoError(t, err)
	require.NotNil(t, live)
	assert.NotEmpty(t, live.Current, "the command still runs")
}

// denyAccess takes all access to path away until the test ends; the test is
// skipped where that denies nothing (root).
func denyAccess(t *testing.T, path string) {
	t.Helper()
	st, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0))
	t.Cleanup(func() { _ = os.Chmod(path, st.Mode().Perm()) })
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		t.Skip("access cannot be denied here")
	}
}

// A subagent's transcript that is there but cannot be read is said once and
// proves nothing; the chat goes on. A missing one or a link is no failure.
func TestAgyFeedChildCannotBeRead(t *testing.T) {
	assert.NotContains(t, lostAgentText, "again", "nothing reads that transcript again")
	problem := shown{"event", "Couldn't read Antigravity's transcript", lostAgentText}
	stranger := shown{"event", "Message from another agent", "pear"}
	one, two := shown{"owner", "", "one"}, shown{"owner", "", "two"}
	for name, c := range map[string]struct {
		breaks func(t *testing.T, kid string) error
		failed bool
	}{
		"file without access":   {func(t *testing.T, k string) error { denyAccess(t, k); return nil }, true},
		"folder without access": {func(t *testing.T, k string) error { denyAccess(t, filepath.Dir(k)); return nil }, true},
		"missing":               {func(_ *testing.T, k string) error { return os.Remove(k) }, false},
		"a link": {func(_ *testing.T, k string) error {
			return errors.Join(os.Rename(k, k+".old"), os.Symlink(k+".old", k))
		}, false},
		"a link to itself": {func(_ *testing.T, k string) error { return errors.Join(os.Remove(k), os.Symlink(k, k)) }, false},
		"a folder":         {func(_ *testing.T, k string) error { return errors.Join(os.Remove(k), os.Mkdir(k, 0o700)) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			brain, path := brainWith(t)
			conv, kid := convAt(path), filepath.Join(logsIn(brain, kidID), fullTranscript)
			put := func(text string) int64 {
				require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
				return int64(len(text))
			}
			text := userLine("one")
			put(text)
			before := readFeed(t, conv, nil)
			text += messageLine(kidID, "pear") + userLine("two")
			size := put(text)
			require.NoError(t, c.breaks(t, kid))

			want := []shown{stranger, two}
			if c.failed {
				want = []shown{problem, stranger, two}
			}
			after := readFeed(t, conv, cursorOf(t, before))
			assert.Equal(t, want, shownIn(after.Entries))
			assert.Equal(t, size, after.Offset)
			assert.Equal(t, c.failed, after.Partial)
			whole := readFeed(t, conv, nil)
			assert.Equal(t, append([]shown{one}, want...), shownIn(whole.Entries))
			assert.Equal(t, size, whole.Offset)

			// Said once, and a read that asks no subagent does not take it back.
			text += userLine("two")
			put(text)
			next := readFeed(t, conv, cursorOf(t, after))
			assert.Equal(t, []shown{two}, shownIn(next.Entries))
			text += messageLine(kidID, "pear")
			put(text)
			again := readFeed(t, conv, cursorOf(t, next))
			assert.Equal(t, []shown{stranger}, shownIn(again.Entries))
			assert.Equal(t, c.failed, again.Partial)

			// The chat's own failure is another one: its end says nothing of the subagent.
			require.NoError(t, os.Rename(path, path+".away"))
			gone := readFeed(t, conv, cursorOf(t, again))
			require.Len(t, gone.Entries, 1)
			require.NoError(t, os.Rename(path+".away", path))
			back := readFeed(t, conv, cursorOf(t, gone))
			require.Len(t, back.Entries, 1)
			assert.Equal(t, gone.Entries[0].ID, back.Entries[0].ID)
			if c.failed {
				assert.NotEqual(t, after.Entries[0].ID, back.Entries[0].ID)
			}
		})
	}
}

// An old subagent that cannot be read is no matter of a message from another.
func TestAgyFeedUnreadableChildInTheLookBack(t *testing.T) {
	brain, path := brainWith(t)
	conv := convAt(path)
	old := filepath.Join(logsIn(brain, rootID), fullTranscript)
	require.NoError(t, os.MkdirAll(filepath.Dir(old), 0o700))
	require.NoError(t, os.WriteFile(old, []byte(messageLine(parentID, "go")), 0o600))
	text := userLine("one") + messageLine(rootID, "old")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	before := readFeed(t, conv, nil)
	denyAccess(t, old)
	text += messageLine(kidID, "pear")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	after := readFeed(t, conv, cursorOf(t, before))
	assert.Equal(t, []shown{{"subagent", "", kidID + "   finished"}, {"event", "Agent answered", "pear"}}, shownIn(after.Entries))
	assert.EqualValues(t, len(text), after.Offset)
	assert.False(t, after.Partial)
}

func TestAgyFeedChildFirstLine(t *testing.T) {
	kid := messageLine(parentID, "go")
	for name, c := range map[string]struct {
		f    *readerAt
		mine bool
		err  bool
	}{
		"mine":           {&readerAt{text: []byte(kid)}, true, false},
		"another's":      {&readerAt{text: []byte(messageLine(rootID, "go"))}, false, false},
		"half written":   {&readerAt{text: []byte(kid[:len(kid)-1])}, false, false},
		"a disk failure": {&readerAt{text: []byte(kid), failBefore: 1}, false, true},
	} {
		_, mine, err := firstFrom(c.f, int64(len(c.f.text)), parentID)
		assert.Equal(t, c.mine, mine, name)
		assert.Equal(t, c.err, err != nil, name)
	}
}
