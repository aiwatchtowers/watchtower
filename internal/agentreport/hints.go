package agentreport

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// Hint thresholds (spec "Hints (rule-based)"); tune them here, not in the rules.
const (
	RepeatRuns           = 3               // H1: runs of one build & test verb in one target window or session
	RepeatMin            = 5 * time.Minute // H1: their total time must exceed this
	SlowCheapMedian      = 5 * time.Second // H2: median of cheap calls above this
	cheapBaseline        = 1 * time.Second // H2: what a cheap call should take
	SerialMinFG          = 3               // H3: foreground subagents in a session
	SerialMaxParallel    = 1.3             // H3: average parallelism below this
	OwnerShareMax        = 0.30            // H4: waiting for you above this share of active time
	FailLoop             = 3               // H5: failures in a row of one verb
	CacheShareMin        = 0.50            // H6: cache read share below this ...
	CacheCostMin         = 5.0             // H6: ... with more than this spent ($)
	CompactionsMax       = 2               // H6: or this many compactions
	TopModelSubShare     = 0.30            // H7: subagents on the top model above this share of the spend
	InstructionsShareMax = 0.20            // C1: instructions above this share of the main baseline
	SubInstructions      = 0.50            // C1: also names the subagents' instructions share above this
	SourceShareMin       = 0.10            // C2: a source above this share of the growth ...
	SourceTokensMin      = 50_000          // C2: ... and above this many tokens
	RepeatTokensMin      = 20_000          // C3: the repeated reads added more than this many tokens
	BashReadUSDMin       = 5.0             // C4: code read through Bash cost at least this ($ a week) ...
	BashReadSaveShare    = 0.5             // C4: ... and Read, Grep and Glob would save this share of it
	RewriteUSDMin        = 5.0             // C5: cache re-writes after pauses and compactions cost at least this ($ a week)
	UnusedMinSessions    = 5               // S1: measured sessions in the period ...
	UnusedMinDays        = 7               // S1: ... covering at least this many days
	ClassMin             = 5               // T1: failed calls of one error class (estimate: each call to its lane's next event)
	DenialMin            = 3               // T2: denied calls of one command (estimate as T1's)
	InterruptMin         = 3               // T3: interrupts and rejections in one session
	evidenceMax          = 5               // evidence items a hint lists; the rest are counted in MoreEvidence
)

// Evidence is what a hint rests on: Kind is session, target, command or skill
// and Ref the session uuid, "#<target id>", the command verb or the skill name.
type Evidence struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

// Fix kinds: what the pane's button for a hint does.
const (
	FixCopyAllowRules = "copy_allow_rules" // copy Rules, permissions.allow lines
	FixOpenAsks       = "open_asks"        // open the Waiting for you stack
	FixOpenSession    = "open_session"     // open session Ref's analytics
	FixOpenFile       = "open_file"        // open file Ref, relative to the workbench folder
)

// Fix is the one step the app can take for a hint.
type Fix struct {
	Kind  string   `json:"kind"`
	Ref   string   `json:"ref,omitempty"`
	Rules []string `json:"rules,omitempty"`
}

// Hint is one rule-based finding with its estimated saving in time, money or
// context tokens,
// what to change (Action) and, where the app can take it, a Fix. Evidence is
// the largest evidenceMax items, MoreEvidence counts the rest.
type Hint struct {
	ID             string     `json:"id"`
	Finding        string     `json:"finding"`
	Action         string     `json:"action"`
	Fix            *Fix       `json:"fix,omitempty"`
	EstimateMS     int64      `json:"estimate_ms"`
	EstimateUSD    float64    `json:"estimate_usd"`
	EstimateTokens int64      `json:"estimate_tokens"`
	Evidence       []Evidence `json:"evidence"`
	MoreEvidence   int        `json:"more_evidence"`
	// Signal is the coach signal that counts what the hint reports (HintSignal)
	// and Value its window's rate per session (H4: the owner share); both are
	// empty on a hint no signal counts and when its signal counted nothing.
	Signal string  `json:"signal,omitempty"`
	Value  float64 `json:"value,omitempty"`
	// Agent is the agent of a hint given per agent (PerAgent), empty for the
	// default one: the part a ref of the hint ends with (coach hintRef).
	Agent string `json:"agent,omitempty"`
	// Agents are the agents whose sessions the hint rests on (harness ids,
	// never empty in Hints' result); the coach reads them, the JSON does not
	// carry them.
	Agents []string `json:"-"`
	// PerAgent marks a hint given once for each agent (H2, H6, T2), so that a
	// period may hold several of one id; the coach's ref then names the agent.
	PerAgent bool `json:"-"`
	// rankUSD, when ranked, is the money the hint ranks by in place of
	// EstimateUSD: the part in the period's window [Since, Now] (H6, H7
	// count whole sessions) or over the period rather than a week (C4, C5).
	rankUSD float64
	ranked  bool
}

// SessionView is what the hints read of one session.
type SessionView struct {
	UUID           string
	Time           TimeSplit
	Subagents      Subagents
	CostUSD        float64
	Compactions    int
	CacheReadShare float64
}

// HintInput is the period the hints judge; Events are keyed by session uuid.
// Since and Now bound the coach signals' window [Since, Now) (CountSignals;
// a zero bound is open), and Signals, when set, are its counts already
// measured, which give the hints their Value (else Hints counts them).
// Targets (with their status history) and Now give H1 the targets' windows,
// as in Tasks. Context feeds C1–C3, Skills S1, Trouble T1–T3, Spend (the
// spend walk keyed by session uuid, SpendBySession) C4–C5. Agents is the
// agent of each session (one not in it ran the default agent). Lang is the
// language of the sentences.
type HintInput struct {
	Lang     Lang
	Context  ContextReport
	Skills   SkillsReport
	Trouble  TroubleReport
	Sessions map[string]SessionView
	Agents   map[string]string
	Tasks    []TaskRow
	Targets  []db.AgentReportTarget
	Events   map[string][]agentlogdb.AgentReportEvent
	Since    time.Time
	Now      time.Time
	Signals  *SignalCounts
	Spend    map[string]*DaySpend
	// WholeSession marks a session drill-down: with no Since, C4–C5 scale
	// over the session's own span, first to last event, whatever Now is
	// (decision #243); an overview with no Since stops the span at Now.
	WholeSession bool
}

// Hints runs the rules H1–H7, C1–C5, S1 and T1–T3 over the period and ranks what fired
// by the estimate: money, then time, then tokens (a stable sort); a hint with
// no estimate is dropped. Money ranks in one unit, the period's window
// (periodUSD): C4–C5 show theirs a week and H6–H7 count whole sessions, so
// they rank by their part in the window.
func Hints(in HintInput) []Hint {
	sessions := hintSessions(in)
	period := in.agentsOf(sessions)
	var all []Hint
	all = append(all, repeatedHeavy(in, sessions)...)
	all = append(all, slowCheap(in, sessions, period)...)
	all = append(all, serialSubagents(in, sessions)...)
	all = append(all, ownerShare(in, sessions)...)
	all = append(all, failingLoops(in, sessions)...)
	all = append(all, expensiveContext(in, sessions, period)...)
	all = append(all, topModelOnSubagents(in, sessions)...)
	all = append(all, instructionsHeavy(in)...)
	all = append(all, bigSources(in)...)
	all = append(all, repeatedReads(in)...)
	all = append(all, bashReads(in)...)
	all = append(all, cacheRewrites(in)...)
	all = append(all, unusedSkills(in)...)
	all = append(all, failedClasses(in)...)
	all = append(all, deniedCalls(in, period)...)
	all = append(all, interrupted(in)...)

	out := slices.DeleteFunc(all, func(h Hint) bool { return h.EstimateMS <= 0 && h.EstimateUSD <= 0 && h.EstimateTokens <= 0 })
	for i := range out {
		if out[i].Agents == nil {
			out[i].Agents = in.hintAgents(out[i], period)
		}
		if h := &out[i]; h.PerAgent && len(h.Agents) == 1 && h.Agents[0] != defaultAgent {
			h.Agent = h.Agents[0]
		}
	}
	setValues(in, sessions, period, out)
	for i := range out {
		if n := len(out[i].Evidence); n > evidenceMax {
			out[i].Evidence, out[i].MoreEvidence = out[i].Evidence[:evidenceMax], n-evidenceMax
		}
	}
	rankHints(out)
	if out == nil {
		out = []Hint{}
	}
	return out
}

// hintSessions are the period's sessions the hints judge: those with a view
// and those with events, sorted.
func hintSessions(in HintInput) []string {
	sessions := slices.Sorted(maps.Keys(in.Sessions))
	for sid := range in.Events {
		if _, ok := in.Sessions[sid]; !ok {
			sessions = append(sessions, sid)
		}
	}
	slices.Sort(sessions)
	return sessions
}

func durMS(e agentlogdb.AgentReportEvent) int64 {
	if e.DurationMS == nil {
		return 0
	}
	return max(*e.DurationMS, 0)
}

func sessionEv(sid, label string) Evidence { return Evidence{Kind: "session", Ref: sid, Label: label} }

func short(sid string) string { return sid[:min(len(sid), 8)] }

// H1: one build & test verb run RepeatRuns+ times inside one leaf target's
// in_progress/in_review window (from any session naming the target; the
// narrowest window holding a run wins) or, outside every window, in one session.
// One hint sums every verb and scope that qualifies.
func repeatedHeavy(in HintInput, sessions []string) []Hint {
	groups, text := repeatGroups(in, sessions)
	if len(groups) == 0 {
		return nil
	}
	return []Hint{repeatedHint(in.Lang, groups, text)}
}

// repeatGroups are H1's qualifying scopes and verbs (repeatedScope) with the
// leaf targets' texts.
func repeatGroups(in HintInput, sessions []string) ([]scopeRuns, map[int64]string) {
	runs, text := runGroups(in, sessions, in.Events)
	var groups []scopeRuns
	for k, rs := range runs {
		if sr, ok := repeatedScope(k, rs); ok {
			groups = append(groups, sr)
		}
	}
	return groups, text
}

// runGroups are the sessions' build & test runs (from events) grouped by
// H1's scope and verb, with the leaf targets' texts.
func runGroups(in HintInput, sessions []string, events map[string][]agentlogdb.AgentReportEvent) (map[runKey][]timedEvent, map[int64]string) {
	text, wins := leafWindows(in.Targets, in.Now.UTC())
	runs := map[runKey][]timedEvent{}
	for _, sid := range sessions {
		evs := sortEvents(events[sid], func(e agentlogdb.AgentReportEvent) bool { return e.Kind == "tool" })
		ids := linkedLeaves(evs, wins)
		for _, e := range evs {
			if ToolClass(e.Name, e.Target) != ClassBuildTest {
				continue
			}
			k := runKey{runScope(e.at, sid, ids, wins), verb(e.AgentReportEvent)}
			runs[k] = append(runs[k], e)
		}
	}
	return runs, text
}

// runKey groups H1's runs: a "#<id>" target or a session id, and the verb.
type runKey struct{ scope, verb string }

// leafWindows are the leaf targets' texts and in_progress/in_review windows.
func leafWindows(targets []db.AgentReportTarget, now time.Time) (map[int64]string, map[int64][]window) {
	parents := map[int64]bool{}
	for _, t := range targets {
		if t.ParentID != nil {
			parents[*t.ParentID] = true
		}
	}
	text := map[int64]string{}
	wins := map[int64][]window{}
	for _, t := range targets {
		if !parents[t.ID] {
			text[t.ID] = t.Text
			wins[t.ID] = windows(t.History, now)
		}
	}
	return text, wins
}

// linkedLeaves are the leaf targets with a window that the session's tool
// calls name, sorted.
func linkedLeaves(evs []timedEvent, wins map[int64][]window) []int64 {
	linked := map[int64]bool{}
	for _, e := range evs {
		if id, ok := targetID(e.Target); ok && len(wins[id]) > 0 {
			linked[id] = true
		}
	}
	return slices.Sorted(maps.Keys(linked))
}

// runScope is "#<id>" of the narrowest linked window holding at, else sid.
func runScope(at time.Time, sid string, ids []int64, wins map[int64][]window) string {
	scope := sid
	var best time.Duration = -1
	for _, id := range ids {
		for _, w := range wins[id] {
			if !w.has(at) {
				continue
			}
			if d := w.end.Sub(w.start); best < 0 || d < best {
				best, scope = d, fmt.Sprintf("#%d", id)
			}
		}
	}
	return scope
}

// h1Verbs is how many verbs H1's finding names; the rest are "and N more".
const h1Verbs = 3

// scopeRuns is one H1 scope's runs of a verb: their count, total time and
// the time of the runs after the first.
type scopeRuns struct {
	runKey
	runs       int
	total, est int64
}

// repeatedScope is the scope's runs of the verb when they are RepeatRuns+
// for more than RepeatMin in all.
func repeatedScope(k runKey, rs []timedEvent) (scopeRuns, bool) {
	if len(rs) < RepeatRuns {
		return scopeRuns{}, false
	}
	slices.SortStableFunc(rs, func(a, b timedEvent) int { return a.at.Compare(b.at) })
	var total int64
	for _, r := range rs {
		total += durMS(r.AgentReportEvent)
	}
	if total <= RepeatMin.Milliseconds() {
		return scopeRuns{}, false
	}
	return scopeRuns{runKey: k, runs: len(rs), total: total, est: total - durMS(rs[0].AgentReportEvent)}, true
}

// byEst orders the keys of m by their value, the largest first, then by key.
func byEst(m map[string]int64) []string {
	return slices.SortedFunc(maps.Keys(m), func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), cmp.Compare(a, b)) })
}

// repeatedHint is H1 over every qualifying verb and scope. Its evidence is
// the h1Verbs verbs the finding names, then the scopes, then the other verbs,
// each by its repeated-run time; the worst verb and scope is named.
func repeatedHint(l Lang, groups []scopeRuns, text map[int64]string) Hint {
	slices.SortFunc(groups, func(a, b scopeRuns) int {
		return cmp.Or(cmp.Compare(b.est, a.est), cmp.Compare(a.verb, b.verb), cmp.Compare(a.scope, b.scope))
	})
	var runs int
	var total, est int64
	verbEst, scopeEst := map[string]int64{}, map[string]int64{}
	verbRuns, verbTotal := map[string]int{}, map[string]int64{}
	for _, g := range groups {
		runs, total, est = runs+g.runs, total+g.total, est+g.est
		verbEst[g.verb] += g.est
		verbRuns[g.verb] += g.runs
		verbTotal[g.verb] += g.total
		scopeEst[g.scope] += g.est
	}
	verbs, scopes := byEst(verbEst), byEst(scopeEst)
	cmdEv := func(v string) Evidence {
		return Evidence{Kind: "command", Ref: v, Label: l.f("h1.label", l.count(verbRuns[v], "run"), l.dur(verbTotal[v]))}
	}
	h := Hint{ID: "H1", EstimateMS: est, Action: l.f("h1.action")}
	named := verbs[:min(len(verbs), h1Verbs)]
	for _, v := range named {
		h.Evidence = append(h.Evidence, cmdEv(v))
	}
	nTargets, nSessions := 0, 0
	for _, sc := range scopes {
		if id, ok := targetID(sc); ok {
			nTargets++
			h.Evidence = append(h.Evidence, Evidence{Kind: "target", Ref: sc, Label: text[id]})
		} else {
			nSessions++
			h.Evidence = append(h.Evidence, sessionEv(sc, short(sc)))
		}
	}
	for _, v := range verbs[len(named):] {
		h.Evidence = append(h.Evidence, cmdEv(v))
	}
	w := groups[0]
	if len(groups) == 1 {
		h.Finding = l.f("h1.finding.one", w.verb, l.count(w.runs, "time"), h1Where(l, w.scope), l.dur(total), l.dur(est))
		return h
	}
	list := strings.Join(named, ", ")
	if n := len(verbs) - len(named); n > 0 {
		list += l.f("h1.more", n)
	}
	var where []string
	if nTargets > 0 {
		where = append(where, l.count(nTargets, "task.in"))
	}
	if nSessions > 0 {
		where = append(where, l.count(nSessions, "session.in"))
	}
	h.Finding = l.f("h1.finding", list, l.count(runs, "run"), strings.Join(where, l.f("h1.and")), l.dur(total),
		w.verb, l.count(w.runs, "run"), h1Where(l, w.scope), l.dur(w.total), l.dur(est))
	return h
}

// h1Where names an H1 scope: "target #7" or "session <short uuid>".
func h1Where(l Lang, scope string) string {
	if strings.HasPrefix(scope, "#") {
		return l.f("h1.where.target", scope)
	}
	return l.f("h1.where.session", short(scope))
}

func isCheap(e agentlogdb.AgentReportEvent) bool {
	if e.Name == "Bash" {
		switch e.Target {
		case "git status", "git log", "git diff":
			return true
		}
	}
	return ToolClass(e.Name, e.Target) == ClassReadSearch
}

// H2: the timed read & search and git status/log/diff calls of the period
// have a median above SlowCheapMedian. One hint per agent, judged on its own
// calls: each keeps its permissions in a place of its own.
func slowCheap(in HintInput, sessions, period []string) []Hint {
	var out []Hint
	for _, agent := range period {
		out = append(out, slowCheapOf(in, agent, in.sessionsOf(sessions, []string{agent}), agentPrefix(period, agent))...)
	}
	return out
}

// slowCheapOf is H2 over one agent's sessions. The rules to copy are lines of
// the default agent's settings, so only its hint has them.
func slowCheapOf(in HintInput, agent string, sessions []string, prefix string) []Hint {
	var durs []int64
	count := map[string]int{}
	total := map[string]int64{}
	for _, sid := range sessions {
		for _, e := range in.Events[sid] {
			if e.Kind != "tool" || e.DurationMS == nil || !isCheap(e) {
				continue
			}
			ms := durMS(e)
			durs = append(durs, ms)
			v := verb(e)
			count[v]++
			total[v] += ms
		}
	}
	if len(durs) == 0 {
		return nil
	}
	slices.Sort(durs)
	n := len(durs)
	median := durs[n/2]
	if n%2 == 0 {
		median = (durs[n/2-1] + durs[n/2]) / 2
	}
	if median <= SlowCheapMedian.Milliseconds() {
		return nil
	}
	verbs := slices.SortedFunc(maps.Keys(count), func(a, b string) int {
		return cmp.Or(cmp.Compare(count[b], count[a]), cmp.Compare(a, b))
	})
	l, agents := in.Lang, []string{agent}
	h := Hint{ID: "H2", EstimateMS: (median - cheapBaseline.Milliseconds()) * int64(n), Action: l.forAgents(agents, "h2.action"),
		Agents: agents, PerAgent: true}
	var rules []string
	for _, v := range verbs {
		h.Evidence = append(h.Evidence, Evidence{Kind: "command", Ref: v, Label: l.f("h2.label", l.count(count[v], "call"), l.dur(total[v]))})
		rules = append(rules, allowRule(v))
	}
	if agent == defaultAgent {
		h.Fix = &Fix{Kind: FixCopyAllowRules, Rules: rules}
	}
	h.Finding = prefix + l.forAgents(agents, "h2.finding", l.count(n, "call"), l.sec(median))
	return []Hint{h}
}

// allowRule is the default agent's permissions.allow line for a verb: a tool (Read,
// mcp__…) is its own name, a shell verb "Bash(<verb>:*)".
func allowRule(v string) string {
	if strings.HasPrefix(v, "mcp__") || (v != "" && v[0] >= 'A' && v[0] <= 'Z') {
		return v
	}
	return "Bash(" + v + ":*)"
}

// H3: a session with SerialMinFG+ foreground subagents running under
// SerialMaxParallel at once on average.
func serialSubagents(in HintInput, sessions []string) []Hint {
	var out []Hint
	for _, sid := range sessions {
		sv, ok := in.Sessions[sid]
		if !ok || sv.Subagents.Foreground < SerialMinFG || sv.Subagents.AvgParallel >= SerialMaxParallel {
			continue
		}
		var sum, longest int64
		for _, s := range subagentSpans(in.Events[sid]) {
			if s.background {
				continue
			}
			d := s.end.Sub(s.start).Milliseconds()
			sum += d
			longest = max(longest, d)
		}
		est := sum - longest
		l := in.Lang
		out = append(out, Hint{ID: "H3", EstimateMS: est, Action: l.f("h3.action"),
			Finding:  l.f("h3.finding", short(sid), l.count(sv.Subagents.Foreground, "fgsubagent"), sv.Subagents.AvgParallel, l.dur(est)),
			Evidence: []Evidence{sessionEv(sid, l.f("h3.label", l.count(sv.Subagents.Foreground, "subagent"), l.dur(sum)))}})
	}
	return out
}

func ownerOver(t TimeSplit) bool {
	return t.ActiveMS > 0 && float64(t.OwnerMS) > OwnerShareMax*float64(t.ActiveMS)
}

func ownerLabel(l Lang, t TimeSplit) string {
	return l.f("h4.label", l.dur(t.OwnerMS), t.OwnerMS*100/t.ActiveMS, l.dur(t.ActiveMS))
}

// H4: waiting for you over OwnerShareMax of a session's or task's active
// time. One hint names them all; its estimate is the sessions' waiting time,
// or, when only tasks are over the line, the largest task's (task time is
// session time attributed, so the two are never added).
func ownerShare(in HintInput, sessions []string) []Hint {
	l := in.Lang
	h := Hint{ID: "H4", Action: l.f("h4.action"), Fix: &Fix{Kind: FixOpenAsks}}
	type waited struct {
		ev Evidence
		ms int64
	}
	var all []waited
	nSessions, nTasks := 0, 0
	for _, sid := range sessions {
		sv, ok := in.Sessions[sid]
		if !ok || !ownerOver(sv.Time) {
			continue
		}
		nSessions++
		h.EstimateMS += sv.Time.OwnerMS
		all = append(all, waited{sessionEv(sid, ownerLabel(l, sv.Time)), sv.Time.OwnerMS})
	}
	var largest int64
	for _, t := range in.Tasks {
		if !ownerOver(t.Time) {
			continue
		}
		nTasks++
		largest = max(largest, t.Time.OwnerMS)
		all = append(all, waited{Evidence{Kind: "target", Ref: fmt.Sprintf("#%d", t.TargetID), Label: t.Text}, t.Time.OwnerMS})
	}
	if len(all) == 0 {
		return nil
	}
	// The longest waits first: the list is cut to evidenceMax.
	slices.SortStableFunc(all, func(a, b waited) int { return cmp.Compare(b.ms, a.ms) })
	for _, w := range all {
		h.Evidence = append(h.Evidence, w.ev)
	}
	if nSessions == 0 {
		h.EstimateMS = largest
	}
	var where []string
	if nSessions > 0 {
		where = append(where, l.count(nSessions, "session.in"))
	}
	if nTasks > 0 {
		where = append(where, l.count(nTasks, "task.in"))
	}
	h.Finding = l.f("h4.finding", int(OwnerShareMax*100), strings.Join(where, l.f("h4.and")), l.dur(h.EstimateMS))
	return []Hint{h}
}

// H5: one verb failing FailLoop+ times in a row in one agent lane of a
// session: a successful run of that verb breaks the streak, calls of other
// verbs in between do not. Failures of a class T1 has an action for are T1's.
func failingLoops(in HintInput, sessions []string) []Hint {
	var out []Hint
	for _, sid := range sessions {
		failed, lost := failStreaks(in.Events[sid], nil)
		for _, v := range slices.Sorted(maps.Keys(failed)) {
			l := in.Lang
			out = append(out, Hint{ID: "H5", EstimateMS: lost[v], Action: l.f("h5.action"),
				Fix:     &Fix{Kind: FixOpenSession, Ref: sid},
				Finding: l.f("h5.finding", v, l.count(failed[v], "time"), short(sid), l.dur(lost[v])),
				Evidence: []Evidence{
					sessionEv(sid, short(sid)),
					{Kind: "command", Ref: v, Label: l.f("h5.label", l.count(failed[v], "failure"))},
				}})
		}
	}
	return out
}

// failStreaks are a session's H5 streaks: per verb, the failures in streaks
// of FailLoop+ and their time. The streaks are found over every event; keep,
// when set, picks which of their failures count (by time).
func failStreaks(evs []agentlogdb.AgentReportEvent, keep func(time.Time) bool) (failed map[string]int, lost map[string]int64) {
	type lane struct{ agent, verb string }
	streak := map[lane][]timedEvent{}
	failed, lost = map[string]int{}, map[string]int64{}
	flush := func(l lane) {
		if len(streak[l]) >= FailLoop {
			for _, e := range streak[l] {
				if keep == nil || keep(e.at) {
					failed[l.verb]++
					lost[l.verb] += durMS(e.AgentReportEvent)
				}
			}
		}
		delete(streak, l)
	}
	for _, e := range sortEvents(evs, func(e agentlogdb.AgentReportEvent) bool { return e.Kind == "tool" }) {
		if _, ok := t1Actions[e.ErrorClass]; ok && e.Outcome == "error" {
			continue // T1's
		}
		l := lane{e.AgentID, verb(e.AgentReportEvent)}
		if e.Outcome == "error" {
			streak[l] = append(streak[l], e)
			continue
		}
		flush(l)
	}
	for l := range streak {
		flush(l)
	}
	return failed, lost
}

// H6: sessions whose cache read share is under CacheShareMin with over
// CacheCostMin spent, or with CompactionsMax+ compactions. One hint names the
// costliest; its estimate is their cost. One hint per agent: an agent whose
// log has no compactions is judged and advised apart from one whose has.
func expensiveContext(in HintInput, sessions, period []string) []Hint {
	var out []Hint
	for _, agent := range period {
		out = append(out, expensiveContextOf(in, agent, in.sessionsOf(sessions, []string{agent}), agentPrefix(period, agent))...)
	}
	return out
}

func expensiveContextOf(in HintInput, agent string, sessions []string, prefix string) []Hint {
	l, agents := in.Lang, []string{agent}
	type costly struct {
		sid string
		usd float64
		why string
	}
	var all []costly
	for _, sid := range sessions {
		sv, ok := in.Sessions[sid]
		if !ok {
			continue
		}
		var why []string
		if sv.CacheReadShare < CacheShareMin && sv.CostUSD > CacheCostMin {
			why = append(why, l.f("h6.cache", int(sv.CacheReadShare*100)))
		}
		if sv.Compactions >= CompactionsMax {
			why = append(why, l.count(sv.Compactions, "compaction"))
		}
		if len(why) > 0 {
			all = append(all, costly{sid, sv.CostUSD, strings.Join(why, l.f("h6.and"))})
		}
	}
	if len(all) == 0 {
		return nil
	}
	// The costliest first: the list is cut to evidenceMax.
	slices.SortStableFunc(all, func(a, b costly) int { return cmp.Compare(b.usd, a.usd) })
	w := all[0]
	h := Hint{ID: "H6", Action: l.forAgents(agents, "h6.action"), Agents: agents, PerAgent: true, Fix: &Fix{Kind: FixOpenSession, Ref: w.sid}}
	h.ranked = true
	for _, c := range all {
		h.EstimateUSD += c.usd
		h.rankUSD += c.usd
		for _, e := range in.Events[c.sid] { // ranked by the part in the window
			if e.Kind == "api_call" && !in.inPeriod(e) {
				h.rankUSD -= e.CostUSD
			}
		}
		h.Evidence = append(h.Evidence, sessionEv(c.sid, fmtUSD(c.usd)))
	}
	if len(all) == 1 {
		h.Finding = prefix + l.f("h6.finding.one", short(w.sid), fmtUSD(w.usd), w.why)
	} else {
		h.Finding = prefix + l.f("h6.finding", l.count(len(all), "session"), fmtUSD(h.EstimateUSD), short(w.sid), fmtUSD(w.usd), w.why)
	}
	return []Hint{h}
}

// outputRate is a model's $ per million output tokens.
func outputRate(model string) float64 {
	usd, _ := agentlog.Cost(model, "", 0, 1e6, 0, 0, 0)
	return usd
}

// H7: subagent calls on the most expensive models of the price table cost
// over TopModelSubShare of the period's spend; the estimate re-prices their
// stored tokens at the next cheaper tier.
func topModelOnSubagents(in HintInput, sessions []string) []Hint {
	tiers := agentlog.ModelTiers()
	if len(tiers) == 0 {
		return nil
	}
	topRate := outputRate(tiers[0])
	next := ""
	for _, m := range tiers {
		if outputRate(m) < topRate {
			next = m
			break
		}
	}
	if next == "" {
		return nil
	}
	var spend, subCost, repriced, inWindow float64
	bySession := map[string]float64{}
	models := map[string]bool{}
	for _, sid := range sessions {
		for _, e := range in.Events[sid] {
			if e.Kind != "api_call" {
				continue
			}
			spend += e.CostUSD
			if isMain(e) || outputRate(e.Model) != topRate {
				continue
			}
			alt, _ := agentlog.Cost(next, "", e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWrite5mTokens, e.CacheWrite1hTokens)
			subCost += e.CostUSD
			repriced += alt
			if in.inPeriod(e) {
				inWindow += e.CostUSD - alt
			}
			bySession[sid] += e.CostUSD
			models[e.Model] = true
		}
	}
	if spend <= 0 || subCost <= TopModelSubShare*spend {
		return nil
	}
	l := in.Lang
	h := Hint{ID: "H7", EstimateUSD: subCost - repriced, rankUSD: inWindow, ranked: true,
		Action: l.forAgents(in.agentsOf(slices.Collect(maps.Keys(bySession))), "h7.action"),
		Finding: l.f("h7.finding", strings.Join(slices.Sorted(maps.Keys(models)), ", "), fmtUSD(subCost), int(subCost*100/spend),
			fmtUSD(spend), next, fmtUSD(subCost-repriced))}
	// The costliest sessions first: the list is cut to evidenceMax.
	for _, sid := range slices.SortedFunc(maps.Keys(bySession), func(a, b string) int {
		return cmp.Or(cmp.Compare(bySession[b], bySession[a]), cmp.Compare(a, b))
	}) {
		h.Evidence = append(h.Evidence, sessionEv(sid, l.f("h7.label", fmtUSD(bySession[sid]))))
	}
	return []Hint{h}
}

// partShare is the share of part in b (0 when absent).
func partShare(b BaselineSplit, part string) (PartShare, bool) {
	i := slices.IndexFunc(b.Parts, func(p PartShare) bool { return p.Part == part })
	if i < 0 {
		return PartShare{}, false
	}
	return b.Parts[i], true
}

// C1: the instructions (CLAUDE.md and rules) take over InstructionsShareMax of
// the main agent's baseline; the estimate is their tokens over every lane.
// The subagents' share is named when it is over SubInstructions.
func instructionsHeavy(in HintInput) []Hint {
	b := in.Context.Baseline
	p, ok := partShare(b, "instructions")
	if !ok || p.Share <= InstructionsShareMax {
		return nil
	}
	l := in.Lang
	est := p.Tokens * int64(b.lanes)
	finding := l.f("c1.finding", int(math.Round(p.Share*100)), l.tok(p.Tokens), l.tok(est))
	if sp, ok := partShare(in.Context.SubagentBaseline, "instructions"); ok && sp.Share > SubInstructions {
		finding += l.f("c1.sub", int(math.Round(sp.Share*100)))
	}
	h := Hint{ID: "C1", EstimateTokens: est, Action: l.f("c1.action"), Finding: finding}
	if in.Context.Disk.InstructionsBytes > 0 { // else the instructions come from elsewhere (home, nested, rules)
		h.Fix = &Fix{Kind: FixOpenFile, Ref: "CLAUDE.md"}
	}
	for _, sid := range b.sessions {
		h.Evidence = append(h.Evidence, sessionEv(sid, short(sid)))
	}
	return []Hint{h}
}

// C2: the tool and target pairs that each caused over SourceShareMin of
// the period's context growth and over SourceTokensMin tokens, one hint per
// tool with its targets in the finding; the action depends on the tool.
func bigSources(in HintInput) []Hint {
	var total int64
	for _, g := range in.Context.Growth {
		total += g.Tokens
	}
	if total <= 0 {
		return nil
	}
	type toolHint struct {
		Hint
		tool    string
		calls   int
		targets []string
	}
	l := in.Lang
	var hs []toolHint
	for _, s := range in.Context.TopSources { // largest first
		if float64(s.Tokens)/float64(total) <= SourceShareMin || s.Tokens <= SourceTokensMin {
			continue
		}
		i := slices.IndexFunc(hs, func(h toolHint) bool { return h.tool == s.Tool })
		if i < 0 {
			action := "c2.action.other"
			switch s.Tool {
			case "Bash":
				action = "c2.action.bash"
			case "Read":
				action = "c2.action.read"
			}
			i = len(hs)
			hs = append(hs, toolHint{Hint: Hint{ID: "C2", Action: l.f(action)}, tool: s.Tool})
		}
		h := &hs[i]
		h.EstimateTokens += s.Tokens
		h.calls += s.Calls
		h.targets = append(h.targets, s.Target)
		h.addEvidence(Evidence{Kind: "command", Ref: verb(agentlogdb.AgentReportEvent{Name: s.Tool, Target: s.Target}),
			Label: l.f("c2.label", l.tok(s.Tokens))})
		for _, sid := range s.sessions {
			h.addEvidence(sessionEv(sid, short(sid)))
		}
	}
	out := make([]Hint, 0, len(hs))
	for _, h := range hs {
		share := int(math.Round(float64(h.EstimateTokens) * 100 / float64(total)))
		h.Finding = l.f("c2.finding", h.tool, l.tok(h.EstimateTokens), l.count(h.calls, "call"), share, strings.Join(h.targets, ", "))
		out = append(out, h.Hint)
	}
	return out
}

// addEvidence appends e unless an item of its kind and ref is there.
func (h *Hint) addEvidence(e Evidence) {
	if !slices.ContainsFunc(h.Evidence, func(o Evidence) bool { return o.Kind == e.Kind && o.Ref == e.Ref }) {
		h.Evidence = append(h.Evidence, e)
	}
}

// C3: files read RepeatReadsMin+ times in one session (no edit in between)
// whose repeats added over RepeatTokensMin in all; one hint naming the worst
// file, with its sessions ranked by their repeat tokens.
func repeatedReads(in HintInput) []Hint {
	rows := slices.DeleteFunc(slices.Clone(in.Context.RepeatedReads), func(r RepeatRow) bool { return r.Tokens <= 0 })
	var total int64
	bySession := map[string]int64{}
	for _, r := range rows {
		total += r.Tokens
		for _, st := range r.sessions {
			bySession[st.sid] += st.tokens
		}
	}
	if total <= RepeatTokensMin {
		return nil
	}
	l := in.Lang
	worst := rows[0] // rows are ranked by tokens
	h := Hint{ID: "C3", EstimateTokens: total, Action: l.f("c3.action"),
		Fix: &Fix{Kind: FixOpenSession, Ref: worst.Session},
		Finding: l.f("c3.finding", l.count(len(rows), "file.of"), RepeatReadsMin, l.tok(total),
			worst.Target, l.count(worst.Reads, "time"), short(worst.Session))}
	for _, sid := range slices.SortedFunc(maps.Keys(bySession), func(a, b string) int {
		return cmp.Or(cmp.Compare(bySession[b], bySession[a]), cmp.Compare(a, b))
	}) {
		h.Evidence = append(h.Evidence, sessionEv(sid, l.f("c3.label", l.tok(bySession[sid]))))
	}
	return []Hint{h}
}

// weekScale turns the period's dollars into dollars a week: 7 / its days,
// at least one day. The period runs from Since to Now; with no Since it is
// the events' own span, first to last: in a session drill-down (WholeSession)
// all of them, so a session scales the same whenever it is opened; in an
// overview clipped to Now, where its spend stops.
func weekScale(in HintInput) float64 {
	start, end := in.Since, in.Now
	if start.IsZero() {
		end = time.Time{}
		for _, evs := range in.Events {
			for _, e := range evs {
				at := tsOf(e)
				if at.IsZero() {
					continue
				}
				if !in.WholeSession && !in.Now.IsZero() && at.After(in.Now) {
					at = in.Now // an overview's spend stops at Now
				}
				if start.IsZero() || at.Before(start) {
					start = at
				}
				if at.After(end) {
					end = at
				}
			}
		}
	}
	days := 1.0
	if !start.IsZero() && !end.IsZero() {
		days = max(end.Sub(start).Hours()/24, 1)
	}
	return 7 / days
}

// rankHints puts the hints with money first, by their money in the period's
// window (periodUSD, which may be 0 for one whose calls all fell before it),
// then the rest by time, then tokens, the largest first (a stable sort).
func rankHints(hs []Hint) {
	slices.SortStableFunc(hs, func(a, b Hint) int {
		money := func(h Hint) bool { return h.EstimateUSD > 0 }
		return cmp.Or(compareBool(money(b), money(a)), cmp.Compare(periodUSD(b), periodUSD(a)), cmp.Compare(b.EstimateMS, a.EstimateMS),
			cmp.Compare(b.EstimateTokens, a.EstimateTokens))
	})
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// periodUSD is the money a hint ranks by: rankUSD when set, else EstimateUSD.
func periodUSD(h Hint) float64 {
	if h.ranked {
		return h.rankUSD
	}
	return h.EstimateUSD
}

// inPeriod says whether e is inside the window [Since, Now] (a zero bound is
// open; a ts that does not parse is inside); a drill-down's is the whole
// session, as its spend walk.
func (in HintInput) inPeriod(e agentlogdb.AgentReportEvent) bool {
	at, ok := parseAt(e.TS)
	return in.WholeSession || !ok || (in.Since.IsZero() || !at.Before(in.Since)) && (in.Now.IsZero() || !at.After(in.Now))
}

// moneyHint is a hint over a per-session amount in the period and its saving (of): it
// fires when the sessions' amounts, scaled to a week, add up to minWeek or
// more; the estimate is their savings scaled to a week, the evidence the
// sessions by their amount, the largest first. The finding gets the total in
// the period, the total a week and the estimate. variant ("" or ".<name>")
// picks the wording of both the finding and the action.
func moneyHint(in HintInput, id, variant string, of func(*DaySpend) (amount, save float64), minWeek float64) []Hint {
	by := map[string]float64{}
	var total, save float64
	for _, sid := range slices.Sorted(maps.Keys(in.Spend)) { // sorted: the float sums do not depend on map order
		if v, sv := of(in.Spend[sid]); v > 0 {
			by[sid] = v
			total, save = total+v, save+sv
		}
	}
	scale := weekScale(in)
	if total <= 0 || total*scale < minWeek {
		return nil
	}
	l, key := in.Lang, strings.ToLower(id)
	h := Hint{ID: id, EstimateUSD: save * scale, Action: l.f(key + ".action" + variant), rankUSD: save, ranked: true}
	h.Finding = l.f(key+".finding"+variant, fmtUSD(total), fmtUSD(total*scale), fmtUSD(h.EstimateUSD))
	for _, sid := range slices.SortedFunc(maps.Keys(by), func(a, b string) int {
		return cmp.Or(cmp.Compare(by[b], by[a]), cmp.Compare(a, b))
	}) {
		h.Evidence = append(h.Evidence, sessionEv(sid, fmtUSD(by[sid])))
	}
	return []Hint{h}
}

// C4: code read through Bash (bash_read: cat, grep, sed and the like) cost
// BashReadUSDMin+ a week; Read, Grep and Glob would save BashReadSaveShare of it.
// The advice is the harness's of the larger share: each one's own way of
// reading code (textVariant), the neutral wording for one no module registers.
// When several read through the shell, the finding is neutral (no one harness's
// tool as the saver) and splits the saving between them, the larger first; the
// estimate stays the total.
func bashReads(in HintInput) []Hint {
	by := map[string]float64{}
	var total float64
	for _, sid := range slices.Sorted(maps.Keys(in.Spend)) {
		d := in.Spend[sid]
		if d.period.bashRead > 0 {
			by[in.agentOf(sid)] += d.period.bashRead
			total += d.period.bashRead
		}
	}
	agents := slices.SortedFunc(maps.Keys(by), func(a, b string) int {
		return cmp.Or(cmp.Compare(by[b], by[a]), cmp.Compare(a, b))
	})
	hs := moneyHint(in, "C4", textVariant("c4.action", agents[:min(len(agents), 1)]), func(d *DaySpend) (float64, float64) {
		return d.period.bashRead, d.period.bashRead * BashReadSaveShare
	}, BashReadUSDMin)
	if len(hs) == 1 && len(agents) > 1 { // several harnesses: a neutral finding with each one's part
		scale := weekScale(in)
		parts := make([]string, len(agents))
		for i, id := range agents {
			parts[i] = AgentTag(id) + " " + fmtUSD(by[id]*BashReadSaveShare*scale)
		}
		hs[0].Finding = in.Lang.f("c4.finding.mixed", fmtUSD(total), fmtUSD(total*scale), fmtUSD(hs[0].EstimateUSD),
			strings.Join(parts, ", "))
	}
	return hs
}

// C5: the cache written again after a pause (pause_5m, pause_1h) or a
// compaction (after_compaction) cost RewriteUSDMin+ a week; the estimate is
// what reading those tokens from the cache would have saved. The advice is
// for the reasons that wrote: pauses, compactions, or both.
func cacheRewrites(in HintInput) []Hint {
	var pause, compaction bool
	for _, d := range in.Spend {
		pause = pause || d.pauseRewrites() > 0
		compaction = compaction || d.period.writes[reasonAfterCompaction] > 0
	}
	variant := "" // both
	switch {
	case !pause:
		variant = ".compaction"
	case !compaction:
		variant = ".pause"
	}
	hs := moneyHint(in, "C5", variant, (*DaySpend).rewrites, RewriteUSDMin)
	if len(hs) == 1 {
		hs[0].Action = in.Lang.forAgents(in.hintAgents(hs[0], nil), "c5.action"+variant)
	}
	return hs
}

// S1: skills listed in the period's measured sessions and never used, once
// UnusedMinSessions+ sessions over UnusedMinDays+ days were measured. One
// hint; the never-used skills are its evidence, the largest listing first,
// and its estimate is their listing tokens over every session.
func unusedSkills(in HintInput) []Hint {
	sk := in.Skills
	if len(sk.NeverUsed) == 0 || sk.FactsSessions < UnusedMinSessions || sk.span < UnusedMinDays*24*time.Hour {
		return nil
	}
	l := in.Lang
	h := Hint{ID: "S1", Action: l.f("s1.action"), Agents: sk.Agents}
	for _, u := range sk.NeverUsed {
		h.EstimateTokens += u.total
		h.Evidence = append(h.Evidence, Evidence{Kind: "skill", Ref: u.Name, Label: l.f("s1.label", l.tok(u.ListingTokens))})
	}
	h.Finding = l.f("s1.finding", len(sk.NeverUsed), l.count(sk.Listed, "skill.of"), l.form(len(sk.NeverUsed), "never.used"),
		l.tok(h.EstimateTokens), l.count(sk.FactsSessions, "session.in"))
	return []Hint{h}
}

// fmtDur renders ms as "2h 10m", "7m 10s" or "45s".
func fmtDur(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// fmtSec renders ms under a minute with one decimal ("7.5s"), else as fmtDur.
func fmtSec(ms int64) string {
	if ms < time.Minute.Milliseconds() {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmtDur(ms)
}

func fmtUSD(v float64) string { return fmt.Sprintf("$%.2f", v) }
