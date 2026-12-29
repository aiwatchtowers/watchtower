package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// noUsage is what agy sends ahead of a prompt's first response, and in a turn
// it cannot run.
var noUsage = update(`"sessionUpdate":"usage_update","used":0,"size":1048576`)

func message(id, text string) string {
	return update(fmt.Sprintf(`"sessionUpdate":"agent_message_chunk","messageId":%q,"content":{"type":"text","text":%q}`, id, text))
}

// tool is one call of our tool, from its announcement to its end.
func tool(id string) []string {
	return []string{
		toolCall("tool_call", "pending", id, mcpTool, ownInput), asks(id, mcpTool, ownInput),
		toolCall("tool_call_update", "in_progress", id, mcpTool, ownInput),
		toolCall("tool_call_update", "completed", id, mcpTool, ownInput),
	}
}

// toolTurns is n responses with a tool step each. A marked one has its
// usage_update ahead of the step, as in the captured turn.
func toolTurns(n int, marked bool) []string {
	var steps []string
	for i := range n {
		if marked {
			steps = append(steps, used(i+1, i+1))
		}
		steps = append(steps, tool(fmt.Sprintf("t%d", i))...)
	}
	return steps
}

func seq(parts ...any) string {
	var steps []string
	for _, p := range parts {
		if many, ok := p.([]string); ok {
			steps = append(steps, many...)
		} else {
			steps = append(steps, p.(string))
		}
	}
	return play(steps...)
}

// AUTO-08's cap on this transport: the call stops at the model response after
// the last one allowed, whether agy goes on, is done or is gone by then, and
// nothing is left of it. No capture has a session/cancel: every answer to it
// here ("cancelled" behind an "await") is made up.
func TestAgyMaxTurns(t *testing.T) {
	done, answer := endsWith("end_turn"), message("last", "Hello")
	var texts, noise, parallel, oneByOne []string
	for i := range 13 {
		id := fmt.Sprintf("p%d", i)
		texts = append(texts, message(id, "x"), used(i+1, i+1))
		noise = append(noise, noUsage)
		parallel = append(parallel, toolCall("tool_call", "pending", id, mcpTool, ownInput))
		oneByOne = append(oneByOne, tool(id)...)
	}
	for i := range 13 {
		id := fmt.Sprintf("p%d", i)
		parallel = append(parallel, asks(id, mcpTool, ownInput), toolCall("tool_call_update", "in_progress", id, mcpTool, ownInput))
	}
	for i := range 13 {
		parallel = append(parallel, toolCall("tool_call_update", "completed", fmt.Sprintf("p%d", i), mcpTool, ownInput))
	}
	for name, tc := range map[string]struct {
		prompt  string
		max     int
		stopped bool
	}{
		"twelve":                                 {seq(noUsage, toolTurns(11, true), answer, used(12, 12), done), 12, false},
		"thirteen, already done":                 {seq(noUsage, toolTurns(12, true), answer, used(13, 13), done), 12, true},
		"thirteen, the answer is in, going on":   {seq(toolTurns(12, true), answer, used(13, 13), `{"do":"await"}`, endsWith("cancelled")), 12, true},
		"thirteen, all tools":                    {seq(toolTurns(12, true), used(13, 13), `{"do":"await"}`, endsWith("cancelled")), 12, true},
		"thirteen, the cancel is not heeded":     {seq(toolTurns(12, true), used(13, 13), `{"do":"hang"}`), 12, true},
		"thirteen, gone behind the last":         {seq(toolTurns(12, true), used(13, 13), `{"do":"exit"}`), 12, true},
		"thirteen, gone behind the cancel":       {seq(toolTurns(12, true), used(13, 13), `{"do":"await"}`, `{"do":"exit"}`), 12, true},
		"thirteen of text alone":                 {seq(texts, `{"do":"await"}`, endsWith("cancelled")), 12, true},
		"thirteen, no limit":                     {seq(toolTurns(12, true), answer, used(13, 13), done), 0, false},
		"many tools of one response":             {seq(used(1, 1), parallel, answer, used(2, 2), done), 2, false},
		"the same, one after another":            {seq(used(1, 1), oneByOne, answer, used(2, 2), done), 2, false},
		"updates without a turn's usage":         {seq(noise, toolTurns(11, true), noise, answer, used(12, 12), done), 12, false},
		"twelve, by an agy without marks":        {seq(noise, toolTurns(11, false), answer, noise, done), 12, false},
		"thirteen, by an agy without marks":      {seq(toolTurns(12, false), answer, `{"do":"await"}`, endsWith("cancelled")), 12, true},
		"thirteen of text alone, without a mark": {seq(noise, textOnly(13), `{"do":"await"}`, endsWith("cancelled")), 12, true},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(tc.prompt, `"hang"`) {
				shortGrace(t)
			}
			calls := ledger(t)
			f := newFakeAgy(t)
			p, end, err := module{}.NewAgentClient(llmclient.Options{Config: f.cfg, DBPath: "x.db", MaxTurns: tc.max})
			require.NoError(t, err)
			defer end()
			text, _, err := p.QuerySync(ctxFor(t), "", tc.prompt, "")
			require.Len(t, calls(), 1, "the tokens were spent")
			assert.Equal(t, !tc.stopped, calls()[0].OK)
			f.assertGone(t)
			assert.Empty(t, f.rootsLeft(t))
			if !tc.stopped {
				require.NoError(t, err, logredact.Full(err))
				assert.Equal(t, "Hello", text)
				return
			}
			assert.Equal(t, providers.Budget, failureOf(t, err).Category, logredact.Full(err))
			assert.Contains(t, err.Error(), "stopped after 12 model turns")
			assert.Empty(t, text)
			assert.Len(t, f.launches(t), 1, "no second try")
			if strings.Contains(tc.prompt, "turnUsage") {
				assert.Equal(t, llmusage.Tokens{Input: 13, Output: 13, CacheRead: 3}, calls()[0].Tokens)
				assert.False(t, calls()[0].Estimated)
			}
		})
	}
}

func textOnly(n int) []string {
	var steps []string
	for i := range n {
		steps = append(steps, message(fmt.Sprintf("m%d", i), "x"))
	}
	return steps
}

// Only an update with a turn's usage marks a response; the captured turn has
// three and the empty one ahead of them.
func TestAgyTurnMarker(t *testing.T) {
	var turn []struct {
		Params struct{ Update json.RawMessage }
	}
	require.NoError(t, json.Unmarshal(readFile(t, "testdata/l0/acp_prompt_mcp_turn.golden.json"), &turn))
	var marks, updates int
	for _, m := range turn {
		if strings.Contains(string(m.Params.Update), `"usage_update"`) {
			updates++
			if turnMarker(m.Params.Update) {
				marks++
			}
		}
	}
	assert.Equal(t, 4, updates)
	assert.Equal(t, 3, marks)
	for _, raw := range []string{``, `{}`, `{"used":7}`, `{"_meta":{}}`, `{"_meta":{"antigravity":{}}}`, `{"_meta":{"antigravity":{"turnUsage":null}}}`} {
		assert.False(t, turnMarker(json.RawMessage(raw)), raw)
	}
}

// A refused tool is the reason of the run it ended, on either side of the
// limit.
func TestAgyMaxTurns_RefusalIsNoBudget(t *testing.T) {
	foreign := toolCall("tool_call", "completed", "f", "run_command", `{"CommandLine":"ls"}`)
	nameless := toolCall("tool_call", "completed", "f", "", ownInput) // the kit refuses it without the guard
	otherServer := toolCall("tool_call", "completed", "f", mcpTool, strings.Replace(ownInput, "watchtower", "elsewhere", 1))
	for name, steps := range map[string][]string{
		"a foreign tool ahead of the limit": {used(1, 1), foreign, used(2, 2), `{"do":"hang"}`},
		"a foreign tool past the limit":     {used(1, 1), used(2, 2), foreign, `{"do":"hang"}`},
		"a nameless tool below the limit":   {used(1, 1), nameless, `{"do":"hang"}`},
		"another server ahead of the limit": {used(1, 1), otherServer, used(2, 2), `{"do":"hang"}`},
		"another server past the limit":     {used(1, 1), used(2, 2), otherServer, `{"do":"hang"}`},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := newFakeAgy(t)
			c := NewClient("", "x.db", f.cfg)
			c.SetMaxTurns(1)
			text, _, err := c.QuerySync(ctxFor(t), "", play(steps...), "")
			assertRefused(t, f, text, err)
			assert.NotContains(t, err.Error(), "model turns")
			assert.Len(t, calls(), 1)
		})
	}
}

// ended is a context the test ends itself, with the reason it wants: a real
// deadline cannot be timed to the cap.
type ended struct {
	context.Context
	done chan struct{}
	why  error
}

func (c *ended) Done() <-chan struct{} { return c.done }

func (c *ended) Err() error {
	select {
	case <-c.done:
		return c.why
	default:
		return c.Context.Err()
	}
}

// The caller's reason stays, also when its context ends while the turn that the
// cap has cancelled is still ending.
func TestAgyMaxTurns_CancelIsNoBudget(t *testing.T) {
	was := agentGrace
	agentGrace = 3 * time.Second // the call is still ending when its context ends
	t.Cleanup(func() { agentGrace = was })
	below := []string{message("1", "Hello"), used(1, 1), `{"do":"hang"}`}
	past := []string{used(1, 1), message("2", "Hello"), used(2, 2), `{"do":"hang"}`}
	for name, tc := range map[string]struct {
		steps []string
		why   error
		want  providers.ErrorCategory
		cap   bool // the context ends once agy has the cap's cancel
	}{
		"a cancel below the limit":  {below, context.Canceled, providers.Cancelled, false},
		"a cancel past the limit":   {past, context.Canceled, providers.Cancelled, true},
		"a deadline past the limit": {past, context.DeadlineExceeded, providers.Timeout, true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := newFakeAgy(t)
			ctx := &ended{ctxFor(t), make(chan struct{}), tc.why}
			end := sync.OnceFunc(func() { close(ctx.done) })
			defer context.AfterFunc(ctx.Context, func() {
				t.Error("the call did not end in time")
				end()
			})()
			c := NewClient("", "x.db", f.cfg)
			c.SetMaxTurns(1)
			failed := make(chan error, 1)
			go func() {
				_, _, _, err := oneShot(ctx, c.request("", play(tc.steps...)), false, func(ai.StreamChunk) {
					if !tc.cap {
						end()
					}
				})
				failed <- err
			}()
			if tc.cap {
				// Nothing but the cap cancels here before end.
				assert.Eventually(t, func() bool {
					got, _ := os.ReadFile(filepath.Join(f.dir, "got"))
					return strings.Contains(string(got), "session/cancel")
				}, 25*time.Second, 5*time.Millisecond)
				end()
			}
			err := <-failed
			assert.Equal(t, tc.want, failureOf(t, err).Category, logredact.Full(err))
			assert.Len(t, calls(), 1)
			f.assertGone(t)
		})
	}
}

// Without a cap too, a foreign tool that agy names behind its finished answer
// fails the turn, when it is seen before the turn has ended.
func TestAgyForeignToolBehindTheAnswer(t *testing.T) {
	f := newFakeAgy(t)
	c := NewClient("", "x.db", f.cfg)
	r := c.request("", play(says("Hello"), endsWith("end_turn"), toolCall("tool_call", "completed", "f", "run_command", `{"CommandLine":"ls"}`)))
	blocks, err := promptBlocks(r.system, r.user, r.images)
	require.NoError(t, err)
	a, err := open(ctxFor(t), r)
	require.NoError(t, err, logredact.Full(err))
	defer a.end()
	// The turn waits for its reader, so it is open until the tool was refused.
	text, _, _, err := a.turn(ctxFor(t), r, time.Now(), blocks, false, func(ai.StreamChunk) {
		assert.Eventually(t, func() bool { return a.guard.err() != nil }, 25*time.Second, time.Millisecond)
	})
	a.end()
	assertRefused(t, f, text, err)
}

// Each call of a kept session is counted anew. One stopped at the limit ends
// its process, so nothing of it reaches the next call, which has a new one.
func TestAgyMaxTurns_KeptSession(t *testing.T) {
	f := newFakeAgy(t)
	c := chat(t, f)
	c.SetMaxTurns(2)
	two := seq(toolTurns(1, true), message("m", "Hello"), used(2, 2), endsWith("end_turn"))
	session := ""
	for range 3 {
		a := ask(t, c, two, session)
		require.NoError(t, a.err, logredact.Full(a.err))
		assert.Equal(t, "Hello", strings.TrimSpace(a.text))
		session = a.id
	}
	assert.Len(t, f.launches(t), 1, "the same process")

	a := ask(t, c, seq(toolTurns(2, true), used(3, 3), `{"do":"await"}`, endsWith("cancelled"), message("old", "LEFT"), used(4, 4)), session)
	assert.Equal(t, providers.Budget, failureOf(t, a.err).Category)
	assert.Len(t, a.tools, 4, "the steps within the limit were shown")
	f.assertGone(t)

	c.SetReplay("so far ")
	a = ask(t, c, two, session)
	require.NoError(t, a.err, logredact.Full(a.err))
	assert.Equal(t, "Hello", strings.TrimSpace(a.text))
	assert.NotEqual(t, session, a.id)
	assert.Len(t, f.launches(t), 2)
	prompts := f.requests(t, "session/prompt")
	assert.Contains(t, prompts[len(prompts)-1], "so far ")
}
