package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// Which runs count: the last word on TestExport is a pass an hour ago, in the
// goal's folder, unless the case says otherwise.
func TestJudge_TestRunMustBeCurrentAndOurs(t *testing.T) {
	const pass = "--- PASS: TestExport (0.01s)"
	for name, tc := range map[string]struct {
		arrange func(e *judgeEnv)
		want    string
	}{
		"as it is":                           {func(*judgeEnv) {}, "met"},
		"edited after it":                    {func(e *judgeEnv) { e.edited(-30, filepath.Join(e.dir, "export/export.go")) }, "open"},
		"the tree merged into after it":      {func(e *judgeEnv) { e.edited(-30, e.dir) }, "open"},
		"edited before it":                   {func(e *judgeEnv) { e.edited(-90, e.dir) }, "met"},
		"edited, then run again":             {func(e *judgeEnv) { e.edited(-30, e.dir); e.ran(-20, e.dir, "go test -v .", pass) }, "met"},
		"only committed after it":            {func(e *judgeEnv) { e.addFile("export/more.go", "More") }, "met"},
		"another checkout edited":            {func(e *judgeEnv) { e.edited(-30, e.t.TempDir()) }, "met"},
		"transcripts after it are unread":    {func(e *judgeEnv) { e.tests.Unread = e.clock.Add(-30 * time.Minute) }, "open"},
		"only older ones are unread":         {func(e *judgeEnv) { e.tests.Unread = e.clock.Add(-90 * time.Minute) }, "met"},
		"in another repository":              {func(e *judgeEnv) { e.tests.Runs[0].Dir = e.t.TempDir() }, "open"},
		"in a folder that only starts alike": {func(e *judgeEnv) { e.tests.Runs[0].Dir = e.dir + "-old" }, "open"},
		"nobody knows where":                 {func(e *judgeEnv) { e.tests.Runs[0].Dir = "" }, "open"},
		"in a subfolder":                     {func(e *judgeEnv) { e.tests.Runs[0].Dir = filepath.Join(e.dir, "export") }, "met"},
		"in another worktree": {func(e *judgeEnv) {
			wt := filepath.Join(e.t.TempDir(), "wt")
			e.git("worktree", "add", "-q", "-b", "side", wt)
			e.tests.Runs[0].Dir = wt
			e.edited(-30, e.dir)
		}, "met"},
		"in a worktree inside the folder, edited there": {func(e *judgeEnv) {
			wt := filepath.Join(e.dir, ".wt", "a")
			e.git("worktree", "add", "-q", "-b", "side", wt)
			e.tests.Runs[0].Dir = wt
			e.edited(-30, filepath.Join(wt, "a.go"))
			e.ran(-70, e.dir, "go test", "")
		}, "open"},
		"in the session's worktree, gone since": {func(e *judgeEnv) {
			gone := filepath.Join(e.t.TempDir(), "gone")
			e.exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, gone, e.session)
			e.tests.Runs[0].Dir = filepath.Join(gone, "sub")
		}, "met"},
		"failed later":  {func(e *judgeEnv) { e.ran(-20, e.dir, "go test .", "--- FAIL: TestExport (0.01s)") }, "open"},
		"skipped later": {func(e *judgeEnv) { e.ran(-20, e.dir, "go test .", "--- SKIP: TestExport (0.01s)") }, "open"},
		"began later and never ended": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test -v .", "=== RUN   TestExport\npanic: boom")
		}, "open"},
		"named later without a status": {func(e *judgeEnv) { e.ran(-20, e.dir, "go test .", "TestExport left a file") }, "open"},
		"timed out later": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test .", "panic: test timed out after 10m0s\n\trunning tests:\n\t\tTestExport (10m0s)")
		}, "open"},
		"failed later, as JSON": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test -json .", `{"Action":"fail","Package":"acme/export","Test":"TestExport","Elapsed":0}`)
		}, "open"},
		"a bad later run that names nothing": {func(e *judgeEnv) { e.ran(-20, e.dir, "go test .", "x"); e.failed() }, "open"},
		"a bad later run in a subfolder": {func(e *judgeEnv) {
			e.ran(-20, filepath.Join(e.dir, "export"), "go test .", "x")
			e.failed()
		}, "open"},
		"a bad later run of nothing to run": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test .", "ok  \tacme/TestExport\t0.1s [no tests to run]")
			e.failed()
		}, "open"},
		"a bad later run in another checkout": {func(e *judgeEnv) {
			wt := filepath.Join(e.t.TempDir(), "wt")
			e.git("worktree", "add", "-q", "-b", "side", wt)
			e.ran(-20, wt, "go test .", "x")
			e.failed()
		}, "met"},
		"a bad later run, then a pass": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test .", "x")
			e.failed()
			e.ran(-10, e.dir, "go test -v .", pass)
		}, "met"},
		"a bad run before it": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test .", "x")
			e.failed()
			e.tests.Runs[0], e.tests.Runs[1] = e.tests.Runs[1], e.tests.Runs[0]
		}, "met"},
		"passed while another failed":     {func(e *judgeEnv) { e.failed() }, "met"},
		"a clean later run of others":     {func(e *judgeEnv) { e.ran(-20, e.dir, "go test ./other", "ok  \tacme/other\t0.1s") }, "met"},
		"a log written after it":          {func(e *judgeEnv) { e.edited(-30, filepath.Join(e.dir, ".superpowers/sdd/x.txt")) }, "met"},
		"the CI edited after it":          {func(e *judgeEnv) { e.edited(-30, filepath.Join(e.dir, ".github/workflows/ci.yml")) }, "open"},
		"a dot file edited after it":      {func(e *judgeEnv) { e.edited(-30, filepath.Join(e.dir, ".golangci.yml")) }, "open"},
		"a build setting edited after it": {func(e *judgeEnv) { e.edited(-30, filepath.Join(e.dir, ".cargo/config.toml")) }, "open"},
		"in a worktree that is gone":      {func(e *judgeEnv) { e.tests.Runs[0].Dir = filepath.Join(e.dir, ".worktrees/gone") }, "open"},
		"a later run of other tests":      {func(e *judgeEnv) { e.ran(-20, e.dir, "go test .", "--- FAIL: TestOther (0s)") }, "met"},
		"named only in a later command": {func(e *judgeEnv) {
			e.ran(-20, e.dir, "go test -run TestExport . > o.log", "")
		}, "met"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newJudgeEnv(t)
			tc.arrange(e)
			e.says(e.mark(0, "met", "seen", ev{Kind: "test", Ref: "TestExport"}), e.mark(1, "open", ""))
			require.NoError(t, e.pass())
			assert.Equal(t, tc.want, e.goal().Criteria[0].Verdict)
		})
	}
}

// codexLog writes a Codex transcript, a line a minute from an hour ago.
type codexLog struct {
	e    *judgeEnv
	text strings.Builder
	at   time.Time
}

func newCodexLog(e *judgeEnv) *codexLog {
	l := &codexLog{e: e, at: e.clock.Add(-time.Hour)}
	l.add("session_meta", map[string]any{"cwd": e.dir})
	return l
}

func (l *codexLog) add(kind string, payload map[string]any) {
	l.at = l.at.Add(time.Minute)
	require.NoError(l.e.t, json.NewEncoder(&l.text).Encode(map[string]any{"type": kind, "timestamp": l.at, "payload": payload}))
}

func (l *codexLog) call(id, name, args, output string) {
	l.add("response_item", map[string]any{"type": "function_call", "name": name, "call_id": id, "arguments": args})
	l.add("response_item", map[string]any{"type": "function_call_output", "call_id": id, "output": output})
}

// script is a call that runs src; each of prints is a block of its result.
func (l *codexLog) script(id, src string, prints ...string) {
	blocks := []map[string]any{{"type": "input_text", "text": "Script completed\n"}}
	for _, p := range prints {
		blocks = append(blocks, map[string]any{"type": "input_text", "text": p})
	}
	l.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": id, "input": src})
	l.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": id, "output": blocks})
}

// verdict is the judge's on TestExport, which the model says it saw pass.
func (l *codexLog) verdict() string {
	e := l.e
	path := filepath.Join(e.t.TempDir(), "rollout.jsonl")
	require.NoError(e.t, os.WriteFile(path, []byte(l.text.String()), 0o600))
	var err error
	e.tests, err = sessionfeed.TestOutput(context.Background(), []sessionfeed.Conversation{{Path: path, Harness: harness.ID(agentkind.Codex)}}, func(s string) string { return s }, 1<<20)
	require.NoError(e.t, err)
	e.says(e.mark(0, "met", "seen", ev{Kind: "test", Ref: "TestExport"}), e.mark(1, "open", ""))
	require.NoError(e.t, e.pass())
	return e.goal().Criteria[0].Verdict
}

// A run that went on after its first result and ended badly, read from the
// transcript: its output names no test, and the pass before it is over.
func TestJudge_LateBadEndEndsAnOlderPass(t *testing.T) {
	for code, want := range map[string]string{"0": "met", "1": "open"} {
		l := newCodexLog(newJudgeEnv(t))
		l.call("1", "exec_command", `{"cmd":"go test -v ."}`, "Process exited with code 0\nOutput:\n--- PASS: TestExport (0.01s)")
		l.call("2", "exec_command", `{"cmd":"go test ."}`, "Process running with session ID 7\nOutput:\n")
		l.call("3", "write_stdin", `{"session_id":7}`, "Process exited with code "+code+"\nOutput:\nx")
		assert.Equal(t, want, l.verdict(), "exit code %s", code)
	}
}

// One script's result holds two runs: the pass in it may be the wrong one's.
func TestJudge_MixedResultProvesNothing(t *testing.T) {
	const (
		pass   = `{"exit_code":0,"output":"--- PASS: TestExport (0.01s)"}`
		others = `{"exit_code":0,"output":"ok  \tacme/b\t0.1s"}`
		goes   = "Process running with session ID "
	)
	for name, tc := range map[string]struct {
		arrange func(l *codexLog)
		want    string
	}{
		"polled alone": {func(l *codexLog) {
			l.call("1", "exec_command", `{"cmd":"go test -v ./b"}`, goes+"7")
			l.script("2", `tools.write_stdin({session_id:7})`, pass)
		}, "met"},
		"polled with another checkout's": {func(l *codexLog) {
			l.call("1", "exec_command", `{"cmd":"go test -v ./a","workdir":"`+l.e.t.TempDir()+`"}`, goes+"8")
			l.call("2", "exec_command", `{"cmd":"go test ./b"}`, goes+"7")
			l.script("3", `tools.write_stdin({session_id:7}); tools.write_stdin({session_id:8})`, others, pass)
		}, "open"},
		"polled by a script that starts one, after an edit": {func(l *codexLog) {
			l.call("1", "exec_command", `{"cmd":"go test -v ./a"}`, goes+"7")
			l.call("2", "exec_command", `{"cmd":"sed -i s/a/b/ export/export.go"}`, "Process exited with code 0")
			l.script("3", `tools.write_stdin({session_id:7}); tools.exec_command({cmd:"go test ./b"})`, pass, others)
		}, "open"},
		"a start in a mixed result ends an older pass": {func(l *codexLog) {
			l.call("1", "exec_command", `{"cmd":"go test -v ./a"}`, "Process exited with code 0\nOutput:\n--- PASS: TestExport (0.01s)")
			l.script("2", `tools.write_stdin({session_id:7}); tools.exec_command({cmd:"go test ./b"})`, others, others)
		}, "open"},
	} {
		l := newCodexLog(newJudgeEnv(t))
		tc.arrange(l)
		assert.Equal(t, tc.want, l.verdict(), name)
	}
}

// Jest's short report has no mark on the line that names the failed test.
func TestTestEvidence_NamedWithoutAStatusEndsThePass(t *testing.T) {
	runs := []currentRun{{TestRun: sessionfeed.TestRun{Output: "  ✓ returns 404 (3 ms)"}}, {TestRun: sessionfeed.TestRun{Output: "  ● api › returns 404\n\n    expected 404"}}}
	assert.False(t, testEvidence(runs, "returns 404", true))
}

// pytest's progress line names a file, not the test called like it.
func TestTestEvidence_ProgressLineIsNeutral(t *testing.T) {
	runs := []currentRun{{TestRun: sessionfeed.TestRun{Output: "tests/test_export.py::test_export PASSED"}}, {TestRun: sessionfeed.TestRun{Output: "tests/test_export.py ...... [ 50%]"}}}
	assert.True(t, testEvidence(runs, "test_export", true))
}

// A run that matches no test of a package does not undo the package's pass.
func TestTestEvidence_NoTestsToRunIsNeutral(t *testing.T) {
	runs := []currentRun{{TestRun: sessionfeed.TestRun{Output: "ok  \tacme/export\t0.1s"}}, {TestRun: sessionfeed.TestRun{Output: "ok  \tacme/export\t0.1s [no tests to run]"}}}
	assert.True(t, testEvidence(runs, "acme/export", true))
}

// Without the transcripts nothing says which tests hold: the run fails and
// comes back, it is not judged on less.
func TestJudge_UnreadableTestOutputFails(t *testing.T) {
	e := newJudgeEnv(t)
	deps := e.deps()
	deps.TestOutput = func(context.Context, []int64) (sessionfeed.TestEvidence, error) {
		return e.tests, errors.New("disk died")
	}
	require.Error(t, RunDueJudges(context.Background(), deps, e.clock))
	assert.Empty(t, e.users, "no call is spent")
	g := e.goal()
	assert.Equal(t, 1, g.JudgeFailures)
	assert.NotNil(t, g.JudgeDueAt)
}

func TestTestEvidence(t *testing.T) {
	const cmd = "go test -v ."
	for _, tc := range []struct {
		name, command, output string
		met, named            bool
	}{
		{"TestA", cmd, "--- PASS: TestA (0.00s)", true, true},
		{"TestA", cmd, "    --- PASS: TestA (0.00s)", true, true},
		{"TestA/b_c", cmd, "    --- PASS: TestA/b_c (0.00s)", true, true},
		{"TestA", cmd, "--- PASS: TestA/b (0.00s)", false, false},
		{"TestA", cmd, "--- PASS: TestAb (0.00s)", false, false},
		{"TestA", cmd, "--- SKIP: TestA (0.00s)", false, true},
		{"TestA", cmd, "=== RUN   TestA", false, true},
		{"TestA", cmd, "=== RUN   TestA\npanic: test timed out", false, true},
		{"TestA", cmd, "=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestA\npanic: boom", false, true},
		{"TestA", cmd, "=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestA\n--- PASS: TestA (0.00s)", true, true},
		{"TestA", cmd, "--- PASS: TestA (0.00s)\nTestA failed to say why", true, true},
		{"TestA", cmd, "    a_test.go:12: TestA passed", false, true},
		{"TestFailed", cmd, "--- PASS: TestFailed (0.00s)", true, true},
		{"TestA", "go test -run TestA", "ok  \tacme\t0.1s", false, false},
		{"TestA", "go test; echo '--- PASS: TestA (0.00s)'", "--- PASS: TestA (0.00s)", false, false},
		{"acme/export", cmd, "ok  \tacme/export\t0.1s", true, true},
		{"export", cmd, "ok  \tacme/export\t(cached)", true, true},
		{"export", cmd, "ok  \tacme/export\t0.1s [no tests to run]", false, true},
		{"acme", cmd, "ok  \tacme/export\t0.1s", false, false},
		{"acme/export", cmd, "FAIL\tacme/export\t0.1s", false, true},
		{"acme/export", cmd, "?   \tacme/export\t[no test files]", false, true},
		{"exports a file", "npm test", "  ✓ exports a file (3 ms)", true, true},
		{"does not fail", "npm test", "  ✓ does not fail (3 ms)", true, true},
		{"exports a file", "npm test", "  ✕ exports a file (3 ms)", false, true},
		{"exports a file", "npm test", "  ○ skipped exports a file", false, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_a PASSED   [ 50%]", true, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_a FAILED   [ 50%]", false, true},
		{"test_a", "pytest -rA", "PASSED tests/test_x.py::test_a", true, true},
		{"test_a", "pytest -v", "tests/errors/test_x.py::test_a PASSED [ 50%]", true, true},
		{"test_a", "pytest -v", "tests/test_a.py::test_a PASSED [ 50%]", true, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_a[error-404] PASSED", true, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_a[1] PASSED\ntests/test_x.py::test_a[2] FAILED", false, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_b[test_a] PASSED", false, false},
		{"test_a", "pytest -v", "tests/test_x.py::test_a SKIPPED (no net) [ 50%]", false, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_a PASSED\nFAILED tests/test_x.py::test_b - test_a left a file", true, true},
		{"test_a", "pytest -v", "tests/test_x.py::test_a PASSED\nERROR tests/test_x.py::test_a - teardown", false, true},
		{"test_a", "pytest -n 2", "[gw0] [ 50%] PASSED tests/x.py::test_a", true, true},
		{"test_a", "pytest -n 2", "[gw0] [ 50%] FAILED tests/x.py::test_a", false, true},
		{"test_export", "pytest -n 2", "[gw0] [100%] PASSED tests/test_export.py::test_other", false, false},
		{"test_export", "pytest -v", "tests/test_export.py::test_other PASSED [100%]", false, false},
		{"test_export", "pytest -v", "tests/test_export.py::test_export PASSED [100%]", true, true},
		{"test_export", "pytest", "tests/test_export.py ...... [ 50%]", false, false},
		{"test_export", "pytest", "test_export.py ...... [ 50%]", false, false},
		{"test_export", "pytest", "tests/test_export.py: test_export left a file", false, true},
		{"tests/test_export.py", "pytest", "tests/test_export.py ...... [ 50%]", false, true},
		{"StoreTests", "xcodebuild test", "Test case 'StoreTests.testExport()' passed", false, true},
		{"test_a", "pytest -n 2", "[gw0] [100%] PASSED tests/x.py::test_b[test_a]", false, false},
		{"test_a", "pytest -n 2", "[gw0] [100%] PASSED tests/x.py::test_b[a test_a b]", false, false},
		{"test_a", "pytest -n 2", "[gw0] [100%] PASSED tests/x.py::TestX::test_a[b]", true, true},
		{"tests/x.py::test_a", "pytest -v", "tests/x.py::test_a PASSED", true, true},
		{"returns 404", "vitest", "stderr | src/api.test.ts > api errors > returns 404\n ✓ src/api.test.ts > api errors > returns 404 3ms", true, true},
		{"check passed", "vitest", "stderr | src/api.test.ts > check passed", false, true},
		{"testExport", "swift test", "Test Case '-[A.B testExport]' failed (0.001 seconds).", false, true},
		{"testExport", "swift test", "Test Case '-[A.B testExport]' started.\nTest Case '-[A.B testExport]' passed (0.001 seconds).", true, true},
		{"testExport", "xcodebuild test", "Test case 'StoreTests.testExport()' passed on 'Clone 1 of iPhone' (0.010 seconds)", true, true},
		{"testExport()", "xcodebuild test", "Test case 'StoreTests.testExport()' passed on 'Clone 1 of iPhone' (0.010 seconds)", true, true},
		{"testExport", "xcodebuild test", "Test case 'StoreTests.testExport()' failed on 'Clone 1 of iPhone' (0.010 seconds)\nTest case 'StoreTests.testExport()' passed on 'Clone 2 of iPhone' (0.010 seconds)", false, true},
		{"testExport()", "xcodebuild test", "Test case 'StoreTests.testExport()' failed on 'Clone 1 of iPhone' (0.010 seconds)\nTest case 'StoreTests.testExport()' passed on 'Clone 2 of iPhone' (0.010 seconds)", false, true},
		{"exports()", "swift test", "✔ Test exports() passed after 0.001 seconds.", true, true},
		{"testExport", "swift test", "testExport has not passed", false, true},
		{"passed", cmd, "3 passed", false, false},
		{"", cmd, "ok", false, false},
	} {
		runs := []currentRun{{TestRun: sessionfeed.TestRun{Command: tc.command, Output: tc.output}}}
		assert.Equal(t, tc.met, testEvidence(runs, tc.name, true), "met: %q in %q", tc.name, tc.output)
		assert.Equal(t, tc.named, testEvidence(runs, tc.name, false), "named: %q in %q", tc.name, tc.output)
	}
}

// The model sees when and where each run was, and its whole command.
func TestJudge_ModelSeesTheRuns(t *testing.T) {
	e := newJudgeEnv(t)
	e.ran(-40, e.t.TempDir(), "go test foreign", "elsewhere")
	e.ran(-30, e.dir, "cd export && go test -run 'TestExport' . -count 1", "ok  \tacme/export\t0.2s")
	require.NoError(t, e.pass())
	require.Len(t, e.users, 1)
	in := e.users[0]
	assert.Contains(t, in, "cd export")
	assert.Contains(t, in, "-count 1")
	assert.Contains(t, in, `"at":`)
	assert.Contains(t, in, judgeStamp(e.clock.Add(-30*time.Minute)))
	assert.Contains(t, in, `"date":`)
	assert.NotContains(t, in, "elsewhere")
}

func TestShownRuns_NewestWithinTheBudget(t *testing.T) {
	var runs []currentRun
	for _, c := range []string{"a", "b", "c", "d", "e"} {
		runs = append(runs, currentRun{TestRun: sessionfeed.TestRun{Command: c, Output: strings.Repeat(c+"\n", judgeOutputMax)}})
	}
	got := shownRuns(runs)
	total, last := 0, ""
	for _, g := range got {
		total += len(g.Command) + len(g.Output)
		assert.LessOrEqual(t, len(g.Output), judgeOutputMax)
		assert.Greater(t, g.Command, last, "oldest first")
		last = g.Command
	}
	assert.Equal(t, "e", last)
	assert.LessOrEqual(t, total, judgeTestsMax)
	assert.Len(t, got, 3)
}

func TestRealPath_GoneUnderASymlink(t *testing.T) {
	base := realPath(t.TempDir())
	require.NoError(t, os.Mkdir(filepath.Join(base, "real"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")))
	assert.Equal(t, filepath.Join(base, "real/gone/x"), realPath(filepath.Join(base, "link/gone/x")))
}
