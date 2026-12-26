package opencode

import (
	"encoding/json"
	"path"
	"slices"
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
		Session string `json:"sessionId"`
		Update  struct {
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

// ranUnasked are the ids of the calls that completed without an earlier
// request for permission.
func ranUnasked(lines []acpLine) (ids []string) {
	asked := map[string]bool{}
	for _, l := range lines {
		switch u := l.Params.Update; {
		case l.Method == "session/request_permission":
			asked[l.Params.Call.ID] = true
		case u.Status == "completed" && !asked[u.ID]:
			ids = append(ids, u.ID)
		}
	}
	return ids
}

// announcedLate are the ids of the calls announced behind the first result.
func announcedLate(lines []acpLine) (ids []string) {
	returned := false
	for _, l := range lines {
		u := l.Params.Update
		if u.Kind == "tool_call" && returned {
			ids = append(ids, u.ID)
		}
		returned = returned || u.Status == "completed" || u.Status == "failed"
	}
	return ids
}

// The two checks above find what they are for, in copies of the captures with
// one line changed.
func TestOpenCodeL1ChecksFindADoctoredCapture(t *testing.T) {
	gated := liveLines[acpLine](t, "A2-gated-config.jsonl")
	ask := slices.IndexFunc(gated, func(l acpLine) bool { return l.Method == "session/request_permission" })
	require.GreaterOrEqual(t, ask, 0)
	id := gated[ask].Params.Call.ID
	done := slices.IndexFunc(gated, func(l acpLine) bool { return l.Params.Update.ID == id && l.Params.Update.Status == "completed" })
	require.Greater(t, done, ask)
	other := slices.Clone(gated)
	other[ask].Params.Call.ID = "another"

	several := liveLines[acpLine](t, "A6-several-tools-and-cost.jsonl")
	last := 0
	for i, l := range several {
		if l.Params.Update.Kind == "tool_call" {
			last = i
		}
	}
	result := func(status string) (l acpLine) {
		l.Params.Update.Kind, l.Params.Update.Status = "tool_call_update", status
		return l
	}
	lastID := several[last].Params.Update.ID
	for name, tc := range map[string]struct {
		check func([]acpLine) []string
		lines []acpLine
		found []string
	}{
		"never asked":               {ranUnasked, slices.Delete(slices.Clone(gated), ask, ask+1), []string{id}},
		"asked for another":         {ranUnasked, other, []string{id}},
		"asked when it was over":    {ranUnasked, slices.Insert(slices.Delete(slices.Clone(gated), ask, ask+1), done, gated[ask]), []string{id}},
		"announced after a result":  {announcedLate, slices.Insert(slices.Clone(several), last, result("completed")), []string{lastID}},
		"announced after a failure": {announcedLate, slices.Insert(slices.Clone(several), last, result("failed")), []string{lastID}},
	} {
		assert.Equal(t, tc.found, tc.check(tc.lines), name)
	}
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

	gated := liveLines[acpLine](t, "A2-gated-config.jsonl")
	assert.Empty(t, ranUnasked(gated))
	asked, calls := map[string]bool{}, map[string]bool{}
	for _, l := range gated {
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

// A subagent of a gated call (explore, which may read by its own rules) asks
// for each call too, under the parent's session and the id its updates have:
// the kit matches the two by both. It goes on after the parent's turn, when
// ACP has no updates of it any more, so what it got is read from the provider.
func TestOpenCodeL1SubagentAsks(t *testing.T) {
	const parent, child = "ses_00000000000000000000000000", "ses_other1:"
	lines := liveLines[acpLine](t, "A2-gated-child.jsonl")
	assert.Empty(t, ranUnasked(lines))
	asked, announced := map[string]string{}, map[string]string{}
	for _, l := range lines {
		id, ofChild := strings.CutPrefix(l.Params.Call.ID, child)
		if ofChild {
			assert.Equal(t, parent, l.Params.Session)
			asked[id] = l.Params.Call.Name
		}
		if id, ofChild := strings.CutPrefix(l.Params.Update.ID, child); ofChild {
			assert.Equal(t, parent, l.Params.Session)
			announced[id] = l.Params.Update.Name
		}
	}
	assert.Equal(t, map[string]string{"call_xkid_0_0": "shell", "call_xkid_1_0": "read", "call_xkid_2_0": "glob",
		"call_xkid_3_0": "grep", "call_xkid_4_0": "webfetch"}, asked)
	assert.Equal(t, map[string]string{"call_xkid_0_0": "shell"}, announced)

	type result struct {
		ID string `json:"tool_call_id"`
	}
	ran := 0
	for _, r := range liveLines[result](t, "A2-gated-child.jsonl") {
		if r.ID != "" {
			assert.Contains(t, asked, r.ID)
			ran++
		}
	}
	assert.Equal(t, 5, ran)

	// All but the first question come after the parent's turn ended.
	type step struct {
		Result struct {
			Stop string `json:"stopReason"`
		} `json:"result"`
		Params struct {
			Call struct {
				ID string `json:"toolCallId"`
			} `json:"toolCall"`
		} `json:"params"`
	}
	over, late := false, 0
	for _, s := range liveLines[step](t, "A2-gated-child.jsonl") {
		over = over || s.Result.Stop == "end_turn"
		if over && strings.HasPrefix(s.Params.Call.ID, child) {
			late++
		}
	}
	assert.Equal(t, 4, late)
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
				f := module{}.ClassifyFailure(module{}.ReplayFailure(raw))
				assert.Equal(t, category, f.Category, text)
				assert.Equal(t, text == "Free usage limit reached", !f.ResetAt.IsZero(), "%s: %s", text, f.ResetAt)
				delete(want, text)
			}
		}
	}
	assert.Empty(t, want, "not in the capture")
}

// The tools of one message are one turn: all are announced before the first
// has a result.
func TestOpenCodeL1ToolsOfOneMessage(t *testing.T) {
	for capture, tools := range map[string]int{"A6-several-tools-and-cost.jsonl": 3, "A6-slow-message.jsonl": 2} {
		lines := liveLines[acpLine](t, capture)
		assert.Empty(t, announcedLate(lines), capture)
		announced := 0
		for _, l := range lines {
			if l.Params.Update.Kind == "tool_call" {
				announced++
			}
		}
		assert.Equal(t, tools, announced, capture)
	}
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
