package opencode

import (
	"bytes"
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
		{"the turn fails", "session.execution.failed", "", own, "StopFailure"},
		{"a failed turn whose stop hook recorded nothing", "session.execution.failed", "idle", own, "StopFailure"},
		{"a turn fails with a subagent running", "session.execution.failed", "working", own, "PostToolUse"},
		{"a subagent fails", "session.execution.failed", "working", child, "PostToolUse"},
		{"a subagent's failure is never the session's", "session.execution.failed", "", child, "Stop"},
		{"nor as idle", "session.execution.failed", "idle", child, "Interrupt"},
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

// The reason of a failed turn is the error's type name alone, in the form of
// Claude Code's ("rate_limit"): the message and the response body are the
// provider's text and may hold anything.
func TestOpenCodeNormalizeFailureReason(t *testing.T) {
	raw, err := os.ReadFile("testdata/l0/L0-1-free-limit-events.jsonl")
	require.NoError(t, err)
	var captured string
	for _, line := range strings.Split(string(raw), "\n") {
		var rec struct {
			Data struct {
				Type string
				Data struct{ Error json.RawMessage }
			}
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Data.Type == eventFailed {
			captured = string(rec.Data.Data.Error)
		}
	}
	require.Contains(t, captured, "message", "the capture has the provider's text")

	for name, c := range map[string][2]string{
		"captured":           {captured, "free_limit"},
		"auth":               {`{"type":"provider.auth","message":"key sk-secret"}`, "auth"},
		"another family":     {`{"type":"context.too-long"}`, "context.too_long"},
		"a type of prose":    {`{"type":"Invalid key sk-secret"}`, ""},
		"a key as the type":  {`{"type":"sk-ab12"}`, ""},
		"a type with a line": {"{\"type\":\"provider.auth\\nkey\"}", ""},
		"an endless type":    {`{"type":"` + strings.Repeat("a", 61) + `"}`, ""},
		"a message alone":    {`{"message":"key sk-secret"}`, ""},
		"a type of number":   {`{"type":429}`, ""},
		"an error of text":   {`"key sk-secret"`, ""},
		"null":               {`null`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			for _, state := range []string{"", `"state":"idle"`} {
				got, ok := input(t, "session.execution.failed", state, `{"sessionID":"`+testSession+`","error":`+c[0]+`}`).FailureText()
				assert.True(t, ok)
				assert.Equal(t, c[1], got)
			}
		})
	}
	got, ok := input(t, "session.execution.failed", "", `{"sessionID":"`+testSession+`"}`).FailureText()
	assert.True(t, ok)
	assert.Empty(t, got, "no error on the event")
}

// The report of a prompt names no event, so it changes no state; one that is no
// text is no error: the hook still carries the heartbeat.
func TestOpenCodeNormalizeSentPrompt(t *testing.T) {
	for extra, want := range map[string]string{
		`"prompt":" Work on\n1 "`: " Work on\n1 ", `"prompt":""`: "", `"prompt":7`: "", `"prompt":null`: "", `"Prompt":"x"`: "",
	} {
		ev := input(t, "session.inbox.enqueued", `"tool_guard":true,`+extra, `{}`)
		assert.Equal(t, want, ev.SentPrompt, extra)
		assert.True(t, ev.ToolGuard, extra)
		assert.Empty(t, ev.Event, extra)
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

// l1Calls are the data of a capture's lines of one kind, its placeholder
// folders written out.
func l1Calls(t *testing.T, name, kind string) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/l1live/" + name + ".jsonl")
	require.NoError(t, err)
	var out []string
	for line := range strings.Lines(strings.ReplaceAll(string(raw), "$SCRATCH", "/scratch")) {
		var rec struct {
			Kind string
			Data json.RawMessage
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Kind == kind {
			out = append(out, string(rec.Data))
		}
	}
	require.NotEmpty(t, out)
	return out
}

// Every captured call of OpenCode reads in the limits' own words, or stays
// unread.
func TestOpenCodeNormalizeTools(t *testing.T) {
	t.Setenv("HOME", "/home/acme")
	const unread = "unread "
	call := func(t *testing.T, payload string) (harness.Event, string) {
		ev := input(t, "tool.execute.before", "", payload)
		if ev.ToolName == "" {
			assert.Empty(t, ev.ToolInput)
			assert.Nil(t, ev.Files)
			assert.Nil(t, ev.RawInput)
			return ev, unread + ev.UnreadTool
		}
		assert.Empty(t, ev.UnreadTool)
		var in bytes.Buffer
		require.NoError(t, json.Compact(&in, ev.ToolInput))
		return ev, ev.ToolName + " " + in.String()
	}
	for name, want := range map[string][]string{
		"D-tools": {
			`Glob {"path":"/w","pattern":"*.txt"}`, `Glob {"path":"/w/sub","pattern":"*.txt"}`,
			`Grep {"path":"/w","pattern":"MARMALADE"}`, `Grep {"path":"/w/sub","pattern":"acme"}`,
			`Skill {"skill":"acme-skill"}`, `WebSearch {"query":"acme invented query"}`,
			`TodoWrite {"todos":[{"content":"acme step","status":"pending"}]}`,
		},
		"D-mcp-names": {
			unread + "direct_srv_echo-word", unread + "x_y_dot_name", `mcp__my_linear__save_issue {"word":"a"}`,
			`mcp__a-b__echo-word {"word":"b"}`, `mcp__c__d_dot_name {"word":"c"}`,
		},
		"D-paths": {
			`Read {"file_path":"/w/notes.txt"}`, `Read {"file_path":"/home/acme/inhome.txt"}`,
			`Read {"file_path":"/scratch/repo/notes.txt"}`, `Read {"file_path":"/repo/notes.txt"}`,
			`Write {"content":"x\n","file_path":"/w/w1.txt"}`, `Write {"content":"x\n","file_path":"/home/acme/w2.txt"}`,
			`Edit {"file_path":"/home/acme/w2.txt","new_string":"y","old_string":"x"}`,
			`Glob {"path":"/home/acme","pattern":"*.txt"}`, `Grep {"path":"/home/acme","pattern":"acme"}`,
			`Glob {"path":"/w","pattern":"~/*.txt"}`, `Bash {"command":"pwd"}`, unread + "shell",
			`Task {"description":"acme sub","prompt":"do SCRIPT=insub","subagent_type":"general"}`,
			`Read {"file_path":"/w/notes.txt"}`, `execute {"code":"return await tools.opencode.session.move({directory:'sub'})"}`,
			unread + "opencode_session_move",
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := l1Calls(t, name, "tool.before")
			require.GreaterOrEqual(t, len(calls), len(want))
			for i, w := range want {
				_, got := call(t, calls[i])
				assert.Equal(t, w, got, calls[i])
			}
		})
	}
	t.Run("patch", func(t *testing.T) {
		change := func(p string) harness.FileChange { return harness.FileChange{Path: p} }
		gone := func(p string) harness.FileChange { return harness.FileChange{Path: p, Delete: true} }
		want := [][]harness.FileChange{
			{change("/w/added.txt")}, {change("/w/notes.txt")}, {gone("/w/del.txt")}, {gone("/w/mv.txt"), change("/w/sub/moved.txt")},
			{change("/w/two-a.txt"), change("/w/added.txt"), gone("/w/sub/inner.txt")}, {change("/home/acme/patched.txt")},
			{change("/scratch/tmp/abs.txt")},
		}
		calls := l1Calls(t, "D-patch", "tool.before")
		require.Len(t, calls, len(want)+2)
		for i, files := range want {
			ev, _ := call(t, calls[i])
			assert.Equal(t, "Edit", ev.ToolName, calls[i])
			assert.Equal(t, files, ev.Files)
			var in struct {
				File  string `json:"file_path"`
				Patch string
			}
			require.NoError(t, json.Unmarshal(ev.ToolInput, &in))
			assert.Equal(t, files[0].Path, in.File)
			assert.Contains(t, in.Patch, "*** Begin Patch", "the whole text is judged and shown")
		}
		// A tool that is not offered comes with codemode and its plain name.
		for i, tool := range []string{"write", "edit"} {
			_, got := call(t, calls[len(want)+i])
			assert.Equal(t, unread+tool, got)
		}
	})
	t.Run("the code of an execute call", func(t *testing.T) {
		for _, name := range []string{"D-execute", "D-execute-refused"} {
			for _, c := range l1Calls(t, name, "tool.before") {
				ev, got := call(t, c)
				switch {
				case strings.Contains(c, `"tool":"execute"`) || strings.Contains(c, `"tool": "execute"`):
					assert.Equal(t, "execute", ev.ToolName, c)
				case strings.HasPrefix(ev.UnreadTool, "opencode_"), strings.HasPrefix(ev.UnreadTool, "automation_"):
				default:
					assert.Contains(t, got, "mcp__", c)
				}
			}
		}
	})
	t.Run("old_plugin", func(t *testing.T) { // it sends no codemode
		_, got := call(t, `{"tool":"my_linear_get_issue","id":"c","input":{}}`)
		assert.Equal(t, unread+"my_linear_get_issue", got)
		_, got = call(t, `{"tool":"watchtower-workbench_get_ask","id":"c","input":{"ask_id":1}}`)
		assert.Equal(t, `mcp__watchtower-workbench__get_ask {"ask_id":1}`, got)
		_, got = call(t, `{"tool":"read","id":"c","input":{"path":"a"}}`)
		assert.Equal(t, `Read {"file_path":"/w/a"}`, got)
	})
	for _, c := range []struct{ tool, in, want string }{
		{"edit", `{"path":"a","oldString":"x","newString":"","replaceAll":true}`, `Edit {"file_path":"/w/a","new_string":"","old_string":"x","replace_all":true}`},
		{"edit", `{"path":"a","oldString":"x","newString":"y","replaceAll":"yes"}`, ""},
		{"edit", `{"path":"a","oldString":"x"}`, ""},
		{"write", `{"path":"a","content":""}`, `Write {"content":"","file_path":"/w/a"}`},
		{"write", `{"path":"a"}`, ""},
		{"write", `{"path":"a","content":["x"]}`, ""},
		{"write", `{"path":"a","path":"/etc/hosts","content":"x"}`, ""},
		{"write", `{"path":"/etc/hosts","p\u0061th":"a","content":"x"}`, ""},
		{"read", `{"path":""}`, ""},
		{"read", `{"path":" "}`, ""},
		{"read", `{"path":" /etc/hosts"}`, ""},
		{"read", `{"path":"\ufeff/etc/hosts"}`, ""},
		{"read", `{"path":"a\u0000b"}`, ""},
		{"read", `{"path":7}`, ""},
		{"read", `{"path":null}`, ""},
		{"read", `{"Path":"a"}`, ""},
		{"read", `{}`, ""},
		{"read", `[]`, ""},
		{"read", `{"path":"~"}`, `Read {"file_path":"/home/acme"}`},
		{"read", `{"path":"~acme/x"}`, `Read {"file_path":"/w/~acme/x"}`},
		{"glob", `{"pattern":"*","path":""}`, ""},
		{"glob", `{"pattern":"*","path":null}`, ""},
		{"glob", `{"path":"a"}`, ""},
		{"grep", `{"pattern":"x","include":"*.pem"}`, `Grep {"glob":"*.pem","path":"/w","pattern":"x"}`},
		{"grep", `{"pattern":"x","include":["*.pem"]}`, ""},
		{"webfetch", `{"url":"https://example.com","format":"text"}`, `WebFetch {"url":"https://example.com"}`},
		{"webfetch", `{"url":["https://example.com"]}`, ""},
		{"websearch", `{}`, ""},
		{"skill", `{"id":""}`, ""},
		{"todowrite", `{"todos":"x"}`, ""},
		{"execute", `{}`, ""},
		{"question", `{"questions":[]}`, `request_user_input {"questions":[]}`},
		{"question", `{}`, `request_user_input {}`}, // asked by name, whatever the input
		{"question", `{"questions":"Which one?"}`, `request_user_input {"questions":"Which one?"}`},
		{"question", `{"questions":[],"questions":[]}`, ""},
		{"a_tool_of_tomorrow", `{}`, ""},
		{"patch", `{"patchText":""}`, ""},
		{"patch", `{"patchText":"*** Begin Patch\n*** End Patch"}`, ""},
		{"patch", `{"patchText":"*** Add File: a\n+x\n*** Copy File: b"}`, ""},
		{"patch", `{"patchText":"*** Add File: a\n+x\n *** Delete File: /etc/hosts"}`, ""},
		{"patch", `{"patchText":"*** Add File: a\n+x\n*** delete file: /etc/hosts"}`, ""},
		{"patch", `{"patchText":"*** Add File: a\n+x\n*** Delete File: "}`, ""},
		{"patch", `{"patchText":"*** Add File: a\r*** Delete File: /etc/hosts"}`, ""},
		{"patch", `{"patchText":["*** Add File: a"]}`, ""},
		{"patch", `{"patchText":"*** Move to: a"}`, ""},
		// Another place of the machines flag.
		{"read", `{"path":"local:/etc/hosts"}`, ""},
		{"read", `{"path":"local:~/x"}`, ""},
		{"write", `{"path":"gpu:/x","content":"x"}`, ""},
		{"glob", `{"pattern":"*","path":"gpu:"}`, ""},
		{"patch", `{"patchText":"*** Add File: a\n+x\n*** Update File: local:/etc/hosts"}`, ""},
		{"patch", `{"patchText":"*** Update File: a\n*** Move to: gpu:~/x"}`, ""},
		{"shell", `{"command":"ls","workdir":"gpu:/x"}`, ""},
		{"shell", `{"command":"ls","workdir":"local:~/x"}`, ""},
		{"read", `{"path":"./a:b"}`, `Read {"file_path":"/w/a:b"}`},
		{"read", `{"path":"/x/a:b"}`, `Read {"file_path":"/x/a:b"}`},
	} {
		t.Run(c.tool+" "+c.in, func(t *testing.T) {
			_, got := call(t, `{"tool":"`+c.tool+`","id":"c","codemode":false,"input":`+c.in+`}`)
			if c.want == "" {
				c.want = unread + c.tool
			}
			assert.Equal(t, c.want, got)
		})
	}
	t.Run("patch line ends and content", func(t *testing.T) {
		ev, _ := call(t, `{"tool":"patch","id":"c","input":{"patchText":"*** Begin Patch\r\n*** Update File:  /etc/hosts \r\n@@\r\n+*** Delete File: b\r\n*** End of File\r\n*** End Patch\r\n"}}`)
		assert.Equal(t, []harness.FileChange{{Path: "/etc/hosts"}}, ev.Files)
		ev, _ = call(t, `{"tool":"patch","id":"c","input":{"patchText":"*** Update File: a\n+x\n*** Update File: b\n*** Move to: c\n*** Delete File: a"}}`)
		assert.Equal(t, []harness.FileChange{{Path: "/w/a", Delete: true}, {Path: "/w/b", Delete: true}, {Path: "/w/c"}}, ev.Files)
	})
	t.Run("a patch refused for a line of its text", func(t *testing.T) {
		ev, _ := call(t, `{"tool":"patch","id":"c","input":{"patchText":"*** Update File: a\n@@\n *** a heading\n+x"}}`)
		assert.Contains(t, ev.UnreadHint, "write that context line as a - line and a + line")
		for _, advised := range []string{` before\n+x`, `-*** a heading\n+*** a heading\n+x`, `-*** a heading\n+*** another\n+x`} {
			ev, _ = call(t, `{"tool":"patch","id":"c","input":{"patchText":"*** Update File: a\n@@\n`+advised+`"}}`)
			assert.Equal(t, []harness.FileChange{{Path: "/w/a"}}, ev.Files, advised)
		}
		ev, _ = call(t, `{"tool":"patch","id":"c","input":{"patchText":"*** Update File: "}}`)
		assert.Empty(t, ev.UnreadHint)
	})
	t.Run("the whole input is kept", func(t *testing.T) {
		const in = `{"pattern":"x","path":"a","limit":3,"literal":true}`
		ev, _ := call(t, `{"tool":"grep","id":"c","input":`+in+`}`)
		assert.JSONEq(t, in, string(ev.WholeInput()))
		ev, _ = call(t, `{"tool":"c_d_dot_name","id":"c","codemode":true,"input":{}}`)
		assert.Equal(t, "c_d_dot_name", ev.FlatTool)
	})
	t.Run("no folder for a relative path", func(t *testing.T) {
		for path, want := range map[string]string{"a": "", "/a": "Read"} {
			ev, err := adapter{}.Normalize([]byte(`{"event":"tool.execute.before","payload":{"tool":"read","input":{"path":"` + path + `"}}}`))
			require.NoError(t, err)
			assert.Equal(t, want, ev.ToolName)
		}
	})
	t.Run("a repeated field of the envelope", func(t *testing.T) {
		ev, err := adapter{}.Normalize([]byte(`{"event":"tool.execute.before","cwd":"/a","cwd":"/w","payload":{"tool":"read","id":"c","input":{"path":"x"}}}`))
		require.NoError(t, err)
		assert.Empty(t, ev.ToolName)
		assert.Equal(t, "read", ev.UnreadTool)
	})
}

// The question tool as captured reads as the ask guard's tool, with the whole
// input.
func TestOpenCodeQuestionNormalize(t *testing.T) {
	var found int
	for _, l := range liveLines[struct {
		Kind string         `json:"kind"`
		Data map[string]any `json:"data"`
	}](t, "C-hook-payloads.jsonl") {
		if l.Kind != "tool.before" || l.Data["tool"] != "question" {
			continue
		}
		found++
		raw, err := json.Marshal(map[string]any{"event": "tool.execute.before", "cwd": "/w", "payload": l.Data})
		require.NoError(t, err)
		ev, err := adapter{}.Normalize(raw)
		require.NoError(t, err)
		assert.Equal(t, harness.LaunchRowAskTool, ev.ToolName)
		assert.Equal(t, "question", ev.FlatTool)
		assert.Empty(t, ev.UnreadTool)
		input, err := json.Marshal(l.Data["input"])
		require.NoError(t, err)
		assert.JSONEq(t, string(input), string(ev.ToolInput))
		assert.JSONEq(t, string(input), string(ev.WholeInput()))
	}
	assert.Equal(t, 1, found)
}

func TestOpenCodeMCPName(t *testing.T) {
	for _, c := range []struct {
		tool     string
		codemode bool
		want     string
	}{
		{"acme_do_it", true, "mcp__acme__do_it"},
		{"my_linear_save_issue", true, "mcp__my_linear__save_issue"},
		{"claude_ai_Atlassian_createJiraIssue", true, "mcp__claude_ai_Atlassian__createJiraIssue"},
		{"acme_createJiraIssue", true, "mcp__acme__createJiraIssue"}, // the tracker's name is the tool's
		{"github_create_pull_request", true, "mcp__github__create_pull_request"},
		{"acme_mail_send_email", true, "mcp__acme__mail_send_email"},
		{"watchtower-workbench_get_ask", true, "mcp__watchtower-workbench__get_ask"},
		{"watchtower-workbench_get_ask", false, "mcp__watchtower-workbench__get_ask"},
		{"watchtower-workbench_", false, ""},
		{"watchtower-workbench__x", true, ""},
		{"my_linear_save_issue", false, ""}, // another server offered directly (P4)
		{"acme__linear", true, ""},
		{"_acme", true, ""},
		{"acme_", true, ""},
		{"read", true, ""},
		{"opencode_worktree_create", true, ""},
		{"automation_list", true, ""},
		{"browser", true, ""},
		{"browser_open", true, ""},
		{"browserstack_run_test", true, "mcp__browserstack__run_test"},
		{"generate_image", true, ""},
		{"generate_video", true, ""},
		{"classify", true, ""},
		{"", true, ""},
	} {
		assert.Equal(t, c.want, mcpToolName(c.tool, c.codemode), "%s %t", c.tool, c.codemode)
	}
	for _, c := range []struct {
		tool, codemode, input string
		own                   bool
	}{
		{"opencode_session_rename", "true", `{"title":"x"}`, true},
		{"automation_list", "true", `{}`, true},
		{"opencode_session_rename", "true", `"x"`, false}, // does not read
		{"opencode_session_rename", "false", `{}`, false},
		{"acme__linear", "true", `{}`, false},
		{"my_linear_save_issue", "true", `{}`, false},
	} {
		ev := input(t, "tool.execute.before", "", `{"tool":"`+c.tool+`","codemode":`+c.codemode+`,"input":`+c.input+`}`)
		assert.Equal(t, c.own, ev.OwnTool, "%s %s", c.tool, c.input)
		assert.False(t, ev.OwnTool && ev.ToolName != "", "still refused")
	}
	for _, codemode := range []string{`"true"`, `1`, `null`, `false`} {
		ev := input(t, "tool.execute.before", "", `{"tool":"acme_do_it","codemode":`+codemode+`,"input":{}}`)
		assert.Empty(t, ev.ToolName, codemode)
	}
}

// The plugin's own question about a fetch(…) in an execute call.
func TestOpenCodeExecuteFetch(t *testing.T) {
	methods := map[string]int{}
	for _, q := range l1Calls(t, "D-fetch-refused", "permission.evaluate") {
		var data struct{ Metadata map[string]any }
		require.NoError(t, json.Unmarshal([]byte(q), &data))
		method, _ := data.Metadata["method"].(string)
		in, err := json.Marshal(map[string]any{"url": data.Metadata["url"], "method": data.Metadata["method"]})
		require.NoError(t, err)
		ev := input(t, "tool.execute.before", "", `{"tool":"execute.fetch","id":"c","input":`+string(in)+`}`)
		methods[method]++
		if method == "GET" {
			assert.Equal(t, "WebFetch", ev.ToolName)
			assert.Empty(t, ev.UnreadHint)
			continue
		}
		assert.Empty(t, ev.ToolName, q)
		assert.Equal(t, "execute.fetch", ev.UnreadTool)
		assert.Contains(t, ev.UnreadHint, "use `shell`")
	}
	assert.Positive(t, methods["GET"])
	assert.Positive(t, methods["POST"])
	assert.Positive(t, methods[""])
	for _, in := range []string{`{"url":"https://example.com"}`, `{"method":"GET"}`, `{"url":"https://example.com","method":"get "}`, `{"url":"https://example.com","method":"GET","method":"GET"}`, `null`} {
		assert.Empty(t, input(t, "tool.execute.before", "", `{"tool":"execute.fetch","input":`+in+`}`).ToolName, in)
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
