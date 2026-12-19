package chat

import (
	"strings"
	"unicode"
)

// maxAskedBy caps a card's "Asked by" text, in characters.
const maxAskedBy = 120

// unnamedHelper stands for a helper with no known description.
const unnamedHelper = "a helper"

// askedBy is a helper's description as a card shows it: one plain line, so
// what the model wrote cannot look like the rest of the card. Breaks, tabs
// and control characters are one space; bidirectional controls, which reorder
// the text around them, are removed.
func askedBy(description string) string {
	line := strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Bidi_Control, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, description)
	if line = truncateRunes(collapseSpace(line), maxAskedBy); line == "" {
		return unnamedHelper
	}
	return line
}

// helperCall is what the gate knows of the helper a request came from.
type helperCall struct {
	helperID, description string
	// over: its call is past the helper's limit, so it has no step.
	over bool
	// late: a helper of an earlier turn, whose events are told no more.
	late bool
}

// asker finds the helper req came from: by its agent, else by the call it
// started; the zero helperCall when neither is known. It is for the card and
// the waiting step only, never for the decision.
func (g *gate) asker(req permissionRequest) helperCall {
	var c helperCall
	if g.opts.Helper != nil && req.AgentID != "" {
		c.helperID, c.description, _ = g.opts.Helper(req.AgentID)
	}
	if g.helperCall != nil {
		c = g.helperCall(c, req)
	}
	return c
}

// askedBy is the request's AskedBy: "" for a call of the chat itself.
func (g *gate) askedBy(req permissionRequest) string {
	c := g.asker(req)
	if req.AgentID == "" && c == (helperCall{}) {
		return ""
	}
	return askedBy(c.description)
}

// waitEvent says which step waits on row id: the helper's, else the answer's.
// The helper is looked up again, for its lines may have come while the row
// was written. False for a late helper: no step of this turn is its.
func (g *gate) waitEvent(turn string, req permissionRequest, id int64) (Event, bool) {
	e, c := toolWaitEvent(turn, req.ToolUseID, id), g.asker(req)
	if c.helperID != "" {
		e.Type, e.HelperID, e.DroppedStep = EventHelperToolWait, c.helperID, c.over
	}
	return e, !c.late
}

// helperCall completes c, what is known of req's helper by its agent, with
// what the running turn's lines say of the call itself.
func (t *ClaudeTranslator) helperCall(c helperCall, req permissionRequest) helperCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.helpers[c.helperID]
	if h == nil {
		for _, other := range t.helpers {
			if _, ok := other.open[req.ToolUseID]; ok {
				h = other
				break
			}
		}
	}
	if h == nil {
		return helperCall{late: t.stale[req.ToolUseID] || t.stale[req.AgentID]}
	}
	over := h.full || h.events >= maxHelperEvents
	if step, ok := h.open[req.ToolUseID]; ok {
		over = step.over
	}
	return helperCall{helperID: h.id, description: h.description, over: over}
}
