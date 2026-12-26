package ai

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/claude"
)

// recordingGate is a StreamGate that answers every control request with an
// allow from its own goroutine (as the chat's gate does after the owner's
// Allow) and records what it heard.
type recordingGate struct {
	mu       sync.Mutex
	controls []string
	results  []string
	ended    int
	answered sync.WaitGroup
}

func (g *recordingGate) Control(line string, write func(string) error) {
	g.mu.Lock()
	g.controls = append(g.controls, line)
	g.mu.Unlock()
	g.answered.Add(1)
	go func() {
		defer g.answered.Done()
		_ = write(`{"type":"control_response","response":{"subtype":"success","request_id":"r1","response":{"behavior":"allow","updatedInput":{"command":"echo hi"}}}}`)
	}()
}

func (g *recordingGate) ToolResult(toolUseID string, isError bool, text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.results = append(g.results, toolUseID+"|"+text)
}

func (g *recordingGate) Ended() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ended++
}

// gateMockScript is a stream-json CLI that asks about one Bash call, waits
// for the answer (saved to answer), reports the call's result and the
// turn's, then waits for the end of its input — so the run ends only when
// the client closes the input after the result.
const gateMockScript = `read -r msg
printf '%s\n' "$msg" > "$DIR/message"
printf '%s\n' '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"echo hi"},"tool_use_id":"tu1"}}'
read -r answer
printf '%s\n' "$answer" > "$DIR/answer"
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"echo hi"}}]}}'
printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"hi","is_error":false}]}}'
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
cat > /dev/null
`

// TestQuery_StreamJSONGateAnswersAndHearsResults: a gated chat run (the
// one-shot `ai query --tools chat` path) sends the message as a stream-json
// line, hands each control request to the gate, which answers later from its
// own goroutine, reports the tool result by id, ends the input after the
// result event, and tells the gate the child ended — once, after it exited.
func TestQuery_StreamJSONGateAnswersAndHearsResults(t *testing.T) {
	for _, events := range []bool{false, true} {
		dir := t.TempDir()
		cl := gatedChatClient(t, "")
		g := &recordingGate{}
		cl.SetStreamJSONHooks(StreamJSONHooks{Gate: g, Wrap: unwrapped})
		cl.SetChildEnv(append(os.Environ(), "DIR="+dir))
		cl.claudeCmd = writeReapedMockClaude(t, gateMockScript)
		if events {
			cl.EmitToolEvents()
		}
		text, err := runGatedQuery(t, cl, "run echo hi")
		require.NoError(t, err)
		g.answered.Wait()
		assert.Contains(t, text, "done", "events=%v", events)
		msg, err := os.ReadFile(filepath.Join(dir, "message"))
		require.NoError(t, err)
		assert.Contains(t, string(msg), `"type":"user"`)
		assert.Contains(t, string(msg), "run echo hi")
		answer, err := os.ReadFile(filepath.Join(dir, "answer"))
		require.NoError(t, err)
		assert.Contains(t, string(answer), `"behavior":"allow"`, "the gate's late answer reached the CLI")
		g.mu.Lock()
		assert.Len(t, g.controls, 1)
		assert.Contains(t, g.controls[0], `"tool_name":"Bash"`)
		assert.Equal(t, []string{"tu1|hi"}, g.results)
		assert.Equal(t, 1, g.ended)
		g.mu.Unlock()
	}
}

// A gated run without its file sandbox never starts a child.
func TestQuery_StreamJSONWithoutSandboxRefused(t *testing.T) {
	cl := NewClient("m", "", "")
	cl.SetStreamJSONInput(true)
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}})
	cl.claudeCmd = writeMockClaude(t, "exit 1")
	textCh, errCh, sidCh := cl.Query(context.Background(), "", "hi", "")
	for range textCh {
	}
	var got error
	for err := range errCh {
		got = err
	}
	for range sidCh {
	}
	assert.ErrorIs(t, got, ErrStreamJSONNoSandbox)
}

// TestQuery_ConcurrentQueriesWithoutFilesDoNotRace: a Client shared by
// concurrent queries that hand no files never writes userBlocks (run with
// -race).
func TestQuery_ConcurrentQueriesWithoutFilesDoNotRace(t *testing.T) {
	cl := NewClient("m", "", "")
	cl.claudeCmd = writeReapedMockClaude(t, "exit 1")
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { _, _ = drain(cl.Query(context.Background(), "", "hi", "")) })
	}
	wg.Wait()
}

// writeReapedMockClaude is writeMockClaude whose process group (the stub
// leads it: ConfigureChild) is killed when the test ends, with a bounded
// wait for it to go: a stub left blocked on its input never outlives its
// test. The stub records its pid first.
func writeReapedMockClaude(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	path := filepath.Join(dir, "claude")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\n"+script), 0o755))
	reapGroup(t, pidFile)
	return path
}

// reapGroup kills the process group whose id a stub writes to pidFile when
// the test ends, with a bounded wait for it to go.
func reapGroup(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return // never started
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 1 {
			return
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if syscall.Kill(-pid, 0) != nil {
				return // the group is gone
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("stub process group %d survived its test", pid)
	})
}

// runGatedQuery runs cl.Query to its end under a deadline (a hung stub
// fails the test instead of hanging it) and returns its text and error.
func runGatedQuery(t *testing.T, cl *Client, message string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	textCh, errCh, sidCh := cl.Query(ctx, "sys", message, "")
	var text strings.Builder
	for chunk := range textCh {
		text.WriteString(chunk.Text)
	}
	var got error
	for err := range errCh {
		got = err
	}
	for range sidCh {
	}
	return text.String(), got
}

// A gated run whose reader skips a control request over its line limit
// cancels the child — which would otherwise wait forever for an answer
// nobody sends — and fails with errOversizedProtocolLine. A skipped huge
// tool result (a user line) does not.
func TestQuery_GatedSkippedControlLineCancelsTheChild(t *testing.T) {
	old := maxStreamLine
	maxStreamLine = 256
	t.Cleanup(func() { maxStreamLine = old })
	big := strings.Repeat("x", 1024)
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = writeReapedMockClaude(t, `read -r msg
printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu0","content":"`+big+`"}]}}'
printf '%s\n' '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"`+big+`"},"tool_use_id":"tu1"}}'
read -r answer
`)
	_, err := runGatedQuery(t, cl, "hi")
	assert.ErrorIs(t, err, errOversizedProtocolLine)
}

// After its result a gated child that keeps its output open is cut after
// streamDrainGrace; the turn's result stands.
func TestQuery_GatedDrainIsBounded(t *testing.T) {
	old := streamDrainGrace
	streamDrainGrace = 50 * time.Millisecond
	t.Cleanup(func() { streamDrainGrace = old })
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = writeReapedMockClaude(t, `read -r msg
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
cat > /dev/null
sleep 60
`)
	text, err := runGatedQuery(t, cl, "hi")
	require.NoError(t, err)
	assert.Contains(t, text, "done")
}

// heldOutputStub is a stream-json CLI that prints lines and exits on the
// cut's SIGINT, while a descendant in a process group of its own holds its
// stdout and stderr: killing the CLI's group never ends the output, so what
// ends the read is always os/exec closing the pipe, WaitDelay after the
// cancel. The descendant is in its group, its id recorded, before the first
// line is printed.
func heldOutputStub(t *testing.T, lines ...string) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is needed to hold the output from a group of its own")
	}
	pidFile := filepath.Join(t.TempDir(), "holder")
	reapHolder(t, pidFile)
	return writeReapedMockClaude(t, `read -r msg
python3 -c 'import os, time
pid = os.fork()
if pid == 0:
    time.sleep(60)
    os._exit(0)
with open("`+pidFile+`.tmp", "w") as f:
    f.write(str(pid))
os.rename("`+pidFile+`.tmp", "`+pidFile+`")
os.setpgid(pid, pid)' || exit 3
printf '%s\n' '`+strings.Join(lines, "' '")+`'
exec sleep 60
`)
}

// reapHolder ends the descendant of heldOutputStub, whose pid the stub
// records before the descendant leaves the stub's own group (which the
// stub's reaper kills): until then no file means no group of its own. It is
// the stub's child, re-parented to init once the stub dies, so the test
// cannot Wait for it; the cleanup kills its pid and group until the pid no
// longer exists, within a bound.
func reapHolder(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return // never recorded: still in the stub's group, which is reaped
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 1 {
			return
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
			if syscall.Kill(pid, 0) == syscall.ESRCH {
				return
			}
		}
		t.Errorf("holder process %d survived its test", pid)
	})
}

const (
	stubDoneText    = `{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}`
	stubDoneResult  = `{"type":"result","subtype":"success","result":"done","session_id":"s1"}`
	stubErrorResult = `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"it broke","session_id":"s1"}`
)

// setStreamDrainGrace replaces the drain bound for one test.
func setStreamDrainGrace(t *testing.T, d time.Duration) {
	t.Helper()
	prev := streamDrainGrace
	streamDrainGrace = d
	t.Cleanup(func() { streamDrainGrace = prev })
}

// The drain bound's cut can end the output by os/exec closing the pipe
// under the read instead of by EOF: the result read before it stands, on
// both gated paths.
func TestQuery_GatedResultSurvivesTheCutClosingThePipe(t *testing.T) {
	setStreamDrainGrace(t, 10*time.Millisecond)
	setGroupKillGrace(t, 50*time.Millisecond)
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = heldOutputStub(t, stubDoneText, stubDoneResult)
	text, err := runGatedQuery(t, cl, "hi")
	require.NoError(t, err)
	assert.Contains(t, text, "done")
}

func TestQuerySync_GatedResultSurvivesTheCutClosingThePipe(t *testing.T) {
	setStreamDrainGrace(t, 10*time.Millisecond)
	setGroupKillGrace(t, 50*time.Millisecond)
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = heldOutputStub(t, stubDoneText, stubDoneResult)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	text, _, err := cl.QuerySync(ctx, "sys", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, "done", text)
}

// A result that is itself an error, cut the same way, fails with claude's
// own message.
func TestQuery_GatedErrorResultSurvivesTheCutClosingThePipe(t *testing.T) {
	setStreamDrainGrace(t, 10*time.Millisecond)
	setGroupKillGrace(t, 50*time.Millisecond)
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = heldOutputStub(t, stubErrorResult)
	_, err := runGatedQuery(t, cl, "hi")
	require.ErrorContains(t, err, "claude returned error (subtype=error_during_execution)")
	assert.NotErrorIs(t, err, os.ErrClosed)
}

// A pipe closed under the read still fails the run when it is the caller's
// cancel that ended it: before any result, after a result the drain bound
// has not cut yet, and when that bound fires after the cancel.
func TestQuery_GatedClosedPipeAfterACancelStillFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		drain time.Duration
		grace time.Duration
	}{
		{"no result", []string{stubDoneText}, time.Hour, 50 * time.Millisecond},
		{"result, not cut", []string{stubDoneText, stubDoneResult}, time.Hour, 50 * time.Millisecond},
		// The cut fires 50 ms after the result, before or after the cancel
		// as the machine happens to run; either way the close comes a grace
		// later, and the grace is far longer than any stall that would put
		// the cancel after it.
		{"result, cancelled and then cut", []string{stubDoneText, stubDoneResult}, 50 * time.Millisecond, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setStreamDrainGrace(t, tc.drain)
			setGroupKillGrace(t, tc.grace)
			cl := gatedChatClient(t, "")
			cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
			cl.claudeCmd = heldOutputStub(t, tc.lines...)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			textCh, errCh, sidCh := cl.Query(ctx, "sys", "hi", "")
			<-textCh
			if len(tc.lines) > 1 {
				<-sidCh // the result was read
			}
			cancel()
			for range textCh {
			}
			err := <-errCh
			require.ErrorIs(t, err, context.Canceled)
			assert.ErrorIs(t, err, os.ErrClosed, "the read ended by the closed pipe")
		})
	}
}

// closedByCut needs all of it: a result, the drain bound's cut, a live
// caller and the closed pipe's own error.
func TestTurnEnd_ClosedByCutIsNarrow(t *testing.T) {
	closed := &os.PathError{Op: "read", Path: "|0", Err: os.ErrClosed}
	result := &streamEvent{Type: "result"}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		cut  bool
		err  error
		last *streamEvent
		want bool
	}{
		{"cut after its result", context.Background(), true, closed, result, true},
		{"no result", context.Background(), true, closed, nil, false},
		{"not cut", context.Background(), false, closed, result, false},
		{"cancelled by the caller", cancelled, true, closed, result, false},
		{"another read error", context.Background(), true, syscall.EIO, result, false},
		{"no error", context.Background(), true, nil, result, false},
	} {
		end := &turnEnd{}
		end.cut.Store(tc.cut)
		assert.Equal(t, tc.want, end.closedByCut(tc.ctx, tc.err, tc.last), tc.name)
		// outputEnded adds EOF, whatever the cut and the result.
		assert.Equal(t, tc.want, end.outputEnded(tc.ctx, tc.err, tc.last), tc.name)
		assert.True(t, end.outputEnded(tc.ctx, io.EOF, tc.last), tc.name+": EOF")
	}
}

// The same on the synchronous gated path (QuerySync's stream-json run).
func TestQuerySync_GatedSkippedControlLineCancelsTheChild(t *testing.T) {
	old := maxStreamLine
	maxStreamLine = 256
	t.Cleanup(func() { maxStreamLine = old })
	big := strings.Repeat("x", 1024)
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = writeReapedMockClaude(t, `read -r msg
printf '%s\n' '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"`+big+`"},"tool_use_id":"tu1"}}'
read -r answer
`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, err := cl.QuerySync(ctx, "sys", "hi", "")
	assert.ErrorIs(t, err, errOversizedProtocolLine)
}

// blockingGate answers every control request with a line far over a pipe's
// buffer, from its own goroutine: written to a child that no longer reads
// its input, the write blocks.
type blockingGate struct{ recordingGate }

func (g *blockingGate) Control(line string, write func(string) error) {
	g.answered.Add(1)
	go func() {
		defer g.answered.Done()
		_ = write(`{"type":"control_response","pad":"` + strings.Repeat("x", 4<<20) + `"}`)
	}()
}

// A child that stops reading its input while a gate's answer is being
// written: the run's end of input (after the result) never waits for that
// write, the drain bound cuts the child, and the result stands
// (codex r1 P2-4).
func TestQuery_GatedCloseNeverWaitsForABlockedWrite(t *testing.T) {
	old := streamDrainGrace
	streamDrainGrace = 50 * time.Millisecond
	t.Cleanup(func() { streamDrainGrace = old })
	cl := gatedChatClient(t, "")
	g := &blockingGate{}
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: g, Wrap: unwrapped})
	cl.claudeCmd = writeReapedMockClaude(t, `read -r msg
printf '%s\n' '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},"tool_use_id":"tu1"}}'
sleep 0.2
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
exec sleep 60
`)
	text, err := runGatedQuery(t, cl, "hi")
	require.NoError(t, err)
	assert.Contains(t, text, "done")
	g.answered.Wait() // the blocked write was interrupted, not left hanging
}

// A result the child writes right after a lost protocol line is never read
// as the run's success: forwarding stops at the loss (codex r1 P2-5).
func TestQuerySync_GatedResultAfterLostLineIsNotASuccess(t *testing.T) {
	old := maxStreamLine
	maxStreamLine = 256
	t.Cleanup(func() { maxStreamLine = old })
	big := strings.Repeat("x", 1024)
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = writeReapedMockClaude(t, `read -r msg
printf '%s\n%s\n' '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"`+big+`"},"tool_use_id":"tu1"}}' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
exec sleep 60
`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, err := cl.QuerySync(ctx, "sys", "hi", "")
	assert.ErrorIs(t, err, errOversizedProtocolLine)
}

// A stream-json run whose child writes a second result never hangs on the
// session-id channel a caller left unread (live item-8 probe, 2026-12-04:
// the run blocked 14 min on the second send).
func TestQuery_GatedSecondResultNeverBlocks(t *testing.T) {
	cl := gatedChatClient(t, "")
	cl.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: unwrapped})
	cl.claudeCmd = writeReapedMockClaude(t, `read -r msg
printf '%s\n' '{"type":"result","subtype":"success","result":"one","session_id":"s1"}'
printf '%s\n' '{"type":"result","subtype":"success","result":"two","session_id":"s1"}'
exit 0
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	textCh, errCh, _ := cl.Query(ctx, "sys", "hi", "") // the session id is never read
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range textCh {
		}
		for range errCh {
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second): // a failure bound only: a passing run ends at once
		cancel()
		t.Fatal("the run hung on its second result")
	}
}

// TestChildEnviron_GatedChatKeepsTheStartFolder (#2595 final review, codex
// P1-1): a gated chat run's CLI puts its shell back in the start folder after
// every Bash call, so a `cd` never moves where the gate placed the next
// command's relative paths; a run without the gate is unchanged.
func TestChildEnviron_GatedChatKeepsTheStartFolder(t *testing.T) {
	SetChatBuiltinsForTest(t, true)
	plain := NewClient("m", "", "claude")
	assert.NotContains(t, plain.childEnviron(), claude.KeepStartFolderEnv)
	for _, set := range []bool{false, true} {
		c := NewClient("m", "", "claude")
		if set {
			c.SetChildEnv([]string{"A=1"})
		}
		c.SetStreamJSONInput(true)
		c.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: passWrap})
		assert.Contains(t, c.childEnviron(), claude.KeepStartFolderEnv, "SetChildEnv=%v", set)
	}
}

// TestChildEnviron_GatedChatDropsCDPATH (#2874 T2 round 2): the Bash gate
// places the folder after a leading `cd` itself, so a gated run's shell must
// not search an inherited CDPATH for it; a run without the gate keeps it.
func TestChildEnviron_GatedChatDropsCDPATH(t *testing.T) {
	SetChatBuiltinsForTest(t, true)
	t.Setenv("CDPATH", t.TempDir())
	lastCDPATH := func(env []string) string {
		got := ""
		for _, e := range env {
			if strings.HasPrefix(e, "CDPATH=") {
				got = e
			}
		}
		return got
	}
	plain := NewClient("m", "", "claude")
	assert.NotEmpty(t, lastCDPATH(plain.childEnviron()))
	for _, set := range []bool{false, true} {
		c := NewClient("m", "", "claude")
		if set {
			c.SetChildEnv([]string{"A=1", "CDPATH=" + t.TempDir()})
		}
		c.SetStreamJSONInput(true)
		c.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: passWrap})
		assert.Empty(t, lastCDPATH(c.childEnviron()), "SetChildEnv=%v", set)
	}
}

// #2874 review round 5: a gated chat child gets only absolute PATH entries
// and an empty GREP_OPTIONS; an ungated child keeps the rich PATH as is.
func TestChildEnviron_GatedChatAbsolutePATHAndNoGrepOptions(t *testing.T) {
	SetChatBuiltinsForTest(t, true)
	claude.SetRichPATHForTest(t, ".:/usr/bin:node_modules/.bin:/bin")
	for _, v := range claude.GatedChildEnvDrop {
		t.Setenv(v, "x")
	}
	last := func(env []string, key string) string {
		got := ""
		for _, e := range env {
			if strings.HasPrefix(e, key+"=") {
				got = e
			}
		}
		return got
	}
	t.Setenv("GIT_OPTIONAL_LOCKS", "1")
	plain := NewClient("m", "", "claude")
	assert.Equal(t, "PATH=.:/usr/bin:node_modules/.bin:/bin", last(plain.childEnviron(), "PATH"))
	assert.Equal(t, "GIT_OPTIONAL_LOCKS=1", last(plain.childEnviron(), "GIT_OPTIONAL_LOCKS"))
	assert.Equal(t, "MAGIC=x", last(plain.childEnviron(), "MAGIC"))
	for _, set := range []bool{false, true} {
		c := NewClient("m", "", "claude")
		if set {
			c.SetChildEnv([]string{"A=1", "GREP_OPTIONS=-r", "MAGIC=magic", "POSIXLY_CORRECT=1", "CDPATH=/x", "PATH=.",
				"GIT_OPTIONAL_LOCKS=1"})
		}
		c.SetStreamJSONInput(true)
		c.SetStreamJSONHooks(StreamJSONHooks{Gate: &recordingGate{}, Wrap: passWrap})
		env := c.childEnviron()
		assert.Equal(t, "PATH=/usr/bin:/bin", last(env, "PATH"), "SetChildEnv=%v", set)
		for _, v := range []string{"CDPATH", "GREP_OPTIONS", "MAGIC", "POSIXLY_CORRECT"} {
			assert.Empty(t, last(env, v), "SetChildEnv=%v: child env has %s", set, v)
		}
		var locks []string
		for _, e := range env {
			if strings.HasPrefix(e, "GIT_OPTIONAL_LOCKS=") {
				locks = append(locks, e)
			}
		}
		assert.Equal(t, []string{"GIT_OPTIONAL_LOCKS=0"}, locks, "SetChildEnv=%v", set)
	}
}
