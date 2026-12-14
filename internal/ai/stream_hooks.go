package ai

import "context"

// StreamJSONHooks drive a stream-json run (SetStreamJSONInput). The caller
// owns the protocol answers, so this package needs no chat or connector code.
type StreamJSONHooks struct {
	// ExtraAllowed are appended to --allowedTools (e.g. the Slack connector's
	// read tools as mcp__claude_ai_Slack__<name>).
	ExtraAllowed []string
	// ExtraDisallowed are appended to --disallowedTools.
	ExtraDisallowed []string
	// WaitReady runs once the child started, before the user message is
	// sent: lines is the child's stdout (closed when it ends), write sends
	// one line to its stdin. An error ends the run with it. nil = none.
	WaitReady func(ctx context.Context, lines <-chan string, write func(string) error) error
	// OnControl answers one control_request line with the line to write
	// back ("" = no answer). Every tool not in --allowedTools reaches it as
	// a can_use_tool request (--permission-prompt-tool stdio), so it must
	// deny what it does not know. nil = every request is left unanswered,
	// which the CLI never gets past: set it.
	OnControl func(line string) string
	// OnToolResult observes each finished tool call: its name as the model
	// called it, whether it failed, and its result text. nil = none.
	OnToolResult func(name string, isError bool, text string)
	// Gate, when set, is a chat run's permission gate (#2595) and takes
	// every control line in place of OnControl: it answers through write
	// itself, now or — after the owner's Allow — later, from its own
	// goroutine. It hears each tool result by id and the child's end. A run
	// with a gate keeps --strict-mcp-config (only Watchtower's servers load)
	// and, with the chat built-ins on (ChatBuiltinsOn), sees the chat set
	// (ChatBuiltinTools). Query and QuerySync both drive it.
	Gate StreamGate
	// Wrap turns the CLI and its argv into the program to start: the file
	// sandbox the claude.ai connectors' children run in (CHAT-05,
	// chat.ChildSandbox.Command). Required: nil = the run is refused and no
	// child starts.
	Wrap func(bin string, args []string) (string, []string)
}

// StreamGate answers one stream-json child's permission requests
// (StreamJSONHooks.Gate; chat.StreamGate).
type StreamGate interface {
	// Control gets every control line of the child (control_request,
	// control_cancel_request); write sends one line to its stdin and fails
	// once the input is closed.
	Control(line string, write func(string) error)
	// ToolResult reports one finished tool call by its tool_use id.
	ToolResult(toolUseID string, isError bool, text string)
	// Ended runs once the child is gone (reaped), however the run ended.
	Ended()
}

// chatGated reports whether the run is a gated chat run with the chat
