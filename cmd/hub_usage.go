package cmd

import (
	"context"
	"fmt"
	"log"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/wire"
)

// hubUsagePeriods are the spend periods the usage slice carries, in order.
var hubUsagePeriods = []string{"today", "7d", "30d"}

// hubUsageSpend is the usage slice's AI spend (#2819): the `usage llm`
// report for today, 7 days and 30 days, each reduced to its totals. It
// reads like the CLI (database read-only, the spool in place, agentlog.db
// read-only), so the phone matches the Mac's Usage tab at the same moment.
// The ledger read takes ctx; the agentlog.db totals do not.
func hubUsageSpend(cfg *config.Config) func(context.Context, time.Time) (sources.UsageSpend, error) {
	return func(ctx context.Context, now time.Time) (sources.UsageSpend, error) {
		var out sources.UsageSpend
		for _, p := range hubUsagePeriods {
			if err := ctx.Err(); err != nil {
				return sources.UsageSpend{}, err
			}
			since, err := usageLLMSince(p, now)
			if err != nil {
				return sources.UsageSpend{}, err
			}
			r, err := buildUsageLLMReport(ctx, cfg, p, since)
			if err != nil {
				return sources.UsageSpend{}, fmt.Errorf("usage spend %s: %w", p, err)
			}
			out.LedgerSince = earliestLedgerSince(out.LedgerSince, r.LedgerSince)
			period := usageSpendPeriod(r)
			period.Start, period.End = wire.Time{Time: since.UTC()}, wire.Time{Time: usagePeriodEnd(p, since, now).UTC()}
			out.Periods = append(out.Periods, period)
		}
		return out, nil
	}
}

// usagePeriodEnd is where a period's window ends: today at the next local
// midnight after since (the Mac's day, not the phone's), the rolling
// periods at the build time the report was read up to.
func usagePeriodEnd(period string, since, now time.Time) time.Time {
	if period == "today" {
		y, m, d := since.Date()
		return time.Date(y, m, d+1, 0, 0, 0, 0, since.Location())
	}
	return now
}

// earliestLedgerSince is the earlier of cur and the report's ledger_since
// (RFC 3339, "" = nothing recorded). An unparsable value is logged and
// skipped: the phone loses the "since" line, never the spend itself.
func earliestLedgerSince(cur time.Time, raw string) time.Time {
	if raw == "" {
		return cur
	}
	ls, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		log.Printf("hub usage: ledger_since %q unparsable, left out: %v", raw, err)
		return cur
	}
	if cur.IsZero() || ls.Before(cur) {
		return ls
	}
	return cur
}

// usageSpendPeriod reduces a report to the phone's period: the cost of the
// four sections (Watchtower, own automations, chats, workbenches) and their
// sum, nil when none had a priced call. The total is a lower bound only
// when a section's own flag says a call had no price; a section with no
// calls adds nothing and flags nothing.
func usageSpendPeriod(r usageLLMReport) sources.UsageSpendPeriod {
	sections := []usageLLMTotals{r.Watchtower.Totals, r.OwnAutomations.Totals, r.Chats, r.Workbenches.Totals}
	p := sources.UsageSpendPeriod{
		Period:         r.Period,
		Watchtower:     r.Watchtower.Totals.CostUSD,
		OwnAutomations: r.OwnAutomations.Totals.CostUSD,
		Chats:          r.Chats.CostUSD,
		Workbenches:    r.Workbenches.Totals.CostUSD,
		Calls:          r.PageTotal.Calls + r.Workbenches.Totals.Calls,
	}
	for _, t := range []usageLLMTotals{r.PageTotal, r.Workbenches.Totals} {
		p.Tokens += t.Input + t.CacheRead + t.CacheWrite + t.Output
	}
	for _, s := range sections {
		if s.CostUSD != nil {
			sum := *s.CostUSD
			if p.CostUSD != nil {
				sum += *p.CostUSD
			}
			p.CostUSD = &sum
		}
		p.CostIsEstimate = p.CostIsEstimate || s.CostIsEstimate
		p.CostIsLowerBound = p.CostIsLowerBound || s.CostIsLowerBound
	}
	return p
}
