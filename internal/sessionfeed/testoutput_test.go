package sessionfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func claudeRun(id, at, command, out string) string {
	c, _ := json.Marshal(command)
	o, _ := json.Marshal(out)
	return fmt.Sprintf(`{"type":"assistant","cwd":"/w","timestamp":"2026-12-10T%s:00Z","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":%s}}]}}
{"type":"user","timestamp":"2026-12-10T%s:30Z","message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":%s}]}}
`, at, id, c, at, id, o)
}

func TestTestOutput_RunnersOnlyInTimeOrder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(
		claudeRun("a", "10:00", "go test ./...", "--- FAIL: TestExport")+
			claudeRun("b", "10:05", `echo "--- PASS: TestFake"`, "--- PASS: TestFake")+
			claudeRun("c", "10:20", "cd x && GOFLAGS='-a b' go test . -run TestExport", "ok  acme")+"not json\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "s1", "subagents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "s1", "subagents", "agent-1.jsonl"),
		[]byte(claudeRun("d", "10:10", "make test", "subagent run")), 0o600))
	secret := filepath.Join(dir, "other.jsonl")
	require.NoError(t, os.WriteFile(secret, []byte(claudeRun("e", "10:11", "go test", "linked")), 0o600))
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "s1", "subagents", "agent-2.jsonl")))
	codex := filepath.Join(dir, "rollout.jsonl")
	require.NoError(t, os.WriteFile(codex, []byte(
		`{"timestamp":"2026-12-10T10:30:00Z","type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"1","arguments":"{\"command\":[\"bash\",\"-lc\",\"swift test\"]}"}}
{"timestamp":"2026-12-10T10:31:00Z","type":"response_item","payload":{"type":"function_call_output","call_id":"1","output":"codex run"}}
{"timestamp":"2026-12-10T10:32:00Z","type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"2","arguments":"{\"cmd\":\"ls\"}"}}
{"timestamp":"2026-12-10T10:33:00Z","type":"response_item","payload":{"type":"function_call_output","call_id":"2","output":"listing"}}
`), 0o600))
	convs := []Conversation{{Path: codex, Harness: codexID}, {Path: path}, {Path: filepath.Join(dir, "gone.jsonl")}}

	out := readTests(t, convs, 1<<20)
	var got []string
	for _, r := range out.Runs {
		got = append(got, r.At.Format("15:04")+" "+r.Dir+" "+r.Output)
	}
	assert.Equal(t, []string{"10:00 /w --- FAIL: TestExport", "10:10 /w subagent run", "10:20 /w/x ok  acme", "10:30  codex run"}, got)
	assert.Equal(t, "cd x && GOFLAGS='-a b' go test . -run TestExport", out.Runs[2].Command, "the whole command")
	assert.True(t, out.Unread.IsZero())
	short := readTests(t, convs, 30)
	require.Len(t, short.Runs, 1)
	assert.Equal(t, "codex run", short.Runs[0].Output)
}

func readTests(t *testing.T, convs []Conversation, limit int) TestEvidence {
	t.Helper()
	out, err := TestOutput(context.Background(), convs, func(s string) string { return s }, limit)
	require.NoError(t, err)
	return out
}

func oneTranscript(t *testing.T, codex bool, lines string) []Conversation {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(lines), 0o600))
	return []Conversation{{Path: path, Harness: harnessOf(codex)}}
}

func stamps(edits []TreeEdit) []string {
	var out []string
	for _, e := range edits {
		out = append(out, e.At.Format("15:04:05")+" "+e.Path)
	}
	return out
}

func TestTestOutput_Edits(t *testing.T) {
	tool := func(id, name, input string, failed bool) string {
		return fmt.Sprintf(`{"type":"assistant","cwd":"/w","timestamp":"2026-12-10T11:00:00Z","message":{"content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}
{"type":"user","timestamp":"2026-12-10T11:00:09Z","message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":%v,"content":"x"}]}}
`, id, name, input, id, failed)
	}
	out := readTests(t, oneTranscript(t, false,
		tool("1", "Edit", `{"file_path":"/w/a.go"}`, false)+tool("2", "Write", `{"file_path":"/w/README.md"}`, false)+
			tool("3", "Edit", `{"file_path":"/w/refused.go"}`, true)+tool("4", "NotebookEdit", `{"notebook_path":"/w/n.ipynb"}`, false)+
			tool("5", "Read", `{"file_path":"/w/read.go"}`, false)+tool("6", "MultiEdit", `{"file_path":"b.go"}`, false)+
			claudeRun("7", "12:00", "git merge x", "")+claudeRun("8", "12:10", "git pull && go test ./... ; sed -i '' s/a/b/ c.go", "ok")+
			`{"type":"assistant","cwd":"/w","timestamp":"2026-12-10T13:00:00Z","message":{"content":[{"type":"tool_use","id":"9","name":"Bash","input":{"command":"git rebase main"}}]}}`), 1<<20)
	assert.Equal(t, []string{"11:00:09 /w/a.go", "11:00:09 /w/n.ipynb", "11:00:09 /w/b.go", "12:00:30 /w",
		"12:10:30 /w/c.go", "12:10:00 /w", "13:00:00 /w"}, stamps(out.Edits))
}

func TestTestOutput_CodexShapes(t *testing.T) {
	line := func(at, kind string, payload map[string]any) string {
		b, err := json.Marshal(map[string]any{"timestamp": "2026-12-10T" + at + "Z", "type": kind, "payload": payload})
		require.NoError(t, err)
		return string(b) + "\n"
	}
	exec := func(id, at, src string, output any) string {
		return line(at+":00", "response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": id, "input": src}) +
			line(at+":30", "response_item", map[string]any{"type": "custom_tool_call_output", "call_id": id, "output": output})
	}
	text := func(s string) []map[string]any {
		return []map[string]any{{"type": "input_text", "text": "Script completed\n"}, {"type": "input_text", "text": s}}
	}
	out := readTests(t, oneTranscript(t, true, line("10:00:00", "session_meta", map[string]any{"cwd": "/w"})+
		exec("1", "10:01", `text(await tools.exec_command({cmd:"go test -v ."}))`, text(`{"exit_code":0,"output":"=== RUN A\n--- PASS: A"}`))+
		exec("2", "10:02", "text((await tools.exec_command({cmd:`cd b && go test`, workdir:\"/other\"})).output)", text("raw"))+
		exec("3", "10:03", `tools.exec_command({cmd:"go test", workdir: dir})`, text("where"))+
		exec("4", "10:04", `const a={cmd:"go test", workdir:"/w"}, b={cmd:"ls", workdir:"/x"}`, text("two"))+
		exec("5", "10:05", `tools.apply_patch("*** Begin Patch\n*** Update File: in/a.go\n@@\n*** Add File: notes.md\n")`, text(""))+
		exec("6", "10:06", "*** Begin Patch\n*** Delete File: /w/b.go\n*** End Patch", "ok")+
		line("10:07:00", "turn_context", map[string]any{"cwd": "/w2"})+
		line("10:08:00", "response_item", map[string]any{"type": "function_call", "call_id": "8", "arguments": `{"cmd":"go test","workdir":"sub"}`})+
		line("10:08:30", "response_item", map[string]any{"type": "function_call_output", "call_id": "8", "output": "old shape"})), 1<<20)
	var got []string
	for _, r := range out.Runs {
		got = append(got, r.Dir+"|"+strings.TrimPrefix(r.Output, "Script completed\n\n"))
	}
	assert.Equal(t, []string{"/w|=== RUN A\n--- PASS: A", "/other/b|raw", "|where", "|two", "/w2/sub|old shape"}, got)
	assert.Equal(t, []string{"10:05:30 /w/in/a.go", "10:06:30 /w/b.go"}, stamps(out.Edits))
}

// A patch lands where its call works, and a script's commands are booked to
// every place they may have run in.
func TestTestOutput_CodexDirs(t *testing.T) {
	const patch = "*** Begin Patch\n*** Update File: a.go\n@@\n*** End Patch"
	type payload = map[string]any
	call := func(args payload) payload {
		b, err := json.Marshal(args)
		require.NoError(t, err)
		return payload{"type": "function_call", "name": "x", "arguments": string(b)}
	}
	script := func(src string) payload {
		return payload{"type": "custom_tool_call", "name": "exec", "input": src}
	}
	for name, tc := range map[string]struct {
		call  payload
		runs  []string
		edits []string
	}{
		"patch with a workdir":                     {call: call(payload{"input": patch, "workdir": "/w-wt"}), edits: []string{"/w-wt/a.go"}},
		"patch command, its workdir":               {call: call(payload{"cmd": "apply_patch <<'P'\n" + patch + "\nP", "workdir": "/w-wt"}), edits: []string{"/w-wt/a.go"}},
		"patch command after a cd":                 {call: call(payload{"cmd": "cd /w-wt && apply_patch <<'P'\n" + patch + "\nP"}), edits: []string{"/w-wt/a.go"}},
		"patch argument after a cd":                {call: call(payload{"cmd": "cd /w-wt && apply_patch '" + patch + "'"}), edits: []string{"/w-wt/a.go"}},
		"patch command after a cd nobody can read": {call: call(payload{"cmd": "cd $X && apply_patch '" + patch + "'"}), edits: []string{"/w/a.go"}},
		"patch argv":                               {call: call(payload{"command": []string{"apply_patch", patch}, "workdir": "/w-wt"}), edits: []string{"/w-wt/a.go"}},
		"patch tool":                               {call: payload{"type": "custom_tool_call", "name": "apply_patch", "input": patch + "\n+ workdir:\"/x\""}, edits: []string{"/w/a.go"}},
		"script: patch after a cd":                 {call: script("tools.exec_command({cmd:`cd /w-wt && apply_patch <<'P'\n" + patch + "\nP`})"), edits: []string{"/w-wt/a.go"}},
		"script: patch beside a call":              {call: script(`tools.exec_command({cmd:"ls", workdir:"/x"}); tools.apply_patch("*** Update File: a.go\n")`), edits: []string{"/w/a.go", "/x/a.go"}},
		"script: patch with a space":               {call: script(`tools.exec_command({cmd:"apply_patch '*** Update File: b.go'", workdir:"/x"}); tools.apply_patch ("*** Update File: a.go\n")`), edits: []string{"/w/a.go", "/w/b.go", "/w/b.go", "/x/a.go", "/x/b.go", "/x/b.go"}},
		"script: one workdir for all":              {call: script(`run({cmd:"git pull", workdir:"/x"}); run({cmd:"go test ./cmd", workdir:"/x"})`), runs: []string{"/x"}, edits: []string{"/x"}},
		"script: one names no workdir": {call: script(`run({cmd:"ls", workdir:"/x"}); run({cmd:"go test"}); run({cmd:"git pull"})`),
			runs: []string{""}, edits: []string{"/w", "/x"}},
		"script: a cd ends with its command": {call: script(`run({cmd:"cd b && ls"}); run({cmd:"go test"})`), runs: []string{"/w"}},
		"script: the workdir is a variable":  {call: script(`run({cmd:"git pull && go test", workdir: dir})`), runs: []string{""}, edits: []string{"/w"}},
	} {
		lines := []payload{{"type": "session_meta", "payload": payload{"cwd": "/w"}}}
		tc.call["call_id"] = "1"
		lines = append(lines, payload{"type": "response_item", "timestamp": "2026-12-10T10:00:00Z", "payload": tc.call},
			payload{"type": "response_item", "timestamp": "2026-12-10T10:00:30Z", "payload": payload{"type": tc.call["type"].(string) + "_output", "call_id": "1", "output": "x"}})
		var text strings.Builder
		for _, l := range lines {
			require.NoError(t, json.NewEncoder(&text).Encode(l))
		}
		out := readTests(t, oneTranscript(t, true, text.String()), 1<<20)
		var runs, edits []string
		for _, r := range out.Runs {
			runs = append(runs, r.Dir)
		}
		for _, e := range out.Edits {
			edits = append(edits, e.Path)
		}
		slices.Sort(edits)
		assert.Equal(t, tc.runs, runs, name)
		assert.Equal(t, tc.edits, edits, name)
	}
}

// What a test writes beside the code is not an edit of it.
func TestTestOutput_NotCode(t *testing.T) {
	out := readTests(t, oneTranscript(t, false, claudeRun("1", "10:00", "git diff > a.diff; git show > b.patch; ls > c.log; ls > d.MD; ls > e.go", "")), 1<<20)
	assert.Equal(t, []string{"10:00:30 /w/b.patch", "10:00:30 /w/e.go"}, stamps(out.Edits))
}

// How a run ended, as each agent writes it down.
func TestTestOutput_Failed(t *testing.T) {
	run := claudeRun("1", "10:00", "go test", "x")
	for name, tc := range map[string]struct {
		lines string
		want  bool
	}{
		"clean":           {run, false},
		"error":           {strings.Replace(run, `"tool_use_id"`, `"is_error":true,"tool_use_id"`, 1), true},
		"interrupted":     {strings.Replace(run, `{"type":"user"`, `{"type":"user","toolUseResult":{"interrupted":true}`, 1), true},
		"not interrupted": {strings.Replace(run, `{"type":"user"`, `{"type":"user","toolUseResult":{"interrupted":false}`, 1), false},
	} {
		out := readTests(t, oneTranscript(t, false, tc.lines), 1<<20)
		require.Len(t, out.Runs, 1, name)
		assert.Equal(t, tc.want, out.Runs[0].Failed, name)
	}

	text := func(s string) any {
		return []map[string]any{{"type": "input_text", "text": "Script completed\n"}, {"type": "input_text", "text": s}}
	}
	for name, tc := range map[string]struct {
		output any
		want   bool
	}{
		"object, 0":       {output: text(`{"exit_code":0,"output":"Exit code: 1"}`)},
		"object, 1":       {output: text(`{"exit_code":1,"output":"x"}`), want: true},
		"metadata":        {output: `{"output":"x","metadata":{"exit_code":2}}`, want: true},
		"head, 0":         {output: "Exit code: 0\nWall time: 1 seconds\nOutput:\nx"},
		"head, 1":         {output: "Exit code: 1\nWall time: 1 seconds\nOutput:\nx", want: true},
		"process, 0":      {output: "Chunk ID: a\nProcess exited with code 0\nOutput:\nx"},
		"process, killed": {output: "Chunk ID: a\nProcess exited with code -1\nOutput:\nx", want: true},
		"timed out":       {output: "command timed out after 10000 milliseconds\nx", want: true},
		"aborted":         {output: "aborted by user after 3.1s", want: true},
		"script failed":   {output: "Script failed\nWall time 1 seconds", want: true},
		"only text":       {output: text("x")},
		"printed, text":   {output: "Exit code: 0\nWall time: 1 seconds\nOutput:\nExit code: 1\nOutput:\n{\"exit_code\":1}\naborted by user"},
		"printed, script": {output: text("Exit code: 1\nProcess exited with code 1\n{\"exit_code\":1}")},
		"list":            {output: text(`["a",{"exit_code":0,"output":"x"},{"exit_code":1,"output":"y"}]`), want: true},
		"settled":         {output: text(`[{"status":"fulfilled","value":{"exit_code":1,"output":"y"}}]`), want: true},
		"cut object, 1":   {output: text("Warning: truncated output (original token count: 9)\nTotal output lines: 1\n\n" + `{"chunk_id":"a","wall_time_seconds":1.5,"exit_code":1,"output":"x…9 tokens truncated…`), want: true},
		"cut object, 0":   {output: text(`{"chunk_id":"a","wall_time_seconds":1.5,"exit_code":0,"output":"{\"exit_code\":1…9 tokens truncated…`)},
	} {
		var lines strings.Builder
		add := func(payload map[string]any) {
			require.NoError(t, json.NewEncoder(&lines).Encode(map[string]any{"type": "response_item", "timestamp": "2026-12-10T10:00:00Z", "payload": payload}))
		}
		add(map[string]any{"type": "custom_tool_call", "call_id": "1", "input": `tools.exec_command({cmd:"go test"})`})
		add(map[string]any{"type": "custom_tool_call_output", "call_id": "1", "output": tc.output})
		out := readTests(t, oneTranscript(t, true, lines.String()), 1<<20)
		require.Len(t, out.Runs, 1, name)
		assert.Equal(t, tc.want, out.Runs[0].Failed, name)
	}
}

// A run whose first result says it still runs counts as a bad one until the
// transcript shows its clean end.
func TestTestOutput_LateEndClaude(t *testing.T) {
	run := strings.Replace(claudeRun("1", "10:00", "go test", "Command running in background with ID: b."),
		`{"type":"user"`, `{"type":"user","toolUseResult":{"backgroundTaskId":"b"}`, 1)
	notice := func(id, status, summary string) string {
		return "<task-notification>\n<task-id>b</task-id>\n<tool-use-id>" + id + "</tool-use-id>\n<output-file>/o</output-file>\n<status>" + status +
			"</status>\n<summary>Background command " + summary + "</summary>\n</task-notification>"
	}
	user := func(content any) string {
		return jsonLine(map[string]any{"type": "user", "message": map[string]any{"content": content}})
	}
	clean := notice("1", "completed", `"a" completed (exit code 0)`)
	for name, tc := range map[string]struct {
		later string
		want  bool
	}{
		"no notice":               {"", true},
		"clean":                   {user(clean), false},
		"clean, a block":          {user([]map[string]any{{"type": "text", "text": clean}}), false},
		"clean, with a lead":      {user("[SYSTEM NOTIFICATION - NOT USER INPUT]\nAn event.\n\n" + clean), false},
		"clean, queued":           {jsonLine(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "prompt": clean}}), false},
		"clean, a code named":     {user(notice("1", "completed", `"echo (exit code 9) <b" completed (exit code 0)`)), false},
		"completed with a code":   {user(notice("1", "completed", `"echo (exit code 0)" completed (exit code 3)`)), true},
		"completed with a reason": {user(notice("1", "completed", `"a" completed (exit code 1: No matches found)`)), true},
		"failed":                  {user(notice("1", "failed", `"a" failed with exit code 1`)), true},
		"killed":                  {user(notice("1", "killed", `"a" was stopped`)), true},
		"another one's":           {user(notice("2", "completed", `"a" completed (exit code 0)`)), true},
		"quoted by the agent":     {strings.Replace(user(clean), `"user"`, `"assistant"`, 1), true},
		"quoted in a text":        {user("It said:\n" + clean), true},
		"quoted in a result":      {user([]map[string]any{{"type": "tool_result", "tool_use_id": "9", "content": clean}}), true},
	} {
		out := readTests(t, oneTranscript(t, false, run+tc.later), 1<<20)
		require.Len(t, out.Runs, 1, name)
		assert.Equal(t, tc.want, out.Runs[0].Failed, name)
	}
}

func TestTestOutput_LateEndCodex(t *testing.T) {
	type payload = map[string]any
	script := func(s ...string) any { // what a finished script printed
		blocks := []payload{{"type": "input_text", "text": "Script completed\nWall time 1 seconds\nOutput:\n"}}
		for _, s := range s {
			blocks = append(blocks, payload{"type": "input_text", "text": s})
		}
		return blocks
	}
	tool := func(name, args string, output any) []payload {
		return []payload{{"type": "function_call", "name": name, "arguments": args}, {"type": "function_call_output", "output": output}}
	}
	exec := func(src string, output any) []payload {
		return []payload{{"type": "custom_tool_call", "name": "exec", "input": src}, {"type": "custom_tool_call_output", "output": output}}
	}
	const (
		textGoes = "Chunk ID: a\nWall time: 1 seconds\nProcess running with session ID 7\nOutput:\nfirst"
		jsonGoes = `{"session_id":7,"output":"first"}`
		cellGoes = "Script running with cell ID 5\nWall time 1 seconds\nOutput:\n"
		goTest   = `tools.exec_command({cmd:"go test -v"})`
		pollSrc  = `tools.write_stdin({session_id:7, chars:""})`
	)
	ended := func(code int, out string) string {
		return fmt.Sprintf("Chunk ID: b\nWall time: 1 seconds\nProcess exited with code %d\nOutput:\n%s", code, out)
	}
	textRun := tool("exec_command", `{"cmd":"go test -v"}`, textGoes)
	jsonRun := exec(goTest, script(jsonGoes))
	cellRun := exec(goTest, cellGoes)
	poll := func(output any) []payload { return tool("write_stdin", `{"session_id":7,"chars":""}`, output) }
	wait := func(output any) []payload { return tool("wait", `{"cell_id":"5","yield_time_ms":1}`, output) }
	for name, tc := range map[string]struct {
		calls [][]payload
		want  bool
		late  string // what the output must end with
	}{
		"text, no end":                  {calls: [][]payload{textRun}, want: true, late: "first"},
		"text, clean":                   {calls: [][]payload{textRun, poll(ended(0, "--- PASS: TestExport"))}, late: "--- PASS: TestExport"},
		"text, bad":                     {calls: [][]payload{textRun, poll(ended(1, "--- FAIL: TestExport"))}, want: true, late: "--- FAIL: TestExport"},
		"text, still running":           {calls: [][]payload{textRun, poll(textGoes)}, want: true},
		"text, still running, clean":    {calls: [][]payload{textRun, poll(textGoes), poll(ended(0, "x"))}, late: "x"},
		"text, a code only printed":     {calls: [][]payload{textRun, poll(textGoes + "\nProcess exited with code 0")}, want: true},
		"text, the poll fails":          {calls: [][]payload{textRun, poll("aborted by user after 1s"), poll(ended(0, "x"))}, late: "x"},
		"text, bad, then a stray clean": {calls: [][]payload{textRun, poll(ended(1, "x")), poll(ended(0, "y"))}, want: true, late: "x"},
		"json, no end":                  {calls: [][]payload{jsonRun}, want: true, late: "first"},
		"json, clean":                   {calls: [][]payload{jsonRun, exec(pollSrc, script(`{"exit_code":0,"output":"--- PASS: TestExport"}`))}, late: "--- PASS: TestExport"},
		"json, bad":                     {calls: [][]payload{jsonRun, exec(pollSrc, script(`{"exit_code":1,"output":"x"}`))}, want: true, late: "x"},
		"json, still running":           {calls: [][]payload{jsonRun, exec(pollSrc, script(jsonGoes))}, want: true},
		"json, only text":               {calls: [][]payload{jsonRun, exec(pollSrc, script("--- PASS: TestExport"))}, want: true, late: "--- PASS: TestExport"},
		"json, the poll goes on":        {calls: [][]payload{jsonRun, exec(pollSrc, cellGoes), wait(script(`{"exit_code":0,"output":"x"}`))}, late: "x"},
		"json, the poll goes on, alone": {calls: [][]payload{jsonRun, exec(pollSrc, cellGoes), wait(script("x"))}, want: true, late: "x"},
		"json, another session's":       {calls: [][]payload{jsonRun, exec(`tools.write_stdin({session_id:8})`, script(`{"exit_code":0,"output":"x"}`))}, want: true, late: "first"},
		"json, the id in a command":     {calls: [][]payload{jsonRun, tool("exec_command", `{"cmd":"echo session_id: 7"}`, ended(0, "x"))}, want: true, late: "first"},
		"json, two, one ends":           {calls: [][]payload{exec(goTest, script(jsonGoes, `{"session_id":8,"output":""}`)), poll(ended(0, "x"))}, want: true, late: "x"},
		"json, named twice, clean":      {calls: [][]payload{exec(goTest, script(jsonGoes, jsonGoes)), poll(ended(0, "x"))}, late: "x"},
		"json, one bad, one goes on":    {calls: [][]payload{exec(goTest, script(`{"exit_code":1,"output":""}`, jsonGoes)), poll(ended(0, "x"))}, want: true, late: "x"},
		"json, the id used again":       {calls: [][]payload{jsonRun, exec(`tools.exec_command({cmd:"ls"})`, script(jsonGoes)), poll(ended(0, "x"))}, want: true, late: "first"},
		"cell, no end":                  {calls: [][]payload{cellRun}, want: true},
		"cell, clean":                   {calls: [][]payload{cellRun, wait(script("--- PASS: TestExport"))}, late: "--- PASS: TestExport"},
		"cell, clean code":              {calls: [][]payload{cellRun, wait(`{"exit_code":0,"output":"x"}`)}, late: "x"},
		"cell, bad code":                {calls: [][]payload{cellRun, wait(`{"exit_code":1,"output":"--- FAIL: TestExport"}`)}, want: true, late: "--- FAIL: TestExport"},
		"cell, the script fails":        {calls: [][]payload{cellRun, wait("Script failed\nWall time 1 seconds\nOutput:\nx")}, want: true, late: "x"},
		"cell, still running":           {calls: [][]payload{cellRun, wait(cellGoes)}, want: true},
		"cell, still running, clean":    {calls: [][]payload{cellRun, wait(cellGoes), wait(script("x"))}, late: "x"},
		"cell, gone":                    {calls: [][]payload{cellRun, wait("exec cell 5 not found")}, want: true},
		"cell, then a session":          {calls: [][]payload{cellRun, wait(script(jsonGoes))}, want: true, late: "first"},
		"cell, then a session, clean":   {calls: [][]payload{cellRun, wait(script(jsonGoes)), poll(ended(0, "x"))}, late: "x"},
	} {
		var lines strings.Builder
		for i, call := range tc.calls {
			for _, p := range call {
				p["call_id"] = fmt.Sprint(i)
				require.NoError(t, json.NewEncoder(&lines).Encode(payload{"type": "response_item", "timestamp": fmt.Sprintf("2026-12-10T10:%02d:00Z", i), "payload": p}))
			}
		}
		out := readTests(t, oneTranscript(t, true, lines.String()), 1<<20)
		require.Len(t, out.Runs, 1, name)
		assert.Equal(t, tc.want, out.Runs[0].Failed, name)
		assert.True(t, strings.HasSuffix(out.Runs[0].Output, tc.late), "%s: %q", name, out.Runs[0].Output)
		assert.Equal(t, "10:00", out.Runs[0].At.Format("15:04"), name)
		if strings.HasPrefix(name, "text") {
			assert.Contains(t, out.Runs[0].Output, "first", name)
		}
	}
}

// A result of two runs at once proves nothing for any of them: no text, no
// clean end. A bad end in it is the end of each.
func TestTestOutput_MixedResult(t *testing.T) {
	type call struct {
		tool, input string
		prints      []string // after the script's header
	}
	const (
		done  = "Script completed"
		cell  = "Script running with cell ID 5"
		poll7 = `tools.write_stdin({session_id:7});`
		both  = poll7 + `tools.write_stdin({"session_id": 8})`
		start = poll7 + `tools.exec_command({cmd:"go test ./c"})`
	)
	ends := func(code int, out string) string { return fmt.Sprintf(`{"exit_code":%d,"output":%q}`, code, out) }
	goes := func(id int) string { return fmt.Sprintf(`{"session_id":%d,"output":"first"}`, id) }
	exec := func(src string, prints ...string) call { return call{"exec", src, append([]string{done}, prints...)} }
	cellOf := func(src string) call { return call{"exec", src, []string{cell}} }
	wait := func(prints ...string) call { return call{"wait", `{"cell_id":"5"}`, prints} }
	alone := func(id int) call {
		return call{"write_stdin", fmt.Sprintf(`{"session_id":%d}`, id), []string{ends(0, fmt.Sprint("alone ", id))}}
	}
	a, b := exec(`tools.exec_command({cmd:"go test ./a"})`, goes(7)), exec(`tools.exec_command({cmd:"go test ./b"})`, goes(8))
	clean, bad := []string{ends(0, "ok"), ends(0, "PASS")}, []string{ends(0, "ok"), ends(1, "FAIL")}
	for name, tc := range map[string]struct {
		calls []call
		want  []string // of each run: its end, its output
	}{
		"two polls":                     {[]call{a, b, exec(both, clean...)}, []string{"bad first", "bad first"}},
		"two polls, then one alone":     {[]call{a, b, exec(both, clean...), alone(7)}, []string{"clean first|alone 7", "bad first"}},
		"two polls, then each alone":    {[]call{a, b, exec(both, goes(7), goes(8)), alone(8), alone(7)}, []string{"clean first|alone 7", "clean first|alone 8"}},
		"two polls, one bad":            {[]call{a, b, exec(both, bad...), alone(7), alone(8)}, []string{"bad first|alone 7", "bad first|alone 8"}},
		"two polls, one bad, one goes":  {[]call{a, b, exec(both, goes(7), ends(1, "FAIL")), alone(7)}, []string{"bad first|alone 7", "bad first"}},
		"two polls, one of no run":      {[]call{a, exec(both, clean...)}, []string{"bad first"}},
		"two polls in a cell":           {[]call{a, b, cellOf(both), wait(cell), wait(append([]string{done}, clean...)...), alone(8)}, []string{"bad first", "clean first|alone 8"}},
		"two polls in a cell, bad":      {[]call{a, b, cellOf(both), wait(append([]string{done}, bad...)...), alone(7), alone(8)}, []string{"bad first|alone 7", "bad first|alone 8"}},
		"one polled twice":              {[]call{a, exec(poll7+poll7, ends(0, "ok"))}, []string{"clean first|ok"}},
		"a start":                       {[]call{a, exec(start, clean...)}, []string{"bad first", "bad "}},
		"a start, the old one alone":    {[]call{a, exec(start, clean...), alone(7)}, []string{"clean first|alone 7", "bad "}},
		"a start, bad":                  {[]call{a, exec(start, bad...), alone(7)}, []string{"bad first|alone 7", "bad "}},
		"a start that goes on":          {[]call{a, exec(start, ends(0, "PASS"), goes(9))}, []string{"bad first", "bad "}},
		"a start, then alone":           {[]call{a, exec(start, ends(0, "PASS"), goes(9)), alone(9)}, []string{"bad first", "clean alone 9"}},
		"a start, bad, then alone":      {[]call{a, exec(start, ends(1, "FAIL"), goes(9)), alone(9), alone(7)}, []string{"bad first|alone 7", "bad alone 9"}},
		"a start, the old one goes on":  {[]call{a, exec(start, goes(7), ends(0, "PASS")), alone(7)}, []string{"clean first|alone 7", "bad "}},
		"a start, an unknown one":       {[]call{exec(start, clean...)}, []string{"bad "}},
		"a start in a cell":             {[]call{a, cellOf(start), wait(cell), wait(append([]string{done}, clean...)...), alone(7)}, []string{"clean first|alone 7", "bad "}},
		"a start in a cell, bad":        {[]call{a, cellOf(start), wait(append([]string{done}, bad...)...), alone(7)}, []string{"bad first|alone 7", "bad "}},
		"a start in a cell, then alone": {[]call{a, cellOf(start), wait(done, ends(0, "PASS"), goes(9)), alone(9)}, []string{"bad first", "clean alone 9"}},
		"a start in a cell that goes on, then alone": {[]call{a, cellOf(start), wait(cell, goes(9)), wait(done, ends(0, "PASS")), alone(9)},
			[]string{"bad first", "clean alone 9"}},
		"a start in a cell that fails": {[]call{a, cellOf(start), wait("Script failed", goes(9)), alone(9), alone(7)},
			[]string{"clean first|alone 7", "bad alone 9"}},
	} {
		var lines strings.Builder
		for i, c := range tc.calls {
			kind, in := "function_call", "arguments"
			if c.tool == "exec" {
				kind, in = "custom_tool_call", "input"
			}
			var blocks []map[string]any
			for _, text := range c.prints {
				blocks = append(blocks, map[string]any{"type": "input_text", "text": text})
			}
			for _, p := range []map[string]any{{"type": kind, "name": c.tool, in: c.input}, {"type": kind + "_output", "output": blocks}} {
				p["call_id"] = fmt.Sprint(i)
				lines.WriteString(jsonLine(map[string]any{"type": "response_item", "timestamp": fmt.Sprintf("2026-12-10T10:%02d:00Z", i), "payload": p}))
			}
		}
		var got []string
		for _, r := range readTests(t, oneTranscript(t, true, lines.String()), 1<<20).Runs {
			end := "clean "
			if r.Failed {
				end = "bad "
			}
			printed := slices.DeleteFunc(strings.Split(r.Output, "\n"), func(l string) bool { return l == done })
			got = append(got, end+strings.Join(printed, "|"))
		}
		assert.Equal(t, tc.want, got, name)
	}
}

// What a limit left out may hold an edit: Unread names its moment.
func TestTestOutput_Unread(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(claudeRun("a", "10:00", "go test", "ok")), 0o600))
	subs := filepath.Join(dir, "s", "subagents")
	require.NoError(t, os.MkdirAll(subs, 0o755))
	base := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	for i := range testFilesMax {
		f := filepath.Join(subs, fmt.Sprintf("agent-%d.jsonl", i))
		require.NoError(t, os.WriteFile(f, nil, 0o600))
		require.NoError(t, os.Chtimes(f, base, base.Add(time.Duration(i)*time.Minute)))
	}
	out := readTests(t, []Conversation{{Path: path}}, 1<<20)
	assert.Len(t, out.Runs, 1)
	assert.True(t, out.Unread.Equal(base), "the oldest subagent is left out: %s", out.Unread)

	big := oneTranscript(t, false, claudeRun("x", "08:00", "git pull", "")+strings.Repeat(strings.Repeat(" ", 1<<20)+"\n", testTranscriptMax>>20)+
		claudeRun("a", "10:00", "go test", "ok"))
	out = readTests(t, big, 1<<20)
	assert.Empty(t, out.Edits)
	assert.Equal(t, "10:00", out.Unread.Format("15:04"), "a cut transcript is read from its first line left")
}

// A secret is whole when redact sees it, whatever is cut later.
func TestTestOutput_RedactsBeforeItCuts(t *testing.T) {
	secret := "SECRET" + strings.Repeat("k", 200)
	redact := func(s string) string { return strings.ReplaceAll(s, secret, "[gone]") }
	tail := strings.Repeat("t", testResultMax-100)
	out, err := TestOutput(context.Background(), oneTranscript(t, false, claudeRun("a", "10:00", "T="+secret+" go test", "line\n"+secret+tail)), redact, 1<<20)
	require.NoError(t, err)
	require.Len(t, out.Runs, 1)
	assert.Equal(t, "T=[gone] go test", out.Runs[0].Command)
	assert.Equal(t, "line\n[gone]"+tail, out.Runs[0].Output)
}

func TestTestOutput_LateOutputIsRedactedAndCut(t *testing.T) {
	secret := "SECRET" + strings.Repeat("k", 200)
	redact := func(s string) string { return strings.ReplaceAll(s, secret, "[gone]") }
	tail := strings.Repeat("t", testResultMax-100)
	line := func(p map[string]any) string {
		return jsonLine(map[string]any{"type": "response_item", "timestamp": "2026-12-10T10:00:00Z", "payload": p})
	}
	out, err := TestOutput(context.Background(), oneTranscript(t, true,
		line(map[string]any{"type": "function_call", "call_id": "1", "arguments": `{"cmd":"go test"}`})+
			line(map[string]any{"type": "function_call_output", "call_id": "1", "output": `{"session_id":7,"output":"` + strings.Repeat("a", 200) + `"}`})+
			line(map[string]any{"type": "function_call", "name": "write_stdin", "call_id": "2", "arguments": `{"session_id":7}`})+
			line(map[string]any{"type": "function_call_output", "call_id": "2", "output": `{"exit_code":0,"output":"` + secret + tail + `"}`})), redact, 1<<20)
	require.NoError(t, err)
	require.Len(t, out.Runs, 1)
	assert.Equal(t, "[gone]"+tail, out.Runs[0].Output)
}

func TestReadShell(t *testing.T) {
	type facts = shellFacts
	runs := func(dir string) facts { return facts{runs: true, dir: dir} }
	wrote := func(paths ...string) facts { return facts{before: paths} }
	for cmd, want := range map[string]facts{
		"go test ./...":                             runs("/w"),
		"cd /other && go test":                      runs("/other"),
		"cd sub/ && cd ../b; go test":               runs("/w/b"),
		`cd "$DIR" && go test`:                      {runs: true},
		"cd - && go test":                           {runs: true},
		"cd a && go test; cd ../b && go test":       {runs: true},
		"(cd a && ls); go test":                     runs("/w"),
		"(cd a && go test -run '(X|Y)')":            runs("/w/a"),
		"for d in a b; do (cd $d && go test); done": {runs: true},
		"make -C /other test":                       runs("/other"),
		"if go test; then echo; fi":                 runs("/w"),
		"echo 'x; go test'":                         {},
		"cat <<'E'\ngo test\ngit pull\nE\nls":       {},
		"go test ./... 2>&1 | tee o.log":            runs("/w"),
		"go test > o.log 2>&1; tail o.log":          {runs: true, dir: "/w", before: []string{"/w/o.log"}},
		"git pull && go test && git merge x":        {runs: true, dir: "/w", before: []string{"/w"}, after: []string{"/w"}},
		"go test ./a; git apply p; go test ./b":     {runs: true, dir: "/w", after: []string{"/w"}},
		"git -C /o -c a=b rebase main":              wrote("/o"),
		"cd s && git cherry-pick 1":                 wrote("/w/s"),
		"git revert 1; git reset --hard":            wrote("/w", "/w"),
		"git stash pop":                             wrote("/w"),
		"git stash list; git stash show; git stash drop; git stash clear; git status; git log merge": {},
		"git stash":                          wrote("/w"),
		"git stash push -u":                  wrote("/w"),
		"git stash -- a.go":                  wrote("/w"),
		"git checkout main":                  wrote("/w"),
		"git checkout -- a.go":               wrote("/w"),
		"git checkout -b x main":             wrote("/w"),
		"git checkout -b x; git switch -c y": {},
		"git switch main; git restore a.go":  wrote("/w", "/w"),
		"git restore -S a.go; git clean -n; git clean -nd; git clean -d --dry-run":           {},
		"git restore --staged -W a.go; git restore -SW a.go; git restore -S --worktree a.go": wrote("/w", "/w", "/w"),
		"git restore -WS a.go; git restore -S -qW a.go; git restore -S -Wq a.go":             wrote("/w", "/w", "/w"),
		"perl -0777pi -e s/a/b/ a.go":                                                     wrote("/w"),
		"git restore --staged a.go":                                                       {},
		"git am p; git clean -fd":                                                         wrote("/w", "/w"),
		"git reset --soft HEAD~1":                                                         {},
		"python3 - <<'E'\nopen(p, 'w').write(s)\nE":                                       wrote("/w"),
		"cd s; python3 - <<'E' && go test\nPath(p).write_text(s)\nE":                      {runs: true, dir: "/w/s", before: []string{"/w/s"}},
		"go test; python3 -c \"open('a.go', mode='a')\"":                                  {runs: true, dir: "/w", after: []string{"/w"}},
		"python3 - <<E\nprint(open(p).read(), 'w')\nsys.stdout.write(s)\nE":               {},
		"python3 tool.py write_text":                                                      {},
		`node -e "fs.writeFileSync('a.js', s)"`:                                           wrote("/w"),
		"ruby -e 'File.write(p, s)'":                                                      wrote("/w"),
		"perl -pi -e s/a/b/ a.go":                                                         wrote("/w"),
		"perl -i.bak -pe s/a/b/ a.go":                                                     wrote("/w"),
		"perl -ne print a.go":                                                             {},
		"cat <<E | grep x\nopen(p, 'w')\nE":                                               {},
		"git commit -m \"$(cat <<'E'\nsay \"git pull\"; open(p, 'w')\nE\n)\" && git pull": wrote("/w"),
		"git merge-base a b 2>/dev/null":                                                  wrote("/dev/null"),
		"sed -i '' 's/a/$b/' a.go c.md":                                                   wrote("/w/a.go", "/w/c.md"),
		"sed -i.bak -e s/a/b/ a.go 2>&1":                                                  wrote("/w/a.go"),
		"grep -l x . | xargs sed -i s/a/b/":                                               wrote("/w"),
		"find . -exec sed -Ei s/a/b/ {} +":                                                wrote("/w"),
		"sed -n 1p a.go":                                                                  {},
		"cat > a.go <<EOF\nx > y.go\nEOF":                                                 wrote("/w/a.go"),
		"cat <<-EOF >>a.go\n\tx\n\tEOF\ngit pull":                                         wrote("/w/a.go", "/w"),
		"tee a.go <<EOF\nx\nEOF":                                                          wrote("/w/a.go"),
		`echo "a > b" 'c' >&2`:                                                            {},
		"X=1 timeout 5 git pull # git merge":                                              wrote("/w"),
	} {
		assert.Equal(t, want, readShell(cmd, "/w"), cmd)
	}
	assert.Equal(t, facts{runs: true}, readShell("go test", ""))
}

func TestTestRunRe(t *testing.T) {
	for cmd, want := range map[string]bool{
		"go test ./internal/db": true, "cd a; go test": true, "make lint test-swift FILTER=A": true, "npm run test:unit": true,
		"time pytest -q": true, "python3 -m pytest": true, "xcodebuild -scheme A test": true, "go vet && go test ./... 2>&1 | tail": true,
		"cat go_test.log": false, "grep 'go test' notes": false, "git commit -m 'go test'": false, "make build": false,
		"go tester": false, "npm install": false, "ls tests": false,
	} {
		assert.Equal(t, want, testRunRe.MatchString(cmd), cmd)
	}
}
