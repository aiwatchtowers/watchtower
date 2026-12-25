package copilot

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// Agent analytics of a Copilot session (Decision B): agentlog.Scan lists the
// workbench's copilot terminal sessions, finds each one's own
// session-state/<id>/events.jsonl here (locateSessionLog: the resolved
// session-state folder, no symlink below it; the folder is never walked, so a
// session Watchtower did not start is never read) and reads it with ParseSessionLog: the feed's line
// reader (eventLine, knownEvents) mapped to analytics rows under agent
// "copilot". Rows and the read offset commit in one transaction with the
// offset compare-and-set (agentlogdb.ApplyAgentLogBatch); Copilot is the
// file's only writer, Watchtower only reads it.

// analyticsParserVersion is stamped on a Copilot log's file row; a change
// rereads every Copilot log from 0. 3 is the first version the report reads
// as measured (agentReport's floors).
const analyticsParserVersion = 3

// AnalyticsRoots is none: there is no folder to walk, each session's own log is looked up
// (SessionLogFile).
func (Module) AnalyticsRoots(harness.Env) []string { return nil }

// AnalyticsReport implements harness.Analytics. Copilot talks to many vendors, and none of their cache
// rules is known here. The report picks ShellReadText by dollars, which a Copilot call has none of
// (usage), so its texts wait for a price; without them the report would fall back to Claude Code's.
func (Module) AnalyticsReport() harness.AnalyticsReport {
	return harness.AnalyticsReport{ShellReadText: ".copilot", PauseKeepsCache: true}
}

// SessionLogFile is the session's events.jsonl under the Copilot home e
// names for it (homeDir; agentlog.SessionLogs), in its one canonical spelling; the stored
// path is not followed (locateSessionLog). The search for the home keeps the
// same rule: a log behind a symlink is not opened, not even to see whether
// that home is the session's. When the log is found nowhere, the session's
// own recorded home answers, so one that cannot be read is an error, not a
// missing log.
func (Module) SessionLogFile(e harness.Env, sessionID, _ string) (string, bool, error) {
	e.Session = sessionID
	homes := func() []string {
		homes, _ := recordedHomes(e.LaunchDir) // unreadable: no record
		return homes
	}
	p, ok, err := locateSessionLog(homeDirIn(e, homes, holdsPlainLog), sessionID)
	if ok || err != nil || e.Overrides[ID].Home != nil {
		return p, ok, err
	}
	own := recordedHomeIn(e.LaunchDir, sessionID, func() []string { return nil }, holdsPlainLog)
	return locateSessionLog(own, sessionID)
}

// SessionLogParserVersion is analyticsParserVersion (agentlog.SessionLogs).
func (Module) SessionLogParserVersion() int { return analyticsParserVersion }

// ParseSessionLog reads complete lines of events.jsonl from r (positioned
// at startOffset) into the rows of session o.SessionUUID, the terminal
// session row's id (agentlog.SessionLogs). Like the feed reader, a final
// line without '\n' waits for the next scan, an over-long line is counted in
// LongLines, a line that is no JSON or of a type knownEvents lacks is
// counted in Unknown, and Consumed is the new offset minus startOffset. With
// o.MaxRows it stops after the line that brings the rows to MaxRows (More).
//
// Rows. Keys are the session and the line's offset (an append-only log
// keeps both), so a re-read of the same line upserts the same row, except a
// tool, keyed by its call id so its result pairs with it:
//   - owner_turn per user.message (the Watchtower brief is a hook turn) and
//     per abort (trigger interrupt);
//   - api_call per session.usage_record, its tokens as written (absent
//     fields are 0) and no USD price: Copilot bills in premium requests, so
//     the call is cost 0, CostEstimated ("no price");
//   - tool per tool.execution_start (pending), its result from
//     tool.execution_complete, or "denied" from a denying
//     permission.completed: the completion that follows a denial is stored
//     with KeepDenied, so the denial stands whether the two lines land in
//     one slice, two slices or two scans;
//   - the session's billed AI units (ReportedNanoAIU, nano-AIU, not USD)
//     from the last session.usage_checkpoint, a running total.
//
// A relative file-tool path resolves against the session's working
// directory (the first session.start's context.cwd that is set; a read past
// the head gets it as o.SessionCWD and hands it on as ParseResult.SessionCWD), then
// is cut to the workbench folder.
//
// No message text, tool argument or output is stored (AGENTLOG-01).
func (Module) ParseSessionLog(r io.Reader, startOffset int64, o agentlog.ParseOptions) (*agentlog.ParseResult, error) {
	if o.SessionUUID == "" {
		return nil, errors.New("parsing a copilot session log: no session id")
	}
	p := &analyticsParser{o: o, fromStart: startOffset == 0, cwd: o.SessionCWD,
		res: &agentlog.ParseResult{Sessions: map[string]*agentlogdb.AgentLogSession{}, Unknown: map[string]int{}}}
	br := bufio.NewReaderSize(r, 64<<10)
	off := startOffset
	for {
		raw, n, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("reading copilot events: %w", err)
			}
			break
		}
		lineOff := off
		off += n
		p.res.Consumed += n
		if raw == nil {
			p.res.LongLines++
		} else {
			p.handle(raw, lineOff)
		}
		if o.MaxRows > 0 && len(p.res.Events)+len(p.res.ToolResults) >= o.MaxRows {
			p.res.More = true
			break
		}
	}
	p.res.SessionCWD = p.cwd
	return p.res, nil
}

type analyticsParser struct {
	o         agentlog.ParseOptions
	res       *agentlog.ParseResult
	fromStart bool   // read from offset 0: the first line's time may start the session
	model     string // the last model this read saw
	cwd       string // the session's working directory: ParseOptions.SessionCWD, else the first session.start's that names one
}

// analyticsData is the subset of a line's data the importer reads; text is
// decoded only to classify a turn, never stored.
type analyticsData struct {
	Content    *string `json:"content"`
	StartTime  string  `json:"startTime"`
	NewModel   string  `json:"newModel"`
	ToolCallID string  `json:"toolCallId"`
	ToolName   string  `json:"toolName"`
	// Arguments is read by argString, field by field, for the mapped
	// tools only: another tool's arguments of any shape never cost the
	// call its id and name.
	Arguments json.RawMessage `json:"arguments"`
	// TotalNanoAiu is session.usage_checkpoint's running total of billed
	// AI units (nano-AIU).
	TotalNanoAiu *int64 `json:"totalNanoAiu"`
	Success      *bool  `json:"success"`
	// Result is a tool.execution_complete's output (measured, not stored)
	// or a permission.completed's decision ({kind}).
	Result  json.RawMessage `json:"result"`
	Context *struct {
		CWD    string `json:"cwd"`
		Branch string `json:"branch"`
	} `json:"context"`
	Usage *struct {
		Model            string `json:"model"`
		InputTokens      int64  `json:"inputTokens"`
		OutputTokens     int64  `json:"outputTokens"`
		CacheReadTokens  int64  `json:"cacheReadTokens"`
		CacheWriteTokens int64  `json:"cacheWriteTokens"`
		ReasoningTokens  int64  `json:"reasoningTokens"`
	} `json:"usage"`
}

func (p *analyticsParser) handle(raw []byte, off int64) {
	var l eventLine
	if json.Unmarshal(raw, &l) != nil {
		p.res.Unknown["<invalid>"]++
		return
	}
	if !knownEvents[l.Type] {
		p.res.Unknown[l.Type]++
		return
	}
	var d analyticsData
	if len(l.Data) > 0 && json.Unmarshal(l.Data, &d) != nil {
		p.res.Unknown["<invalid>"]++
		return
	}
	s := p.session(l.Timestamp)
	switch l.Type {
	case "session.start":
		// The first start that names a cwd sets the session's cwd and
		// branch, in the read and in the stored row alike (the row keeps
		// its first home_cwd): once a cwd is known — from this read or
		// seeded as o.SessionCWD — a later start (a resume) changes
		// neither. The signal is the known cwd, not the read's offset: a
		// slice can end before the first start (importable lines precede
		// it), and a start without a cwd leaves it to the next one.
		if p.cwd == "" && d.Context != nil && d.Context.CWD != "" {
			p.cwd = d.Context.CWD
			s.HomeCWD, s.GitBranch = d.Context.CWD, d.Context.Branch
		}
		s.StartedAt = cmp.Or(d.StartTime, l.Timestamp, s.StartedAt)
	case "session.model_change":
		p.setModel(s, d.NewModel)
	case "user.message":
		if d.Content == nil {
			p.res.Unknown[l.Type]++ // a renamed text field of a newer CLI: counted, as the feed does
			return
		}
		p.add(l, off, agentlogdb.AgentLogEvent{Key: p.lineKey("owner_turn", off), Kind: "owner_turn", Trigger: turnTrigger(*d.Content)})
	case "abort":
		p.add(l, off, agentlogdb.AgentLogEvent{Key: p.lineKey("owner_turn", off), Kind: "owner_turn", Trigger: "interrupt"})
	case "session.usage_record":
		p.usage(l, off, d, s)
	case "session.usage_checkpoint":
		if d.TotalNanoAiu != nil { // a running total: the read's last one stands
			v := *d.TotalNanoAiu
			s.ReportedNanoAIU = &v
		}
	case "tool.execution_start":
		if d.ToolCallID == "" {
			p.res.Unknown["<copilot-no-call-id>"]++
			return
		}
		name, target := toolTarget(d.ToolName, d.Arguments, p.o.Folder, p.cwd)
		p.add(l, off, agentlogdb.AgentLogEvent{Key: "tool:" + p.toolUseID(d.ToolCallID), Kind: "tool", Name: name, Target: target, Outcome: "pending"})
	case "permission.completed":
		p.permission(l, d)
	case "tool.execution_complete":
		p.complete(l, d)
	}
}

// session returns the read's one session row, widening its end to ts. Its
// start is session.start's, else the first line's of a read from offset 0;
// a later read leaves it "" (the stored start stays).
func (p *analyticsParser) session(ts string) *agentlogdb.AgentLogSession {
	s := p.res.Sessions[p.o.SessionUUID]
	if s == nil {
		s = &agentlogdb.AgentLogSession{SessionUUID: p.o.SessionUUID, Agent: string(ID), SourcePath: p.o.Path}
		if p.fromStart {
			s.StartedAt = ts
		}
		p.res.Sessions[p.o.SessionUUID] = s
	}
	if ts > s.EndedAt {
		s.EndedAt = ts
	}
	return s
}

func (p *analyticsParser) setModel(s *agentlogdb.AgentLogSession, model string) {
	if model != "" {
		p.model, s.Model = model, model
	}
}

// lineKey is a row's key from the session and the line's offset.
func (p *analyticsParser) lineKey(kind string, off int64) string {
	return kind + ":" + string(ID) + ":" + p.o.SessionUUID + "@" + strconv.FormatInt(off, 10)
}

// toolUseID is a tool row's pairing id: its key is "tool:" + this.
func (p *analyticsParser) toolUseID(callID string) string {
	return string(ID) + ":" + p.o.SessionUUID + ":" + callID
}

func (p *analyticsParser) add(l eventLine, off int64, e agentlogdb.AgentLogEvent) {
	e.SessionUUID, e.TS, e.SrcPath, e.SrcOffset = p.o.SessionUUID, l.Timestamp, p.o.Path, off
	p.res.Events = append(p.res.Events, e)
}

// usage stores one model call of a session.usage_record. Copilot's
// inputTokens are stored as written: whether they include the cached part
// is not documented (capture 1.0.125 carried zeros).
func (p *analyticsParser) usage(l eventLine, off int64, d analyticsData, s *agentlogdb.AgentLogSession) {
	if d.Usage == nil {
		p.res.Unknown["<copilot-usage-no-usage>"]++
		return
	}
	u := d.Usage
	p.setModel(s, u.Model)
	usd, known := agentlog.CostFor(string(ID), p.model, "", u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, 0)
	p.add(l, off, agentlogdb.AgentLogEvent{Key: p.lineKey("api_call", off), Kind: "api_call", Name: p.model,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadTokens,
		CacheWrite5mTokens: u.CacheWriteTokens, ThinkingTokens: u.ReasoningTokens,
		CostUSD: usd, CostEstimated: !known, PriceVersion: agentlog.PriceVersion})
}

// permission records a denying permission.completed as the tool's result
// (the owner rejected it interactively, or a rule did); its
// tool.execution_complete, in this read or a later one, carries KeepDenied
// and is not stored over it. A grant stores nothing: the completion carries
// the outcome.
func (p *analyticsParser) permission(l eventLine, d analyticsData) {
	var decision struct {
		Kind string `json:"kind"`
	}
	if d.ToolCallID == "" || json.Unmarshal(d.Result, &decision) != nil || !strings.HasPrefix(decision.Kind, "denied") {
		return
	}
	class := "permission-rule"
	if strings.Contains(decision.Kind, "interactively") {
		class = "user-rejected"
	}
	p.res.ToolResults = append(p.res.ToolResults, agentlogdb.AgentToolResult{ToolUseID: p.toolUseID(d.ToolCallID),
		TS: l.Timestamp, Outcome: "denied", ErrorClass: class})
}

func (p *analyticsParser) complete(l eventLine, d analyticsData) {
	if d.ToolCallID == "" {
		p.res.Unknown["<copilot-no-call-id>"]++
		return
	}
	r := agentlogdb.AgentToolResult{ToolUseID: p.toolUseID(d.ToolCallID), TS: l.Timestamp, Outcome: "ok", KeepDenied: true}
	if len(d.Result) > 0 {
		r.ResultBytes = agentlog.ResultSize(d.Result)
	}
	if d.Success != nil && !*d.Success {
		r.Outcome, r.ErrorClass = "error", agentlog.ClassOther
		if shellTools[d.ToolName] {
			r.ErrorClass = agentlog.ClassExitCode
		}
	}
	p.res.ToolResults = append(p.res.ToolResults, r)
}

// turnTrigger classifies an owner prompt: the Watchtower brief is a hook
// turn, anything else as agentlog.TurnTrigger.
func turnTrigger(text string) string {
	if strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), sessionfeed.BriefPrefix) {
		return "hook"
	}
	return agentlog.TurnTrigger(text)
}

// shellTools run a shell command whose line is in arguments.command.
var shellTools = map[string]bool{"bash": true, "shell": true, "powershell": true}

// fileTools map Copilot's file tools to the stored names; their path is in
// arguments.path. Only bash was observed (capture 1.0.125); these names are
// the CLI's documented built-ins.
var fileTools = map[string]string{"view": "Read", "edit": "Edit", "str_replace": "Edit", "create": "Write"}

// toolTarget maps a tool call to the stored name and content-free target:
// a shell call is "Bash" with ShellTarget's program, a file tool its
// folder-relative path (a relative one joined to cwd, else folder), anything else its name with no target ("other"
// when the name has no program shape).
func toolTarget(tool string, args json.RawMessage, folder, cwd string) (name, target string) {
	if shellTools[tool] {
		return "Bash", agentlog.ShellTarget(argString(args, "command"))
	}
	if n, ok := fileTools[tool]; ok {
		path := argString(args, "path")
		if path != "" && !filepath.IsAbs(path) {
			path = filepath.Join(cmp.Or(cwd, folder), path)
		}
		return n, agentlog.RelativeTarget(path, folder)
	}
	if !agentlog.IsProgramName(tool) {
		return "other", ""
	}
	return tool, ""
}

// argString is the string field key of a tool's arguments object; "" when
// the arguments are no object or the field is absent or no string.
func argString(args json.RawMessage, key string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return ""
	}
	var v string
	if json.Unmarshal(fields[key], &v) != nil {
		return ""
	}
	return v
}
