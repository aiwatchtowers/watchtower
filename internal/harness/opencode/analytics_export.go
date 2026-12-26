package opencode

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/agentlog"
)

// exportDoc is what the analytics importer keeps of one export: ids, times,
// counts and names. A text, a tool's input or output and an error's message
// are dropped as each message is read (AGENTLOG-01); a file's path stays until
// it is made relative.
type exportDoc struct {
	id, parent, agent, dir string
	updated                time.Time
	messages               []docMessage
	unknown                map[string]int
	total, bad             int
}

const kindAssistant = "assistant"

// docMessage is one message of the export.
type docMessage struct {
	id, kind          string
	created, answered time.Time
	done              bool   // an answer: it ended
	trigger           string // the owner_turn it is, "" for none
	outcome           string // an idle: how the turn ended
	model             string
	cost              *float64
	tokens            *docTokens
	tools             []docTool
	refs              []childRef
}

type docTokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// docTool is one tool call; outcome is "" while it runs.
type docTool struct {
	id, name, target, path string
	outcome, errorClass    string
	at, ended              time.Time
	size                   *int64
	child                  string
}

// childRef is a sub-agent as a message names it.
type childRef struct {
	id, agent string
	at        time.Time
	finished  bool // the conversation has its result
}

// setInfo is errFormat when the export does not say where the conversation
// ran: that is no "another folder's", which would settle it for good.
func (d *exportDoc) setInfo(info exportInfo) error {
	d.id, d.parent = info.ID, info.ParentID
	var loc struct {
		Directory string `json:"directory"`
	}
	var times struct {
		Updated int64 `json:"updated"`
	}
	// One of another shape stays empty: no folder is refused here, no time
	// by child, and an empty name says nothing.
	_ = json.Unmarshal(info.Agent, &d.agent)
	_ = json.Unmarshal(info.Location, &loc)
	_ = json.Unmarshal(info.Time, &times)
	d.dir, d.updated = loc.Directory, at(times.Updated)
	if !filepath.IsAbs(d.dir) {
		return errFormat
	}
	return nil
}

// after is where the messages after the one last read begin. When the
// conversation no longer has it (the owner undid it) all are read again, and
// last starts empty.
func (d *exportDoc) after(read string) (from int, last string) {
	for i, m := range d.messages {
		if read != "" && m.id == read {
			return i + 1, read
		}
	}
	return 0, ""
}

// slice is the end of the messages at from and later that make at most
// maxRows rows (0: no bound), at least one of them.
func (d *exportDoc) slice(from, maxRows int, root bool) int {
	rows := 0
	for i := from; i < len(d.messages); i++ {
		rows += d.messages[i].rows(root)
		if maxRows > 0 && rows > maxRows && i > from {
			return i
		}
	}
	return len(d.messages)
}

// rows is how many events and tool results the message becomes; a sub-agent
// has no owner turns.
func (m docMessage) rows(root bool) int {
	n := 0
	if m.trigger != "" && root {
		n++
	}
	if m.isCall() {
		n++
	}
	for _, t := range m.tools {
		if n++; t.outcome != "" {
			n++
		}
	}
	return n
}

// isCall says the message is an answer of the model with a price or tokens.
func (m docMessage) isCall() bool {
	return m.kind == kindAssistant && (m.done || m.cost != nil) && (m.tokens != nil || m.cost != nil)
}

// children are the sub-agents named in the messages at from and later.
func (d *exportDoc) children(from int) []childRef { return childrenOf(d.messages[from:]) }

// childrenOf are the sub-agents named in messages, each as its latest mention
// says.
func childrenOf(messages []docMessage) []childRef {
	var out []childRef
	at := map[string]int{}
	for _, m := range messages {
		for _, r := range m.refs {
			i, ok := at[r.id]
			if !ok {
				at[r.id] = len(out)
				out = append(out, r)
				continue
			}
			r.agent = first(out[i].agent, r.agent)
			out[i] = r
		}
	}
	return out
}

// idleSince says the conversation's last word is that it is idle, and that it
// said so after at.
func (d *exportDoc) idleSince(at time.Time) bool {
	if len(d.messages) == 0 {
		return false
	}
	m := d.messages[len(d.messages)-1]
	return m.kind == "idle" && !m.created.Before(at)
}

// outcome is whether a sub-agent did its work; nil while it works, and when
// its idle does not say.
func (d *exportDoc) outcome(ended func() bool) *bool {
	ok := false
	if n := len(d.messages); n > 0 && d.messages[n-1].kind == "idle" {
		if d.messages[n-1].outcome == "" {
			return nil
		}
		ok = d.messages[n-1].outcome == "succeeded"
	} else if !ended() {
		return nil
	}
	return &ok
}

func (m docMessage) unfinished() bool {
	if m.kind == kindAssistant && !m.done {
		return true
	}
	for _, t := range m.tools {
		if t.outcome == "" {
			return true
		}
	}
	return false
}

func (m docMessage) names(children map[string]bool) bool {
	for _, r := range m.refs {
		if children[r.id] {
			return true
		}
	}
	return false
}

func (d *exportDoc) foreign() bool { return d.bad > 0 && 2*d.bad >= d.total }

// skip counts a message that is not read.
func (d *exportDoc) skip(kind string) {
	d.bad++
	if _, ok := d.unknown[kind]; !ok && len(d.unknown) >= maxUnknownKinds {
		kind = "other"
	}
	d.unknown[kind]++
}

// analyticsMessage is an export message as the importer reads it.
type analyticsMessage struct {
	message
	ID      string `json:"id"`
	Type    string `json:"type"`
	Outcome string `json:"outcome"`
	Time    struct {
		Created   int64 `json:"created"`
		Streamed  int64 `json:"streamed"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Model struct {
		ID         string `json:"id"`
		ProviderID string `json:"providerID"`
	} `json:"model"`
	Cost    *float64          `json:"cost"`
	Tokens  *docTokens        `json:"tokens"`
	Content []json.RawMessage `json:"content"`
}

func (d *exportDoc) take(raw json.RawMessage) {
	var e analyticsMessage
	err := json.Unmarshal(raw, &e)
	if e.Type != "idle" {
		d.total++
	}
	m := docMessage{id: e.ID, kind: e.Type, created: at(e.Time.Created)}
	if err != nil || !feedID.MatchString(e.ID) || m.created.IsZero() {
		d.skip("unreadable")
		return
	}
	switch e.Type {
	case "idle":
		if m.outcome = e.Outcome; e.Outcome == "interrupted" { // the event's name; no capture has the export's
			m.trigger = "interrupt"
		}
	case "user", "synthetic":
		d.said(&m, e.message)
	case kindAssistant:
		d.answer(&m, e)
	default:
		d.skip(e.Type)
		return
	}
	d.messages = append(d.messages, m)
}

// briefPrefix opens the line Watchtower itself types into a session.
const briefPrefix = "Watchtower workbench #"

// said is a user or synthetic message: who made it, never what it says.
func (d *exportDoc) said(m *docMessage, msg message) {
	typed := msg.Files != nil || msg.Agents != nil
	switch {
	case m.kind == "synthetic" || (!typed && strings.HasPrefix(msg.Text, resultOpen)):
		m.trigger = "notification"
		if child, agent, state, ok := msg.subagentResult(); ok {
			_, attrs := msg.result()
			said := first(msg.Metadata.State, attrs["state"]) != "" // the feed takes a missing state for completed
			m.refs = []childRef{{id: child, agent: agent, at: m.created, finished: said && state != "running"}}
		}
	case !typed || strings.HasPrefix(strings.TrimSpace(msg.Text), briefPrefix):
		m.trigger = "hook"
	default:
		m.trigger = agentlog.TurnTrigger(msg.Text)
	}
}

// modelRe is the shape of a model's name; one of another shape is not kept.
var modelRe = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,200}$`)

func (d *exportDoc) answer(m *docMessage, e analyticsMessage) {
	m.done, m.cost, m.tokens = e.Time.Completed > 0, e.Cost, e.Tokens
	// A cost or a count below zero is no answer's usage. Kept, it would lower
	// the total and make a part of the split negative, so it reads as missing.
	if m.cost != nil && *m.cost < 0 {
		m.cost = nil
	}
	if t := m.tokens; t != nil && min(t.Input, t.Output, t.Reasoning, t.Cache.Read, t.Cache.Write) < 0 {
		m.tokens = nil
	}
	for _, ms := range []int64{e.Time.Streamed, e.Time.Completed, e.Time.Created} {
		if m.answered = at(ms); !m.answered.IsZero() {
			break
		}
	}
	m.model = e.Model.ProviderID + "/" + e.Model.ID
	if !strings.Contains(e.Model.ID, "/") {
		m.model = strings.TrimPrefix(m.model, "/")
	} // else the id's own first part would read as the missing provider
	if !modelRe.MatchString(m.model) {
		m.model = "unknown"
	}
	for _, raw := range e.Content {
		var it analyticsItem
		if json.Unmarshal(raw, &it) != nil {
			d.unknown["unreadable-item"]++
			continue
		}
		if it.Type != "tool" {
			continue
		}
		if !callID.MatchString(it.ID) {
			d.unknown["unreadable-item"]++
			continue
		}
		t := it.tool(m.created)
		if t.child != "" {
			var in subInput
			_ = json.Unmarshal(it.State.Input, &in) // an unread input leaves the sub-agent unnamed
			m.refs = append(m.refs, childRef{id: t.child, agent: in.Agent, at: t.at, finished: t.outcome == "error"})
		}
		m.tools = append(m.tools, t)
	}
}

// callID is a tool call's id: the vendor's own, so of a looser shape.
var callID = regexp.MustCompile(`^[A-Za-z0-9_.:|-]{1,200}$`)

// analyticsItem is a content item of an answer.
type analyticsItem struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	State struct {
		Status   string          `json:"status"`
		Input    json.RawMessage `json:"input"`
		Content  json.RawMessage `json:"content"`
		Error    json.RawMessage `json:"error"`
		Metadata json.RawMessage `json:"metadata"`
	} `json:"state"`
	Time struct {
		Created   int64 `json:"created"`
		Ran       int64 `json:"ran"`
		Completed int64 `json:"completed"`
	} `json:"time"`
}

func (it analyticsItem) tool(message time.Time) docTool {
	var meta struct {
		toolMetadata
		Exit *int `json:"exit"`
	}
	_ = json.Unmarshal(it.State.Metadata, &meta) // a tool's own shape: one of another says nothing here
	t := docTool{id: it.ID, name: toolName(it.Name)}
	t.at = orTime(at(it.Time.Ran), at(it.Time.Created), message)
	t.ended = orTime(at(it.Time.Completed), t.at)
	switch it.State.Status {
	case "completed":
		t.outcome = "ok"
	case "error", "failed":
		t.outcome, t.errorClass = "error", agentlog.ErrorClass(errorText(it.State.Error, it.State.Content))
	}
	if t.name == "Bash" && meta.Exit != nil && *meta.Exit != 0 && t.outcome != "" {
		t.outcome, t.errorClass = "error", agentlog.ClassExitCode
	}
	if t.outcome != "" {
		t.size = agentlog.ResultSize(it.State.Content)
	}
	if it.Name == subagentTool && feedID.MatchString(meta.SessionID) {
		t.child = meta.SessionID
	}
	t.target, t.path = toolTarget(t.name, it.State.Input)
	return t
}

func orTime(times ...time.Time) time.Time {
	for _, t := range times {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// errorText is a failed tool's message, only to find its class. No capture
// has one in an export; the shapes are the event's.
func errorText(failure, content json.RawMessage) string {
	var e struct {
		Message string `json:"message"`
	}
	var s string
	if json.Unmarshal(failure, &e) == nil && e.Message != "" {
		return e.Message
	}
	if json.Unmarshal(failure, &s) == nil && s != "" {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks) // unread: the class is "other"
	for _, b := range blocks {
		s += b.Text
	}
	return s
}

// toolNames are OpenCode's own tools under the names the report's rules know.
var toolNames = map[string]string{
	"shell": "Bash", "bash": "Bash", subagentTool: "Agent", "read": "Read", "edit": "Edit", "write": "Write",
	"patch": "Edit", "apply_patch": "Edit", "grep": "Grep", "glob": "Glob", "webfetch": "WebFetch", "websearch": "WebSearch",
	"todowrite": "TodoWrite", "skill": "Skill",
}

func toolName(name string) string {
	if n, ok := toolNames[name]; ok {
		return n
	}
	if n, ok := strings.CutPrefix(name, mcpName+"_"); ok {
		name = "mcp__" + mcpName + "__" + n
	}
	return first(programName(name), "other")
}

// toolTarget is what the call touched: a content-free target, or for a file
// its path, which the importer makes relative.
func toolTarget(name string, input json.RawMessage) (target, path string) {
	var in struct {
		FilePath string `json:"filePath"`
		Snake    string `json:"file_path"`
		Path     string `json:"path"`
		Agent    string `json:"agent"`
	}
	switch name {
	case "Read", "Edit", "Write":
		_ = json.Unmarshal(input, &in) // unread: a call without a target
		return "", first(in.FilePath, in.Snake, in.Path)
	case "Agent":
		_ = json.Unmarshal(input, &in)
		return first(programName(in.Agent), "general-purpose"), ""
	}
	return agentlog.ToolTarget(name, input, ""), ""
}
