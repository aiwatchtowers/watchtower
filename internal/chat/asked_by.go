package chat

import (
	"strings"
	"unicode"
)

// maxAskedBy caps a card's "Asked by" text, in characters.
const maxAskedBy = 120

// unnamedHelper stands for a helper with no known description.
const unnamedHelper = "a helper"

// AskedBy is askedBy for a card the gate does not file: the browser's, which
// the chat's MCP server does (agentbrowser.CardChat).
func AskedBy(description string) string { return askedBy(description) }

// askedBy is a helper's description as a card shows it: one plain line, so
// what the model wrote cannot look like the rest of the card. Breaks, tabs
// and control characters are one space; bidirectional controls, which reorder
// the text around them, are removed, and so is what cannot be seen before the
// first visible character.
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
	line = strings.TrimLeftFunc(collapseSpace(line), func(r rune) bool { return !visible(r) })
	if line == "" {
		return unnamedHelper
	}
	return truncateRunes(line, maxAskedBy)
}

// visible reports whether r draws something: not a space, a zero-width
// character or one of the letters and marks drawn as nothing.
func visible(r rune) bool {
	return unicode.IsGraphic(r) && !unicode.IsSpace(r) && r != '\u2800' &&
		!unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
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
// started; the zero helperCall when neither is known. waits says that the
// call's wait is about to be told. It is for the card and the waiting step
// only, never for the decision.
func (g *gate) asker(req permissionRequest, waits bool) helperCall {
	var c helperCall
	if g.opts.Helper != nil && req.AgentID != "" {
		c.helperID, c.description, _ = g.opts.Helper(req.AgentID)
	}
	if g.helperCall != nil {
		c = g.helperCall(c, req, waits)
	}
	return c
}

// askedBy is the request's AskedBy: "" for a call of the chat itself.
func (g *gate) askedBy(req permissionRequest) string {
	c := g.asker(req, false)
	if req.AgentID == "" && c == (helperCall{}) {
		return ""
	}
	return askedBy(c.description)
}

// waitEvent says which step waits on row id: the helper's, else the answer's.
// The helper is looked up again, for its lines may have come while the row
// was written. False for a late helper: no step of this turn is its.
func (g *gate) waitEvent(turn string, req permissionRequest, id int64) (Event, bool) {
	e, c := toolWaitEvent(turn, req.ToolUseID, id), g.asker(req, true)
	if c.helperID != "" {
		e.Type, e.HelperID, e.DroppedStep = EventHelperToolWait, c.helperID, c.over
	}
	return e, !c.late
}

// helperCall completes c, what is known of req's helper by its agent, with
// what the running turn's lines say of the call itself. A call that waits is
// kept in t.waits for helperStepEnd.
func (t *ClaudeTranslator) helperCall(c helperCall, req permissionRequest, waits bool) helperCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	if waits {
		t.waits[req.ToolUseID] = toolCall{raw: req.ToolName, args: req.Input}
	}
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
