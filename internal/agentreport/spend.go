package agentreport

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentlogdb"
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
	sourceUSD  map[string]float64  // per growth source (a tool name, model, owner, reminders)
	bashTokens [2]int64            // the Bash growth tokens: code_read, other
	writes     [numReasons]CacheWriteRow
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

type spendLane struct {
	ls        laneState
	base      []seg // the baseline parts' segments, kept for a compaction
	segs      []seg
	measured  bool  // the lane has baseline parts
	compacted bool  // a compaction since the previous call
	post      int64 // its post_tokens (0 = not measured)
}

type spendWalk struct {
	partsFor map[string][]laneParts
	wtShare  map[string]float64 // per session: the watchtower-* share of the skill listing's bytes
	key      func(sid, ts string) string
	out      map[string]*DaySpend
	amounts  []float64 // charge's scratch: one amount per segment
}

// Spend splits the sessions' stored cost by category and cache-write reason,
// keyed by bucket(call.ts) (the pane passes one bucket, the daily rollup a
// local day). Per lane, a composition of the context is kept as ordered
// segments: the baseline parts at the first call (else Not measured), then
// one segment per growth source (splitGrowth). A call's cache reads are
// charged to the first segments, its cache writes to the next, the rest at
// the input rate, its output to Output; the amounts are scaled to the call's
// cost_usd, so the categories always sum to the stored cost. A model with no
// rates puts the call's whole cost in Not measured.
func Spend(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, bucket func(ts string) string) map[string]*DaySpend {
	return spendWalkOf(sessions, events, parts, skills, func(_, ts string) string { return bucket(ts) })
}

// SpendBySession is Spend keyed by session uuid.
func SpendBySession(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed) map[string]*DaySpend {
	return spendWalkOf(sessions, events, parts, skills, func(sid, _ string) string { return sid })
}

func spendWalkOf(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, key func(sid, ts string) string) map[string]*DaySpend {
	w := &spendWalk{partsFor: groupParts(parts), wtShare: wtShares(skills), key: key, out: map[string]*DaySpend{}}
	for _, s := range sessions {
		w.session(s.SessionUUID, events[s.SessionUUID])
	}
	for _, d := range w.out {
		d.CacheWrites = []CacheWriteRow{}
		for _, r := range d.writes {
			if r.Writes > 0 {
				d.CacheWrites = append(d.CacheWrites, r)
			}
		}
	}
	return w.out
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
		d = &DaySpend{partUSD: map[partKey]float64{}, sourceUSD: map[string]float64{}}
		for i := range d.writes {
			d.writes[i].Reason = cacheWriteReasons[i]
		}
		w.out[k] = d
	}
	return d
}

func (w *spendWalk) session(sid string, evs []agentlogdb.AgentReportEvent) {
	lanes := map[string]*spendLane{}
	for _, e := range evs {
		ln := lanes[e.AgentID]
		if ln == nil {
			ln = &spendLane{}
			lanes[e.AgentID] = ln
		}
		switch e.Kind {
		case "api_call":
			w.call(sid, ln, e)
		case "tool":
			if ln.ls.seen { // as contextAcc.tool: a result before the lane's first call is in its baseline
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
	if !ln.ls.seen {
		ln.ls.perToken = tokensPerByte(w.partsFor[sid], e.AgentID, ctx)
		ln.base = w.baseline(sid, e.AgentID, ln.ls.perToken)
		ln.measured = len(ln.base) > 0
		ln.segs = append(ln.segs[:0], ln.base...)
		if e.AgentID == "" {
			reasons[reasonSessionStart] = write
		} else {
			reasons[reasonSubagentStart] = write
		}
	} else {
		delta := ctx - ctxTokens(ln.ls.prev)
		growth := splitGrowth(&ln.ls, delta, max(ln.ls.prev.OutputTokens-ln.ls.prev.ThinkingTokens, 0))
		for _, p := range growth {
			if p.tool != nil && p.tool.name == "Bash" {
				d.bashTokens[bashKind(p.tool.target)] += p.tokens
			}
		}
		if ln.compacted {
			ln.segs = append(append(ln.segs[:0], ln.base...), seg{cat: catWork, tokens: float64(ln.post)})
			reasons[reasonAfterCompaction] = write
		} else {
			for _, p := range growth { // a drop (delta < 0) is scaled by fit below
				if p.tokens > 0 {
					ln.segs = appendSeg(ln.segs, growthSeg(p))
				}
			}
			switch gap := tsGap(ln.ls.prev.TS, e.TS); {
			case gap > pause1h:
				reasons[reasonPause1h] = write
			case gap > pause5m:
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
	ln.segs = fit(ln.segs, float64(ctx), rest)
	w.charge(d, e, ln.segs, reasons)
	ln.ls.prev, ln.ls.seen, ln.ls.owner, ln.ls.gap = e, true, false, ln.ls.gap[:0]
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
// output and the owner's turn are Work, reminders Instructions.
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
	case p.tool == nil && p.source == GrowthReminders:
		s.cat = catInstructions
	}
	return s
}

// appendSeg appends s, merged into the last segment when it is the same kind.
func appendSeg(segs []seg, s seg) []seg {
	if n := len(segs); n > 0 {
		if l := &segs[n-1]; l.cat == s.cat && l.tag == s.tag && l.part == s.part && l.source == s.source {
			l.tokens += s.tokens
			return segs
		}
	}
	return append(segs, s)
}

// fit makes the segments sum to ctx: a shortfall of half a token or more is
// appended as rest, anything else is scaled.
func fit(segs []seg, ctx float64, rest spendCat) []seg {
	var sum float64
	for _, s := range segs {
		sum += s.tokens
	}
	switch {
	case ctx-sum >= 0.5:
		return appendSeg(segs, seg{cat: rest, tokens: ctx - sum})
	case sum > 0:
		f := ctx / sum
		for i := range segs {
			segs[i].tokens *= f
		}
	}
	return segs
}

// charge adds one call's cost to d (see Spend) and its cache writes to the
// reasons' rows.
func (w *spendWalk) charge(d *DaySpend, e agentlogdb.AgentReportEvent, segs []seg, reasons [numReasons]int64) {
	write := e.CacheWrite5mTokens + e.CacheWrite1hTokens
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
	r, known := pricing.Rates(cmp.Or(e.Model, e.Name))
	if !known {
		d.Categories.NotMeasured += cost
		return
	}
	cr := float64(e.CacheReadTokens)
	w5 := cr + float64(e.CacheWrite5mTokens)
	w1 := w5 + float64(e.CacheWrite1hTokens)
	bands := [...]struct{ end, rate float64 }{{cr, r.CacheRead}, {w5, r.CacheWrite5m}, {w1, r.CacheWrite1h}, {math.Inf(1), r.Input}}
	amounts := slices.Grow(w.amounts[:0], len(segs))[:len(segs)]
	clear(amounts)
	w.amounts = amounts
	var pos, raw float64
	for i, s := range segs {
		lo := 0.0
		for _, b := range bands {
			if over := min(pos+s.tokens, b.end) - max(pos, lo); over > 0 {
				amounts[i] += over * b.rate
			}
			lo = b.end
		}
		pos += s.tokens
		raw += amounts[i]
	}
	out := float64(e.OutputTokens) * r.Output
	raw += out
	if raw <= 0 { // priced, but nothing to weigh it by
		d.Categories.NotMeasured += cost
		return
	}
	f := cost / raw
	for i, s := range segs {
		v := amounts[i] * f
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
	if write > 0 {
		writeUSD := (float64(e.CacheWrite5mTokens)*r.CacheWrite5m + float64(e.CacheWrite1hTokens)*r.CacheWrite1h) * f
		for i, t := range reasons {
			if t > 0 {
				d.writes[i].CostUSD += writeUSD * float64(t) / float64(write)
			}
		}
	}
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
