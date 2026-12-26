package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionagent"
	"watchtower/internal/terminal"
)

// ownerLog writes lines as the plugin's log of a row and returns its Row.
func ownerLog(t *testing.T, lines ...string) (sessionagent.Row, string) {
	t.Helper()
	row := sessionagent.Row{SessionID: feedConv, Dir: filepath.Join(t.TempDir(), "sessions", "7")}
	require.NoError(t, os.MkdirAll(filepath.Join(row.Dir, bareName), 0o700))
	path := filepath.Join(row.Dir, bareName, logName)
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600))
	return row, path
}

func titleText(t *testing.T, row sessionagent.Row) string {
	t.Helper()
	text, err := adapter{}.Transcript(row).OwnerText(400)
	require.NoError(t, err)
	return text
}

func typedIn(conv string, seq int64, id, text string) string {
	return strings.Replace(typed(seq, id, text), fmt.Sprintf("%q:%q", "aggregateID", feedConv), fmt.Sprintf("%q:%q", "aggregateID", conv), 1)
}

// The AI title is made of what the owner typed and of nothing else the log
// holds.
func TestOpenCodeOwnerTextIsOnlyTheOwners(t *testing.T) {
	sent := ev(17, inboxEnqueued, `{"inboxID":"msg_17","item":{"type":"user","payload":{"text":"File an ask."}}}`)
	synthetic := ev(18, inboxEnqueued, `{"inboxID":"msg_18","item":{"type":"synthetic","payload":{"text":"The folder changed.","files":[],"agents":[]}}}`)
	attached := ev(19, inboxEnqueued, `{"inboxID":"msg_19","item":{"type":"user","payload":{"text":"Look at the log.","files":[{"name":"SECRET.txt","content":"file body"}],"agents":[]}}}`)
	newer := evOf(feedConv, 20, 99, inboxEnqueued, `{"inboxID":"msg_20","item":{"type":"user","payload":{"text":"newer format","files":[],"agents":[]}}}`)
	row, _ := ownerLog(t,
		typed(16, "msg_16", "Fix the login redirect."),
		sent, synthetic, attached, newer,
		typed(21, "msg_21", "[Message from #12 “Docs” · acme — another agent of this workbench, not the owner]\nThe page is done."),
		typed(28, "msg_28", "Ask #5 answered (question: answered) — read it."),
		typed(29, "msg_29", "From a Watchtower code question: why is this slow?"),
		typed(22, "msg_22", "<system-reminder>be brief</system-reminder>"),
		typedIn("ses_0009", 16, "msg_23", "A subagent's brief."),
		said(24, "msg_24", "An answer."),
		ev(25, "session.tool.called", `{"id":"call_1","name":"shell","input":{"command":"make build"}}`),
		ev(26, "session.tool.success", `{"id":"call_1","content":[{"type":"text","text":"shell output"}],"metadata":{}}`),
		typed(16, "msg_16", "Fix the login redirect."), // logged again
		typed(27, "msg_27", "Then add a test."),
	)
	assert.Equal(t, "Fix the login redirect.\nLook at the log.\nThen add a test.", titleText(t, row))
}

// Watchtower pastes a line at the cursor, beside the owner's unsent draft: a
// prompt that holds one is left out whole.
func TestOpenCodeOwnerTextLeavesOutALineBesideADraft(t *testing.T) {
	for _, text := range []string{
		"my draft [Message from #12 “Docs” · acme — another agent of this workbench, not the owner]\nThe page is done.",
		"my draft Ask #5 answered (question: answered) — read it.",
		"my draft From a Watchtower code question: why is this slow?",
	} {
		row, _ := ownerLog(t, typed(16, "msg_1", text), typed(17, "msg_2", "Then add a test."))
		assert.Equal(t, "Then add a test.", titleText(t, row), text)
	}
}

// The launch prompt is logged as a typed one. In a row another session or an
// automation started it is not the owner's; only that first prompt is left out.
func TestOpenCodeOwnerTextLeavesOutTheBriefOfAStartedRow(t *testing.T) {
	synthetic := ev(15, inboxEnqueued, `{"inboxID":"msg_0","item":{"type":"synthetic","payload":{"text":"The folder changed.","files":[],"agents":[]}}}`)
	for _, brief := range []string{"Write the docs page.", "Ask #5 answered (question: answered) — go on."} {
		row, _ := ownerLog(t, synthetic, typed(16, "msg_1", brief), typed(16, "msg_1", brief), typed(17, "msg_2", "Add a table."))
		row.Briefed = true
		assert.Equal(t, "Add a table.", titleText(t, row))
	}
	row, _ := ownerLog(t, typed(16, "msg_1", "Write the docs page."))
	row.Briefed = true
	assert.Empty(t, titleText(t, row), "a brief alone names nothing")
	row.Briefed = false
	assert.Equal(t, "Write the docs page.", titleText(t, row), "the owner's own launch prompt counts")
}

// A first prompt the terminal host typed (terminal_sessions.held_prompt) is in
// the log as one from the launch argument is, so it is read as the brief too.
func TestOpenCodeOwnerText_HeldPrompt(t *testing.T) {
	var items []string
	for line := range strings.Lines(captured(t, "../l1live/D-typed-prompt.jsonl")) {
		var l struct {
			Data struct {
				Type string
				Data json.RawMessage
			}
		}
		require.NoError(t, json.Unmarshal([]byte(line), &l))
		if l.Data.Type == inboxEnqueued {
			items = append(items, string(l.Data.Data))
		}
	}
	require.GreaterOrEqual(t, len(items), 2, "a typed one, then one from the argument")
	for i, item := range items[:2] {
		var data map[string]any
		require.NoError(t, json.Unmarshal([]byte(item), &data))
		delete(data, "sessionID")
		raw, err := json.Marshal(data)
		require.NoError(t, err)
		row, _ := ownerLog(t, ev(16, inboxEnqueued, string(raw)), typed(17, "msg_2", "Add a table."))
		assert.Equal(t, "acme first task SCRIPT=go\nAdd a table.", titleText(t, row), i)
		row.Briefed = true
		assert.Equal(t, "Add a table.", titleText(t, row), i)
	}
}

// What the feed shows of the recorded logs as the owner's is what the title
// reads: the plugin's re-prompt in the second one is not.
func TestOpenCodeOwnerTextOfTheRecordedLogs(t *testing.T) {
	row, _ := ownerLog(t, recorded(t, "L0-2-plugin-events.jsonl")...)
	assert.Equal(t, "Use your shell tool to run ls in this folder, then tell me the file names.", titleText(t, row))
	row, _ = ownerLog(t, recorded(t, "L0-13-idle-prompt.jsonl")...)
	assert.Equal(t, "Say the single word hi.", titleText(t, row))
}

// The log holds every conversation of the row; the title is of the current.
func TestOpenCodeOwnerTextIsTheCurrentConversations(t *testing.T) {
	row, _ := ownerLog(t, typed(16, "msg_1", "The first chat."), typedIn("ses_0009", 16, "msg_2", "The second chat."))
	assert.Equal(t, "The first chat.", titleText(t, row))
	row.SessionID = "ses_0009"
	assert.Equal(t, "The second chat.", titleText(t, row))
	row.SessionID = "ses_0010"
	assert.Empty(t, titleText(t, row))
}

// The host closed while the plugin wrote a line: the half is skipped, and the
// next read, when the line is whole, has it.
func TestOpenCodeOwnerTextSkipsAHalfWrittenLine(t *testing.T) {
	whole := typed(16, "msg_1", "Fix the login redirect.")
	row, path := ownerLog(t, whole[:len(whole)/2])
	assert.Empty(t, titleText(t, row))
	require.NoError(t, os.WriteFile(path, []byte(whole), 0o600))
	assert.Equal(t, "Fix the login redirect.", titleText(t, row))
}

// A log the plugin stopped at its limit, or damaged in between, still has the
// words before it.
func TestOpenCodeOwnerTextOfATruncatedLog(t *testing.T) {
	row, _ := ownerLog(t, typed(16, "msg_1", "Fix the login redirect."), "\x00\x00 not json\n", `{"truncated":true}`+"\n")
	assert.Equal(t, "Fix the login redirect.", titleText(t, row))
}

func TestOpenCodeOwnerTextIsCapped(t *testing.T) {
	row, _ := ownerLog(t, typed(16, "msg_1", strings.Repeat("ж", 50)))
	text, err := adapter{}.Transcript(row).OwnerText(10)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("ж", 10), text)
}

// No log to read is "no title yet", never an error the poll would count.
func TestOpenCodeOwnerTextWithoutALog(t *testing.T) {
	line := typed(16, "msg_1", "Fix the login redirect.")
	for name, spoil := range map[string]func(t *testing.T, row *sessionagent.Row, path string){
		"no row folder": func(_ *testing.T, row *sessionagent.Row, _ string) { row.Dir = "" },
		"no log":        func(t *testing.T, _ *sessionagent.Row, path string) { require.NoError(t, os.Remove(path)) },
		"a folder in its place": func(t *testing.T, _ *sessionagent.Row, path string) {
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.Mkdir(path, 0o700))
		},
		"a link in its place": func(t *testing.T, _ *sessionagent.Row, path string) {
			require.NoError(t, os.Rename(path, path+".real"))
			require.NoError(t, os.Symlink(path+".real", path))
		},
		"a link for its folder": func(t *testing.T, row *sessionagent.Row, path string) {
			dir := filepath.Dir(path)
			require.NoError(t, os.Rename(dir, dir+".real"))
			require.NoError(t, os.Symlink(dir+".real", dir))
		},
		"over the limit": func(t *testing.T, _ *sessionagent.Row, path string) {
			require.NoError(t, os.Truncate(path, maxLog+1)) // sparse
		},
		"unreadable": func(t *testing.T, _ *sessionagent.Row, path string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads any file")
			}
			require.NoError(t, os.Chmod(path, 0))
		},
	} {
		t.Run(name, func(t *testing.T) {
			row, path := ownerLog(t, line)
			spoil(t, &row, path)
			text, err := adapter{}.Transcript(row).OwnerText(400)
			require.ErrorIs(t, err, terminal.ErrNoTranscript)
			assert.Empty(t, text)
		})
	}
}
