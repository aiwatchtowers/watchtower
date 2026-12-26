package agentreport

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/harness"
	"watchtower/internal/pricing"
)

// codeReadPrograms are the shell programs whose Bash results count as code
// read through the shell (bash_read): a Read, Grep or Glob would do it.
var codeReadPrograms = []string{"cat", "sed", "head", "tail", "grep", "rg", "find", "ls", "wc", "awk"}

// wtToolPrefixes name Watchtower's own workbench tools (wt_tools).
var wtToolPrefixes = []string{"mcp__watchtower-workbench__", "mcp__watchtower_workbench__"}

const (
	// newContentSlack is how far a cache write may exceed the growth and
	// still count as new content only.
	newContentSlack = 0.05
	pause5m         = 5 * time.Minute // a gap above it lets the 5-minute cache expire
	pause1h         = time.Hour       // a gap above it lets the 1-hour cache expire
)

// Cache-write reasons, in CacheWrites order.
const (
	reasonSessionStart = iota
	reasonSubagentStart
	reasonAfterCompaction
	reasonPause1h
	reasonPause5m
	reasonNewContent
	reasonPrefixChanged
	numReasons
)

var cacheWriteReasons = [numReasons]string{"session_start", "subagent_start", "after_compaction", "pause_1h",
	"pause_5m", "new_content", "prefix_changed"}

// SpendCategories is where a period's cost went, in USD; they sum to the
// period's stored cost_usd.
type SpendCategories struct {
	Work         float64 `json:"work"`
	Instructions float64 `json:"instructions"`
	Tooling      float64 `json:"tooling"`
	Output       float64 `json:"output"`
	NotMeasured  float64 `json:"not_measured"`
}

// CacheWriteRow is the cache writes of one reason: how many calls wrote for
// it, the tokens written and what they cost.
type CacheWriteRow struct {
	Reason  string  `json:"reason"`
	Writes  int     `json:"writes"`
	Tokens  int64   `json:"tokens"`
	CostUSD float64 `json:"cost_usd"`
}

// SpendTags are parts of the categories, in USD: Watchtower's workbench tools
// (Work) and brief (hooks and watchtower-* skills, Instructions), and Bash
// results that read code (bash_read) or did anything else (Work).
type SpendTags struct {
	WTTools, WTBrief, BashRead, BashOther float64
}

// DaySpend is the spend of one bucket (a day, a session, a period).
type DaySpend struct {
	Categories  SpendCategories
	Tags        SpendTags
	CacheWrites []CacheWriteRow // reasons with a write, in cacheWriteReasons order

	partUSD    map[partKey]float64 // per baseline part, main lane vs subagent lanes
	sourceUSD  map[string]float64  // per growth source (a tool name or a Growth* source)
	bashTokens [2]int64            // the Bash growth tokens over the whole session (as Context's Bash row): code_read, other
	writes     [numReasons]CacheWriteRow
	period     periodSpend // the calls inside the walk's window only (the hints C4–C5)
}

// periodSpend is what the hints C4–C5 read of a bucket: its calls inside the
// walk's window, so a session that started before the period counts only
// what it spent in it.
type periodSpend struct {
	agent    string              // the session's agent (C4's advice)
	bashRead float64             // as Tags.BashRead
	writes   [numReasons]float64 // as writes[i].CostUSD
	atRead   [numReasons]float64 // each reason's written tokens priced at the cache-read rate
}

type partKey struct {
	sub  bool // a subagent lane's part
	part string
}

type spendCat uint8

const (
	catWork spendCat = iota
	catInstructions
	catTooling
	catNotMeasured
)

type spendTag uint8

const (
	tagNone spendTag = iota
	tagWTTools
	tagWTBrief
	tagBashRead
	tagBashOther
)

// writeOrder is the reasons in their place in a call's written stretch: only
// a split call has two, its rewritten prefix before its new content.
var writeOrder = [...]int{reasonPrefixChanged, reasonSessionStart, reasonSubagentStart, reasonAfterCompaction,
	reasonPause1h, reasonPause5m, reasonNewContent}

// seg is one stretch of a lane's context, in send order.
type seg struct {
	cat    spendCat
	tag    spendTag
	part   string // the baseline part it came from, else ""
	source string // the growth source it came from, else ""
	tokens float64
}

// partOrder is Claude Code's send order of the baseline parts; a part not
// listed goes after them as Instructions.
var partOrder = []struct {
	part string
	cat  spendCat
}{
	{"system", catTooling}, {"tools", catTooling}, {"mcp", catTooling}, {"deferred_tools", catTooling}, {"agents", catTooling},
	{"instructions", catInstructions}, {"skills", catInstructions}, {"hooks", catInstructions}, {"other", catInstructions},
}

// segKind is a segment without its size; neighbouring segments of one kind
// merge.
type segKind struct {
	cat          spendCat
	tag          spendTag
	part, source string
}

// composition is a lane's context as ordered segments, kept per kind so a
// call is priced in O(kinds · log segments) rather than O(segments): each
// kind holds its segments' start positions, its own tokens before each and
// their lengths. Positions and lengths are stored units, actual tokens are
// stored × scale, so scaling the whole context down is O(1).
type composition struct {
	kinds []*kindRun
	index map[segKind]int
	total float64 // stored units
	scale float64
	last  int // the kind of the last segment, -1 = none
}

type kindRun struct {
	kind           segKind
	pos, cum, lens []float64
}

func (c *composition) reset() {
	if c.index == nil {
		c.index = map[segKind]int{}
	}
	c.kinds = c.kinds[:0] // a compaction drops every kind, so later calls never price them
	clear(c.index)
	c.total, c.scale, c.last = 0, 1, -1
}

// add appends s, merged into the last segment when it is the same kind.
func (c *composition) add(s seg) {
	if s.tokens <= 0 {
		return
	}
	k := segKind{cat: s.cat, tag: s.tag, part: s.part, source: s.source}
	i, ok := c.index[k]
	if !ok {
		i = len(c.kinds)
		c.index[k] = i
		c.kinds = append(c.kinds, &kindRun{kind: k})
	}
	r, st := c.kinds[i], s.tokens/c.scale
	if i == c.last {
		r.lens[len(r.lens)-1] += st
	} else {
		var before float64
		if n := len(r.pos); n > 0 {
			before = r.cum[n-1] + r.lens[n-1]
		}
		r.pos, r.cum, r.lens = append(r.pos, c.total), append(r.cum, before), append(r.lens, st)
		c.last = i
	}
	c.total += st
}

// fit makes the composition sum to ctx (> 0): a shortfall of half a token or
// more is added as rest, anything else is scaled.
func (c *composition) fit(ctx float64, rest spendCat) {
	switch sum := c.total * c.scale; {
	case ctx-sum >= 0.5:
		c.add(seg{cat: rest, tokens: ctx - sum})
	case sum > 0:
		c.scale *= ctx / sum
		if c.scale < minScale {
			c.rebase()
		}
	}
}

// minScale is how far scale may shrink before rebase: growth is stored as
// tokens / scale, so repeated drops without a compaction would overflow.
const minScale = 1e-100

// rebase folds scale into the stored values, so scale is 1 again. Rare: it
// takes ~100 decades of drops.
func (c *composition) rebase() {
	for _, r := range c.kinds {
		for i := range r.pos {
			r.pos[i] *= c.scale
			r.cum[i] *= c.scale
			r.lens[i] *= c.scale
		}
	}
	c.total *= c.scale
	c.scale = 1
}

// below is r's actual tokens in the first x actual tokens of the context.
func (c *composition) below(r *kindRun, x float64) float64 {
	x /= c.scale
	n, _ := slices.BinarySearch(r.pos, x) // the segments starting before x
	if n == 0 {
		return 0
	}
	j := n - 1
	return (r.cum[j] + min(x-r.pos[j], r.lens[j])) * c.scale
}

type spendLane struct {
	ls        laneState
	base      []seg // the baseline parts' segments, kept for a compaction
	comp      composition
	measured  bool  // the lane has baseline parts
	compacted bool  // a compaction since the previous call
	post      int64 // its post_tokens (0 = not measured)
	pauses    bool  // a pause lets its cache expire (pauseExpires)
}

type spendWalk struct {
	partsFor map[string][]laneParts
	wtShare  map[string]float64 // per session: the watchtower-* share of the skill listing's bytes
	key      func(sid, ts string) string
	out      map[string]*DaySpend
	amounts  []float64 // charge's scratch: one amount per segment kind
	visits   int       // segment kinds priced, for the scaling test
	from, to time.Time // the window DaySpend.period counts (zero = open)
	// listed is harness.AnalyticsReport.ListPriceModel of the agent whose
	// session is walked.
	listed func(model string) string
}

// Spend splits the sessions' stored cost by category and cache-write reason,
// keyed by bucket(call.ts) (the pane passes one bucket, the daily rollup a
// local day). Per lane, a composition of the context is kept as ordered
// segments: the baseline parts at the first call (else Not measured), then
// one segment per growth source (splitGrowth). A call's cache reads are
// charged to the first segments, its cache writes to the next, the rest at
// the input rate, its output to Output; the amounts are scaled to the call's
// cost_usd, so the categories always sum to the stored cost. A model with no
// rates puts the call's whole cost in Not measured; an agent that stores its
// models under other names than the price tables says which is which
// (harness.AnalyticsReport.ListPriceModel).
func Spend(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, bucket func(ts string) string) map[string]*DaySpend {
	return spendWalkOf(sessions, events, parts, skills, func(_, ts string) string { return bucket(ts) }, time.Time{}, time.Time{})
}

// SpendBySession is Spend keyed by session uuid.
func SpendBySession(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed) map[string]*DaySpend {
	return spendWalkOf(sessions, events, parts, skills, func(sid, _ string) string { return sid }, time.Time{}, time.Time{})
}

// walkSpend is the one spend walk of a report: every session keyed by uuid,
// counting the calls in [from, to] only (zero = open; earlier calls only
// rebuild the context), for the hints C4–C5, which read any agent's
// session (a Codex rollout too: its Bash results and cache writes are in its
// events) but an old-format one (parser v1: its events miss what they need).
// The context block's costs (total) are the sum over the sessions it measures
// (contextMeasured), so a Codex session's context stays Not measured; all is
// the sum over every session, old-format ones included, so its categories add
// up to the sessions' stored cost (the report's spend block).
func walkSpend(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, from, to time.Time) (total, all *DaySpend, by map[string]*DaySpend) {
	by = spendWalkOf(sessions, events, parts, skills, func(sid, _ string) string { return sid }, from, to)
	all = newDaySpend()
	for _, s := range sessions {
		d := by[s.SessionUUID]
		if d == nil {
			continue
		}
		all.add(d)
		if contextMeasured(s) {
			if total == nil {
				total = newDaySpend()
			}
			total.add(d)
		}
	}
	all.finish()
	if total != nil {
		total.finish()
	}
	for _, s := range sessions {
		if s.OldFormat {
			delete(by, s.SessionUUID)
		} else if d := by[s.SessionUUID]; d != nil {
			d.period.agent = s.Agent
		}
	}
	return total, all, by
}

func spendWalkOf(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, key func(sid, ts string) string,
	from, to time.Time) map[string]*DaySpend {
	w := &spendWalk{partsFor: groupParts(parts), wtShare: wtShares(skills), key: key, out: map[string]*DaySpend{}, from: from, to: to}
	for _, s := range sessions {
		w.listed = reportRow(s.Agent).ListPriceModel
		w.session(s.SessionUUID, pauseExpires(s.Agent), events[s.SessionUUID])
	}
	for _, d := range w.out {
		d.finish()
	}
	return w.out
}

func newDaySpend() *DaySpend {
	d := &DaySpend{partUSD: map[partKey]float64{}, sourceUSD: map[string]float64{}}
	for i := range d.writes {
		d.writes[i].Reason = cacheWriteReasons[i]
	}
	return d
}

// finish lists the reasons with a write in CacheWrites.
func (d *DaySpend) finish() {
	d.CacheWrites = []CacheWriteRow{}
	for _, r := range d.writes {
		if r.Writes > 0 {
			d.CacheWrites = append(d.CacheWrites, r)
		}
	}
}

// add sums o into d (CacheWrites is rebuilt by finish).
func (d *DaySpend) add(o *DaySpend) {
	c, oc := &d.Categories, o.Categories
	c.Work, c.Instructions, c.Tooling = c.Work+oc.Work, c.Instructions+oc.Instructions, c.Tooling+oc.Tooling
	c.Output, c.NotMeasured = c.Output+oc.Output, c.NotMeasured+oc.NotMeasured
	t, ot := &d.Tags, o.Tags
	t.WTTools, t.WTBrief, t.BashRead, t.BashOther = t.WTTools+ot.WTTools, t.WTBrief+ot.WTBrief, t.BashRead+ot.BashRead, t.BashOther+ot.BashOther
	for k, v := range o.partUSD {
		d.partUSD[k] += v
	}
	for k, v := range o.sourceUSD {
		d.sourceUSD[k] += v
	}
	for i := range d.bashTokens {
		d.bashTokens[i] += o.bashTokens[i]
	}
	for i := range d.writes {
		d.writes[i].Writes += o.writes[i].Writes
		d.writes[i].Tokens += o.writes[i].Tokens
		d.writes[i].CostUSD += o.writes[i].CostUSD
		d.period.writes[i] += o.period.writes[i]
		d.period.atRead[i] += o.period.atRead[i]
	}
	d.period.bashRead += o.period.bashRead
}

// inWindow says whether a call at ts counts in the period part (a ts that
// does not parse does).
func (w *spendWalk) inWindow(ts string) bool {
	return agentlogdb.InWindow(ts, w.from, w.to) // the rule AgentCostAll counts by
}

// wtShares is, per session, the share of the skill listing's bytes that
// lists skills named watchtower-*.
func wtShares(skills []agentlogdb.AgentSkillListed) map[string]float64 {
	all, wt := map[string]int64{}, map[string]int64{}
	for _, s := range skills {
		b := max(s.Bytes, 0)
		all[s.SessionUUID] += b
		if strings.HasPrefix(s.Skill, "watchtower-") {
			wt[s.SessionUUID] += b
		}
	}
	out := map[string]float64{}
	for sid, b := range wt {
		if all[sid] > 0 {
			out[sid] = float64(b) / float64(all[sid])
		}
	}
	return out
}

func (w *spendWalk) day(sid, ts string) *DaySpend {
	k := w.key(sid, ts)
	d := w.out[k]
	if d == nil {
		d = newDaySpend()
		w.out[k] = d
	}
	return d
}

// pauseExpires says whether a pause lets the agent's cache expire on the
// Anthropic TTLs (pause_5m, pause_1h): not for an agent whose provider keeps
// its cache on rules of its own (harness.AnalyticsReport.PauseKeepsCache), so
// its writes after a pause are not re-writes.
func pauseExpires(agent string) bool { return !reportRow(agent).PauseKeepsCache }

// reportRow is agent's row of the report's rules ("" = the default agent, a
// session from before agents were stored); the zero row for an agent no
// module registers.
func reportRow(agent string) harness.AnalyticsReport {
	h, err := harness.Resolve(harness.ID(agent), nil)
	if err != nil {
		return harness.AnalyticsReport{}
	}
	if a, ok := harness.As[harness.Analytics](h); ok {
		return a.AnalyticsReport()
	}
	return harness.AnalyticsReport{}
}

func (w *spendWalk) session(sid string, pauses bool, evs []agentlogdb.AgentReportEvent) {
	lanes := map[string]*spendLane{}
	for _, e := range evs {
		ln := lanes[e.AgentID]
		if ln == nil {
			ln = &spendLane{pauses: pauses}
			lanes[e.AgentID] = ln
		}
		switch e.Kind {
		case "api_call":
			w.call(sid, ln, e)
		case "tool":
			if ln.ls.calls > 0 { // as contextAcc.tool: a result before the lane's first call is in its baseline
				it := gapItem{name: e.Name, target: e.Target, bytes: -1, src: -1, read: -1}
				if e.ResultBytes != nil {
					it.bytes = max(*e.ResultBytes, 0)
				}
				ln.ls.gap = append(ln.ls.gap, it)
			}
		case "owner_turn":
			if e.Trigger == "owner" || e.Trigger == "" {
				ln.ls.owner = true
			}
		case "compaction":
			ln.compacted, ln.post = true, 0
			if e.PostTokens != nil {
				ln.post = max(*e.PostTokens, 0)
			}
		}
	}
}

// call moves the lane's composition to the call's context and charges it.
func (w *spendWalk) call(sid string, ln *spendLane, e agentlogdb.AgentReportEvent) {
	d := w.day(sid, e.TS)
	ctx := ctxTokens(e)
	if ctx <= 0 { // no context measured: the composition stays, only the output is charged
		w.charge(d, e, nil, [numReasons]int64{})
		return
	}
	write := e.CacheWrite5mTokens + e.CacheWrite1hTokens
	var reasons [numReasons]int64
	if ln.ls.calls == 0 {
		ln.ls.perToken = tokensPerByte(w.partsFor[sid], e.AgentID, ctx)
		ln.base = w.baseline(sid, e.AgentID, ln.ls.perToken)
		ln.measured = len(ln.base) > 0
		ln.comp.reset()
		for _, s := range ln.base {
			ln.comp.add(s)
		}
		if e.AgentID == "" {
			reasons[reasonSessionStart] = write
		} else {
			reasons[reasonSubagentStart] = write
		}
	} else {
		delta := ctx - ctxTokens(ln.ls.prev)
		growth := splitGrowth(sid, w.partsFor[sid], &ln.ls, e)
		if ln.ls.calls == 1 && len(ln.ls.late) > 0 { // a sub-agent's startup listings join its baseline (as in Context)
			late := map[string]int64{}
			for _, p := range ln.ls.late {
				late[p.Part] += max(p.Bytes, 0)
			}
			segs := w.partSegs(sid, late, ln.ls.perToken)
			ln.base = append(ln.base, segs...)
			if !ln.compacted {
				for _, s := range segs {
					ln.comp.add(s)
				}
			}
		}
		for _, p := range growth {
			// Every Bash growth, in the window or before it: the split
			// divides its parent row's tokens, which Context measures over
			// the whole session.
			if p.tool != nil && p.tool.name == "Bash" {
				d.bashTokens[bashKind(p.tool.target)] += p.tokens
			}
		}
		if ln.compacted {
			ln.comp.reset()
			for _, s := range ln.base {
				ln.comp.add(s)
			}
			ln.comp.add(seg{cat: catWork, tokens: float64(ln.post)})
			reasons[reasonAfterCompaction] = write
		} else {
			for _, p := range growth { // a drop (delta < 0) is scaled by fit below
				if p.tokens > 0 {
					ln.comp.add(growthSeg(p))
				}
			}
			switch gap := tsGap(ln.ls.prev.TS, e.TS); {
			case ln.pauses && gap > pause1h:
				reasons[reasonPause1h] = write
			case ln.pauses && gap > pause5m:
				reasons[reasonPause5m] = write
			case float64(write) <= float64(delta)*(1+newContentSlack):
				reasons[reasonNewContent] = write
			default:
				fresh := min(max(delta, 0), write)
				reasons[reasonNewContent], reasons[reasonPrefixChanged] = fresh, write-fresh
			}
		}
	}
	rest := catWork
	if !ln.measured {
		rest = catNotMeasured
	}
	ln.comp.fit(float64(ctx), rest)
	w.charge(d, e, &ln.comp, reasons)
	ln.ls.prev, ln.ls.owner, ln.ls.gap = e, false, ln.ls.gap[:0]
	ln.ls.calls++
	ln.compacted, ln.post = false, 0
}

// baseline is a lane's baseline parts as segments in send order, converted
// at perToken; nil when the lane has no parts.
func (w *spendWalk) baseline(sid, agent string, perToken float64) []seg {
	var lp *laneParts
	for i := range w.partsFor[sid] {
		if w.partsFor[sid][i].agent == agent {
			lp = &w.partsFor[sid][i]
			break
		}
	}
	if lp == nil {
		return nil
	}
	bytes := map[string]int64{}
	for _, p := range lp.parts {
		bytes[p.Part] += max(p.Bytes, 0)
	}
	return w.partSegs(sid, bytes, perToken)
}

// partSegs is baseline parts (bytes per part, consumed) as segments in send
// order, converted at perToken.
func (w *spendWalk) partSegs(sid string, bytes map[string]int64, perToken float64) []seg {
	var out []seg
	add := func(part string, cat spendCat) {
		t := float64(bytes[part]) * perToken
		delete(bytes, part)
		if t <= 0 {
			return
		}
		tag := tagNone
		switch part {
		case "hooks":
			tag = tagWTBrief
		case "skills":
			if share := w.wtShare[sid]; share > 0 {
				out = append(out, seg{cat: cat, tag: tagWTBrief, part: part, tokens: t * share})
				t *= 1 - share
			}
		}
		if t > 0 {
			out = append(out, seg{cat: cat, tag: tag, part: part, tokens: t})
		}
	}
	for _, p := range partOrder {
		add(p.part, p.cat)
	}
	for _, p := range slices.Sorted(maps.Keys(bytes)) {
		add(p, catInstructions)
	}
	return out
}

// growthSeg is one growth source's segment: a tool result, the model's
// output, its kept thinking and the owner's turn are Work, the tool listings
// Tooling, every other insert (instructions, hooks, notifications, reminders)
// Instructions, and the unmeasured rest (growth no stored size explains)
// Not measured, as the context block labels it.
func growthSeg(p growthPart) seg {
	s := seg{cat: catWork, source: p.source, tokens: float64(p.tokens)}
	switch {
	case p.tool != nil && isWTTool(p.tool.name):
		s.tag = tagWTTools
	case p.tool != nil && p.tool.name == "Bash":
		s.tag = tagBashRead
		if bashKind(p.tool.target) == 1 {
			s.tag = tagBashOther
		}
	case p.tool != nil, p.source == GrowthModel, p.source == GrowthThinking, p.source == GrowthOwner:
	case p.source == GrowthToolLists:
		s.cat = catTooling
	case p.source == GrowthUnmeasured:
		s.cat = catNotMeasured
	default:
		s.cat = catInstructions
	}
	return s
}

// charge adds one call's cost to d (see Spend) and its cache writes to the
// reasons' rows.
//
// A call outside the walk's window [from, to] is not charged: the calls
// before it only rebuild the context (call keeps the composition), so the
// categories, the tags and the cache writes count the window's calls, the
// same calls as the report's totals (assemble).
func (w *spendWalk) charge(d *DaySpend, e agentlogdb.AgentReportEvent, c *composition, reasons [numReasons]int64) {
	if !w.inWindow(e.TS) {
		return
	}
	for i, t := range reasons {
		if t > 0 {
			d.writes[i].Writes++
			d.writes[i].Tokens += t
		}
	}
	cost := e.CostUSD
	if cost == 0 {
		return
	}
	model := cmp.Or(e.Model, e.Name)
	if w.listed != nil {
		model = w.listed(model)
	}
	r, known := pricing.Rates(model)
	// A count or a cost below zero is no answer's usage: split by it, a part
	// would be negative and the others above the call's cost.
	if !known || min(cost, float64(min(e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWrite5mTokens, e.CacheWrite1hTokens))) < 0 {
		d.Categories.NotMeasured += cost
		return
	}
	cr := float64(e.CacheReadTokens)
	// With mixed TTLs, Anthropic requires the 1-hour cache entries before the
	// 5-minute ones in the prompt (prompt caching, "Mixing different TTLs"),
	// so the written stretch is 1h first, then 5m.
	h1 := cr + float64(e.CacheWrite1hTokens)
	m5 := h1 + float64(e.CacheWrite5mTokens)
	edges := [...]float64{cr, h1, m5, math.Inf(1)}
	rates := [...]float64{r.CacheRead, r.CacheWrite1h, r.CacheWrite5m, r.Input}
	var kinds []*kindRun
	if c != nil {
		kinds = c.kinds
	}
	amounts := slices.Grow(w.amounts[:0], len(kinds))[:len(kinds)]
	clear(amounts)
	w.amounts = amounts
	var raw float64
	for i, k := range kinds {
		w.visits++
		if len(k.pos) == 0 {
			continue
		}
		var lo float64
		for b, end := range edges {
			hi := c.below(k, end)
			amounts[i] += (hi - lo) * rates[b]
			lo = hi
		}
		raw += amounts[i]
	}
	out := float64(e.OutputTokens) * r.Output
	raw += out
	if raw <= 0 { // priced, but nothing to weigh it by
		d.Categories.NotMeasured += cost
		return
	}
	f := cost / raw
	for i, k := range kinds {
		s, v := k.kind, amounts[i]*f
		switch s.cat {
		case catWork:
			d.Categories.Work += v
		case catInstructions:
			d.Categories.Instructions += v
		case catTooling:
			d.Categories.Tooling += v
		case catNotMeasured:
			d.Categories.NotMeasured += v
		}
		switch s.tag {
		case tagNone:
		case tagWTTools:
			d.Tags.WTTools += v
		case tagWTBrief:
			d.Tags.WTBrief += v
		case tagBashRead:
			d.Tags.BashRead += v
			d.period.bashRead += v
		case tagBashOther:
			d.Tags.BashOther += v
		}
		if s.part != "" {
			d.partUSD[partKey{sub: e.AgentID != "", part: s.part}] += v
		}
		if s.source != "" {
			d.sourceUSD[s.source] += v
		}
	}
	d.Categories.Output += out * f
	// Each reason's writes are priced where they sit in the written stretch
	// [cr, m5) — a rewritten prefix before the new suffix — against the same
	// 1-hour then 5-minute bands as the categories.
	pos := cr
	for _, i := range writeOrder {
		t := float64(reasons[i])
		if t <= 0 {
			continue
		}
		o1 := max(min(pos+t, h1)-max(pos, cr), 0)
		o5 := max(min(pos+t, m5)-max(pos, h1), 0)
		v := (o1*r.CacheWrite1h + o5*r.CacheWrite5m) * f
		d.writes[i].CostUSD += v
		d.period.writes[i] += v
		d.period.atRead[i] += (o1 + o5) * r.CacheRead * f
		pos += t
	}
}

// rewrites is what the period's cache writes after a pause or a compaction
// cost (reasons pause_5m, pause_1h, after_compaction) and how much less they
// would have cost read from the cache instead.
func (d *DaySpend) rewrites() (cost, save float64) {
	for _, i := range [...]int{reasonPause5m, reasonPause1h, reasonAfterCompaction} {
		cost += d.period.writes[i]
		save += d.period.writes[i] - d.period.atRead[i]
	}
	return cost, save
}

// pauseRewrites is the period's pause_5m and pause_1h write cost.
func (d *DaySpend) pauseRewrites() float64 {
	return d.period.writes[reasonPause5m] + d.period.writes[reasonPause1h]
}

// bashKind is 0 (code_read) for a Bash target whose program is in
// codeReadPrograms, else 1 (other).
func bashKind(target string) int {
	if f := strings.Fields(target); len(f) > 0 && slices.Contains(codeReadPrograms, f[0]) {
		return 0
	}
	return 1
}

func isWTTool(name string) bool {
	for _, p := range wtToolPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// tsGap is b − a, 0 when either does not parse.
func tsGap(a, b string) time.Duration {
	ta, err := time.Parse(time.RFC3339Nano, a)
	if err != nil {
		return 0
	}
	tb, err := time.Parse(time.RFC3339Nano, b)
	if err != nil {
		return 0
	}
	return tb.Sub(ta)
}

// attachContextCosts gives the context block's baseline parts and growth rows
// their cost from the walk of the same sessions (d; nil = none), and the Bash
// row its split into code_read and other (tokens in the walk's proportion).
func attachContextCosts(c *ContextReport, d *DaySpend) {
	if d == nil {
		return
	}
	for i := range c.Baseline.Parts {
		c.Baseline.Parts[i].CostUSD = d.partUSD[partKey{part: c.Baseline.Parts[i].Part}]
	}
	for i := range c.SubagentBaseline.Parts {
		c.SubagentBaseline.Parts[i].CostUSD = d.partUSD[partKey{sub: true, part: c.SubagentBaseline.Parts[i].Part}]
	}
	for i := range c.Growth {
		g := &c.Growth[i]
		g.CostUSD = d.sourceUSD[g.Source]
		if g.Source != "Bash" {
			continue
		}
		var read int64
		if all := d.bashTokens[0] + d.bashTokens[1]; all > 0 {
			read = int64(math.Round(float64(g.Tokens) * float64(d.bashTokens[0]) / float64(all)))
		}
		g.Split = []GrowthSplit{
			{Kind: "code_read", Tokens: read, CostUSD: d.Tags.BashRead},
			{Kind: "other", Tokens: g.Tokens - read, CostUSD: d.Tags.BashOther},
		}
	}
}
