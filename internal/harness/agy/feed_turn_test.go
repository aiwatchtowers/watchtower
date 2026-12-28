package agy

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// transcriptOf writes the first n lines of a captured transcript (all of them
// for 0) and returns its path.
func transcriptOf(t *testing.T, capture string, n int) string {
	t.Helper()
	lines := bytes.SplitAfter(readFile(t, "testdata/l0/tui-1.6.4/transcript_"+capture+".golden.jsonl"), []byte("\n"))
	if n > 0 {
		lines = lines[:n]
	}
	return transcriptWith(t, string(bytes.Join(lines, nil)))
}

func transcriptWith(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestAgyLastTurnInterrupted(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 123_000_000, time.UTC)
	for name, c := range map[string]struct {
		capture string
		lines   int
		aborted bool
	}{
		"answer":              {"interrupted_answer", 2, true},
		"tool":                {"interrupted_tool", 0, true},
		"declined":            {"declined_tool", 0, true},
		"later answer":        {"tool_run", 0, true},
		"new prompt after it": {"interrupted_answer", 3, false},
		"new turn after it":   {"interrupted_answer", 0, false},
		"plain":               {"denied_by_hook", 0, false},
	} {
		path := transcriptOf(t, c.capture, c.lines)
		require.NoError(t, os.Chtimes(path, at, at))
		turn, err := NewPuller().LastTurn(path)
		require.NoError(t, err, name)
		assert.Equal(t, c.aborted, turn.Aborted, name)
		assert.False(t, turn.Failed, name)
		assert.False(t, turn.TailUndecodable, name)
		ev, ok := NewPuller().Event(rootID, turn)
		assert.Equal(t, c.aborted, ok, name)
		if c.aborted {
			assert.True(t, turn.At.Equal(at), "%s: the file's modification time, not the step's whole seconds", name)
			assert.Equal(t, "Interrupt", ev.Event, name)
			assert.Equal(t, rootID, ev.SessionID, name)
		}
	}
}

// A failed step that is not the owner's refusal is no interrupt.
func TestAgyLastTurnUnknownErrorIsNoInterrupt(t *testing.T) {
	turn, err := NewPuller().LastTurn(transcriptOf(t, "denied_by_hook", 5))
	require.NoError(t, err)
	assert.Equal(t, sessionfeed.Turn{}, turn)
	turn, err = NewPuller().LastTurn(transcriptWith(t, `{"status":"ERROR","error":"the user refused"}`+"\n"))
	require.NoError(t, err)
	assert.Equal(t, sessionfeed.Turn{}, turn, "a changed wording leaves the row working")
}

func TestAgyLastTurnUnreadable(t *testing.T) {
	for name, c := range map[string]struct {
		text        string
		undecodable bool
	}{
		"empty":       {"", false},
		"no json":     {"{\"status\":\"DONE\"}\nnot json\n", true},
		"not a step":  {"[1]\n", true},
		"being added": {`{"status":"CANCELED"}` + "\n" + `{"status":"DO`, false},
		"unfinished":  {`{"status":"CANCELED"}`, false},
	} {
		turn, err := NewPuller().LastTurn(transcriptWith(t, c.text))
		require.NoError(t, err, name)
		assert.Equal(t, sessionfeed.Turn{TailUndecodable: c.undecodable}, turn, name)
	}

	missing := filepath.Join(t.TempDir(), "none.jsonl")
	locked := transcriptWith(t, "{}\n")
	require.NoError(t, os.Chmod(locked, 0))
	for path, issue := range map[string]string{
		missing: db.WatchIssueMissing, locked: db.WatchIssuePermission, t.TempDir(): db.WatchIssueUnreadable,
	} {
		_, err := NewPuller().LastTurn(path)
		var wi *sessionfeed.WatchIssueError
		require.True(t, errors.As(err, &wi), "%v", err)
		assert.Equal(t, issue, wi.Issue)
		assert.NotContains(t, err.Error(), path)
	}
}

// The last line can be longer than one read, and one longer than any step of
// ours is not decoded.
func TestAgyLastTurnLongLine(t *testing.T) {
	long := strings.Repeat("x", 3*turnWindowBytes)
	turn, err := NewPuller().LastTurn(transcriptWith(t, `{"status":"DONE"}`+"\n"+`{"status":"CANCELED","content":"`+long+`"}`+"\n"))
	require.NoError(t, err)
	assert.True(t, turn.Aborted)

	huge := strings.Repeat("x", sessionfeed.MaxLineBytes)
	turn, err = NewPuller().LastTurn(transcriptWith(t, `{"status":"CANCELED","content":"`+huge+`"}`+"\n"))
	require.NoError(t, err)
	assert.Equal(t, sessionfeed.Turn{TailUndecodable: true}, turn)
}

func TestAgyLocateTranscript(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "brain", rootID, ".system_generated", "logs", "transcript_full.jsonl")
	_, ok := NewPuller().Locate(home, rootID, "")
	assert.False(t, ok)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	got, ok := NewPuller().Locate(home, rootID, "/gone/brain/"+rootID+"/transcript_full.jsonl")
	assert.True(t, ok)
	assert.Equal(t, path, got)
	got, ok = NewPuller().Locate("", rootID, path)
	assert.True(t, ok)
	assert.Equal(t, path, got)
	_, ok = NewPuller().Locate("", subID, path)
	assert.False(t, ok, "another conversation's file")
	for _, id := range []string{"", ".", "..", "../" + rootID, "a/b"} {
		_, ok = NewPuller().Locate(home, id, "")
		assert.False(t, ok, id)
	}

	t.Setenv("HOME", home)
	assert.Equal(t, filepath.Join(home, ".gemini", "antigravity-cli"), NewPuller().HomeOf(nil))
	assert.Equal(t, "/other/.gemini/antigravity-cli", NewPuller().HomeOf([]string{"HOME=/first", "HOME=/other"}))
	_, failed := NewPuller().ApprovalFailure("", "", "", "")
	assert.False(t, failed)
}

// The Stop payload has no text, so the turn's last words are the transcript's
// last step, and only a finished message of the model is that.
func TestAgyLastMessage(t *testing.T) {
	const reply = `{"type":"PLANNER_RESPONSE","status":"DONE","content":"Which one?"}` + "\n"
	for name, c := range map[string]struct{ path, want string }{
		"captured":              {transcriptOf(t, "tool_run", 6), "Got your message. The previous command has already finished, and nothing is currently running\u2014let me know what you'd like to do next."},
		"ours":                  {transcriptWith(t, reply), "Which one?"},
		"interrupted":           {transcriptOf(t, "interrupted_answer", 2), ""},
		"the owner's prompt":    {transcriptWith(t, reply+`{"type":"USER_INPUT","status":"DONE","content":"hi"}`+"\n"), ""},
		"with a tool call":      {transcriptWith(t, `{"type":"PLANNER_RESPONSE","status":"DONE","content":"I'll look.","tool_calls":[{}]}`+"\n"), ""},
		"line still written":    {transcriptWith(t, reply+`{"type":"PLANNER_RESP`), ""},
		"line that is no JSON":  {transcriptWith(t, reply+"oops\n"), ""},
		"no transcript written": {filepath.Join(t.TempDir(), "none.jsonl"), ""},
	} {
		got, err := lastMessage(c.path)
		require.NoError(t, err, name)
		assert.Equal(t, c.want, got, name)
	}
	_, err := lastMessage(t.TempDir())
	assert.Error(t, err, "a transcript that cannot be read is reported")
}
