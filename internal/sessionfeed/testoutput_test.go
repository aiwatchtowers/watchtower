package sessionfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	convs := []Conversation{{Path: codex, Codex: true}, {Path: path}, {Path: filepath.Join(dir, "gone.jsonl")}}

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
	return []Conversation{{Path: path, Codex: codex}}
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
		"git stash; git status; git log merge":      {},
		"git merge-base a b 2>/dev/null":            wrote("/dev/null"),
		"sed -i '' 's/a/$b/' a.go c.md":             wrote("/w/a.go", "/w/c.md"),
		"sed -i.bak -e s/a/b/ a.go 2>&1":            wrote("/w/a.go"),
		"grep -l x . | xargs sed -i s/a/b/":         wrote("/w"),
		"find . -exec sed -Ei s/a/b/ {} +":          wrote("/w"),
		"sed -n 1p a.go":                            {},
		"cat > a.go <<EOF\nx > y.go\nEOF":           wrote("/w/a.go"),
		"cat <<-EOF >>a.go\n\tx\n\tEOF\ngit pull":   wrote("/w/a.go", "/w"),
		"tee a.go <<EOF\nx\nEOF":                    wrote("/w/a.go"),
		`echo "a > b" 'c' >&2`:                      {},
		"X=1 timeout 5 git pull # git merge":        wrote("/w"),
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
