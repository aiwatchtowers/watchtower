package agy

import "watchtower/internal/db"

// agy has no hook for its permission prompt, and a Return into one answers
// it. So every open tool call may have one, and holds the Return of a line we
// type (spec P2). A call is open from its PreToolUse to its PostToolUse, which
// does not come for a call that was denied, declined or interrupted. The next
// event of the same conversation that cannot fall inside a call closes those.
//
// Subagents ask in the same terminal, so their calls count too, each under its
// own conversation. A dead subagent sends no more events, so only the parent's
// fullyIdle Stop, or the end of the program, closes its calls.

// toolChange is what p says about the open calls; nil when nothing.
func toolChange(p hookPayload, subagent bool) *db.ToolChange {
	c := db.ToolChange{Conversation: p.Conversation}
	switch p.Event {
	case hookPreToolUse:
		c.Op, c.Step = db.ToolOpen, p.Step.String()
	case hookPostToolUse:
		c.Op, c.Step = db.ToolClose, p.Step.String()
	case hookStop:
		if p.FullyIdle && !subagent {
			return &db.ToolChange{Op: db.ToolCloseAll}
		}
		c.Op = db.ToolCloseConversation
	case hookSessionStart, hookPreInvocation, hookPostInvocation:
		c.Op = db.ToolCloseConversation
	default:
		return nil
	}
	return &c
}
