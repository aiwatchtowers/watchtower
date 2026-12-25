package claude

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/chat/helperline"
)

// Stream reads what the CLI's stream-json lines say beside the chat's own
// answer: the usage limits and the helpers. Local to one child, as its
// LimitTracker.
type Stream struct{ LimitTracker }

// helperFields are what only a helper's lines and the system/task_* lines
// carry. The task's output_file is a local path and is not read.
type helperFields struct {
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

// HelperLine reads a line of a helper: any line with a parent call, and the
// CLI's notices of a task. ok is false for every other line, the chat's own.
func (*Stream) HelperLine(raw []byte) (line helperline.Line, ok bool, err error) {
	var head struct {
		Type    string          `json:"type"`
		Subtype string          `json:"subtype"`
		Parent  *string         `json:"parent_tool_use_id"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return helperline.Line{}, false, fmt.Errorf("decoding claude stream line: %w", err)
	}
	parent := ""
	if head.Parent != nil {
		parent = *head.Parent
	}
	if parent == "" && (head.Type != "system" || !strings.HasPrefix(head.Subtype, "task_")) {
		return helperline.Line{}, false, nil
	}
	var in helperFields
	// A field of an unexpected shape stays empty; the rest is still read.
	_ = json.Unmarshal(raw, &in)
	switch head.Type {
	case "system":
		return in.notice(head.Subtype), true, nil
	case "assistant", "user":
		kind := helperline.Said
		if head.Type == "user" {
			kind = helperline.Returned
		}
		blocks, err := helperBlocks(head.Message)
		if err != nil {
			return helperline.Line{}, true, err
		}
		return helperline.Line{Kind: kind, Call: parent, AgentID: in.AgentID, Description: in.TaskDescription,
			Key: in.UUID, Blocks: blocks}, true, nil
	}
	return helperline.Line{}, true, nil
}

// notice reads system/task_started and system/task_notification, the
// helper's end.
func (in helperFields) notice(subtype string) helperline.Line {
	switch subtype {
	case "task_started":
		return helperline.Line{Kind: helperline.Started, Call: in.ToolUseID, AgentID: in.TaskID,
			IsAgent: in.TaskType == "local_agent" || in.SubagentType != "",
			Type:    in.SubagentType, Description: in.Description, Task: in.Prompt, Background: in.IsBackgrounded}
	case "task_notification":
		status := helperline.Failed
		switch in.Status {
		case "completed":
			status = helperline.Completed
		case "stopped", "killed":
			status = helperline.Stopped
		}
		return helperline.Line{Kind: helperline.Ended, Call: in.ToolUseID, AgentID: in.TaskID,
			Status: status, Report: in.Summary}
	}
	return helperline.Line{}
}

// helperBlocks reads a message leniently: a plain-string content (or an
// unknown shape) yields no blocks rather than failing the line.
func helperBlocks(message json.RawMessage) ([]helperline.Block, error) {
	if message == nil {
		return nil, nil
	}
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(message, &m); err != nil {
		return nil, fmt.Errorf("decoding a claude helper's message: %w", err)
	}
	var content []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	}
	if len(m.Content) > 0 && json.Unmarshal(m.Content, &content) != nil {
		content = nil
	}
	var blocks []helperline.Block
	for _, c := range content {
		var b helperline.Block // an unknown part keeps its place: a text's place is its key
		switch c.Type {
		case "text":
			b = helperline.Block{Kind: helperline.Text, Text: c.Text}
		case "tool_use":
			b = helperline.Block{Kind: helperline.ToolCall, ID: c.ID, Name: c.Name, Input: c.Input}
		case "tool_result":
			b = helperline.Block{Kind: helperline.ToolResult, ID: c.ToolUseID, Content: c.Content, IsError: c.IsError}
		}
		blocks = append(blocks, b)
	}
	return blocks, nil
}

// StartsHelper reports whether the CLI tool name starts a helper (Task is its
// older name).
func (*Stream) StartsHelper(tool string) bool { return tool == "Agent" || tool == "Task" }

// backgroundLaunchPrefix opens the result of an Agent call whose helper runs
// on in the background: a notice, not the helper's result.
const backgroundLaunchPrefix = "Async agent launched"

// handBackTrailer is what the CLI adds after a helper's report, whole and at
// the very end (some CLIs leave the duration out): a line or a <usage> block
// of the report's own stays.
var handBackTrailer = regexp.MustCompile(`(?:^|\n)agentId: \S+\n<usage>subagent_tokens: \d+\ntool_uses: \d+(?:\nduration_ms: \d+)?</usage>\s*$`)

// HelperReport is the helper's own report in the result of its Agent call:
// the CLI frames it (a "[Subagent hand-back]" line, the report indented by
// two spaces) and adds the agent's id and a <usage> block for the model. A
// text without the frame loses only that trailer. running says that the
// result is the notice of a helper that runs on in the background.
func (*Stream) HelperReport(text string) (report string, running bool) {
	running = strings.HasPrefix(strings.TrimSpace(text), backgroundLaunchPrefix)
	lines := strings.Split(text, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "[Subagent hand-back]") })
	if i < 0 {
		return strings.TrimSpace(handBackTrailer.ReplaceAllString(text, "")), running
	}
	var body []string
	for _, l := range lines[i+1:] {
		own, indented := strings.CutPrefix(l, "  ")
		if !indented && strings.TrimSpace(l) != "" {
			break // the trailer: every line of the report is indented
		}
		body = append(body, own)
	}
	return strings.TrimSpace(strings.Join(body, "\n")), running
}
