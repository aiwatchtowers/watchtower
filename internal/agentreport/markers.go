package agentreport

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

const (
	// markerMinSessions is the fewest sessions each side of a marker needs
	// for an effect; below it the row is "too early to tell".
	markerMinSessions = 5
	// markerLabelRunes caps a skills or coach label.
	markerLabelRunes = 80
	// markerSideDays is how far each side of a marker reaches (D13).
	markerSideDays = 7
	// skillBaselineDays bounds the look back for the skill markers' baseline
	// before the sessions the view loads.
	skillBaselineDays = 180
)

// buildMarkers lists the tuning markers in [from, now], oldest first, each
// with the median session cost 7 days before and after it (the after side
// stops at now, so it counts today's sessions live). One workbench has its
// disk snapshot, skill listing and coach markers (global coach decisions
// included); the All view (workbenchID 0) has only the global coach ones,
// measured over projects.
func buildMarkers(ctx context.Context, main *db.DB, al *agentlogdb.DB, workbenchID int64, projects []int64, agent string,
	from, now time.Time, loc *time.Location) ([]HistoryMarker, error) {
	decisions, err := main.CoachDecisions(workbenchID)
	if err != nil {
		return nil, err
	}
	if workbenchID == 0 && !slices.ContainsFunc(decisions, func(c db.CoachDecision) bool {
		return !c.DecidedAt.Before(from) && !c.DecidedAt.After(now)
	}) {
		return []HistoryMarker{}, nil // the All view has global coach markers only: none, nothing to measure
	}
	agentArg := agent
	if agent == AgentAll {
		agentArg = ""
	}
	since := from.In(loc).AddDate(0, 0, -markerSideDays)
	sessions, err := al.SessionStarts(ctx, projects, agentArg, since, now)
	if err != nil {
		return nil, err
	}
	type timed struct {
		at time.Time
		m  HistoryMarker
	}
	var found []timed
	add := func(at time.Time, kind, label string) {
		if at.Before(from) || at.After(now) {
			return
		}
		at = at.In(loc) // calendar days of the owner's zone, across a DST change too
		found = append(found, timed{at, HistoryMarker{At: at.In(loc).Format(time.RFC3339), Kind: kind, Label: label}})
		m := &found[len(found)-1].m
		m.Before, m.After = sideOf(sessions, at.AddDate(0, 0, -markerSideDays), at),
			sideOf(sessions, at, minTime(at.AddDate(0, 0, markerSideDays), now.Add(time.Nanosecond)))
		if m.Before.Sessions >= markerMinSessions && m.After.Sessions >= markerMinSessions && m.Before.MedianCost > 0 {
			e := (m.After.MedianCost - m.Before.MedianCost) / m.Before.MedianCost * 100
			m.EffectPct = &e
		}
	}

	if workbenchID != 0 {
		snaps, err := al.DiskSnapshots(workbenchID)
		if err != nil {
			return nil, err
		}
		for i := 1; i < len(snaps); i++ {
			prev, cur := snaps[i-1], snaps[i]
			day, err := time.Parse(time.DateOnly, cur.Day)
			if err != nil {
				continue
			}
			at := db.LocalDayStart(day.Year(), day.Month(), day.Day(), loc)
			if cur.InstructionsLines != prev.InstructionsLines || cur.InstructionsBytes != prev.InstructionsBytes {
				delta := cur.InstructionsLines - prev.InstructionsLines
				add(at, "claude_md", fmt.Sprintf("CLAUDE.md +%d / −%d lines", max(delta, 0), max(-delta, 0)))
			}
			if cur.RulesBytes != prev.RulesBytes {
				add(at, "rules", "rules changed")
			}
		}
		baseline, err := al.LastListedSessionBefore(ctx, workbenchID, agentArg, since.AddDate(0, 0, -skillBaselineDays), since)
		if err != nil {
			return nil, err
		}
		if err := skillMarkers(ctx, al, baseline, sessions, add); err != nil {
			return nil, err
		}
	}

	for _, c := range decisions {
		label := cutLabel(c.Title)
		if c.Status == "rolled_back" {
			label = "rolled back: " + label
		}
		if c.WorkbenchID == 0 {
			label = "global: " + label
		}
		add(c.DecidedAt, "coach", label)
	}

	sort.SliceStable(found, func(i, j int) bool { return found[i].at.Before(found[j].at) })
	out := make([]HistoryMarker, len(found))
	for i, f := range found {
		out[i] = f.m
	}
	return out, nil
}

// skillMarkers marks each session whose listed skill set differs from the
// previous listed session's (by first call; a session with no listing is
// not compared). baseline ("" = none) is the last listed session before
// sessions; without one the first listed session is the baseline.
func skillMarkers(ctx context.Context, al *agentlogdb.DB, baseline string, sessions []agentlogdb.SessionStart,
	add func(time.Time, string, string)) error {
	if len(sessions) == 0 {
		return nil
	}
	uuids := make([]string, 0, len(sessions)+1)
	for _, s := range sessions {
		uuids = append(uuids, s.SessionUUID)
	}
	if baseline != "" {
		uuids = append(uuids, baseline)
	}
	listing, err := al.AgentReportSkillListingContext(ctx, uuids)
	if err != nil {
		return err
	}
	sets := map[string]map[string]bool{}
	for _, l := range listing {
		if sets[l.SessionUUID] == nil {
			sets[l.SessionUUID] = map[string]bool{}
		}
		sets[l.SessionUUID][l.Skill] = true
	}
	prev := sets[baseline]
	for _, s := range sessions {
		cur := sets[s.SessionUUID]
		if cur == nil {
			continue
		}
		if prev != nil {
			var added, removed []string
			for k := range cur {
				if !prev[k] {
					added = append(added, "skill "+k+" added")
				}
			}
			for k := range prev {
				if !cur[k] {
					removed = append(removed, "skill "+k+" removed")
				}
			}
			slices.Sort(added)
			slices.Sort(removed)
			if changes := append(added, removed...); len(changes) > 0 {
				add(s.FirstCall, "skills", cutLabel(strings.Join(changes, ", ")))
			}
		}
		prev = cur
	}
	return nil
}

// sideOf is the sessions whose first call is in [from, to) and their
// median cost.
func sideOf(sessions []agentlogdb.SessionStart, from, to time.Time) HistorySide {
	var costs []float64
	for _, s := range sessions {
		if !s.FirstCall.Before(from) && s.FirstCall.Before(to) {
			costs = append(costs, s.CostUSD)
		}
	}
	return HistorySide{Sessions: len(costs), MedianCost: medianCost(costs)}
}

func medianCost(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	if len(v)%2 == 1 {
		return v[len(v)/2]
	}
	return (v[len(v)/2-1] + v[len(v)/2]) / 2
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// cutLabel cuts s to markerLabelRunes characters, the last one an ellipsis.
func cutLabel(s string) string {
	r := []rune(s)
	if len(r) <= markerLabelRunes {
		return s
	}
	return string(r[:markerLabelRunes-1]) + "…"
}
