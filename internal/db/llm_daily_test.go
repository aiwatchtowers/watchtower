package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/llmusage"
)

// llmDailyLoc is a non-UTC zone, so a call's local day differs from its UTC one.
var llmDailyLoc = time.FixedZone("UTC+3", 3*3600)

func usd(v float64) *float64 { return &v }

func costCall(id string, at time.Time, surface, purpose, process string, reported, est *float64) llmusage.Call {
	c := llmCall(id, at.UTC().Format(time.RFC3339), surface, purpose, process, "m")
	c.Tokens = llmusage.Tokens{Input: 10, CacheRead: 100, CacheWrite5m: 3, CacheWrite1h: 4, Output: 5, ReportedCostUSD: reported}
	c.EstCostUSD = est
	return c
}

func TestRollupLLMDaily_Idempotent(t *testing.T) {
	database := OpenTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		// Reported cost wins when non-zero.
		costCall("a1", time.Date(2026, 12, 15, 9, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(0.5), usd(0.4)),
		// A reported zero falls back to the estimate.
		costCall("a2", time.Date(2026, 12, 15, 1, 30, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(0), usd(0.2)),
		// Untagged: keyed by process; no price = $0.
		costCall("b1", time.Date(2026, 12, 15, 12, 0, 0, 0, llmDailyLoc), "chat", "", "cli:ai query", nil, nil),
		// 23:30 local the day before: 20:30 UTC on Dec 14.
		costCall("c1", time.Date(2026, 12, 14, 23, 30, 0, 0, llmDailyLoc), "workbench", "review.reviewer", "mcp:workbench", nil, usd(1.25)),
	}))

	require.NoError(t, database.RollupLLMDaily(ctx, now, llmDailyLoc))
	first, err := database.LLMDaily("2026-01-01", "2026-12-31", nil)
	require.NoError(t, err)
	want := []LLMDailyRow{
		{Day: "2026-12-14", Surface: "workbench", Purpose: "review.reviewer", Calls: 1,
			InputTokens: 10, CacheReadTokens: 100, CacheWriteTokens: 7, OutputTokens: 5, CostUSD: 1.25},
		{Day: "2026-12-15", Surface: "chat", Purpose: "process:cli:ai query", Calls: 1,
			InputTokens: 10, CacheReadTokens: 100, CacheWriteTokens: 7, OutputTokens: 5, CostUSD: 0},
		{Day: "2026-12-15", Surface: "watchtower", Purpose: "digest", Calls: 2,
			InputTokens: 20, CacheReadTokens: 200, CacheWriteTokens: 14, OutputTokens: 10, CostUSD: 0.7},
	}
	require.Len(t, first, len(want))
	for i := range want {
		assert.InDelta(t, want[i].CostUSD, first[i].CostUSD, 1e-9)
		got := first[i]
		got.CostUSD = want[i].CostUSD
		assert.Equal(t, want[i], got)
	}

	require.NoError(t, database.RollupLLMDaily(ctx, now, llmDailyLoc))
	second, err := database.LLMDaily("2026-01-01", "2026-12-31", nil)
	require.NoError(t, err)
	assert.Equal(t, first, second, "a second run writes the same rows, cost included")

	// A late call of a finished day is counted on the next run.
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("a3", time.Date(2026, 12, 15, 20, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(0.3), nil),
	}))
	require.NoError(t, database.RollupLLMDaily(ctx, now, llmDailyLoc))
	rows, err := database.LLMDaily("2026-12-15", "2026-12-15", []string{"watchtower"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 3, rows[0].Calls)
	assert.InDelta(t, 1.0, rows[0].CostUSD, 1e-9)

	var writtenAt string
	require.NoError(t, database.QueryRow(`SELECT written_at FROM llm_daily WHERE surface = 'watchtower'`).Scan(&writtenAt))
	assert.Equal(t, now.UTC().Format(time.RFC3339), writtenAt)
}

func TestRollupLLMDaily_NeverWritesToday(t *testing.T) {
	database := OpenTestDB(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		// Today, local midnight on (21:00 UTC the day before).
		costCall("t1", time.Date(2026, 12, 16, 0, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
		costCall("t2", time.Date(2026, 12, 16, 9, 59, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
		// Yesterday's last second.
		costCall("y1", time.Date(2026, 12, 15, 23, 59, 59, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
	}))

	require.NoError(t, database.RollupLLMDaily(context.Background(), now, llmDailyLoc))
	rows, err := database.LLMDaily("2000-01-01", "2099-12-31", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "2026-12-15", rows[0].Day)
	assert.Equal(t, 1, rows[0].Calls)
}

// The rollup covers every finished day still in the ledger, also days older
// than the prune's 89-day cutoff (the first run after the upgrade, or after
// the daemon was off), so the prune never deletes a call whose day was not
// rolled.
func TestRollupLLMDaily_CoversEveryDayInTheLedger(t *testing.T) {
	database := OpenTestDB(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("o1", time.Date(2026, 9, 11, 9, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
		costCall("o2", time.Date(2026, 9, 17, 23, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
		costCall("w1", time.Date(2026, 9, 18, 0, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
	}))

	require.NoError(t, database.RollupLLMDaily(context.Background(), now, llmDailyLoc))
	rows, err := database.LLMDaily("2000-01-01", "2099-12-31", nil)
	require.NoError(t, err)
	var days []string
	for _, r := range rows {
		days = append(days, r.Day)
	}
	assert.Equal(t, []string{"2026-09-11", "2026-09-17", "2026-09-18"}, days)
}

// One call whose time does not parse is skipped; the rest is rolled.
func TestRollupLLMDaily_SkipsUnreadableTime(t *testing.T) {
	database := OpenTestDB(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("ok", time.Date(2026, 12, 15, 9, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
		{CallID: "bad", At: "2026-12-15 09:00", Surface: "watchtower", OK: true},
	}))

	require.NoError(t, database.RollupLLMDaily(context.Background(), now, llmDailyLoc))
	rows, err := database.LLMDaily("2000-01-01", "2099-12-31", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 1, rows[0].Calls)
}

func TestLLMDaily_FiltersDaysAndSurfaces(t *testing.T) {
	database := OpenTestDB(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("a", time.Date(2026, 12, 13, 9, 0, 0, 0, llmDailyLoc), "watchtower", "x", "daemon", usd(1), nil),
		costCall("b", time.Date(2026, 12, 14, 9, 0, 0, 0, llmDailyLoc), "workbench", "y", "mcp:workbench", usd(1), nil),
		costCall("c", time.Date(2026, 12, 15, 9, 0, 0, 0, llmDailyLoc), "chat", "", "cli:ai session", usd(1), nil),
	}))
	require.NoError(t, database.RollupLLMDaily(context.Background(), now, llmDailyLoc))

	rows, err := database.LLMDaily("2026-12-14", "2026-12-15", []string{"watchtower", "workbench"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "2026-12-14", rows[0].Day)
	assert.Equal(t, "workbench", rows[0].Surface)

	rows, err = database.LLMDaily("2026-12-14", "2026-12-15", nil)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "nil surfaces = every surface")
}

func TestLLMPruneCutoff_IsLocalMidnight89DaysBack(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	assert.Equal(t, time.Date(2026, 9, 18, 0, 0, 0, 0, llmDailyLoc), LLMPruneCutoff(now, llmDailyLoc))
}

// In America/Santiago DST starts at local midnight: 2026-09-06 00:00 does
// not exist, the day starts at 01:00 -03. Both the rollup's day bounds and
// the prune cutoff use that first real instant, never 23:00 the day before.
func TestLLMDaily_SkippedLocalMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	dstDay := time.Date(2026, 9, 6, 1, 0, 0, 0, loc)
	require.Equal(t, "-03", dstDay.Format("-07"), "tzdata: DST starts at 00:00 on 2026-09-06")

	assert.Equal(t, dstDay, localDayStart(2026, 9, 6, loc))
	assert.Equal(t, dstDay, LLMPruneCutoff(time.Date(2026, 12, 4, 10, 0, 0, 0, loc), loc))

	// Today = the DST day: the day before is rolled whole, today never.
	database := OpenTestDB(t)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("prev", time.Date(2026, 9, 5, 23, 30, 0, 0, loc), "watchtower", "digest", "daemon", usd(1), nil),
		costCall("today", dstDay.Add(30*time.Minute), "watchtower", "digest", "daemon", usd(1), nil),
	}))
	require.NoError(t, database.RollupLLMDaily(context.Background(), dstDay.Add(9*time.Hour), loc))
	rows, err := database.LLMDaily("2000-01-01", "2099-12-31", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "2026-09-05", rows[0].Day)

	// The next day: the DST day is rolled whole.
	require.NoError(t, database.RollupLLMDaily(context.Background(), time.Date(2026, 9, 7, 9, 0, 0, 0, loc), loc))
	rows, err = database.LLMDaily("2026-09-06", "2026-09-06", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 1, rows[0].Calls)
}

// A day whose morning calls an older binary's 90 × 24 h prune deleted after
// it was rolled keeps its whole row; a late-imported call still raises it.
func TestRollupLLMDaily_NeverShrinksADay(t *testing.T) {
	database := OpenTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, llmDailyLoc)
	day := time.Date(2026, 9, 17, 0, 0, 0, 0, llmDailyLoc)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("m1", day.Add(1*time.Hour), "watchtower", "digest", "daemon", usd(1), nil),
		costCall("m2", day.Add(5*time.Hour), "watchtower", "digest", "daemon", usd(1), nil),
		costCall("e1", day.Add(20*time.Hour), "watchtower", "digest", "daemon", usd(1), nil),
	}))
	require.NoError(t, database.RollupLLMDaily(ctx, now, llmDailyLoc))
	before, err := database.LLMDaily("2026-09-17", "2026-09-17", nil)
	require.NoError(t, err)
	require.Len(t, before, 1)
	require.Equal(t, 3, before[0].Calls)

	// The legacy prune, now − 90 × 24 h, cuts at 10:00 that day.
	n, err := database.PruneLLMCalls(now.Add(-90 * 24 * time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 2, n, "the morning calls are gone")
	require.NoError(t, database.RollupLLMDaily(ctx, now.Add(time.Hour), llmDailyLoc))
	after, err := database.LLMDaily("2026-09-17", "2026-09-17", nil)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the remainder does not overwrite the whole day")

	// A late call of a past day (all of it still in the ledger) is counted.
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("late", time.Date(2026, 12, 14, 9, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(1), nil),
	}))
	require.NoError(t, database.RollupLLMDaily(ctx, now, llmDailyLoc))
	rows, err := database.LLMDaily("2026-12-14", "2026-12-14", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 1, rows[0].Calls)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		costCall("late2", time.Date(2026, 12, 14, 21, 0, 0, 0, llmDailyLoc), "watchtower", "digest", "daemon", usd(2), nil),
	}))
	require.NoError(t, database.RollupLLMDaily(ctx, now, llmDailyLoc))
	rows, err = database.LLMDaily("2026-12-14", "2026-12-14", nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 2, rows[0].Calls)
	assert.InDelta(t, 3.0, rows[0].CostUSD, 1e-9)
}

// In Antarctica/Vostok the clock went back from +07 to +05 at 02:00 on
// 2023-12-18, so local midnight that day happened twice (17:00 and 19:00
// UTC). The day starts at the first.
func TestLLMDaily_RepeatedLocalMidnight(t *testing.T) {
	loc, err := time.LoadLocation("Antarctica/Vostok")
	require.NoError(t, err)
	first := time.Date(2023, 12, 17, 17, 0, 0, 0, time.UTC)
	second := time.Date(2023, 12, 17, 19, 0, 0, 0, time.UTC)
	require.Equal(t, "2023-12-18 00:00", first.In(loc).Format("2006-01-02 15:04"), "tzdata: midnight repeats")
	require.Equal(t, "2023-12-18 00:00", second.In(loc).Format("2006-01-02 15:04"), "tzdata: midnight repeats")

	got := localDayStart(2023, 12, 18, loc)
	assert.True(t, got.Equal(first), "got %s", got.UTC())
	// The days around it are unaffected.
	assert.True(t, localDayStart(2023, 12, 17, loc).Equal(time.Date(2023, 12, 16, 17, 0, 0, 0, time.UTC)))
	assert.True(t, localDayStart(2023, 12, 19, loc).Equal(time.Date(2023, 12, 18, 19, 0, 0, 0, time.UTC)))
}
