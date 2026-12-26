package agentreport

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/pricing"
)

const spendModel = "claude-opus-5-5"

// pcall is an api_call of spendModel priced at the table's rates: in fresh
// input, read cache reads, w5/w1 cache writes, out output.
func pcall(agent string, in, read, w5, w1, out int64) agentlogdb.AgentReportEvent {
	e := agentlogdb.AgentReportEvent{Kind: "api_call", AgentID: agent, Name: spendModel, Model: spendModel,
		InputTokens: in, CacheReadTokens: read, CacheWrite5mTokens: w5, CacheWrite1hTokens: w1, OutputTokens: out}
	e.CostUSD, _ = pricing.Cost(spendModel, "", in, out, read, w5, w1)
	return e
}

// free is pcall with no cost: it moves the composition and prices nothing.
func free(agent string, in, read, w5, w1 int64) agentlogdb.AgentReportEvent {
	e := pcall(agent, in, read, w5, w1, 0)
	e.CostUSD = 0
	return e
}

func spendRates(t *testing.T) pricing.RateSet {
	t.Helper()
	r, ok := pricing.Rates(spendModel)
	require.True(t, ok)
	return r
}

func noBucket(string) string { return "" }

func spendOf(s evset, sessions []agentlogdb.AgentReportSession, parts []agentlogdb.AgentContextPart,
	skills []agentlogdb.AgentSkillListed) *DaySpend {
	d := Spend(sessions, s, parts, skills, noBucket)[""]
	if d == nil {
		return &DaySpend{}
	}
	return d
}

func catSum(c SpendCategories) float64 {
	return c.Work + c.Instructions + c.Tooling + c.Output + c.NotMeasured
}

func costOf(s evset) float64 {
	var sum float64
	for _, evs := range s {
		for _, e := range evs {
			sum += e.CostUSD
		}
	}
	return sum
}

func cacheRow(d *DaySpend, reason string) CacheWriteRow {
	for _, r := range d.CacheWrites {
		if r.Reason == reason {
			return r
		}
	}
	return CacheWriteRow{Reason: reason}
}

func compaction(post int64) agentlogdb.AgentReportEvent {
	pre := post * 10
	return agentlogdb.AgentReportEvent{Kind: "compaction", PreTokens: &pre, PostTokens: &post}
}

func TestSpend_CategoriesSumToCost(t *testing.T) {
	s := evset{}
	s.add("s1", 0, ownerTurn())
	s.add("s1", sec, pcall("", 0, 0, 3000, 0, 200))
	s.add("s1", 2*sec, result("", "Bash", "go test", 2000))
	s.add("s1", 3*sec, pcall("", 100, 3000, 800, 0, 50))
	s.add("s1", 4*sec, pcall("a1", 500, 0, 1000, 0, 30)) // a subagent lane, interleaved
	s.add("s1", 5*sec, result("a1", "Read", "a.go", 400))
	s.add("s1", 6*sec, compaction(700))
	s.add("s1", 7*sec, pcall("", 0, 1000, 1200, 0, 10))
	s.add("s1", 8*sec, pcall("a1", 0, 1500, 100, 300, 10))
	s.add("s1", 9*time.Hour, pcall("", 50, 1000, 0, 2400, 10)) // the next local hour, a 1h pause
	s.add("s2", 0, pcall("", 900, 0, 0, 0, 100))
	s.add("s2", sec, pcall("", 0, 800, 500, 0, 0))
	sessions := []agentlogdb.AgentReportSession{
		{SessionUUID: "s1", Agent: agentlog.AgentClaude, Facts: true},
		{SessionUUID: "s2", Agent: agentlog.AgentClaude, Facts: true},
	}
	parts := []agentlogdb.AgentContextPart{
		part("s1", "", "system", 1000), part("s1", "", "tools", 2000), part("s1", "", "instructions", 1500),
		part("s1", "", "hooks", 500), part("s1", "a1", "system", 800),
	}
	skills := []agentlogdb.AgentSkillListed{{SessionUUID: "s1", Skill: "watchtower-flow", Bytes: 100}}

	d := spendOf(s, sessions, parts, skills)
	assert.InDelta(t, costOf(s), catSum(d.Categories), 1e-9)
	assert.Positive(t, d.Categories.Work)
	assert.Positive(t, d.Categories.Instructions)
	assert.Positive(t, d.Categories.Tooling)
	assert.Positive(t, d.Categories.Output)

	// per session and per hour bucket, the same totals
	var bySession float64
	for sid, sd := range SpendBySession(sessions, s, parts, skills) {
		var want float64
		for _, e := range s[sid] {
			want += e.CostUSD
		}
		assert.InDelta(t, want, catSum(sd.Categories), 1e-9, sid)
		bySession += catSum(sd.Categories)
	}
	assert.InDelta(t, costOf(s), bySession, 1e-9)
	hours := Spend(sessions, s, parts, skills, func(ts string) string { return ts[:13] })
	assert.Len(t, hours, 2)
	var byHour float64
	for _, hd := range hours {
		byHour += catSum(hd.Categories)
	}
	assert.InDelta(t, costOf(s), byHour, 1e-9)
}

func TestSpend_PrefixCharging(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, free("", 0, 0, 2000, 0))
	s.add("s1", sec, result("", "Read", "a.go", 500))
	s.add("s1", 2*sec, pcall("", 500, 2000, 0, 0, 0))
	parts := []agentlogdb.AgentContextPart{part("s1", "", "tools", 1000), part("s1", "", "instructions", 1000)}

	d := spendOf(s, factsOf(s), parts, nil)
	assert.InDelta(t, 1000*r.CacheRead, d.Categories.Tooling, 1e-12)
	assert.InDelta(t, 1000*r.CacheRead, d.Categories.Instructions, 1e-12)
	assert.InDelta(t, 500*r.Input, d.Categories.Work, 1e-12)
	assert.Zero(t, d.Categories.NotMeasured)
	assert.Zero(t, d.Categories.Output)
}

func TestSpend_CompactionResets(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, free("", 0, 0, 1000, 0))
	s.add("s1", sec, free("", 0, 1000, 4000, 0)) // +4000 of reminders
	s.add("s1", 2*sec, compaction(300))
	s.add("s1", 3*sec, pcall("", 0, 0, 1300, 0, 0))
	parts := []agentlogdb.AgentContextPart{part("s1", "", "tools", 1000)}

	d := spendOf(s, factsOf(s), parts, nil)
	assert.InDelta(t, 300*r.CacheWrite5m, d.Categories.Work, 1e-12)
	assert.InDelta(t, 1000*r.CacheWrite5m, d.Categories.Tooling, 1e-12)
	assert.Zero(t, d.Categories.Instructions) // the reminders went with the compaction
	row := cacheRow(d, "after_compaction")
	assert.Equal(t, 1, row.Writes)
	assert.Equal(t, int64(1300), row.Tokens)
	assert.InDelta(t, 1300*r.CacheWrite5m, row.CostUSD, 1e-12)
}

func TestSpend_CacheWriteReasons(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 1000, 0, 0))                     // session_start 1000
	s.add("s1", sec, pcall("a1", 0, 0, 500, 0, 0))                  // subagent_start 500
	s.add("s1", 10*sec, pcall("", 0, 1000, 200, 0, 0))              // Δ 200: new_content 200
	s.add("s1", 20*sec, pcall("", 0, 1200, 1040, 0, 0))             // Δ 1040 ≤ Δ·1.05: new_content 1040
	s.add("s1", 20*sec+10*mn, pcall("", 0, 2240, 100, 0, 0))        // a 10 min pause: pause_5m 100
	s.add("s1", 20*sec+3*time.Hour, pcall("", 0, 2340, 0, 50, 0))   // pause_1h 50
	s.add("s1", 30*sec+3*time.Hour, pcall("", 0, 1890, 1500, 0, 0)) // Δ 1000, write 1500: 1000 new_content, 500 prefix_changed
	s.add("s1", 40*sec+3*time.Hour, compaction(400))
	s.add("s1", 50*sec+3*time.Hour, pcall("", 0, 0, 400, 0, 0)) // after_compaction 400

	d := spendOf(s, factsOf(s), nil, nil)
	want := []CacheWriteRow{
		{Reason: "session_start", Writes: 1, Tokens: 1000, CostUSD: 1000 * r.CacheWrite5m},
		{Reason: "subagent_start", Writes: 1, Tokens: 500, CostUSD: 500 * r.CacheWrite5m},
		{Reason: "after_compaction", Writes: 1, Tokens: 400, CostUSD: 400 * r.CacheWrite5m},
		{Reason: "pause_1h", Writes: 1, Tokens: 50, CostUSD: 50 * r.CacheWrite1h},
		{Reason: "pause_5m", Writes: 1, Tokens: 100, CostUSD: 100 * r.CacheWrite5m},
		{Reason: "new_content", Writes: 3, Tokens: 2240, CostUSD: 2240 * r.CacheWrite5m},
		{Reason: "prefix_changed", Writes: 1, Tokens: 500, CostUSD: 500 * r.CacheWrite5m},
	}
	require.Len(t, d.CacheWrites, len(want))
	for i, w := range want {
		got := d.CacheWrites[i]
		assert.Equal(t, w.Reason, got.Reason)
		assert.Equal(t, w.Writes, got.Writes, w.Reason)
		assert.Equal(t, w.Tokens, got.Tokens, w.Reason)
		assert.InDelta(t, w.CostUSD, got.CostUSD, 1e-12, w.Reason)
	}
}

func TestSpend_BashSplit(t *testing.T) {
	s := evset{}
	s.add("s1", 0, free("", 0, 0, 1000, 0))
	s.add("s1", sec, result("", "Bash", "grep foo", 300))
	s.add("s1", 2*sec, result("", "Bash", "go test ./x", 300))
	s.add("s1", 3*sec, pcall("", 600, 1000, 0, 0, 0))

	d := spendOf(s, factsOf(s), nil, nil)
	assert.Positive(t, d.Tags.BashRead)
	assert.Positive(t, d.Tags.BashOther)
	assert.InDelta(t, d.Tags.BashRead, d.Tags.BashOther, 1e-12) // the same size, the same prefix place

	c := Context(factsOf(s), s, nil, "")
	attachContextCosts(&c, d)
	var bash *GrowthRow
	for i := range c.Growth {
		if c.Growth[i].Source == "Bash" {
			bash = &c.Growth[i]
		} else {
			assert.Nil(t, c.Growth[i].Split, c.Growth[i].Source)
		}
	}
	require.NotNil(t, bash)
	require.Len(t, bash.Split, 2)
	assert.Equal(t, "code_read", bash.Split[0].Kind)
	assert.Equal(t, "other", bash.Split[1].Kind)
	assert.Equal(t, bash.Tokens, bash.Split[0].Tokens+bash.Split[1].Tokens)
	assert.Positive(t, bash.Split[0].Tokens)
	assert.Positive(t, bash.Split[1].Tokens)
	assert.InDelta(t, d.Tags.BashRead, bash.Split[0].CostUSD, 1e-12)
	assert.InDelta(t, d.Tags.BashOther, bash.Split[1].CostUSD, 1e-12)
	assert.InDelta(t, bash.CostUSD, bash.Split[0].CostUSD+bash.Split[1].CostUSD, 1e-12)
}

func TestSpend_WatchtowerTags(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 2000, 0, 0))
	s.add("s1", sec, result("", "mcp__watchtower-workbench__get_target", "", 130))
	s.add("s1", 2*sec, result("", "mcp__watchtower_workbench__list_asks", "", 130))
	s.add("s1", 3*sec, result("", "mcp__acme__search", "", -1)) // not measured: no share of the growth
	s.add("s1", 4*sec, pcall("", 100, 2000, 0, 0, 0))
	parts := []agentlogdb.AgentContextPart{
		part("s1", "", "tools", 500), part("s1", "", "skills", 1000), part("s1", "", "hooks", 500),
	}
	skills := []agentlogdb.AgentSkillListed{
		{SessionUUID: "s1", Skill: "watchtower-flow", Bytes: 300},
		{SessionUUID: "s1", Skill: "acme-skill", Bytes: 700},
	}

	d := spendOf(s, factsOf(s), parts, skills)
	// the hooks part (500) and the watchtower share of the skills part (300 of 1000)
	assert.InDelta(t, 800*(r.CacheWrite5m+r.CacheRead), d.Tags.WTBrief, 1e-12)
	assert.InDelta(t, 100*r.Input, d.Tags.WTTools, 1e-12)
	assert.InDelta(t, 100*r.Input, d.Categories.Work, 1e-12)
	assert.Zero(t, d.Tags.BashRead+d.Tags.BashOther)
}

func TestSpend_NoBaselineIsNotMeasured(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	first := pcall("", 0, 0, 1000, 0, 0)
	s.add("s1", 0, first)
	s.add("s1", sec, pcall("", 200, 1000, 0, 0, 0)) // +200 nothing stored explains: unmeasured
	d := spendOf(s, factsOf(s), nil, nil)

	// Final review I2: unmeasured growth is Not measured, never Instructions.
	assert.InDelta(t, first.CostUSD+1000*r.CacheRead+200*r.Input, d.Categories.NotMeasured, 1e-12)
	assert.Zero(t, d.Categories.Instructions)
	assert.Zero(t, d.Categories.Tooling)
	assert.Equal(t, int64(1000), cacheRow(d, "session_start").Tokens)
}

func TestSpend_Codex(t *testing.T) {
	s := evset{}
	e := agentlogdb.AgentReportEvent{Kind: "api_call", Name: "gpt-6-sol", Model: "gpt-6-sol", InputTokens: 1000, OutputTokens: 100}
	e.CostUSD, _ = pricing.CodexCost("gpt-6-sol", 1000, 100, 0, 0)
	s.add("c1", 0, e)
	sessions := []agentlogdb.AgentReportSession{{SessionUUID: "c1", Agent: agentlog.AgentCodex, Facts: true}}

	d := spendOf(s, sessions, nil, nil)
	r, ok := pricing.Rates("gpt-6-sol")
	require.True(t, ok)
	assert.InDelta(t, 1000*r.Input, d.Categories.NotMeasured, 1e-12)
	assert.InDelta(t, 100*r.Output, d.Categories.Output, 1e-12)
	assert.InDelta(t, e.CostUSD, catSum(d.Categories), 1e-12)
}

// One report over a Claude Code and an OpenCode session: each agent's stored
// model name is read by its own rule, so a provider's name in front of the id
// is a price for OpenCode only.
func TestSpend_ModelNamesPerAgent(t *testing.T) {
	call := func(model string, usd float64) agentlogdb.AgentReportEvent {
		return agentlogdb.AgentReportEvent{Kind: "api_call", Name: model, Model: model, OutputTokens: 100, CostUSD: usd}
	}
	s := evset{}
	s.add("c", 0, call(spendModel, 1))
	s.add("c", sec, call("anthropic/"+spendModel, 2))
	s.add("o", 0, call("anthropic/"+spendModel, 4))
	s.add("o", sec, call(spendModel, 8))
	s.add("o", 2*sec, call("ollama/"+spendModel, 16))
	sessions := []agentlogdb.AgentReportSession{{SessionUUID: "c", Agent: agentlog.AgentClaude, Facts: true},
		{SessionUUID: "o", Agent: "opencode", Facts: true}}

	d := spendOf(s, sessions, nil, nil)
	assert.InDelta(t, 1+4, d.Categories.Output, 1e-9)
	assert.InDelta(t, 2+8+16, d.Categories.NotMeasured, 1e-9)
	assert.InDelta(t, costOf(s), catSum(d.Categories), 1e-9)
}

func TestSpend_ZeroCostCall(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, free("", 0, 0, 1000, 0))
	s.add("s1", sec, result("", "Read", "a.go", 500))
	s.add("s1", 2*sec, free("", 0, 1000, 500, 0))   // no price: tokens move, $0
	s.add("s1", 3*sec, free("", 0, 0, 0, 0))        // no tokens at all
	s.add("s1", 4*sec, pcall("", 0, 1500, 0, 0, 0)) // the composition still holds the Read
	parts := []agentlogdb.AgentContextPart{part("s1", "", "tools", 1000)}

	d := spendOf(s, factsOf(s), parts, nil)
	for _, v := range []float64{d.Categories.Work, d.Categories.Tooling, d.Categories.Instructions, d.Categories.Output, d.Categories.NotMeasured} {
		assert.False(t, math.IsNaN(v) || math.IsInf(v, 0))
	}
	assert.InDelta(t, 1500*r.CacheRead, catSum(d.Categories), 1e-12)
	assert.Positive(t, d.Categories.Work)
	assert.Positive(t, d.Categories.Tooling)
	row := cacheRow(d, "session_start")
	assert.Equal(t, 1, row.Writes)
	assert.Zero(t, row.CostUSD)

	// a period of nothing but unpriced calls: zeros, no NaN
	z := evset{}
	z.add("z1", 0, free("", 0, 0, 0, 0))
	zd := spendOf(z, factsOf(z), nil, nil)
	assert.Zero(t, catSum(zd.Categories))
	assert.Empty(t, zd.CacheWrites)
}

func TestSpend_InterleavedLanes(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 1000, 0, 0))
	s.add("s1", sec, pcall("a1", 0, 0, 400, 0, 0))
	s.add("s1", 2*sec, result("", "Read", "a.go", 100))
	s.add("s1", 3*sec, result("a1", "Bash", "go test", 200))
	s.add("s1", 4*sec, pcall("", 100, 1000, 0, 0, 0))
	s.add("s1", 5*sec, pcall("a1", 200, 400, 0, 0, 0))
	parts := []agentlogdb.AgentContextPart{part("s1", "", "tools", 1000), part("s1", "a1", "system", 400)}

	d := spendOf(s, factsOf(s), parts, nil)
	assert.InDelta(t, 1400*(r.CacheWrite5m+r.CacheRead), d.Categories.Tooling, 1e-12)
	assert.InDelta(t, 300*r.Input, d.Categories.Work, 1e-12)
	assert.Zero(t, d.Categories.Instructions)
	assert.Equal(t, int64(1000), cacheRow(d, "session_start").Tokens)
	assert.Equal(t, int64(400), cacheRow(d, "subagent_start").Tokens)
	assert.InDelta(t, 200*r.Input, d.Tags.BashOther, 1e-12)
}

func TestSpend_UnknownModelIsNotMeasured(t *testing.T) {
	r := spendRates(t)
	unknown := func(in, read, w5 int64) agentlogdb.AgentReportEvent {
		return agentlogdb.AgentReportEvent{Kind: "api_call", Name: "acme-x", Model: "acme-x", InputTokens: in,
			CacheReadTokens: read, CacheWrite5mTokens: w5, CostUSD: 1.0, CostEstimated: true}
	}
	s := evset{}
	s.add("s1", 0, unknown(0, 0, 1000))
	s.add("s1", sec, result("", "Read", "a.go", 500))
	s.add("s1", 2*sec, unknown(0, 1000, 500))
	s.add("s1", 3*sec, pcall("", 0, 1500, 0, 0, 0))
	parts := []agentlogdb.AgentContextPart{part("s1", "", "tools", 1000)}

	d := spendOf(s, factsOf(s), parts, nil)
	assert.InDelta(t, 2.0, d.Categories.NotMeasured, 1e-12)
	assert.InDelta(t, 1000*r.CacheRead, d.Categories.Tooling, 1e-12)
	assert.InDelta(t, 500*r.CacheRead, d.Categories.Work, 1e-12)
	assert.Equal(t, int64(1000), cacheRow(d, "session_start").Tokens)
	assert.Zero(t, cacheRow(d, "session_start").CostUSD)
}

func TestContext_PartAndGrowthCost(t *testing.T) {
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 2000, 0, 100))
	s.add("s1", sec, result("", "Bash", "grep", 260))
	s.add("s1", 2*sec, result("", "Read", "a.go", 260))
	s.add("s1", 3*sec, pcall("", 300, 2000, 0, 0, 50))
	s.add("s1", 4*sec, pcall("a1", 0, 0, 800, 0, 10))
	parts := []agentlogdb.AgentContextPart{
		part("s1", "", "tools", 1000), part("s1", "", "instructions", 1000), part("s1", "a1", "system", 800),
	}
	c := Context(factsOf(s), s, parts, "")
	attachContextCosts(&c, Spend(factsOf(s), s, parts, nil, noBucket)[""])

	var sum float64
	for _, ps := range [][]PartShare{c.Baseline.Parts, c.SubagentBaseline.Parts} {
		for _, p := range ps {
			assert.Positive(t, p.CostUSD, p.Part)
			sum += p.CostUSD
		}
	}
	require.NotEmpty(t, c.Growth)
	for _, g := range c.Growth {
		assert.Positive(t, g.CostUSD, g.Source)
		sum += g.CostUSD
	}
	assert.LessOrEqual(t, sum, costOf(s)+1e-12)
	assert.Len(t, c.SubagentBaseline.Parts, 1)
}

// TestSpend_LinearInLaneLength grows one lane whose growth alternates the
// model's output and a Read, so no two neighbouring segments merge: the work
// charged per call must stay flat, so twice the calls cost twice the visits.
func TestSpend_LinearInLaneLength(t *testing.T) {
	visits := func(n int) int {
		s := evset{}
		s.add("s1", 0, pcall("", 0, 0, 1000, 0, 10))
		ctx := int64(1000)
		for i := 1; i <= n; i++ {
			at := time.Duration(i) * sec
			s.add("s1", at-sec/2, result("", "Read", "a.go", 360))
			s.add("s1", at, pcall("", 0, ctx, 100, 0, 10))
			ctx += 100
		}
		w := &spendWalk{wtShare: map[string]float64{}, key: func(_, _ string) string { return "" }, out: map[string]*DaySpend{}}
		w.session("s1", true, s["s1"])
		assert.InDelta(t, costOf(s), catSum(w.out[""].Categories), costOf(s)*1e-6)
		return w.visits
	}
	one, two := visits(5000), visits(10000)
	require.Positive(t, one)
	assert.LessOrEqual(t, float64(two), 2.1*float64(one), "visits 5k=%d 10k=%d", one, two)
}

// TestSpend_MixedTTLWriteReasons prices each reason's tokens where they sit.
// With mixed TTLs the 1-hour entries come before the 5-minute ones, so the
// written stretch is 1h first: the rewritten prefix falls in the 1-hour band,
// the new suffix in the rest of it and then the 5-minute band.
func TestSpend_MixedTTLWriteReasons(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 10000, 0, 0))
	s.add("s1", sec, pcall("", 0, 9000, 1000, 1500, 0)) // Δ 1500, write 2500: 1500 new_content, 1000 prefix_changed

	d := spendOf(s, factsOf(s), nil, nil)
	pc, nc := cacheRow(d, "prefix_changed"), cacheRow(d, "new_content")
	assert.Equal(t, int64(1000), pc.Tokens)
	assert.Equal(t, int64(1500), nc.Tokens)
	assert.InDelta(t, 1000*r.CacheWrite1h, pc.CostUSD, 1e-12)
	assert.InDelta(t, 500*r.CacheWrite1h+1000*r.CacheWrite5m, nc.CostUSD, 1e-12)
	assert.InDelta(t, 1000*r.CacheWrite5m+1500*r.CacheWrite1h, pc.CostUSD+nc.CostUSD, 1e-12)
}

// TestSpend_MixedTTLCategories: the 1-hour band comes first, so a baseline
// part sitting at the start of a written stretch is charged the 1-hour rate.
func TestSpend_MixedTTLCategories(t *testing.T) {
	r := spendRates(t)
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 1000, 1000, 0)) // tools 1000 then instructions 1000
	parts := []agentlogdb.AgentContextPart{part("s1", "", "tools", 1000), part("s1", "", "instructions", 1000)}

	d := spendOf(s, factsOf(s), parts, nil)
	assert.InDelta(t, 1000*r.CacheWrite1h, d.Categories.Tooling, 1e-12)
	assert.InDelta(t, 1000*r.CacheWrite5m, d.Categories.Instructions, 1e-12)
}

// TestSpend_RepeatedDropsStayFinite: many context drops without a
// compaction (100k, 1k, 100k, ...) keep every cost finite and summing.
func TestSpend_RepeatedDropsStayFinite(t *testing.T) {
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 1000, 0, 10))
	for i := 1; i <= 800; i++ {
		at := time.Duration(i) * sec
		s.add("s1", at-sec/2, result("", "Read", "a.go", 4000))
		if i%2 == 1 {
			s.add("s1", at, pcall("", 0, 1000, 99000, 0, 10))
		} else {
			s.add("s1", at, pcall("", 0, 1000, 0, 0, 10))
		}
	}
	d := spendOf(s, factsOf(s), nil, nil)
	for _, v := range []float64{d.Categories.Work, d.Categories.Instructions, d.Categories.Tooling,
		d.Categories.Output, d.Categories.NotMeasured, d.Tags.BashRead, d.Tags.BashOther} {
		require.False(t, math.IsNaN(v) || math.IsInf(v, 0))
	}
	for _, row := range d.CacheWrites {
		require.False(t, math.IsNaN(row.CostUSD) || math.IsInf(row.CostUSD, 0), row.Reason)
	}
	assert.InDelta(t, costOf(s), catSum(d.Categories), costOf(s)*1e-9)
}

// TestSpend_LinearAcrossCompactions: tool names change every compaction
// cycle, so a lane sees ever new kinds; the kinds of earlier cycles must not
// be priced again.
func TestSpend_LinearAcrossCompactions(t *testing.T) {
	visits := func(n int) int {
		s := evset{}
		s.add("s1", 0, pcall("", 0, 0, 1000, 0, 10))
		for i := 1; i <= n; i++ {
			at := time.Duration(4*i) * sec
			s.add("s1", at, compaction(500))
			s.add("s1", at+sec, pcall("", 0, 0, 500, 0, 10))
			s.add("s1", at+2*sec, result("", fmt.Sprintf("tool_%d", i), "x", 400))
			s.add("s1", at+3*sec, pcall("", 0, 500, 100, 0, 10))
		}
		w := &spendWalk{wtShare: map[string]float64{}, key: func(_, _ string) string { return "" }, out: map[string]*DaySpend{}}
		w.session("s1", true, s["s1"])
		assert.InDelta(t, costOf(s), catSum(w.out[""].Categories), costOf(s)*1e-9)
		return w.visits
	}
	one, two := visits(2000), visits(4000)
	require.Positive(t, one)
	assert.LessOrEqual(t, float64(two), 2.1*float64(one), "visits 2k=%d 4k=%d", one, two)
}

// TestSpend_ZeroContextAgreesWithContext: a call with no context measured is
// not a step of the lane in either walk, so contexts 1000, 0, 1500 grow by 500
// in both, and Spend's Bash tokens are Context's Bash row.
func TestSpend_ZeroContextAgreesWithContext(t *testing.T) {
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 1000, 0, 10))
	s.add("s1", sec, result("", "Bash", "grep foo", 2000))
	s.add("s1", 2*sec, pcall("", 0, 0, 0, 0, 5)) // no context measured
	s.add("s1", 3*sec, pcall("", 0, 1000, 500, 0, 0))

	c := Context(factsOf(s), s, nil, "")
	var total, bash int64
	for _, g := range c.Growth {
		total += g.Tokens
		if g.Source == "Bash" {
			bash = g.Tokens
		}
	}
	assert.Equal(t, int64(500), total)
	d := spendOf(s, factsOf(s), nil, nil)
	assert.Positive(t, bash)
	assert.Equal(t, bash, d.bashTokens[0]+d.bashTokens[1])
	assert.InDelta(t, costOf(s), catSum(d.Categories), 1e-12)
}

// One walk serves both readers: the context block's total is the sum of the
// per-session walk over the measured sessions, the same as Spend over them;
// a Codex session is walked for the hints but left out of the total.
func TestWalkSpend_TotalIsSpendOfMeasured(t *testing.T) {
	s := evset{}
	s.add("s1", 0, ownerTurn())
	s.add("s1", sec, pcall("", 0, 0, 3000, 0, 200))
	s.add("s1", 2*sec, result("", "Bash", "cat a.go", 2000))
	s.add("s1", 3*sec, pcall("", 100, 3000, 800, 0, 50))
	s.add("s1", 6*sec, compaction(700))
	s.add("s1", 7*sec, pcall("", 0, 1000, 1200, 0, 10))
	s.add("s2", 0, pcall("", 900, 0, 0, 0, 100))
	s.add("s2", 10*time.Minute, pcall("", 0, 0, 1500, 0, 0))
	s.add("cx", 0, pcall("", 900, 0, 0, 0, 100))
	measured := []agentlogdb.AgentReportSession{
		{SessionUUID: "s1", Agent: agentlog.AgentClaude, Facts: true},
		{SessionUUID: "s2", Agent: agentlog.AgentClaude, Facts: true},
	}
	all := []agentlogdb.AgentReportSession{measured[0], measured[1], {SessionUUID: "cx", Agent: agentlog.AgentCodex, Facts: true}}
	parts := []agentlogdb.AgentContextPart{part("s1", "", "system", 1000), part("s1", "", "instructions", 1500)}

	total, _, by := walkSpend(all, s, parts, nil, time.Time{}, time.Time{})
	want := Spend(measured, s, parts, nil, noBucket)[""]
	require.NotNil(t, total)
	assert.Contains(t, by, "cx", "the hints read the Codex session")
	assert.InDelta(t, catSum(want.Categories), catSum(total.Categories), 1e-9)
	assert.InDelta(t, want.Categories.Work, total.Categories.Work, 1e-9)
	assert.InDelta(t, want.Categories.NotMeasured, total.Categories.NotMeasured, 1e-9)
	assert.InDelta(t, want.Tags.BashRead, total.Tags.BashRead, 1e-9)
	assert.Equal(t, want.bashTokens, total.bashTokens)
	assert.Equal(t, len(want.partUSD), len(total.partUSD))
	for k, v := range want.partUSD {
		assert.InDelta(t, v, total.partUSD[k], 1e-9, k.part)
	}
	for k, v := range want.sourceUSD {
		assert.InDelta(t, v, total.sourceUSD[k], 1e-9, k)
	}
	require.Len(t, total.CacheWrites, len(want.CacheWrites))
	for i, r := range want.CacheWrites {
		assert.Equal(t, r.Reason, total.CacheWrites[i].Reason)
		assert.Equal(t, r.Writes, total.CacheWrites[i].Writes)
		assert.InDelta(t, r.CostUSD, total.CacheWrites[i].CostUSD, 1e-9)
	}
}

// #3171 meets the spend walk: a subagent's late listings, kept thinking and
// measured inserts get their cost from the same split as the context block —
// the late listings priced to the subagent baseline's part, every new growth
// source to its row — and the categories still sum to the stored cost.
func TestSpend_ContextInsertsAndLateBaseline(t *testing.T) {
	s := evset{}
	s.add("s1", 0, pcall("", 0, 0, 2000, 0, 100))
	s.add("s1", sec, pcall("a1", 0, 0, 2000, 0, 50)) // 1000 bytes of parts: 2 tokens a byte
	late := pcall("a1", 0, 2000, 1000, 0, 40)        // +1000: 800 agents listing (late baseline) + 200 model
	late.Inserts = map[string]int64{"agents": 400}
	late.ThinkingTokens = 20
	s.add("s1", 2*sec, late)
	next := pcall("a1", 0, 3000, 500, 0, 10) // +500: 20 model, 20 thinking, 200 instructions, 100 tool_lists, 160 unmeasured
	next.Inserts = map[string]int64{"instructions": 100, "mcp": 50}
	next.ThinkingKept = true
	s.add("s1", 3*sec, next)
	parts := []agentlogdb.AgentContextPart{
		part("s1", "", "tools", 1000), part("s1", "a1", "instructions", 600), part("s1", "a1", "tools", 400),
	}
	c := Context(factsOf(s), s, parts, "")
	d := spendOf(s, factsOf(s), parts, nil)
	attachContextCosts(&c, d)

	assert.InDelta(t, costOf(s), catSum(d.Categories), 1e-9)
	subParts := map[string]float64{}
	for _, p := range c.SubagentBaseline.Parts {
		subParts[p.Part] = p.CostUSD
	}
	assert.Positive(t, subParts["agents"], "the late listing is priced to the subagent's agents part")
	growth := map[string]float64{}
	for _, g := range c.Growth {
		growth[g.Source] = g.CostUSD
	}
	for _, src := range []string{GrowthModel, GrowthThinking, GrowthInstructions, GrowthToolLists, GrowthUnmeasured} {
		assert.Positive(t, growth[src], src)
	}
	assert.Positive(t, d.Categories.Tooling)
	// Final review I2: the unmeasured growth is Not measured in the money
	// split too (the only Not measured tokens here), never Instructions.
	assert.InDelta(t, growth[GrowthUnmeasured], d.Categories.NotMeasured, 1e-9)
}
