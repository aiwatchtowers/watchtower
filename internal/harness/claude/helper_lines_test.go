package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat/helperline"
)

func TestStreamHelperLine(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		ok   bool
		want helperline.Line
	}{
		"the chat's own message": {raw: `{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"hi"}]}}`},
		"another system line":    {raw: `{"type":"system","subtype":"init"}`},
		"started": {
			raw: `{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"t1","task_type":"local_agent","subagent_type":"Explore","description":"look","prompt":"find it","is_backgrounded":true}`,
			ok:  true, want: helperline.Line{Kind: helperline.Started, Call: "t1", AgentID: "a1", IsAgent: true, Type: "Explore", Description: "look", Task: "find it", Background: true},
		},
		"a command's start": {
			raw: `{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"t2","task_type":"local_bash"}`,
			ok:  true, want: helperline.Line{Kind: helperline.Started, Call: "t2", AgentID: "b1"},
		},
		"completed": {
			raw: `{"type":"system","subtype":"task_notification","task_id":"a1","tool_use_id":"t1","status":"completed","summary":"done","output_file":"/x"}`,
			ok:  true, want: helperline.Line{Kind: helperline.Ended, Call: "t1", AgentID: "a1", Status: helperline.Completed, Report: "done"},
		},
		"killed": {
			raw: `{"type":"system","subtype":"task_notification","task_id":"a1","status":"killed"}`,
			ok:  true, want: helperline.Line{Kind: helperline.Ended, AgentID: "a1", Status: helperline.Stopped},
		},
		"an unknown end is a failure": {
			raw: `{"type":"system","subtype":"task_notification","task_id":"a1","status":"exploded"}`,
			ok:  true, want: helperline.Line{Kind: helperline.Ended, AgentID: "a1", Status: helperline.Failed},
		},
		"another notice of a task":                        {raw: `{"type":"system","subtype":"task_progress","task_id":"a1"}`, ok: true},
		"an unknown type with a parent is not the chat's": {raw: `{"type":"new_kind","parent_tool_use_id":"t1"}`, ok: true},
		"said": {
			raw: `{"type":"assistant","uuid":"u1","parent_tool_use_id":"t1","agent_id":"a1","task_description":"look","message":{"content":[{"type":"thinking"},{"type":"text","text":"hi"},{"type":"tool_use","id":"s1","name":"Read","input":{"a":1}}]}}`,
			ok:  true, want: helperline.Line{Kind: helperline.Said, Call: "t1", AgentID: "a1", Description: "look", Key: "u1",
				Blocks: []helperline.Block{{}, {Kind: helperline.Text, Text: "hi"}, {Kind: helperline.ToolCall, ID: "s1", Name: "Read", Input: []byte(`{"a":1}`)}}},
		},
		"returned": {
			raw: `{"type":"user","parent_tool_use_id":"t1","message":{"content":[{"type":"tool_result","tool_use_id":"s1","content":"x","is_error":true}]}}`,
			ok:  true, want: helperline.Line{Kind: helperline.Returned, Call: "t1",
				Blocks: []helperline.Block{{Kind: helperline.ToolResult, ID: "s1", Content: []byte(`"x"`), IsError: true}}},
		},
		"a content of another shape": {
			raw: `{"type":"assistant","parent_tool_use_id":"t1","message":{"content":"plain"}}`,
			ok:  true, want: helperline.Line{Kind: helperline.Said, Call: "t1"},
		},
		"a detail of another shape": {
			raw: `{"type":"assistant","uuid":7,"parent_tool_use_id":"t1","agent_id":"a1","message":{"content":[]}}`,
			ok:  true, want: helperline.Line{Kind: helperline.Said, Call: "t1", AgentID: "a1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok, err := new(Stream).HelperLine([]byte(tc.raw))
			require.NoError(t, err)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A line that cannot be told apart is an error, never the chat's own line.
func TestStreamHelperLineBroken(t *testing.T) {
	for _, raw := range []string{
		`{"type":"assistant","parent_tool_use_id":7}`,
		`{"type":"assistant","parent_tool_use_id":"t1","message":"text"}`,
		`{"type":"assis`,
	} {
		_, _, err := new(Stream).HelperLine([]byte(raw))
		assert.Error(t, err, raw)
	}
}

func TestStreamHelperReport(t *testing.T) {
	const trailer = "\nagentId: a1\n<usage>subagent_tokens: 5\ntool_uses: 1</usage>"
	for name, tc := range map[string]struct {
		text, report string
		running      bool
	}{
		"plain":      {text: " done \n", report: "done"},
		"trailer":    {text: "done" + trailer, report: "done"},
		"own usage":  {text: "<usage>mine</usage>\ndone", report: "<usage>mine</usage>\ndone"},
		"framed":     {text: "[Subagent hand-back]\n  one\n\n    two" + trailer, report: "one\n\n  two"},
		"background": {text: "Async agent launched successfully.", report: "Async agent launched successfully.", running: true},
	} {
		t.Run(name, func(t *testing.T) {
			report, running := new(Stream).HelperReport(tc.text)
			assert.Equal(t, tc.report, report)
			assert.Equal(t, tc.running, running)
		})
	}
}
