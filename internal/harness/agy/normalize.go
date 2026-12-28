package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"watchtower/internal/sessionagent"
)

// hookPayload is what the hooks read of agy's stdin (camelCase, capture
// testdata/l0/tui-1.6.4). Every event carries the conversation, its root and
// its transcript; a subagent's names the parent as the root.
type hookPayload struct {
	Event          string `json:"hookEventName"`
	Conversation   string `json:"conversationId"`
	Root           string `json:"rootConversationId"`
	TranscriptPath string `json:"transcriptPath"`
	Cwd            string `json:"cwd"`
	// InvocationNum counts the model calls of one turn from 0.
	InvocationNum int `json:"invocationNum"`
	// Step is the call's number in its conversation, on both tool events.
	Step     json.Number `json:"stepIdx"`
	ToolCall struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`
	// Error is a Stop's; a PostToolUse has one too, empty even after a
	// command that failed, and it is not read.
	Error             string `json:"error"`
	TerminationReason string `json:"terminationReason"`
	// FullyIdle false: a subagent still runs, and agy starts the next model
	// call by itself when it reports.
	FullyIdle bool `json:"fullyIdle"`
	// ContinuationActive: this turn goes on because a Stop hook asked for it.
	ContinuationActive bool `json:"continuationActive"`
}

// agy's hook events.
const (
	hookSessionStart   = "SessionStart"
	hookPreInvocation  = "PreInvocation"
	hookPreToolUse     = "PreToolUse"
	hookPostToolUse    = "PostToolUse"
	hookPostInvocation = "PostInvocation"
	hookStop           = "Stop"
)

// Normalize decodes one agy hook input into the generic event.
//
// The conversation id and the transcript come with the root conversation's
// SessionStart and with every PreInvocation of it. /clear and /new are one
// command: the next prompt opens a new conversation with its own
// SessionStart. After `agy -r` (also with an id it does not know) and after a
// move in agy's conversation picker there is none, so the move shows as the
// next prompt's id. The first model call of a turn reads as the prompt, a later
// one as work that goes on. PostInvocation only closes tool calls. A Stop with
// a subagent still running is work that goes on: agy starts the next call by
// itself.
//
// A subagent's event keeps no Event, id, path or folder, only its tool calls.
// An event of a name we do not know is ignored.
func (adapter) Normalize(raw []byte) (sessionagent.Event, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return sessionagent.Event{}, io.EOF
	}
	if raw[0] != '{' {
		return sessionagent.Event{}, errors.New("agy: the hook input is no JSON object")
	}
	var p hookPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return sessionagent.Event{}, err
	}
	subagent := p.Root != "" && p.Conversation != p.Root
	tools := toolChange(p, subagent)
	name := genericEvent(p)
	if subagent || name == "" {
		return sessionagent.Event{Tools: tools}, nil
	}
	ev := sessionagent.Event{
		Event: name, SessionID: p.Conversation, TranscriptPath: p.TranscriptPath, Cwd: p.Cwd, Tools: tools,
		MovesRow: p.Event == hookSessionStart || p.Event == hookPreInvocation,
	}
	switch p.Event {
	case hookSessionStart:
		ev.Source = "startup"
	case hookPreToolUse, hookPostToolUse:
		ev.ToolName, ev.ToolInput = p.ToolCall.Name, p.ToolCall.Args
	case hookStop:
		ev.StopHookActive = p.ContinuationActive
		if name == "StopFailure" {
			ev.Error = failureType(p)
		}
	}
	return ev, nil
}

// genericEvent is the event of p in the names every hook reads; "" for one
// that says nothing of the row's state.
func genericEvent(p hookPayload) string {
	switch p.Event {
	case hookSessionStart, hookPreToolUse, hookPostToolUse:
		return p.Event
	case hookPreInvocation:
		if p.InvocationNum == 0 {
			return "UserPromptSubmit"
		}
		return "PostToolUse" // working, about no tool
	case hookStop:
		switch {
		case stopFailed(p): // first: a failure with a subagent still at work is not captured, and reads as one
			return "StopFailure"
		case !p.FullyIdle:
			return "PostToolUse" // working, about no tool
		}
		return "Stop"
	}
	return ""
}

// stopFailed says the turn ended in a failure. The only captured reason is
// NO_TOOL_CALL (the model was done); an unknown one without an error text
// ends the turn like it.
func stopFailed(p hookPayload) bool {
	reason := strings.ToLower(p.TerminationReason)
	return p.Error != "" || strings.Contains(reason, "error") || strings.Contains(reason, "fail")
}

// failureType is the failure's type as a JSON string. The error text itself
// is not kept: it can quote the conversation.
func failureType(p hookPayload) json.RawMessage {
	reason := strings.ToLower(p.TerminationReason)
	if reason == "" || reason == "no_tool_call" {
		reason = "error"
	}
	raw, _ := json.Marshal(reason) // a string always encodes
	return raw
}

// stopContinuation is a Stop hook's answer that starts another model call in
// the same turn; the next Stop says so in continuationActive.
func stopContinuation(reason string) []byte {
	b, _ := json.Marshal(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{"continue", reason}) // two strings always encode
	return append(b, '\n')
}

// injectBrief is a SessionStart or PreInvocation hook's answer that shows the
// model text as a system message; {} shows nothing. agy drops the whole answer
// over one key it does not know.
func injectBrief(text string) []byte {
	type message struct {
		Text string `json:"systemMessage"`
	}
	type step struct {
		Message message `json:"systemMessage"`
	}
	var out struct {
		Steps []step `json:"injectSteps,omitempty"`
	}
	if text != "" {
		out.Steps = []step{{message{text}}}
	}
	b, _ := json.Marshal(out) // a string always encodes: invalid UTF-8 is replaced
	return append(b, '\n')
}
