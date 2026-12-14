package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
)

func TestAIClient_StreamJSONInputArgs(t *testing.T) {
	newC := func() *Client {
		c := NewClient("m", "/tmp/x.db", "/bin/claude")
		c.SetWatchtowerTools([]string{"list_targets"})
		c.SetMaxTurns(12)
		return c
	}
	off := newC()
	offArgs := off.ArgsForTest("sys", "msg")
	off.SetStreamJSONHooks(ai.StreamJSONHooks{ExtraAllowed: []string{"A"}, ExtraDisallowed: []string{"D"}})
	assert.Equal(t, offArgs, off.ArgsForTest("sys", "msg"), "hooks without the mode change nothing")
	off.SetStreamJSONInput(false)
	assert.Equal(t, offArgs, off.ArgsForTest("sys", "msg"))
	assert.Contains(t, offArgs, "--strict-mcp-config")

	on := newC()
	on.SetStreamJSONInput(true)
	on.SetStreamJSONHooks(ai.StreamJSONHooks{ExtraAllowed: []string{"mcp__claude_ai_Slack__slack_read_channel"},
		ExtraDisallowed: []string{"mcp__claude_ai_Slack__slack_send_message"}})
	args, stdin, _ := on.buildArgs("sys", "msg", "stream-json")
	assert.Empty(t, stdin, "the message goes as a stream-json line, not raw stdin")
	assert.NotContains(t, args, "--strict-mcp-config", "the claude.ai connectors load")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--input-format stream-json", "--output-format stream-json", "--verbose",
		"--permission-prompt-tool stdio", "--setting-sources project,local", "--max-turns 12", "--no-session-persistence"} {
		assert.Contains(t, joined, want)
	}
	allowed := args[slices.Index(args, "--allowedTools")+1]
	assert.Equal(t, "mcp__watchtower__list_targets,mcp__claude_ai_Slack__slack_read_channel", allowed)
	disallowed := args[slices.Index(args, "--disallowedTools")+1]
	assert.True(t, strings.HasSuffix(disallowed, ",mcp__claude_ai_Slack__slack_send_message"), disallowed)
}

func TestAIClient_StreamJSONRun(t *testing.T) {
	bin := writeMockClaude(t, `read -r msg
echo '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"mcp__claude_ai_Slack__slack_send_message","input":{}}}'
read -r reply
case "$reply" in *deny-sentinel*) R=denied;; *) R=missing;; esac
case "$msg" in *hello-sentinel*) M=msg;; *) M=nomsg;; esac
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__claude_ai_Slack__slack_read_channel","input":{}}]}}'
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"channel text"}]}}'
echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"$R $M\",\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}"
cat >/dev/null
`)
	c := NewClient("m", "", bin)
	c.SetStreamJSONInput(true)
	var mu sync.Mutex
	var ready, controls []string
	var results []string
	var wrapped []string
	c.SetStreamJSONHooks(ai.StreamJSONHooks{
		Wrap: func(bin string, args []string) (string, []string) {
			wrapped = append([]string{bin}, args...)
			return "/bin/sh", append([]string{bin}, args...) // a stand-in for sandbox-exec … -- <claude> <argv>
		},
		WaitReady: func(context.Context, <-chan string, func(string) error) error {
			ready = append(ready, "waited")
			return nil
		},
		OnControl: func(line string) string {
			mu.Lock()
			defer mu.Unlock()
			controls = append(controls, line)
			return `{"deny-sentinel":1}`
		},
		OnToolResult: func(name string, isError bool, text string) {
			results = append(results, name+"|"+text)
			assert.False(t, isError)
		},
	})
	text, usage, err := c.QuerySync(t.Context(), "sys", "hello-sentinel", "")
	require.NoError(t, err)
	assert.Equal(t, "denied msg", text, "the message line and the control answer reached the child")
	require.NotEmpty(t, wrapped, "the child started through the wrap")
	assert.Equal(t, bin, wrapped[0])
	assert.Contains(t, wrapped, "--permission-prompt-tool")
	assert.Equal(t, []string{"waited"}, ready)
	require.Len(t, controls, 1)
	assert.Contains(t, controls[0], "can_use_tool")
	assert.Equal(t, []string{"mcp__claude_ai_Slack__slack_read_channel|channel text"}, results)
	require.NotNil(t, usage)
	assert.Equal(t, int64(7), usage.Input)
	assert.Equal(t, int64(3), usage.Output)
}

func TestAIClient_StreamJSONWaitErrorEndsRun(t *testing.T) {
	bin := writeMockClaude(t, "cat >/dev/null\n")
	c := NewClient("m", "", bin)
	c.SetStreamJSONInput(true)
	c.SetStreamJSONHooks(ai.StreamJSONHooks{Wrap: passWrap, WaitReady: func(context.Context, <-chan string, func(string) error) error {
		return assert.AnError
	}})
	_, _, err := c.QuerySync(t.Context(), "sys", "msg", "")
	require.ErrorIs(t, err, assert.AnError)
}

// A child that stays alive after its result is cancelled after the drain
// grace; the answer still counts.
func TestAIClient_StreamJSONDrainIsBounded(t *testing.T) {
	dir := t.TempDir()
	bin := writeMockClaude(t, `echo $$ > '`+dir+`/pid'
read -r msg
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{"input_tokens":1,"output_tokens":1}}'
exec sleep 30
`)
	t.Cleanup(func() {
		if data, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(data))); pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	})
	oldGrace := streamDrainGrace
	streamDrainGrace = time.Millisecond
	t.Cleanup(func() { streamDrainGrace = oldGrace })
	ai.SetGroupKillGraceForTest(t, time.Millisecond)
	c := NewClient("m", "", bin)
	c.SetStreamJSONInput(true)
	c.SetStreamJSONHooks(ai.StreamJSONHooks{Wrap: passWrap})
	text, _, err := c.QuerySync(t.Context(), "sys", "msg", "")
	require.NoError(t, err)
	assert.Equal(t, "done", text)
	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	require.NoError(t, err)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	assert.ErrorIs(t, groupGone(pid), syscall.ESRCH, "the child's group is gone")
}

// groupGone probes process group pgid with signal 0 and returns the final
// answer: ESRCH once the group is gone. QuerySync has already waited for the
// leader (the group's only member), so the group is empty; but on macOS the
// kernel can still answer EPERM for a few microseconds after wait4 returned,
// while it finishes tearing the reaped leader out of the group (observed
// under load: EPERM, then ESRCH on the very next probe, and no process of
// the group in ps). That is a kernel state with no event to wait on, so the
// probe yields the processor and retries a bounded number of times; a
// member that really stayed behind keeps answering EPERM (or nil) and the
// final answer still fails the assertion. No clock is involved.
func groupGone(pgid int) error {
	err := syscall.Kill(-pgid, 0)
	for range 100000 {
		if err != syscall.EPERM {
			return err
		}
		runtime.Gosched()
		err = syscall.Kill(-pgid, 0)
	}
	return err
}

// passWrap starts the CLI unwrapped (the stub needs no sandbox).
func passWrap(bin string, args []string) (string, []string) { return bin, args }

// A stream-json run without its sandbox wrap starts no child (CHAT-05).
func TestAIClient_StreamJSONRefusedWithoutSandbox(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	bin := writeMockClaude(t, "touch '"+marker+"'\ncat >/dev/null\n")
	c := NewClient("m", "", bin)
	c.SetStreamJSONInput(true)
	c.SetStreamJSONHooks(ai.StreamJSONHooks{OnControl: func(string) string { return "" }})
	_, _, err := c.QuerySync(t.Context(), "sys", "msg", "")
	require.ErrorIs(t, err, ErrStreamJSONNoSandbox)
	_, statErr := os.Stat(marker)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "no child started")
}
