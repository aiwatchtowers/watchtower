package agentreport

import (
	"maps"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentlogdb"
)

// Coach signals: the counters a coach proposal is judged on (coach v2). Each
// counts what its hint reports, with the hint's own grouping, so a hint and
// its signal never disagree; the value is a rate per session.
const (
	SignalRepeatRuns      = "repeat_runs"      // H1: build & test runs beyond the first per scope and verb
	SignalFailStreaks     = "fail_streaks"     // H5: failures in streaks of FailLoop+ of one verb
	SignalSerialSubagents = "serial_subagents" // H3: foreground subagents of the sessions run back to back
	SignalOwnerWait       = "owner_wait"       // H4: the owner-wait share of active time (the coach's OwnerLoop)
	SignalCompactions     = "compactions"      // H6: compactions
	SignalRepeatReads     = "repeat_reads"     // C3: reads of a file read before with no edit in between
	SignalDenied          = "denied"           // T2: denied calls, narrowed to a shell verb or tool by the arg
	SignalInterrupts      = "interrupts"       // T3: the owner's interrupts and rejections
	SignalSpecFindings    = "spec_findings"    // findings per first-round spec review (the coach's SpecFindings)
	SignalNone            = "none"             // an edit no counter can measure
)

// signalArgMax is the longest arg a signal takes.
const signalArgMax = 64

// signalLabels is the English copy of each signal (SignalLabel).
var signalLabels = map[string]string{
	SignalRepeatRuns:      "repeat build/test runs per session",
	SignalFailStreaks:     "runs in failure streaks per session",
	SignalSerialSubagents: "back-to-back subagents per session",
	SignalOwnerWait:       "owner-wait share of active time",
	SignalCompactions:     "compactions per session",
	SignalRepeatReads:     "repeat file reads per session",
	SignalDenied:          "denied calls per session",
	SignalInterrupts:      "interrupts per session",
	SignalSpecFindings:    "findings per first-round spec review",
	SignalNone:            "not counted",
}

// HintSignal names the signal that counts each hint's finding; a hint not
// here has none.
var HintSignal = map[string]string{
	"H1": SignalRepeatRuns, "H3": SignalSerialSubagents, "H4": SignalOwnerWait, "H5": SignalFailStreaks,
	"H6": SignalCompactions, "C3": SignalRepeatReads, "T2": SignalDenied, "T3": SignalInterrupts,
}

// SignalMeasured says whether agent's log stores what the signal counts.
func SignalMeasured(signal, agent string) bool {
	switch signal {
	case SignalCompactions:
		return reportRow(agent).CountsCompactions
	case SignalDenied:
		return reportRow(agent).CountsDenials
	}
	return true
}

// ValidSignal says whether id is a signal of the catalogue and arg fits it:
// only denied takes an arg (a shell verb or tool name, 1–signalArgMax
// characters of [A-Za-z0-9_.:/-]); every other id takes none. An arg is a
// name, never text (AGENTLOG-01).
func ValidSignal(id, arg string) bool {
	if _, ok := signalLabels[id]; !ok {
		return false
	}
	if arg == "" {
		return true
	}
	if id != SignalDenied || len(arg) > signalArgMax {
		return false
	}
	for _, c := range arg {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.:/-", c)
		if !ok {
			return false
		}
	}
	return true
}

// SignalLabel is the English label of a signal with its arg; an unknown id
// is its own label.
func SignalLabel(id, arg string) string {
	if id == SignalDenied && arg != "" {
		return "denied " + arg + " calls per session"
	}
	if l, ok := signalLabels[id]; ok {
		return l
	}
	return id
}

// SignalCounts are a window's signal counts (owner_wait and spec_findings
// are the coach's own metrics, not counts). The first four are the
// denominators of the rates (Per). Sessions: the sessions with an event in the
// window the counters read; FactsSessions those of them with the v2 facts, the
// only ones whose denials and interrupts are measured. An agent whose import
// stores no compaction or no blocked call has none of its sessions in that
// rate, for a missing event says nothing there: CompactionSessions are the
// Sessions, DenialSessions the FactsSessions, of the agents that do
// (harness.AnalyticsReport). DeniedByVerb counts the denied shell
// calls by their verb's first word, DeniedByTool every denied call by its
// tool: the two never mix, so a shell verb never reads as a tool.
type SignalCounts struct {
	Sessions, FactsSessions, CompactionSessions, DenialSessions                            int
	RepeatRuns, FailStreaks, SerialSubagents, Compactions, RepeatReads, Denied, Interrupts int
	DeniedByVerb, DeniedByTool                                                             map[string]int
}

// Add adds o's counts to c.
func (c *SignalCounts) Add(o SignalCounts) {
	c.Sessions += o.Sessions
	c.FactsSessions += o.FactsSessions
	c.CompactionSessions += o.CompactionSessions
	c.DenialSessions += o.DenialSessions
	c.RepeatRuns += o.RepeatRuns
	c.FailStreaks += o.FailStreaks
	c.SerialSubagents += o.SerialSubagents
	c.Compactions += o.Compactions
	c.RepeatReads += o.RepeatReads
	c.Denied += o.Denied
	c.Interrupts += o.Interrupts
	c.DeniedByVerb = addCounts(c.DeniedByVerb, o.DeniedByVerb)
	c.DeniedByTool = addCounts(c.DeniedByTool, o.DeniedByTool)
}

func addCounts(dst, src map[string]int) map[string]int {
	if dst == nil && len(src) > 0 {
		dst = make(map[string]int, len(src))
	}
	for k, v := range src {
		dst[k] += v
	}
	return dst
}

// Per is the number of sessions a signal's count is a rate over, those that
// measure it (SignalCounts): 0 means not measured, never a rate of 0.
func (c SignalCounts) Per(id string) int {
	switch id {
	case SignalCompactions:
		return c.CompactionSessions
	case SignalDenied:
		return c.DenialSessions
	case SignalInterrupts:
		return c.FactsSessions
	}
	return c.Sessions
}

// CountSignals counts the signals over the sessions of in. What an
// occurrence is (its task, its run's place, its streak, its subagent's kind)
// is resolved from the whole session; only the occurrences whose time is in
// the window [in.Since, in.Now) are counted (a zero bound is open; a ts that
// does not parse is in no window), so a session spanning two windows counts
// each occurrence in exactly one. Each counter groups as its hint does but
// keeps none of the hint's reporting thresholds: build & test runs after the
// first of their H1 scope and verb (runGroups); failures in same-verb
// streaks of FailLoop+ (failStreaks, H5); foreground subagents started only
// after every earlier one ended (serialRuns, H3); compactions; reads of a
// file read before with no edit in between (readRuns, C3); every denied
// call and the interrupts plus rejections, from Trouble over the window's
// events of the sessions it measured (T2, T3).
func CountSignals(in HintInput, sessions []string) SignalCounts {
	c := SignalCounts{DeniedByVerb: map[string]int{}, DeniedByTool: map[string]int{}}
	inWindow := func(at time.Time) bool {
		return !at.IsZero() && (in.Since.IsZero() || !at.Before(in.Since)) && (in.Now.IsZero() || at.Before(in.Now))
	}
	cut := map[string][]agentlogdb.AgentReportEvent{}
	for _, sid := range sessions {
		for _, e := range in.Events[sid] {
			if inWindow(tsOf(e)) {
				cut[sid] = append(cut[sid], e)
			}
		}
	}
	// Known edge: sessions that ended before Since are not loaded, so the
	// first run or read of a scope that happened in such a session is
	// unseen and a window undercounts repeats at its start edge — the same
	// for the baseline and the verdict windows.
	runs, _ := runGroups(in, sessions, in.Events)
	for _, rs := range runs {
		slices.SortStableFunc(rs, func(a, b timedEvent) int { return a.at.Compare(b.at) })
		for _, r := range rs[min(len(rs), 1):] {
			if inWindow(r.at) {
				c.RepeatRuns++
			}
		}
	}
	var reads readRuns
	for _, sid := range sessions {
		if len(cut[sid]) == 0 {
			continue
		}
		c.Sessions++
		compactions := reportRow(in.agentOf(sid)).CountsCompactions
		if compactions {
			c.CompactionSessions++
		}
		evs := in.Events[sid]
		failed, _ := failStreaks(evs, inWindow)
		for n := range maps.Values(failed) {
			c.FailStreaks += n
		}
		c.SerialSubagents += serialRuns(evs, inWindow)
		reads.reset()
		for _, e := range evs {
			at := tsOf(e)
			if at.IsZero() {
				continue // undated: in no window, and no read run's context either
			}
			ok := inWindow(at)
			switch e.Kind {
			case "compaction":
				if ok && compactions {
					c.Compactions++
				}
			case "tool":
				if j := reads.see(e); j >= 0 && reads.runs[j].n > 1 && ok {
					c.RepeatReads++
				}
			}
		}
	}
	var measured []agentlogdb.AgentReportSession
	for _, s := range in.Trouble.measured {
		if len(cut[s.SessionUUID]) > 0 { // cut holds only the given sessions
			measured = append(measured, s)
		}
	}
	c.FactsSessions = len(measured)
	tr := Trouble(measured, cut, nil, in.Now)
	for _, s := range measured {
		if reportRow(s.Agent).CountsDenials {
			c.DenialSessions++
		}
	}
	for _, d := range tr.denials {
		n := 0
		for _, s := range d.sessions {
			if reportRow(s.agent).CountsDenials {
				n += s.count
			}
		}
		if n == 0 {
			continue
		}
		c.Denied += n
		c.DeniedByTool[d.Tool] += n
		if f := strings.Fields(d.Target); d.Tool == "Bash" && len(f) > 0 {
			c.DeniedByVerb[f[0]] += n
		}
	}
	c.Interrupts = tr.Interrupts + tr.Rejections
	return c
}

// serialRuns counts a session's foreground subagents that started, in the
// window keep accepts, only after every earlier one had ended: run back to
// back instead of alongside (H3). The spans and their kinds come from every
// event of the session; subagents starting at the same time ran alongside,
// and the session's first one is not counted.
func serialRuns(evs []agentlogdb.AgentReportEvent, keep func(time.Time) bool) int {
	var fg []subagentSpan
	for _, s := range subagentSpans(evs) { // in start order
		if !s.background {
			fg = append(fg, s)
		}
	}
	n := 0
	var end time.Time
	for i := 0; i < len(fg); {
		j := i + 1
		for j < len(fg) && fg[j].start.Equal(fg[i].start) {
			j++
		}
		if i > 0 && j == i+1 && !fg[i].start.Before(end) && keep(fg[i].start) {
			n++
		}
		for _, s := range fg[i:j] {
			if s.end.After(end) {
				end = s.end
			}
		}
		i = j
	}
	return n
}

// ownerShareOf is H4's measure over the sessions: the owner's share of their
// active time, 0 with none.
func ownerShareOf(in HintInput, sessions []string) float64 {
	var owner, active int64
	for _, sid := range sessions {
		t := in.Sessions[sid].Time
		owner += t.OwnerMS
		active += t.ActiveMS
	}
	if active <= 0 {
		return 0
	}
	return float64(owner) / float64(active)
}

// setValues gives each mapped hint its Signal and Value when its signal
// counted something: the count per session of in.Signals (counted here when
// nil), H4 the owner share.
//
// Both are over the sessions of the hint's own agents, all of the period's
// or some: a hint of agents whose log does not store the event (Per 0) has
// neither.
func setValues(in HintInput, sessions, period []string, hs []Hint) {
	counted := map[string]*SignalCounts{}
	if in.Signals != nil {
		counted[strings.Join(period, "\n")] = in.Signals
	}
	for i := range hs {
		own := sessions
		agents := slices.DeleteFunc(slices.Clone(period), func(a string) bool { return !slices.Contains(hs[i].Agents, a) })
		if len(agents) < len(period) {
			own = in.sessionsOf(sessions, agents)
		}
		sig, ok := HintSignal[hs[i].ID]
		if !ok {
			continue
		}
		var v float64
		if sig == SignalOwnerWait {
			v = ownerShareOf(in, own)
		} else {
			key := strings.Join(agents, "\n")
			c := counted[key]
			if c == nil {
				counts := CountSignals(in, own)
				c = &counts
				counted[key] = c
			}
			if n := c.Per(sig); n > 0 {
				v = float64(c.Count(sig, "")) / float64(n)
			}
		}
		if v > 0 {
			hs[i].Signal, hs[i].Value = sig, v
		}
	}
}

// Count is the count of a counted signal: denied with an arg reads the verb
// map when the arg is there, else the tool map (never their sum: a verb is a
// lower-case shell name, a tool a tool name, so a clash means the verb). Any
// other id (owner_wait, spec_findings, none, unknown) is 0.
func (c SignalCounts) Count(id, arg string) int {
	switch id {
	case SignalRepeatRuns:
		return c.RepeatRuns
	case SignalFailStreaks:
		return c.FailStreaks
	case SignalSerialSubagents:
		return c.SerialSubagents
	case SignalCompactions:
		return c.Compactions
	case SignalRepeatReads:
		return c.RepeatReads
	case SignalDenied:
		if arg == "" {
			return c.Denied
		}
		if n, ok := c.DeniedByVerb[arg]; ok {
			return n
		}
		return c.DeniedByTool[arg]
	case SignalInterrupts:
		return c.Interrupts
	}
	return 0
}
