package agentlog

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif" // image headers of tool results (imageBytes)
	_ "image/jpeg"
	_ "image/png"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"watchtower/internal/agentlogdb"
)

// subcommandPrograms keep their first argument in the target ("git commit")
// so #298 can find commits and PRs; nothing past it is ever stored.
var subcommandPrograms = map[string]bool{"git": true, "gh": true, "go": true, "make": true, "npm": true, "swift": true}

var fileTools = map[string]bool{"Read": true, "Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

func (p *claudeParser) toolUses(rec claudeRecord, off int64) {
	var blocks []struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_use" || b.ID == "" {
			continue
		}
		if _, seen := p.toolIdx[b.ID]; seen {
			continue
		}
		p.toolIdx[b.ID] = p.add(rec, off, agentlogdb.AgentLogEvent{Key: "tool:" + b.ID, Kind: "tool", Name: b.Name,
			Target: ToolTarget(b.Name, b.Input, p.o.Folder), Outcome: "pending", Skill: rec.AttributionSkill,
			Background: isAgentTool(b.Name) && runInBackground(b.Input)})
		switch {
		case b.Name == "Skill":
			var in struct {
				Skill string `json:"skill"`
			}
			if json.Unmarshal(b.Input, &in) == nil && in.Skill != "" {
				p.add(rec, off, agentlogdb.AgentLogEvent{Key: "skill:" + b.ID, Kind: "skill", Name: in.Skill, Trigger: "proactive"})
			}
		case b.Name == "Read":
			var in struct {
				FilePath string `json:"file_path"`
			}
			if json.Unmarshal(b.Input, &in) == nil && filepath.Base(in.FilePath) == "SKILL.md" {
				p.add(rec, off, agentlogdb.AgentLogEvent{Key: "skill:" + b.ID, Kind: "skill",
					Name: filepath.Base(filepath.Dir(in.FilePath)), Trigger: "read"})
			}
		}
	}
}

var commandNameRe = regexp.MustCompile(`<command-name>/?([^<\s]+)</command-name>`)

func (p *claudeParser) slashSkill(rec claudeRecord, off int64, text string) {
	m := commandNameRe.FindStringSubmatch(text)
	if m == nil || !p.knowsSkill(m[1]) {
		return
	}
	p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("skill", rec.UUID, off) + ":0", Kind: "skill", Name: m[1], Trigger: "slash"})
}

func (p *claudeParser) toolResults(rec claudeRecord) {
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	var tur struct {
		Interrupted         bool   `json:"interrupted"`
		PersistedOutputSize *int64 `json:"persistedOutputSize"`
		IsAsync             bool   `json:"isAsync"`
		Status              string `json:"status"`
		AgentID             string `json:"agentId"`
		StructuredPatch     []struct {
			Lines []string `json:"lines"`
		} `json:"structuredPatch"`
	}
	_ = json.Unmarshal(rec.ToolUseResult, &tur) // a string toolUseResult is fine: zero value
	for _, b := range blocks {
		if b.Type != "tool_result" || b.ToolUseID == "" {
			continue
		}
		text := ResultText(b.Content)
		size := ResultSize(b.Content)
		if tur.PersistedOutputSize != nil { // the output spilled to disk; the content is a preview
			size = tur.PersistedOutputSize
		}
		r := agentlogdb.AgentToolResult{ToolUseID: b.ToolUseID, TS: rec.Timestamp, Outcome: "ok",
			SpawnedAgentID: tur.AgentID, Background: tur.IsAsync || tur.Status == "async_launched", ResultBytes: size}
		switch {
		case tur.Interrupted || strings.HasPrefix(text, "[Request interrupted by user"):
			r.Outcome = "interrupted"
		case rec.ToolDenialKind != "" || rejected(rec.PermissionDecision) || strings.Contains(text, "doesn't want to proceed with this tool use"):
			r.Outcome, r.ErrorClass = "denied", denialClass(rec.ToolDenialKind)
		case b.IsError:
			r.Outcome, r.ErrorClass = "error", errorClass(text)
		}
		for _, h := range tur.StructuredPatch {
			for _, l := range h.Lines {
				switch {
				case strings.HasPrefix(l, "+"):
					r.LinesAdded++
				case strings.HasPrefix(l, "-"):
					r.LinesRemoved++
				}
			}
		}
		p.res.ToolResults = append(p.res.ToolResults, r)
	}
}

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

// ResultSize is the byte length of a tool_result content: a string, or the
// sum of its text blocks and of its images' byte equivalents (imageBytes);
// nil (not measured) when no block was measured (an image whose header does
// not decode, a tool reference).
func ResultSize(raw json.RawMessage) *int64 {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		n := int64(len(s))
		return &n
	}
	var blocks []struct {
		Type   string  `json:"type"`
		Text   *string `json:"text"`
		Source *struct {
			Data string `json:"data"`
		} `json:"source"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var n int64
	measured := false
	for _, b := range blocks {
		switch {
		case b.Type == "text" && b.Text != nil:
			n, measured = n+int64(len(*b.Text)), true
		case b.Type == "image" && b.Source != nil:
			if m, ok := imageBytes(b.Source.Data); ok {
				n, measured = n+m, true
			}
		}
	}
	if !measured {
		return nil
	}
	return &n
}

// How an image block is counted (Anthropic's vision docs): the long edge is
// scaled down to imageMaxEdge, the image costs width*height/750 tokens, at
// most imageMaxTokens; imageBytesPerToken turns that into the bytes the
// report converts back at the lane's own ratio.
const (
	imageMaxEdge        = 1568
	imagePixelsPerToken = 750
	imageMaxTokens      = 1600
	imageBytesPerToken  = 2.6
	imageHeaderBytes    = 64 << 10 // base64 characters decoded to read the header: a multiple of 4
)

// imageBytes is the byte equivalent of a base64 image (PNG, JPEG or GIF),
// read from its header only; false when the header does not decode.
func imageBytes(data string) (int64, bool) {
	head, err := base64.StdEncoding.DecodeString(data[:min(len(data), imageHeaderBytes)&^3])
	if err != nil {
		return 0, false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(head))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, false
	}
	w, h := float64(cfg.Width), float64(cfg.Height)
	if long := max(w, h); long > imageMaxEdge {
		w, h = math.Round(w*imageMaxEdge/long), math.Round(h*imageMaxEdge/long)
	}
	tokens := min(math.Floor(w*h/imagePixelsPerToken), imageMaxTokens)
	return int64(math.Round(tokens * imageBytesPerToken)), true
}

// ErrorClass is errorClass for a harness module's own importer.
func ErrorClass(text string) string { return errorClass(text) }

// errorClass classifies a failed tool result's text. A Bash failure
// ("Exit code N" followed by the command's output) is exit_code first, so
// words inside that output never pick a tool-level class; for every other
// text the specific classes are checked before the generic exit_code /
// not_found / timeout ones.
func errorClass(text string) string {
	t := strings.ToLower(text)
	if strings.HasPrefix(strings.TrimSpace(t), "exit code") {
		return ClassExitCode
	}
	has := func(subs ...string) bool {
		for _, s := range subs {
			if !strings.Contains(t, s) {
				return false
			}
		}
		return true
	}
	switch {
	case has("is isolated"):
		return ClassIsolation
	case has("inputvalidationerror"):
		return ClassInputInvalid
	case has("no such tool"):
		return ClassNoSuchTool
	case has("agent type", "not found"):
		return ClassUnknownAgent
	case has("exceeds maximum allowed"), has("file content (", "exceeds"), has("too large"):
		return ClassTooLarge
	case has("string to replace not found"):
		return ClassEditNoMatch
	case has("matches of the string to replace"):
		return ClassEditMultiMatch
	case has("modified since read"):
		return ClassStaleRead
	case has("sleep", "blocked"):
		return ClassSleepBlocked
	case has("concurrent", "limit"):
		return ClassAgentLimit
	case has("exit code"):
		return ClassExitCode
	case has("does not exist"), has("no such file"), has("not found"):
		return ClassNotFound
	case has("timed out"), has("timeout"):
		return ClassTimeout
	default:
		return ClassOther
	}
}

// denialKinds are the toolDenialKind values Claude Code writes; any other
// value is stored as "other", never as given.
var denialKinds = map[string]bool{"automode-blocked": true, "automode-unavailable": true, "permission-rule": true, "user-rejected": true}

// denialClass is the error_class of a denied tool call: its denial kind, or
// user-rejected when the record has none (a reject decision or the reject text).
func denialClass(kind string) string {
	switch {
	case kind == "":
		return "user-rejected"
	case denialKinds[kind]:
		return kind
	}
	return ClassOther
}

func isAgentTool(name string) bool { return name == "Agent" || name == "Task" }

func runInBackground(input json.RawMessage) bool {
	var in struct {
		Background bool `json:"run_in_background"`
	}
	return json.Unmarshal(input, &in) == nil && in.Background
}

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
	if isAgentTool(name) {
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

// rejected reports an owner "reject" permission decision (an object on real
// records; anything else is treated as no decision).
func rejected(raw json.RawMessage) bool {
	var d struct {
		Decision string `json:"decision"`
	}
	return json.Unmarshal(raw, &d) == nil && d.Decision == "reject"
}
