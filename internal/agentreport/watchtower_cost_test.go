package agentreport

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/llmusage"
)

// putWTSession stores one session of two API calls (cost 1 then 2) whose
// context grows by a Watchtower workbench tool's result in between.
func putWTSession(t *testing.T, d testDBs, wb int64, id string, start time.Time) {
	t.Helper()
	path := "/tmp/x/" + id + ".jsonl"
	at := func(s int) string { return start.Add(time.Duration(s) * time.Second).Format(tsLayout) }
	evs := []agentlogdb.AgentLogEvent{
		{Key: "o:" + id, Kind: "owner_turn", Trigger: "owner", TS: at(0)},
		{Key: "a1:" + id, Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 10, CostUSD: 1, TS: at(1)},
		{Key: "tool:" + id + "-t1", Kind: "tool", Name: "mcp__watchtower-workbench__get_target", Target: "#1", Outcome: "pending", TS: at(2)},
		{Key: "a2:" + id, Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 3000, OutputTokens: 10, CostUSD: 2, TS: at(3)},
	}
	for i := range evs {
		evs[i].SessionUUID, evs[i].SrcPath, evs[i].SrcOffset = id, path, int64(i)
	}
	size := int64(8000)
	_, err := d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "claude", ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: "claude", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: at(0), EndedAt: at(3), Model: "claude-opus-5-5"}},
		Events:      evs,
		ToolResults: []agentlogdb.AgentToolResult{{ToolUseID: id + "-t1", TS: at(2), Outcome: "ok", ResultBytes: &size}},
	})
	require.NoError(t, err)
}

func sumCategories(c SpendCategories) float64 {
	return c.Work + c.Instructions + c.Tooling + c.Output + c.NotMeasured
}

// Spec D11, D12: own AI is llm_calls on watchtower and workbench (never
// chat), set against every workbench's agent cost; this workbench's share is
// its own tools and brief over its own cost.
func TestSpend_OwnAIScope(t *testing.T) {
	d, wb := buildDB(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	putWTSession(t, d, wb, "mine", t0)
	putWTSession(t, d, other, "theirs", t0.Add(time.Hour))
	usd := func(v float64) *float64 { return &v }
	at := t0.Add(2 * time.Hour).Format(time.RFC3339)
	var calls []llmusage.Call
	for i, c := range []struct {
		surface string
		cost    float64
	}{{"watchtower", 1}, {"workbench", 0.5}, {"chat", 50}} {
		calls = append(calls, llmusage.Call{CallID: string(rune('a'+i)) + "000000000000000", At: at, Surface: c.surface, OK: true,
			Tokens: llmusage.Tokens{ReportedCostUSD: usd(c.cost)}})
	}
	require.NoError(t, d.InsertLLMCalls(calls))

	ov, err := BuildOverview(d.DB, d.al, wb, t0.Add(-time.Hour), t0.Add(3*time.Hour), English, AgentAll)
	require.NoError(t, err)
	assert.InDelta(t, 3, ov.Totals.CostUSD, 1e-9)
	assert.InDelta(t, ov.Totals.CostUSD, sumCategories(ov.Spend.Categories), 1e-9, "the categories add up to the cost tile")
	wt := ov.Spend.Watchtower
	assert.Positive(t, wt.ToolsUSD)
	assert.InDelta(t, (wt.ToolsUSD+wt.BriefUSD)/3, wt.Share, 1e-9, "only this workbench's tools and brief over its own cost")
	assert.InDelta(t, 1.5, wt.OwnAI.USD, 1e-9, "chat is not Watchtower's own AI")
	assert.InDelta(t, 6, wt.OwnAI.AgentsAllUSD, 1e-9, "every workbench's agent cost")
	assert.InDelta(t, 1.5/7.5, wt.OwnAI.Share, 1e-9)
	assert.InDelta(t, 3, ov.Totals.CostUSD, 1e-9, "own AI is never added to the workbench's cost")
}

// Review Focus 3: a workbench with analytics on and no events has an all-zero
// spend block, an empty cache_writes and shares of 0, never NaN.
func TestSpend_EmptyPeriod(t *testing.T) {
	d, wb := buildDB(t)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	ov, err := BuildOverview(d.DB, d.al, wb, t0.Add(-24*time.Hour), t0, English, AgentAll)
	require.NoError(t, err)
	s := ov.Spend
	assert.Equal(t, SpendCategories{}, s.Categories)
	assert.Equal(t, []CacheWriteRow{}, s.CacheWrites)
	assert.Zero(t, s.Watchtower.ToolsUSD)
	assert.Zero(t, s.Watchtower.BriefUSD)
	assert.Zero(t, s.Watchtower.Share)
	assert.Equal(t, OwnAICost{}, s.Watchtower.OwnAI)
	require.Len(t, s.Watchtower.WeeklyShare, shareWeeks)
	for _, w := range s.Watchtower.WeeklyShare {
		assert.Zero(t, w.Share)
		assert.False(t, math.IsNaN(w.Share))
	}
	out, err := json.Marshal(s)
	require.NoError(t, err, "no NaN or Inf in the block")
	assert.Contains(t, string(out), `"cache_writes":[]`)
}

// weekly_share has shareWeeks entries, oldest first, keyed by the local
// Monday: a call on a local Monday that is still Sunday in UTC counts in the
// local Monday's week.
func TestWatchtowerCost_WeeklyShare(t *testing.T) {
	d, wb := buildDB(t)
	loc := time.FixedZone("UTC+5", 5*3600)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, loc)                            // a Wednesday
	putWTSession(t, d, wb, "monday", time.Date(2026, 10, 26, 1, 0, 0, 0, loc))  // Sunday 20:00 UTC
	putWTSession(t, d, wb, "earlier", time.Date(2026, 9, 30, 12, 0, 0, 0, loc)) // the week of 2026-09-28
	putWTSession(t, d, wb, "too-old", time.Date(2026, 9, 1, 12, 0, 0, 0, loc))  // before the 8 weeks
	ov, err := BuildOverview(d.DB, d.al, wb, now.Add(-24*time.Hour), now, English, AgentAll)
	require.NoError(t, err)
	got := ov.Spend.Watchtower.WeeklyShare
	var keys []string
	for _, w := range got {
		keys = append(keys, w.Week)
	}
	assert.Equal(t, []string{"2026-09-07", "2026-09-14", "2026-09-21", "2026-09-28", "2026-10-05", "2026-10-12", "2026-10-19",
		"2026-10-26"}, keys)
	for i, w := range got {
		switch w.Week {
		case "2026-09-28", "2026-10-26":
			assert.Positive(t, w.Share, w.Week)
			assert.Less(t, w.Share, 1.0, w.Week)
		default:
			assert.Zero(t, w.Share, "week %d (%s)", i, w.Week)
		}
	}
	assert.InDelta(t, got[3].Share, got[7].Share, 1e-9, "the same session shape gives the same share")
}
