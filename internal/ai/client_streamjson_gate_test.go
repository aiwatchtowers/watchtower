package ai

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	SetChatBuiltinsForTest(t, true)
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

// writeReapedMockClaude is writeMockClaude whose every process (the stub
// and anything it started) is killed when the test ends, and waited for:
// a stub left blocked on its input never outlives its test.
func writeReapedMockClaude(t *testing.T, script string) string {
	t.Helper()
	path := writeMockClaude(t, script)
	dir := filepath.Dir(path)
	t.Cleanup(func() {
		for {
			_ = exec.Command("pkill", "-KILL", "-f", dir).Run()
			out, _ := exec.Command("pgrep", "-f", dir).Output()
			if strings.TrimSpace(string(out)) == "" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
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
	SetChatBuiltinsForTest(t, true)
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
	SetChatBuiltinsForTest(t, true)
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
	SetChatBuiltinsForTest(t, true)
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
