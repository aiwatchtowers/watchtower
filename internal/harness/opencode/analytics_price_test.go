package opencode

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentreport"
	"watchtower/internal/pricing"
)

// pricedMsg is an answer of model id of provider with OpenCode's own cost ("" =
// it names none) and token counts.
func pricedMsg(id string, ms int, provider, model, cost, tokens string, content ...string) string {
	if cost != "" {
		cost = `"cost":` + cost + `,`
	}
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d,"streamed":%d,"completed":%d},
		"model":{"id":%q,"providerID":%q,"variant":"default"},%s"tokens":%s,"content":[%s]}`,
		id, msAt+ms, msAt+ms+1, msAt+ms+2, model, provider, cost, tokens, strings.Join(content, ","))
}

func tokensOf(input, output, reasoning, read, write int) string {
	return fmt.Sprintf(`{"input":%d,"output":%d,"reasoning":%d,"cache":{"read":%d,"write":%d}}`, input, output, reasoning, read, write)
}

// overview imports the export and builds the week's report of it.
func overview(t *testing.T, messages ...string) *agentreport.Overview {
	t.Helper()
	g := newAnalyticsRig(t, script(docOf(feedConv, "", messages...)))
	g.scan()
	at := time.UnixMilli(msAt).UTC()
	ov, err := agentreport.BuildOverview(g.d, g.al, g.wb, at.Add(-24*time.Hour), at.Add(6*24*time.Hour), agentreport.English, "")
	require.NoError(t, err)
	require.NoError(t, ov.AddSpend(t.Context(), g.d, g.al, at.Add(-24*time.Hour), at.Add(6*24*time.Hour), time.UTC))
	c := ov.Spend.Categories
	assert.InDelta(t, ov.Totals.CostUSD, c.Work+c.Instructions+c.Tooling+c.Output+c.NotMeasured, 1e-9, "the parts add up to OpenCode's total")
	for _, v := range []float64{c.Work, c.Instructions, c.Tooling, c.Output, c.NotMeasured} {
		assert.GreaterOrEqual(t, v, 0.0)
	}
	return ov
}

func hintsOf(ov *agentreport.Overview, id string) (out []agentreport.Hint) {
	for _, h := range ov.Hints {
		if h.ID == id {
			out = append(out, h)
		}
	}
	return out
}

// readsThroughShell is a conversation whose second answer carries a file that
// `cat` printed.
func readsThroughShell(provider, model, cost string) []string {
	cat := strings.Replace(toolItem("call_1", "shell", "completed", 11, `{"command":"cat a.go"}`, `{"exit":0}`),
		`"text":"out"`, `"text":"`+strings.Repeat("x", 400_000)+`"`, 1)
	return []string{userMsg("msg_1", 0),
		pricedMsg("msg_2", 10, provider, model, cost, tokensOf(1000, 100, 0, 0, 0), cat),
		pricedMsg("msg_3", 20, provider, model, cost, tokensOf(100_000, 100, 0, 1000, 0)),
		idleMsg("msg_4", 30, "succeeded")}
}

// C4 through the real import: an export, the importer, the report.
func TestOpenCodeAnalyticsShellReadsReachC4(t *testing.T) {
	for _, m := range [][2]string{{"anthropic", "claude-opus-4-6"}, {"openai", "gpt-5.5"}} {
		ov := overview(t, readsThroughShell(m[0], m[1], "20")...)
		assert.InDelta(t, 40, ov.Totals.CostUSD, 1e-9, "OpenCode's own total")
		hs := hintsOf(ov, "C4")
		require.Len(t, hs, 1, m)
		assert.Contains(t, hs[0].Finding, "the read, grep and glob tools", "OpenCode's own advice")
		require.Len(t, hs[0].Evidence, 1)
		assert.Equal(t, feedConv, hs[0].Evidence[0].Ref)
		assert.Equal(t, m[0]+"/"+m[1], ov.Sessions[0].Model, "the stored model keeps its provider")
	}
	// A reseller, a local model and a free one: nothing is known, or spent.
	for _, m := range [][3]string{{"openrouter", "anthropic/claude-opus-4-6", "20"}, {"ollama", "local-model", "0"},
		{"anthropic", "claude-opus-4-6", "0"}, {"anthropic", "claude-opus-4-6", ""}} {
		ov := overview(t, readsThroughShell(m[0], m[1], m[2])...)
		assert.Empty(t, hintsOf(ov, "C4"), m)
		assert.InDelta(t, ov.Totals.CostUSD, ov.Spend.Categories.NotMeasured, 1e-9, m)
	}
}

// Answers of several models in one conversation: each is split by its own
// price or not at all. They have output only, so all a known one costs is
// Output.
func TestOpenCodeAnalyticsSplitOfMixedModels(t *testing.T) {
	out := tokensOf(0, 60, 40, 0, 0)
	ov := overview(t,
		pricedMsg("msg_1", 10, "anthropic", "claude-opus-4-6", "1", out),
		pricedMsg("msg_2", 20, "openai", "gpt-5.5", "2", out),
		pricedMsg("msg_3", 30, "openrouter", "anthropic/claude-opus-4-6", "4", out),
		pricedMsg("msg_4", 40, "anthropic", "claude opus", "8", out), // stored as "unknown"
		pricedMsg("msg_5", 50, "", "claude-opus-4-6", "16", out),     // no provider named
		pricedMsg("msg_6", 60, "ollama", "local-model", "0", out),
		pricedMsg("msg_7", 70, "anthropic", "claude-opus-4-6", "", out),
		pricedMsg("msg_8", 80, "anthropic", "claude-opus-4-6", "32", tokensOf(1000, -50, 0, 0, 0)),  // no usage of any answer
		pricedMsg("msg_9", 90, "anthropic", "claude-opus-4-6", "64", tokensOf(1000, -50, 60, 0, 0)), // nor is this, with a sum above 0
		pricedMsg("msg_a", 100, "anthropic", "claude-opus-4-6", "-128", out),                        // no cost
		pricedMsg("msg_b", 110, "", "anthropic/claude-opus-4-6", "256", out),                        // no provider named
	)
	assert.InDelta(t, 383, ov.Totals.CostUSD, 1e-9)
	assert.InDelta(t, 3, ov.Spend.Categories.Output, 1e-9)
	assert.InDelta(t, 380, ov.Spend.Categories.NotMeasured, 1e-9)
}

// Reasoning is in the stored output already: it weighs once.
func TestOpenCodeAnalyticsReasoningWeighsOnce(t *testing.T) {
	r, ok := pricing.Rates("claude-opus-4-6")
	require.True(t, ok)
	ov := overview(t, pricedMsg("msg_1", 10, "anthropic", "claude-opus-4-6", "10", tokensOf(1000, 60, 40, 0, 0)))
	assert.InDelta(t, 10*100*r.Output/(1000*r.Input+100*r.Output), ov.Spend.Categories.Output, 1e-9)
}

func TestListPriceModel(t *testing.T) {
	for stored, want := range map[string]string{
		"anthropic/claude-opus-4-6":            "claude-opus-4-6",
		"anthropic/claude-haiku-4-5-20251001":  "claude-haiku-4-5-20251001",
		"openai/gpt-5.5":                       "gpt-5.5",
		"openai/gpt-5.3-codex":                 "gpt-5.3-codex",
		"openai/claude-opus-4-6":               "", // the other vendor's name
		"anthropic/gpt-5.5":                    "",
		"openrouter/anthropic/claude-opus-4-6": "",
		"amazon-bedrock/claude-opus-4-6":       "",
		"google-vertex/claude-opus-4-6":        "",
		"azure/gpt-5.5":                        "",
		"github-copilot/gpt-5.5":               "",
		"opencode/claude-opus-4-6":             "",
		"ollama/local-model":                   "",
		"Anthropic/claude-opus-4-6":            "",
		"claude-opus-4-6":                      "",
		"unknown":                              "",
		"/claude-opus-4-6":                     "",
		"/anthropic/claude-opus-4-6":           "", // an export without a provider
		"anthropic/":                           "",
		"":                                     "",
	} {
		assert.Equal(t, want, listPriceModel(stored), stored)
	}
	// Not our names: the exact table has no price for them.
	for _, stored := range []string{"anthropic/claude-opus-4.6", "anthropic/claude-opus-4-6#high", "anthropic/claude-opus-4-6-fast",
		"anthropic/claude-opus-4-6-20991231", "openai/gpt-5.5/x", "openai/gpt-99"} {
		_, ok := pricing.Rates(listPriceModel(stored))
		assert.False(t, ok, stored)
	}
}
