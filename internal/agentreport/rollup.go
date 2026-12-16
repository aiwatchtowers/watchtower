package agentreport

import (
	"context"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// RollupDaysPerPass bounds the days one RollupDaily pass recomputes, so the
// first pass after the upgrade backfills months of events over a few sync
// cycles instead of in one long pass.
const RollupDaysPerPass = 14

// RollupResult is what one RollupDaily pass did. Pending: differing days
// remain (the day cap, the budget or ctx stopped the pass, or a write
// failed), so the caller runs it again next cycle.
type RollupResult struct {
	DaysWritten int
	Pending     bool
}

// roller is one RollupDaily pass; upsert and clock are seams for tests.
type roller struct {
	al     *agentlogdb.DB
	upsert func([]agentlogdb.DailyRow) error
	clock  func() time.Time
}

// RollupDaily writes the workbench's finished local days (in loc, before
// now's day) into agent_log_daily (spec §4). The signature (calls, cost) of
// every finished day and agent is read from the events and compared with
// the stored rows'; the differing days (no row, a late scan, a reprice, a
// reparse) are recomputed oldest first, at most RollupDaysPerPass, until
// budget (0 = unbounded) or ctx runs out. Each day is computed outside any
// write transaction — the sessions with an event that day, their whole
// events and the spend walk, keeping only that day's bucket — and then
// written in one short transaction, so a pass that stops anywhere leaves
// only complete days. Today is never written. Last, today's disk sizes of
// folder are snapshotted ("" = none); the first snapshot of a day wins.
func RollupDaily(ctx context.Context, al *agentlogdb.DB, projectID int64, folder string, now time.Time,
	loc *time.Location, budget time.Duration) (RollupResult, error) {
	r := roller{al: al, upsert: al.UpsertDaily, clock: time.Now}
	return r.run(ctx, projectID, folder, now, loc, budget)
}

func (r roller) run(ctx context.Context, projectID int64, folder string, now time.Time,
	loc *time.Location, budget time.Duration) (RollupResult, error) {
	var res RollupResult
	start := r.clock()
	today := now.In(loc).Format(time.DateOnly)
	sigs, err := r.al.DaySignatures(projectID, loc, today)
	if err != nil {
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
		if i == RollupDaysPerPass || ctx.Err() != nil || (i > 0 && budget > 0 && r.clock().Sub(start) >= budget) {
			res.Pending = true
			break
		}
		rows, err := r.dayRows(projectID, day, byDay[day], loc, writtenAt)
		if err == nil {
			err = r.upsert(rows)
		}
		if err != nil {
			res.Pending = true
			return res, fmt.Errorf("daily rollup of workbench %d, %s: %w", projectID, day, err)
		}
		res.DaysWritten++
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
// signatures, stored with the rows). The walk loads every session with an
// event that day and all of its events, so a session that started earlier
// keeps its context; only the day's calls are counted. A session counts on
// the day it started.
func (r roller) dayRows(projectID int64, day string, sigs map[string]agentlogdb.Signature,
	loc *time.Location, writtenAt string) ([]agentlogdb.DailyRow, error) {
	t, err := time.Parse(time.DateOnly, day) // the date only: a local midnight may not exist
	if err != nil {
		return nil, err
	}
	y, m, d := t.Date()
	from := db.LocalDayStart(y, m, d, loc).UTC().Format(tsLayout)
	to := db.LocalDayStart(y, m, d+1, loc).UTC().Format(tsLayout)
	sessions, err := r.al.AgentDaySessions(projectID, from, to)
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
	events, err := r.al.AgentReportEvents(uuids)
	if err != nil {
		return nil, err
	}
	var parts []agentlogdb.AgentContextPart
	var listing []agentlogdb.AgentSkillListed
	if len(facts) > 0 {
		if parts, err = r.al.AgentReportContextParts(facts); err != nil {
			return nil, err
		}
		if listing, err = r.al.AgentReportSkillListing(facts); err != nil {
			return nil, err
		}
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
		row := agentlogdb.DailyRow{ProjectID: projectID, Day: day, Agent: agent,
			SigCalls: sigs[agent].Calls, SigCost: sigs[agent].Cost, WrittenAt: writtenAt}
		for _, s := range own {
			if bucket(s.StartedAt) == day {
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
		if row.Calls == 0 { // the events left between the signature read and this one
			continue
		}
		if sp := Spend(own, by, parts, listing, bucket)[day]; sp != nil {
			row.CostWork, row.CostInstructions, row.CostTooling = sp.Categories.Work, sp.Categories.Instructions, sp.Categories.Tooling
			row.CostOutput, row.CostNotMeasured = sp.Categories.Output, sp.Categories.NotMeasured
			row.CostWTTools, row.CostWTBrief = sp.Tags.WTTools, sp.Tags.WTBrief
		}
		rows = append(rows, row)
	}
	return rows, nil
}
