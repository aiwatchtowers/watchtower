package agentreport

import (
	"context"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// shareWeeks is how many weeks weekly_share covers, this one included.
const shareWeeks = 8

// SpendReport is the overview's spend block (spec §3): where the period's
// cost went, its cache writes by reason and what Watchtower cost.
type SpendReport struct {
	Categories  SpendCategories `json:"categories"`
	CacheWrites []CacheWriteRow `json:"cache_writes"`
	Watchtower  WatchtowerCost  `json:"watchtower"`
}

// WatchtowerCost is Watchtower's part of the spend. ToolsUSD (its workbench
// tools' results) and BriefUSD (its hooks and watchtower-* skills) are inside
// this workbench's categories, and Share is their share of its cost. OwnAI is
// global: llm_calls has no workbench, so it is never added to one
// workbench's numbers (spec D11, D12).
type WatchtowerCost struct {
	ToolsUSD    float64     `json:"tools_usd"`
	BriefUSD    float64     `json:"brief_usd"`
	Share       float64     `json:"share"`
	WeeklyShare []WeekShare `json:"weekly_share"`
	OwnAI       OwnAICost   `json:"own_ai"`
}

// WeekShare is Share over one week, keyed by its Monday (local, YYYY-MM-DD).
type WeekShare struct {
	Week  string  `json:"week"`
	Share float64 `json:"share"`
}

// OwnAICost is Watchtower's own AI (llm_calls on surface watchtower or
// workbench) against every workbench's agent cost in the same window.
type OwnAICost struct {
	USD          float64 `json:"usd"`
	AgentsAllUSD float64 `json:"agents_all_usd"`
	Share        float64 `json:"share"` // USD / (USD + AgentsAllUSD)
	// Since is the local YYYY-MM-DD the sums start from: the period's
	// start, or db.LLMPruneCutoff (local midnight of today − 89 days, the
	// oldest day llm_calls keeps) when the period starts earlier.
	Since string `json:"since"`
}

// share is part / whole, 0 when whole is not above zero (never NaN or Inf).
func share(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return part / whole
}

// emptySpend is the block BuildOverview leaves until AddSpend: zeros and
// empty lists, never null.
func emptySpend() SpendReport {
	return SpendReport{CacheWrites: []CacheWriteRow{}, Watchtower: WatchtowerCost{WeeklyShare: []WeekShare{}}}
}

// AddSpend fills ov.Spend (spec §3). It is the report path's step after
// BuildOverview (the agents report command, which the Desktop pane and the
// tuning session read); the coach's overviews skip it, since it reads 8 weeks
// of events and every workbench's agent cost.
//
// The categories, cache writes and Watchtower's share come from the
// period's walk; weekly_share covers the last shareWeeks weeks; own AI is
// the llm_calls cost in [since, now]. Weeks start on Monday 00:00 in loc,
// the owner's local time.
func (ov *Overview) AddSpend(ctx context.Context, main *db.DB, al *agentlogdb.DB, since, now time.Time, loc *time.Location) error {
	period := ov.period
	if period == nil {
		period = newDaySpend()
		period.finish()
	}
	out := SpendReport{Categories: period.Categories, CacheWrites: nonNil(period.CacheWrites)}
	wt := &out.Watchtower
	wt.ToolsUSD, wt.BriefUSD = period.Tags.WTTools, period.Tags.WTBrief
	wt.Share = share(wt.ToolsUSD+wt.BriefUSD, ov.Totals.CostUSD)
	var err error
	if wt.WeeklyShare, err = weeklyShare(ctx, al, ov.WorkbenchID, ov.Agent, now.In(loc)); err != nil {
		return fmt.Errorf("weekly share: %w", err)
	}
	// llm_calls keeps only the days since db.LLMPruneCutoff (the daemon
	// prunes at local midnight of today − 89 days, in the same loc), so the
	// own-AI window starts there at the earliest and both sides of its share
	// cover the same days, even when the period is longer (--days 0).
	from := db.LLMPruneCutoff(now, loc)
	if since.After(from) {
		from = since
	}
	wt.OwnAI.Since = from.In(loc).Format(time.DateOnly)
	if wt.OwnAI.USD, err = main.LLMOwnCost(ctx, from, now); err != nil {
		return err
	}
	if wt.OwnAI.AgentsAllUSD, err = al.AgentCostAll(ctx, from, now); err != nil {
		return err
	}
	wt.OwnAI.Share = share(wt.OwnAI.USD, wt.OwnAI.USD+wt.OwnAI.AgentsAllUSD)
	ov.Spend = out
	return nil
}

// weekStart is the first instant of the Monday of t's week, in t's location.
func weekStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return db.LocalDayStart(y, m, d-(int(t.Weekday())+6)%7, t.Location())
}

// weeklyShare is Share per week over the last shareWeeks weeks up to now,
// oldest first, weeks in now's location: one spend walk of the workbench's
// sessions of agent (AgentAll = every agent) with an event in that span (a
// Codex root whose child rollouts write past its ended_at included), its
// calls bucketed by the Monday of their week.
func weeklyShare(ctx context.Context, al *agentlogdb.DB, workbenchID int64, agent string, now time.Time) ([]WeekShare, error) {
	loc := now.Location()
	y, m, d := weekStart(now).Date()
	weeks := make([]WeekShare, shareWeeks)
	for i := range weeks {
		weeks[i].Week = db.LocalDayStart(y, m, d-7*(shareWeeks-1-i), loc).Format(time.DateOnly)
	}
	first := db.LocalDayStart(y, m, d-7*(shareWeeks-1), loc)
	sessions, err := al.AgentDaySessions(ctx, workbenchID, first, now)
	if err != nil {
		return nil, err
	}
	if agent != AgentAll {
		sessions = slices.DeleteFunc(sessions, func(s agentlogdb.AgentReportSession) bool { return s.Agent != agent })
	}
	if len(sessions) == 0 {
		return weeks, nil
	}
	var uuids, facts []string
	for _, s := range sessions {
		uuids = append(uuids, s.SessionUUID)
		if s.Facts {
			facts = append(facts, s.SessionUUID)
		}
	}
	events, err := al.AgentReportEventsContext(ctx, uuids)
	if err != nil {
		return nil, err
	}
	var parts []agentlogdb.AgentContextPart
	var listing []agentlogdb.AgentSkillListed
	if len(facts) > 0 {
		if parts, err = al.AgentReportContextPartsContext(ctx, facts); err != nil {
			return nil, err
		}
		if listing, err = al.AgentReportSkillListingContext(ctx, facts); err != nil {
			return nil, err
		}
	}
	// Calls before the first week or after now fall in no listed week.
	by := Spend(sessions, eventsByUUID(events), parts, listing, func(ts string) string {
		at, ok := parseAt(ts)
		if !ok || at.After(now) {
			return ""
		}
		return weekStart(at.In(loc)).Format(time.DateOnly)
	})
	for i := range weeks {
		if s := by[weeks[i].Week]; s != nil {
			c := s.Categories
			weeks[i].Share = share(s.Tags.WTTools+s.Tags.WTBrief, c.Work+c.Instructions+c.Tooling+c.Output+c.NotMeasured)
		}
	}
	return weeks, nil
}
