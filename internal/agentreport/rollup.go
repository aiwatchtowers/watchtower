package agentreport

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// RollupDaysPerPass bounds the days one RollupDaily pass recomputes, so the
// first pass after the upgrade backfills months of events over a few sync
// cycles instead of in one long pass.
const RollupDaysPerPass = 14

// RollupResult is what one RollupDaily pass did: DaysWritten counts the
// days stored with calls (a settled marker day does not count). Pending:
// differing days remain (the day cap, the budget or ctx stopped the pass,
// or a write failed), so the caller runs it again next cycle.
type RollupResult struct {
	DaysWritten int
	Pending     bool
}

// roller is one RollupDaily pass; upsert, clock, sessions and spend are
// seams for tests.
type roller struct {
	al       *agentlogdb.DB
	upsert   func([]agentlogdb.DailyRow) error
	clock    func() time.Time
	sessions func(ctx context.Context, projectID int64, from, to time.Time) ([]agentlogdb.AgentReportSession, error)
	spend    func(sessions []agentlogdb.AgentReportSession, by map[string][]agentlogdb.AgentReportEvent,
		parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, bucket func(string) string) map[string]*DaySpend
}

// RollupDaily writes the workbench's finished local days (in loc, before
// now's day) into agent_log_daily (spec §4). The signature (calls, cost,
// token sums) of every finished day and agent is read from the events and
// compared with the stored rows'; the differing days (no row, a late scan,
// a reprice, a reparse) are recomputed oldest first, at most
// RollupDaysPerPass, until budget (0 = unbounded) or ctx runs out. Each day
// is computed outside any write transaction — the sessions with an event
// that day, their whole events and the spend walk, keeping only that day's
// bucket — and then written in one short transaction, so a pass that stops
// anywhere leaves only complete days. The first day of a pass is computed
// even past budget, so a slow machine still makes progress; later days'
// reads stop at the budget's deadline. A pass stopped by ctx or the budget
// is Pending with no error. Today is never written. Last, today's disk
// sizes of folder are snapshotted ("" = none); the first snapshot of a day
// wins.
func RollupDaily(ctx context.Context, al *agentlogdb.DB, projectID int64, folder string, now time.Time,
	loc *time.Location, budget time.Duration) (RollupResult, error) {
	r := roller{al: al, upsert: al.UpsertDaily, clock: time.Now, sessions: al.AgentDaySessions, spend: Spend}
	return r.run(ctx, projectID, folder, now, loc, budget)
}

func (r roller) run(ctx context.Context, projectID int64, folder string, now time.Time,
	loc *time.Location, budget time.Duration) (RollupResult, error) {
	var res RollupResult
	start := r.clock()
	later := ctx // the reads of the days after the first stop at the budget
	if budget > 0 {
		var cancel context.CancelFunc
		later, cancel = context.WithDeadline(ctx, start.Add(budget))
		defer cancel()
	}
	today := now.In(loc).Format(time.DateOnly)
	sigs, err := r.al.DaySignatures(ctx, projectID, loc, today)
	if err != nil {
		if ctx.Err() != nil {
			return RollupResult{Pending: true}, nil
		}
		return res, err
	}
	stored, err := r.al.StoredSignatures(projectID)
	if err != nil {
		return res, err
	}
	byDay := map[string]map[string]agentlogdb.Signature{} // day → agent → signature
	var days []string
	for k, s := range sigs {
		if byDay[k.Day] == nil {
			byDay[k.Day] = map[string]agentlogdb.Signature{}
		}
		byDay[k.Day][k.Agent] = s
	}
	for day, agents := range byDay {
		for agent, s := range agents {
			if old, ok := stored[agentlogdb.DayAgent{Day: day, Agent: agent}]; !ok || !old.Same(s) {
				days = append(days, day)
				break
			}
		}
	}
	slices.Sort(days)

	writtenAt := now.UTC().Format(time.RFC3339)
	for i, day := range days {
		dctx := ctx
		if i > 0 {
			dctx = later
		}
		if i == RollupDaysPerPass || dctx.Err() != nil || (i > 0 && budget > 0 && r.clock().Sub(start) >= budget) {
			res.Pending = true
			break
		}
		rows, err := r.dayRows(dctx, projectID, day, byDay[day], loc, writtenAt)
		if err != nil && dctx.Err() != nil {
			res.Pending = true
			break
		}
		if err == nil {
			err = r.upsert(rows)
		}
		if err != nil {
			res.Pending = true
			return res, fmt.Errorf("daily rollup of workbench %d, %s: %w", projectID, day, err)
		}
		if slices.ContainsFunc(rows, func(x agentlogdb.DailyRow) bool { return x.Calls > 0 }) {
			res.DaysWritten++
		}
	}

	if folder != "" {
		ds := diskSizes(folder)
		if err := r.al.SnapshotDisk(projectID, today, agentlogdb.DiskSnapshot{
			ClaudeMDBytes: ds.ClaudeMDBytes, ClaudeMDLines: ds.ClaudeMDLines, RulesBytes: ds.RulesBytes}); err != nil {
			return res, err
		}
	}
	return res, nil
}

// dayRows computes day's rows, one per agent of sigs (the day's
// signatures, stored with the rows). The walk loads every session that may
// have an event that day and all of its events, so a session that started
// earlier keeps its context; only the day's calls (bucketed by LocalDay,
// the signatures' rule) are counted. A session counts on the day of its
// first api call. An agent whose walk finds no call that day gets a marker
// row (no calls, the day's signature), which settles the day until its
// signature changes.
func (r roller) dayRows(ctx context.Context, projectID int64, day string, sigs map[string]agentlogdb.Signature,
	loc *time.Location, writtenAt string) ([]agentlogdb.DailyRow, error) {
	t, err := time.Parse(time.DateOnly, day) // the date only: a local midnight may not exist
	if err != nil {
		return nil, err
	}
	y, m, d := t.Date()
	sessions, err := r.sessions(ctx, projectID, db.LocalDayStart(y, m, d, loc), db.LocalDayStart(y, m, d+1, loc))
	if err != nil {
		return nil, err
	}
	uuids := make([]string, len(sessions))
	var facts []string
	for i, s := range sessions {
		uuids[i] = s.SessionUUID
		if s.Facts {
			facts = append(facts, s.SessionUUID)
		}
	}
	events, err := r.al.AgentReportEventsContext(ctx, uuids)
	if err != nil {
		return nil, err
	}
	var parts []agentlogdb.AgentContextPart
	var listing []agentlogdb.AgentSkillListed
	if len(facts) > 0 {
		if parts, err = r.al.AgentReportContextPartsContext(ctx, facts); err != nil {
			return nil, err
		}
		if listing, err = r.al.AgentReportSkillListingContext(ctx, facts); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	by := eventsByUUID(events)
	bucket := func(ts string) string {
		d, _ := agentlogdb.LocalDay(ts, loc)
		return d
	}

	agents := make([]string, 0, len(sigs))
	for a := range sigs {
		agents = append(agents, a)
	}
	slices.Sort(agents)
	var rows []agentlogdb.DailyRow
	for _, agent := range agents {
		own := slices.DeleteFunc(slices.Clone(sessions), func(s agentlogdb.AgentReportSession) bool { return s.Agent != agent })
		row := agentlogdb.DailyRow{ProjectID: projectID, Day: day, Agent: agent, Sig: sigs[agent], WrittenAt: writtenAt}
		for _, s := range own {
			if firstCallDay(by[s.SessionUUID], loc) == day {
				row.Sessions++
			}
			for _, e := range by[s.SessionUUID] {
				if e.Kind != "api_call" || bucket(e.TS) != day {
					continue
				}
				row.Calls++
				row.InputTokens += e.InputTokens
				row.CacheReadTokens += e.CacheReadTokens
				row.CacheWriteTokens += e.CacheWrite5mTokens + e.CacheWrite1hTokens
				row.OutputTokens += e.OutputTokens
				row.CostUSD += e.CostUSD
			}
		}
		if row.Calls > 0 {
			sp := r.spend(own, by, parts, listing, bucket)[day]
			if sp == nil {
				return nil, fmt.Errorf("%s: %d %s call(s) but no spend bucket", day, row.Calls, agent)
			}
			c := sp.Categories
			if sum := c.Work + c.Instructions + c.Tooling + c.Output + c.NotMeasured; math.Abs(sum-row.CostUSD) > 1e-6 {
				return nil, fmt.Errorf("%s: %s categories sum to %.9f, the calls cost %.9f", day, agent, sum, row.CostUSD)
			}
			row.CostWork, row.CostInstructions, row.CostTooling = c.Work, c.Instructions, c.Tooling
			row.CostOutput, row.CostNotMeasured = c.Output, c.NotMeasured
			row.CostWTTools, row.CostWTBrief = sp.Tags.WTTools, sp.Tags.WTBrief
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// firstCallDay is the local day of the earliest api call among events
// ("" when there is none or no ts parses).
func firstCallDay(events []agentlogdb.AgentReportEvent, loc *time.Location) string {
	var first time.Time
	for _, e := range events {
		if e.Kind != "api_call" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, e.TS); err == nil && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	if first.IsZero() {
		return ""
	}
	return first.In(loc).Format(time.DateOnly)
}
