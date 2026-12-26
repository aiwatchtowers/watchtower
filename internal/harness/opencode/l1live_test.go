package opencode

import (
	"encoding/json"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/providers"
)

// acpLine is what these tests read of one ACP message of testdata/l1live.
type acpLine struct {
	Method string `json:"method"`
	Params struct {
		Update struct {
			Kind   string `json:"sessionUpdate"`
			ID     string `json:"toolCallId"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"update"`
		Call struct {
			ID   string `json:"toolCallId"`
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"toolCall"`
	} `json:"params"`
}

func liveLines[T any](t *testing.T, name string) []T {
	t.Helper()
	var lines []T
	for line := range strings.Lines(captured(t, "../l1live/"+name)) {
		var v T
		require.NoError(t, json.Unmarshal([]byte(line), &v))
		lines = append(lines, v)
	}
	require.NotEmpty(t, lines)
	return lines
}

// effect is OpenCode's rule: the last match wins.
func effect(rules []permissionRule, action string) string {
	got := "allow"
	for _, r := range rules {
		if ok, _ := path.Match(r.Action, action); ok {
			got = r.Effect
		}
	}
	return got
}

// Under a wildcard ask OpenCode ran its own tools without a question. The
// rules of a gated call refuse each of them, and still offer what does ask.
func TestOpenCodeL1GateRules(t *testing.T) {
	rules := callPermissions(gatedTools)
	unasked := map[string]bool{}
	for _, capture := range []string{"A2-wildcard-ask-unasked.jsonl", "A2-wildcard-ask-execute.jsonl"} {
		names, asked := map[string]string{}, map[string]bool{}
		for _, l := range liveLines[acpLine](t, capture) {
			switch u := l.Params.Update; {
			case l.Method == "session/request_permission":
				asked[l.Params.Call.ID] = true
			case u.Kind == "tool_call":
				names[u.ID] = u.Name
			case u.Status == "completed" && !asked[u.ID]:
				unasked[names[u.ID]] = true
			}
		}
	}
	for _, name := range []string{"opencode_worktree_create", "opencode_session_rename", "automation_list", "execute"} {
		assert.True(t, unasked[name], "%s did not run unasked in the capture", name)
	}
	for name := range unasked {
		assert.Equal(t, "deny", effect(rules, name), name)
	}

	asked, calls := map[string]bool{}, map[string]bool{}
	for _, l := range liveLines[acpLine](t, "A2-gated-config.jsonl") {
		if l.Method == "session/request_permission" {
			assert.False(t, calls[l.Params.Call.ID], "%s asked twice", l.Params.Call.ID)
			asked[l.Params.Call.Name], calls[l.Params.Call.ID] = true, true
		}
	}
	for _, name := range []string{"read", "edit", "write", "glob", "grep", "shell", "webfetch", "websearch", "skill", "subagent", "watchtower_echo_word"} {
		assert.True(t, asked[name], name)
		if name != "write" { // its action is edit
			assert.Equal(t, "ask", effect(rules, name), name)
		}
	}
	assert.Equal(t, "ask", effect(rules, "watchtower_today"))
	assert.Len(t, asked, 11, "nothing else is offered")
}

// The tool of our own MCP server has the name the allowlist expects, and no
// forced call ran under the wildcard deny.
func TestOpenCodeL1OwnToolsAndDeny(t *testing.T) {
	assert.Equal(t, ownPrefix+"echo_word", liveLines[acpLine](t, "A3-mcp-tool.jsonl")[0].Params.Update.Name)
	failed := 0
	for _, l := range liveLines[acpLine](t, "A1-deny-forced-calls.jsonl") {
		if u := l.Params.Update; u.ID != "" {
			assert.Equal(t, "failed", u.Status, u.ID)
			failed++
		}
	}
	assert.Equal(t, 17, failed)
}

func TestOpenCodeL1Errors(t *testing.T) {
	want := map[string]providers.ErrorCategory{
		"provider authentication required": providers.Auth,
		"exceeded your current quota":      providers.Quota,
		"Free usage limit reached":         providers.Quota,
		"Rate limit reached":               providers.RateLimit,
	}
	type answer struct {
		Error json.RawMessage `json:"error"`
	}
	for _, l := range liveLines[answer](t, "A7-errors.jsonl") {
		raw, err := json.Marshal(l)
		require.NoError(t, err)
		for text, category := range want {
			if strings.Contains(string(raw), text) {
				assert.Equal(t, category, module{}.ClassifyFailure(module{}.ReplayFailure(raw)).Category, text)
				delete(want, text)
			}
		}
	}
	assert.Empty(t, want, "not in the capture")
}

// The tools of one message are one turn: all are announced before the first
// has a result.
func TestOpenCodeL1ToolsOfOneMessage(t *testing.T) {
	announced := 0
	for _, l := range liveLines[acpLine](t, "A6-several-tools-and-cost.jsonl") {
		if l.Params.Update.Kind == "tool_call" {
			announced++
		}
		if l.Params.Update.Status == "completed" {
			break
		}
	}
	assert.GreaterOrEqual(t, announced, 3)
}

// An interrupted turn in a real export: Esc during a shell command.
func TestOpenCodeL1InterruptedExport(t *testing.T) {
	var export struct {
		Messages []json.RawMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(captured(t, "../l1live/B11-export-interrupted.json")), &export))
	doc := exportDoc{unknown: map[string]int{}}
	for _, m := range export.Messages {
		doc.take(m)
	}
	assert.Empty(t, doc.unknown)
	last := doc.messages[len(doc.messages)-1]
	assert.Equal(t, "interrupted", last.outcome)
	assert.Equal(t, "interrupt", last.trigger)
	outcomes := map[string]int{}
	for _, m := range doc.messages {
		for _, tool := range m.tools {
			outcomes[tool.outcome]++
		}
	}
	assert.Equal(t, map[string]int{"ok": 2, "error": 2}, outcomes)
}
