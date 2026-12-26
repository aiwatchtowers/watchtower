package chat

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"watchtower/internal/chat/helperline"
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

// helperDialect is how the chat's CLI speaks of its helpers.
type helperDialect interface {
	// StartsHelper reports whether the CLI tool starts a helper.
	StartsHelper(tool string) bool
	// HelperReport is the helper's own report in the result of the call that
	// started it; running says that the helper is still at work.
	HelperReport(text string) (report string, running bool)
}

// turnBook is what a chat keeps of its running turn's tool calls and
// helpers. mu guards all of it; the methods without a word on the lock want
// it held.
type turnBook struct {
	turnID       func() string
	dialect      helperDialect
	internalTool func(tool string) bool // the CLI's own plumbing, never shown

	mu          sync.Mutex
	calls       map[string]toolCall // tool_use id → raw name and input, until its result
	hidden      map[string]bool     // tool_use ids of internal tools
	helpers     map[string]*helper  // the turn's helpers, by their Agent call
	agents      map[string]string   // the CLI's agent id → that call
	stale       map[string]bool     // earlier turns' helpers and their open calls
	waits       map[string]toolCall // the turn's calls that asked the owner, as their request said
	interrupted bool
}

// helperLine translates a line of a helper: its events and its tool results.
func (t *turnBook) helperLine(l helperline.Line) ([]Event, []toolResult) {
	switch l.Kind {
	case helperline.Started:
		return t.helperStarted(l), nil
	case helperline.Ended:
		return t.helperNotified(l), nil
	case helperline.Said, helperline.Returned:
		return t.helperMessage(l)
	}
	return nil, nil
}

// HelperByAgent is the running turn's helper the CLI calls agentID: its id
// (the Agent call) and its description. Takes the lock.
func (t *turnBook) HelperByAgent(agentID string) (helperID, description string, ok bool) {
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
func (t *turnBook) startedBy(id string) toolCall {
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
func (t *turnBook) newHelper(id, agentID, description string) *helper {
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

func (t *turnBook) nameAgent(h *helper, agentID string) {
	if agentID != "" {
		h.agentID = agentID
		t.agents[agentID] = h.id
	}
}

// helperEvent is an event of h: its id and what it dropped so far are on
// every one.
func (t *turnBook) helperEvent(h *helper, e Event) Event {
	e.TurnID, e.HelperID, e.Dropped = t.turnID(), h.id, h.dropped
	h.told = h.dropped
	return e
}

func (t *turnBook) announce(h *helper) Event {
	return t.helperEvent(h, Event{Type: EventHelperStart, AgentID: h.agentID, HelperType: h.kind,
		Description: h.description, Task: h.task})
}

// helperStarted reads a helper's start: its agent, type, description and
// task. A task that is no agent (a command) is ignored.
func (t *turnBook) helperStarted(in helperline.Line) []Event {
	id := in.Call
	if id == "" || t.stale[id] {
		return nil
	}
	h := t.helpers[id]
	if h == nil {
		if !in.IsAgent && !t.dialect.StartsHelper(t.startedBy(id).raw) {
			return nil
		}
		h = t.newHelper(id, in.AgentID, "")
	}
	if h.named || h.ended {
		return nil
	}
	h.named, h.background = true, in.Background
	t.nameAgent(h, in.AgentID)
	if in.Type != "" {
		h.kind = in.Type
	}
	if in.Description != "" {
		h.description = in.Description
	}
	if in.Task != "" {
		h.task = cutUTF8(in.Task, maxHelperTask)
	}
	return []Event{t.announce(h)}
}

// helperNotified reads the notice of a helper's end.
func (t *turnBook) helperNotified(in helperline.Line) []Event {
	h := t.helpers[in.Call]
	if h == nil {
		h = t.helpers[t.agents[in.AgentID]]
	}
	var events []Event
	if h == nil {
		if in.Call == "" || t.stale[in.Call] || !t.dialect.StartsHelper(t.startedBy(in.Call).raw) {
			return nil
		}
		h = t.newHelper(in.Call, in.AgentID, "")
		events = append(events, t.announce(h))
	}
	if h.ended {
		return events
	}
	if in.Status == helperline.Completed {
		result := in.Report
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
	if in.Status == helperline.Stopped {
		return append(events, t.endHelper(h, HelperStopped, h.lastText, ""))
	}
	return append(events, t.failHelper(h, in.Report))
}

// helperCallResult reads the result of the Agent call id: the end of a
// helper that had no notice of its own. Nil for any other call.
func (t *turnBook) helperCallResult(id, text string, isError bool) []Event {
	h := t.helpers[id]
	if h == nil || h.ended {
		return nil
	}
	text, running := t.dialect.HelperReport(text)
	switch {
	case isError && t.interrupted:
		return nil // the store decides (see endHelpers)
	case isError:
		return []Event{t.failHelper(h, text)}
	case h.resultPending:
		return []Event{t.endHelper(h, HelperDone, text, "")}
	case h.background || running:
		return nil
	case h.lastText != "":
		return []Event{t.endHelper(h, HelperDone, h.lastText, "")}
	default:
		return []Event{t.endHelper(h, HelperDone, text, "")}
	}
}

func (t *turnBook) failHelper(h *helper, reason string) Event {
	if reason = truncateRunes(collapseSpace(reason), SummaryMaxRunes); reason == "" {
		reason = helperFailedNoReason
	}
	return t.endHelper(h, HelperFailed, h.lastText, reason)
}

// endHelper ends h; its open steps end with it (the store closes them).
func (t *turnBook) endHelper(h *helper, status, result, reason string) Event {
	h.ended = true
	return t.helperEvent(h, Event{Type: EventHelperEnd, Status: status, Summary: cutUTF8(result, maxHelperTask), Error: reason})
}

// endHelpers ends the helpers the turn's end left without one, and forgets
// them all. An interrupted turn announces none of them: the owner's Stop and
// a closing session interrupt the CLI alike, and only the store knows which
// it was (it ends them `stopped` or `failed` with the turn). One whose last
// event came before its last dropped text is started again, for the count.
func (t *turnBook) endHelpers(interrupted bool) []Event {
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
func (t *turnBook) forgetHelpers() {
	for id, h := range t.helpers {
		t.stale[id] = true
		for step := range h.open {
			t.stale[step] = true
		}
	}
	for id, c := range t.calls {
		if t.dialect.StartsHelper(c.raw) {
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
func (t *turnBook) loseHelperSteps() (events []Event, ids []string) {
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

// helperMessage translates a message of a helper: the texts and tool calls it
// said, or the results it got back. A text it got is the task (its start
// carries it) and is not said again. The results go to the gate even when the
// helper is of an earlier turn: it may wait for them.
func (t *turnBook) helperMessage(in helperline.Line) ([]Event, []toolResult) {
	stale := t.stale[in.Call]
	h := t.helpers[in.Call]
	var events []Event
	if h == nil {
		h = &helper{id: in.Call, ended: true} // a stale one: nothing is told of it
		if !stale {
			h = t.newHelper(in.Call, in.AgentID, in.Description)
			events = append(events, t.announce(h))
		}
	}
	key := in.Key
	if key == "" {
		h.keyless++
		key = fmt.Sprintf("line-%d", h.keyless)
	}
	var results []toolResult
	for i, c := range in.Blocks {
		switch {
		case in.Kind == helperline.Returned:
			if c.Kind != helperline.ToolResult {
				continue
			}
			if t.hidden[c.ID] {
				delete(t.hidden, c.ID)
				continue
			}
			evs, res := t.helperStepEnd(h, c)
			events, results = append(events, evs...), append(results, res)
		case c.Kind == helperline.Text:
			events = append(events, t.helperText(h, fmt.Sprintf("%s:%d", key, i), c.Text)...)
		case c.Kind == helperline.ToolCall && c.ID != "":
			if stale {
				t.stale[c.ID] = true // a helper this one starts is as late
			}
			events = append(events, t.helperStepStart(h, c)...)
		}
	}
	return events, results
}

func (t *turnBook) helperText(h *helper, key, text string) []Event {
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

func (t *turnBook) helperStepStart(h *helper, c helperline.Block) []Event {
	if t.internalTool(c.Name) {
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
func (t *turnBook) helperStepEnd(h *helper, c helperline.Block) ([]Event, toolResult) {
	step, known := h.open[c.ID]
	var events []Event
	if asked, waited := t.waits[c.ID]; waited && !known {
		events = t.helperStepStart(h, helperline.Block{ID: c.ID, Name: asked.raw, Input: asked.args})
		step, known = h.open[c.ID]
	}
	delete(t.waits, c.ID)
	delete(h.open, c.ID)
	end, res := readToolResult(c, step.toolCall, displayToolName(step.raw))
	res.newLink = "" // a helper's page is not one the session published
	events = append(events, t.helperCallResult(c.ID, res.text, res.isError)...)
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
