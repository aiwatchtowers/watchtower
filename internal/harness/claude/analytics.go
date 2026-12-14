package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
)

// claudeRecord is the subset of a Claude Code transcript line the core
// reads. Every field is optional; unknown fields are ignored.
type claudeRecord struct {
	Type               string          `json:"type"`
	Subtype            string          `json:"subtype"`
	SessionID          string          `json:"sessionId"`
	UUID               string          `json:"uuid"`
	ParentUUID         string          `json:"parentUuid"`
	PromptID           string          `json:"promptId"`
	Timestamp          string          `json:"timestamp"`
	CWD                string          `json:"cwd"`
	GitBranch          string          `json:"gitBranch"`
	RequestID          string          `json:"requestId"`
	IsMeta             bool            `json:"isMeta"`
	IsSidechain        bool            `json:"isSidechain"`
	IsAPIError         bool            `json:"isApiErrorMessage"`
	APIErrorStatus     json.RawMessage `json:"apiErrorStatus"`
	IsCompactSummary   bool            `json:"isCompactSummary"`
	AttributionSkill   string          `json:"attributionSkill"`
	ToolDenialKind     string          `json:"toolDenialKind"`
	PermissionDecision json.RawMessage `json:"permissionDecision"`
	ToolUseResult      json.RawMessage `json:"toolUseResult"`
	PRURL              string          `json:"prUrl"`
	TotalCostUSD       *float64        `json:"totalCostUSD"`
	Attachment         json.RawMessage `json:"attachment"`
	Rendered           []struct {
		Content string `json:"content"`
	} `json:"rendered"` // an attachment record's text as it entered the context (next to attachment)
	CompactMetadata *struct {
		Trigger    string `json:"trigger"`
		PreTokens  *int64 `json:"preTokens"`
		PostTokens *int64 `json:"postTokens"`
	} `json:"compactMetadata"`
	Shape *struct {
		System json.RawMessage `json:"system"`
		Tools  json.RawMessage `json:"tools"`
	} `json:"shape"`
	Message claudeMessage `json:"message"`
}

type claudeMessage struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Usage   *claudeUsage    `json:"usage"`
}

type claudeUsage struct {
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_input_tokens"`
	CacheCreation int64  `json:"cache_creation_input_tokens"`
	Speed         string `json:"speed"`
	ServiceTier   string `json:"service_tier"`
	OutputDetails *struct {
		Thinking int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	CacheBreakdown *struct {
		FiveMin int64 `json:"ephemeral_5m_input_tokens"`
		OneHour int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

// knownTypes are record types the core reads or deliberately ignores; any
// other type is counted in Unknown so format drift shows in `agents scan`.
var knownTypes = map[string]bool{
	"assistant": true, "user": true, "system": true, "attachment": true, "pr-link": true, "cost-state": true,
	"summary": true, "queue-operation": true, "last-prompt": true, "mode": true, "permission-mode": true,
	"ai-title": true, "file-history-snapshot": true, "file-history-delta": true, "api-request": true,
	"api-request-blob": true, "api-request-shape": true, "atis-latch": true, "bridge-session": true,
	"frame-link": true, "relocated": true, "worktree-state": true, "artifact-autoreact-ledger": true,
	"artifact-comment-monitor": true,
}

// parseAnalytics reads complete lines from r (positioned at startOffset) and
// returns the rows they produce. A final line without '\n' is left for the
// next scan; a bad line never fails the file.
func parseAnalytics(r io.Reader, startOffset int64, o agentlog.ParseOptions) (*agentlog.ParseResult, error) {
	p := &claudeParser{o: o, res: &agentlog.ParseResult{Sessions: map[string]*agentlogdb.AgentLogSession{}, Unknown: map[string]int{}},
		callIdx: map[string]int{}, toolIdx: map[string]int{}, skills: map[string]bool{},
		lanes: map[string]*laneParts{}, fromStart: startOffset == 0}
	for _, n := range o.KnownSkills {
		p.skills[n] = true
	}
	br := bufio.NewReaderSize(r, 64<<10)
	off := startOffset
	for {
		raw, n, complete, err := agentlog.NextLine(br, agentlog.MaxLineBytes)
		if !complete {
			break // EOF mid-line, or plain EOF: the rest waits for the next scan
		}
		lineOff := off
		off += n
		p.res.Consumed += n
		if raw == nil {
			p.res.LongLines++
		} else {
			p.handle(raw, lineOff)
		}
		if p.priorErr != nil {
			return nil, fmt.Errorf("reading the stored state of %s: %w", o.Path, p.priorErr)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("reading %s: %w", o.Path, err)
		}
		if o.MaxRows > 0 && len(p.res.Events)+len(p.res.ToolResults) >= o.MaxRows {
			p.res.More = true
			break
		}
	}
	for n := range p.skills {
		p.res.Skills = append(p.res.Skills, n)
	}
	p.emitContextParts()
	sort.Strings(p.res.Skills)
	return p.res, nil
}

type claudeParser struct {
	o       agentlog.ParseOptions
	res     *agentlog.ParseResult
	callIdx map[string]int  // api_call key → index in res.Events
	toolIdx map[string]int  // tool_use_id → index in res.Events
	skills  map[string]bool // KnownSkills plus every skill_listing attachment seen

	lanes     map[string]*laneParts // session uuid → this file's lane baseline parts
	laneOrder []string
	fromStart bool // read from offset 0: the lanes' starts are in this read

	priorErr error // PriorSkills or LaneBaseline failed: the parse fails, the file is retried next scan
}

// knowsSkill reports whether name is a listed skill, loading the listings
// before the start offset (PriorSkills) the first time a name is unknown.
func (p *claudeParser) knowsSkill(name string) bool {
	if !p.skills[name] && p.o.PriorSkills != nil {
		prior, err := p.o.PriorSkills()
		p.o.PriorSkills, p.priorErr, p.res.PriorLoaded = nil, err, true
		for _, n := range prior {
			p.skills[n] = true
		}
	}
	return p.skills[name]
}

// readTypes are the record types that produce sessions or events; one
// without a sessionId is counted, never stored (its event would have no
// session row).
var readTypes = map[string]bool{"assistant": true, "user": true, "system": true, "pr-link": true, "cost-state": true}

func (p *claudeParser) handle(raw []byte, off int64) {
	var rec claudeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		p.res.Unknown["<invalid>"]++
		return
	}
	if !knownTypes[rec.Type] {
		p.res.Unknown[rec.Type]++
		return
	}
	if rec.SessionID == "" {
		if readTypes[rec.Type] {
			p.res.Unknown["<no-session>"]++
			return
		}
	} else {
		p.touchSession(rec)
	}
	switch rec.Type {
	case "assistant":
		p.assistant(rec, off)
	case "user":
		p.user(rec, off)
	case "system":
		if rec.Subtype == "compact_boundary" {
			e := agentlogdb.AgentLogEvent{Key: p.recKey("compaction", rec, off), Kind: "compaction"}
			if m := rec.CompactMetadata; m != nil {
				e.Trigger, e.PreTokens, e.PostTokens = compactTrigger(m.Trigger), m.PreTokens, m.PostTokens
			}
			p.add(rec, off, e)
		}
	case "pr-link":
		if rec.PRURL != "" {
			p.add(rec, off, agentlogdb.AgentLogEvent{Key: "pr_link:" + rec.SessionID + ":" + rec.PRURL, Kind: "pr_link", Target: rec.PRURL})
		}
	case "cost-state":
		if s := p.res.Sessions[rec.SessionID]; s != nil && rec.TotalCostUSD != nil {
			v := *rec.TotalCostUSD
			s.ReportedCostUSD = &v
		}
	case "attachment":
		p.attachment(rec)
	case "api-request-shape":
		if rec.Shape != nil {
			p.addPart(rec.SessionID, "system", int64(len(rec.Shape.System)))
			p.addPart(rec.SessionID, "tools", int64(len(rec.Shape.Tools)))
		}
	}
}

func (p *claudeParser) touchSession(rec claudeRecord) {
	s := p.res.Sessions[rec.SessionID]
	if s == nil {
		s = &agentlogdb.AgentLogSession{SessionUUID: rec.SessionID, Agent: "claude", SourcePath: p.o.Path,
			StartedAt: rec.Timestamp, EndedAt: rec.Timestamp}
		p.res.Sessions[rec.SessionID] = s
	}
	if s.HomeCWD == "" && rec.CWD != "" {
		s.HomeCWD = rec.CWD
	}
	if s.GitBranch == "" && rec.GitBranch != "" {
		s.GitBranch = rec.GitBranch
	}
	if rec.Timestamp != "" {
		if s.StartedAt == "" || rec.Timestamp < s.StartedAt {
			s.StartedAt = rec.Timestamp
		}
		if rec.Timestamp > s.EndedAt {
			s.EndedAt = rec.Timestamp
		}
	}
}

// recKey is "<kind>:<record uuid>", or "<kind>:<src path>:<byte offset>"
// for a record without a uuid, so such records never share one row.
func (p *claudeParser) recKey(kind string, rec claudeRecord, off int64) string {
	if rec.UUID != "" {
		return kind + ":" + rec.UUID
	}
	return kind + ":" + p.o.Path + ":" + strconv.FormatInt(off, 10)
}

// add fills the common columns of e from rec and appends it.
func (p *claudeParser) add(rec claudeRecord, off int64, e agentlogdb.AgentLogEvent) int {
	e.SessionUUID, e.TS, e.UUID, e.ParentUUID, e.PromptID = rec.SessionID, rec.Timestamp, rec.UUID, rec.ParentUUID, rec.PromptID
	e.AgentID, e.IsSidechain = p.o.AgentID, rec.IsSidechain || p.o.Subagent
	e.SrcPath, e.SrcOffset = p.o.Path, off
	p.res.Events = append(p.res.Events, e)
	return len(p.res.Events) - 1
}

func (p *claudeParser) assistant(rec claudeRecord, off int64) {
	if rec.IsAPIError {
		p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("api_error", rec, off), Kind: "api_error",
			ErrorClass: apiErrorStatus(rec.APIErrorStatus)})
		return
	}
	m := rec.Message
	if m.Usage != nil && m.Model != "<synthetic>" && m.ID != "" {
		p.apiCall(rec, off)
	}
	p.toolUses(rec, off) // Task 4
}

func (p *claudeParser) apiCall(rec claudeRecord, off int64) {
	m, u := rec.Message, rec.Message.Usage
	key := m.ID + ":" + rec.RequestID
	if rec.RequestID == "" {
		key = m.ID + ":" + rec.SessionID
	}
	cw5, cw1h := u.CacheCreation, int64(0)
	if u.CacheBreakdown != nil && u.CacheBreakdown.FiveMin+u.CacheBreakdown.OneHour > 0 {
		cw5, cw1h = u.CacheBreakdown.FiveMin, u.CacheBreakdown.OneHour
	}
	usd, known := agentlog.Cost(m.Model, u.Speed, u.Input, u.Output, u.CacheRead, cw5, cw1h)
	e := agentlogdb.AgentLogEvent{Key: key, Kind: "api_call", Name: m.Model, Skill: rec.AttributionSkill,
		InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead,
		CacheWrite5mTokens: cw5, CacheWrite1hTokens: cw1h, Speed: u.Speed, ServiceTier: u.ServiceTier,
		CostUSD: usd, CostEstimated: !known, PriceVersion: agentlog.PriceVersion,
		MessageID: m.ID, SubagentReplayCheck: p.o.Subagent}
	if u.OutputDetails != nil {
		e.ThinkingTokens = u.OutputDetails.Thinking
	}
	p.closeLane(rec.SessionID)
	if i, ok := p.callIdx[key]; ok {
		if u.Output >= p.res.Events[i].OutputTokens {
			e.SessionUUID, e.TS, e.UUID, e.ParentUUID, e.PromptID = rec.SessionID, p.res.Events[i].TS, p.res.Events[i].UUID, p.res.Events[i].ParentUUID, p.res.Events[i].PromptID
			e.AgentID, e.IsSidechain, e.SrcPath, e.SrcOffset = p.res.Events[i].AgentID, p.res.Events[i].IsSidechain, p.res.Events[i].SrcPath, p.res.Events[i].SrcOffset
			p.res.Events[i] = e
		}
		return
	}
	if s := p.res.Sessions[rec.SessionID]; s != nil {
		s.Model = m.Model
	}
	p.callIdx[key] = p.add(rec, off, e)
}

func (p *claudeParser) user(rec claudeRecord, off int64) {
	if rec.IsMeta || rec.IsCompactSummary || rec.Message.Role != "user" {
		return
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) == nil {
		if strings.HasPrefix(text, "<local-command") {
			return
		}
		p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("owner_turn", rec, off), Kind: "owner_turn", Trigger: agentlog.TurnTrigger(text)})
		p.slashSkill(rec, off, text) // Task 4
		return
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	hasResult, firstText := false, ""
	for _, b := range blocks {
		if b.Type == "tool_result" {
			hasResult = true
		}
		if b.Type == "text" && firstText == "" {
			firstText = b.Text
		}
	}
	if hasResult {
		p.toolResults(rec) // Task 4
		return
	}
	p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("owner_turn", rec, off), Kind: "owner_turn", Trigger: agentlog.TurnTrigger(firstText)})
}

func (p *claudeParser) attachment(rec claudeRecord) {
	var a struct {
		Type  string   `json:"type"`
		Names []string `json:"names"`
	}
	if json.Unmarshal(rec.Attachment, &a) != nil {
		return
	}
	var size int64 // what entered the context; no rendered list = 0, never a guess
	for _, r := range rec.Rendered {
		size += int64(len(r.Content))
	}
	p.addPart(rec.SessionID, attachmentPart(a.Type), size)
	if a.Type != "skill_listing" {
		return
	}
	for _, n := range a.Names { // union: a later listing never drops an earlier name
		p.skills[n] = true
		if rec.SessionID != "" && n != "" {
			p.res.SkillListing = append(p.res.SkillListing, agentlogdb.AgentSkillListed{SessionUUID: rec.SessionID,
				Skill: n, Bytes: size / int64(len(a.Names))})
		}
	}
}

// attachmentPart names the context part an attachment type adds to.
func attachmentPart(typ string) string {
	switch {
	case typ == "instructions":
		return "instructions"
	case typ == "skill_listing":
		return "skills"
	case typ == "agent_listing_delta":
		return "agents"
	case typ == "mcp_instructions_delta":
		return "mcp"
	case typ == "deferred_tools_record", typ == "deferred_tools_delta":
		return "deferred_tools"
	case strings.HasPrefix(typ, "hook_"):
		return "hooks"
	}
	return "other"
}

// laneParts are the bytes per part a lane's context held before its first
// API call; closed once that call is seen. stored marks a lane whose first
// call an earlier read already stored: nothing of it is emitted.
type laneParts struct {
	order  []string
	bytes  map[string]int64
	closed bool
	stored bool
}

func (p *claudeParser) newLane(sid string, l *laneParts) *laneParts {
	if l.bytes == nil {
		l.bytes = map[string]int64{}
	}
	p.lanes[sid] = l
	p.laneOrder = append(p.laneOrder, sid)
	return l
}

// addPart adds n bytes to part of the session's lane in this file, until the
// lane's first API call. In a read that does not start at offset 0 the lane
// continues from the stored bytes (LaneBaseline) unless its first call is
// already stored; without LaneBaseline such a read tracks nothing.
func (p *claudeParser) addPart(sid, part string, n int64) {
	if sid == "" {
		return
	}
	l := p.lanes[sid]
	if l == nil {
		l = p.newLane(sid, p.openLane(sid))
	}
	if l.closed {
		return
	}
	if _, ok := l.bytes[part]; !ok {
		l.order = append(l.order, part)
	}
	l.bytes[part] += n
}

// openLane is the state of a lane first seen in this read: empty from
// offset 0, else what LaneBaseline says is stored.
func (p *claudeParser) openLane(sid string) *laneParts {
	if p.fromStart {
		return &laneParts{}
	}
	if p.o.LaneBaseline == nil {
		return &laneParts{closed: true, stored: true}
	}
	called, parts, err := p.o.LaneBaseline(sid)
	if err != nil {
		if p.priorErr == nil {
			p.priorErr = err
		}
		return &laneParts{closed: true, stored: true}
	}
	if called {
		return &laneParts{closed: true, stored: true}
	}
	l := &laneParts{bytes: parts}
	for part := range parts {
		l.order = append(l.order, part)
	}
	sort.Strings(l.order)
	return l
}

// closeLane ends the lane's baseline at its first API call in this read. A
// lane with no baseline record before that call in this read needs no
// lookup: whatever is stored for it is already complete.
func (p *claudeParser) closeLane(sid string) {
	if sid == "" {
		return
	}
	if l := p.lanes[sid]; l != nil {
		l.closed = true
		return
	}
	p.newLane(sid, &laneParts{closed: true, stored: !p.fromStart})
}

// emitContextParts moves the parts of every lane into the result: the whole
// baseline of a lane whose first API call is in this read, the bytes so far
// of one still before it (the stored row grows by MAX on the next read). A
// lane whose first call an earlier read stored emits nothing. The lane is
// this file's agent id ("" for the main transcript).
func (p *claudeParser) emitContextParts() {
	for _, sid := range p.laneOrder {
		l := p.lanes[sid]
		if l.stored {
			continue
		}
		for _, part := range l.order {
			p.res.ContextParts = append(p.res.ContextParts, agentlogdb.AgentContextPart{SessionUUID: sid,
				AgentID: p.o.AgentID, Part: part, Bytes: l.bytes[part]})
		}
	}
}

// compactTrigger keeps only the known compaction triggers.
func compactTrigger(t string) string {
	if t == "auto" || t == "manual" {
		return t
	}
	return ""
}

// apiErrorStatus is the HTTP status of an API error record as text ("429"),
// or "" when absent or not a number.
func apiErrorStatus(raw json.RawMessage) string {
	var n int64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return strconv.FormatInt(n, 10)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			return strconv.FormatInt(n, 10)
		}
	}
	return ""
}

// ParseAnalytics is the module's transcript dialect for agentlog's scanner
// (agentlog.TranscriptParser).
func (module) ParseAnalytics(r io.Reader, startOffset int64, o agentlog.ParseOptions) (*agentlog.ParseResult, error) {
	return parseAnalytics(r, startOffset, o)
}
