package copilot

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/llmclient"
	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

const responseMark = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":10,"size":100}}}` + "\n"

func toolLines(ids ...string) string {
	var b strings.Builder
	line := func(update string) {
		b.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{` + update + `}}}` + "\n")
	}
	for _, id := range ids {
		line(`"sessionUpdate":"tool_call","toolCallId":"` + id + `","title":"list_targets","kind":"other","status":"pending","rawInput":{}`)
	}
	for _, id := range ids {
		line(`"sessionUpdate":"tool_call_update","toolCallId":"` + id + `","status":"completed","rawOutput":{"content":"none"}`)
	}
	return b.String()
}

// responses is n model responses, a tool step each but the last, which is the
// answer; marker goes ahead of each.
func responses(n int, marker string) string {
	var b strings.Builder
	for i := range n - 1 {
		b.WriteString(marker + toolLines(fmt.Sprintf("t%d", i)))
	}
	return b.String() + marker + turnAnswer
}

// goesOn is lines of a turn without its end.
func goesOn(lines string) string {
	at := strings.LastIndex(lines, "\n")
	return lines[:at]
}

// AUTO-08's cap on this transport: the call stops when model response n+1
// begins, whether Copilot goes on or is done by then, and nothing is left of it.
func TestCopilotMaxTurns(t *testing.T) {
	tools := func(n int) []string {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = "p" + strconv.Itoa(i)
		}
		return ids
	}
	oneByOne := ""
	for _, id := range tools(13) {
		oneByOne += toolLines(id)
	}
	for name, tc := range map[string]struct {
		answer  string
		max     int
		stopped bool
	}{
		"twelve":                               {responses(12, responseMark), 12, false},
		"thirteen, already done":               {responses(13, responseMark), 12, true},
		"thirteen, going on":                   {goesOn(responses(13, responseMark)), 12, true},
		"thirteen, no limit":                   {responses(13, responseMark), 0, false},
		"many tools of one response":           {responseMark + toolLines(tools(13)...) + responseMark + turnAnswer, 2, false},
		"the same, one after another":          {responseMark + oneByOne + responseMark + turnAnswer, 2, false},
		"twelve, by a Copilot without marks":   {responses(12, ""), 12, false},
		"thirteen, by a Copilot without marks": {responses(13, ""), 12, true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f, _ := scripted(t, map[string]string{"session/prompt": tc.answer})
			f.writesHome(t)
			p, done, err := Module{}.NewAgentClient(llmclient.Options{Config: f.cfg, DBPath: "x.db", MaxTurns: tc.max})
			require.NoError(t, err)
			defer done()
			text, _, err := p.QuerySync(ctxFor(t), "", "hi", "")
			require.Len(t, calls(), 1, "the tokens were spent")
			if !tc.stopped {
				require.NoError(t, err)
				assert.Equal(t, "Hello", text)
				return
			}
			assert.Equal(t, providers.Budget, failureOf(t, err).Category)
			assert.Contains(t, err.Error(), "stopped after 12 model turns")
			assert.Empty(t, text)
			assert.Len(t, f.launches(t), 1, "no second try")
			raw, err := os.ReadFile(f.temp)
			require.NoError(t, err)
			pid, err := strconv.Atoi(strings.Fields(string(raw))[0])
			require.NoError(t, err)
			assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "reaped; its group is acpkit's to prove")
			entries, err := os.ReadDir(f.privateHome())
			require.NoError(t, err)
			assert.Empty(t, entries, "its home is gone")
		})
	}
}

// A call stopped at the limit keeps the tokens Copilot tells in its answer to
// the cancel.
func TestCopilotMaxTurns_KeepsTheTokens(t *testing.T) {
	calls := ledger(t)
	f, got := scripted(t, map[string]string{
		"session/prompt": goesOn(responses(13, responseMark)),
		"session/cancel": `{"jsonrpc":"2.0","id":%ASK%,"result":{"stopReason":"cancelled","usage":{"inputTokens":7,"outputTokens":20,"cachedReadTokens":1000,"totalTokens":1027}}}`,
	})
	c := NewClient("m", "x.db", f.cfg)
	c.SetMaxTurns(12)
	_, _, err := c.QuerySync(ctxFor(t), "", "hi", "")
	assert.Equal(t, providers.Budget, failureOf(t, err).Category)
	raw, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(raw), `"method":"session/cancel"`))
	require.Len(t, calls(), 1)
	row := calls()[0]
	assert.False(t, row.Estimated)
	assert.False(t, row.OK)
	assert.Equal(t, llmusage.Tokens{Input: 7, Output: 20, CacheRead: 1000}, row.Tokens)
}

// A refusal in the last turn allowed stays the reason, though Copilot's notice
// of it reads as one more turn when nothing marks the responses.
func TestCopilotMaxTurns_RefusalIsNoBudget(t *testing.T) {
	asks := `{"jsonrpc":"2.0","id":900,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"toolCallId":"t11","title":"bash","kind":"execute","status":"pending"},"options":[{"optionId":"allow_once","name":"Allow","kind":"allow_once"},{"optionId":"reject_once","name":"Reject","kind":"reject_once"}]}}`
	f, got := scripted(t, map[string]string{
		"server": "fast",
		"session/prompt": strings.TrimSuffix(goesOn(responses(12, "")), "\n") + "\n" +
			strings.SplitAfter(toolLines("t11"), "\n")[0] + asks,
		"refused": `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"t11","status":"failed"}}}
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Info: Operation cancelled by user"}}}}`,
		"session/cancel": `{"jsonrpc":"2.0","id":%ASK%,"result":{"stopReason":"end_turn"}}`,
	})
	c := NewClient("m", "x.db", f.cfg)
	c.SetMaxTurns(12)
	_, _, err := c.QuerySync(ctxFor(t), "", "hi", "")
	assert.ErrorIs(t, err, ErrToolRefused)
	raw, rerr := os.ReadFile(got)
	require.NoError(t, rerr)
	assert.Contains(t, string(raw), `"method":"session/cancel"`, "the notice passed the limit")
}

// The owner's cancel stays a cancel under a limit that was not reached.
func TestCopilotMaxTurns_CancelIsNoBudget(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/prompt": goesOn(responses(2, responseMark))})
	c := NewClient("m", "x.db", f.cfg)
	c.SetMaxTurns(12)
	c.EmitToolEvents()
	ctx, cancel := context.WithCancel(ctxFor(t))
	defer cancel()
	out, errs, _ := c.Query(ctx, "", "hi", "")
	for chunk := range out {
		if strings.Contains(chunk.Text, "Hello") {
			cancel()
		}
	}
	err := <-errs
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
	assert.NotContains(t, err.Error(), "model turns")
}
