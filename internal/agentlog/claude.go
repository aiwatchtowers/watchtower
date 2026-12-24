package agentlog

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/peerorigin"
)

// ParserVersion is stamped on a Claude transcript's agent_log_files row;
// bump it when parsing changes so present files are reparsed from 0
// (idempotent keys, AGENTLOG-03). CodexParserVersion is a Codex rollout's
// (spec 2026-11-03 §4.7, D56): 5 corrects the stored fresh-input and
// cache-write split once without rereading Claude transcripts. Claude 6: a
// peer user record is a notification turn, not the owner's (native delivery).
const (
	ParserVersion      = 6
	CodexParserVersion = 5
)

// parserVersionFor is the parser version a file row of agent must carry to
// count as read by this build. Every comparison with or stamp of a stored
// file's version goes through it (TestParserVersionComparedOnlyThroughHelper).
func parserVersionFor(agent string) int {
	if agent == AgentCodex {
		return CodexParserVersion
	}
	if d, ok := sessionLogsOf(agent); ok {
		return d.SessionLogParserVersion()
	}
	return ParserVersion
}

// MaxLineBytes is the longest transcript line a parser reads; a longer one
// is skipped and counted.
const MaxLineBytes = 8 << 20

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
	Origin             json.RawMessage `json:"origin"` // a peer's native line carries {"kind":"peer"}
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
	Params *struct {
		ContextManagement *struct {
			Edits []struct {
				Type string          `json:"type"`
				Keep json.RawMessage `json:"keep"`
			} `json:"edits"`
		} `json:"context_management"`
	} `json:"params"` // an api-request record: the request's parameters (no text is read)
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

type ParseOptions struct {
	Path     string
	Folder   string
	Subagent bool
	AgentID  string
	// KnownSkills seeds the slash-skill set: names from skill_listing
	// attachments before the parse's start offset (Claude Code writes the
	// listing once near the start of a session).
	KnownSkills []string
	// PriorSkills, when set, returns the skill_listing names before the
	// parse's start offset. It is called at most once, on the first slash
	// command whose name is not already known, so an incremental read does
	// not reread the file's prefix every scan.
	PriorSkills func() ([]string, error)
	// LaneBaseline, when set, is asked once per lane (session uuid) of a read
	// that does not start at offset 0, on the lane's first baseline record:
	// called says the lane's first API call is already stored (its baseline
	// is complete); otherwise parts are the bytes stored so far, which this
	// read continues until the lane's first call.
	LaneBaseline func(sid string) (called bool, parts map[string]int64, err error)
	// Carry is the state the previous read of this file left at the read's
	// start offset (ParseResult.Carry, stored as agent_log_files.carry): the
	// thinking mark and the inserts of a call whose request or inserts came
	// before the offset and whose response after it. Ignored at offset 0.
	Carry string
	// MaxRows stops the parse after the line that brings the produced events
	// plus tool results to MaxRows (0 = read to the end); More then says the
	// input may hold further complete lines.
	MaxRows int
	// SessionUUID is the session a codex rollout or a SessionLogs log
	// belongs to (ParseCodex and SessionLogs.ParseSessionLog only): the
	// terminal session row's id, known before the read, so a read that
	// starts past the log's head still knows its session.
	SessionUUID string
	// SessionCWD seeds a SessionLogs read that does not start at offset 0
	// with the session's working directory, which the log's head set: the
	// previous slice's ParseResult.SessionCWD, or on a resumed scan the
	// stored session's home_cwd. Relative tool paths resolve against it
	// (SessionLogs.ParseSessionLog only).
	SessionCWD string
	// CodexModel and CodexCWD seed a codex read that does not start at
	// offset 0: the stored session's model and working directory (ParseCodex
	// only).
	CodexModel, CodexCWD string
	// CodexLineage seeds the same read with the rollout's lineage
	// (codexLineage, read from its head by codexHead): the session_meta lines
	// it comes from sit before the read's offset (ParseCodex only).
	CodexLineage string
	// CodexPriorModel, when set, returns the model of the last turn_context
	// before a sub-agent read's start offset. It is called at most once, on
	// a token line read before any turn_context of this read (the root's
	// model is seeded from its session row; a sub-agent has none).
	CodexPriorModel func() (string, error)
	// Depth is a Codex sub-agent rollout's depth below its root (1 = a
	// child of the root; 0 = the root). ParseCodex reads a rollout with
	// AgentID set as that sub-agent of SessionUUID (ParseCodex only).
	Depth int
}

type ParseResult struct {
	Sessions    map[string]*agentlogdb.AgentLogSession
	Events      []agentlogdb.AgentLogEvent
	ToolResults []agentlogdb.AgentToolResult
	// ContextParts are the baseline parts of each lane's first API call, as
	// far as they are known (a lane still before its first call stores what
	// it has; the next read continues it); SkillListing is every listed skill.
	ContextParts []agentlogdb.AgentContextPart
	SkillListing []agentlogdb.AgentSkillListed
	Unknown      map[string]int
	LongLines    int
	Consumed     int64
	More         bool     // stopped at MaxRows, not at the end of the input
	Skills       []string // every skill name known at the end of the parse (seed for the next slice)
	PriorLoaded  bool     // PriorSkills was called: Skills includes the listings before the start
	CodexLineage string   // the rollout's lineage at the end of the parse (seed for the next slice; ParseCodex only)
	// Carry is what waits for a call at the end of the parse (seed for the
	// next slice, and stored with the offset for the next read; ParseClaude
	// only). '' = nothing.
	Carry string
	// CodexUsageMismatch counts the token lines of this parse whose fresh
	// input came out negative (input − cached − cache write < 0): stored as
	// 0 and counted, never floored silently (ParseCodex only).
	CodexUsageMismatch int
	// SessionCWD is the session's working directory at the end of the
	// parse (seed for the next slice; SessionLogs.ParseSessionLog only).
	SessionCWD string
	// CodexModel and CodexCWD are the model and working directory at the end
	// of the parse (seed for the next slice; ParseCodex only).
	CodexModel, CodexCWD string
	// CodexModelSeen: the parse read a turn_context or asked CodexPriorModel,
	// so the next slice needs no prior model (ParseCodex only).
	CodexModelSeen bool
	// Subagents are the Codex sub-agent links of this parse's spawn events
	// (collab_agent_spawn_end), stored with the slice, and CodexSpawns the
	// spawn tool rows they link (ParseCodex only).
	Subagents   []agentlogdb.AgentSubagent
	CodexSpawns []agentlogdb.AgentSpawn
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

// ParseClaude reads complete lines from r (positioned at startOffset) and
// returns the rows they produce. A final line without '\n' is left for the
// next scan; a bad line never fails the file.
func ParseClaude(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error) {
	p := &claudeParser{o: o, res: &ParseResult{Sessions: map[string]*agentlogdb.AgentLogSession{}, Unknown: map[string]int{}},
		callIdx: map[string]int{}, toolIdx: map[string]int{}, skills: map[string]bool{},
		lanes: map[string]*laneParts{}, fromStart: startOffset == 0,
		keep: map[string]bool{}, pending: map[string]map[string]int64{}, last: map[string]string{}}
	for _, n := range o.KnownSkills {
		p.skills[n] = true
	}
	if startOffset > 0 && !decodeCarry(o.Carry, p.last, p.keep, p.pending) {
		p.res.Unknown["carry"]++ // our own column gone bad: counted, and the read goes on without it
	}
	br := bufio.NewReaderSize(r, 64<<10)
	off := startOffset
	for {
		raw, n, complete, err := NextLine(br, MaxLineBytes)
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
	p.res.Carry = encodeCarry(p.last, p.keep, p.pending)
	return p.res, nil
}

// NextLine returns one '\n'-terminated line (agentfiles.NextLine).
func NextLine(br *bufio.Reader, limit int) ([]byte, int64, bool, error) {
	return agentfiles.NextLine(br, limit)
}

type claudeParser struct {
	o       ParseOptions
	res     *ParseResult
	callIdx map[string]int  // api_call key → index in res.Events
	toolIdx map[string]int  // tool_use_id → index in res.Events
	skills  map[string]bool // KnownSkills plus every skill_listing attachment seen

	lanes     map[string]*laneParts // session uuid → this file's lane baseline parts
	laneOrder []string
	fromStart bool // read from offset 0: the lanes' starts are in this read

	keep    map[string]bool             // session uuid → its next call's request keeps every thinking block
	pending map[string]map[string]int64 // session uuid → insert class → bytes since its last call
	last    map[string]string           // session uuid → its last call's key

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
	case "api-request":
		p.keep[rec.SessionID] = keepsAllThinking(rec)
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
	usd, known := Cost(m.Model, u.Speed, u.Input, u.Output, u.CacheRead, cw5, cw1h)
	e := agentlogdb.AgentLogEvent{Key: key, Kind: "api_call", Name: m.Model, Skill: rec.AttributionSkill,
		InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead,
		CacheWrite5mTokens: cw5, CacheWrite1hTokens: cw1h, Speed: u.Speed, ServiceTier: u.ServiceTier,
		CostUSD: usd, CostEstimated: !known, PriceVersion: PriceVersion,
		MessageID: m.ID, SubagentReplayCheck: p.o.Subagent}
	if u.OutputDetails != nil {
		e.ThinkingTokens = u.OutputDetails.Thinking
	}
	if i, ok := p.callIdx[key]; ok { // a streaming copy: the inserts and the request were its call's
		if u.Output >= p.res.Events[i].OutputTokens {
			e.ThinkingKept, e.Inserts = p.res.Events[i].ThinkingKept, p.res.Events[i].Inserts
			e.SessionUUID, e.TS, e.UUID, e.ParentUUID, e.PromptID = rec.SessionID, p.res.Events[i].TS, p.res.Events[i].UUID, p.res.Events[i].ParentUUID, p.res.Events[i].PromptID
			e.AgentID, e.IsSidechain, e.SrcPath, e.SrcOffset = p.res.Events[i].AgentID, p.res.Events[i].IsSidechain, p.res.Events[i].SrcPath, p.res.Events[i].SrcOffset
			p.res.Events[i] = e
		}
		return
	}
	if p.last[rec.SessionID] == key { // a copy of the previous read's last call: its gap is stored, this one waits
		p.callIdx[key] = p.add(rec, off, e)
		return
	}
	p.last[rec.SessionID] = key
	if !p.baselineCall(rec.SessionID) { // what came before a lane's first call is its baseline
		e.Inserts = agentlogdb.EncodeInserts(p.pending[rec.SessionID])
	}
	e.ThinkingKept = p.keep[rec.SessionID]
	delete(p.pending, rec.SessionID)
	delete(p.keep, rec.SessionID)
	p.closeLane(rec.SessionID)
	if s := p.res.Sessions[rec.SessionID]; s != nil {
		s.Model = m.Model
	}
	p.callIdx[key] = p.add(rec, off, e)
}

func (p *claudeParser) user(rec claudeRecord, off int64) {
	if rec.IsCompactSummary || rec.Message.Role != "user" {
		return
	}
	if peerorigin.IsPeer(rec.Origin) { // another session's line (or the own subagent's): wakes an idle session like a notification, never the owner's turn
		_, size := userText(rec.Message.Content)
		p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("owner_turn", rec, off), Kind: "owner_turn", Trigger: "notification"})
		p.insert(rec.SessionID, InsertNotifications, size)
		return
	}
	if rec.IsMeta { // text the harness added: an insert, never a turn
		first, size := userText(rec.Message.Content)
		p.insert(rec.SessionID, textClass(first), size)
		return
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) == nil {
		if strings.HasPrefix(text, "<local-command") {
			return
		}
		p.turn(rec, off, text, int64(len(text)))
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
	_, size := userText(rec.Message.Content)
	p.turn(rec, off, firstText, size)
}

// turn adds an owner_turn; a system-injected one (a notification, a hook) is
// also an insert of its size. The owner's own text is not: the growth left
// after the measured sources is the owner's (agentreport).
func (p *claudeParser) turn(rec claudeRecord, off int64, first string, size int64) {
	trigger := TurnTrigger(first)
	p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("owner_turn", rec, off), Kind: "owner_turn", Trigger: trigger})
	// A notification text the trigger does not know ("[SYSTEM NOTIFICATION",
	// "Another Claude session sent …" outside a meta record) stays the
	// owner's turn (AGENTLOG-06) but its bytes are still a notification.
	if class := textClass(first); trigger == "notification" || trigger == "hook" || class == InsertNotifications {
		p.insert(rec.SessionID, class, size)
	}
}

// userText is a user message's first text and the bytes of all its text: a
// string, or its text blocks.
func userText(raw json.RawMessage) (string, int64) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, int64(len(s))
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 0
	}
	first, n, seen := "", int64(0), false
	for _, b := range blocks {
		if b.Type != "text" {
			continue
		}
		if !seen {
			first, seen = b.Text, true
		}
		n += int64(len(b.Text))
	}
	return first, n
}

// Insert classes: what entered a lane's context after its first call, besides
// tool results (AgentLogEvent.Inserts). The baseline parts' names are reused
// for the listings so a late baseline merges with its lane's parts.
const (
	InsertInstructions  = "instructions"   // CLAUDE.md and rules, nested memory, skill bodies
	InsertSkills        = "skills"         // the skill listing
	InsertAgents        = "agents"         // the agent listing
	InsertMCP           = "mcp"            // MCP server instructions
	InsertDeferredTools = "deferred_tools" // deferred tool names
	InsertHooks         = "hooks"          // hook output and feedback
	InsertNotifications = "notifications"  // task and sub-agent notifications, messages from other sessions
	InsertOwner         = "owner"          // the owner's prompt queued while the agent worked
	InsertOther         = "other"          // every other reminder and attachment
)

// textClass is the insert class of a text the harness added to a user turn,
// told by how it starts.
func textClass(text string) string {
	text = strings.TrimLeft(text, " \t\r\n")
	has := func(prefixes ...string) bool {
		for _, pre := range prefixes {
			if strings.HasPrefix(text, pre) {
				return true
			}
		}
		return false
	}
	switch {
	case has("<task-notification>", "<agent-message", "Another Claude session sent", "The coordinator sent", "[SYSTEM NOTIFICATION"):
		return InsertNotifications
	case has("Base directory for this skill:", "(Reload of /"):
		return InsertInstructions
	case has("Stop hook feedback:"):
		return InsertHooks
	}
	return InsertOther
}

// insert counts n bytes of class entering the session's lane before its next call.
func (p *claudeParser) insert(sid, class string, n int64) {
	if sid == "" || n <= 0 {
		return
	}
	m := p.pending[sid]
	if m == nil {
		m = map[string]int64{}
		p.pending[sid] = m
	}
	m[class] += n
}

// keepsAllThinking says whether an api-request keeps every earlier thinking
// block in the context: a clear_thinking edit with keep "all".
func keepsAllThinking(rec claudeRecord) bool {
	if rec.Params == nil || rec.Params.ContextManagement == nil {
		return false
	}
	for _, e := range rec.Params.ContextManagement.Edits {
		var keep string
		if strings.HasPrefix(e.Type, "clear_thinking") && json.Unmarshal(e.Keep, &keep) == nil && keep == "all" {
			return true
		}
	}
	return false
}

// TurnTrigger tells the owner's own turn from a system-injected one: a task or
// sub-agent notification, or a hook / reminder block. Leading whitespace is
// ignored.
func TurnTrigger(text string) string {
	text = strings.TrimLeft(text, " \t\r\n")
	switch {
	case strings.HasPrefix(text, "[Request interrupted by user"):
		return "interrupt"
	case strings.HasPrefix(text, "<task-notification>"), strings.HasPrefix(text, "<agent-message"):
		return "notification"
	case strings.HasPrefix(text, "<system-reminder>"), strings.HasPrefix(text, "Stop hook feedback:"):
		return "hook"
	}
	return "owner"
}

func (p *claudeParser) attachment(rec claudeRecord) {
	var a struct {
		Type        string   `json:"type"`
		Names       []string `json:"names"`
		CommandMode string   `json:"commandMode"`
		IsMeta      bool     `json:"isMeta"`
		Origin      *struct {
			Kind string `json:"kind"`
		} `json:"origin"`
	}
	if json.Unmarshal(rec.Attachment, &a) != nil {
		return
	}
	var size int64 // what entered the context; no rendered list = 0, never a guess
	for _, r := range rec.Rendered {
		size += int64(len(r.Content))
	}
	if !p.addPart(rec.SessionID, attachmentPart(a.Type), size) {
		mode := a.CommandMode
		if mode == "prompt" && (rec.IsMeta || a.IsMeta || (a.Origin != nil && a.Origin.Kind != "human")) {
			mode = "task-notification" // a peer or channel message queued as a prompt: not an owner line (sessionfeed.queuedPromptEntry)
		}
		p.insert(rec.SessionID, insertClass(a.Type, mode), size)
	}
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

// insertClass is the insert class of an attachment after a lane's first call.
func insertClass(typ, commandMode string) string {
	switch typ {
	case "instructions", "nested_memory", "invoked_skills":
		return InsertInstructions
	case "queued_command":
		switch commandMode {
		case "task-notification":
			return InsertNotifications
		case "prompt":
			return InsertOwner
		}
		return InsertOther
	}
	if part := attachmentPart(typ); part != "other" && part != "instructions" {
		return part // skills, agents, mcp, deferred_tools, hooks
	}
	return InsertOther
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
// lane's first API call, and reports whether it did. In a read that does not
// start at offset 0 the lane continues from the stored bytes (LaneBaseline)
// unless its first call is already stored; without LaneBaseline such a read
// tracks nothing.
func (p *claudeParser) addPart(sid, part string, n int64) bool {
	if sid == "" {
		return false
	}
	l := p.lanes[sid]
	if l == nil {
		l = p.newLane(sid, p.openLane(sid))
	}
	if l.closed {
		return false
	}
	if _, ok := l.bytes[part]; !ok {
		l.order = append(l.order, part)
	}
	l.bytes[part] += n
	return true
}

// baselineCall says whether a new call of the session is its lane's first:
// the lane is open in this read, or it is first seen at this call in a read
// from offset 0.
func (p *claudeParser) baselineCall(sid string) bool {
	if l := p.lanes[sid]; l != nil {
		return !l.closed
	}
	return p.fromStart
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
