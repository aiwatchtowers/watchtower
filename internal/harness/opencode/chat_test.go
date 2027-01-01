package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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

// A kept process has the tools, the gate and the environment it was started
// with: a change of any is a new process, on the config folder that goes with it.
func TestOpenCodeChatToolChangeStartsAnew(t *testing.T) {
	yes := func(context.Context, Approval) (bool, error) { return true, nil }
	gated := gatedFolder(t)
	for name, tc := range map[string]struct {
		first, then func(*Client)
		folder      string // of the second turn
	}{
		"a gate comes":       {then: func(c *Client) { c.SetGate(yes) }, folder: gated},
		"another gate comes": {first: func(c *Client) { c.SetGate(yes) }, then: func(c *Client) { c.SetGate(yes) }, folder: gated},
		"the servers go":     {then: func(c *Client) { c.SetNoMCPServers() }, folder: "opencode-llm"},
		"other server flags": {then: func(c *Client) { c.SetMCPArgs([]string{"--chat"}) }, folder: "opencode-llm-tools"},
		"other environment":  {then: func(c *Client) { c.SetChildEnv(append(os.Environ(), "WT_TEST=1")) }, folder: "opencode-llm-tools"},
	} {
		t.Run(name, func(t *testing.T) {
			f := scripted(t, nil)
			c := f.client(t, "", "x.db")
			c.KeepSession()
			if tc.first != nil {
				tc.first(c)
			}
			_, sid := ask(t, c, "")
			_, sid = ask(t, c, sid)
			require.Equal(t, 1, f.launches(t), "nothing changed yet")
			old := c.live.conn
			tc.then(c)
			ask(t, c, sid)
			assert.Equal(t, 2, f.launches(t))
			assert.False(t, old.Alive())
			assert.Len(t, f.requests(t, "session/delete"), 1, "of the old session")
			prompts := f.requests(t, "session/prompt")
			assert.Contains(t, prompts[2], "Instructions:", "the new session has none yet")
			privateConfig(t, f, tc.folder)
		})
	}
}

// OpenCode that does not heed an "ask" rule is stopped when a call ran
// unasked; one that asked goes on (TestOpenCodeGateShowsTheRequest).
func TestOpenCodeGateStopsAnUnaskedTool(t *testing.T) {
	ran := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed"}}}`
	f := scripted(t, map[string]string{"session/prompt": toolUses("shell")["a call"] + "\n" + ran + "\n" + stops("end_turn")})
	c := f.client(t, "", "x.db")
	c.KeepSession()
	c.SetGate(func(context.Context, Approval) (bool, error) { return true, nil })
	_, _, err := c.QuerySync(t.Context(), "", "hi", "")
	assertToolRefused(t, err)
	assert.Nil(t, c.live)
	assert.Equal(t, 1, f.launches(t), "not tried again")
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

// Close returns when the process of every running one-shot call is reaped, and
// a call after it does not start; also when nobody reads what a call streams.
func TestOpenCodeCloseWaitsForOneShotCalls(t *testing.T) {
	quickGrace(t)
	was := flushGrace
	flushGrace = time.Millisecond
	t.Cleanup(func() { flushGrace = was })
	many := strings.Repeat(saysHello+"\n", 200) // more than a Query's channel holds
	for name, answers := range map[string]string{"hangs": saysHello, "nobody reads": many} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := scripted(t, map[string]string{"session/prompt": answers})
			c := f.client(t, "", "")
			chunks, errs, ids := c.Query(t.Context(), "", "hi", "")
			assert.Equal(t, "Hello", (<-chunks).Text)
			pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, f.got+".pid")))
			require.NoError(t, err)

			closed := make(chan error)
			for range 3 {
				go func() { closed <- c.Close() }()
			}
			for range 3 {
				require.NoError(t, <-closed)
			}
			require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "reaped")
			require.Len(t, calls(), 1)
			require.NoError(t, c.Close())

			ran := opencodetest.Calls(t, f.bin)
			late, lateErrs, lateIDs := c.Query(t.Context(), "", "hi", "")
			require.Len(t, lateErrs, 1, "refused before Query returns")
			assert.Equal(t, providers.Cancelled, failureOf(t, <-lateErrs).Category)
			_, open := <-late
			assert.False(t, open)
			_, open = <-lateIDs
			assert.False(t, open)
			_, _, err = c.QuerySync(t.Context(), "", "hi", "")
			assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
			assert.Equal(t, ran, opencodetest.Calls(t, f.bin), "not even the sign-in was asked")
			assert.Len(t, calls(), 1)

			for range chunks {
			}
			assert.Equal(t, providers.Cancelled, failureOf(t, <-errs).Category)
			_, open = <-ids
			assert.False(t, open)
		})
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(raw)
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
		update(`"sessionUpdate":"tool_call","toolCallId":"t1","name":"watchtower_today","title":"today","kind":"other","status":"pending","rawInput":{}`) +
		update(`"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed","content":[]`) +
		update(`"sessionUpdate":"agent_message_chunk","messageId":"m2","content":{"type":"text","text":"Done"}`) +
		`{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`
	read := func(v2 bool) (all []ai.StreamChunk) {
		c := scripted(t, map[string]string{"session/prompt": turn}).client(t, "", "x.db")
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
	c.SetMCPArgs([]string{"--chat", "--surface", "target", "--conversation", "12", "--turn", "t1"})
	c.SetMCPEnvVars([]string{"WT_TEST_SOCKET", "WT_TEST_UNSET"})
	_, _, err := c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, providers.ToolPreflight, c.InvocationProfile())
	assert.JSONEq(t, `{"permissions":[{"action":"*","resource":"*","effect":"deny"},`+
		`{"action":"watchtower_*","resource":"*","effect":"allow"}],"agents":{"title":{"disabled":true}}}`, privateConfig(t, f, "opencode-llm-tools"))
	c.SetNoMCPServers()
	_, _, err = c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, providers.ReviewReadonly, c.InvocationProfile())
	got := f.requests(t, "session/new")
	// The conversation's number is how the server finds the chat's brainstorm
	// (TGT-BRIEF-03).
	assert.Contains(t, got[0], `"args":["mcp","--db-path","x.db","--chat","--surface","target","--conversation","12","--turn","t1"]`)
	assert.Contains(t, got[0], `"env":[{"name":"WT_TEST_SOCKET","value":"sock"}]`)
	assert.Contains(t, got[1], `"mcpServers":[]`)

	// No servers is no tools: a gate does not bring them back.
	c.SetGate(func(context.Context, Approval) (bool, error) { return true, nil })
	_, _, err = c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Contains(t, privateConfig(t, f, "opencode-llm"), `"deny"`)
}

// privateConfig is the opencode.json of the last call, which used folder.
func privateConfig(t *testing.T, f *fakeLLM, folder string) string {
	t.Helper()
	dir := filepath.Join(f.env.Config.WorkspaceDir(), "harness", folder)
	assert.True(t, slices.Contains(opencodetest.Environ(t, f.bin), configDirEnv+"="+dir), "%s was not used", folder) // the environment stays out of the log
	raw, err := os.ReadFile(filepath.Join(dir, configName))
	require.NoError(t, err)
	return string(raw)
}

// gatedFolder is the name of a gated call's folder without providers.
func gatedFolder(t *testing.T) string {
	t.Helper()
	dir, err := writeCallConfigIn(filepath.Join(t.TempDir(), "harness"), gatedTools, ownerProviders{})
	require.NoError(t, err)
	return filepath.Base(dir)
}

// The rules of a gated call are in the name of its folder: a version of ours
// with other rules writes another one, and not over the rules this one is
// about to start on.
func TestOpenCodeGatedFolderIsNamedByItsRules(t *testing.T) {
	root := filepath.Join(t.TempDir(), "harness")
	dir, err := writeCallConfigIn(root, gatedTools, ownerProviders{})
	require.NoError(t, err)
	assert.Regexp(t, `^opencode-llm-gated-[0-9a-f]{16}$`, filepath.Base(dir))
	assert.True(t, sessionFolder(dir), "still known as ours")
	raw, err := os.ReadFile(filepath.Join(dir, configName))
	require.NoError(t, err)

	now := gatedActions
	t.Cleanup(func() { gatedActions = now })
	gatedActions = []string{"*"} // the rule of an older version
	older, err := writeCallConfigIn(root, gatedTools, ownerProviders{})
	require.NoError(t, err)
	assert.NotEqual(t, dir, older)
	after, err := os.ReadFile(filepath.Join(dir, configName))
	require.NoError(t, err)
	assert.Equal(t, string(raw), string(after))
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

	assert.JSONEq(t, `{"permissions":[{"action":"*","resource":"*","effect":"deny"},
		{"action":"read","resource":"*","effect":"ask"},{"action":"edit","resource":"*","effect":"ask"},
		{"action":"glob","resource":"*","effect":"ask"},{"action":"grep","resource":"*","effect":"ask"},
		{"action":"shell","resource":"*","effect":"ask"},{"action":"webfetch","resource":"*","effect":"ask"},
		{"action":"websearch","resource":"*","effect":"ask"},{"action":"skill","resource":"*","effect":"ask"},
		{"action":"subagent","resource":"*","effect":"ask"},{"action":"watchtower_*","resource":"*","effect":"ask"}],"agents":{"title":{"disabled":true}}}`,
		privateConfig(t, f, gatedFolder(t)), "apart from the calls without a gate")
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

// The replay goes into a new session only, ahead of the message: the first
// one, and the one after a process that was lost between two turns.
func TestOpenCodeChatReplay(t *testing.T) {
	f := scripted(t, nil)
	c := f.client(t, "", "")
	c.KeepSession()
	turn := func(sid string) string {
		c.SetReplay("the chat so far\n\n")
		_, sid = ask(t, c, sid)
		return sid
	}
	sid := turn(turn(""))
	_ = c.live.conn.Close()
	sid = turn(sid)
	_, _ = ask(t, c, "") // set for one run only
	prompts := f.requests(t, "session/prompt")
	require.Len(t, prompts, 4)
	for n, want := range []bool{true, false, true, false} {
		assert.Equal(t, want, strings.Contains(prompts[n], `Request:\n\nthe chat so far\n\nhi`), "turn %d", n+1)
	}
	assert.Equal(t, 3, f.launches(t))
	assert.Equal(t, "ses_1", sid)
}

// toolTurns is an answer of n model turns, one watchtower call in each but
// the last.
func toolTurns(n int) string {
	var b strings.Builder
	update := func(kind, id, rest string) {
		b.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"` + kind +
			`","toolCallId":"` + id + `",` + rest + `}}}` + "\n")
	}
	for i := range n - 1 {
		id := "t" + strconv.Itoa(i)
		update("tool_call", id, `"name":"watchtower_list_targets","title":"x","status":"pending"`)
		update("tool_call_update", id, `"status":"completed","rawInput":{}`)
	}
	return b.String()
}

// AUTO-08's cap on this transport: the call stops when its model turn n+1
// begins, whether OpenCode goes on or is done by then.
func TestOpenCodeMaxTurns(t *testing.T) {
	for name, tc := range map[string]struct {
		answer  string
		stopped bool
	}{
		"twelve":                 {toolTurns(12) + stops("end_turn"), false},
		"thirteen, already done": {toolTurns(13) + stops("end_turn"), true},
		"thirteen, going on":     {toolTurns(13) + saysHello, true},
	} {
		t.Run(name, func(t *testing.T) {
			quickGrace(t)
			calls := ledger(t)
			f := scripted(t, map[string]string{"session/prompt": tc.answer})
			c := f.client(t, "", "x.db")
			c.SetMaxTurns(12)
			text, _, err := c.QuerySync(t.Context(), "", "hi", "")
			if !tc.stopped {
				require.NoError(t, err)
				assert.Equal(t, "Hello", text)
				return
			}
			assert.Equal(t, providers.Budget, failureOf(t, err).Category)
			assert.Contains(t, err.Error(), "stopped after 12 model turns")
			assert.Equal(t, 1, f.launches(t))
			assert.Len(t, calls(), 1, "the tokens were spent")
			pid, convErr := strconv.Atoi(strings.TrimSpace(readFile(t, f.got+".pid")))
			require.NoError(t, convErr)
			assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "reaped; its group is acpkit's to prove")
		})
	}
}

// OpenCode announces the calls of one message and then runs them one by one:
// that is one model turn, however many calls it has.
func TestOpenCodeMaxTurns_ManyToolsOfOneMessage(t *testing.T) {
	var b strings.Builder
	update := func(id, rest string) {
		b.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"toolCallId":"` + id + `",` + rest + `}}}` + "\n")
	}
	for i := range 13 {
		update("t"+strconv.Itoa(i), `"sessionUpdate":"tool_call","name":"watchtower_list_targets","title":"x","status":"pending"`)
	}
	for i := range 13 {
		update("t"+strconv.Itoa(i), `"sessionUpdate":"tool_call_update","status":"in_progress"`)
		update("t"+strconv.Itoa(i), `"sessionUpdate":"tool_call_update","status":"completed"`)
	}
	c := scripted(t, map[string]string{"session/prompt": b.String() + stops("end_turn")}).client(t, "", "x.db")
	c.SetMaxTurns(2)
	text, _, err := c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)
}

func TestOpenCodeTurnLimit(t *testing.T) {
	text := acpkit.Step{Kind: acpkit.StepMessage}
	message := func(id string) acpkit.Step { return acpkit.Step{Kind: acpkit.StepMessage, ID: id} }
	thought := func(id string) acpkit.Step { return message(id + ":reasoning:0") }
	announce := func(id string) acpkit.Step { return acpkit.Step{Kind: acpkit.StepAnnounced, ID: id} }
	start := func(id string) acpkit.Step { return acpkit.Step{Kind: acpkit.StepStarted, ID: id} }
	end := func(id string) acpkit.Step { return acpkit.Step{Kind: acpkit.StepEnded, ID: id} }
	for name, tc := range map[string]struct {
		steps []acpkit.Step
		want  int
	}{
		"text":                    {[]acpkit.Step{text, text}, 1},
		"text, then its tool":     {[]acpkit.Step{text, announce("a"), start("a"), end("a")}, 1},
		"the answer after a tool": {[]acpkit.Step{announce("a"), start("a"), end("a"), text}, 2},
		"text while a tool runs": {[]acpkit.Step{
			announce("a"), start("a"), announce("b"), start("b"), end("a"), text, end("b"), text,
		}, 2},
		"tools one after another": {[]acpkit.Step{announce("a"), start("a"), end("a"), announce("b"), start("b"), end("b")}, 2},
		"announced together, run in sequence": {[]acpkit.Step{
			announce("a"), announce("b"), announce("c"), start("a"), end("a"), start("b"), end("b"), start("c"), end("c"),
		}, 1},
		"the same, then the answer": {[]acpkit.Step{
			thought("1"), announce("a"), announce("b"), announce("c"), end("a"), end("b"), end("c"), message("2"), message("2"),
		}, 2},
		"a tool for each message": {[]acpkit.Step{
			message("1"), announce("a"), end("a"), message("2"), announce("b"), end("b"), message("3"),
		}, 3},
		"messages without a tool":          {[]acpkit.Step{message("1"), message("2")}, 2},
		"a thought, then its text":         {[]acpkit.Step{thought("1"), thought("1"), message("1")}, 1},
		"a tool ahead of its own text":     {[]acpkit.Step{announce("a"), message("1"), end("a"), message("2")}, 2},
		"a tool turn between two messages": {[]acpkit.Step{message("1"), announce("a"), end("a"), announce("b"), end("b"), message("2")}, 3},
		"a tool that never returned hides turns without an id": {[]acpkit.Step{
			announce("a"), start("a"), announce("b"), start("b"), end("b"), text, message("2"),
		}, 2},
		"a call that never ran": {[]acpkit.Step{announce("a"), announce("b"), end("a"), message("2")}, 2},
	} {
		l := turnLimit(0)
		for _, s := range tc.steps {
			assert.False(t, l.Passed(s), "%s: 0 is no limit", name)
		}
		assert.Equal(t, tc.want, l.Turns(), name)
	}
}

// OpenCode's usage_update marks no model turn: wherever it comes, it neither
// begins nor ends one.
func TestOpenCodeMaxTurns_UsageIsNoTurn(t *testing.T) {
	const usage = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"usage_update","used":10,"size":100}}}` + "\n"
	noisy := usage
	for line := range strings.Lines(toolTurns(12)) {
		noisy += line + usage + usage
	}
	c := scripted(t, map[string]string{"session/prompt": noisy + stops("end_turn")}).client(t, "", "x.db")
	c.SetMaxTurns(12)
	text, _, err := c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)

	quickGrace(t)
	c = scripted(t, map[string]string{"session/prompt": noisy + stops("end_turn")}).client(t, "", "x.db")
	c.SetMaxTurns(11)
	_, _, err = c.QuerySync(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Budget, failureOf(t, err).Category, "still counted by the stream")
}
