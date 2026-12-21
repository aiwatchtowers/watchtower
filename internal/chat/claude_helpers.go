package chat

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"watchtower/internal/ai"
)

// What a helper may add to a chat. Past maxHelperEvents texts and tool calls
// or maxHelperText bytes of text its texts are dropped and its tool calls
// keep their name and sources only; its task and its result are cut at
// maxHelperTask bytes each.
const (
	maxHelperEvents = 500
	maxHelperText   = 256 << 10
	maxHelperTask   = 64 << 10
)

const (
	defaultHelperType    = "Helper"
	helperDidNotFinish   = "the helper did not finish"
	helperFailedNoReason = "the helper failed"
	// backgroundLaunchPrefix opens the result of an Agent call whose helper
	// runs on in the background: a notice, not the helper's result.
	backgroundLaunchPrefix = "Async agent launched"
)

// helper is one sub-agent of the running turn, keyed by the Agent call that
// started it.
type helper struct {
	id, agentID, kind, description, task string
	// named is set once task_started named it: no later line announces it
	// again, so a provisional name never replaces the real one.
	named bool
	// background marks a helper that outlives its Agent call.
	background bool
	// events and textBytes are what was passed on; full is set once its
	// texts reached the limit; dropped counts what was not passed on, told
	// is the count its last event carried.
	events, textBytes, dropped, told int
	full                             bool
	// lastText is its latest text (kept or not): the fallback result.
	lastText string
	open     map[string]helperStep // by tool_use id
	keyless  int                   // lines without a uuid so far
	// resultPending: it completed with nothing said, so its result is its
	// Agent call's.
	resultPending bool
	ended         bool
}

// helperStep is a running tool call of a helper; over marks one started past
// the limit.
type helperStep struct {
	toolCall
	over bool
}

// claudeHelperLine is what only a helper's lines and the system/task_* lines
// carry. The task's output_file is a local path and is not read.
type claudeHelperLine struct {
	UUID            string `json:"uuid"`
	TaskID          string `json:"task_id"`
	ToolUseID       string `json:"tool_use_id"`
	TaskType        string `json:"task_type"`
	SubagentType    string `json:"subagent_type"`
	Description     string `json:"description"`
	Prompt          string `json:"prompt"`
	Status          string `json:"status"`
	Summary         string `json:"summary"`
	AgentID         string `json:"agent_id"`
	TaskDescription string `json:"task_description"`
	IsBackgrounded  bool   `json:"is_backgrounded"`
}

// isHelperLine reports whether l belongs to a helper and not to the chat's
// own answer: any line with a parent call, and the CLI's notices of a task.
func isHelperLine(l claudeLine) bool {
	return l.parent() != "" || (l.Type == "system" && strings.HasPrefix(l.Subtype, "task_"))
}

// helperLine translates a line isHelperLine took (raw is the whole line).
func (t *ClaudeTranslator) helperLine(l claudeLine, raw []byte) ([]Event, []toolResult, error) {
	var in claudeHelperLine
	// A field of an unexpected shape stays empty; the rest is still read.
	_ = json.Unmarshal(raw, &in)
	switch l.Type {
	case "system":
		switch l.Subtype {
		case "task_started":
			return t.helperStarted(in), nil, nil
		case "task_notification":
			return t.helperNotified(in), nil, nil
		}
	case "assistant", "user":
		var m *claudeMessage
		if l.Message != nil {
			if err := json.Unmarshal(l.Message, &m); err != nil {
				return nil, nil, fmt.Errorf("decoding a claude helper's message: %w", err)
			}
		}
		events, results := t.helperMessage(l.parent(), l.Type, in, m.blocks())
		return events, results, nil
	}
	return nil, nil, nil
}

// HelperByAgent is the running turn's helper the CLI calls agentID: its id
// (the Agent call) and its description.
func (t *ClaudeTranslator) HelperByAgent(agentID string) (helperID, description string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.helpers[t.agents[agentID]]
	if agentID == "" || h == nil {
		return "", "", false
	}
	return h.id, h.description, true
}

// startedBy is the call that has the tool_use id, the chat's own or a
// helper's; the zero toolCall when none is open.
func (t *ClaudeTranslator) startedBy(id string) toolCall {
	if c, ok := t.calls[id]; ok {
		return c
	}
	for _, h := range t.helpers {
		if s, ok := h.open[id]; ok {
			return s.toolCall
		}
	}
	return toolCall{}
}

// newHelper registers the helper of the Agent call id under what the call
// itself says; the caller announces it.
func (t *ClaudeTranslator) newHelper(id, agentID, description string) *helper {
	in, _ := decodeObject(t.startedBy(id).args)
	if d := in.str("description"); d != "" {
		description = d
	}
	h := &helper{id: id, kind: defaultHelperType, description: description,
		task: cutUTF8(in.str("prompt"), maxHelperTask), open: map[string]helperStep{}}
	t.helpers[id] = h
	t.nameAgent(h, agentID)
	return h
}

func (t *ClaudeTranslator) nameAgent(h *helper, agentID string) {
	if agentID != "" {
		h.agentID = agentID
		t.agents[agentID] = h.id
	}
}

// helperEvent is an event of h: its id and what it dropped so far are on
// every one.
func (t *ClaudeTranslator) helperEvent(h *helper, e Event) Event {
	e.TurnID, e.HelperID, e.Dropped = t.turnID(), h.id, h.dropped
	h.told = h.dropped
	return e
}

func (t *ClaudeTranslator) announce(h *helper) Event {
	return t.helperEvent(h, Event{Type: EventHelperStart, AgentID: h.agentID, HelperType: h.kind,
		Description: h.description, Task: h.task})
}

// helperStarted reads system/task_started: the helper's agent, type,
// description and task. A task that is no agent (a command) is ignored.
func (t *ClaudeTranslator) helperStarted(in claudeHelperLine) []Event {
	id := in.ToolUseID
	if id == "" || t.stale[id] {
		return nil
	}
	h := t.helpers[id]
	if h == nil {
		if in.TaskType != "local_agent" && in.SubagentType == "" && !isAgentTool(t.startedBy(id).raw) {
			return nil
		}
		h = t.newHelper(id, in.TaskID, "")
	}
	if h.named || h.ended {
		return nil
	}
	h.named, h.background = true, in.IsBackgrounded
	t.nameAgent(h, in.TaskID)
	if in.SubagentType != "" {
		h.kind = in.SubagentType
	}
	if in.Description != "" {
		h.description = in.Description
	}
	if in.Prompt != "" {
		h.task = cutUTF8(in.Prompt, maxHelperTask)
	}
	return []Event{t.announce(h)}
}

// isAgentTool reports whether the CLI tool name starts a helper (Task is its
// older name).
func isAgentTool(name string) bool { return name == "Agent" || name == "Task" }

// helperNotified reads system/task_notification, the helper's end.
func (t *ClaudeTranslator) helperNotified(in claudeHelperLine) []Event {
	h := t.helpers[in.ToolUseID]
	if h == nil {
		h = t.helpers[t.agents[in.TaskID]]
	}
	var events []Event
	if h == nil {
		if in.ToolUseID == "" || t.stale[in.ToolUseID] || !isAgentTool(t.startedBy(in.ToolUseID).raw) {
			return nil
		}
		h = t.newHelper(in.ToolUseID, in.TaskID, "")
		events = append(events, t.announce(h))
	}
	if h.ended {
		return events
	}
	if in.Status == "completed" {
		result := in.Summary
		if strings.TrimSpace(result) == "" {
			result = h.lastText
		}
		if result == "" {
			h.resultPending = true // its Agent call's result follows
			return events
		}
		return append(events, t.endHelper(h, HelperDone, result, ""))
	}
	if t.interrupted {
		return events // the store decides (see endHelpers)
	}
	if in.Status == "stopped" || in.Status == "killed" {
		return append(events, t.endHelper(h, HelperStopped, h.lastText, ""))
	}
	return append(events, t.failHelper(h, in.Summary))
}

// helperCallResult reads the result of the Agent call id: the end of a
// helper that had no notice of its own. Nil for any other call.
func (t *ClaudeTranslator) helperCallResult(id, text string, isError bool) []Event {
	h := t.helpers[id]
	if h == nil || h.ended {
		return nil
	}
	launched := strings.HasPrefix(strings.TrimSpace(text), backgroundLaunchPrefix)
	text = handBackReport(text)
	switch {
	case isError && t.interrupted:
		return nil // the store decides (see endHelpers)
	case isError:
		return []Event{t.failHelper(h, text)}
	case h.resultPending:
		return []Event{t.endHelper(h, HelperDone, text, "")}
	case h.background || launched:
		return nil
	case h.lastText != "":
		return []Event{t.endHelper(h, HelperDone, h.lastText, "")}
	default:
		return []Event{t.endHelper(h, HelperDone, text, "")}
	}
}

// handBackTrailer is what the CLI adds after a helper's report, whole and at
// the very end (some CLIs leave the duration out): a line or a <usage> block
// of the report's own stays.
var handBackTrailer = regexp.MustCompile(`(?:^|\n)agentId: \S+\n<usage>subagent_tokens: \d+\ntool_uses: \d+(?:\nduration_ms: \d+)?</usage>\s*$`)

// handBackReport is the helper's own report in the result of its Agent call:
// the CLI frames it (a "[Subagent hand-back]" line, the report indented by
// two spaces) and adds the agent's id and a <usage> block for the model. A
// text without the frame loses only that trailer.
func handBackReport(text string) string {
	lines := strings.Split(text, "\n")
	if i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "[Subagent hand-back]") }); i >= 0 {
		var report []string
		for _, l := range lines[i+1:] {
			body, indented := strings.CutPrefix(l, "  ")
			if !indented && strings.TrimSpace(l) != "" {
				break // the trailer: every line of the report is indented
			}
			report = append(report, body)
		}
		return strings.TrimSpace(strings.Join(report, "\n"))
	}
	return strings.TrimSpace(handBackTrailer.ReplaceAllString(text, ""))
}

func (t *ClaudeTranslator) failHelper(h *helper, reason string) Event {
	if reason = truncateRunes(collapseSpace(reason), SummaryMaxRunes); reason == "" {
		reason = helperFailedNoReason
	}
	return t.endHelper(h, HelperFailed, h.lastText, reason)
}

// endHelper ends h; its open steps end with it (the store closes them).
func (t *ClaudeTranslator) endHelper(h *helper, status, result, reason string) Event {
	h.ended = true
	return t.helperEvent(h, Event{Type: EventHelperEnd, Status: status, Summary: cutUTF8(result, maxHelperTask), Error: reason})
}

// endHelpers ends the helpers the turn's end left without one, and forgets
// them all. An interrupted turn announces none of them: the owner's Stop and
// a closing session interrupt the CLI alike, and only the store knows which
// it was (it ends them `stopped` or `failed` with the turn). One whose last
// event came before its last dropped text is started again, for the count.
func (t *ClaudeTranslator) endHelpers(interrupted bool) []Event {
	var events []Event
	for _, id := range slices.Sorted(maps.Keys(t.helpers)) {
		switch h := t.helpers[id]; {
		case h.ended:
		case h.resultPending:
			events = append(events, t.endHelper(h, HelperDone, "", ""))
		case !interrupted:
			events = append(events, t.endHelper(h, HelperFailed, h.lastText, helperDidNotFinish))
		case h.dropped > h.told:
			events = append(events, t.announce(h))
		}
	}
	t.forgetHelpers()
	return events
}

// forgetHelpers drops the turn's helpers. Their ids stay known as stale: a
// line one still prints must not become a helper of a later answer.
func (t *ClaudeTranslator) forgetHelpers() {
	for id, h := range t.helpers {
		t.stale[id] = true
		for step := range h.open {
			t.stale[step] = true
		}
	}
	for id, c := range t.calls {
		if isAgentTool(c.raw) {
			t.stale[id] = true
		}
	}
	for agent := range t.agents {
		t.stale[agent] = true // its later requests are no new helper's
	}
	clear(t.helpers)
	clear(t.agents)
	clear(t.waits)
}

// loseHelperSteps ends the helpers' open steps after a skipped line
// (closeLost).
func (t *ClaudeTranslator) loseHelperSteps() (events []Event, ids []string) {
	for _, hid := range slices.Sorted(maps.Keys(t.helpers)) {
		h := t.helpers[hid]
		for _, id := range slices.Sorted(maps.Keys(h.open)) {
			ids = append(ids, id)
			if !h.ended {
				ok := false
				events = append(events, t.helperEvent(h, Event{Type: EventHelperToolEnd, ID: id, OK: &ok,
					Summary: lostResultSummary, DroppedStep: h.open[id].over}))
			}
		}
		clear(h.open)
	}
	return events, ids
}

// helperMessage translates a message of the helper of the Agent call parent:
// the assistant's texts and tool calls, the user's tool results. A user text
// is the task (task_started carries it) and is not said again. The results
// go to the gate even when the helper is of an earlier turn: it may wait for
// them.
func (t *ClaudeTranslator) helperMessage(parent, role string, in claudeHelperLine, blocks []claudeContent) ([]Event, []toolResult) {
	stale := t.stale[parent]
	h := t.helpers[parent]
	var events []Event
	if h == nil {
		h = &helper{id: parent, ended: true} // a stale one: nothing is told of it
		if !stale {
			h = t.newHelper(parent, in.AgentID, in.TaskDescription)
			events = append(events, t.announce(h))
		}
	}
	key := in.UUID
	if key == "" {
		h.keyless++
		key = fmt.Sprintf("line-%d", h.keyless)
	}
	var results []toolResult
	for i, c := range blocks {
		switch {
		case role == "user" && c.Type == "tool_result":
			if t.hidden[c.ToolUseID] {
				delete(t.hidden, c.ToolUseID)
				continue
			}
			evs, res := t.helperStepEnd(h, c)
			events, results = append(events, evs...), append(results, res)
		case role != "assistant":
		case c.Type == "text":
			events = append(events, t.helperText(h, fmt.Sprintf("%s:%d", key, i), c.Text)...)
		case c.Type == "tool_use" && c.ID != "":
			if stale {
				t.stale[c.ID] = true // a helper this one starts is as late
			}
			events = append(events, t.helperStepStart(h, c)...)
		}
	}
	return events, results
}

func (t *ClaudeTranslator) helperText(h *helper, key, text string) []Event {
	if h.ended || strings.TrimSpace(text) == "" {
		return nil
	}
	h.lastText = cutUTF8(text, maxHelperTask)
	if h.full || h.events >= maxHelperEvents {
		h.dropped++
		return nil
	}
	if kept := cutUTF8(text, maxHelperText-h.textBytes); kept != text {
		h.full = true
		h.dropped++
		if text = kept; text == "" {
			return nil
		}
	}
	h.events++
	h.textBytes += len(text)
	h.full = h.full || h.textBytes >= maxHelperText
	return []Event{t.helperEvent(h, Event{Type: EventHelperText, EventKey: key, Text: text})}
}

func (t *ClaudeTranslator) helperStepStart(h *helper, c claudeContent) []Event {
	if ai.IsClaudeInternalTool(c.Name) {
		t.hidden[c.ID] = true
		return nil
	}
	if _, running := h.open[c.ID]; running || h.ended {
		return nil
	}
	args := toolArgs(string(c.Input))
	step := helperStep{toolCall: toolCall{raw: c.Name, args: args}, over: h.full || h.events >= maxHelperEvents}
	h.open[c.ID] = step
	if step.over {
		h.dropped++
		args = nil
	} else {
		h.events++
	}
	return []Event{t.helperEvent(h, Event{Type: EventHelperToolStart, ID: c.ID, Name: displayToolName(c.Name),
		Args: args, DroppedStep: step.over})}
}

// helperStepEnd reads the result of a helper's tool call. A call it never
// saw start ends no step (the step would have no name), but the gate hears
// of it. One that asked the owner has a waiting step and a name, so it starts
// here: the step would wait until the helper ends.
func (t *ClaudeTranslator) helperStepEnd(h *helper, c claudeContent) ([]Event, toolResult) {
	step, known := h.open[c.ToolUseID]
	var events []Event
	if asked, waited := t.waits[c.ToolUseID]; waited && !known {
		events = t.helperStepStart(h, claudeContent{ID: c.ToolUseID, Name: asked.raw, Input: asked.args})
		step, known = h.open[c.ToolUseID]
	}
	delete(t.waits, c.ToolUseID)
	delete(h.open, c.ToolUseID)
	end, res := readToolResult(c, step.toolCall, displayToolName(step.raw))
	res.newLink = "" // a helper's page is not one the session published
	events = append(events, t.helperCallResult(c.ToolUseID, res.text, res.isError)...)
	if known { // a helper already ended stays so; its open step still ends
		end.Type, end.DroppedStep = EventHelperToolEnd, step.over
		events = append(events, t.helperEvent(h, end))
	}
	return events, res
}

// cutUTF8 is s cut to at most limit bytes, never inside a letter.
func cutUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
