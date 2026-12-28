package agy

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// analyticsParserVersion is stamped on a transcript's file row; a change
// rereads every transcript from 0. 3 is the first version the report reads as
// measured (agentreport's floors).
const analyticsParserVersion = 3

// AnalyticsRoots implements harness.Analytics: none, as no folder is walked.
// Only the transcript of a session's own row is read (SessionLogFile).
func (module) AnalyticsRoots(harness.Env) []string { return nil }

// AnalyticsReport implements harness.Analytics. The transcript tells a refused
// call from a failed one and has a step for a compaction. Gemini's prompt cache
// lives by the vendor's own rules.
func (module) AnalyticsReport() harness.AnalyticsReport {
	return harness.AnalyticsReport{TextVariant: "." + string(ID), CountsCompactions: true, CountsDenials: true, PauseKeepsCache: true}
}

// SessionLogParserVersion implements agentlog.SessionLogs.
func (module) SessionLogParserVersion() int { return analyticsParserVersion }

// SessionLogFile implements agentlog.SessionLogs: the full transcript of
// conversation sessionID in agy's home, with no link below the folder of
// conversations. The stored path is not followed: one that passes the same
// checks is this file, and any other is not this conversation's.
func (module) SessionLogFile(e harness.Env, sessionID, _ string) (string, bool, error) {
	home := adapter{}.Home(e)
	if home == "" || !conversationRe.MatchString(sessionID) {
		return "", false, nil
	}
	brain, err := filepath.EvalSymlinks(filepath.Join(home, "brain"))
	if err == nil {
		brain, err = plainTranscript(brain, sessionID)
	}
	if err == nil {
		return brain, isFile(brain), nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errRefused) {
		return "", false, nil
	}
	return "", false, fmt.Errorf("finding agy's transcript: %w", err)
}

// ParseSessionLog implements agentlog.SessionLogs. It reads the complete lines
// of a transcript from startOffset on into the rows of session o.SessionUUID:
//   - owner_turn for each prompt, told apart as the feed does, for a subagent's
//     answer (the agent waited for it), and for an interrupt;
//   - api_call for each answer, with tokens 0 where agy wrote none;
//   - tool for each call of an answer, with its result;
//   - api_call and compaction for a compaction: its step names no model.
//
// A row's key is the session and its step's step_index, so the same step read
// again is the same row, also in a file written anew (AGENTLOG-03). A step
// without such a number gives no row. No text, argument or output is stored (AGENTLOG-01).
//
// A result names no call, so an answer is read together with its results. While
// one of them may still come, Consumed stays before the answer: what is known
// is returned, and the next read starts with the answer again. A slice
// (o.MaxRows) is not cut there either.
func (module) ParseSessionLog(r io.Reader, startOffset int64, o agentlog.ParseOptions) (*agentlog.ParseResult, error) {
	if o.SessionUUID == "" {
		return nil, errors.New("parsing an agy transcript: no session id")
	}
	p := &importer{o: o, fromStart: startOffset == 0, res: &agentlog.ParseResult{
		Sessions: map[string]*agentlogdb.AgentLogSession{}, Unknown: map[string]int{}, SessionCWD: o.SessionCWD}}
	full := func() bool { return o.MaxRows > 0 && len(p.res.Events)+len(p.res.ToolResults) >= o.MaxRows }
	br := bufio.NewReaderSize(r, 64<<10)
	for off := startOffset; ; {
		line, n, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("reading an agy transcript: %w", err)
			}
			p.flush(false) // of an answer that is still open
			return p.res, nil
		}
		s, kind := decodeStep(line)
		index, ok := s.index()
		if kind == lineStep && !ok {
			kind = lineOther // no key for its rows
		}
		if line != nil && kind == lineStep && s.Type == stepModel {
			p.flush(true) // no result of the answer before comes any more
			p.res.Consumed = off - startOffset
			if full() {
				p.res.More = true
				return p.res, nil
			}
		}
		p.line(place{off, index}, line, s, kind)
		off += n
		if p.unit.calls.open() {
			continue
		}
		p.flush(true)
		p.res.Consumed = off - startOffset
		if full() {
			p.res.More = true
			return p.res, nil
		}
	}
}

// importer turns the steps of one conversation into analytics rows.
type importer struct {
	o         agentlog.ParseOptions
	res       *agentlog.ParseResult
	fromStart bool // the read starts at offset 0: its first time starts the session
	unit      unit
}

// place is where a step is: its line's offset, and its number, which keys its rows.
type place struct{ off, index int64 }

// unit is an answer and the results of its calls.
type unit struct {
	in      place
	calls   calls
	results []*agentlogdb.AgentToolResult // of the call at the same index; nil: none
	stopped time.Time                     // the owner interrupted the answer or a call of it
	refused bool                          // a call was denied: a canceled one beside it is no interrupt
}

// line maps the line at in (nil: over the limit), decoded as s.
func (p *importer) line(in place, line []byte, s feedStep, kind lineKind) {
	switch {
	case line == nil:
		p.res.LongLines++
		p.unit.calls.missed("")
		return
	case len(strings.TrimSpace(string(line))) == 0:
		return
	case kind != lineStep:
		typ := s.Type
		if kind == lineBad {
			typ = "<invalid>"
		}
		p.unknown(typ)
		p.unit.calls.missed(s.Type)
		return
	}
	at := s.at()
	p.session(at)
	switch s.Type {
	case stepUser:
		if trigger := promptTrigger(s.ownerText()); trigger != "" {
			p.add(in, "owner_turn", at, agentlogdb.AgentLogEvent{Trigger: trigger})
		} else {
			p.unknown(s.Type)
		}
	case stepModel:
		p.answer(in, line, s)
	case stepResult:
		p.toolResult(line, s)
	case stepCompact:
		p.compaction(in, line, s)
	case stepSystem:
		// Who sent it: agy itself, a hook (the brief), or a subagent that answers.
		if _, ok := s.injected(); ok {
			break
		}
		if sender, _, ok := s.message(); !ok {
			p.unknown(s.Type)
		} else if sender != "system" {
			p.add(in, "owner_turn", at, agentlogdb.AgentLogEvent{Trigger: "notification"})
		}
	}
}

// promptTrigger says who a prompt is from, "" for one without text: the owner,
// the start brief or a local command (hook), or what Watchtower or another
// agent typed (notification).
func promptTrigger(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	e, ok := promptEntry("", text)
	switch {
	case !ok || e.Kind == sessionfeed.KindBrief:
		return "hook"
	case e.Kind != sessionfeed.KindOwner || sessionfeed.TypedByOthers(e.Text):
		return "notification"
	}
	return "owner"
}

// answer stores the model's call and the tool calls it asks for.
func (p *importer) answer(in place, line []byte, s feedStep) {
	p.unit = unit{in: in, calls: callsOf(s)}
	p.unit.results = make([]*agentlogdb.AgentToolResult, len(p.unit.calls.all))
	at := s.at()
	if s.Status == stepCanceled {
		p.unit.stopped = at
	}
	if s.Model != "" {
		p.session(at).Model = s.Model
	}
	p.apiCall(in, line, s)
	for i, c := range p.unit.calls.all {
		name, target := c.stored(p.o.Folder)
		p.add(in, "tool", at, agentlogdb.AgentLogEvent{Key: "tool:" + p.toolUseID(in, i), Name: name, Target: target, Outcome: "pending"})
	}
}

// compaction stores the model's call that wrote the summary, and the
// compaction. The size after it is not told.
func (p *importer) compaction(in place, line []byte, s feedStep) {
	before := p.apiCall(in, line, s)
	if s.Status != stepDone {
		p.unknown("<agy-status>")
		return
	}
	e := agentlogdb.AgentLogEvent{}
	if before > 0 {
		e.PreTokens = &before
	}
	p.add(in, "compaction", s.at(), e)
}

// apiCall stores the model's call of step s and returns its context's size.
func (p *importer) apiCall(in place, line []byte, s feedStep) int64 {
	var u struct {
		Input  int64 `json:"input_tokens"` // without the cached ones
		Cached int64 `json:"cache_read_tokens"`
		Output int64 `json:"output_tokens"`
	}
	if json.Unmarshal(line, &u) != nil || min(u.Input, u.Cached, u.Output) < 0 {
		p.unknown("<agy-usage>")
		u.Input, u.Cached, u.Output = 0, 0, 0
	}
	usd, known := agentlog.CostFor(string(ID), s.Model, "", u.Input, u.Output, u.Cached, 0, 0)
	p.add(in, "api_call", s.at(), agentlogdb.AgentLogEvent{Name: s.Model,
		InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.Cached,
		CostUSD: usd, CostEstimated: !known, PriceVersion: agentlog.PriceVersion})
	return u.Input + u.Cached
}

// toolResult gives the result s to its call (calls.match).
func (p *importer) toolResult(line []byte, s feedStep) {
	u := &p.unit
	if !u.calls.open() {
		p.unknown("<agy-result-no-call>")
		return
	}
	r := p.outcome(line, s)
	u.refused = u.refused || r.Outcome == "denied"
	i, moved, _ := u.calls.match(s)
	switch {
	case i < 0 && u.calls.unsure:
		return
	case i < 0: // only a subagent's start was awaited
		p.unknown("<agy-result-no-call>")
		return
	}
	// The result that call i had is of the next one, and so on.
	for j, late := i+1, u.results[i]; j <= moved; j++ {
		if !u.calls.all[j].made {
			if late == nil {
				late = notTold()
			}
			late, u.results[j] = u.results[j], late
		}
	}
	u.results[i] = r
}

// notTold is the result of a call whose end is not known. It is stored, as an
// earlier read may have given the call another one's.
func notTold() *agentlogdb.AgentToolResult { return &agentlogdb.AgentToolResult{Outcome: "pending"} }

// outcome is the result s without its call.
func (p *importer) outcome(line []byte, s feedStep) *agentlogdb.AgentToolResult {
	var exit struct {
		Code int `json:"exit_code"`
	}
	size := int64(len(s.Content))
	r := &agentlogdb.AgentToolResult{TS: stamp(s.ended()), ResultBytes: &size}
	switch {
	case s.Status == stepDone && json.Unmarshal(line, &exit) != nil:
		p.unknown("<agy-exit-code>")
		return notTold()
	case s.Status == stepDone && exit.Code != 0:
		r.Outcome, r.ErrorClass = "error", agentlog.ClassExitCode
	case s.Status == stepDone:
		r.Outcome = "ok"
	case s.Status == stepCanceled:
		r.Outcome = "interrupted"
	case s.Status == stepError && strings.Contains(s.Error, ownerDeclined):
		r.Outcome, r.ErrorClass = "denied", "user-rejected"
	case s.Status == stepError && strings.HasPrefix(s.Error, hookDenied):
		r.Outcome, r.ErrorClass = "denied", "permission-rule"
	case s.Status == stepError:
		r.Outcome, r.ErrorClass = "error", agentlog.ErrorClass(s.Error)
	default:
		p.unknown("<agy-status>")
		return notTold()
	}
	p.session(s.ended())
	return r
}

// flush adds what is known of the open answer's calls and leaves it. At most
// one interrupt is stored for an answer, under the answer's key. Not final:
// more results may come, and one of them can say that a canceled call was no
// interrupt. A stored row is never taken back, so none is stored on that ground.
func (p *importer) flush(final bool) {
	u := p.unit
	p.unit = unit{}
	for i, r := range u.results {
		if r == nil {
			continue
		}
		r.ToolUseID = p.toolUseID(u.in, i)
		p.res.ToolResults = append(p.res.ToolResults, *r)
		if final && r.Outcome == "interrupted" && !u.refused && u.stopped.IsZero() {
			u.stopped, _ = time.Parse(time.RFC3339Nano, r.TS)
		}
	}
	if !u.stopped.IsZero() {
		p.add(u.in, "owner_turn", u.stopped, agentlogdb.AgentLogEvent{Trigger: "interrupt"})
	}
}

func (p *importer) unknown(typ string) { countUnknown(p.res.Unknown, typ) }

// session is the read's one session row, its end moved on to at.
func (p *importer) session(at time.Time) *agentlogdb.AgentLogSession {
	s := p.res.Sessions[p.o.SessionUUID]
	if s == nil {
		s = &agentlogdb.AgentLogSession{SessionUUID: p.o.SessionUUID, Agent: string(ID), SourcePath: p.o.Path}
		p.res.Sessions[p.o.SessionUUID] = s
	}
	ts := stamp(at)
	if p.fromStart && s.StartedAt == "" {
		s.StartedAt = ts
	}
	s.EndedAt = max(s.EndedAt, ts)
	return s
}

// rowID names the step at in, the same in every read of the conversation.
func (p *importer) rowID(in place) string {
	return string(ID) + ":" + p.o.SessionUUID + "@" + strconv.FormatInt(in.index, 10)
}

// toolUseID is the id that pairs call i of the answer at in with its result.
func (p *importer) toolUseID(in place, i int) string { return p.rowID(in) + "." + strconv.Itoa(i) }

// add stores a row of the step at in, keyed by it unless e has a key.
func (p *importer) add(in place, kind string, at time.Time, e agentlogdb.AgentLogEvent) {
	if e.Key == "" {
		e.Key = kind + ":" + p.rowID(in)
	}
	e.Kind, e.SessionUUID, e.TS, e.SrcPath, e.SrcOffset = kind, p.o.SessionUUID, stamp(at), p.o.Path, in.off
	p.res.Events = append(p.res.Events, e)
}

// stamp is at as the ledger compares times, "" for none.
func stamp(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

// stored is a call's name in the ledger, by Claude Code's where the report
// knows one, and a target that quotes nothing: a command's program, a file's
// path in folder, a subagent's type.
func (c call) stored(folder string) (name, target string) {
	switch c.name {
	case "run_command":
		return "Bash", agentlog.ShellTarget(c.text("CommandLine"))
	case "read_file":
		if path := c.text("Path"); filepath.IsAbs(path) {
			target = agentlog.RelativeTarget(path, folder)
		}
		return "Read", target
	case toolSubagent:
		if typ := c.text("TypeName"); agentlog.IsProgramName(typ) {
			target = typ
		}
		return "Agent", target
	case "call_mcp_tool":
		name = "mcp__" + c.text("ServerName") + "__" + c.text("ToolName")
	default:
		name = c.name
	}
	if !agentlog.IsProgramName(name) {
		return "other", ""
	}
	return name, ""
}
