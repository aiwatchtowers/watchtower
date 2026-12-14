package claude

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
)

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
			Target: agentlog.ToolTarget(b.Name, b.Input, p.o.Folder), Outcome: "pending", Skill: rec.AttributionSkill,
			Background: agentlog.IsAgentTool(b.Name) && runInBackground(b.Input)})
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
	p.add(rec, off, agentlogdb.AgentLogEvent{Key: p.recKey("skill", rec, off) + ":0", Kind: "skill", Name: m[1], Trigger: "slash"})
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
		text := agentlog.ResultText(b.Content)
		size := agentlog.ResultSize(b.Content)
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

// errorClass classifies a failed tool result's text. A Bash failure
// ("Exit code N" followed by the command's output) is exit_code first, so
// words inside that output never pick a tool-level class; for every other
// text the specific classes are checked before the generic exit_code /
// not_found / timeout ones.
func errorClass(text string) string {
	t := strings.ToLower(text)
	if strings.HasPrefix(strings.TrimSpace(t), "exit code") {
		return agentlog.ClassExitCode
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
		return agentlog.ClassIsolation
	case has("inputvalidationerror"):
		return agentlog.ClassInputInvalid
	case has("no such tool"):
		return agentlog.ClassNoSuchTool
	case has("agent type", "not found"):
		return agentlog.ClassUnknownAgent
	case has("exceeds maximum allowed"), has("file content (", "exceeds"), has("too large"):
		return agentlog.ClassTooLarge
	case has("string to replace not found"):
		return agentlog.ClassEditNoMatch
	case has("matches of the string to replace"):
		return agentlog.ClassEditMultiMatch
	case has("modified since read"):
		return agentlog.ClassStaleRead
	case has("sleep", "blocked"):
		return agentlog.ClassSleepBlocked
	case has("concurrent", "limit"):
		return agentlog.ClassAgentLimit
	case has("exit code"):
		return agentlog.ClassExitCode
	case has("does not exist"), has("no such file"), has("not found"):
		return agentlog.ClassNotFound
	case has("timed out"), has("timeout"):
		return agentlog.ClassTimeout
	default:
		return agentlog.ClassOther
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
	return agentlog.ClassOther
}

func runInBackground(input json.RawMessage) bool {
	var in struct {
		Background bool `json:"run_in_background"`
	}
	return json.Unmarshal(input, &in) == nil && in.Background
}

// rejected reports an owner "reject" permission decision (an object on real
// records; anything else is treated as no decision).
func rejected(raw json.RawMessage) bool {
	var d struct {
		Decision string `json:"decision"`
	}
	return json.Unmarshal(raw, &d) == nil && d.Decision == "reject"
}
