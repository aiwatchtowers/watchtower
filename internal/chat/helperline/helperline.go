// Package helperline is what a chat learns from its agent about a helper (a
// sub-agent of the running turn), in no harness's own words. A harness module
// reads its CLI's lines into it; the chat keeps the books (helpers.go).
package helperline

import "encoding/json"

// Kind is what a line says of a helper. The zero Kind says nothing: the line
// is a helper's, never the chat's own, and has nothing to show.
type Kind int

const (
	// Started: the helper runs (Agent, Description, Task, Background).
	Started Kind = iota + 1
	// Ended: the helper is over (Status, Report).
	Ended
	// Said: a message of the helper, its texts and tool calls (Blocks).
	Said
	// Returned: the results of the helper's tool calls (Blocks).
	Returned
)

// Status is how a helper ended.
type Status int

const (
	Failed Status = iota
	Completed
	Stopped
)

// Line is one line of a helper.
type Line struct {
	Kind Kind
	// Call is the tool call that started the helper: its id in the chat.
	Call string
	// AgentID is the CLI's own id of the helper, "" when the line has none.
	AgentID string
	// IsAgent: the line itself says that the task is an agent, no command.
	IsAgent bool
	// Type, Description and Task are the helper's kind, short name and
	// prompt, each "" when the line has none.
	Type, Description, Task string
	// Background: the helper outlives its call.
	Background bool
	Status     Status
	// Report is the helper's result, or why it failed.
	Report string
	// Key is the message's own id, "" when it has none.
	Key    string
	Blocks []Block
}

// BlockKind is the kind of one part of a message.
type BlockKind int

const (
	Text BlockKind = iota + 1
	ToolCall
	ToolResult
)

// Block is one part of a helper's message.
type Block struct {
	Kind BlockKind
	// Text is a Text's words.
	Text string
	// ID is the tool call's id, of a ToolCall and of its ToolResult.
	ID string
	// Name and Input are a ToolCall's.
	Name  string
	Input json.RawMessage
	// Content and IsError are a ToolResult's.
	Content json.RawMessage
	IsError bool
}
