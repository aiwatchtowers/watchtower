package agentreport

import (
	"context"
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
}

// share is part / whole, 0 when whole is not above zero (never NaN or Inf).
func share(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return part / whole
}

// spendReport builds the spend block from the period's walk (period, its
// sessions' cost cost), the last shareWeeks weeks of the workbench's agent
// sessions and the own-AI cost in [since, now]. The own-AI window starts no
// earlier than the ledger's prune cutoff, so both sides of its share cover
// the same days.
func spendReport(main *db.DB, al *agentlogdb.DB, workbenchID int64, agent string, period *DaySpend, cost float64,
	since, now time.Time) (SpendReport, error) {
	out := SpendReport{Categories: period.Categories, CacheWrites: nonNil(period.CacheWrites)}
	wt := &out.Watchtower
	wt.ToolsUSD, wt.BriefUSD = period.Tags.WTTools, period.Tags.WTBrief
	wt.Share = share(wt.ToolsUSD+wt.BriefUSD, cost)
	var err error
	if wt.WeeklyShare, err = weeklyShare(al, workbenchID, agent, now); err != nil {
		return SpendReport{}, err
	}
	from := db.LLMPruneCutoff(now, now.Location())
	if since.After(from) {
		from = since
	}
	if wt.OwnAI.USD, err = main.LLMOwnCost(context.Background(), from, now); err != nil {
		return SpendReport{}, err
	}
	if wt.OwnAI.AgentsAllUSD, err = al.AgentCostAll(from.UTC().Format(tsLayout), now.UTC().Format(tsLayout)); err != nil {
		return SpendReport{}, err
	}
	wt.OwnAI.Share = share(wt.OwnAI.USD, wt.OwnAI.USD+wt.OwnAI.AgentsAllUSD)
	return out, nil
}

// weekStart is the first instant of the Monday of t's week, in t's location.
func weekStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return db.LocalDayStart(y, m, d-(int(t.Weekday())+6)%7, t.Location())
}

// weeklyShare is Share per week over the last shareWeeks weeks up to now,
// oldest first, weeks in now's location: one spend walk of the workbench's
// sessions of agent (AgentAll = every agent) in that span, its calls bucketed
// by the Monday of their week.
func weeklyShare(al *agentlogdb.DB, workbenchID int64, agent string, now time.Time) ([]WeekShare, error) {
	loc := now.Location()
	y, m, d := weekStart(now).Date()
	weeks := make([]WeekShare, shareWeeks)
	for i := range weeks {
		weeks[i].Week = db.LocalDayStart(y, m, d-7*(shareWeeks-1-i), loc).Format(time.DateOnly)
	}
	first := db.LocalDayStart(y, m, d-7*(shareWeeks-1), loc)
	filter := agent
	if filter == AgentAll {
		filter = ""
	}
	nowStr := now.UTC().Format(tsLayout)
	sessions, err := al.AgentReportSessions(workbenchID, first.UTC().Format(tsLayout), filter)
	if err != nil {
		return nil, err
	}
	sessions = slices.DeleteFunc(sessions, func(s agentlogdb.AgentReportSession) bool { return s.StartedAt > nowStr })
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
	events, err := al.AgentReportEvents(uuids)
	if err != nil {
		return nil, err
	}
	var parts []agentlogdb.AgentContextPart
	var listing []agentlogdb.AgentSkillListed
	if len(facts) > 0 {
		if parts, err = al.AgentReportContextParts(facts); err != nil {
			return nil, err
		}
		if listing, err = al.AgentReportSkillListing(facts); err != nil {
			return nil, err
		}
	}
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
