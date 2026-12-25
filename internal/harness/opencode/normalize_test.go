package opencode

import (
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

const childSession = "ses_childchildchildchildchild1"

func input(t *testing.T, event, extra, payload string) harness.Event {
	t.Helper()
	if extra != "" {
		extra += ","
	}
	ev, err := adapter{}.Normalize([]byte(`{"event":"` + event + `","session_id":"` + testSession + `","cwd":"/w",` + extra + `"payload":` + payload + `}`))
	require.NoError(t, err)
	assert.Equal(t, testSession, ev.SessionID, "always the row's own session")
	assert.Empty(t, ev.AgentID, "a subagent's call is the row's: Watchman's limits hold for it too")
	return ev
}

func TestOpenCodeNormalizeEvents(t *testing.T) {
	own, child := `{"sessionID":"`+testSession+`"}`, `{"sessionID":"`+childSession+`"}`
	for _, c := range []struct{ name, event, state, payload, want string }{
		{"the owner's turn starts", "session.execution.started", "working", own, "UserPromptSubmit"},
		{"a subagent's turn starts", "session.execution.started", "working", child, "PostToolUse"},
		{"an answered permission", "permission.replied", "working", own, "PostToolUse"},
		{"a turn ends with a subagent running", "session.execution.succeeded", "working", own, "PostToolUse"},
		{"a permission question", "permission.asked", "approval", own, "PermissionRequest"},
		{"an interrupted turn", "session.execution.interrupted", "idle", own, "Interrupt"},
		{"a stop hook that recorded nothing", "session.execution.succeeded", "idle", own, "Interrupt"},
		{"the turn ends", "session.execution.succeeded", "", own, "Stop"},
		{"the turn fails", "session.execution.failed", "", own, "Stop"},
		{"the plugin loaded", "hello", "", `{}`, ""},
		{"an unknown event", "session.renamed", "", own, ""},
		{"the event stream is lost", "event.stream.lost", "lost", `{}`, ""},
		{"an unknown state", "session.execution.started", "resting", own, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			extra := ""
			if c.state != "" {
				extra = `"state":"` + c.state + `"`
			}
			ev := input(t, c.event, extra, c.payload)
			assert.Equal(t, c.want, ev.Event)
			assert.Equal(t, "/w", ev.Cwd)
			assert.Empty(t, ev.ToolName)
		})
	}

	assert.True(t, input(t, "event.stream.lost", `"state":"lost"`, `{}`).StateLost)
	assert.False(t, input(t, "event.stream.lost", `"state":"idle"`, `{}`).StateLost)

	ev := input(t, "session.execution.succeeded", `"stop_hook_active":true,"last_assistant_message":"Shall I?"`, own)
	assert.True(t, ev.StopHookActive)
	assert.Equal(t, "Shall I?", ev.LastAssistantMessage)

	for _, bad := range []string{"not json", "[]", "null", `"x"`, `{"event":1}`, `{"session_id":{}}`, `{"event":"hello"} {}`} {
		_, err := adapter{}.Normalize([]byte(bad))
		require.Error(t, err, bad)
		assert.NotErrorIs(t, err, io.EOF, bad)
	}
}

// Only a literal true says the pre-tool guard is registered; anything else is
// no error, so the state still counts.
func TestOpenCodeNormalizeToolGuard(t *testing.T) {
	for _, c := range []struct {
		extra string
		want  bool
	}{
		{`"tool_guard":true`, true}, {`"tool_guard": true `, true}, {``, false}, {`"tool_guard":false`, false}, {`"tool_guard":null`, false},
		{`"tool_guard":1`, false}, {`"tool_guard":"true"`, false}, {`"tool_guard":[true]`, false}, {`"Tool_Guard":true`, false},
	} {
		ev := input(t, "permission.replied", strings.TrimSuffix(`"state":"working",`+c.extra, ","), `{}`)
		assert.Equal(t, c.want, ev.ToolGuard, c.extra)
		assert.Equal(t, "PostToolUse", ev.Event, c.extra)
	}
}

func TestOpenCodeNormalizeToolCall(t *testing.T) {
	call := func(t *testing.T, tool, in string) harness.Event {
		ev := input(t, "tool.execute.before", "", `{"tool":"`+tool+`","sessionID":"`+childSession+`","id":"call_1","input":`+in+`}`)
		assert.Equal(t, "PreToolUse", ev.Event)
		assert.Equal(t, "call_1", ev.ToolUseID)
		return ev
	}
	for _, c := range []struct{ name, in, command, cwd string }{
		{"a command", `{"command":"git push origin main"}`, "git push origin main", "/w"},
		{"its own folder", `{"command":"rm -rf x","workdir":"/other/../else"}`, "rm -rf x", "/else"},
		{"a folder under the session's", `{"command":"rm -rf x","workdir":"sub"}`, "rm -rf x", "/w/sub"},
		{"an empty folder is the session's", `{"command":"ls","workdir":""}`, "ls", "/w"},
		{"the exact key wins", `{"command":"git push origin main","Command":"ls"}`, "git push origin main", "/w"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ev := call(t, "shell", c.in)
			assert.Equal(t, "Bash", ev.ToolName)
			assert.Equal(t, c.cwd, ev.Cwd)
			assert.Empty(t, ev.UnreadTool)
			var in map[string]string
			require.NoError(t, json.Unmarshal(ev.ToolInput, &in))
			assert.Equal(t, map[string]string{"command": c.command}, in)
		})
	}
	for name, c := range map[string][2]string{
		"another tool":              {"subagent", `{"description":"x"}`},
		"no command":                {"shell", `{}`},
		"a command in another case": {"shell", `{"Command":"ls"}`},
		"an empty command":          {"shell", `{"command":"  "}`},
		"a list":                    {"shell", `{"command":["ls"]}`},
		"input that is a string":    {"shell", `"ls"`},
		"null input":                {"shell", `null`},
		"an unreadable folder":      {"shell", `{"command":"ls","workdir":7}`},
		"a null folder":             {"shell", `{"command":"ls","workdir":null}`},
		"a home folder":             {"shell", `{"command":"ls","workdir":"~/x"}`},
		"another case of the tool":  {"Shell", `{"command":"ls"}`},
	} {
		t.Run(name, func(t *testing.T) {
			ev := call(t, c[0], c[1])
			assert.Empty(t, ev.ToolName, "the guard refuses what it cannot read")
			assert.Empty(t, ev.ToolInput)
			assert.Equal(t, c[0], ev.UnreadTool)
		})
	}
}

func TestOpenCodeNormalizePermission(t *testing.T) {
	ask := func(t *testing.T, payload string) harness.Event {
		ev := input(t, "permission.evaluate", "", payload)
		assert.Equal(t, "PermissionRequest", ev.Event)
		return ev
	}
	ev := ask(t, `{"sessionID":"`+testSession+`","agent":"build","action":"shell","resources":["ls -a"],"source":{"type":"tool"}}`)
	assert.Equal(t, "Bash", ev.ToolName)
	assert.JSONEq(t, `{"command":"ls -a"}`, string(ev.ToolInput))
	for _, payload := range []string{
		`{"action":"edit","resources":["a.go"]}`,
		`{"action":"shell","resources":[]}`,
		`{"action":"shell","resources":["ls","rm -rf /"]}`,
		`{"action":"shell","resources":[null]}`,
		`{"action":"shell","resources":[" "]}`,
		`{"action":"shell","resources":"ls"}`,
		`{"action":"shell"}`,
		`{"Action":"shell","resources":["ls"]}`,
		`[]`, `null`,
	} {
		assert.Empty(t, ask(t, payload).ToolName, payload)
	}
}

// Events in any order read one by one: the order rules are the row's (the
// newest event wins), never remembered here.
func TestOpenCodeNormalizeOutOfOrder(t *testing.T) {
	own := `{"sessionID":"` + testSession + `"}`
	for range 2 { // succeeded before started, and succeeded twice
		assert.Equal(t, "Stop", input(t, "session.execution.succeeded", "", own).Event)
	}
	assert.Equal(t, "UserPromptSubmit", input(t, "session.execution.started", `"state":"working"`, own).Event)
	assert.Equal(t, "PostToolUse", input(t, "permission.replied", `"state":"working"`, own).Event, "a reply to a question never seen")
}

// The captured payloads (L0) read as the calls they were.
func TestOpenCodeNormalizeCapturedCalls(t *testing.T) {
	data, err := os.ReadFile("testdata/l0/L0-2-plugin-events.jsonl")
	require.NoError(t, err)
	seen := map[string]int{}
	for line := range strings.Lines(string(data)) {
		var rec struct {
			Kind string
			Data json.RawMessage
		}
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		event, ok := map[string]string{"tool.before": "tool.execute.before", "permission.evaluate": "permission.evaluate"}[rec.Kind]
		if !ok {
			continue
		}
		ev := input(t, event, "", string(rec.Data))
		assert.Equal(t, "Bash", ev.ToolName, line)
		seen[ev.Event]++
	}
	assert.Positive(t, seen["PreToolUse"])
	assert.Positive(t, seen["PermissionRequest"])
}

// The hook specs and the plugin name the same calls with the same limits.
func TestOpenCodeHookSpecsMatchThePlugin(t *testing.T) {
	src, err := os.ReadFile("plugin/watchtower/index.ts")
	require.NoError(t, err)
	inPlugin := map[string]bool{}
	for _, m := range regexp.MustCompile(`"(session-state|ask-guard-stop|watchman-guard|ask-guard-pre-tool-use|permission-evaluate)"`).FindAllStringSubmatch(string(src), -1) {
		inPlugin[m[1]] = true
	}
	specs := map[string]bool{}
	states := map[string]bool{}
	for _, s := range (adapter{}).HookSpecs() {
		hook := strings.TrimPrefix(s.Subcommand, "workbench hook --agent opencode ")
		assert.Contains(t, harness.HookEvents(), hook)
		specs[hook] = true
		if hook == harness.HookSessionState || hook == harness.HookAskGuardStop {
			states[s.Event] = true
		}
		want := 5
		if hook == harness.HookAskGuardStop {
			want = 30
		}
		assert.Equal(t, want, s.TimeoutSec, hook)
	}
	assert.Equal(t, inPlugin, specs)
	for _, e := range (adapter{}).Caps().StateEvents {
		assert.True(t, states[e], e)
	}
	assert.Len(t, states, len((adapter{}).Caps().StateEvents))
	(adapter{}).HookSpecs()[0].Event = "changed"
	assert.Equal(t, "UserPromptSubmit", (adapter{}).HookSpecs()[0].Event, "the table is the module's own")
}
