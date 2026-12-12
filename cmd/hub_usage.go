package cmd

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/hub/slices/sources"
)

// hubUsagePeriods are the spend periods the usage slice carries, in order.
var hubUsagePeriods = []string{"today", "7d", "30d"}

// hubUsageSpend is the usage slice's AI spend (#2819): the `usage llm`
// report for today, 7 days and 30 days, each reduced to its totals. It
// reads like the CLI (database read-only, the spool in place, agentlog.db
// read-only), so the phone matches the Mac's Usage tab at the same moment.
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
			r, err := buildUsageLLMReport(cfg, p, since)
			if err != nil {
				return sources.UsageSpend{}, fmt.Errorf("usage spend %s: %w", p, err)
			}
			if r.LedgerSince != "" {
				ls, err := time.Parse(time.RFC3339, r.LedgerSince)
				if err != nil {
					return sources.UsageSpend{}, fmt.Errorf("usage spend: ledger_since: %w", err)
				}
				if out.LedgerSince.IsZero() || ls.Before(out.LedgerSince) {
					out.LedgerSince = ls
				}
			}
			out.Periods = append(out.Periods, usageSpendPeriod(r))
		}
		return out, nil
	}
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
