package agentreport

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/llmusage"
)

// putWTSession stores one session of two API calls (cost 1 then 2) whose
// context grows by a Watchtower workbench tool's result in between.
func putWTSession(t *testing.T, d testDBs, wb int64, id string, start time.Time) {
	t.Helper()
	putSpendSession(t, d, wb, sessionSpec{id: id, agent: "claude", start: start, wt: true})
}

// sessionSpec is one stored session for the spend tests: two API calls 1 s
// and 3 s after start (cost 1 then 2), with a Watchtower tool's result in
// between when wt (else a Bash result). The session row's span is
// [rowStart, rowEnd] when set, else the events' own.
type sessionSpec struct {
	id, agent        string
	start            time.Time
	wt               bool
	rowStart, rowEnd time.Time
}

func putSpendSession(t *testing.T, d testDBs, wb int64, s sessionSpec) {
	t.Helper()
	id := s.id
	path := "/tmp/x/" + id + ".jsonl"
	at := func(sec int) string { return s.start.Add(time.Duration(sec) * time.Second).UTC().Format(tsLayout) }
	tool := "mcp__watchtower-workbench__get_target"
	if !s.wt {
		tool = "Bash"
	}
	evs := []agentlogdb.AgentLogEvent{
		{Key: "o:" + id, Kind: "owner_turn", Trigger: "owner", TS: at(0)},
		{Key: "a1:" + id, Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 10, CostUSD: 1, TS: at(1)},
		{Key: "tool:" + id + "-t1", Kind: "tool", Name: tool, Target: "#1", Outcome: "pending", TS: at(2)},
		{Key: "a2:" + id, Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 3000, OutputTokens: 10, CostUSD: 2, TS: at(3)},
	}
	for i := range evs {
		evs[i].SessionUUID, evs[i].SrcPath, evs[i].SrcOffset = id, path, int64(i)
	}
	rowStart, rowEnd := at(0), at(3)
	if !s.rowStart.IsZero() {
		rowStart, rowEnd = s.rowStart.UTC().Format(tsLayout), s.rowEnd.UTC().Format(tsLayout)
	}
	size := int64(8000)
	_, err := d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: s.agent, ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: s.agent, ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: rowStart, EndedAt: rowEnd, Model: "claude-opus-5-5"}},
		Events:      evs,
		ToolResults: []agentlogdb.AgentToolResult{{ToolUseID: id + "-t1", TS: at(2), Outcome: "ok", ResultBytes: &size}},
	})
	require.NoError(t, err)
}

// reportOverview is the report path: BuildOverview, then AddSpend in loc.
func reportOverview(t *testing.T, d testDBs, wb int64, since, now time.Time, agent string, loc *time.Location) *Overview {
	t.Helper()
	ov, err := BuildOverview(d.DB, d.al, wb, since, now, English, agent)
	require.NoError(t, err)
	require.NoError(t, ov.AddSpend(context.Background(), d.DB, d.al, since, now, loc))
	return ov
}

// weekKeys lists weekly_share's weeks.
func weekKeys(ws []WeekShare) []string {
	var keys []string
	for _, w := range ws {
		keys = append(keys, w.Week)
	}
	return keys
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

	ov := reportOverview(t, d, wb, t0.Add(-time.Hour), t0.Add(3*time.Hour), AgentAll, time.UTC)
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
	ov := reportOverview(t, d, wb, t0.Add(-24*time.Hour), t0, AgentAll, time.UTC)
	s := ov.Spend
	assert.Equal(t, SpendCategories{}, s.Categories)
	assert.Equal(t, []CacheWriteRow{}, s.CacheWrites)
	assert.Zero(t, s.Watchtower.ToolsUSD)
	assert.Zero(t, s.Watchtower.BriefUSD)
	assert.Zero(t, s.Watchtower.Share)
	assert.Equal(t, OwnAICost{Since: "2026-09-30"}, s.Watchtower.OwnAI, "zero sums, never NaN; the window still has its first day")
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
// local Monday's week, though the caller passes now in UTC (as cmd does).
func TestWatchtowerCost_WeeklyShare(t *testing.T) {
	d, wb := buildDB(t)
	loc := time.FixedZone("UTC+5", 5*3600)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, loc).UTC()                      // a Wednesday
	putWTSession(t, d, wb, "monday", time.Date(2026, 10, 26, 1, 0, 0, 0, loc))  // Sunday 20:00 UTC
	putWTSession(t, d, wb, "earlier", time.Date(2026, 9, 30, 12, 0, 0, 0, loc)) // the week of 2026-09-28
	putWTSession(t, d, wb, "too-old", time.Date(2026, 9, 1, 12, 0, 0, 0, loc))  // before the 8 weeks
	ov := reportOverview(t, d, wb, now.Add(-24*time.Hour), now, AgentAll, loc)
	got := ov.Spend.Watchtower.WeeklyShare
	assert.Equal(t, []string{"2026-09-07", "2026-09-14", "2026-09-21", "2026-09-28", "2026-10-05", "2026-10-12", "2026-10-19",
		"2026-10-26"}, weekKeys(got))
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

	// In UTC the same calls fall a week earlier: the location decides.
	utc := reportOverview(t, d, wb, now.Add(-24*time.Hour), now, AgentAll, time.UTC).Spend.Watchtower.WeeklyShare
	assert.Equal(t, "2026-10-26", utc[7].Week)
	assert.Zero(t, utc[7].Share, "Sunday 20:00 UTC is the UTC week before")
	assert.Positive(t, utc[6].Share)
}

// The own-AI window starts at the ledger's prune cutoff in the owner's
// location, the daemon's local midnight of today − 89 days.
func TestWatchtowerCost_OwnAICutoffIsLocal(t *testing.T) {
	d, wb := buildDB(t)
	loc := time.FixedZone("UTC+5", 5*3600)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, loc).UTC()
	cutoff := db.LLMPruneCutoff(now, loc) // 2026-07-31 00:00 UTC+5 = 07-30 19:00 UTC
	usd := func(v float64) *float64 { return &v }
	require.NoError(t, d.InsertLLMCalls([]llmusage.Call{
		{CallID: "00000000000000c1", At: cutoff.Add(-time.Minute).UTC().Format(time.RFC3339), Surface: "watchtower", OK: true,
			Tokens: llmusage.Tokens{ReportedCostUSD: usd(4)}},
		{CallID: "00000000000000c2", At: cutoff.Add(time.Minute).UTC().Format(time.RFC3339), Surface: "watchtower", OK: true,
			Tokens: llmusage.Tokens{ReportedCostUSD: usd(1)}},
	}))
	ov := reportOverview(t, d, wb, time.Time{}, now, AgentAll, loc)
	assert.InDelta(t, 1, ov.Spend.Watchtower.OwnAI.USD, 1e-9, "only the call after local midnight of the cutoff day")
	assert.Equal(t, "2026-07-31", ov.Spend.Watchtower.OwnAI.Since, "the retention clamps the window to the local cutoff day")
	ov = reportOverview(t, d, wb, now.Add(-24*time.Hour), now, AgentAll, loc)
	assert.Equal(t, "2026-10-27", ov.Spend.Watchtower.OwnAI.Since, "a period inside the retention starts the window")
}

// A Codex root's child rollouts write calls past the root's ended_at: the
// weeks select sessions by their events, not by the session row's span.
func TestWatchtowerCost_WeeklyShareChildPastRootEnd(t *testing.T) {
	d, wb := buildDB(t)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	putSpendSession(t, d, wb, sessionSpec{id: "root", agent: "codex", start: time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC), wt: true,
		rowStart: time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC), rowEnd: time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)})
	got := reportOverview(t, d, wb, now.Add(-24*time.Hour), now, AgentAll, time.UTC).Spend.Watchtower.WeeklyShare
	require.Equal(t, "2026-10-19", got[6].Week)
	assert.Positive(t, got[6].Share, "the calls after the root's ended_at count")
}

// weekly_share keeps the overview's agent filter.
func TestWatchtowerCost_WeeklyShareAgentFilter(t *testing.T) {
	d, wb := buildDB(t)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	week := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	putSpendSession(t, d, wb, sessionSpec{id: "cl", agent: "claude", start: week, wt: true})
	putSpendSession(t, d, wb, sessionSpec{id: "cx", agent: "codex", start: week.Add(time.Hour)})
	share := func(agent string) float64 {
		ws := reportOverview(t, d, wb, now.Add(-24*time.Hour), now, agent, time.UTC).Spend.Watchtower.WeeklyShare
		require.Equal(t, "2026-10-26", ws[7].Week)
		return ws[7].Share
	}
	claude, all, codex := share("claude"), share(AgentAll), share("codex")
	assert.Positive(t, claude)
	assert.Zero(t, codex, "the codex session uses no Watchtower tool")
	assert.Less(t, all, claude, "every agent's cost dilutes the share")
	assert.Positive(t, all)
}

// The coach builds overviews without the spend block: BuildOverview alone
// reads none of it (no 8-week walk, no own-AI scans) and leaves it zero.
func TestBuildOverview_NoSpendWithoutAddSpend(t *testing.T) {
	d, wb := buildDB(t)
	putWTSession(t, d, wb, "s", t0)
	usd := 1.0
	require.NoError(t, d.InsertLLMCalls([]llmusage.Call{{CallID: "00000000000000d1", At: t0.Format(time.RFC3339),
		Surface: "watchtower", OK: true, Tokens: llmusage.Tokens{ReportedCostUSD: &usd}}}))
	ov, err := BuildOverview(d.DB, d.al, wb, t0.Add(-time.Hour), t0.Add(time.Hour), English, AgentAll)
	require.NoError(t, err)
	assert.Positive(t, ov.Totals.CostUSD)
	assert.Equal(t, emptySpend(), ov.Spend, "the block is empty, never null")
	require.NoError(t, ov.AddSpend(context.Background(), d.DB, d.al, t0.Add(-time.Hour), t0.Add(time.Hour), time.UTC))
	assert.InDelta(t, ov.Totals.CostUSD, sumCategories(ov.Spend.Categories), 1e-9)
	assert.InDelta(t, 1, ov.Spend.Watchtower.OwnAI.USD, 1e-9)
}

// Review round 2: a session that started 3 days before --since (--days 1)
// counts only its calls inside the period, in the totals and in the spend
// block alike; its earlier call only rebuilds the context, so the Watchtower
// tool's result still lands in the in-period call's Tooling, and the earlier
// call's session_start write is not in cache_writes.
func TestSpend_SessionStartedBeforeSince(t *testing.T) {
	d, wb := buildDB(t)
	since := t0.AddDate(0, 0, 5) // a Tuesday; the session starts the Saturday before, a week earlier
	now := since.Add(24 * time.Hour)
	start := since.Add(-72 * time.Hour)
	id, path := "straddle", "/tmp/x/straddle.jsonl"
	ts := func(at time.Time) string { return at.UTC().Format(tsLayout) }
	evs := []agentlogdb.AgentLogEvent{
		{Key: "o:" + id, Kind: "owner_turn", Trigger: "owner", TS: ts(start)},
		{Key: "a1:" + id, Kind: "api_call", Name: "claude-sonnet-5", InputTokens: 1000, CacheWrite5mTokens: 1000, OutputTokens: 10,
			CostUSD: 1, TS: ts(start.Add(time.Second))},
		{Key: "tool:" + id + "-t1", Kind: "tool", Name: "mcp__watchtower-workbench__get_target", Target: "#1", Outcome: "pending",
			TS: ts(start.Add(2 * time.Second))},
		{Key: "a2:" + id, Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 3000, CacheWrite5mTokens: 2000, OutputTokens: 10,
			CostUSD: 2, TS: ts(since.Add(2 * time.Hour))},
	}
	for i := range evs {
		evs[i].SessionUUID, evs[i].SrcPath, evs[i].SrcOffset = id, path, int64(i)
	}
	size := int64(8000)
	_, err := d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "claude", ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: "claude", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: ts(start), EndedAt: ts(since.Add(2 * time.Hour)), Model: "claude-opus-5-5"}},
		Events:      evs,
		ToolResults: []agentlogdb.AgentToolResult{{ToolUseID: id + "-t1", TS: ts(start.Add(2 * time.Second)), Outcome: "ok", ResultBytes: &size}},
	})
	require.NoError(t, err)

	ov := reportOverview(t, d, wb, since, now, AgentAll, time.UTC)
	require.Len(t, ov.Sessions, 1)
	assert.InDelta(t, 3, ov.Sessions[0].CostUSD, 1e-9, "the session row keeps its every call")
	assert.InDelta(t, 2, ov.Totals.CostUSD, 1e-9, "the totals count the period's call only")
	assert.Equal(t, int64(3000), ov.Totals.Tokens.Input)
	assert.Equal(t, int64(2000), ov.Totals.Tokens.CacheWrite5m)
	assert.InDelta(t, ov.Totals.CostUSD, sumCategories(ov.Spend.Categories), 1e-9, "the categories add up to the period's cost")
	require.Len(t, ov.Models, 1, "a model used only before the period is not listed")
	assert.Equal(t, "claude-opus-5-5", ov.Models[0].Model)
	assert.InDelta(t, ov.Totals.CostUSD, ov.Models[0].MainCostUSD+ov.Models[0].SubCostUSD, 1e-9, "the model rows add up to the totals")
	assert.Equal(t, int64(3000+2000+10), ov.Models[0].Tokens)
	wt := ov.Spend.Watchtower
	assert.Positive(t, wt.ToolsUSD, "the earlier call rebuilt the context the tool's result grew")
	assert.InDelta(t, (wt.ToolsUSD+wt.BriefUSD)/2, wt.Share, 1e-9)
	var reasons []string
	var writes int64
	for _, r := range ov.Spend.CacheWrites {
		reasons = append(reasons, r.Reason)
		writes += r.Tokens
	}
	assert.Equal(t, []string{"pause_1h"}, reasons, "the earlier call's session_start write is outside the period")
	assert.Equal(t, int64(2000), writes)
	assert.InDelta(t, 0, wt.OwnAI.AgentsAllUSD-2, 1e-9, "every workbench's cost in the period counts the same call")

	// The weekly share buckets the same calls by week: the period's week
	// holds the in-period call only, its share the period's share.
	weeks := map[string]float64{}
	for _, w := range wt.WeeklyShare {
		weeks[w.Week] = w.Share
	}
	assert.InDelta(t, wt.Share, weeks[weekStart(since.Add(2*time.Hour)).Format(time.DateOnly)], 1e-9)
	assert.Contains(t, weeks, weekStart(start).Format(time.DateOnly), "the earlier call is in its own week")
	assert.NotEqual(t, weekStart(start), weekStart(since))
}

// putRawSession stores one claude- or codex-shaped session row spanning
// [rowStart, rowEnd] with evs (keys and source set here) and tool results.
func putRawSession(t *testing.T, d testDBs, wb int64, agent, id string, rowStart, rowEnd time.Time,
	evs []agentlogdb.AgentLogEvent, results []agentlogdb.AgentToolResult) {
	t.Helper()
	path := "/tmp/x/" + id + ".jsonl"
	for i := range evs {
		evs[i].SessionUUID, evs[i].SrcPath, evs[i].SrcOffset = id, path, int64(i)
		if evs[i].Key == "" {
			evs[i].Key = fmt.Sprintf("%s:%s:%d", evs[i].Kind, id, i)
		}
	}
	_, err := d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: agent, ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: agent, ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: rowStart.UTC().Format(tsLayout), EndedAt: rowEnd.UTC().Format(tsLayout), Model: "claude-opus-5-5"}},
		Events:      evs,
		ToolResults: results,
	})
	require.NoError(t, err)
}

// Review round 3: a Codex sub-agent's lines never move its root's ended_at,
// so a root that started and ended before since while its child still made a
// call inside the period is kept by event time, and the child's call counts
// in the totals, the model rows and the spend block.
func TestSpend_CodexChildCallAfterRootEnded(t *testing.T) {
	d, wb := buildDB(t)
	since := t0
	now := since.Add(24 * time.Hour)
	start := since.Add(-48 * time.Hour)
	ts := func(at time.Time) string { return at.UTC().Format(tsLayout) }
	putRawSession(t, d, wb, "codex", "root", start, start.Add(time.Minute), []agentlogdb.AgentLogEvent{
		{Kind: "owner_turn", Trigger: "owner", TS: ts(start)},
		{Kind: "api_call", Name: "gpt-5.6-sol", InputTokens: 1000, OutputTokens: 10, CostUSD: 1, TS: ts(start.Add(time.Second))},
		{Kind: "api_call", Name: "gpt-5.6-sol", AgentID: "child", InputTokens: 2000, OutputTokens: 10, CostUSD: 2,
			TS: ts(since.Add(time.Hour))},
	}, nil)

	ov := reportOverview(t, d, wb, since, now, AgentAll, time.UTC)
	require.Len(t, ov.Sessions, 1, "the root stays: its child called inside the period")
	assert.Equal(t, 1, ov.Totals.Sessions)
	assert.InDelta(t, 2, ov.Totals.CostUSD, 1e-9, "the child's call, not the root's earlier one")
	assert.InDelta(t, ov.Totals.CostUSD, sumCategories(ov.Spend.Categories), 1e-9)
	require.Len(t, ov.Models, 1)
	assert.InDelta(t, 2, ov.Models[0].SubCostUSD, 1e-9)

	ov = reportOverview(t, d, wb, now, now.Add(time.Hour), AgentAll, time.UTC)
	assert.Empty(t, ov.Sessions, "no event after since: the root is out")

	// Review round 4: a past window (the coach's previous period) between
	// the root's end and the child's call keeps the root out: the child's
	// event is after the window's end.
	ov = reportOverview(t, d, wb, start.Add(time.Hour), since, AgentAll, time.UTC)
	assert.Empty(t, ov.Sessions, "the child's call came after the window: the root is out")
	assert.Zero(t, ov.Totals.Sessions)
}

// Review round 4: the spend walk and AgentCostAll count a call by the same
// rule at both bounds, to the nanosecond, though SQLite's julianday keeps
// milliseconds: calls 0.4 ms before since and 0.123 ms after now are out of
// both, so the own-AI denominator equals the cost tile.
func TestSpend_SubMillisecondBoundsAgree(t *testing.T) {
	d, wb := buildDB(t)
	since := t0
	now := since.Add(24 * time.Hour)
	putRawSession(t, d, wb, "claude", "edges", since.Add(-time.Second), now.Add(123*time.Microsecond), []agentlogdb.AgentLogEvent{
		{Kind: "owner_turn", Trigger: "owner", TS: since.Add(-time.Second).UTC().Format(tsLayout)},
		{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 10, CostUSD: 100,
			TS: "2026-10-01T09:59:59.9996Z"}, // julianday rounds it up to since
		{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 10, CostUSD: 1, TS: since.Add(time.Hour).UTC().Format(tsLayout)},
		{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 10, CostUSD: 1000,
			TS: "2026-10-02T10:00:00.000123Z"}, // julianday rounds it down to now
	}, nil)
	require.Equal(t, "2026-10-02T10:00:00Z", now.UTC().Format(time.RFC3339Nano))

	ov := reportOverview(t, d, wb, since, now, AgentAll, time.UTC)
	assert.InDelta(t, 1, ov.Totals.CostUSD, 1e-9, "only the call inside")
	assert.InDelta(t, ov.Totals.CostUSD, ov.Spend.Watchtower.OwnAI.AgentsAllUSD, 1e-9, "both sides count the same calls")
}

// Review round 3: the Bash split divides its parent row's tokens, which
// Context measures over the whole session, so a cat's output that grew the
// context before since still counts as code_read when only later calls are
// in the period; the split's tokens add up to the row's.
func TestSpend_BashSplitMatchesParentRow(t *testing.T) {
	d, wb := buildDB(t)
	since := t0
	now := since.Add(24 * time.Hour)
	start := since.Add(-48 * time.Hour)
	ts := func(at time.Time) string { return at.UTC().Format(tsLayout) }
	size := int64(8000)
	putRawSession(t, d, wb, "claude", "bash", start, since.Add(2*time.Hour), []agentlogdb.AgentLogEvent{
		{Kind: "owner_turn", Trigger: "owner", TS: ts(start)},
		{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 10, CostUSD: 1, TS: ts(start.Add(time.Second))},
		{Key: "tool:bash-t1", Kind: "tool", Name: "Bash", Target: "cat main.go", Outcome: "pending", TS: ts(start.Add(2 * time.Second))},
		{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 3000, OutputTokens: 10, CostUSD: 2, TS: ts(start.Add(3 * time.Second))},
		{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 3000, OutputTokens: 10, CostUSD: 2, TS: ts(since.Add(time.Hour))},
	}, []agentlogdb.AgentToolResult{{ToolUseID: "bash-t1", TS: ts(start.Add(2 * time.Second)), Outcome: "ok", ResultBytes: &size}})

	ov := reportOverview(t, d, wb, since, now, AgentAll, time.UTC)
	var row *GrowthRow
	for i := range ov.Context.Growth {
		if ov.Context.Growth[i].Source == "Bash" {
			row = &ov.Context.Growth[i]
		}
	}
	require.NotNil(t, row, "the Bash growth row")
	require.Len(t, row.Split, 2)
	assert.Positive(t, row.Tokens)
	assert.Equal(t, row.Tokens, row.Split[0].Tokens+row.Split[1].Tokens, "the split's tokens add up to the row's")
	assert.Equal(t, row.Tokens, row.Split[0].Tokens, "all of it is the cat's code_read")
	assert.Positive(t, row.Split[0].CostUSD, "the in-period call still carries the cat's output")
	assert.InDelta(t, row.CostUSD, row.Split[0].CostUSD+row.Split[1].CostUSD, 1e-9)
}
