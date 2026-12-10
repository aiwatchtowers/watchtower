package sessionfeed

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func claudeRun(id, at, command, out string) string {
	c, _ := json.Marshal(command)
	o, _ := json.Marshal(out)
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-10T%s:00Z","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":%s}}]}}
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

	out, err := TestOutput(convs, 1<<20)
	require.NoError(t, err)
	last := -1
	for _, want := range []string{"FAIL: TestExport", "subagent run", "ok  acme", "codex run"} {
		i := strings.Index(out, want)
		assert.Greater(t, i, last, "%s in %s", want, out)
		last = i
	}
	for _, no := range []string{"TestFake", "listing", "linked"} {
		assert.NotContains(t, out, no)
	}
	short, err := TestOutput(convs, 60)
	require.NoError(t, err)
	assert.Contains(t, short, "codex run")
	assert.NotContains(t, short, "FAIL")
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
