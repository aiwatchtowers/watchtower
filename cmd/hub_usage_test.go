package cmd

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/llmusage"
)

func usageTestCost(v float64) *float64 { return &v }

// usageSpendTestReport is a report whose four sections cost 1.10 / 0.40 /
// 1.20 / 0.50, with made-up token and call counts.
func usageSpendTestReport() usageLLMReport {
	var r usageLLMReport
	r.Period = "today"
	r.Watchtower.Totals = usageLLMTotals{Calls: 100, Input: 1000, Output: 100, CostUSD: usageTestCost(1.10)}
	r.OwnAutomations.Totals = usageLLMTotals{Calls: 20, Input: 200, CacheRead: 50, CostUSD: usageTestCost(0.40), CostIsEstimate: true}
	r.Chats = usageLLMTotals{Calls: 30, Input: 300, CacheWrite: 30, Output: 30, CostUSD: usageTestCost(1.20)}
	r.PageTotal = usageLLMTotals{Calls: 150, Input: 1500, CacheRead: 50, CacheWrite: 30, Output: 130}
	r.Workbenches.Totals = usageLLMTotals{Calls: 64, Input: 4000, CacheRead: 900, CacheWrite: 90, Output: 10, CostUSD: usageTestCost(0.50)}
	return r
}

func TestUsageSpendPeriodSumsFourSections(t *testing.T) {
	near := func(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }

	p := usageSpendPeriod(usageSpendTestReport())
	if p.Period != "today" || !near(p.CostUSD, 3.20) || p.CostIsLowerBound || !p.CostIsEstimate {
		t.Fatalf("four sections: %+v (cost %v)", p, *p.CostUSD)
	}
	if p.Tokens != 1500+50+30+130+4000+900+90+10 || p.Calls != 150+64 {
		t.Fatalf("tokens %d, calls %d", p.Tokens, p.Calls)
	}
	if !near(p.Watchtower, 1.10) || !near(p.OwnAutomations, 0.40) || !near(p.Chats, 1.20) || !near(p.Workbenches, 0.50) {
		t.Fatalf("sections %+v", p)
	}

	// Chats without calls: no cost and no flag of its own, nothing to flag.
	r := usageSpendTestReport()
	r.Chats = usageLLMTotals{}
	if p := usageSpendPeriod(r); !near(p.CostUSD, 2.00) || p.CostIsLowerBound || p.Chats != nil {
		t.Fatalf("chats with no calls: %+v", p)
	}

	// Chats with calls but no price: the total is a lower bound.
	r = usageSpendTestReport()
	r.Chats = usageLLMTotals{Calls: 3, NoPriceCalls: 3, CostIsLowerBound: true}
	if p := usageSpendPeriod(r); !near(p.CostUSD, 2.00) || !p.CostIsLowerBound {
		t.Fatalf("chats without a price: %+v", p)
	}

	// No section priced: no total.
	r = usageSpendTestReport()
	r.Watchtower.Totals.CostUSD, r.OwnAutomations.Totals.CostUSD, r.Chats.CostUSD, r.Workbenches.Totals.CostUSD = nil, nil, nil, nil
	if p := usageSpendPeriod(r); p.CostUSD != nil {
		t.Fatalf("all nil: cost %v", *p.CostUSD)
	}
}

// hubUsageSpend reads the report for today, 7 days and 30 days, in that
// order, with the ledger's first call as ledger_since; a cancelled build
// stops with the context's error.
func TestUsageSpendReadsThePeriods(t *testing.T) {
	_, ws := usageLLMEnv(t)
	// One fixed local clock for the call and the report: "today" never
	// straddles a midnight.
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	call := usageCall("c1", "chat", "", "", "claude-sonnet-4-6", 0.25)
	call.At = now.Add(-time.Hour).UTC().Format(time.RFC3339)
	writeUsageSpool(t, llmusage.SpoolPath(ws), call)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	spend, err := hubUsageSpend(cfg)(context.Background(), now)
	require.NoError(t, err)
	require.Len(t, spend.Periods, 3)
	for i, want := range []string{"today", "7d", "30d"} {
		p := spend.Periods[i]
		require.Equal(t, want, p.Period)
		require.Equal(t, int64(1), p.Calls, want)
		require.NotNil(t, p.CostUSD, want)
		require.InDelta(t, 0.25, *p.CostUSD, 1e-9, want)
	}
	// The windows the hub totalled: today is the Mac's local day, the
	// rolling periods end at the build time.
	midnight := time.Date(2026, 12, 12, 0, 0, 0, 0, time.Local)
	require.True(t, spend.Periods[0].Start.Equal(midnight), "today start %v", spend.Periods[0].Start)
	require.True(t, spend.Periods[0].End.Equal(midnight.AddDate(0, 0, 1)), "today end %v", spend.Periods[0].End)
	require.True(t, spend.Periods[1].Start.Equal(now.Add(-7*24*time.Hour)), "7d start %v", spend.Periods[1].Start)
	require.True(t, spend.Periods[2].Start.Equal(now.Add(-30*24*time.Hour)), "30d start %v", spend.Periods[2].Start)
	for _, p := range spend.Periods[1:] {
		require.True(t, p.End.Equal(now), "%s end %v", p.Period, p.End)
	}
	at, err := time.Parse(time.RFC3339, call.At)
	require.NoError(t, err)
	require.True(t, spend.LedgerSince.Equal(at), "ledger_since %v, want %v", spend.LedgerSince, at)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hubUsageSpend(cfg)(ctx, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled build = %v", err)
	}
}

// The report's ledger read takes the build's context: a cancelled one stops
// the read itself, not only the next period.
func TestUsageSpendLedgerReadTakesTheContext(t *testing.T) {
	usageLLMEnv(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	if _, err := buildUsageLLMReport(ctx, cfg, "today", now.Add(-time.Hour)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled report = %v", err)
	}
}

// ledger_since is the earliest parsable value; an unparsable one is left
// out instead of failing the spend.
func TestUsageSpendLedgerSinceSkipsAnUnparsableValue(t *testing.T) {
	early := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	late := early.Add(48 * time.Hour)
	if got := earliestLedgerSince(time.Time{}, "not a time"); !got.IsZero() {
		t.Fatalf("unparsable from zero = %v", got)
	}
	if got := earliestLedgerSince(late, "not a time"); !got.Equal(late) {
		t.Fatalf("unparsable kept %v, want %v", got, late)
	}
	if got := earliestLedgerSince(late, ""); !got.Equal(late) {
		t.Fatalf("empty = %v", got)
	}
	if got := earliestLedgerSince(late, early.Format(time.RFC3339)); !got.Equal(early) {
		t.Fatalf("earlier = %v", got)
	}
	if got := earliestLedgerSince(early, late.Format(time.RFC3339)); !got.Equal(early) {
		t.Fatalf("later replaced the earliest: %v", got)
	}
}
