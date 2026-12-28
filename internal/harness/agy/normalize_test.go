package agy

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
)

const (
	rootID   = "00000000-0000-0000-0000-000000000000"
	rootPath = "/Users/user/.gemini/antigravity-cli/brain/" + rootID + "/.system_generated/logs/transcript_full.jsonl"
	subID    = "SUBAGENT_ID"
)

// hookLines are the payloads of one capture of the terminal program, in the
// order they came.
func hookLines(t *testing.T, capture string) [][]byte {
	t.Helper()
	raw := bytes.TrimSpace(readFile(t, "testdata/l0/tui-1.6.4/hooks_"+capture+".golden.jsonl"))
	return bytes.Split(raw, []byte("\n"))
}

func normalized(t *testing.T, raw []byte) sessionagent.Event {
	t.Helper()
	ev, err := adapter{}.Normalize(raw)
	require.NoError(t, err)
	return ev
}

// edited is raw with fields replaced.
func edited(t *testing.T, raw []byte, fields map[string]any) []byte {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	for k, v := range fields {
		doc[k] = v
	}
	out, err := json.Marshal(doc)
	require.NoError(t, err)
	return out
}

// firstHook is the capture's first payload of an event.
func firstHook(t *testing.T, capture, event string) []byte {
	t.Helper()
	for _, l := range hookLines(t, capture) {
		var p struct {
			Event string `json:"hookEventName"`
		}
		require.NoError(t, json.Unmarshal(l, &p))
		if p.Event == event {
			return l
		}
	}
	t.Fatalf("%s has no %s", capture, event)
	return nil
}

type hookSays struct {
	event string
	moves bool
	tools db.ToolChange
}

func changeSaid(ev sessionagent.Event) hookSays {
	s := hookSays{event: ev.Event, moves: ev.MovesRow}
	if ev.Tools != nil {
		s.tools = *ev.Tools
	}
	return s
}

// Every event of a captured turn with a tool, in its order.
func TestAgyNormalize(t *testing.T) {
	closeOwn := db.ToolChange{Op: db.ToolCloseConversation, Conversation: rootID}
	want := []hookSays{
		{"SessionStart", true, closeOwn},
		{"UserPromptSubmit", true, closeOwn},
		{"PreToolUse", false, db.ToolChange{Op: db.ToolOpen, Conversation: rootID, Step: "2"}},
		{"PostToolUse", false, db.ToolChange{Op: db.ToolClose, Conversation: rootID, Step: "2"}},
		{"", false, closeOwn},
		{"PostToolUse", true, closeOwn},
		{"", false, closeOwn},
		{"Stop", false, db.ToolChange{Op: db.ToolCloseAll}},
	}
	lines := hookLines(t, "tool_run")
	require.GreaterOrEqual(t, len(lines), len(want))
	for i, w := range want {
		ev := normalized(t, lines[i])
		assert.Equal(t, w, changeSaid(ev), "hook %d", i)
		if w.event == "" {
			continue
		}
		assert.Equal(t, rootID, ev.SessionID, "hook %d", i)
		assert.Equal(t, rootPath, ev.TranscriptPath, "hook %d", i)
		assert.Equal(t, "/Users/user/project", ev.Cwd, "hook %d", i)
		assert.Empty(t, ev.AgentID, "hook %d", i)
	}
	assert.Equal(t, "startup", normalized(t, lines[0]).Source)
	tool := normalized(t, lines[2])
	assert.Equal(t, "run_command", tool.ToolName)
	assert.Contains(t, string(tool.ToolInput), "CommandLine")

	first := normalized(t, firstHook(t, "resumed_turn", "PreInvocation"))
	assert.Equal(t, hookSays{"UserPromptSubmit", true, closeOwn}, changeSaid(first), "after -r it is the run's first event")

	_, err := adapter{}.Normalize(nil)
	assert.ErrorIs(t, err, io.EOF)
	for _, bad := range []string{"not json", "[]", `"x"`, "null"} {
		_, err = adapter{}.Normalize([]byte(bad))
		assert.Error(t, err, bad)
	}
}

// How a Stop ends a turn.
func TestAgyNormalizeStop(t *testing.T) {
	stop := firstHook(t, "plain_turn", "Stop")
	continued := normalized(t, edited(t, stop, map[string]any{"continuationActive": true}))
	assert.Equal(t, "Stop", continued.Event)
	assert.True(t, continued.StopHookActive)
	assert.False(t, normalized(t, stop).StopHookActive)

	for name, fields := range map[string]map[string]any{
		"error":       {"error": "model call failed"},
		"termination": {"terminationReason": "ERROR"},
	} {
		ev := normalized(t, edited(t, stop, fields))
		require.Equal(t, "StopFailure", ev.Event, name)
		text, ok := ev.FailureText()
		assert.True(t, ok, name)
		assert.NotEmpty(t, text, name)
		assert.Equal(t, db.ToolCloseAll, ev.Tools.Op, name)
	}
	unknown := normalized(t, edited(t, stop, map[string]any{"terminationReason": "SOMETHING_NEW"}))
	assert.Equal(t, "Stop", unknown.Event, "an unknown reason with no error text is a turn that ended")
}

// agy goes on by itself when its subagent reports, so such a Stop is no idle.
func TestAgyStopNotFullyIdleStaysWorking(t *testing.T) {
	ev := normalized(t, firstHook(t, "subagent_turn", "Stop"))
	assert.Equal(t, hookSays{"PostToolUse", false, db.ToolChange{Op: db.ToolCloseConversation, Conversation: rootID}}, changeSaid(ev))
	assert.Empty(t, ev.ToolName)
}

// A failed Stop while a subagent works reads as the failure. No such Stop is
// captured; this pins what we chose.
func TestAgyFailedStopNotFullyIdleIsAFailure(t *testing.T) {
	stop := edited(t, firstHook(t, "subagent_turn", "Stop"), map[string]any{"error": "model call failed"})
	assert.Equal(t, "StopFailure", normalized(t, stop).Event)
}

func TestAgyNormalizeUnknownEvent(t *testing.T) {
	raw := edited(t, firstHook(t, "plain_turn", "Stop"), map[string]any{"hookEventName": "Later", "surprise": 1})
	ev := normalized(t, raw)
	assert.Empty(t, ev.Event)
	assert.Nil(t, ev.Tools)
	assert.False(t, ev.MovesRow)
	ev = normalized(t, []byte(`{}`))
	assert.Empty(t, ev.Event)
	assert.Nil(t, ev.Tools)
}

// A subagent's hook says nothing of the row but its own tool calls.
func TestAgyNormalizeSubagentKeepsTheRow(t *testing.T) {
	closeOwn := db.ToolChange{Op: db.ToolCloseConversation, Conversation: subID}
	want := []db.ToolChange{closeOwn, closeOwn,
		{Op: db.ToolOpen, Conversation: subID, Step: "2"}, {Op: db.ToolClose, Conversation: subID, Step: "2"}}
	var got []db.ToolChange
	for _, l := range hookLines(t, "subagent_turn") {
		if !bytes.Contains(l, []byte(`"conversationId": "`+subID)) {
			continue
		}
		ev := normalized(t, l)
		require.NotNil(t, ev.Tools)
		got = append(got, *ev.Tools)
		ev.Tools = nil
		assert.Equal(t, sessionagent.Event{}, ev)
	}
	require.GreaterOrEqual(t, len(got), len(want))
	assert.Equal(t, want, got[:len(want)])

	stop := edited(t, firstHook(t, "plain_turn", "Stop"), map[string]any{"conversationId": subID, "fullyIdle": true})
	ev := normalized(t, stop)
	assert.Empty(t, ev.Event)
	assert.Equal(t, &closeOwn, ev.Tools, "its fullyIdle is about itself, not the parent")
}

// A tool call without a step still holds: it closes with its conversation.
func TestAgyNormalizeCallWithoutStep(t *testing.T) {
	var doc map[string]any
	require.NoError(t, json.Unmarshal(firstHook(t, "tool_run", "PreToolUse"), &doc))
	delete(doc, "stepIdx")
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	assert.Equal(t, db.ToolOpen, normalized(t, raw).Tools.Op)
}

// The answer agy 1.6.4 was seen to go on after.
func TestAgyStopContinuation(t *testing.T) {
	assert.JSONEq(t, `{"decision":"continue","reason":"File \"it\"."}`, string(stopContinuation(`File "it".`)))
}
