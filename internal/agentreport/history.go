package agentreport

import (
	"context"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// History is `agents history`: the agents' spend per day, week or month,
// with Watchtower's own AI beside it in the All view and the tuning markers
// (spec §5). Finished days come from the daemon's daily tables; today is
// computed live from the events with the same walk. It writes nothing.
type History struct {
	By        string          `json:"by"`
	Agent     string          `json:"agent"`
	Workbench *int64          `json:"workbench"` // nil = every workbench
	From      string          `json:"from"`      // the first bucket's start, YYYY-MM-DD
	To        string          `json:"to"`        // today, YYYY-MM-DD
	Buckets   []HistoryBucket `json:"buckets"`
	Totals    HistoryTotals   `json:"totals"`
	Markers   []HistoryMarker `json:"markers"`
}

// HistoryBucket is one day, week (from Monday) or calendar month, local.
type HistoryBucket struct {
	Start          string          `json:"start"` // YYYY-MM-DD
	Sessions       int             `json:"sessions"`
	Cost           SpendCategories `json:"cost"`
	OwnAIUSD       *float64        `json:"own_ai_usd"` // nil for one workbench (D12)
	CostPerSession float64         `json:"cost_per_session"`
}

// HistoryTotals sums the buckets; avg_per_bucket and work_share are of the
// agents' spend only.
type HistoryTotals struct {
	AgentsUSD    float64  `json:"agents_usd"`
	OwnAIUSD     *float64 `json:"own_ai_usd"`
	AvgPerBucket float64  `json:"avg_per_bucket"`
	WorkShare    float64  `json:"work_share"`
}

// HistoryMarker is a tuning change and the median session cost of the
// same agent filter 7 days each side of it.
type HistoryMarker struct {
	At        string      `json:"at"` // RFC 3339, local
	Kind      string      `json:"kind"`
	Label     string      `json:"label"`
	Before    HistorySide `json:"before"`
	After     HistorySide `json:"after"`
	EffectPct *float64    `json:"effect_pct"` // nil when either side has fewer than markerMinSessions
}

// HistorySide is one side of a marker.
type HistorySide struct {
	Sessions   int     `json:"sessions"`
	MedianCost float64 `json:"median_cost"`
}

// historyBuckets is the bucket count of each --by.
var historyBuckets = map[string]int{"day": 30, "week": 26, "month": 12}

// ownAISurfaces are the llm_calls surfaces that are Watchtower's own AI
// (never chat, the owner's own chat), as LLMOwnCost.
var ownAISurfaces = []string{"watchtower", "workbench"}

// BuildHistory builds the history of workbench workbenchID (0 = every
// workbench with daily rows or with calls today, deleted and disabled ones
// included) by day, week or month for agent (AgentAll or "" = every
// agent), as of now in loc.
func BuildHistory(main *db.DB, al *agentlogdb.DB, workbenchID int64, by, agent string, now time.Time, loc *time.Location) (*History, error) {
	n, ok := historyBuckets[by]
	if !ok {
		return nil, fmt.Errorf("--by must be day, week or month, not %q", by)
	}
	if !ValidAgent(agent) {
		return nil, fmt.Errorf("unknown agent %q (all, claude or codex)", agent)
	}
	if agent == "" {
		agent = AgentAll
	}
	ctx := context.Background()
	now = now.In(loc)
	y, m, d := now.Date()
	todayStart := db.LocalDayStart(y, m, d, loc)
	today := now.Format(time.DateOnly)
	yesterday := time.Date(y, m, d-1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)

	h := &History{By: by, Agent: agent, To: today, Buckets: historyStarts(by, n, y, m, d), Markers: []HistoryMarker{}}
	h.From = h.Buckets[0].Start
	idx := make(map[string]*HistoryBucket, n)
	for i := range h.Buckets {
		idx[h.Buckets[i].Start] = &h.Buckets[i]
	}
	at := func(day string) *HistoryBucket { return idx[bucketStart(by, day)] }

	// live: the workbenches with a call today, the only ones today's read
	// walks (one with daily rows but idle today costs no session read).
	live, err := al.ProjectsWithCalls(ctx, todayStart, now)
	if err != nil {
		return nil, err
	}
	var projects, rowScope []int64
	if workbenchID != 0 {
		h.Workbench = &workbenchID
		projects, rowScope = []int64{workbenchID}, []int64{workbenchID}
		if slices.Contains(live, workbenchID) {
			live = []int64{workbenchID}
		} else {
			live = nil
		}
	} else if projects, err = allProjects(al, live); err != nil {
		return nil, err
	}

	// Finished days: the daemon's rows. A zero-call row is a marker that
	// settles an empty day, not data.
	rows, err := al.DailyRows(rowScope, h.From, yesterday)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		b := at(r.Day)
		if r.Calls == 0 || b == nil || (agent != AgentAll && r.Agent != agent) {
			continue
		}
		b.Sessions += r.Sessions
		addCategories(&b.Cost, SpendCategories{Work: r.CostWork, Instructions: r.CostInstructions, Tooling: r.CostTooling,
			Output: r.CostOutput, NotMeasured: r.CostNotMeasured})
	}

	// Today, live.
	sessions, spend, err := todaySpend(ctx, al, live, agent, todayStart, now, loc)
	if err != nil {
		return nil, err
	}
	if b := at(today); b != nil {
		b.Sessions += sessions
		addCategories(&b.Cost, spend.Categories)
	}

	if workbenchID == 0 {
		if err := addOwnAI(ctx, main, h, at, todayStart, now, yesterday, today); err != nil {
			return nil, err
		}
	}

	var work float64
	for i := range h.Buckets {
		b := &h.Buckets[i]
		usd := sumCategories(b.Cost)
		if b.Sessions > 0 {
			b.CostPerSession = usd / float64(b.Sessions)
		}
		h.Totals.AgentsUSD += usd
		work += b.Cost.Work
		if b.OwnAIUSD != nil {
			if h.Totals.OwnAIUSD == nil {
				h.Totals.OwnAIUSD = new(float64)
			}
			*h.Totals.OwnAIUSD += *b.OwnAIUSD
		}
	}
	h.Totals.AvgPerBucket = h.Totals.AgentsUSD / float64(n)
	h.Totals.WorkShare = share(work, h.Totals.AgentsUSD)

	firstDay, _ := time.Parse(time.DateOnly, h.From)
	from := db.LocalDayStart(firstDay.Year(), firstDay.Month(), firstDay.Day(), loc)
	if h.Markers, err = buildMarkers(ctx, main, al, workbenchID, projects, agent, from, now, loc); err != nil {
		return nil, err
	}
	return h, nil
}

// historyStarts lays out n buckets ending with today's: days, weeks from
// Monday or calendar months, as dates (a local midnight may not exist).
func historyStarts(by string, n, y int, m time.Month, d int) []HistoryBucket {
	out := make([]HistoryBucket, n)
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for i := range out {
		back := n - 1 - i
		var s time.Time
		switch by {
		case "day":
			s = today.AddDate(0, 0, -back)
		case "week":
			s = mondayOf(today).AddDate(0, 0, -7*back)
		default:
			s = time.Date(y, m-time.Month(back), 1, 0, 0, 0, 0, time.UTC)
		}
		out[i].Start = s.Format(time.DateOnly)
	}
	return out
}

// bucketStart is the start of the bucket holding day (YYYY-MM-DD).
func bucketStart(by, day string) string {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ""
	}
	switch by {
	case "week":
		t = mondayOf(t)
	case "month":
		t = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return t.Format(time.DateOnly)
}

func mondayOf(t time.Time) time.Time { return t.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7)) }

// sumCategories is what the categories add up to: the calls' cost.
func sumCategories(c SpendCategories) float64 {
	return c.Work + c.Instructions + c.Tooling + c.Output + c.NotMeasured
}

func addCategories(to *SpendCategories, c SpendCategories) {
	to.Work += c.Work
	to.Instructions += c.Instructions
	to.Tooling += c.Tooling
	to.Output += c.Output
	to.NotMeasured += c.NotMeasured
}

// allProjects is the All view's scope: every workbench with daily rows, and
// every one with a call today, live (D19: deleted and disabled ones included).
func allProjects(al *agentlogdb.DB, live []int64) ([]int64, error) {
	rolled, err := al.DailyProjects()
	if err != nil {
		return nil, err
	}
	out := append(rolled, live...)
	slices.Sort(out)
	return slices.Compact(out), nil
}

// daySessions reads one workbench's sessions of a day; a test counts the
// reads through it.
var daySessions = (*agentlogdb.DB).AgentDaySessions

// todaySpend is today's live part: the sessions of projects (those with a
// call today) whose first api
// call is in [todayStart, now], and the spend of every call in that window
// (a session that started yesterday included), by the rollup's walk.
func todaySpend(ctx context.Context, al *agentlogdb.DB, projects []int64, agent string, todayStart, now time.Time,
	loc *time.Location) (int, DaySpend, error) {
	y, m, d := todayStart.In(loc).Date()
	tomorrow := db.LocalDayStart(y, m, d+1, loc)
	var sessions []agentlogdb.AgentReportSession
	seen := map[string]bool{}
	for _, pid := range projects {
		ss, err := daySessions(al, ctx, pid, todayStart, tomorrow)
		if err != nil {
			return 0, DaySpend{}, err
		}
		for _, s := range ss {
			if seen[s.SessionUUID] || (agent != AgentAll && s.Agent != agent) {
				continue
			}
			seen[s.SessionUUID] = true
			sessions = append(sessions, s)
		}
	}
	if len(sessions) == 0 {
		return 0, DaySpend{}, nil
	}
	uuids := make([]string, len(sessions))
	var facts []string
	for i, s := range sessions {
		uuids[i] = s.SessionUUID
		if s.Facts {
			facts = append(facts, s.SessionUUID)
		}
	}
	events, err := al.AgentReportEventsContext(ctx, uuids)
	if err != nil {
		return 0, DaySpend{}, err
	}
	var parts []agentlogdb.AgentContextPart
	var listing []agentlogdb.AgentSkillListed
	if len(facts) > 0 {
		if parts, err = al.AgentReportContextPartsContext(ctx, facts); err != nil {
			return 0, DaySpend{}, err
		}
		if listing, err = al.AgentReportSkillListingContext(ctx, facts); err != nil {
			return 0, DaySpend{}, err
		}
	}
	by := eventsByUUID(events)
	n := 0
	for _, s := range sessions {
		if first, ok := firstCall(by[s.SessionUUID]); ok && agentlogdb.InWindow(first.Format(time.RFC3339Nano), todayStart, now) {
			n++
		}
	}
	const key = "today"
	sp := Spend(sessions, by, parts, listing, func(ts string) string {
		if agentlogdb.InWindow(ts, todayStart, now) {
			return key
		}
		return ""
	})[key]
	if sp == nil {
		return n, DaySpend{}, nil
	}
	return n, *sp, nil
}

// firstCall is the earliest parseable api call ts among events.
func firstCall(events []agentlogdb.AgentReportEvent) (time.Time, bool) {
	var first time.Time
	for _, e := range events {
		if e.Kind != "api_call" {
			continue
		}
		if t, ok := parseAt(e.TS); ok && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	return first, !first.IsZero()
}

// addOwnAI fills the All view's own AI: finished days from llm_daily, today
// from llm_calls (D11: global, never added to one workbench).
func addOwnAI(ctx context.Context, main *db.DB, h *History, at func(string) *HistoryBucket,
	todayStart, now time.Time, yesterday, today string) error {
	for i := range h.Buckets {
		h.Buckets[i].OwnAIUSD = new(float64)
	}
	rows, err := main.LLMDaily(h.From, yesterday, ownAISurfaces)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if b := at(r.Day); b != nil {
			*b.OwnAIUSD += r.CostUSD
		}
	}
	live, err := main.LLMOwnCost(ctx, todayStart, now)
	if err != nil {
		return err
	}
	if b := at(today); b != nil {
		*b.OwnAIUSD += live
	}
	return nil
}
