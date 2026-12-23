package chat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestStepArgs: an artifact_edit step keeps its numbers and its key, never
// the passages, under every name a provider gives the tool.
func TestStepArgs(t *testing.T) {
	const call = `{"key":"q4","base_version":3,"edits":[{"old_text":"SECRET a","new_text":"SECRET b"},{"old_text":"c","new_text":""}],` +
		`"title":"SECRET t","attributes":{"to":"SECRET"},"reason":"SECRET r"}`
	for _, raw := range []string{"artifact_edit", "mcp__watchtower__artifact_edit"} {
		for _, name := range []string{raw, displayToolName(raw)} {
			assert.JSONEq(t, `{"key":"q4","base_version":3,"edit_count":2}`, string(StepArgs(name, json.RawMessage(call))), name)
		}
	}
	for name, tc := range map[string]struct{ args, want string }{
		"a title only counts as one change": {`{"key":"q4","base_version":3,"title":"SECRET"}`, `{"key":"q4","base_version":3,"edit_count":1}`},
		"cut JSON":                          {`{"key":"q4","edits":[{"old_text":"SECRET`, `{}`},
		"the translator's wrapped bad JSON": {string(toolArgs(`{"key":"q4","edits":[{"old_text":"SECRET`)), `{}`},
		"not an object":                     {`["SECRET"]`, `{}`},
		"a field of another type":           {`{"key":"q4","base_version":"SECRET"}`, `{}`},
		"no key":                            {`{"base_version":3,"edits":[]}`, `{}`},
		"null":                              {`null`, `{}`},
		"none":                              {``, `{}`},
	} {
		assert.JSONEq(t, tc.want, string(StepArgs("artifact_edit", json.RawMessage(tc.args))), name)
	}
	for _, name := range []string{"get_chat_artifact", "my_artifact_edit", "mcp__other__artifact_edit", "other:artifact_edit", "claude_ai_Slack:slack_send_message", ""} {
		assert.Equal(t, `{ "text": "as sent" `, string(StepArgs(name, json.RawMessage(`{ "text": "as sent" `))), name)
	}
}
