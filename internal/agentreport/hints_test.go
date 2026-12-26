package agentreport

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// evset builds the events of several sessions.
type evset map[string][]agentlogdb.AgentReportEvent

func (s evset) add(sid string, at time.Duration, e agentlogdb.AgentReportEvent) {
	e.SessionUUID = sid
	e.TS = t0.Add(at).Format(tsLayout)
	e.SrcPath = "/tmp/x/" + sid + ".jsonl"
	e.SrcOffset = int64(len(s[sid]))
	s[sid] = append(s[sid], e)
}

// tl is a tool call; dur < 0 leaves it pending.
func tl(name, target string, dur time.Duration, outcome string) agentlogdb.AgentReportEvent {
	e := agentlogdb.AgentReportEvent{Kind: "tool", Name: name, Target: target, Outcome: outcome}
	if dur >= 0 {
		v := dur.Milliseconds()
		e.DurationMS = &v
	}
	return e
}

func hintsOf(hs []Hint, id string) []Hint {
	var out []Hint
	for _, h := range hs {
		if h.ID == id {
			out = append(out, h)
		}
	}
	return out
}

func evidence(h Hint, kind string) []string {
	var out []string
	for _, e := range h.Evidence {
		if e.Kind == kind {
			out = append(out, e.Ref)
		}
	}
	return out
}

func eventsInput(s evset) HintInput {
	return HintInput{Events: s, Now: t0.Add(2 * time.Hour)}
}

func TestHintH1_RepeatedHeavyCommand(t *testing.T) {
	s := evset{}
	// s1 is linked to no target: three 2-minute go test runs fire
	for i := range 3 {
		s.add("s1", time.Duration(i)*5*mn, tl("Bash", "go test", 2*mn, "ok"))
	}
	// #7 is in progress 2m-18m; s2 names it at 0 and 30m, a wider span than the
	// window: the 25m run is outside the window and stays with the session
	s.add("s2", 0, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	for i := range 3 {
		s.add("s2", time.Duration(i+1)*5*mn, tl("Bash", "swift test", time.Duration(i+1)*mn, "ok"))
	}
	s.add("s2", 25*mn, tl("Bash", "swift test", 10*mn, "ok"))
	s.add("s2", 30*mn, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	// s5 names #7 only after the window; its run inside the window still counts
	s.add("s5", 12*mn, tl("Bash", "swift test", mn, "ok"))
	s.add("s5", 50*mn, tl("mcp__watchtower-workbench__get_target", "#7", sec, "ok"))
	// below the thresholds: three short runs, two long runs
	for i := range 3 {
		s.add("s3", time.Duration(i)*mn, tl("Bash", "go test", 30*sec, "ok"))
	}
	s.add("s4", 0, tl("Bash", "go build", 4*mn, "ok"))
	s.add("s4", 5*mn, tl("Bash", "go build", 4*mn, "ok"))
	// s6 runs swift test outside every window: the worst verb and scope
	for i := range 3 {
		s.add("s6", time.Duration(i)*5*mn, tl("Bash", "swift test", 4*mn, "ok"))
	}
	in := eventsInput(s)
	in.Targets = []db.AgentReportTarget{target(7, nil, sc("in_progress", 2*mn), sc("done", 18*mn))}

	hs := hintsOf(Hints(in), "H1")
	require.Len(t, hs, 1, "one hint for every verb and scope")
	h := hs[0]
	assert.Equal(t, ms(4*mn+6*mn+8*mn), h.EstimateMS, "runs after the first per scope, inside the status window only")
	kinds, refs := []string{}, []string{}
	for _, e := range h.Evidence {
		kinds, refs = append(kinds, e.Kind), append(refs, e.Ref)
	}
	assert.Equal(t, []string{"command", "command", "session", "target", "session"}, kinds)
	assert.Equal(t, []string{"swift test", "go test", "s6", "#7", "s1"}, refs, "verbs, then scopes, by repeated-run time")
	assert.Equal(t, "7 runs, 19m 0s", h.Evidence[0].Label)
	assert.Equal(t, "Repeated runs of swift test, go test: 10 runs in 1 task and 2 sessions, 25m 0s in all; "+
		"the most: swift test, 3 runs in session s6, 12m 0s; the runs after the first took 18m 0s", h.Finding)

	in.Lang = Russian
	assert.Equal(t, "Повторные запуски swift test, go test: 10 запусков в 1 задаче и 2 сессиях, всего 25 мин 0 с; "+
		"больше всего — swift test, 3 запуска в сессии s6, 12 мин 0 с; запуски после первого заняли 18 мин 0 с",
		hintsOf(Hints(in), "H1")[0].Finding)
}

// One verb in one scope gets the short sentence with its real count.
func TestHintH1_OneScope(t *testing.T) {
	s := evset{}
	for i := range 4 {
		s.add("s1", time.Duration(i)*5*mn, tl("Bash", "go test", 2*mn, "ok"))
	}
	hs := hintsOf(Hints(eventsInput(s)), "H1")
	require.Len(t, hs, 1)
	assert.Equal(t, "go test ran 4 times in session s1, 8m 0s in all; the runs after the first took 6m 0s", hs[0].Finding)
}

// The finding names h1Verbs verbs and counts the rest; the evidence list is
// cut to evidenceMax with the named verbs and the worst scopes first.
func TestHintH1_ManyVerbsAndScopes(t *testing.T) {
	s := evset{}
	for n := range 5 {
		sid := "s" + strconv.Itoa(n)
		v := "make " + string(rune('a'+n))
		for i := range 3 {
			s.add(sid, time.Duration(i)*5*mn, tl("Bash", v, time.Duration(2+n)*mn, "ok"))
		}
	}
	hs := hintsOf(Hints(eventsInput(s)), "H1")
	require.Len(t, hs, 1)
	h := hs[0]
	assert.Equal(t, evidenceMax, len(h.Evidence))
	assert.Equal(t, 3+5+2-evidenceMax, h.MoreEvidence, "3 named verbs, 5 sessions, 2 other verbs")
	assert.Equal(t, []string{"make e", "make d", "make c"}, evidence(h, "command"))
	assert.Equal(t, []string{"s4", "s3"}, evidence(h, "session"))
	assert.Contains(t, h.Finding, "Repeated runs of make e, make d, make c and 2 more: 15 runs in 5 sessions,")
	assert.Contains(t, h.Finding, "the most: make e, 3 runs in session s4")
}

func TestHintH2_SlowCheapCommands(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("Read", "/tmp/x/a", 6*sec, "ok"))
	s.add("s1", mn, tl("Grep", "foo", 7*sec, "ok"))
	s.add("s1", 2*mn, tl("Bash", "git status", 9*sec, "ok"))
	s.add("s2", 0, tl("Bash", "git diff", 8*sec, "ok"))
	s.add("s2", mn, tl("Read", "/tmp/x/b", -1, "pending"))  // no time: not counted
	s.add("s2", 2*mn, tl("Bash", "git push", 60*sec, "ok")) // not cheap
	hs := hintsOf(Hints(eventsInput(s)), "H2")
	require.Len(t, hs, 1)
	assert.Equal(t, ms(6500*time.Millisecond)*4, hs[0].EstimateMS) // median 7.5s
	assert.ElementsMatch(t, []string{"Read", "Grep", "git status", "git diff"}, evidence(hs[0], "command"))
	assert.Contains(t, hs[0].Finding, "/fewer-permission-prompts")
	assert.Contains(t, hs[0].Finding, "median of 7.5s")

	fast := evset{}
	fast.add("s1", 0, tl("Read", "/tmp/x/a", sec, "ok"))
	fast.add("s1", mn, tl("Read", "/tmp/x/a", 2*sec, "ok"))
	fast.add("s1", 2*mn, tl("Read", "/tmp/x/a", 9*sec, "ok"))
	assert.Empty(t, hintsOf(Hints(eventsInput(fast)), "H2"))
}

func TestHintH3_SerialSubagents(t *testing.T) {
	s := evset{}
	for i, span := range [][2]time.Duration{{0, 2 * mn}, {3 * mn, 6 * mn}, {7 * mn, 8 * mn}} {
		id := string(rune('a' + i))
		s.add("s1", span[0], apiEv(id, "claude-opus-5-5", 0, 0, 0, 0, 0))
		s.add("s1", span[1], apiEv(id, "claude-opus-5-5", 0, 0, 0, 0, 0))
	}
	in := eventsInput(s)
	in.Sessions = map[string]SessionView{"s1": {UUID: "s1", Subagents: Subagents{Foreground: 3, AvgParallel: 1}}}
	hs := hintsOf(Hints(in), "H3")
	require.Len(t, hs, 1)
	assert.Equal(t, ms(3*mn), hs[0].EstimateMS) // 6m of runs minus the longest 3m
	assert.Equal(t, []string{"s1"}, evidence(hs[0], "session"))
	assert.Contains(t, hs[0].Finding, "up to")

	for _, sa := range []Subagents{{Foreground: 3, AvgParallel: 1.5}, {Foreground: 2, AvgParallel: 1}} {
		in.Sessions = map[string]SessionView{"s1": {UUID: "s1", Subagents: sa}}
		assert.Empty(t, hintsOf(Hints(in), "H3"), "%+v", sa)
	}
}

func TestHintH4_OwnerShare(t *testing.T) {
	in := HintInput{
		Sessions: map[string]SessionView{
			"s1": {UUID: "s1", Time: TimeSplit{OwnerMS: ms(40 * mn), ActiveMS: ms(100 * mn)}},
			"s2": {UUID: "s2", Time: TimeSplit{OwnerMS: ms(10 * mn), ActiveMS: ms(100 * mn)}},
		},
		Tasks: []TaskRow{
			{TargetID: 3, Text: "t", Sessions: []string{"s1"}, Time: TimeSplit{OwnerMS: ms(20 * mn), ActiveMS: ms(50 * mn)}},
			{TargetID: 4, Text: "t", Sessions: []string{"s2"}, Time: TimeSplit{OwnerMS: ms(5 * mn), ActiveMS: ms(50 * mn)}},
		},
	}
	hs := hintsOf(Hints(in), "H4")
	require.Len(t, hs, 1)
	assert.Equal(t, ms(40*mn), hs[0].EstimateMS)
	assert.Equal(t, []string{"s1"}, evidence(hs[0], "session"))
	assert.Equal(t, []string{"#3"}, evidence(hs[0], "target"))
	assert.Contains(t, hs[0].Finding, "in 1 session and 1 task,")

	// only a task over the line: its waiting time
	in.Sessions["s1"] = SessionView{UUID: "s1", Time: TimeSplit{OwnerMS: ms(20 * mn), ActiveMS: ms(100 * mn)}}
	hs = hintsOf(Hints(in), "H4")
	require.Len(t, hs, 1)
	assert.Equal(t, ms(20*mn), hs[0].EstimateMS)
	assert.Contains(t, hs[0].Finding, "in 1 task,")
	assert.NotContains(t, hs[0].Finding, "session")

	in.Tasks = in.Tasks[1:]
	assert.Empty(t, hintsOf(Hints(in), "H4"))
}

func TestHintH5_FailingToolLoop(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("Bash", "go test", sec, "error"))
	s.add("s1", mn, tl("Edit", "/tmp/x/a", sec, "ok")) // another verb does not break the run
	s.add("s1", 2*mn, tl("Bash", "go test", 2*sec, "error"))
	s.add("s1", 3*mn, tl("Bash", "go test", 3*sec, "error"))
	s.add("s2", 0, tl("Bash", "go vet", sec, "error"))
	s.add("s2", mn, tl("Bash", "go vet", sec, "error"))
	s.add("s2", 2*mn, tl("Bash", "go vet", sec, "ok"))
	s.add("s2", 3*mn, tl("Bash", "go vet", sec, "error"))
	// main agent and subagent failures are separate lanes and never join
	s.add("s3", 0, tl("Bash", "go build", sec, "error"))
	sub := tl("Bash", "go build", sec, "error")
	sub.AgentID = "a1"
	s.add("s3", mn, sub)
	s.add("s3", 2*mn, tl("Bash", "go build", sec, "error"))
	s.add("s3", 3*mn, sub)
	hs := hintsOf(Hints(eventsInput(s)), "H5")
	require.Len(t, hs, 1)
	assert.Equal(t, ms(6*sec), hs[0].EstimateMS)
	assert.Equal(t, []string{"s1"}, evidence(hs[0], "session"))
	assert.Equal(t, []string{"go test"}, evidence(hs[0], "command"))
}

func TestHintH6_ExpensiveContext(t *testing.T) {
	in := HintInput{Sessions: map[string]SessionView{
		"s1": {UUID: "s1", CostUSD: 8, CacheReadShare: 0.4},
		"s2": {UUID: "s2", CostUSD: 8, CacheReadShare: 0.6},
		"s3": {UUID: "s3", CostUSD: 1, CacheReadShare: 0.9, Compactions: 2},
		"s4": {UUID: "s4", CostUSD: 4, CacheReadShare: 0.1, Compactions: 1},
	}}
	hs := hintsOf(Hints(in), "H6")
	require.Len(t, hs, 1, "one hint for every session")
	h := hs[0]
	assert.InDelta(t, 9.0, h.EstimateUSD, 1e-9)
	assert.Equal(t, []string{"s1", "s3"}, evidence(h, "session"), "the costliest first")
	assert.Equal(t, &Fix{Kind: FixOpenSession, Ref: "s1"}, h.Fix)
	assert.Equal(t, "2 sessions had expensive context, $9.00 in all; the most: session s1 cost $8.00 with a 40% cache read share",
		h.Finding)

	in.Lang = Russian
	assert.Equal(t, "2 сессии с дорогим контекстом, всего $9.00; больше всего — сессия s1 стоила $8.00 при доле чтения из кэша 40%",
		hintsOf(Hints(in), "H6")[0].Finding)

	// one session: the short sentence
	delete(in.Sessions, "s3")
	in.Lang = English
	assert.Equal(t, "Session s1 cost $8.00 with a 40% cache read share; its context was expensive", hintsOf(Hints(in), "H6")[0].Finding)
}

func TestHintH7_TopModelOnSubagents(t *testing.T) {
	rate := func(m string) float64 { usd, _ := agentlog.Cost(m, "", 0, 1e6, 0, 0, 0); return usd }
	tiers := agentlog.ModelTiers()
	top, tie, next := tiers[0], "", ""
	for _, m := range tiers[1:] {
		switch {
		case rate(m) == rate(top) && tie == "":
			tie = m
		case rate(m) < rate(top) && next == "":
			next = m
		}
	}
	require.NotEmpty(t, tie, "the price table has a tie at the top")
	require.NotEmpty(t, next)

	s := evset{}
	for i, m := range []string{top, tie} {
		e := apiEv("a1", m, 0, 1e6, 0, 0, 0)
		e.OutputTokens = 1e6
		e.CostUSD, _ = agentlog.Cost(m, "", 1e6, 1e6, 0, 0, 0)
		s.add("s1", time.Duration(i)*mn, e)
	}
	s.add("s1", 2*mn, apiEv("", "claude-opus-5-5", 60, 0, 0, 0, 0))
	hs := hintsOf(Hints(eventsInput(s)), "H7")
	require.Len(t, hs, 1)
	repriced, ok := agentlog.Cost(next, "", 1e6, 1e6, 0, 0, 0)
	require.True(t, ok)
	stored := s["s1"][0].CostUSD + s["s1"][1].CostUSD
	assert.InDelta(t, stored-2*repriced, hs[0].EstimateUSD, 1e-9)
	assert.Equal(t, []string{"s1"}, evidence(hs[0], "session"))
	assert.Contains(t, hs[0].Finding, next)
	assert.Contains(t, hs[0].Finding, tie)

	low := evset{}
	low.add("s1", 0, apiEv("a1", top, 20, 1e6, 0, 0, 0))
	low.add("s1", mn, apiEv("", "claude-opus-5-5", 80, 0, 0, 0, 0))
	assert.Empty(t, hintsOf(Hints(eventsInput(low)), "H7"))
}

// weekInput is a period of days ending at Now with spend per session.
func weekInput(days int, spend map[string]*DaySpend) HintInput {
	return HintInput{Since: t0, Now: t0.Add(time.Duration(days) * 24 * time.Hour), Spend: spend}
}

func TestHintsC4_BashReads(t *testing.T) {
	spend := map[string]*DaySpend{}
	for i, usd := range []float64{1, 6, 2, 4, 1.5, 3, 2.5} { // $20 in all
		spend[string(rune('a'+i))] = &DaySpend{Tags: SpendTags{BashRead: usd, BashOther: 50}, period: periodSpend{bashRead: usd}}
	}
	spend["z"] = &DaySpend{Tags: SpendTags{BashOther: 50}} // no code read: not cited
	hs := hintsOf(Hints(weekInput(7, spend)), "C4")
	require.Len(t, hs, 1)
	h := hs[0]
	assert.InDelta(t, 10.0, h.EstimateUSD, 1e-9)
	assert.Equal(t, []string{"b", "d", "f", "g", "c"}, evidence(h, "session"), "the most bash_read first")
	assert.Equal(t, 2, h.MoreEvidence)
	for _, e := range h.Evidence {
		assert.Equal(t, "session", e.Kind)
	}
	assert.Equal(t, "$6.00", h.Evidence[0].Label)
	assert.Equal(t, "Code read through Bash (cat, grep, sed and the like) cost $20.00 in the period, $20.00 a week; "+
		"Read, Grep and Glob would save about $10.00 a week", h.Finding)
	assert.NotEmpty(t, h.Action)

	// Estimates are a week's: $20 over 14 days is $10 a week, $5 saved.
	hs = hintsOf(Hints(weekInput(14, spend)), "C4")
	require.Len(t, hs, 1)
	assert.InDelta(t, 5.0, hs[0].EstimateUSD, 1e-9)

	assert.Empty(t, hintsOf(Hints(weekInput(7, map[string]*DaySpend{"a": {period: periodSpend{bashRead: 4}}})), "C4"), "$4 a week")
	assert.Empty(t, hintsOf(Hints(weekInput(7, nil)), "C4"))
}

// rewriteSession is a session whose cache is written again after a 10-minute
// pause (w5), a 2-hour pause (w1, 1-hour TTL) and a compaction (wc).
func rewriteSession(s evset, sid string, w5, w1, wc int64) {
	s.add(sid, 0, pcall("", 0, 0, 1000, 0, 0)) // session_start
	s.add(sid, 10*mn, pcall("", 0, 0, w5, 0, 0))
	if w1 > 0 {
		s.add(sid, 10*mn+2*time.Hour, pcall("", 0, 0, 0, w1, 0))
	}
	if wc > 0 {
		s.add(sid, 11*mn+2*time.Hour, compaction(1000))
		s.add(sid, 12*mn+2*time.Hour, pcall("", 0, 0, wc, 0, 0))
	}
}

func TestHintsC5_Rewrites(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	rewriteSession(s, "a", 600_000, 200_000, 200_000)
	rewriteSession(s, "b", 100_000, 0, 0)
	spend := SpendBySession(factsOf(s), s, nil, nil)
	hs := hintsOf(Hints(weekInput(7, spend)), "C5")
	require.Len(t, hs, 1)
	h := hs[0]
	want := 900_000*(r.CacheWrite5m-r.CacheRead) + 200_000*(r.CacheWrite1h-r.CacheRead)
	assert.InDelta(t, want, h.EstimateUSD, 1e-9)
	assert.Equal(t, []string{"a", "b"}, evidence(h, "session"), "the most re-writes first")
	cost := 900_000*r.CacheWrite5m + 200_000*r.CacheWrite1h
	assert.Equal(t, "The cache was written again after pauses and compactions for "+fmtUSD(cost)+" in the period, "+fmtUSD(cost)+
		" a week; reading it from the cache would have cost about "+fmtUSD(want)+" a week less", h.Finding)

	// Over two weeks the same writes are under $5 a week.
	require.Less(t, cost/2, RewriteUSDMin)
	assert.Empty(t, hintsOf(Hints(weekInput(14, spend)), "C5"))

	// Session starts and new content are not re-writes.
	fresh := evset{}
	fresh.add("a", 0, pcall("", 0, 0, 2_000_000, 0, 0))
	fresh.add("a", sec, pcall("", 0, 2_000_000, 2_000_000, 0, 0))
	assert.Empty(t, hintsOf(Hints(weekInput(7, SpendBySession(factsOf(fresh), fresh, nil, nil))), "C5"))
}

// Money ranks first (D17): a $5 hint goes above a 2-hour time hint, and
// time-only hints keep their time order.
func TestHints_RankMoneyFirst(t *testing.T) {
	in := weekInput(7, map[string]*DaySpend{"m": {period: periodSpend{bashRead: 10}}}) // C4: $5 a week
	in.Sessions = map[string]SessionView{
		"long":  {UUID: "long", Time: TimeSplit{OwnerMS: ms(2 * time.Hour), ActiveMS: ms(3 * time.Hour)}},
		"short": {UUID: "short", Time: TimeSplit{OwnerMS: ms(40 * mn), ActiveMS: ms(60 * mn)}},
	}
	s := evset{}
	for i := range 3 {
		s.add("fail", time.Duration(i)*mn, tl("Bash", "make build", 30*mn, "error")) // H5: 1h 30m
	}
	in.Events = s
	var ids []string
	for _, h := range Hints(in) {
		ids = append(ids, h.ID)
	}
	assert.Equal(t, []string{"C4", "H4", "H5", "H1"}, ids, "money first, then by time: H4 2h 40m, H5 1h 30m, H1 1h")
}

// Money ranks in the period's unit: on a 30-day view a $10-a-week C4 (about
// $43 over the period) goes above a $12 H6 over the period.
func TestHints_RankMoneyInPeriodUnit(t *testing.T) {
	spend := map[string]*DaySpend{"m": {period: periodSpend{bashRead: 2 * 10 * 30 / 7.0}}} // saves $10 a week
	got := Hints(weekInput(30, spend))
	require.Len(t, hintsOf(got, "C4"), 1)
	assert.InDelta(t, 10.0, hintsOf(got, "C4")[0].EstimateUSD, 1e-9, "shown a week")
	all := append([]Hint{{ID: "H6", EstimateUSD: 12}}, got...)
	rankHints(all)
	assert.Equal(t, []string{"C4", "H6"}, []string{all[0].ID, all[1].ID})
}

// A session drill-down (no Since) scales C4–C5 over the session's own span,
// first to last event: the same session gives the same hints whenever it is
// opened.
func TestHintsC_SessionSpanScale(t *testing.T) {
	s := evset{}
	rewriteSession(s, "a", 600_000, 200_000, 200_000)
	s.add("a", 13*mn+2*time.Hour, result("", "Bash", "cat a.go", 400_000))
	s.add("a", 14*mn+2*time.Hour, pcall("", 0, 1000, 100_000, 0, 0))
	_, _, by := walkSpend(factsOf(s), s, nil, nil, time.Time{}, time.Time{})
	at := func(now time.Time) []Hint {
		hs := Hints(HintInput{Now: now, Events: s, Spend: by, WholeSession: true})
		return slices.DeleteFunc(hs, func(h Hint) bool { return h.ID != "C4" && h.ID != "C5" })
	}
	day1 := at(t0.Add(24 * time.Hour))
	require.NotEmpty(t, hintsOf(day1, "C5"))
	assert.Equal(t, day1, at(t0.Add(30*24*time.Hour)))
	assert.InDelta(t, 7.0, weekScale(HintInput{Now: t0.Add(30 * 24 * time.Hour), Events: s, WholeSession: true}), 1e-9,
		"a 2-hour session counts as a day")
}

// With no Since, an overview's span stops at Now, as its spend does; a
// session drill-down keeps the whole session (decision #243).
func TestHintsC_OverviewSpanStopsAtNow(t *testing.T) {
	s := evset{}
	s.add("a", 0, pcall("", 0, 0, 1000, 0, 0))
	s.add("a", 10*24*time.Hour, pcall("", 0, 1000, 0, 0, 0))
	now := t0.Add(3 * 24 * time.Hour)
	assert.InDelta(t, 7.0/3, weekScale(HintInput{Now: now, Events: s}), 1e-9, "t0 to Now")
	assert.InDelta(t, 7.0/10, weekScale(HintInput{Now: now, Events: s, WholeSession: true}), 1e-9, "first to last event")
}

// Only calls inside [Since, Now] count toward C4–C5: a rewrite two days
// before a 1-day view only rebuilds the context.
func TestHintsC_OnlyThePeriodCounts(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	rewriteSession(s, "a", 2_100_000, 0, 0) // at t0
	require.GreaterOrEqual(t, 2_100_000*r.CacheWrite5m, 10.0)
	s.add("a", 2*24*time.Hour+mn, pcall("", 0, 1000, 0, 0, 10)) // in the view, no write
	since, now := t0.Add(2*24*time.Hour), t0.Add(3*24*time.Hour)
	in := HintInput{Since: since, Now: now, Events: s}
	_, _, in.Spend = walkSpend(factsOf(s), s, nil, nil, since, now)
	assert.Empty(t, hintsOf(Hints(in), "C5"))
	_, _, in.Spend = walkSpend(factsOf(s), s, nil, nil, time.Time{}, time.Time{})
	assert.Len(t, hintsOf(Hints(in), "C5"), 1, "the same writes, not windowed")
}

// codexCall is a priced Codex call on codexModel.
const codexModel = "gpt-6-astra"

func codexCall(in, read, write int64) agentlogdb.AgentReportEvent {
	e := agentlogdb.AgentReportEvent{Kind: "api_call", Name: codexModel, Model: codexModel,
		InputTokens: in, CacheReadTokens: read, CacheWrite5mTokens: write, OutputTokens: 10}
	e.CostUSD, _ = agentlog.CostFor(agentlog.AgentCodex, codexModel, "", in, 10, read, write, 0)
	return e
}

// A Codex session reaches C4 and C5 (its Bash results and cache writes are
// in its events) while its context stays Not measured (D15): the context
// block's total leaves it out.
func TestHintsC_CodexSessions(t *testing.T) {
	s := evset{}
	s.add("x", 0, codexCall(0, 0, 10_000))
	s.add("x", sec, result("", "Bash", "cat a.go", 800_000))
	s.add("x", 2*sec, codexCall(0, 10_000, 200_000))
	s.add("x", 2*sec+10*mn, codexCall(0, 0, 210_000)) // a pause: rewritten
	sessions := []agentlogdb.AgentReportSession{{SessionUUID: "x", Agent: agentlog.AgentCodex, Facts: true}}
	require.False(t, contextMeasured(sessions[0]))
	total, _, by := walkSpend(sessions, s, nil, nil, time.Time{}, time.Time{})
	assert.Nil(t, total, "no measured session: the context block prices nothing")
	hs := Hints(HintInput{Now: t0.Add(24 * time.Hour), Events: s, Spend: by})
	require.Len(t, hintsOf(hs, "C4"), 1)
	assert.Equal(t, []string{"x"}, evidence(hintsOf(hs, "C4")[0], "session"))
	assert.Equal(t, English.f("c4.action.codex"), hintsOf(hs, "C4")[0].Action, "Codex's advice, not Claude Code's")
	assert.Empty(t, hintsOf(hs, "C5"), "Codex's cache does not expire on the 5-minute rule: a pause is no re-write")
}

// A Codex session's writes after pauses are not re-writes; after a
// compaction they are, with the compaction advice.
func TestHintsC5_CodexPauses(t *testing.T) {
	s := evset{}
	s.add("x", 0, codexCall(0, 0, 10_000))
	s.add("x", 10*mn, codexCall(0, 0, 1_000_000))
	s.add("x", 3*time.Hour, codexCall(0, 0, 1_000_000))
	codex := []agentlogdb.AgentReportSession{{SessionUUID: "x", Agent: agentlog.AgentCodex, Facts: true}}
	_, _, by := walkSpend(codex, s, nil, nil, time.Time{}, time.Time{})
	assert.Empty(t, hintsOf(Hints(weekInput(7, by)), "C5"))

	s.add("x", 3*time.Hour+mn, compaction(1000))
	s.add("x", 3*time.Hour+2*mn, codexCall(0, 0, 1_000_000))
	_, _, by = walkSpend(codex, s, nil, nil, time.Time{}, time.Time{})
	hs := hintsOf(Hints(weekInput(7, by)), "C5")
	require.Len(t, hs, 1)
	assert.Equal(t, English.f("c5.action.compaction.any"), hs[0].Action, "no wording of Codex's own: the neutral one")
	assert.Contains(t, hs[0].Finding, "after compactions")
	assert.NotContains(t, hs[0].Finding, "pause", "compactions only: the finding names no pauses")
}

// C4's advice is the harness's with the larger share of the code read.
func TestHintsC4_ActionByProvider(t *testing.T) {
	mixed := func(codex, claude float64) Hint {
		spend := map[string]*DaySpend{"x": {period: periodSpend{agent: agentlog.AgentCodex, bashRead: codex}}, "y": {period: periodSpend{bashRead: claude}}}
		hs := hintsOf(Hints(weekInput(7, spend)), "C4")
		require.Len(t, hs, 1)
		return hs[0]
	}
	assert.Equal(t, English.f("c4.action.codex"), mixed(10, 3).Action)
	assert.Equal(t, English.f("c4.action"), mixed(3, 10).Action)
	// One provider: the finding follows the same harness.
	cx := mixed(10, 0)
	assert.Equal(t, English.f("c4.action.codex"), cx.Action)
	assert.Contains(t, cx.Finding, "rg and capped output", "the finding follows the same harness")
	assert.NotContains(t, cx.Finding, "Glob")
	cl := mixed(0, 10)
	assert.Equal(t, English.f("c4.action"), cl.Action)
	assert.Contains(t, cl.Finding, "Read, Grep and Glob")
	assert.NotEqual(t, English.f("c4.action"), English.f("c4.action.codex"))
	ru := hintsOf(Hints(func() HintInput {
		in := weekInput(7, map[string]*DaySpend{"x": {period: periodSpend{agent: agentlog.AgentCodex, bashRead: 10}}})
		in.Lang = Russian
		return in
	}()), "C4")
	require.Len(t, ru, 1)
	assert.Contains(t, ru[0].Finding, "rg и ограниченный вывод")
	assert.NotContains(t, ru[0].Finding, "Claude", "one provider: no split")

	// Both harnesses read through the shell: the saving (the total) names each
	// one's part, so the figure is not credited to one harness alone.
	both := mixed(20, 18) // a week: total $19.00 saved, Codex $10.00, Claude $9.00
	assert.InDelta(t, 19.0, both.EstimateUSD, 1e-9, "the estimate stays the total")
	assert.Equal(t, English.f("c4.action.codex"), both.Action, "the action stays the larger share's")
	assert.Equal(t, "Code read through the shell (cat, grep, sed and the like) cost $38.00 in the period, $38.00 a week; "+
		"each harness's own way of reading code would save about $19.00 a week: Codex $10.00, Claude $9.00", both.Finding)
	assert.NotContains(t, both.Finding, "rg and capped output", "no one harness's tool is the saver")
	bothRu := hintsOf(Hints(func() HintInput {
		in := weekInput(7, map[string]*DaySpend{"x": {period: periodSpend{agent: agentlog.AgentCodex, bashRead: 20}}, "y": {period: periodSpend{bashRead: 18}}})
		in.Lang = Russian
		return in
	}()), "C4")
	require.Len(t, bothRu, 1)
	assert.Contains(t, bothRu[0].Finding, "собственный способ чтения кода у каждой среды сэкономил бы около $19.00 в неделю: Codex $10.00, Claude $9.00")
	assert.NotContains(t, bothRu[0].Finding, "rg и ограниченный вывод")
	// The Claude-larger split names Claude first, as its advice is shown.
	clBoth := mixed(18, 20)
	assert.Equal(t, English.f("c4.action"), clBoth.Action)
	assert.Contains(t, clBoth.Finding, "about $19.00 a week: Claude $10.00, Codex $9.00")
	assert.NotContains(t, clBoth.Finding, "Read, Grep and Glob")
	// One provider only: today's wording, no split.
	solo := hintsOf(Hints(weekInput(7, map[string]*DaySpend{"y": {period: periodSpend{bashRead: 20}}})), "C4")
	require.Len(t, solo, 1)
	assert.Equal(t, English.f("c4.finding", "$20.00", "$20.00", "$10.00"), solo[0].Finding)
}

// An old-format session (parser v1) is left out of the hints' spend.
func TestWalkSpend_OldFormatLeftOutOfHints(t *testing.T) {
	s := evset{}
	rewriteSession(s, "old", 2_000_000, 0, 0)
	sessions := []agentlogdb.AgentReportSession{{SessionUUID: "old", Agent: agentlog.AgentClaude, OldFormat: true}}
	_, _, by := walkSpend(sessions, s, nil, nil, time.Time{}, time.Time{})
	assert.NotContains(t, by, "old")
	assert.Empty(t, hintsOf(Hints(weekInput(7, by)), "C5"))
}

// A money hint stays above the time hints even when none of its money fell
// in the window (H6 over a session spent before Since).
func TestHints_MoneyAboveTimeAtZeroInWindow(t *testing.T) {
	in := weekInput(7, nil)
	in.Sessions = map[string]SessionView{"h": {UUID: "h", CostUSD: 50, Compactions: CompactionsMax}}
	s := evset{}
	s.add("h", -24*time.Hour, apiEv("", spendModel, 50, 0, 0, 0, 0))
	in.Events = s
	h6 := hintsOf(Hints(in), "H6")
	require.Len(t, h6, 1)
	require.Zero(t, periodUSD(h6[0]))
	hs := []Hint{{ID: "H1", EstimateMS: 60_000}, h6[0]}
	rankHints(hs)
	assert.Equal(t, "H6", hs[0].ID)
}

// H6 counts whole sessions; it ranks by their part in the window, so a
// session mostly spent before Since goes below a C4 with more in it.
func TestHints_RankH6ByWindow(t *testing.T) {
	in := weekInput(7, map[string]*DaySpend{"m": {period: periodSpend{bashRead: 10}}}) // C4: $5 in the period
	in.Sessions = map[string]SessionView{"h": {UUID: "h", CostUSD: 50, Compactions: CompactionsMax}}
	s := evset{}
	s.add("h", -24*time.Hour, apiEv("", spendModel, 48, 0, 0, 0, 0)) // before Since
	s.add("h", time.Hour, apiEv("", spendModel, 2, 0, 0, 0, 0))
	in.Events = s
	var ids []string
	for _, h := range Hints(in) {
		if h.ID == "C4" || h.ID == "H6" {
			ids = append(ids, h.ID)
		}
	}
	assert.Equal(t, []string{"C4", "H6"}, ids)
	assert.InDelta(t, 50.0, hintsOf(Hints(in), "H6")[0].EstimateUSD, 1e-9, "the text keeps the whole sessions")
}

// C5's advice follows the reasons that wrote: pauses, compactions or both.
func TestHintsC5_ActionByReason(t *testing.T) {
	l := English
	cases := []struct {
		name       string
		w5, wc     int64
		wantAction string
	}{
		{"pauses", 1_500_000, 0, l.f("c5.action.pause")},
		{"compactions", 0, 1_500_000, l.f("c5.action.compaction")},
		{"both", 1_000_000, 1_000_000, l.f("c5.action")},
	}
	for _, c := range cases {
		s := evset{}
		rewriteSession(s, "a", c.w5, 0, c.wc)
		hs := hintsOf(Hints(weekInput(7, SpendBySession(factsOf(s), s, nil, nil))), "C5")
		require.Len(t, hs, 1, c.name)
		assert.Equal(t, c.wantAction, hs[0].Action, c.name)
	}
	assert.NotEqual(t, l.f("c5.action.pause"), l.f("c5.action.compaction"))
}

// AGENTLOG-07 guard: every hint cites at least one evidence item that resolves
// to a session, target or command of the input; the list is ranked.
func TestHints_CiteEvidence(t *testing.T) {
	in, s := allRulesInput()
	hs := Hints(in)
	ids := map[string]bool{}
	for _, h := range hs {
		ids[h.ID] = true
	}
	assert.Equal(t, map[string]bool{"H1": true, "H2": true, "H3": true, "H4": true, "H5": true, "H6": true, "H7": true}, ids)

	var all []agentlogdb.AgentReportEvent
	for _, evs := range s {
		all = append(all, evs...)
	}
	verbs := map[string]bool{}
	for _, c := range Commands(all) {
		verbs[c.Verb] = true
	}
	for _, h := range hs {
		require.NotEmpty(t, h.Evidence, h.ID)
		assert.NotEmpty(t, h.Finding)
		assert.NotContains(t, h.Finding, "\n")
		for _, e := range h.Evidence {
			switch e.Kind {
			case "session":
				_, inSessions := in.Sessions[e.Ref]
				_, inEvents := in.Events[e.Ref]
				assert.True(t, inSessions || inEvents, "%s cites unknown session %q", h.ID, e.Ref)
			case "target":
				assert.True(t, slices.ContainsFunc(in.Targets, func(r db.AgentReportTarget) bool { return "#"+strconv.FormatInt(r.ID, 10) == e.Ref }),
					"%s cites unknown target %q", h.ID, e.Ref)
			case "command":
				assert.True(t, verbs[e.Ref], "%s cites unknown command %q", h.ID, e.Ref)
			case "skill":
				assert.True(t, slices.ContainsFunc(in.Skills.NeverUsed, func(u UnusedSkill) bool { return u.Name == e.Ref }) ||
					slices.ContainsFunc(in.Skills.Rows, func(r SkillRow) bool { return r.Name == e.Ref }),
					"%s cites unknown skill %q", h.ID, e.Ref)
			default:
				t.Errorf("%s: unknown evidence kind %q", h.ID, e.Kind)
			}
		}
	}
	for i := 1; i < len(hs); i++ {
		a, b := hs[i-1], hs[i]
		assert.True(t, a.EstimateUSD > b.EstimateUSD || a.EstimateUSD == b.EstimateUSD && a.EstimateMS >= b.EstimateMS,
			"not ranked: %s before %s", a.ID, b.ID)
	}
}

// allRulesInput fires every rule H1–H7 once.
func allRulesInput() (HintInput, evset) {
	s := evset{}
	s.add("s1", 0, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	for i := range 4 {
		s.add("s1", time.Duration(i+1)*5*mn, tl("Bash", "go test", 3*mn, "error"))
	}
	s.add("s1", 30*mn, tl("mcp__watchtower-workbench__update_target", "#7", sec, "ok"))
	s.add("s1", 31*mn, tl("Read", "/tmp/x/a", 9*sec, "ok"))
	s.add("s1", 32*mn, tl("Bash", "git log", 9*sec, "ok"))
	for i := range 3 {
		id := string(rune('a' + i))
		s.add("s2", time.Duration(i)*10*mn, apiEv(id, agentlog.ModelTiers()[0], 30, 1e6, 0, 0, 0))
		s.add("s2", time.Duration(i)*10*mn+5*mn, apiEv(id, agentlog.ModelTiers()[0], 0, 0, 0, 0, 0))
	}
	s.add("s2", 40*mn, apiEv("", "claude-opus-5-5", 10, 0, 0, 0, 0))
	in := eventsInput(s)
	in.Targets = []db.AgentReportTarget{target(7, nil, sc("in_progress", 2*mn), sc("done", 29*mn))}
	in.Tasks = []TaskRow{{TargetID: 7, Text: "t", Sessions: []string{"s1"},
		Time: TimeSplit{OwnerMS: ms(30 * mn), ActiveMS: ms(60 * mn)}}}
	in.Sessions = map[string]SessionView{
		"s1": {UUID: "s1", Time: TimeSplit{OwnerMS: ms(30 * mn), ActiveMS: ms(60 * mn)}, Compactions: 3, CostUSD: 2},
		"s2": {UUID: "s2", Subagents: Subagents{Foreground: 3, AvgParallel: 1}, CostUSD: 100, CacheReadShare: 0.1},
	}
	return in, s
}

// Copilot reads AGENTS.md and has its own view, rg and glob tools: C4 names
// them, not Claude Code's, and a pause is no re-write of its cache.
func TestHintsC4_CopilotAdvice(t *testing.T) {
	for _, lang := range []Lang{English, Russian} {
		in := weekInput(7, map[string]*DaySpend{"x": {period: periodSpend{agent: "copilot", bashRead: 10}}})
		in.Lang = lang
		hs := hintsOf(Hints(in), "C4")
		require.Len(t, hs, 1)
		assert.Contains(t, hs[0].Action, "AGENTS.md")
		assert.Contains(t, hs[0].Action, "view, rg")
		assert.NotContains(t, hs[0].Action, "CLAUDE.md")
		assert.Contains(t, hs[0].Finding, "view, rg")
		assert.NotContains(t, hs[0].Finding, "Read, Grep")
	}
	assert.False(t, pauseExpires("copilot"))
}

// OpenCode reads AGENTS.md and has its own read, grep and glob tools: C4 never
// sends its owner to CLAUDE.md.
func TestHintsC4_OpenCodeAdvice(t *testing.T) {
	for _, lang := range []Lang{English, Russian} {
		in := weekInput(7, map[string]*DaySpend{"x": {period: periodSpend{agent: "opencode", bashRead: 10}}})
		in.Lang = lang
		hs := hintsOf(Hints(in), "C4")
		require.Len(t, hs, 1)
		assert.Contains(t, hs[0].Action, "AGENTS.md")
		assert.Contains(t, hs[0].Action, "read, grep")
		assert.NotContains(t, hs[0].Action, "CLAUDE.md")
		assert.Contains(t, hs[0].Finding, "read, grep")
		assert.NotContains(t, hs[0].Finding, "Read, Grep")
	}
}
