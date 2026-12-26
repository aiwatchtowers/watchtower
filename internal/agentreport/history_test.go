package agentreport

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/llmusage"
)

// historyNow is the tests' clock: a Wednesday afternoon in rollupZone
// (UTC+3), so the day view runs 2026-11-17 .. 2026-12-16.
var historyNow = local("2026-12-16", 15, 0)

// putHistorySession stores a measured session of agent on workbench wb: one
// api call of cost USD per call time (the session starts at the first), and
// the skills its context lists.
func putHistorySession(t *testing.T, al *agentlogdb.DB, wb int64, agent, id string, cost float64, skills []string, calls ...time.Time) {
	t.Helper()
	path := "/x/" + id + ".jsonl"
	var evs []agentlogdb.AgentLogEvent
	for i, c := range calls {
		evs = append(evs, agentlogdb.AgentLogEvent{SessionUUID: id, Key: fmt.Sprintf("%s:c%d", id, i), Kind: "api_call",
			Name: "claude-opus-5-5", TS: c.UTC().Format(tsLayout), InputTokens: 100, CacheWrite5mTokens: 2000, OutputTokens: 50,
			CostUSD: cost, SrcPath: path, SrcOffset: int64(i)})
	}
	var listing []agentlogdb.AgentSkillListed
	for _, s := range skills {
		listing = append(listing, agentlogdb.AgentSkillListed{SessionUUID: id, Skill: s, Bytes: 100})
	}
	_, err := al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: agent, ReadOffset: 10, ParserVersion: 3}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: agent, ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: calls[0].UTC().Format(tsLayout), EndedAt: calls[len(calls)-1].UTC().Format(tsLayout),
			Model: "claude-opus-5-5"}},
		Events:       evs,
		ContextParts: []agentlogdb.AgentContextPart{{SessionUUID: id, Part: "system", Bytes: 4000}},
		SkillListing: listing,
	})
	require.NoError(t, err)
}

// rollUp runs the daemon's daily rollup of wb to the end, as of now.
func rollUp(t *testing.T, al *agentlogdb.DB, wb int64, now time.Time) {
	t.Helper()
	for {
		res, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
		require.NoError(t, err)
		if !res.Pending {
			return
		}
	}
}

func history(t *testing.T, d testDBs, wb int64, by, agent string, now time.Time) *History {
	t.Helper()
	h, err := BuildHistory(d.DB, d.al, wb, by, agent, now, rollupZone)
	require.NoError(t, err)
	return h
}

// bucketOf is the bucket starting at start (YYYY-MM-DD).
func bucketOf(t *testing.T, h *History, start string) HistoryBucket {
	t.Helper()
	for _, b := range h.Buckets {
		if b.Start == start {
			return b
		}
	}
	require.Failf(t, "no bucket", "%s in %s .. %s", start, h.From, h.To)
	return HistoryBucket{}
}

func bucketCost(b HistoryBucket) float64 { return sumCategories(b.Cost) }

func ownAICall(id string, at time.Time, surface string, usd float64) llmusage.Call {
	return llmusage.Call{CallID: id, At: at.UTC().Format(time.RFC3339), Surface: surface, OK: true,
		Tokens: llmusage.Tokens{ReportedCostUSD: &usd}}
}

// Spec §5: finished days come from the daily rows, today is computed live
// from the events (its own AI from llm_calls), and a session counts on the
// day of its first call.
func TestAgentsHistory_TodayLive(t *testing.T) {
	d, wb := buildDB(t)
	putHistorySession(t, d.al, wb, "claude", "past", 1, nil, local("2026-12-14", 10, 0), local("2026-12-14", 11, 0))
	putHistorySession(t, d.al, wb, "claude", "today", 3, nil, local("2026-12-16", 9, 0))
	putHistorySession(t, d.al, wb, "claude", "spans", 0.5, nil, local("2026-12-15", 23, 0), local("2026-12-16", 0, 30))
	rollUp(t, d.al, wb, historyNow)
	require.NoError(t, d.InsertLLMCalls([]llmusage.Call{
		ownAICall("00000000000000a1", local("2026-12-14", 12, 0), "watchtower", 0.25),
		ownAICall("00000000000000a2", local("2026-12-16", 10, 0), "workbench", 0.75),
		ownAICall("00000000000000a3", local("2026-12-16", 10, 0), "chat", 9),
	}))
	require.NoError(t, d.RollupLLMDaily(context.Background(), historyNow, rollupZone))

	h := history(t, d, 0, "day", AgentAll, historyNow)
	require.Len(t, h.Buckets, 30)
	assert.Equal(t, "2026-11-17", h.From)
	assert.Equal(t, "2026-12-16", h.To)
	past, spans, today := bucketOf(t, h, "2026-12-14"), bucketOf(t, h, "2026-12-15"), bucketOf(t, h, "2026-12-16")
	assert.Equal(t, 1, past.Sessions)
	assert.InDelta(t, 2, bucketCost(past), 1e-9)
	assert.Equal(t, 1, spans.Sessions, "a session counts on its first call's day")
	assert.InDelta(t, 0.5, bucketCost(spans), 1e-9)
	assert.Equal(t, 1, today.Sessions, "today's session, live")
	assert.InDelta(t, 3.5, bucketCost(today), 1e-9, "today's calls, the spanning session's second one included")
	assert.InDelta(t, 3.5, today.CostPerSession, 1e-9)
	require.NotNil(t, past.OwnAIUSD)
	assert.InDelta(t, 0.25, *past.OwnAIUSD, 1e-9, "a finished day's own AI from llm_daily")
	require.NotNil(t, today.OwnAIUSD)
	assert.InDelta(t, 0.75, *today.OwnAIUSD, 1e-9, "today's own AI from llm_calls, never chat")
	assert.InDelta(t, 6, h.Totals.AgentsUSD, 1e-9)
	require.NotNil(t, h.Totals.OwnAIUSD)
	assert.InDelta(t, 1, *h.Totals.OwnAIUSD, 1e-9)
	assert.InDelta(t, 6.0/30, h.Totals.AvgPerBucket, 1e-9)
	assert.Nil(t, h.Workbench)

	// A later call of today, after now, is not counted yet.
	putHistorySession(t, d.al, wb, "claude", "later", 5, nil, local("2026-12-16", 16, 0))
	assert.InDelta(t, 3.5, bucketCost(bucketOf(t, history(t, d, 0, "day", AgentAll, historyNow), "2026-12-16")), 1e-9)
}

// Weeks start on Monday and months on the 1st, in the owner's zone: at
// local Monday 01:00 (still Sunday in UTC) the last week is that Monday's.
func TestAgentsHistory_WeekMonthBuckets(t *testing.T) {
	d, wb := buildDB(t)
	monday := local("2026-12-14", 1, 0)
	putHistorySession(t, d.al, wb, "claude", "sunday", 1, nil, local("2026-12-13", 23, 30))
	putHistorySession(t, d.al, wb, "claude", "monday", 2, nil, local("2026-12-14", 0, 30))
	rollUp(t, d.al, wb, monday)

	h := history(t, d, wb, "week", AgentAll, monday)
	require.Len(t, h.Buckets, 26)
	for _, b := range h.Buckets {
		day, err := time.Parse(time.DateOnly, b.Start)
		require.NoError(t, err)
		assert.Equal(t, time.Monday, day.Weekday(), b.Start)
	}
	assert.Equal(t, "2026-06-22", h.From)
	assert.Equal(t, "2026-12-14", h.Buckets[25].Start)
	assert.InDelta(t, 1, bucketCost(bucketOf(t, h, "2026-12-07")), 1e-9, "Sunday 23:30 local is last week")
	assert.InDelta(t, 2, bucketCost(h.Buckets[25]), 1e-9, "Monday 00:30 local is this week, live")

	first := local("2026-12-01", 1, 0)
	putHistorySession(t, d.al, wb, "claude", "nov30", 4, nil, local("2026-11-30", 23, 30))
	putHistorySession(t, d.al, wb, "claude", "dec1", 8, nil, local("2026-12-01", 0, 30))
	rollUp(t, d.al, wb, first)
	m := history(t, d, wb, "month", AgentAll, first)
	require.Len(t, m.Buckets, 12)
	for i, b := range m.Buckets {
		assert.Equal(t, fmt.Sprintf("2026-%02d-01", i+1), b.Start)
	}
	assert.InDelta(t, 4, bucketCost(m.Buckets[10]), 1e-9, "Nov 30 23:30 local is November")
	assert.InDelta(t, 8, bucketCost(m.Buckets[11]), 1e-9, "Dec 1 00:30 local is December, live")
	assert.Equal(t, "2026-12-01", m.To)
}

// Spec D12: own AI is global; one workbench's view has none, and only its
// own agent numbers.
func TestAgentsHistory_OneWorkbenchHasNoOwnAI(t *testing.T) {
	d, wb := buildDB(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	putHistorySession(t, d.al, wb, "claude", "mine", 1, nil, local("2026-12-15", 10, 0))
	putHistorySession(t, d.al, other, "claude", "theirs", 7, nil, local("2026-12-15", 10, 0))
	rollUp(t, d.al, wb, historyNow)
	rollUp(t, d.al, other, historyNow)
	require.NoError(t, d.InsertLLMCalls([]llmusage.Call{ownAICall("00000000000000b1", local("2026-12-16", 10, 0), "watchtower", 2)}))

	h := history(t, d, wb, "day", AgentAll, historyNow)
	require.NotNil(t, h.Workbench)
	assert.Equal(t, wb, *h.Workbench)
	for _, b := range h.Buckets {
		assert.Nil(t, b.OwnAIUSD, b.Start)
	}
	assert.Nil(t, h.Totals.OwnAIUSD)
	assert.InDelta(t, 1, h.Totals.AgentsUSD, 1e-9, "another workbench's spend is not this one's")
	out, err := json.Marshal(h)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"own_ai_usd":null`)

	all := history(t, d, 0, "day", AgentAll, historyNow)
	assert.InDelta(t, 8, all.Totals.AgentsUSD, 1e-9)
	require.NotNil(t, all.Totals.OwnAIUSD)
	assert.InDelta(t, 2, *all.Totals.OwnAIUSD, 1e-9)
}

// Spec §5, D19, AGENTLOG-08: All sums every workbench with rows or with
// calls today, whether its analytics is on, off or it was deleted.
func TestAgentsHistory_AllKeepsDisabledAndDeleted(t *testing.T) {
	d, wb := buildDB(t)
	deleted, err := d.CreateWorkbench("gone", t.TempDir())
	require.NoError(t, err)
	off, err := d.CreateWorkbench("off", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	putHistorySession(t, d.al, wb, "claude", "on", 1, nil, local("2026-12-10", 10, 0))
	putHistorySession(t, d.al, deleted, "claude", "gone", 2, nil, local("2026-12-11", 10, 0))
	putHistorySession(t, d.al, off, "codex", "off-today", 4, nil, local("2026-12-16", 10, 0))
	rollUp(t, d.al, wb, historyNow)
	rollUp(t, d.al, deleted, historyNow)
	require.NoError(t, d.DeleteWorkbench(deleted))

	h := history(t, d, 0, "day", AgentAll, historyNow)
	assert.InDelta(t, 7, h.Totals.AgentsUSD, 1e-9)
	assert.InDelta(t, 2, bucketCost(bucketOf(t, h, "2026-12-11")), 1e-9, "the deleted workbench's rows")
	assert.InDelta(t, 4, bucketCost(bucketOf(t, h, "2026-12-16")), 1e-9, "the disabled workbench's calls today")
	assert.Equal(t, 1, bucketOf(t, h, "2026-12-16").Sessions)

	codex := history(t, d, 0, "day", "codex", historyNow)
	assert.InDelta(t, 4, codex.Totals.AgentsUSD, 1e-9, "the agent filter")
	assert.Equal(t, "codex", codex.Agent)
}

// Review round 2: today's live read walks only the workbenches with a call
// today; one with daily rows and nothing today is not read for today, in
// the All view and in its own view alike.
func TestAgentsHistory_TodayReadsOnlyLiveWorkbenches(t *testing.T) {
	d, wb := buildDB(t)
	idle, err := d.CreateWorkbench("idle", t.TempDir())
	require.NoError(t, err)
	putHistorySession(t, d.al, idle, "claude", "idle-past", 2, nil, local("2026-12-11", 10, 0))
	putHistorySession(t, d.al, wb, "claude", "busy-today", 4, nil, local("2026-12-16", 10, 0))
	rollUp(t, d.al, idle, historyNow)
	var read []int64
	orig := daySessions
	daySessions = func(al *agentlogdb.DB, ctx context.Context, pid int64, from, to time.Time) ([]agentlogdb.AgentReportSession, error) {
		read = append(read, pid)
		return orig(al, ctx, pid, from, to)
	}
	t.Cleanup(func() { daySessions = orig })

	h := history(t, d, 0, "day", AgentAll, historyNow)
	assert.Equal(t, []int64{wb}, read, "All: only the workbench with a call today")
	assert.InDelta(t, 6, h.Totals.AgentsUSD, 1e-9, "the idle workbench's rows still count")

	read = nil
	history(t, d, idle, "day", AgentAll, historyNow)
	assert.Empty(t, read, "own view of an idle workbench reads nothing for today")
}

// Review Focus 3: a workbench with analytics on and no events has every
// bucket, all zero, no NaN, and no markers.
func TestAgentsHistory_EmptyWorkbench(t *testing.T) {
	d, wb := buildDB(t)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	for _, by := range []string{"day", "week", "month"} {
		h := history(t, d, wb, by, AgentAll, historyNow)
		require.Len(t, h.Buckets, map[string]int{"day": 30, "week": 26, "month": 12}[by])
		for _, b := range h.Buckets {
			assert.Zero(t, b.Sessions)
			assert.Zero(t, bucketCost(b))
			assert.Zero(t, b.CostPerSession)
		}
		assert.Zero(t, h.Totals.AgentsUSD)
		assert.Zero(t, h.Totals.AvgPerBucket)
		assert.Zero(t, h.Totals.WorkShare)
		out, err := json.Marshal(h)
		require.NoError(t, err, "no NaN or Inf")
		assert.Contains(t, string(out), `"markers":[]`)
	}
}

// Task 4: a zero-call marker row (a rolled-up day with nothing in it) is
// not data: no session, no cost.
func TestAgentsHistory_SkipsZeroCallRows(t *testing.T) {
	d, wb := buildDB(t)
	putHistorySession(t, d.al, wb, "claude", "s", 1, nil, local("2026-12-10", 10, 0))
	require.NoError(t, d.al.UpsertDaily([]agentlogdb.DailyRow{{ProjectID: wb, Day: "2026-12-12", Agent: "claude", Sessions: 3,
		CostUSD: 0, WrittenAt: "2026-12-13T00:00:00Z"}}))
	h := history(t, d, wb, "day", AgentAll, historyNow)
	assert.Zero(t, bucketOf(t, h, "2026-12-12").Sessions)
}

// A finished day the daemon has not rolled up yet (it was off, or its first
// cycle after midnight has not run) is empty until the daily pass writes it
// (F1); History never computes a finished day live.
func TestAgentsHistory_DayNotRolledUpYet(t *testing.T) {
	d, wb := buildDB(t)
	putHistorySession(t, d.al, wb, "claude", "y", 1, nil, local("2026-12-15", 10, 0))
	assert.Zero(t, history(t, d, wb, "day", AgentAll, historyNow).Totals.AgentsUSD)
	rollUp(t, d.al, wb, historyNow)
	assert.InDelta(t, 1, history(t, d, wb, "day", AgentAll, historyNow).Totals.AgentsUSD, 1e-9)
}

// F11: while the daemon rewrites a day in another connection, History sees
// the old or the new row in full, never half of one.
func TestAgentsHistory_ReadsCommittedDays(t *testing.T) {
	d, wb := buildDB(t)
	putHistorySession(t, d.al, wb, "claude", "s", 1, nil, local("2026-12-10", 10, 0))
	var seq int
	var name, path string
	require.NoError(t, d.al.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path))
	writer, err := agentlogdb.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = writer.Close() })
	row := func(n int) []agentlogdb.DailyRow {
		c := float64(n)
		return []agentlogdb.DailyRow{
			{ProjectID: wb, Day: "2026-12-15", Agent: "claude", Sessions: n, Calls: n, CostUSD: c, CostWork: c, WrittenAt: "x"},
			{ProjectID: wb, Day: "2026-12-15", Agent: "codex", Sessions: n, Calls: n, CostUSD: c, CostOutput: c, WrittenAt: "x"},
		}
	}
	require.NoError(t, writer.UpsertDaily(row(1)))

	const rounds = 60
	var wg sync.WaitGroup
	wg.Add(1)
	var writeErr error
	go func() {
		defer wg.Done()
		for i := range rounds {
			if writeErr = writer.UpsertDaily(row(1 + i%2)); writeErr != nil {
				return
			}
		}
	}()
	for range rounds {
		b := bucketOf(t, history(t, d, wb, "day", AgentAll, historyNow), "2026-12-15")
		n := b.Sessions / 2
		require.Contains(t, []int{1, 2}, n, "both agents' rows from one write")
		assert.Equal(t, 2*n, b.Sessions)
		assert.InDelta(t, float64(n), b.Cost.Work, 1e-9)
		assert.InDelta(t, float64(n), b.Cost.Output, 1e-9)
	}
	wg.Wait()
	require.NoError(t, writeErr)
}

func TestBuildHistory_RefusesBadArgs(t *testing.T) {
	d, wb := buildDB(t)
	_, err := BuildHistory(d.DB, d.al, wb, "year", AgentAll, historyNow, rollupZone)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "day, week or month"), err.Error())
	_, err = BuildHistory(d.DB, d.al, wb, "day", "gemini", historyNow, rollupZone)
	require.Error(t, err)
}
