package agentlog

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// subcommandPrograms keep their first argument in the target ("git commit")
// so #298 can find commits and PRs; nothing past it is ever stored.
var subcommandPrograms = map[string]bool{"git": true, "gh": true, "go": true, "make": true, "npm": true, "swift": true}

var fileTools = map[string]bool{"Read": true, "Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// ResultText reads a tool_result content (a string or a list of text
// blocks) for classification only; it is never stored.
func ResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil && len(blocks) > 0 {
		return blocks[0].Text
	}
	return ""
}

// ResultSize is the byte length of a tool_result content: a string, or the
// sum of its text blocks; nil (not measured) when it has no text at all
// (an image or a tool reference).
func ResultSize(raw json.RawMessage) *int64 {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		n := int64(len(s))
		return &n
	}
	var blocks []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var n int64
	measured := false
	for _, b := range blocks {
		if b.Type == "text" && b.Text != nil {
			n, measured = n+int64(len(*b.Text)), true
		}
	}
	if !measured {
		return nil
	}
	return &n
}

// IsAgentTool reports a sub-agent launch tool (Claude's Agent, older Task).
func IsAgentTool(name string) bool { return name == "Agent" || name == "Task" }

// workbenchTargetTools take a board target id; the MCP server name is spelled
// with a hyphen (Claude) or an underscore (Codex).
var workbenchTargetTools = map[string]bool{"update_target": true, "add_comment": true, "ask_owner": true,
	"get_target": true, "list_comments": true, "finish_session": true, "record_decision": true}

func workbenchTool(name string) (string, bool) {
	for _, pre := range []string{"mcp__watchtower-workbench__", "mcp__watchtower_workbench__"} {
		if t, ok := strings.CutPrefix(name, pre); ok {
			return t, true
		}
	}
	return "", false
}

// workbenchTarget is "#<id>" of the board target an MCP call is about; no
// other input field is read.
func workbenchTarget(tool string, input json.RawMessage) string {
	var in struct {
		TargetID *int64 `json:"target_id"`
		Items    []struct {
			ParentID *int64 `json:"parent_id"`
		} `json:"items"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	id := in.TargetID
	if tool == "create_targets" {
		id = nil
		for _, it := range in.Items {
			if it.ParentID != nil {
				id = it.ParentID
				break
			}
		}
	} else if !workbenchTargetTools[tool] {
		return ""
	}
	if id == nil {
		return ""
	}
	return "#" + strconv.FormatInt(*id, 10)
}

// ToolTarget is the content-free description of what a tool touched
// (AGENTLOG-01): a folder-relative path, or a shell program (+ subcommand).
func ToolTarget(name string, input json.RawMessage, folder string) string {
	if t, ok := workbenchTool(name); ok {
		return workbenchTarget(t, input)
	}
	if IsAgentTool(name) {
		var in struct {
			SubagentType string `json:"subagent_type"`
		}
		if json.Unmarshal(input, &in) != nil || in.SubagentType == "" || !progRe.MatchString(in.SubagentType) {
			return "general-purpose"
		}
		return in.SubagentType
	}
	var in struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Command      string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	switch {
	case fileTools[name]:
		path := in.FilePath
		if path == "" {
			path = in.NotebookPath
		}
		return RelativeTarget(path, folder)
	case name == "Bash":
		return ShellTarget(in.Command)
	}
	return ""
}

// RelativeTarget is path relative to folder, "<outside>" when it lies outside
// it, "" for an empty path.
func RelativeTarget(path, folder string) string {
	if path == "" {
		return ""
	}
	rel, err := filepath.Rel(folder, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "<outside>"
	}
	return rel
}

// IsProgramName reports whether name has a program name's shape (letters,
// digits and ._+-), so a tool named that way may be kept as its own name.
func IsProgramName(name string) bool { return progRe.MatchString(name) }

var (
	envAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	progRe      = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
	subcmdRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// skipEnvAssign drops one leading NAME=value (value may be quoted) from s.
func skipEnvAssign(s string) (string, bool) {
	loc := envAssignRe.FindStringIndex(s)
	if loc == nil {
		return s, false
	}
	rest := s[loc[1]:]
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		end := strings.IndexByte(rest[1:], rest[0])
		if end < 0 {
			return "", true
		}
		rest = rest[end+2:]
	} else if i := strings.IndexAny(rest, " \t"); i >= 0 {
		rest = rest[i:]
	} else {
		rest = ""
	}
	return strings.TrimLeft(rest, " \t"), true
}

// skippedPrograms only move or configure the shell; the next command is the
// real one.
var skippedPrograms = map[string]bool{"cd": true, "pushd": true, "popd": true, "export": true, "set": true, "source": true, ".": true}

var segmentSplitRe = regexp.MustCompile(`&&|\|\||;|\n`)

// stripWrappers drops leading env assignments and the timeout/env/time/nice
// wrappers (with their numeric argument) from a command segment.
func stripWrappers(s string) string {
	for {
		s = strings.TrimSpace(s)
		if rest, ok := skipEnvAssign(s); ok {
			s = rest
			continue
		}
		fields := strings.Fields(s)
		if len(fields) == 0 {
			return ""
		}
		var drop int
		switch fields[0] {
		case "env", "time":
			drop = 1
		case "timeout":
			drop = 1
			if len(fields) > 1 && !strings.HasPrefix(fields[1], "-") {
				drop = 2
			}
		case "nice":
			drop = 1
			if len(fields) > 2 && fields[1] == "-n" {
				drop = 3
			}
		default:
			return s
		}
		s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), fields[0]))
		for i := 1; i < drop; i++ {
			s = strings.TrimSpace(strings.TrimPrefix(s, fields[i]))
		}
	}
}

// ShellTarget returns the program and at most one subcommand of the first
// real command in a shell line, skipping cd/export-style segments, env
// assignments and wrappers. Nothing else from the line is ever kept.
func ShellTarget(cmd string) string {
	for _, seg := range segmentSplitRe.Split(cmd, -1) {
		if i := strings.IndexByte(seg, '|'); i >= 0 {
			seg = seg[:i]
		}
		fields := strings.Fields(stripWrappers(seg))
		if len(fields) == 0 {
			continue
		}
		prog := filepath.Base(fields[0])
		if skippedPrograms[prog] {
			continue
		}
		if !progRe.MatchString(prog) {
			return ""
		}
		if len(fields) > 1 {
			switch {
			case prog == "bash" || prog == "sh" || prog == "zsh":
				if script := filepath.Base(fields[1]); !strings.HasPrefix(fields[1], "-") && progRe.MatchString(script) {
					return prog + " " + script
				}
			case subcommandPrograms[prog] && subcmdRe.MatchString(fields[1]) && !strings.HasPrefix(fields[1], "-"):
				return prog + " " + fields[1]
			}
		}
		return prog
	}
	return ""
}

// TurnTrigger tells the owner's own turn from a system-injected one: a task or
// sub-agent notification, or a hook / reminder block. Leading whitespace is
// ignored.
func TurnTrigger(text string) string {
	text = strings.TrimLeft(text, " \t\r\n")
	switch {
	case strings.HasPrefix(text, "[Request interrupted by user"):
		return "interrupt"
	case strings.HasPrefix(text, "<task-notification>"), strings.HasPrefix(text, "<agent-message"):
		return "notification"
	case strings.HasPrefix(text, "<system-reminder>"), strings.HasPrefix(text, "Stop hook feedback:"):
		return "hook"
	}
	return "owner"
}

// Error classes of a failed tool result (agent_log_events.error_class),
// derived from the result text in memory; the text itself is never stored.
const (
	ClassExitCode       = "exit_code"
	ClassNotFound       = "not_found"
	ClassTimeout        = "timeout"
	ClassEditNoMatch    = "edit_no_match"
	ClassEditMultiMatch = "edit_multi_match"
	ClassStaleRead      = "stale_read"
	ClassTooLarge       = "too_large"
	ClassInputInvalid   = "input_invalid"
	ClassNoSuchTool     = "no_such_tool"
	ClassUnknownAgent   = "unknown_agent"
	ClassIsolation      = "isolation_block"
	ClassSleepBlocked   = "sleep_blocked"
	ClassAgentLimit     = "agent_limit"
	ClassOther          = "other"
)
