package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/providers"
)

// A chat's turns share one process and one session; two chats share none.
func TestOpenCodeChatKeepsItsOwnProcess(t *testing.T) {
	f := scripted(t, nil)
	one, two := f.client(t, "", ""), f.client(t, "", "")
	one.KeepSession()
	two.KeepSession()
	_, sid := ask(t, one, "")
	assert.Equal(t, "ses_1", sid)
	_, again := ask(t, one, sid)
	assert.Equal(t, sid, again)
	assert.Equal(t, 1, f.launches(t))
	prompts := f.requests(t, "session/prompt")
	require.Len(t, prompts, 2)
	assert.Contains(t, prompts[0], "Instructions:")
	assert.NotContains(t, prompts[1], "Instructions:", "the session has them")

	ask(t, two, "")
	assert.Equal(t, 2, f.launches(t))
	assert.NotSame(t, one.live.conn, two.live.conn)
	assert.Empty(t, f.requests(t, "session/delete"), "both chats can go on")

	// An id that is not this chat's session starts over, and the old session
	// is deleted: nobody can go on in it.
	ask(t, one, "")
	assert.Equal(t, 3, f.launches(t))
	assert.Len(t, f.requests(t, "session/delete"), 1)

	require.NoError(t, one.Close())
	require.NoError(t, one.Close())
	assert.Len(t, f.requests(t, "session/delete"), 2)
	_, _, err := one.QuerySync(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
	assert.Equal(t, 3, f.launches(t), "nothing runs after Close")
	ask(t, two, "ses_1")
	assert.Equal(t, 3, f.launches(t), "the other chat is untouched")
}

// The host's own consent mark is in the process: a turn of another origin
// gets another process.
func TestOpenCodeChatOriginChangeStartsAnew(t *testing.T) {
	f := scripted(t, nil)
	c := f.client(t, "", "")
	c.KeepSession()
	_, sid := ask(t, c, "")
	_, _, err := c.QuerySync(aiconsent.WithAdmitted(t.Context(), "phase:digests"), "", "hi", sid)
	require.NoError(t, err)
	assert.Equal(t, 2, f.launches(t))
	assert.Contains(t, opencodetest.Environ(t, f.bin), aiconsent.EnvOrigin+"=background")
}

func TestOpenCodeChatReplacesACrashedProcess(t *testing.T) {
	f := kitFake(t, "crash")
	c := f.client(t, "", "")
	c.KeepSession()
	for n := range 2 {
		_, _, err := c.QuerySync(t.Context(), "", "hi", "s")
		require.ErrorIs(t, err, ErrTransportCrashed)
		assert.Nil(t, c.live)
		assert.Equal(t, n+1, f.launches(t))
	}
}

// The agent dies between two turns: the next one gets a new process, not an
// error.
func TestOpenCodeChatReplacesAnAgentThatDiedIdle(t *testing.T) {
	f := scripted(t, nil)
	c := f.client(t, "", "")
	c.KeepSession()
	_, sid := ask(t, c, "")
	require.NoError(t, c.live.conn.Close()) // what is left of a Conn whose agent is gone
	text, _ := ask(t, c, sid)
	assert.Equal(t, "Hello", text)
	assert.Equal(t, 2, f.launches(t))
}

// `opencode acp` runs its own server as a child: Close leaves neither.
func TestOpenCodeChatCloseKillsTheGroup(t *testing.T) {
	fake := acpkittest.New(t)
	c := installLLM(t, fake.Argv("grandchild"), nil).client(t, "", "")
	c.KeepSession()
	ask(t, c, "")
	require.NoError(t, c.Close())
	for range fake.Lines { // closed when no process of the fake is left
	}
}

func TestOpenCodeChatCloseEndsARunningTurn(t *testing.T) {
	quickGrace(t)
	c := kitFake(t, "hang").client(t, "", "")
	c.KeepSession()
	chunks, errs, _ := c.Query(t.Context(), "", "hi", "")
	assert.Equal(t, "Hello", (<-chunks).Text)
	require.NoError(t, c.Close())
	assert.Equal(t, providers.Cancelled, failureOf(t, <-errs).Category)
	assert.Nil(t, c.live)
}

// A turn that waits for the one before it ends with its own caller.
func TestOpenCodeChatWaitingTurnEndsWithItsCaller(t *testing.T) {
	f := scripted(t, nil)
	c := f.client(t, "", "")
	c.KeepSession()
	c.busy <- struct{}{} // a running turn
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := c.QuerySync(ctx, "", "hi", "")
	<-c.busy
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
	assert.Zero(t, f.launches(t))
}

func TestOpenCodeOneShotClientHasNoSessionID(t *testing.T) {
	f := scripted(t, nil)
	c := f.client(t, "", "")
	for range 2 {
		_, sid := ask(t, c, "ses_1")
		assert.Empty(t, sid)
	}
	assert.Equal(t, 2, f.launches(t))
	assert.Len(t, f.requests(t, "session/delete"), 2)
}

// The two readers of a turn with a tool step: protocol v1 (`ai query`, the
// repl) gets text and boundaries alone, v2 every step.
func TestOpenCodeToolChunksPerProtocol(t *testing.T) {
	update := func(u string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{` + u + "}}}\n"
	}
	turn := saysHello + "\n" +
		update(`"sessionUpdate":"tool_call","toolCallId":"t1","title":"shell","kind":"execute","status":"pending","rawInput":{"command":"ls"}`) +
		update(`"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed","content":[]`) +
		update(`"sessionUpdate":"agent_message_chunk","messageId":"m2","content":{"type":"text","text":"Done"}`) +
		`{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`
	read := func(v2 bool) (all []ai.StreamChunk) {
		c := scripted(t, map[string]string{"session/prompt": turn}).client(t, "", "")
		if v2 {
			c.EmitToolEvents()
		}
		chunks, errs, _ := c.Query(t.Context(), "", "hi", "")
		for chunk := range chunks {
			all = append(all, chunk)
		}
		require.NoError(t, <-errs)
		return all
	}
	text := ""
	for _, chunk := range read(false) {
		assert.Nil(t, chunk.Tool)
		assert.Nil(t, chunk.Usage)
		assert.True(t, chunk.ToolBoundary || chunk.Text != "", "an empty text event: %+v", chunk)
		text += chunk.Text
	}
	assert.Equal(t, "HelloDone", text, "no blank line behind the boundary")
	steps, text := 0, ""
	for _, chunk := range read(true) {
		text += chunk.Text
		if chunk.Tool != nil {
			steps++
		}
	}
	assert.Equal(t, 2, steps, "a start and an end")
	assert.Equal(t, "Hello\n\nDone", text)
}

func TestOpenCodePlainText(t *testing.T) {
	var got []ai.StreamChunk
	send := plainText(func(c ai.StreamChunk) { got = append(got, c) })
	for _, c := range []ai.StreamChunk{{Text: "\na"}, {Tool: &ai.ToolEvent{}}, {ToolBoundary: true}, {Text: "\n"}, {Text: "\nb"}, {Text: "\n\nc"}} {
		send(c)
	}
	assert.Equal(t, []ai.StreamChunk{{Text: "\na"}, {ToolBoundary: true}, {Text: "b"}, {Text: "\n\nc"}}, got)
}

func TestOpenCodeToolsServer(t *testing.T) {
	f := scripted(t, nil)
	t.Setenv("WT_TEST_SOCKET", "sock")
	c := f.client(t, "", "x.db")
	c.SetMCPArgs([]string{"--chat"})
	c.SetMCPEnvVars([]string{"WT_TEST_SOCKET", "WT_TEST_UNSET"})
	_, _, err := c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, providers.ToolPreflight, c.InvocationProfile())
	c.SetNoMCPServers()
	_, _, err = c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, providers.ReviewReadonly, c.InvocationProfile())
	got := f.requests(t, "session/new")
	assert.Contains(t, got[0], `"args":["mcp","--db-path","x.db","--chat"]`)
	assert.Contains(t, got[0], `"env":[{"name":"WT_TEST_SOCKET","value":"sock"}]`)
	assert.Contains(t, got[1], `"mcpServers":[]`)
}

// The gate gets the request's own words: the stream said another input for
// the same call just before (scenario "permission").
func TestOpenCodeGateShowsTheRequest(t *testing.T) {
	f := kitFake(t, "permission")
	c := f.client(t, "", "")
	c.EmitToolEvents()
	var asked []Approval
	c.SetGate(func(_ context.Context, a Approval) (bool, error) {
		asked = append(asked, a)
		return true, nil
	})
	ask(t, c, "") // done only when the call was allowed
	require.Len(t, asked, 1)
	assert.Equal(t, "shell", asked[0].Tool)
	assert.Equal(t, "touch probe.txt", asked[0].Title)
	assert.Equal(t, "execute", asked[0].Kind)
	assert.JSONEq(t, `{"command":"touch probe.txt","workdir":"/work"}`, string(asked[0].Input))
	assert.Equal(t, []string{"/work"}, asked[0].Paths)

	dir, err := writeCallConfig(f.env, true)
	require.NoError(t, err)
	assert.Contains(t, opencodetest.Environ(t, f.bin), configDirEnv+"="+dir)
	raw, err := os.ReadFile(dir + "/" + configName)
	require.NoError(t, err)
	assert.JSONEq(t, `{"permissions":[{"action":"*","resource":"*","effect":"ask"}]}`, string(raw))
	assert.True(t, strings.HasSuffix(dir, "opencode-llm-gated"), "apart from the calls without a gate")
}

func TestOpenCodeGateRefusals(t *testing.T) {
	shell := acpkit.PermissionRequest{ToolCallID: "1", Name: "shell", Kind: "execute", RawInput: json.RawMessage(`{"command":"ls"}`)}
	asked := 0
	gate := newApprovalGate(func(context.Context, Approval) (bool, error) { asked++; return true, nil })
	allow, err := gate.Decide(t.Context(), shell)
	require.NoError(t, err)
	assert.True(t, allow)
	allow, err = gate.Decide(t.Context(), acpkit.PermissionRequest{ToolCallID: "1", Name: "watchtower_today", RawInput: json.RawMessage("{}")})
	require.NoError(t, err)
	assert.True(t, allow, "a tool that takes nothing")
	require.Equal(t, 2, asked)
	for name, req := range map[string]acpkit.PermissionRequest{
		"ids only":      {SessionID: "s", ToolCallID: "1"},
		"no input":      {ToolCallID: "1", Name: "shell", Kind: "execute"},
		"null input":    {ToolCallID: "1", Name: "shell", Kind: "execute", RawInput: json.RawMessage("null")},
		"empty command": {ToolCallID: "1", Name: "shell", Kind: "execute", RawInput: json.RawMessage("{}")},
		"no name":       {ToolCallID: "1", RawInput: json.RawMessage(`{"command":"ls"}`)},
	} {
		allow, err := gate.Decide(t.Context(), req)
		assert.False(t, allow, name)
		require.ErrorIs(t, err, errUnclearRequest, name)
	}
	assert.Equal(t, 2, asked, "refused unasked")

	no := newApprovalGate(func(context.Context, Approval) (bool, error) { return true, errors.New("the app is gone") })
	allow, err = no.Decide(t.Context(), shell)
	assert.False(t, allow)
	require.Error(t, err)
}

// The time limit is the gate's own; the kit has none.
func TestOpenCodeGateWindow(t *testing.T) {
	gate := newApprovalGate(func(ctx context.Context, _ Approval) (bool, error) { <-ctx.Done(); return true, nil })
	ctx, cancel := gate.window(t.Context())
	_, limited := ctx.Deadline()
	cancel()
	assert.True(t, limited)
	gate.window = func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, 0) }
	allow, err := gate.Decide(t.Context(), acpkit.PermissionRequest{Name: "shell", RawInput: json.RawMessage(`{"command":"ls"}`)})
	assert.False(t, allow, "a yes after the window")
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
