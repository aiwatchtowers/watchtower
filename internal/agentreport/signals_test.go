package agentreport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// countOf is CountSignals over every session of the input.
func countOf(in HintInput) SignalCounts { return CountSignals(in, hintSessions(in)) }

func TestCountSignals_RepeatRuns(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	for i := range 3 {
		s.add("s1", time.Duration(i+1)*5*mn, tl("Bash", "go test", 3*mn, "ok"))
	}
	s.add("s1", 40*mn, tl("Bash", "go test", 3*mn, "ok")) // outside the window: the session's scope, one run
	in := eventsInput(s)
	in.Targets = []db.AgentReportTarget{target(7, nil, sc("in_progress", 2*mn), sc("done", 29*mn))}
	assert.Equal(t, 2, countOf(in).RepeatRuns)
	require.Len(t, hintsOf(Hints(in), "H1"), 1)

	// no H1 thresholds: two short runs in one task are one repeat
	short := evset{}
	short.add("s1", 0, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	short.add("s1", 5*mn, tl("Bash", "go test", 10*sec, "ok"))
	short.add("s1", 10*mn, tl("Bash", "go test", 10*sec, "ok"))
	in = eventsInput(short)
	in.Targets = []db.AgentReportTarget{target(7, nil, sc("in_progress", 2*mn), sc("done", 29*mn))}
	assert.Empty(t, hintsOf(Hints(in), "H1"))
	assert.Equal(t, 1, countOf(in).RepeatRuns)
}

func TestCountSignals_FailStreaks(t *testing.T) {
	s := evset{}
	for i := range 3 {
		s.add("s1", time.Duration(i)*mn, tl("Bash", "go test", sec, "error"))
	}
	s.add("s1", 3*mn, tl("Bash", "go test", sec, "ok"))
	assert.Equal(t, 3, countOf(eventsInput(s)).FailStreaks)

	two := evset{}
	two.add("s1", 0, tl("Bash", "go test", sec, "error"))
	two.add("s1", mn, tl("Bash", "go test", sec, "error"))
	two.add("s1", 2*mn, tl("Bash", "go test", sec, "ok"))
	assert.Equal(t, 0, countOf(eventsInput(two)).FailStreaks)
}

func TestCountSignals_SerialSubagents(t *testing.T) {
	s := evset{}
	for i, span := range [][2]time.Duration{{0, 2 * mn}, {3 * mn, 6 * mn}, {7 * mn, 8 * mn}} {
		id := string(rune('a' + i))
		s.add("s1", span[0], apiEv(id, "claude-opus-5-5", 0, 0, 0, 0, 0))
		s.add("s1", span[1], apiEv(id, "claude-opus-5-5", 0, 0, 0, 0, 0))
	}
	in := eventsInput(s)
	in.Sessions = map[string]SessionView{"s1": {UUID: "s1", Subagents: Subagents{Foreground: 3, AvgParallel: 1}}}
	require.Len(t, hintsOf(Hints(in), "H3"), 1) // H3's fixture: b and c each start after the one before ended
	assert.Equal(t, 2, countOf(in).SerialSubagents)

	// a subagent running alongside an earlier one is not back to back; one
	// starting after both ended is
	par := evset{}
	for i, span := range [][2]time.Duration{{0, 4 * mn}, {mn, 3 * mn}, {5 * mn, 6 * mn}} {
		id := string(rune('a' + i))
		par.add("s1", span[0], apiEv(id, "claude-opus-5-5", 0, 0, 0, 0, 0))
		par.add("s1", span[1], apiEv(id, "claude-opus-5-5", 0, 0, 0, 0, 0))
	}
	assert.Equal(t, 1, countOf(eventsInput(par)).SerialSubagents)
}

func TestCountSignals_Compactions(t *testing.T) {
	s := evset{}
	s.add("s1", 0, agentlogdb.AgentReportEvent{Kind: "compaction"})
	s.add("s1", mn, agentlogdb.AgentReportEvent{Kind: "compaction"})
	s.add("s2", 0, agentlogdb.AgentReportEvent{Kind: "compaction"})
	c := countOf(eventsInput(s))
	assert.Equal(t, 3, c.Compactions)
	assert.Equal(t, 2, c.Sessions)
}

// TestCountSignals_Window: only the occurrences in [Since, Now) are counted,
// but what they are is resolved from the whole session: a read or a run
// after the cut repeats one before it. Every occurrence is counted in
// exactly one window.
func TestCountSignals_Window(t *testing.T) {
	s := evset{}
	add := func(at time.Duration) {
		s.add("s1", at, tl("Read", "a.go", sec, "ok"))
		s.add("s1", at+sec, tl("Read", "a.go", sec, "ok"))
		s.add("s1", at+2*sec, agentlogdb.AgentReportEvent{Kind: "compaction"})
		s.add("s1", at+3*sec, interrupt())
		s.add("s1", at+4*sec, denied("Bash", "git push", DenialAutoBlocked, sec))
		for i := range 3 {
			s.add("s1", at+time.Duration(5+i)*sec, tl("Bash", "go test", sec, "error"))
		}
		s.add("s1", at+8*sec, tl("Bash", "go test", sec, "ok"))
	}
	add(0)
	add(time.Hour)
	in := troubleInput(s)
	whole := countOf(in)
	cut := t0.Add(30 * mn)
	before, after := in, in
	before.Since, before.Now = t0, cut
	after.Since, after.Now = cut, t0.Add(2*time.Hour)
	b, a := countOf(before), countOf(after)
	one := func(reads, runs int) SignalCounts {
		return SignalCounts{Sessions: 1, FactsSessions: 1, CompactionSessions: 1, DenialSessions: 1, RepeatReads: reads, RepeatRuns: runs, Compactions: 1, Interrupts: 1,
			Denied: 1, FailStreaks: 3, DeniedByVerb: map[string]int{"git": 1}, DeniedByTool: map[string]int{"Bash": 1}}
	}
	assert.Equal(t, one(1, 3), b)
	assert.Equal(t, one(2, 4), a, "the reads and runs after the cut repeat the ones before it")
	var sum SignalCounts
	sum.Add(b)
	sum.Add(a)
	// the session is in both windows' denominators; every count adds up
	assert.Equal(t, 2, sum.Sessions)
	assert.Equal(t, 2, sum.FactsSessions)
	assert.Equal(t, 2, sum.CompactionSessions)
	assert.Equal(t, 2, sum.DenialSessions)
	sum.Sessions, sum.FactsSessions = whole.Sessions, whole.FactsSessions
	sum.CompactionSessions, sum.DenialSessions = whole.CompactionSessions, whole.DenialSessions
	assert.Equal(t, whole, sum)
	assert.Equal(t, 7, whole.RepeatRuns)

	// nothing in the window: no session, no count
	empty := in
	empty.Since, empty.Now = t0.Add(10*mn), t0.Add(20*mn)
	assert.Equal(t, SignalCounts{DeniedByVerb: map[string]int{}, DeniedByTool: map[string]int{}}, countOf(empty))
}

// TestCountSignals_RunsLinkedBeforeTheWindow: a task linked before the window
// keeps its runs of two sessions in one scope, so the second is a repeat.
func TestCountSignals_RunsLinkedBeforeTheWindow(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	s.add("s2", 0, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	s.add("s1", 40*mn, tl("Bash", "go test", sec, "ok"))
	s.add("s2", 50*mn, tl("Bash", "go test", sec, "ok"))
	in := eventsInput(s)
	in.Targets = []db.AgentReportTarget{target(7, nil, sc("in_progress", mn))}
	in.Since = t0.Add(30 * mn)
	c := countOf(in)
	assert.Equal(t, 1, c.RepeatRuns)
	assert.Equal(t, 2, c.Sessions)
}

// TestCountSignals_SerialSpawnedBeforeTheWindow: a background subagent
// spawned before the window stays background when only its end is inside.
func TestCountSignals_SerialSpawnedBeforeTheWindow(t *testing.T) {
	s := evset{}
	s.add("s1", 0, apiEv("a", "claude-opus-5-5", 0, 0, 0, 0, 0))
	s.add("s1", mn, apiEv("a", "claude-opus-5-5", 0, 0, 0, 0, 0)) // a foreground one, done before b
	spawn := tl("Agent", "general-purpose", sec, "ok")
	spawn.SpawnedAgentID, spawn.Background = "b", true
	s.add("s1", 2*mn, spawn)
	s.add("s1", 3*mn, apiEv("b", "claude-opus-5-5", 0, 0, 0, 0, 0))
	s.add("s1", 40*mn, apiEv("b", "claude-opus-5-5", 0, 0, 0, 0, 0))
	in := eventsInput(s)
	in.Since = t0.Add(30 * mn)
	assert.Equal(t, 0, countOf(in).SerialSubagents)
	in.Since = time.Time{}
	assert.Equal(t, 0, countOf(in).SerialSubagents)
}

// TestCountSignals_SerialEqualStarts: subagents starting together ran
// alongside, whatever their ids' order.
func TestCountSignals_SerialEqualStarts(t *testing.T) {
	for _, ids := range [][3]string{{"a", "b", "c"}, {"c", "b", "a"}} {
		s := evset{}
		s.add("s1", 0, apiEv(ids[0], "claude-opus-5-5", 0, 0, 0, 0, 0))
		s.add("s1", mn, apiEv(ids[0], "claude-opus-5-5", 0, 0, 0, 0, 0))
		// two start together after the first ended: neither is serial
		s.add("s1", 2*mn, apiEv(ids[1], "claude-opus-5-5", 0, 0, 0, 0, 0))
		s.add("s1", 2*mn, apiEv(ids[2], "claude-opus-5-5", 0, 0, 0, 0, 0))
		s.add("s1", 3*mn, apiEv(ids[1], "claude-opus-5-5", 0, 0, 0, 0, 0))
		s.add("s1", 4*mn, apiEv(ids[2], "claude-opus-5-5", 0, 0, 0, 0, 0))
		assert.Equal(t, 0, countOf(eventsInput(s)).SerialSubagents, "%v", ids)
	}
}

// TestCountSignals_FactsDenominator: denied and interrupts are rates over the
// sessions with the v2 facts only.
func TestCountSignals_FactsDenominator(t *testing.T) {
	s := evset{}
	s.add("new", 0, denied("Bash", "git push", DenialAutoBlocked, sec))
	s.add("new", mn, denied("Bash", "git push", DenialAutoBlocked, sec))
	s.add("pre", 0, denied("Bash", "git push", DenialAutoBlocked, sec)) // read without the v2 facts
	in := eventsInput(s)
	in.Trouble = Trouble([]agentlogdb.AgentReportSession{{SessionUUID: "new", Facts: true}, {SessionUUID: "pre"}}, s, nil, in.Now)
	c := countOf(in)
	assert.Equal(t, 2, c.Sessions)
	assert.Equal(t, 1, c.FactsSessions)
	assert.Equal(t, 2, c.Denied)
	assert.Equal(t, 1, c.Per(SignalDenied))
	assert.Equal(t, 1, c.Per(SignalInterrupts))
	assert.Equal(t, 2, c.Per(SignalRepeatRuns))
}

func TestCountSignals_RepeatReads(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("Read", "a.go", sec, "ok"))
	s.add("s1", mn, tl("Read", "a.go", sec, "ok"))
	assert.Equal(t, 1, countOf(eventsInput(s)).RepeatReads)

	// an undated read starts no run: the dated one after it is no repeat
	undated := evset{}
	undated.add("s1", 0, tl("Read", "a.go", sec, "ok"))
	undated["s1"][0].TS = "not a time"
	undated.add("s1", mn, tl("Read", "a.go", sec, "ok"))
	in := eventsInput(undated)
	in.Since = t0
	assert.Equal(t, 0, countOf(in).RepeatReads)

	edited := evset{}
	edited.add("s1", 0, tl("Read", "a.go", sec, "ok"))
	edited.add("s1", mn, tl("Edit", "a.go", sec, "ok"))
	edited.add("s1", 2*mn, tl("Read", "a.go", sec, "ok"))
	assert.Equal(t, 0, countOf(eventsInput(edited)).RepeatReads)
}

func TestCountSignals_DeniedByVerbAndTool(t *testing.T) {
	s := evset{}
	s.add("s1", 0, denied("Bash", "git push", DenialAutoBlocked, sec))
	s.add("s1", mn, denied("Bash", "git push", DenialRule, sec))
	s.add("s2", 0, denied("WebFetch", "example.com", DenialAutoBlocked, sec))
	s.add("s2", mn, denied("Bash", "rm", DenialRejected, sec))               // a rejection, not a denial
	s.add("s2", 2*mn, denied("Bash", "curl x", "automode-unavailable", sec)) // every denial kind counts, not only T2's
	c := countOf(troubleInput(s))
	assert.Equal(t, 4, c.Denied)
	assert.Equal(t, 2, c.DeniedByVerb["git"])
	assert.Equal(t, 1, c.DeniedByVerb["curl"])
	assert.Equal(t, 3, c.DeniedByTool["Bash"])
	assert.Equal(t, 1, c.DeniedByTool["WebFetch"])
	assert.Equal(t, 0, c.DeniedByVerb["Bash"])
	assert.Equal(t, 0, c.DeniedByVerb["WebFetch"])
	assert.Equal(t, 0, c.DeniedByTool["git"])
}

func TestCountSignals_Interrupts(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("Bash", "go test", sec, "ok"))
	s.add("s1", mn, interrupt())
	s.add("s1", 2*mn, interrupt())
	s.add("s2", 0, denied("Bash", "rm", DenialRejected, sec))
	in := troubleInput(s)
	require.Equal(t, 2, in.Trouble.Interrupts)
	require.Equal(t, 1, in.Trouble.Rejections)
	assert.Equal(t, in.Trouble.Interrupts+in.Trouble.Rejections, countOf(in).Interrupts)
}

func TestSignalCounts_Add(t *testing.T) {
	var c SignalCounts
	c.Add(SignalCounts{Sessions: 2, FactsSessions: 1, RepeatRuns: 1, Denied: 2, DeniedByVerb: map[string]int{"git": 2}, DeniedByTool: map[string]int{"Bash": 2}})
	c.Add(SignalCounts{Sessions: 1, RepeatRuns: 2, FailStreaks: 3, SerialSubagents: 4, Compactions: 5, RepeatReads: 6, Interrupts: 7,
		Denied: 1, DeniedByVerb: map[string]int{"git": 1}, DeniedByTool: map[string]int{"WebFetch": 1}})
	assert.Equal(t, SignalCounts{Sessions: 3, FactsSessions: 1, RepeatRuns: 3, FailStreaks: 3, SerialSubagents: 4, Compactions: 5, RepeatReads: 6, Interrupts: 7,
		Denied: 3, DeniedByVerb: map[string]int{"git": 3}, DeniedByTool: map[string]int{"Bash": 2, "WebFetch": 1}}, c)
}

func TestValidSignal(t *testing.T) {
	assert.True(t, ValidSignal("denied", "git"))
	assert.True(t, ValidSignal("denied", ""))
	assert.True(t, ValidSignal("denied", "mcp__x.y:z/w-1"))
	assert.True(t, ValidSignal("denied", strings.Repeat("a", 64)))
	assert.True(t, ValidSignal("none", ""))
	assert.True(t, ValidSignal("spec_findings", ""))
	assert.False(t, ValidSignal("repeat_runs", "x"))
	assert.False(t, ValidSignal("denied", strings.Repeat("a", 65)))
	assert.False(t, ValidSignal("denied", "a b"))
	assert.False(t, ValidSignal("nope", ""))
	assert.False(t, ValidSignal("", ""))
}

func TestHints_ValueOnMappedHints(t *testing.T) {
	in, s := allRulesInput()
	hs := Hints(in)
	require.NotEmpty(t, hs)
	// H6 fires on s2's cache cost and s1's compacted view, but no compaction
	// event is in the window: its signal counted nothing, so it carries none
	h6 := hintsOf(hs, "H6")
	require.Len(t, h6, 1)
	assert.Empty(t, h6[0].Signal)
	assert.Zero(t, h6[0].Value)

	for i := range 3 {
		s.add("s1", time.Duration(33+i)*mn, agentlogdb.AgentReportEvent{Kind: "compaction"})
	}
	hs = Hints(in)
	for _, h := range hs {
		if sig, ok := HintSignal[h.ID]; ok {
			assert.Equal(t, sig, h.Signal, h.ID)
			assert.Positive(t, h.Value, h.ID)
		} else {
			assert.Empty(t, h.Signal, h.ID)
			assert.Zero(t, h.Value, h.ID)
		}
	}
	assert.InDelta(t, 3.0/2, hintsOf(hs, "H6")[0].Value, 1e-9)
	h1 := hintsOf(hs, "H1")
	require.Len(t, h1, 1)
	assert.InDelta(t, 3.0/2, h1[0].Value, 1e-9) // 4 runs in one task over 2 sessions
	h4 := hintsOf(hs, "H4")
	require.Len(t, h4, 1)
	assert.InDelta(t, 30.0/60, h4[0].Value, 1e-9) // the owner share of active time, not a rate
}

// allSignals is every signal id, in catalogue order.
var allSignals = []string{SignalRepeatRuns, SignalFailStreaks, SignalSerialSubagents, SignalOwnerWait, SignalCompactions,
	SignalRepeatReads, SignalDenied, SignalInterrupts, SignalSpecFindings, SignalNone}

type signalLabel struct {
	ID    string `json:"id"`
	Arg   string `json:"arg"`
	Label string `json:"label"`
}

// TestSignalLabels_Golden pins the labels the Desktop shows (Task 6 tests its
// table against the file). Run with -update to rewrite it.
func TestSignalLabels_Golden(t *testing.T) {
	var rows []signalLabel
	for _, id := range allSignals {
		rows = append(rows, signalLabel{ID: id, Label: SignalLabel(id, "")})
		if id == SignalDenied {
			rows = append(rows, signalLabel{ID: id, Arg: "git", Label: SignalLabel(id, "git")})
		}
	}
	for _, r := range rows {
		assert.NotEmpty(t, r.Label, r.ID)
	}
	got, err := json.MarshalIndent(rows, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	path := filepath.Join("testdata", "signal_labels.json")
	if *updateFixtures {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, got, 0o600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing golden — run with -update to create it")
	assert.Equal(t, string(want), string(got), "%s is stale — run with -update", path)
}

// TestHints_ValueFromGivenSignals: Hints takes the counts it is given (one
// count per overview) instead of counting again.
func TestHints_ValueFromGivenSignals(t *testing.T) {
	in, _ := allRulesInput()
	in.Signals = &SignalCounts{Sessions: 5, RepeatRuns: 10}
	hs := Hints(in)
	assert.InDelta(t, 2.0, hintsOf(hs, "H1")[0].Value, 1e-9)
	assert.Empty(t, hintsOf(hs, "H5")[0].Signal, "a signal the given counts have at zero")
}

// TestBuildOverview_SignalsOnFixture: the overview counts its signals once,
// over the window's non-old-format sessions, and H1's Value is that count
// per session (what coach.OfSignal reads).
func TestBuildOverview_SignalsOnFixture(t *testing.T) {
	d, wb := seedFixtureDB(t)
	ov, err := BuildOverview(d.DB, d.al, wb, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), English, AgentAll)
	require.NoError(t, err)
	require.Equal(t, 1, ov.OldFormatSessions)
	assert.Equal(t, 2, ov.Totals.Sessions)
	assert.Equal(t, 1, ov.Signals.Sessions, "the old-format session is not in the denominator")
	h1 := hintsOf(ov.Hints, "H1")
	require.Len(t, h1, 1)
	assert.Equal(t, SignalRepeatRuns, h1[0].Signal)
	assert.InDelta(t, float64(ov.Signals.Count(SignalRepeatRuns, ""))/float64(ov.Signals.Sessions), h1[0].Value, 1e-9)
	assert.InDelta(t, 2.0, h1[0].Value, 1e-9)
}

// The compaction and denied rates are over the sessions of the agents whose
// import stores the event; every other rate is over all of them.
func TestCountSignals_MeasuredAgentsOnly(t *testing.T) {
	s := evset{}
	for _, sid := range []string{"cl", "cx", "co", "oc", "new"} {
		s.add(sid, 0, tl("Read", "a.go", sec, "ok"))
	}
	s.add("cl", mn, agentlogdb.AgentReportEvent{Kind: "compaction"})
	s.add("cl", 2*mn, denied("Bash", "go test", DenialRule, sec))
	s.add("co", 2*mn, denied("Bash", "go test", DenialRule, sec))
	s.add("co", 3*mn, denied("Bash", "git push", DenialRule, sec))
	in := withAgents(eventsInput(s), map[string]string{"cl": agentlog.AgentClaude, "cx": agentlog.AgentCodex,
		"co": copilot, "oc": openCode, "new": unknown})
	c := countOf(in)
	assert.Equal(t, 5, c.Per(SignalRepeatRuns))
	assert.Equal(t, 5, c.Per(SignalInterrupts))
	assert.Equal(t, 1, c.Per(SignalCompactions), "Claude Code's session")
	assert.Equal(t, 1, c.Count(SignalCompactions, ""))
	assert.Equal(t, 2, c.Per(SignalDenied), "Claude Code's and Copilot's")
	assert.Equal(t, 3, c.Count(SignalDenied, ""))
	assert.Equal(t, 2, c.Count(SignalDenied, "go"))
}

// With no session that can measure the event the hint has no value at all: 0
// would read as "none happened".
func TestSignals_NoMeasurableSession(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("Read", "a.go", sec, "ok"))
	s.add("s1", mn, agentlogdb.AgentReportEvent{Kind: "compaction"}) // stored for an agent that does not claim it
	for _, agent := range []string{agentlog.AgentCodex, openCode, copilot, unknown} {
		in := withAgents(eventsInput(s), map[string]string{"s1": agent})
		in.Sessions = map[string]SessionView{"s1": {UUID: "s1", CostUSD: 10, Compactions: 2}}
		c := countOf(in)
		assert.Equal(t, 0, c.Per(SignalCompactions), agent)
		assert.Equal(t, 0, c.Count(SignalCompactions, ""), agent)
		hs := hintsOf(Hints(in), "H6")
		require.Len(t, hs, 1, agent)
		assert.Empty(t, hs[0].Signal, agent)
		js, err := json.Marshal(hs[0])
		require.NoError(t, err)
		assert.NotContains(t, string(js), `"value"`, agent)
	}
}
