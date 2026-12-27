package copilot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

const liveSession = "00000000-0000-4000-8000-000000000200"

func liveEvent(kind, data string) string {
	return `{"type":"` + kind + `","timestamp":"2026-01-02T03:04:05Z","data":` + data + "}\n"
}

func writeLive(t *testing.T, text string) (home, path string) {
	t.Helper()
	home = t.TempDir()
	path = filepath.Join(home, "session-state", liveSession, eventsFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return home, path
}

// The live line follows the turn; a line still being written, a broken one
// and an unknown one say nothing.
func TestCopilotLiveLine(t *testing.T) {
	prompt := liveEvent("user.message", `{"content":"go"}`)
	start := liveEvent("tool.execution_start", `{"toolCallId":"t1","toolName":"bash","arguments":{"command":"ls\npwd"}}`)
	done := liveEvent("tool.execution_complete", `{"toolCallId":"t1","success":true}`)
	end := liveEvent("assistant.turn_end", `{"turnId":"0"}`)
	for name, c := range map[string]struct {
		text            string
		active, current bool
		latest          bool
	}{
		"prompt":       {prompt, true, false, false},
		"open tool":    {prompt + start, true, true, false},
		"tool done":    {prompt + start + done, true, false, true},
		"partial line": {prompt + start + strings.TrimSuffix(done, "}\n"), true, true, false},
		"broken line":  {prompt + start + "{oops\n" + liveEvent("new.kind", `{}`), true, true, false},
		"turn end":     {prompt + start + done + end, false, false, false},
		"next step":    {prompt + end + liveEvent("assistant.turn_start", `{}`), true, false, false},
		"abort":        {prompt + start + liveEvent("abort", `{"reason":"user"}`), false, false, false},
	} {
		_, path := writeLive(t, c.text)
		live, err := sessionfeed.LiveOf(sessionfeed.Conversation{AgentSessionID: liveSession, Path: path, Harness: ID}, true, time.Now())
		require.NoError(t, err, name)
		assert.Equal(t, c.active, live.TurnActive, name)
		assert.Equal(t, c.latest, live.Latest != nil, name)
		if assert.Equal(t, c.current, live.Current != nil, name) && c.current {
			assert.Equal(t, "ls", live.Current.Summary, name)
		}
	}
}

func TestCopilotOwnerText(t *testing.T) {
	home, path := writeLive(t, liveEvent("user.message", `{"content":"first prompt"}`)+
		liveEvent("assistant.message", `{"content":"the answer"}`)+"{oops\n"+
		liveEvent("user.message", `{"content":"second prompt"}`))
	row := sessionagent.Row{Home: home, SessionID: liveSession, TranscriptPath: path}
	got, err := copilotTranscript{row}.OwnerText(1000)
	require.NoError(t, err)
	assert.Contains(t, got, "first prompt")
	assert.Contains(t, got, "second prompt")
	assert.NotContains(t, got, "the answer")

	short, err := copilotTranscript{row}.OwnerText(12)
	require.NoError(t, err)
	assert.Less(t, len(short), len(got))

	require.NoError(t, os.Remove(path))
	_, err = copilotTranscript{row}.OwnerText(1000)
	assert.ErrorIs(t, err, terminal.ErrNoTranscript)
}

// A compressed file is not a Copilot transcript.
func TestCopilotCompressedTranscriptNotRead(t *testing.T) {
	home, path := writeLive(t, "\x28\xb5\x2f\xfdrest")
	_, ok := LocateEvents(home, liveSession, path)
	assert.False(t, ok)
}
