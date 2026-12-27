package sessionfeed

import (
	"context"
	"encoding/json"
	"time"

	"watchtower/internal/harness"
)

// PulledFeed is a harness module that reads its conversations itself: its
// transcript is not one file this package can parse (OpenCode's is an event
// log with the CLI's own export behind it). The feed finds it through the
// registry, as it finds Rollouts.
type PulledFeed interface {
	// ReadConversation is c's entries: all of them with a nil after, else
	// those that changed since after, which this method returned (Offset and
	// Mark) or an old caller kept. One it cannot use, or a chat that turned
	// out to differ from what the caller was given, reads everything again and
	// says so (Result.Replaced).
	// A conversation with nothing yet is an empty Result, never nil. On an
	// error the caller keeps the cursor it has.
	ReadConversation(ctx context.Context, c Conversation, after *Cursor) (*Result, error)
	// ReadSubagent is the chat of the subagent whose marker in c is id; nil
	// when c has no such subagent.
	ReadSubagent(ctx context.Context, c Conversation, id string) (*Result, error)
	// LiveLines reads the lines of c's file, in order, for LiveOf. An error
	// ends the read: the file says nothing about now.
	LiveLines(c Conversation) func(line []byte) (LiveEvent, error)
}

// Dropper is a PulledFeed that keeps chats it read in memory between reads.
// It ends their stay by itself too; a read after a drop is as complete as
// the one before.
type Dropper interface {
	// DropConversation forgets c, or with id set the chat of the subagent
	// whose marker in c is id.
	DropConversation(c Conversation, id string)
	// DropAll forgets every chat.
	DropAll()
}

// Drop tells c's module that its reader is done with c, or with id set with
// the subagent's chat of that marker.
func (c Conversation) Drop(id string) {
	if p, ok := pulledOf(c); ok {
		if d, ok := p.(Dropper); ok {
			d.DropConversation(c, id)
		}
	}
}

// DropAll makes every module forget the chats it holds.
func DropAll() {
	for _, h := range harness.All() {
		if d, ok := harness.As[Dropper](h); ok {
			d.DropAll()
		}
	}
}

// LiveEvent is what one line of a module's file (PulledFeed.LiveLines,
// LiveRollouts.LiveStep) says about the current turn.
type LiveEvent struct {
	Known bool // a record the module knows
	At    time.Time
	// TurnStart: a new turn. Working: the agent works on the same one.
	// TurnEnd: it stopped, until the next line of another kind.
	TurnStart, Working, TurnEnd bool
	Start                       *LiveAction // a tool call that began
	Done                        string      // the id of the action that ended
	// Agent is a subagent's state, joined to the earlier one of the same
	// Ref.ToolUseID: an empty field keeps what is known.
	Agent *LiveAgent
	// Agents are the same for a line that tells of several.
	Agents []LiveAgent
}

// Pulled reports that c's harness reads its conversations itself.
func (c Conversation) Pulled() bool {
	_, ok := pulledOf(c)
	return ok
}

func pulledOf(c Conversation) (PulledFeed, bool) {
	if !c.Rollout() {
		return nil, false
	}
	h, err := harness.Lookup(c.Harness)
	if err != nil {
		return nil, false
	}
	return harness.As[PulledFeed](h)
}

// ToolSummary is the one-line summary of a tool call, by Claude Code's tool
// names and input, as the live card shows it.
func ToolSummary(name string, input json.RawMessage) string { return toolSummary(name, input) }

// ClipSummary is the first line of s, cut to a summary's length.
func ClipSummary(s string) string { return clipSummary(firstLine(s)) }

func (r *liveReader) event(e LiveEvent) {
	r.recognized = r.recognized || e.Known
	if e.TurnStart {
		r.reset(e.At)
	}
	if e.Working {
		r.live.TurnActive = true
	}
	if e.Start != nil {
		r.start(*e.Start)
	}
	if e.Done != "" {
		r.complete(e.Done, e.At)
	}
	if e.Agent != nil {
		r.pulledAgent(*e.Agent)
	}
	for _, a := range e.Agents {
		r.pulledAgent(a)
	}
	if e.TurnEnd {
		r.live.TurnActive = false
		r.open = nil
		r.live.Latest = nil
	}
}

func (r *liveReader) pulledAgent(a LiveAgent) {
	if old := r.agents[a.Ref.ToolUseID]; old != nil {
		a.Ref.Type = firstNonEmpty(a.Ref.Type, old.Ref.Type)
		a.Ref.Description = firstNonEmpty(a.Ref.Description, old.Ref.Description)
		if !old.StartedAt.IsZero() {
			a.StartedAt = old.StartedAt
		}
	}
	a.CanOpen = a.Ref.AgentID != ""
	r.agents[a.Ref.ToolUseID] = &a
}
