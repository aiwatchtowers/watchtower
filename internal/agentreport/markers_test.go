package agentreport

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// putSessionsOn stores n one-call sessions of cost USD each, one an hour
// from at.
func putSessionsOn(t *testing.T, al *agentlogdb.DB, wb int64, agent, prefix string, n int, cost float64, at time.Time) {
	t.Helper()
	for i := range n {
		putHistorySession(t, al, wb, agent, fmt.Sprintf("%s-%d", prefix, i), cost, nil, at.Add(time.Duration(i)*time.Hour))
	}
}

func markersOf(h *History, kind string) []HistoryMarker {
	var out []HistoryMarker
	for _, m := range h.Markers {
		if m.Kind == kind {
			out = append(out, m)
		}
	}
	return out
}

func acceptCoach(t *testing.T, d testDBs, wb int64, title string, at time.Time) {
	t.Helper()
	id, err := d.InsertCoachProposal(db.CoachProposal{WorkbenchID: wb, Fingerprint: title, Kind: "add", Destination: "session",
		Title: title, Why: "w", Metric: "corrections", BeforeText: "a", AfterText: "a\nb"}, at.Add(-time.Hour))
	require.NoError(t, err)
	require.NoError(t, d.MarkCoachAccepted(id, "a\nb", "", "", db.CoachBaseline{}, at))
}

// Spec §5: consecutive disk snapshots that differ mark the later day; the
// before/after rows compare the median session cost 7 days each side.
func TestHistoryMarkers_ClaudeMD(t *testing.T) {
	d, wb := buildDB(t)
	snap := func(day string, lines int, rules int64) {
		require.NoError(t, d.al.SnapshotDisk(wb, day, agentlogdb.DiskSnapshot{InstructionsBytes: int64(lines) * 10, InstructionsLines: lines, RulesBytes: rules}))
	}
	snap("2026-11-01", 100, 10) // before the range: the baseline of the first marker only
	snap("2026-12-01", 140, 10)
	snap("2026-12-02", 140, 10)
	snap("2026-12-08", 125, 30)
	putSessionsOn(t, d.al, wb, "claude", "before", 5, 1, local("2026-11-26", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "pricey", 1, 50, local("2026-11-27", 9, 0)) // the median blunts it
	putSessionsOn(t, d.al, wb, "claude", "after", 5, 2, local("2026-12-03", 9, 0))
	rollUp(t, d.al, wb, historyNow)

	h := history(t, d, wb, "day", AgentAll, historyNow)
	md := markersOf(h, "claude_md")
	require.Len(t, md, 2)
	assert.Equal(t, "CLAUDE.md +40 / −0 lines", md[0].Label)
	assert.Equal(t, db.LocalDayStart(2026, 12, 1, rollupZone).Format(time.RFC3339), md[0].At)
	assert.Equal(t, HistorySide{Sessions: 6, MedianCost: 1}, md[0].Before)
	assert.Equal(t, HistorySide{Sessions: 5, MedianCost: 2}, md[0].After)
	require.NotNil(t, md[0].EffectPct)
	assert.InDelta(t, 100, *md[0].EffectPct, 1e-9)
	assert.Equal(t, "CLAUDE.md +0 / −15 lines", md[1].Label)

	rules := markersOf(h, "rules")
	require.Len(t, rules, 1)
	assert.Equal(t, "rules changed", rules[0].Label)
	assert.Equal(t, db.LocalDayStart(2026, 12, 8, rollupZone).Format(time.RFC3339), rules[0].At)

	other := history(t, d, wb, "day", "codex", historyNow)
	assert.Zero(t, markersOf(other, "claude_md")[0].Before.Sessions, "the same agent filter as the view")

	all := history(t, d, 0, "day", AgentAll, historyNow)
	assert.Empty(t, all.Markers, "a disk marker needs one workbench")
}

// A skill added or removed between consecutive main-lane listings marks the
// later session's start, once per session, the changes joined.
func TestHistoryMarkers_Skills(t *testing.T) {
	d, wb := buildDB(t)
	putHistorySession(t, d.al, wb, "claude", "s1", 1, []string{"alpha", "beta"}, local("2026-12-02", 9, 0))
	putHistorySession(t, d.al, wb, "claude", "s2", 1, nil, local("2026-12-02", 12, 0)) // no listing: not compared
	putHistorySession(t, d.al, wb, "claude", "s3", 1, []string{"beta", "alpha"}, local("2026-12-03", 9, 0))
	putHistorySession(t, d.al, wb, "claude", "s4", 1, []string{"alpha", "gamma", "delta"}, local("2026-12-04", 9, 0))
	long := strings.Repeat("x", 90)
	putHistorySession(t, d.al, wb, "claude", "s5", 1, []string{"alpha", "gamma", "delta", long}, local("2026-12-05", 9, 0))
	rollUp(t, d.al, wb, historyNow)

	sk := markersOf(history(t, d, wb, "day", AgentAll, historyNow), "skills")
	require.Len(t, sk, 2)
	assert.Equal(t, local("2026-12-04", 9, 0).Format(time.RFC3339), sk[0].At)
	assert.Equal(t, "skill delta added, skill gamma added, skill beta removed", sk[0].Label)
	assert.Equal(t, 80, len([]rune(sk[1].Label)))
	assert.True(t, strings.HasSuffix(sk[1].Label, "…"))
}

// D16, spec §5: coach decisions (accepted or rolled back) of this workbench
// and global ones mark the view; the All view shows only the global ones.
func TestHistoryMarkers_GlobalCoach(t *testing.T) {
	d, wb := buildDB(t)
	acceptCoach(t, d, wb, "Run the linter first", local("2026-12-05", 10, 0))
	acceptCoach(t, d, 0, "Keep answers short", local("2026-12-06", 10, 0))
	long := strings.Repeat("y", 100)
	acceptCoach(t, d, wb, long, local("2026-12-07", 10, 0))
	acceptCoach(t, d, wb, "Too old", local("2026-10-01", 10, 0))
	putSessionsOn(t, d.al, wb, "claude", "x", 2, 1, local("2026-12-05", 12, 0))
	rollUp(t, d.al, wb, historyNow)

	one := markersOf(history(t, d, wb, "day", AgentAll, historyNow), "coach")
	require.Len(t, one, 3, "the one before the range is left out")
	assert.Equal(t, "Run the linter first", one[0].Label)
	assert.Equal(t, "global: Keep answers short", one[1].Label)
	assert.Equal(t, local("2026-12-06", 10, 0).Format(time.RFC3339), one[1].At)
	assert.Equal(t, 80, len([]rune(one[2].Label)))

	all := history(t, d, 0, "day", AgentAll, historyNow)
	require.Len(t, all.Markers, 1)
	assert.Equal(t, "global: Keep answers short", all.Markers[0].Label)
	assert.Equal(t, 2, all.Markers[0].Before.Sessions, "the All view's sessions: every workbench")
}

// Fewer than 5 sessions on either side: effect_pct is null ("too early").
func TestHistoryMarkers_TooEarly(t *testing.T) {
	d, wb := buildDB(t)
	acceptCoach(t, d, wb, "Tuned", local("2026-12-05", 0, 0))
	putSessionsOn(t, d.al, wb, "claude", "before", 4, 1, local("2026-12-01", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "after", 9, 2, local("2026-12-06", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "outside", 3, 1, local("2026-11-27", 9, 0)) // 8 days before
	h := history(t, d, wb, "day", AgentAll, historyNow)
	require.Len(t, h.Markers, 1)
	m := h.Markers[0]
	assert.Equal(t, 4, m.Before.Sessions)
	assert.Equal(t, 9, m.After.Sessions)
	assert.Nil(t, m.EffectPct)
}

// The after side of a recent marker counts today's sessions live, up to now.
func TestHistoryMarkers_AfterIncludesToday(t *testing.T) {
	d, wb := buildDB(t)
	acceptCoach(t, d, wb, "Tuned", local("2026-12-14", 0, 0))
	putSessionsOn(t, d.al, wb, "claude", "before", 5, 4, local("2026-12-10", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "finished", 2, 1, local("2026-12-15", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "today", 3, 1, local("2026-12-16", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "future", 2, 9, local("2026-12-16", 16, 0))
	h := history(t, d, wb, "day", AgentAll, historyNow)
	require.Len(t, h.Markers, 1)
	m := h.Markers[0]
	assert.Equal(t, HistorySide{Sessions: 5, MedianCost: 1}, m.After)
	require.NotNil(t, m.EffectPct)
	assert.InDelta(t, -75, *m.EffectPct, 1e-9)
}

// Review round 1: after a gap in sessions longer than the before window,
// the baseline is the last listed session before it, so the change is
// still marked.
func TestHistoryMarkers_SkillsAfterGap(t *testing.T) {
	d, wb := buildDB(t)
	putHistorySession(t, d.al, wb, "claude", "old", 1, []string{"alpha"}, local("2026-11-05", 9, 0)) // before from−7d
	putHistorySession(t, d.al, wb, "claude", "older", 1, []string{"zeta"}, local("2026-10-20", 9, 0))
	putHistorySession(t, d.al, wb, "claude", "latest-old", 1, []string{"omega"}, local("2026-11-06", 9, 0))  // the latest before: the baseline
	putHistorySession(t, d.al, wb, "claude", "new", 1, []string{"alpha", "beta"}, local("2026-11-25", 9, 0)) // 20 days later
	sk := markersOf(history(t, d, wb, "day", AgentAll, historyNow), "skills")
	require.Len(t, sk, 1)
	assert.Equal(t, local("2026-11-25", 9, 0).Format(time.RFC3339), sk[0].At)
	assert.Equal(t, "skill alpha added, skill beta added, skill omega removed", sk[0].Label, "the latest listed session before is the baseline")
}

// A rolled-back decision is told apart from an accepted one: "rolled back: "
// after "global: ", the title still cut to 80 characters.
func TestHistoryMarkers_RolledBackCoach(t *testing.T) {
	d, wb := buildDB(t)
	rollBack := func(workbench int64, title string, at time.Time) {
		t.Helper()
		acceptCoach(t, d, workbench, title, at.Add(-time.Hour))
		decided, err := d.CoachDecisions(workbench)
		require.NoError(t, err)
		for _, c := range decided {
			if c.Title == title {
				require.NoError(t, d.MarkCoachRolledBack(c.ID, "", at))
			}
		}
	}
	rollBack(wb, "Run the linter first", local("2026-12-05", 10, 0))
	rollBack(0, "Keep answers short", local("2026-12-06", 10, 0))
	long := strings.Repeat("z", 100)
	rollBack(wb, long, local("2026-12-07", 10, 0))
	acceptCoach(t, d, wb, "Still accepted", local("2026-12-08", 10, 0))

	coach := markersOf(history(t, d, wb, "day", AgentAll, historyNow), "coach")
	require.Len(t, coach, 4)
	assert.Equal(t, "rolled back: Run the linter first", coach[0].Label)
	assert.Equal(t, local("2026-12-05", 10, 0).Format(time.RFC3339), coach[0].At, "at the rollback")
	assert.Equal(t, "global: rolled back: Keep answers short", coach[1].Label)
	assert.Equal(t, "rolled back: "+cutLabel(long), coach[2].Label)
	assert.Equal(t, 80, len([]rune(strings.TrimPrefix(coach[2].Label, "rolled back: "))))
	assert.Equal(t, "Still accepted", coach[3].Label)
}
