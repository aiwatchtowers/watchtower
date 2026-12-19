package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// claudeLine is the union of the stream-json line shapes the translator reads.
type claudeLine struct {
	Error     json.RawMessage `json:"error"`
	limit     *providers.ClaudeRateLimitInfo
	Type      string       `json:"type"`
	Subtype   string       `json:"subtype"`
	SessionID string       `json:"session_id"`
	IsError   bool         `json:"is_error"`
	Result    string       `json:"result"`
	Usage     *claudeUsage `json:"usage"`
	// CostUSD and ModelUsage are a result line's reported cost and
	// per-model usage (the LLM usage ledger's numbers).
	CostUSD    float64                    `json:"total_cost_usd"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
	Event      *claudeStreamEv            `json:"event"`
	// Message is a user line's message object; other lines may carry a
	// string "message" (system/permission_denied), so it is decoded only
	// for "user".
	Message         json.RawMessage `json:"message"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Errors          []string        `json:"errors"`
	// APIKeySource is the init event's auth source: "none" under the
	// claude.ai login (probe answer 9).
	APIKeySource string `json:"apiKeySource"`
	// Model is the init event's model.
	Model string `json:"model"`
}

// parent is the Agent call a helper's line belongs to; "" for the chat's own.
func (l claudeLine) parent() string {
	if l.ParentToolUseID == nil {
		return ""
	}
	return *l.ParentToolUseID
}

type claudeUsage struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
	// CacheCreationTTL splits CacheCreation by cache TTL.
	CacheCreationTTL struct {
		FiveMin int `json:"ephemeral_5m_input_tokens"`
		OneHour int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

type claudeStreamEv struct {
	Type         string         `json:"type"`
	Index        int            `json:"index"`
	ContentBlock *claudeBlock   `json:"content_block"`
	Delta        *claudeDelta   `json:"delta"`
	Message      *claudeMessage `json:"message"`
}

type claudeBlock struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type claudeDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	PartialJSON string `json:"partial_json"`
}

type claudeMessage struct {
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
}

type claudeContent struct {
	Type      string          `json:"type"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	// Text, and ID, Name and Input (a tool_use), are read only from a
	// helper's lines: the chat's own come as stream events.
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// blocks decodes the message content leniently: a plain-string content (or an
// unknown shape) yields no blocks rather than failing the line.
func (m *claudeMessage) blocks() []claudeContent {
	if m == nil || len(m.Content) == 0 {
		return nil
	}
	var out []claudeContent
	if err := json.Unmarshal(m.Content, &out); err != nil {
		return nil
	}
	return out
}

// toolCall is a started tool call's raw CLI name and input.
type toolCall struct {
	raw  string
	args json.RawMessage
}

// toolResult is one tool_result a line carried, for the permission gate,
// which records the outcome of a call it let run (FinishCall).
type toolResult struct {
	toolUseID, text string
	isError         bool
	// newLink is the link of a page or doc this call published fresh (not
	// an update of a link its input named): the gate counts it as the
	// session's own unless the call ran only after the owner's Approve.
	newLink string
}

// fedLine is what one stdout line translates to: its events, the session id
// the line itself carries ("" when none) and its tool results.
type fedLine struct {
	events    []Event
	sessionID string
	results   []toolResult
	// init marks a system/init line; apiKeySource is its auth source ("" when
	// the line has none).
	init         bool
	apiKeySource string
	// lost are the tool_use ids a result line closed unread: their result
	// was on a line the reader skipped (MarkLineSkipped).
	lost []string
}

type pendingBlock struct {
	kind, id, name string
	args           strings.Builder
}

// ClaudeTranslator maps `claude --output-format stream-json
// --include-partial-messages` lines onto protocol-v2 events:
// text_delta per token, tool_start when a tool_use block closes (with its
// accumulated input JSON), tool_end per tool_result, usage + turn_done (or a
// turn error) per result. Thinking blocks, full assistant messages and
// helpers' stream events are dropped; a helper's own messages become helper_*
// events (claude_helpers.go). Safe for concurrent use: the backend feeds it
// from its reader goroutine and marks interrupts from Cancel.
type ClaudeTranslator struct {
	limits        providers.ClaudeLimitTracker
	turnID        func() string
	recordContext context.Context

	mu          sync.Mutex
	blocks      map[int]*pendingBlock
	toolNames   map[string]string   // tool_use id → display name
	calls       map[string]toolCall // tool_use id → raw name and input, until its result
	hidden      map[string]bool     // tool_use ids of Claude-internal tools
	helpers     map[string]*helper  // the turn's helpers, by their Agent call
	agents      map[string]string   // the CLI's agent id → that call
	stale       map[string]bool     // earlier turns' helpers and their open calls
	waits       map[string]toolCall // the turn's calls that asked the owner, as their request said
	model       string
	sessionID   string
	interrupted bool
	// turnStart is when the first line after the previous result arrived:
	// the start of the turn the next result ends, for the ledger's duration.
	turnStart time.Time
	// childCost and childOutputs are the running child's total_cost_usd
	// and modelUsage output tokens at its last result (cumulative over the
	// child's life). childSession is the session they belong to: a warm
	// child prints system/init before every turn with the same session id,
	// so only an init with another id (a respawned child, which resumes
	// nothing) starts them over.
	childCost    float64
	childOutputs map[string]int64
	childSession string
	// initModel is the model the child's last init named: the ledger label
	// of a turn that failed before any message or model usage named one.
	initModel string
	// textTurn is the turn id that last emitted text; newMessage records that
	// a new assistant message started since that text. Together they put a
	// paragraph break between the text of separate assistant messages of one
	// turn (text, tool call, more text) instead of gluing them together.
	textTurn   string
	newMessage bool
	// lineSkipped records that the reader skipped a line of the running
	// turn (over its cap): the result then closes the calls left open.
	lineSkipped bool
}

// NewClaudeTranslator returns a translator stamping events with turnID().
func NewClaudeTranslator(turnID func() string) *ClaudeTranslator {
	return &ClaudeTranslator{turnID: turnID, blocks: map[int]*pendingBlock{},
		toolNames: map[string]string{}, calls: map[string]toolCall{}, hidden: map[string]bool{},
		helpers: map[string]*helper{}, agents: map[string]string{}, stale: map[string]bool{}, waits: map[string]toolCall{}}
}

// MarkInterrupted records that an interrupt was requested for the running
// turn, so its error_during_execution result ends it as "interrupted".
func (t *ClaudeTranslator) MarkInterrupted() {
	t.mu.Lock()
	t.interrupted = true
	t.mu.Unlock()
}

// MarkLineSkipped records that the reader skipped a line of the running
// turn: it may have held a tool's result, so the turn's result line closes
// every call still open (a failed step with a reason, CHAT-02) instead of
// leaving it running.
func (t *ClaudeTranslator) MarkLineSkipped() {
	t.mu.Lock()
	t.lineSkipped = true
	t.mu.Unlock()
}

// lostResultSummary is the step summary of a call whose result was on a
// skipped line.
const lostResultSummary = "claude's report of this tool's result could not be read"

// closeLost ends every call still open after a skipped line, the helpers'
// included: a failed end each (in id order), and their ids for the gate.
func (t *ClaudeTranslator) closeLost() ([]Event, []string) {
	if !t.lineSkipped {
		return nil, nil
	}
	t.lineSkipped = false
	ids := slices.Sorted(maps.Keys(t.calls))
	events := make([]Event, 0, len(ids))
	for _, id := range ids {
		delete(t.calls, id)
		ok := false
		events = append(events, Event{Type: EventToolEnd, TurnID: t.turnID(), ID: id, OK: &ok, Summary: lostResultSummary})
	}
	clear(t.hidden)
	helperEvents, helperIDs := t.loseHelperSteps()
	return append(events, helperEvents...), append(ids, helperIDs...)
}

// SessionID is the most recent Claude session id seen on any line.
func (t *ClaudeTranslator) SessionID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

// Feed translates one stdout line. A blank line yields nothing; a line that
// is not JSON is an error the caller may log and skip.
func (t *ClaudeTranslator) Feed(line []byte) ([]Event, error) {
	f, err := t.feed(line)
	return f.events, err
}

// feed is Feed that also returns the session id the line itself carries —
// the backend learns a fresh child's id from its first line, long before the
// turn's result reports it — and the line's tool results.
func (t *ClaudeTranslator) feed(line []byte) (fedLine, error) {
	f, call, err := t.translate(line)
	if call != nil {
		// Outside the lock: the record is a file append.
		t.mu.Lock()
		ctx := t.recordContext
		t.mu.Unlock()
		if ctx == nil {
			ctx = context.Background()
		}
		llmusage.Record(ctx, *call)
	}
	return f, err
}

// translate is feed under the lock; a result line also returns its ledger
// call, which feed records.
func (t *ClaudeTranslator) translate(line []byte) (fedLine, *llmusage.Call, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return fedLine{}, nil, nil
	}
	var l claudeLine
	if err := json.Unmarshal(line, &l); err != nil {
		return fedLine{}, nil, fmt.Errorf("decoding claude stream line: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.turnStart.IsZero() {
		t.turnStart = time.Now()
	}
	var call *llmusage.Call
	if l.SessionID != "" {
		t.sessionID = l.SessionID
	}
	l.limit = t.limits.Observe(line)
	f := fedLine{sessionID: l.SessionID}
	if isHelperLine(l) { // first, whatever its type: never the chat's own (CHAT-02)
		var err error
		f.events, f.results, err = t.helperLine(l, line)
		return f, nil, err
	}
	switch l.Type {
	case "stream_event":
		if l.Event != nil {
			f.events = t.streamEvent(l.Event)
		}
	case "user":
		var m *claudeMessage
		if l.Message != nil {
			if err := json.Unmarshal(l.Message, &m); err != nil {
				return f, nil, fmt.Errorf("decoding claude user message: %w", err)
			}
		}
		f.events, f.results = t.toolResults(m)
	case "result":
		c := t.usageCall(l)
		f.events, f.lost = t.closeLost()
		f.events = append(f.events, t.result(l, c.Tokens)...)
		call = &c
	case "system":
		if l.Subtype == "init" {
			f.init, f.apiKeySource = true, l.APIKeySource
			if l.Model != "" {
				t.initModel = l.Model
			}
			// A warm child repeats its init before every turn with the same
			// session id; only a new session (a respawned child) starts
			// the cumulative cost and model usage over.
			if l.SessionID == "" || l.SessionID != t.childSession {
				t.childCost, t.childOutputs = 0, nil
				t.childSession = l.SessionID
			}
		}
	}
	return f, call, nil
}

// usageCall is the ledger call a result line ends: the turn's usage with
// the cache split, estimated (from the result text) only when the line
// carries no usage object at all. A warm child's total_cost_usd and
// modelUsage add up over its life while usage is the turn's own, so the
// turn's cost is the growth of the total since the previous result; a total
// that shrank belongs to a new child, whose whole total is this turn's. Its
// model is the stream's, else the one whose output grew most, else the
// init's. It starts the next turn's clock.
func (t *ClaudeTranslator) usageCall(l claudeLine) llmusage.Call {
	outs := llmusage.ModelOutputs(l.ModelUsage)
	grown := make(map[string]int64, len(outs))
	for name, out := range outs {
		prev := t.childOutputs[name]
		if out < prev {
			prev = 0 // a new child's total
		}
		if d := out - prev; d > 0 {
			grown[name] = d
		}
	}
	model := t.model
	if model == "" {
		model = llmusage.ModelFromOutputs(grown, t.initModel)
	}
	c := llmusage.Call{
		Provider:   "claude",
		Model:      model,
		DurationMS: time.Since(t.turnStart).Milliseconds(),
		OK:         l.Subtype == "success" && !l.IsError,
	}
	if u := l.Usage; u != nil {
		c.Tokens = llmusage.ClaudeTokens(u.InputTokens, u.CacheRead, u.CacheCreation,
			u.CacheCreationTTL.FiveMin, u.CacheCreationTTL.OneHour, u.OutputTokens)
	} else {
		c.Estimated = true
		c.Output = llmusage.EstimateTokens(l.Result)
	}
	if l.CostUSD > 0 {
		cost := l.CostUSD - t.childCost
		if cost < 0 {
			cost = l.CostUSD // the total shrank: a new child's whole total
		}
		c.ReportedCostUSD = &cost
	}
	t.turnStart = time.Time{}
	if l.CostUSD > 0 {
		t.childCost = l.CostUSD
	}
	if len(outs) > 0 {
		t.childOutputs = outs
	}
	return c
}

// SetTurnContext binds this turn's leaf ledger record to its routing attempt.
func (t *ClaudeTranslator) SetTurnContext(ctx context.Context) {
	t.mu.Lock()
	t.recordContext = ctx
	t.mu.Unlock()
}

func (t *ClaudeTranslator) streamEvent(ev *claudeStreamEv) []Event {
	switch ev.Type {
	case "message_start":
		t.blocks = map[int]*pendingBlock{}
		t.newMessage = true
		if ev.Message != nil && ev.Message.Model != "" {
			t.model = ev.Message.Model
		}
	case "content_block_start":
		if ev.ContentBlock != nil {
			t.blocks[ev.Index] = &pendingBlock{kind: ev.ContentBlock.Type, id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
		}
	case "content_block_delta":
		if ev.Delta == nil {
			return nil
		}
		switch ev.Delta.Type {
		case "text_delta":
			if ev.Delta.Text != "" {
				return []Event{{Type: EventTextDelta, TurnID: t.turnID(), Text: t.separated(ev.Delta.Text)}}
			}
		case "input_json_delta":
			if b := t.blocks[ev.Index]; b != nil {
				b.args.WriteString(ev.Delta.PartialJSON)
			}
		}
	case "content_block_stop":
		b := t.blocks[ev.Index]
		delete(t.blocks, ev.Index)
		return t.toolStart(b)
	}
	return nil
}

// messageSeparator goes between the text of two assistant messages of one turn.
const messageSeparator = "\n\n"

// separated prefixes text with messageSeparator when it is the first text of
// a later assistant message in a turn that already emitted text.
func (t *ClaudeTranslator) separated(text string) string {
	turn := t.turnID()
	sep := t.newMessage && t.textTurn == turn
	t.textTurn, t.newMessage = turn, false
	if sep {
		return messageSeparator + text
	}
	return text
}

// toolStart turns a closed tool_use block into a tool_start; any other block,
// or a Claude-internal tool, yields nothing.
func (t *ClaudeTranslator) toolStart(b *pendingBlock) []Event {
	if b == nil || b.kind != "tool_use" {
		return nil
	}
	if ai.IsClaudeInternalTool(b.name) {
		t.hidden[b.id] = true
		return nil
	}
	name := displayToolName(b.name)
	t.toolNames[b.id] = name
	args := toolArgs(b.args.String())
	t.calls[b.id] = toolCall{raw: b.name, args: args}
	return []Event{{Type: EventToolStart, TurnID: t.turnID(), ID: b.id, Name: name, Args: args}}
}

func (t *ClaudeTranslator) toolResults(m *claudeMessage) ([]Event, []toolResult) {
	var out []Event
	var results []toolResult
	for _, c := range m.blocks() {
		if c.Type != "tool_result" {
			continue
		}
		if t.hidden[c.ToolUseID] {
			delete(t.hidden, c.ToolUseID)
			continue
		}
		call := t.calls[c.ToolUseID]
		delete(t.calls, c.ToolUseID)
		end, res := readToolResult(c, call, t.toolNames[c.ToolUseID])
		end.TurnID = t.turnID()
		results = append(results, res)
		out = append(out, t.helperCallResult(c.ToolUseID, res.text, res.isError)...)
		out = append(out, end)
	}
	return out, results
}

// readToolResult is the tool_end of call (shown as name) and its result for
// the gate.
func readToolResult(c claudeContent, call toolCall, name string) (Event, toolResult) {
	text := ai.ToolResultText(c.Content)
	ok := !c.IsError
	res := toolResult{toolUseID: c.ToolUseID, text: text, isError: c.IsError}
	var summary string
	var sources []Source
	switch src, fresh, published := publishedLink(call, text); {
	case ok && published:
		summary, sources = truncateRunes("Published "+src.Title, SummaryMaxRunes), []Source{src}
		if fresh {
			res.newLink = src.URL
		}
	case ok:
		summary, sources = SummarizeToolResult(name, text)
	default:
		summary = truncateRunes(collapseSpace(text), SummaryMaxRunes)
	}
	return Event{Type: EventToolEnd, ID: c.ToolUseID, OK: &ok, Summary: summary, Sources: sources}, res
}

// result ends the turn: the helpers still running, its usage event (the
// split from tokens, the ledger call's numbers, when the line carries usage),
// then turn_done or error.
func (t *ClaudeTranslator) result(l claudeLine, tokens llmusage.Tokens) []Event {
	turnID := t.turnID()
	interrupted := t.interrupted
	t.interrupted = false
	t.textTurn = "" // the turn is over: its successor starts without a break
	// A line without a usage object leaves the counts unset (CHAT-01 stores
	// none) but still carries the turn's cost, flagged as estimated.
	usage := Event{Type: EventUsage, TurnID: turnID, Model: t.model, CostUSD: tokens.ReportedCostUSD, Estimated: true}
	if l.Usage != nil {
		usage = usageEvent(turnID, t.model, tokens)
	}
	success := l.Subtype == "success" && !l.IsError
	events := append(t.endHelpers(interrupted && !success), usage)
	switch {
	case success:
		return append(events, Event{Type: EventTurnDone, TurnID: turnID, Status: StatusComplete, SessionID: t.sessionID})
	case interrupted:
		return append(events, Event{Type: EventTurnDone, TurnID: turnID, Status: StatusInterrupted, SessionID: t.sessionID})
	default:
		msg := strings.TrimSpace(l.Result)
		if msg == "" {
			// A failed start (e.g. a rejected --resume) carries its reason
			// only in "errors".
			msg = strings.TrimSpace(strings.Join(l.Errors, "; "))
		}
		if msg == "" {
			msg = "claude turn failed: " + l.Subtype
		}
		cause := providers.ClaudeResultFailure(l.Type, l.Subtype, l.IsError, l.Error, msg, l.limit, logredact.Errorf("claude turn failed: %s", logredact.Text(msg)))
		code, retry := ClassifyClaudeError(msg)
		event := errorEvent(turnID, code, msg, retry)
		event.Cause = cause
		return append(events, event)
	}
}

// claudeAIArtifactURL matches a claude.ai page or doc link: scheme https,
// host exactly claude.ai (the Desktop renders a link card for nothing else).
var claudeAIArtifactURL = regexp.MustCompile(`https://claude\.ai/(?:code/)?artifact/[A-Za-z0-9_-]+`)

// claudeDocsBatchTool is the Claude Docs tool that births a doc.
const claudeDocsBatchTool = "mcp__claude_ai_Claude_Docs__batch"

// publishedLink returns the link card of a successful Artifact publish or a
// Claude Docs batch that created a doc: the first claude.ai link in the
// result whose id the call's input never mentions (fresh) — a new page's id
// cannot be in it, while a link the model wrote into the page or doc can,
// and the session must never take such a link for one it published
// (gate.noteOwn). An Artifact update of the link its input names keeps that
// link (not fresh).
func publishedLink(call toolCall, result string) (src Source, fresh, ok bool) {
	title, update, ok := publishTitle(call)
	if !ok {
		return Source{}, false, false
	}
	mentioned := inputText(call.args)
	for _, link := range claudeAIArtifactURL.FindAllString(result, -1) {
		if id := artifactID(link); id != "" && !strings.Contains(mentioned, strings.ToLower(id)) {
			return publishedSource(link, title), true, true
		}
	}
	if update != "" && claudeAIArtifactURL.FindString(update) == update && strings.Contains(result, artifactID(update)) {
		return publishedSource(update, title), false, true
	}
	return Source{}, false, false
}

// publishTitle is the card title of a call that publishes — an Artifact
// publish (update = the url it names) or a Claude Docs batch that creates a
// doc; false for any other call.
func publishTitle(call toolCall) (title, update string, ok bool) {
	in, ok := decodeObject(call.args)
	if !ok {
		return "", "", false
	}
	switch call.raw {
	case "Artifact":
		if action := in.str("action"); (action != "" && action != "publish") || string(in["asset"]) == "true" {
			return "", "", false
		}
		title, update = in.str("title"), in.str("url")
		if path := in.str("file_path"); title == "" && path != "" {
			title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		if title == "" {
			title = "claude.ai page"
		}
		return title, update, true
	case claudeDocsBatchTool:
		container, _ := decodeObject(in["container"])
		create, ok := decodeObject(container["create"])
		if !ok {
			return "", "", false
		}
		if title = create.str("name"); title == "" {
			title = "claude.ai doc"
		}
		return title, "", true
	}
	return "", "", false
}

// inputText is everything a tool input says, lower-cased: its raw bytes and
// every key and string value decoded (so a \u escape or another case hides
// nothing). An id found in it is not a fresh one.
func inputText(args json.RawMessage) string {
	var b strings.Builder
	b.Write(args)
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			b.WriteString("\x00" + t)
		case map[string]any:
			for k, val := range t {
				b.WriteString("\x00" + k)
				walk(val)
			}
		case []any:
			for _, val := range t {
				walk(val)
			}
		}
	}
	var v any
	if json.Unmarshal(args, &v) == nil {
		walk(v)
	}
	return strings.ToLower(b.String())
}

// uuidSuffix is a UUID at the end of a link segment.
var uuidSuffix = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// artifactShortIDLen is the length of a claude.ai artifact's short id.
const artifactShortIDLen = 22

// artifactID returns the id a claude.ai page or doc is known by: a bare id
// as given (a UUID lower-cased), or the id a https://claude.ai/[code/]artifact/
// [<title>-]<id> link ends with — a UUID, or the last 22 characters after
// the title's "-". "" for a link to anywhere else.
func artifactID(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "/") {
		if uuidSuffix.MatchString(s) && len(s) == 36 {
			return strings.ToLower(s)
		}
		return s
	}
	if !strings.HasPrefix(s, "https://claude.ai/") {
		return ""
	}
	_, seg, ok := strings.Cut(s, "/artifact/")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(seg, "/?#"); i >= 0 {
		seg = seg[:i]
	}
	if m := uuidSuffix.FindString(seg); m != "" {
		return strings.ToLower(m)
	}
	if n := len(seg); n > artifactShortIDLen && seg[n-artifactShortIDLen-1] == '-' {
		return seg[n-artifactShortIDLen:]
	}
	return seg
}

// displayToolName strips the built-in server prefix and renders an external
// MCP tool as server:tool (spec §1.1).
func displayToolName(raw string) string {
	if n, ok := strings.CutPrefix(raw, "mcp__watchtower__"); ok {
		return n
	}
	if rest, ok := strings.CutPrefix(raw, "mcp__"); ok {
		if server, tool, ok := strings.Cut(rest, "__"); ok {
			return server + ":" + tool
		}
	}
	return raw
}

// toolArgs returns the accumulated tool input as JSON: {} when empty, the
// input itself when valid, otherwise {"_raw": "<text>"} so an event never
// carries invalid JSON.
func toolArgs(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" {
		return json.RawMessage(`{}`)
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(map[string]string{"_raw": s})
	return b
}

var httpStatusRe = regexp.MustCompile(`\b(401|403|429|529)\b`)

// ClassifyClaudeError maps a provider error message onto a spec §5 code.
// Order matters: a rejected --resume is session_lost even if it also says
// "error"; an HTTP status is matched as a whole word so an issue key like
// PROJ-4291 is never mistaken for a 429.
func ClassifyClaudeError(msg string) (code string, retryable bool) {
	m := strings.ToLower(msg)
	status := httpStatusRe.FindString(m)
	switch {
	case containsAny(m, "no conversation found", "session not found", "could not find session"):
		return CodeSessionLost, false
	case status == "401" || status == "403" ||
		containsAny(m, "not logged in", "/login", "invalid api key", "authentication_error", "oauth token has expired"):
		return CodeAuth, false
	case status == "429" || status == "529" ||
		containsAny(m, "rate limit", "rate_limit", "usage limit", "overloaded"):
		return CodeRateLimit, true
	case containsAny(m, "executable file not found", "cli not found", "no such file or directory"):
		return CodeProviderUnavailable, true
	}
	return CodeInternal, true
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// startTurn drops what an earlier turn left pending. Called when a turn
// starts: a child killed after an interrupt never delivers the result that
// consumes the mark, and a stale mark would turn the next turn's error into
// "interrupted"; a child killed while a tool ran leaves its call open, which
// a later skipped line must not close under the new turn's id (CHAT-02).
func (t *ClaudeTranslator) startTurn() {
	t.mu.Lock()
	t.interrupted = false
	t.lineSkipped = false
	t.forgetHelpers() // before the calls: an Agent call still open goes stale
	clear(t.calls)
	clear(t.hidden)
	t.mu.Unlock()
}
