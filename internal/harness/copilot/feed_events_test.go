package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

var update = flag.Bool("update", false, "rewrite testdata/feed/feed.golden.json")

// sessionFixture is a synthetic events.jsonl in capture 1.0.125's shapes:
// a brief, an answer, a denied tool call, a tool-only message, a question
// and an aborted turn.
func sessionFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "feed", "session.jsonl"))
	require.NoError(t, err)
	return b
}

func parseAll(t *testing.T, b []byte) (*sessionfeed.Result, ParseStats) {
	t.Helper()
	res, stats, err := parseEvents(bytes.NewReader(b), 0, "c")
	require.NoError(t, err)
	return res, stats
}

// TestCopilotFeedGolden: the fixture reads into the brief, the agent's text
// and the owner's question, in order, with their line times; the tool-only
// message, tool and permission lines and the abort add no entry.
func TestCopilotFeedGolden(t *testing.T) {
	b := sessionFixture(t)
	res, stats := parseAll(t, b)
	assert.Equal(t, int64(len(b)), res.Offset)
	assert.Zero(t, res.Skipped)
	assert.Empty(t, res.Unknown)
	assert.Equal(t, ParseStats{Version: "1.0.125"}, stats)

	got, err := json.MarshalIndent(res.Entries, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	golden := filepath.Join("testdata", "feed", "feed.golden.json")
	if *update {
		require.NoError(t, os.WriteFile(golden, got, 0o600))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))

	kinds := make([]sessionfeed.Kind, 0, len(res.Entries))
	for _, e := range res.Entries {
		kinds = append(kinds, e.Kind)
	}
	assert.Equal(t, []sessionfeed.Kind{sessionfeed.KindBrief, sessionfeed.KindAgent, sessionfeed.KindOwner}, kinds)
}

// TestCopilotFeedPartialLine: a line Copilot is still writing is not read
// and the cursor stops before it; the next read from that cursor, once the
// line is whole, reads it.
func TestCopilotFeedPartialLine(t *testing.T) {
	b := sessionFixture(t)
	lines := bytes.SplitAfter(b, []byte{'\n'})
	head := bytes.Join(lines[:4], nil) // through the turn start
	answer := lines[4]                 // the assistant.message
	partial := append(append([]byte{}, head...), answer[:len(answer)/2]...)

	res, _ := parseAll(t, partial)
	assert.Equal(t, int64(len(head)), res.Offset)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, sessionfeed.KindBrief, res.Entries[0].Kind)

	whole := append(append([]byte{}, head...), answer...)
	next, _, err := parseEvents(bytes.NewReader(whole[res.Offset:]), res.Offset, "c")
	require.NoError(t, err)
	assert.Equal(t, int64(len(whole)), next.Offset)
	require.Len(t, next.Entries, 1)
	assert.Equal(t, "example answer", next.Entries[0].Text)
}

// TestCopilotFeedResumeOffset: a read from a stored cursor (a restart of
// the feed) returns only what follows it, and the two reads together equal
// one read of the whole file.
func TestCopilotFeedResumeOffset(t *testing.T) {
	b := sessionFixture(t)
	whole, _ := parseAll(t, b)
	q := bytes.Index(b, []byte(`"example question"`))
	require.Positive(t, q)
	cut := int64(bytes.LastIndexByte(b[:q], '\n') + 1)
	first, _, err := parseEvents(bytes.NewReader(b[:cut]), 0, "c")
	require.NoError(t, err)
	require.Equal(t, cut, first.Offset)
	rest, _, err := parseEvents(bytes.NewReader(b[cut:]), first.Offset, "c")
	require.NoError(t, err)
	assert.Equal(t, whole.Offset, rest.Offset)
	assert.Equal(t, whole.Entries, append(first.Entries, rest.Entries...))
	require.Len(t, rest.Entries, 1)
	assert.Equal(t, "example question", rest.Entries[0].Text)
}

// TestCopilotFeedUnknownEventSkipped: an event type the reader does not know
// and a line that is no JSON are counted and passed over; the entries stay.
func TestCopilotFeedUnknownEventSkipped(t *testing.T) {
	b := sessionFixture(t)
	want, _ := parseAll(t, b)
	extra := []byte(`{"type":"x.future_event","data":{},"id":"00000000-0000-4000-8000-000000000099","timestamp":"2026-01-01T00:00:01.000Z"}` + "\n" + "{not json\n")
	i := bytes.IndexByte(b, '\n') + 1
	in := append(append(append([]byte{}, b[:i]...), extra...), b[i:]...)

	res, stats := parseAll(t, in)
	assert.Equal(t, want.Entries, res.Entries)
	assert.Equal(t, map[string]int{"x.future_event": 1, "<invalid>": 1}, res.Unknown)
	assert.Equal(t, 2, stats.Unknown)
	assert.Equal(t, int64(len(in)), res.Offset)

	// Types of Copilot's own event schema that capture 1.0.125 did not
	// record are known, not counted.
	schema := []byte(`{"type":"session.resume","data":{},"id":"00000000-0000-4000-8000-000000000097","timestamp":"2026-01-01T00:00:01.000Z"}` + "\n" +
		`{"type":"subagent.started","data":{},"id":"00000000-0000-4000-8000-000000000096","timestamp":"2026-01-01T00:00:01.000Z"}` + "\n" +
		`{"type":"session.compaction_complete","data":{},"id":"00000000-0000-4000-8000-000000000095","timestamp":"2026-01-01T00:00:01.000Z"}` + "\n")
	res, stats = parseAll(t, append(append([]byte{}, b...), schema...))
	assert.Empty(t, res.Unknown)
	assert.Zero(t, stats.Unknown)
}

// TestCopilotFeedNewerVersionKeepsKnownItems: a transcript in another
// events format (session.start version 2, a renamed text field, a new event
// type) still shows what the reader knows, counts what it cannot read and
// carries one notice naming the format, once.
func TestCopilotFeedNewerVersionKeepsKnownItems(t *testing.T) {
	b := sessionFixture(t)
	newer := bytes.Replace(b, []byte(`"version": 1`), []byte(`"version": 2`), 1)
	newer = bytes.Replace(newer, []byte(`"copilotVersion": "1.0.125"`), []byte(`"copilotVersion": "9.0.0"`), 1)
	newer = bytes.Replace(newer, []byte(`"content": "example answer"`), []byte(`"text": "example answer"`), 1)
	newer = append(newer, []byte(`{"type":"x.newer_event","data":{},"id":"00000000-0000-4000-8000-000000000098","timestamp":"2026-01-01T00:00:20.000Z"}`+"\n")...)
	require.NotEqual(t, b, newer)

	res, stats := parseAll(t, newer)
	assert.Equal(t, "9.0.0", stats.Version)
	assert.Equal(t, 2, stats.Unknown)
	assert.Equal(t, map[string]int{"assistant.message": 1, "x.newer_event": 1}, res.Unknown)

	var notices []sessionfeed.Entry
	var texts []string
	for _, e := range res.Entries {
		if e.EventType == eventUnsupportedFormat {
			notices = append(notices, e)
			continue
		}
		texts = append(texts, e.Text)
	}
	require.Len(t, notices, 1)
	assert.Equal(t, sessionfeed.KindEvent, notices[0].Kind)
	assert.Equal(t, "00000000-0000-4000-8000-000000000001", notices[0].ID)
	assert.Contains(t, notices[0].Text, "Copilot CLI 9.0.0")
	assert.Contains(t, notices[0].Text, "format 2")
	assert.Equal(t, []string{"Watchtower workbench #1 example brief", "example question"}, texts)

	// A version that is no number is another format too.
	for _, v := range []string{`"version": "1", `, `"version": {}, `} {
		odd := bytes.Replace(b, []byte(`"version": 1, `), []byte(v), 1)
		require.NotEqual(t, b, odd)
		res, _ = parseAll(t, odd)
		require.NotEmpty(t, res.Entries)
		assert.Equal(t, eventUnsupportedFormat, res.Entries[0].EventType, v)
		assert.Contains(t, res.Entries[0].Text, "a format it does not number")
	}

	// No version at all is another format too.
	none := bytes.Replace(b, []byte(`"version": 1, `), nil, 1)
	require.NotEqual(t, b, none)
	res, _ = parseAll(t, none)
	require.NotEmpty(t, res.Entries)
	assert.Equal(t, eventUnsupportedFormat, res.Entries[0].EventType)
	assert.Contains(t, res.Entries[0].Text, "an unnamed format")
}

// TestCopilotFeedMissingFile: a transcript that does not exist (the session
// has not written it yet, or Copilot removed it) is an empty feed, not an
// error; the turn reader names it missing.
func TestCopilotFeedMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "00000000-0000-4000-8000-000000000100", eventsFile)
	f, err := sessionfeed.Build([]sessionfeed.Conversation{{AgentSessionID: "A", Path: p, Harness: ID}}, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, f.Entries)

	_, err = LastTurn(p)
	var issue *sessionfeed.WatchIssueError
	require.True(t, errors.As(err, &issue), "err = %v", err)
	assert.Equal(t, db.WatchIssueMissing, issue.Issue)
}

// TestFeed01_CopilotReaderLeavesTranscriptUntouched: reading the feed and
// the turn end changes neither the transcript's bytes nor its mtime and
// creates nothing beside it (Copilot is the file's only writer).
func TestFeed01_CopilotReaderLeavesTranscriptUntouched(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, eventsFile)
	b := sessionFixture(t)
	require.NoError(t, os.WriteFile(p, b, 0o600))
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, os.Chtimes(p, old, old))
	before, err := os.Stat(p)
	require.NoError(t, err)

	f, err := sessionfeed.Build([]sessionfeed.Conversation{{AgentSessionID: "A", Path: p, Harness: ID}}, nil, nil)
	require.NoError(t, err)
	require.Len(t, f.Entries, 3)
	_, err = LastTurn(p)
	require.NoError(t, err)

	after, err := os.Stat(p)
	require.NoError(t, err)
	assert.True(t, before.ModTime().Equal(after.ModTime()), "mtime changed")
	got, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, b, got, "bytes changed")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "reader must create no sibling files")
}

// TestCopilotLastTurn: the turn reader's decision — an abort after the last
// user.message / assistant.turn_start ends the turn as aborted at the
// abort's time (the lines Copilot writes after it, turn_end included, do
// not undo it); a new turn clears it; a half-written last line is not read.
func TestCopilotLastTurn(t *testing.T) {
	turnFromTail := func(b []byte) sessionfeed.Turn {
		t.Helper()
		turn, err := lastTurn(bytes.NewReader(b), int64(len(b)), turnWindowBytes)
		require.NoError(t, err)
		return turn
	}
	b := sessionFixture(t)
	abortAt := time.Date(2026, 1, 1, 0, 0, 15, 0, time.UTC)
	turn := turnFromTail(b)
	assert.Equal(t, sessionfeed.Turn{Aborted: true, At: abortAt}, turn)

	again := append(append([]byte{}, b...), []byte(`{"type":"user.message","data":{"content":"example"},"id":"00000000-0000-4000-8000-000000000020","timestamp":"2026-01-01T00:00:20.000Z"}`+"\n")...)
	assert.Equal(t, sessionfeed.Turn{}, turnFromTail(again))

	// The new turn still being written: the abort stands, the line is not read.
	partial := append(append([]byte{}, b...), []byte(`{"type":"user.message","data":{"con`)...)
	assert.Equal(t, sessionfeed.Turn{Aborted: true, At: abortAt}, turnFromTail(partial))

	// A complete last line that is no JSON is flagged.
	bad := append(append([]byte{}, b...), []byte("{oops\n")...)
	assert.True(t, turnFromTail(bad).TailUndecodable)
	assert.True(t, turnFromTail(bad).Aborted)

	assert.Equal(t, sessionfeed.Turn{}, turnFromTail(nil))
	assert.Equal(t, sessionfeed.Turn{}, turnFromTail([]byte(`{"type":"abort"`)), "no complete line")
}

// TestCopilotLastTurnPastWindow: a closing record longer than the read
// window after the abort does not hide it — LastTurn reads earlier windows
// until it meets the abort — and a line cut by a window boundary is read
// whole, at every window size.
func TestCopilotLastTurnPastWindow(t *testing.T) {
	abortAt := time.Date(2026, 1, 1, 0, 0, 15, 0, time.UTC)
	b := sessionFixture(t)
	big := `{"type":"session.usage_checkpoint","data":{"pad":"` + strings.Repeat("x", turnWindowBytes+1024) +
		`"},"id":"00000000-0000-4000-8000-000000000030","timestamp":"2026-01-01T00:00:30.000Z"}` + "\n"
	long := append(append([]byte{}, b...), big...)
	p := filepath.Join(t.TempDir(), eventsFile)
	require.NoError(t, os.WriteFile(p, long, 0o600))
	turn, err := LastTurn(p)
	require.NoError(t, err)
	assert.Equal(t, sessionfeed.Turn{Aborted: true, At: abortAt}, turn)

	// The abort line itself cut by every boundary of a small window.
	for window := int64(1); window <= 300; window++ {
		turn, err := lastTurn(bytes.NewReader(b), int64(len(b)), window)
		require.NoError(t, err)
		require.Equal(t, sessionfeed.Turn{Aborted: true, At: abortAt}, turn, "window %d", window)
	}
}

// TestCopilotPuller: the pull reader turns only an aborted turn into the
// Interrupt the hooks would have sent, finds the transcript under the
// launch's COPILOT_HOME and never corroborates a failed approval.
func TestCopilotPuller(t *testing.T) {
	p := NewPuller()
	ev, ok := p.Event("sid", sessionfeed.Turn{Aborted: true, At: time.Unix(1, 0)})
	assert.True(t, ok)
	assert.Equal(t, sessionagent.Event{Event: "Interrupt", SessionID: "sid"}, ev)
	_, ok = p.Event("sid", sessionfeed.Turn{Failed: true, At: time.Unix(1, 0)})
	assert.False(t, ok)
	_, ok = p.ApprovalFailure("", "", "", "")
	assert.False(t, ok)

	home := t.TempDir()
	assert.Equal(t, home, p.HomeOf([]string{"COPILOT_HOME=/elsewhere", "COPILOT_HOME=" + home}))
	assert.True(t, strings.HasSuffix(p.HomeOf([]string{"COPILOT_HOME=relative"}), ".copilot"))

	id := "00000000-0000-4000-8000-000000000100"
	dir := filepath.Join(home, "session-state", id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, eventsFile), sessionFixture(t), 0o600))
	path, ok := p.Locate(home, id, "")
	require.True(t, ok)
	turn, err := p.LastTurn(path)
	require.NoError(t, err)
	assert.True(t, turn.Aborted)
}

// TestCopilotLastTurnOversizedLastRecord: a last record longer than the
// line limit is skipped undecoded, at every window size: the transcript is
// not undecodable, and the abort before it is still read.
func TestCopilotLastTurnOversizedLastRecord(t *testing.T) {
	b := sessionFixture(t)
	limit := 0
	for _, l := range bytes.Split(b, []byte{'\n'}) {
		limit = max(limit, len(l))
	}
	orig := maxTurnLine
	maxTurnLine = limit + 1 // the longest fixture line and its newline
	t.Cleanup(func() { maxTurnLine = orig })

	big := `{"type":"session.usage_checkpoint","data":{"pad":"` + strings.Repeat("x", limit) +
		`"},"id":"00000000-0000-4000-8000-000000000030","timestamp":"2026-01-01T00:00:30.000Z"}` + "\n"
	in := append(append([]byte{}, b...), big...)
	want := sessionfeed.Turn{Aborted: true, At: time.Date(2026, 1, 1, 0, 0, 15, 0, time.UTC)}
	for _, window := range []int64{1, 7, 64, 300, int64(limit), int64(limit) + 1, 4 << 10, turnWindowBytes} {
		turn, err := lastTurn(bytes.NewReader(in), int64(len(in)), window)
		require.NoError(t, err)
		require.Equal(t, want, turn, "window %d", window)
	}
	// The oversized record half written after it: still not read.
	partial := append(append([]byte{}, in...), big[:len(big)/2]...)
	turn, err := lastTurn(bytes.NewReader(partial), int64(len(partial)), 64)
	require.NoError(t, err)
	assert.Equal(t, want, turn)
}

// TestCopilotLastTurnLineLimitCountsNewline: the limit counts the line's
// newline, as agentfiles.NextLine (parseEvents) does: a malformed last line
// one byte under it is read (undecodable), one at it is skipped.
func TestCopilotLastTurnLineLimitCountsNewline(t *testing.T) {
	orig := maxTurnLine
	maxTurnLine = 64
	t.Cleanup(func() { maxTurnLine = orig })
	for _, tc := range []struct {
		n          int
		undecoding bool
	}{{63, true}, {64, false}} {
		in := []byte(`{"type":"user.message"}` + "\n" + strings.Repeat("x", tc.n) + "\n")
		for _, window := range []int64{1, 7, 64, 256} {
			turn, err := lastTurn(bytes.NewReader(in), int64(len(in)), window)
			require.NoError(t, err)
			assert.Equal(t, tc.undecoding, turn.TailUndecodable, "len %d window %d", tc.n, window)
		}
	}
}

// TestCopilotLocateEvents: the stored path wins when it is the session's
// events.jsonl; else the file under home's session-state; never a path out
// of it, nor an id that is no session id.
func TestCopilotLocateEvents(t *testing.T) {
	home := t.TempDir()
	id := "00000000-0000-4000-8000-000000000100"
	dir := filepath.Join(home, "session-state", id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	p := filepath.Join(dir, eventsFile)
	require.NoError(t, os.WriteFile(p, []byte("{}\n"), 0o600))
	resolved, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)

	got, ok := LocateEvents(home, id, "")
	assert.True(t, ok)
	assert.Equal(t, resolved, got)
	got, ok = LocateEvents("", id, p)
	assert.True(t, ok)
	assert.Equal(t, resolved, got)
	_, ok = LocateEvents("", "00000000-0000-4000-8000-000000000101", p)
	assert.False(t, ok, "a stored path of another session")
	_, ok = LocateEvents(home, "00000000-0000-4000-8000-000000000101", "")
	assert.False(t, ok)
	_, ok = LocateEvents(home, "../etc", "")
	assert.False(t, ok)

	// A session folder that links out of session-state is refused.
	outside := t.TempDir()
	other := "00000000-0000-4000-8000-000000000102"
	require.NoError(t, os.MkdirAll(filepath.Join(outside, other), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(outside, other, eventsFile), []byte("{}\n"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(outside, other), filepath.Join(home, "session-state", other)))
	_, ok = LocateEvents(home, other, "")
	assert.False(t, ok)

	// A session folder that links to another session's folder is not this
	// session's, found under home or as the stored path.
	alias := "00000000-0000-4000-8000-000000000103"
	link := filepath.Join(home, "session-state", alias)
	require.NoError(t, os.Symlink(dir, link))
	_, ok = LocateEvents(home, alias, "")
	assert.False(t, ok)
	_, ok = LocateEvents("", alias, filepath.Join(link, eventsFile))
	assert.False(t, ok)
}

// TestCopilotTranscriptDir: the feed facet's root is the Copilot home (as
// Codex's), empty when no home is known; the session feed, handed that
// root, finds a session's events.jsonl without a stored path.
func TestCopilotTranscriptDir(t *testing.T) {
	home := t.TempDir()
	env := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return home }}}}
	assert.Equal(t, home, Module{}.TranscriptDir(env))
	noHome := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return "" }}}}
	assert.Empty(t, Module{}.TranscriptDir(noHome))

	sid := "00000000-0000-4000-8000-000000000100"
	dir := filepath.Join(home, "session-state", sid)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, eventsFile), sessionFixture(t), 0o600))
	d := db.OpenTestDB(t)
	// A codex row: copilot becomes a terminal-session kind with Task C2;
	// the lookup goes by the harness passed, not the row's kind.
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('codex', 's', ?, ?)`, t.TempDir(), sid)
	require.NoError(t, err)
	row, err := res.LastInsertId()
	require.NoError(t, err)
	convs, err := sessionfeed.SessionConversations(context.Background(), d, row, ID, "", "", Module{}.TranscriptDir(env))
	require.NoError(t, err)
	require.Len(t, convs, 1)
	want, err := filepath.EvalSymlinks(filepath.Join(dir, eventsFile))
	require.NoError(t, err)
	assert.Equal(t, want, convs[0].Path)
	f, err := sessionfeed.Build(convs, nil, nil)
	require.NoError(t, err)
	assert.Len(t, f.Entries, 3)
}

// TestCopilotFeedFallbackID: a line without an envelope id gets an id from
// its conversation and its offset, the same on every read.
func TestCopilotFeedFallbackID(t *testing.T) {
	b := sessionFixture(t)
	lines := bytes.SplitAfter(b, []byte{'\n'})
	at := int64(len(bytes.Join(lines[:4], nil)))
	noID := bytes.Replace(lines[4], []byte(`"id": "00000000-0000-4000-8000-000000000005", `), nil, 1)
	require.NotEqual(t, lines[4], noID)
	in := append(append(bytes.Join(lines[:4], nil), noID...), bytes.Join(lines[5:], nil)...)
	res, _ := parseAll(t, in)
	require.Len(t, res.Entries, 3)
	assert.Equal(t, "c@"+strconv.FormatInt(at, 10), res.Entries[1].ID)
	again, _ := parseAll(t, in)
	assert.Equal(t, res.Entries, again.Entries)
}

// TestCopilotFeedReadsCapture: the C0 capture (CAPTURE.md row 0.1) reads
// with every line known, no format notice, and the prompt and the agent's
// text as entries.
func TestCopilotFeedReadsCapture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "capture-1.0.125", "events", "acp-session.jsonl"))
	require.NoError(t, err)
	res, stats := parseAll(t, b)
	assert.Empty(t, res.Unknown)
	assert.Zero(t, res.Skipped)
	assert.Equal(t, "1.0.125", stats.Version)
	kinds := map[sessionfeed.Kind]int{}
	for _, e := range res.Entries {
		assert.NotEqual(t, eventUnsupportedFormat, e.EventType)
		kinds[e.Kind]++
	}
	assert.Positive(t, kinds[sessionfeed.KindOwner])
	assert.Positive(t, kinds[sessionfeed.KindAgent])
}

// TestCopilotAdapterConversations: the session adapter's conversations are
// the feed reader's — a copilot row's events.jsonl under the Copilot home,
// so the session feed, the work chat and the phone feed read it; a session
// whose file is gone is dropped by Conversations and kept with an empty
// path by AllConversations.
func TestCopilotAdapterConversations(t *testing.T) {
	home := t.TempDir()
	env := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return home }}}}
	sid := "00000000-0000-4000-8000-000000000101"
	dir := filepath.Join(home, "session-state", sid)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, eventsFile), sessionFixture(t), 0o600))
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('copilot', 's', ?, ?)`, t.TempDir(), sid)
	require.NoError(t, err)
	row, err := res.LastInsertId()
	require.NoError(t, err)

	convs, err := adapter{}.Conversations(context.Background(), d, row, "", "", env)
	require.NoError(t, err)
	require.Len(t, convs, 1)
	want, err := filepath.EvalSymlinks(filepath.Join(dir, eventsFile))
	require.NoError(t, err)
	assert.Equal(t, want, convs[0].Path)
	f, err := sessionfeed.Build(convs, nil, nil)
	require.NoError(t, err)
	assert.Len(t, f.Entries, 3)

	require.NoError(t, os.Remove(filepath.Join(dir, eventsFile)))
	convs, err = adapter{}.Conversations(context.Background(), d, row, "", "", env)
	require.NoError(t, err)
	assert.Empty(t, convs)
	all, err := adapter{}.AllConversations(context.Background(), d, row, "", "", env)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Empty(t, all[0].Path)
}
