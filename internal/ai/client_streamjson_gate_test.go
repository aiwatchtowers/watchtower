package ai

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/claude"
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
	return path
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
