package opencode

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/sessionfeed"
)

// markerPrefix starts a subagent marker's id; the child session's id follows.
const markerPrefix = "opencode:"

// feedID is an id a line may name: it becomes an entry id and, for a child
// session, a word of the export's argv.
var feedID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// stepStarted names an answer before anything of it.
const stepStarted = "session.step.started"

// inboxEnqueued is a message put into the conversation: the owner's prompt, a
// text sent through the API or OpenCode's own.
const inboxEnqueued = "session.inbox.enqueued"

// subagentTool starts a child session.
const subagentTool = "subagent"

const (
	maxSeq          = 1 << 53 // past it a number is no count of events
	maxUnknownKinds = 64
	maxResultRunes  = 600
)

// eventVersions are the events the reader maps and the newest
// durable.version it can read; plainEvents carry nothing the chat shows.
var (
	eventVersions = map[string]int{
		inboxEnqueued: 1, "session.text.ended": 1, "session.tool.input.started": 1, "session.tool.called": 1,
		"session.tool.success": 2, "session.tool.failed": 2,
		"session.execution.started": 1, "session.execution.succeeded": 1, "session.execution.failed": 1, "session.execution.interrupted": 1,
	}
	plainEvents = []string{
		"session.created", "session.inbox.delivered", "session.step.started", "session.step.first-token", "session.step.streamed",
		"session.step.ended", "session.step.failed", "session.reasoning.started", "session.reasoning.ended", "session.text.started",
		"session.tool.input.ended", "session.usage.updated",
	}
)

// logLine is one line of events.jsonl: a durable event, or the plugin's
// marker that the log is full.
type logLine struct {
	Truncated bool   `json:"truncated"`
	Type      string `json:"type"`
	Created   int64  `json:"created"`
	Durable   *struct {
		AggregateID string `json:"aggregateID"`
		Seq         *int64 `json:"seq"`
		Version     int    `json:"version"`
	} `json:"durable"`
	Data json.RawMessage `json:"data"`
}

// of is the line's seq when it is an event of conv.
func (l logLine) of(conv string) (int64, bool) {
	if l.Durable == nil || l.Durable.AggregateID != conv || l.Durable.Seq == nil || *l.Durable.Seq < 0 || *l.Durable.Seq > maxSeq {
		return 0, false
	}
	return *l.Durable.Seq, true
}

// at is a millisecond time a JSON reader of the entry can take, else zero.
func at(ms int64) time.Time {
	const year9999 = 253_402_300_799_999
	if ms <= 0 || ms > year9999 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// message is a user or synthetic message of either source. A key's presence
// matters: a prompt typed in the TUI has files and agents, one sent through
// the API (the plugin's re-prompt, a parent's brief) has neither.
type message struct {
	Text        string          `json:"text"`
	Description string          `json:"description"`
	Files       json.RawMessage `json:"files"`
	Agents      json.RawMessage `json:"agents"`
	Metadata    struct {
		Source  string `json:"source"`
		ChildID string `json:"childID"`
		Agent   string `json:"agent"`
		State   string `json:"state"`
	} `json:"metadata"`
}

const resultOpen = "<background-result "

var (
	resultRe     = regexp.MustCompile(`(?s)^<background-result ([^>]*)>(.*?)(?:</background-result>\s*)?$`)
	resultAttrRe = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// call is a tool call seen so far.
type call struct {
	name  string
	input json.RawMessage
	at    time.Time
}

// subInput is the subagent tool's input.
type subInput struct {
	Agent       string `json:"agent"`
	Description string `json:"description"`
}

// mapper turns events and export messages into entries, joined by id. The
// tools themselves are no entries (FEED-02): only a subagent's marker is.
type mapper struct {
	conv    string
	child   bool // a subagent's own chat: its first prompt is the brief
	entries []sessionfeed.Entry
	idx     map[string]int
	calls   map[string]call
	unknown map[string]int
	skipped int
	// passed is where the log's lines start that it could not read, or that
	// may be a prompt in an unknown form (sessionfeed.Result.Passed).
	passed []int64
	// total and bad count an export's messages: those whose fields the mapper
	// needs are missing or of another shape are bad.
	total, bad int
	// lost are the entry or message ids each bad one of them stands for, open
	// is its last answer when that is still being written.
	lost [][]string
	open string
	// flux are the entries of open that may still change: its very last text
	// and the subagents that run.
	flux map[string]struct{}
	// said are the answers the log named, true once it had a text of one.
	said map[string]bool
	// done are the answers that ended (answerKey), last is the latest one the
	// log named.
	done map[int64]bool
	last string
	// touched are the entries put since it was last emptied; nil keeps none.
	touched map[string]struct{}
	// known is how many entries it had when the last export ended.
	known int
	// earlier maps the part of the log before a cursor, asked once and only
	// for a call or a marker the lines after it do not carry.
	earlier func() *mapper
	before  *mapper
	// onMarker sees every marker put; nil in a feed read.
	onMarker func(sessionfeed.SubagentRef)
}

func newMapper(conv string) *mapper {
	return &mapper{conv: conv, idx: map[string]int{}, calls: map[string]call{}, unknown: map[string]int{}, said: map[string]bool{}, done: map[int64]bool{}}
}

func (m *mapper) put(e sessionfeed.Entry) {
	e.Conversation = m.conv
	if m.touched != nil {
		m.touched[e.ID] = struct{}{}
	}
	if m.onMarker != nil && e.Subagent != nil {
		m.onMarker(*e.Subagent)
	}
	if i, ok := m.idx[e.ID]; ok {
		if !m.entries[i].At.IsZero() {
			e.At = m.entries[i].At
		}
		m.entries[i] = e
		return
	}
	m.idx[e.ID] = len(m.entries)
	m.entries = append(m.entries, e)
}

func (m *mapper) unknownKind(kind string) {
	if len(kind) > 80 {
		kind = "<long>"
	}
	if _, ok := m.unknown[kind]; !ok && len(m.unknown) >= maxUnknownKinds {
		kind = "<other>"
	}
	m.unknown[kind]++
}

const formatSuffix = ":feed-format"

// format says once that this OpenCode writes something newer than the reader.
func (m *mapper) format(when time.Time) {
	e := formatEntry()
	e.ID, e.Kind, e.At = m.conv+formatSuffix, sessionfeed.KindEvent, when
	m.put(e)
}

func formatEntry() sessionfeed.Entry {
	return sessionfeed.Entry{Title: "This OpenCode writes a chat format Watchtower does not know",
		Text: "Part of this chat is not shown here; the terminal has all of it. A newer Watchtower may read it."}
}

func (m *mapper) past() *mapper {
	if m.before == nil {
		m.before = newMapper(m.conv)
		if m.earlier != nil {
			m.before = m.earlier()
		}
	}
	return m.before
}

func (m *mapper) call(id string) call {
	if c, ok := m.calls[id]; ok && c.name != "" && c.input != nil {
		return c
	}
	c, old := m.calls[id], call{}
	if m.earlier != nil {
		old = m.past().calls[id]
	}
	if c.name == "" {
		c.name = old.name
	}
	if c.input == nil {
		c.input = old.input
	}
	if c.at.IsZero() {
		c.at = old.at
	}
	return c
}

// marker is child's marker as last put, here or before the cursor.
func (m *mapper) marker(child string) (sessionfeed.Entry, bool) {
	if i, ok := m.idx[markerPrefix+child]; ok {
		return m.entries[i], true
	}
	if m.earlier == nil {
		return sessionfeed.Entry{}, false
	}
	return m.past().marker(child)
}

// event maps one event of the conversation; false is one it could not read.
func (m *mapper) event(l logLine) bool {
	newest, known := eventVersions[l.Type]
	switch l.Type {
	case stepStarted, "session.step.ended", "session.step.failed":
		var d struct {
			Message string `json:"assistantMessageID"`
		}
		switch {
		case json.Unmarshal(l.Data, &d) != nil || !feedID.MatchString(d.Message):
		case l.Type != stepStarted:
			m.done[answerKey(d.Message)] = true
		default:
			m.last = d.Message
			if !m.said[d.Message] {
				m.said[d.Message] = false // named, without a text yet
			}
		}
	case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		if m.last != "" { // the turn's end is its last answer's too
			m.done[answerKey(m.last)] = true
		}
	}
	if !known {
		if !slices.Contains(plainEvents, l.Type) {
			m.unknownKind(l.Type)
		}
		return true
	}
	when := at(l.Created)
	if l.Durable.Version > newest {
		m.format(when)
		return false
	}
	ok := true
	switch l.Type {
	case inboxEnqueued:
		var d struct {
			InboxID string `json:"inboxID"`
			Item    struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			} `json:"item"`
		}
		var msg message
		if ok = json.Unmarshal(l.Data, &d) == nil && json.Unmarshal(d.Item.Payload, &msg) == nil && feedID.MatchString(d.InboxID); ok {
			m.message(d.InboxID, d.Item.Type, msg, when)
			if d.Item.Type != "user" && d.Item.Type != "synthetic" {
				return false
			}
		}
	case "session.text.ended":
		var d struct {
			Message string `json:"assistantMessageID"`
			Ordinal int    `json:"ordinal"`
			Text    string `json:"text"`
		}
		if ok = json.Unmarshal(l.Data, &d) == nil && feedID.MatchString(d.Message) && d.Ordinal >= 0; ok {
			m.text(d.Message, d.Ordinal, d.Text, when)
			m.said[d.Message] = true
		}
	case "session.tool.input.started", "session.tool.called", "session.tool.success", "session.tool.failed":
		ok = m.tool(l.Type, l.Data, when)
	}
	if !ok {
		m.skipped++
	}
	return ok
}

// OwnerPart implements sessionfeed.OwnerRecords for a line of the log.
func (module) OwnerPart(c sessionfeed.Conversation, rec sessionfeed.Part) (sessionfeed.Part, bool) {
	item := rec.Get("data", "item")
	if rec.Get("type").Not(inboxEnqueued) || rec.Get("durable", "aggregateID").Not(c.AgentSessionID) || item.Get("type").Is("synthetic") {
		return sessionfeed.Part{}, false
	}
	return item.Get("payload", "text"), true
}

// toolEvent is the data of every session.tool.* event.
type toolEvent struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Metadata toolMetadata    `json:"metadata"`
}

type toolMetadata struct {
	SessionID string `json:"sessionID"`
	Status    string `json:"status"`
}

func (m *mapper) tool(kind string, data json.RawMessage, when time.Time) bool {
	var d toolEvent
	if json.Unmarshal(data, &d) != nil || d.ID == "" {
		return false
	}
	switch kind {
	case "session.tool.input.started":
		m.calls[d.ID] = call{name: d.Name, at: when}
	case "session.tool.called":
		c := m.calls[d.ID]
		if d.Name != "" {
			c.name = d.Name
		}
		c.at = when
		// Only a subagent's input is needed again.
		if c.name == "" || c.name == subagentTool {
			c.input = d.Input
		}
		m.calls[d.ID] = c
	case "session.tool.success":
		if d.Metadata.SessionID != "" {
			m.subagent(m.call(d.ID), d.Metadata, when)
		}
		delete(m.calls, d.ID)
	case "session.tool.failed":
		delete(m.calls, d.ID)
	}
	return true
}

// subagent puts the marker of the child session a finished subagent call
// names. A call whose own line is out of reach still names its child.
func (m *mapper) subagent(c call, meta toolMetadata, when time.Time) {
	if (c.name != "" && c.name != subagentTool) || !feedID.MatchString(meta.SessionID) {
		return
	}
	var in subInput
	_ = json.Unmarshal(c.input, &in) // an unread input leaves the marker without a description
	if c.at.IsZero() {
		c.at = when
	}
	m.put(markerEntry(sessionfeed.SubagentRef{AgentID: meta.SessionID, Type: in.Agent,
		Description: sessionfeed.ClipSummary(in.Description), Status: runStatus(meta.Status), StartedAt: c.at}))
}

func markerEntry(ref sessionfeed.SubagentRef) sessionfeed.Entry {
	ref.ToolUseID = markerPrefix + ref.AgentID
	return sessionfeed.Entry{ID: ref.ToolUseID, Kind: sessionfeed.KindSubagent, At: ref.StartedAt, Subagent: &ref}
}

func runStatus(s string) string {
	if s == "running" {
		return sessionfeed.StatusRunning
	}
	return sessionfeed.StatusFinished
}

func textID(id string, ordinal int) string { return id + ":" + strconv.Itoa(ordinal) }

func (m *mapper) text(id string, ordinal int, text string, when time.Time) {
	if text = strings.TrimSpace(text); text != "" {
		m.put(sessionfeed.Entry{ID: textID(id, ordinal), Kind: sessionfeed.KindAgent, At: when, Text: text})
	}
}

// message maps a user or synthetic message.
func (m *mapper) message(id, kind string, msg message, when time.Time) {
	typed := msg.Files != nil || msg.Agents != nil
	switch {
	case kind == "synthetic" || (!typed && strings.HasPrefix(msg.Text, resultOpen)):
		m.synthetic(id, msg, when)
		return
	case kind != "user":
		m.unknownKind("inbox:" + kind)
		return
	}
	e, ok := sessionfeed.ClassifyUserText(id, msg.Text)
	if !ok {
		return
	}
	e.At = when
	if !typed && e.Kind == sessionfeed.KindOwner {
		e.Kind = sessionfeed.KindWatchtower // no one typed it (SDEC-01: never the owner's words)
		if m.child && len(m.entries) == 0 {
			e.Kind = sessionfeed.KindBrief
		}
	}
	m.put(e)
}

// synthetic is OpenCode's own message: a background subagent's result, or a
// notice shown as a system line.
func (m *mapper) synthetic(id string, msg message, when time.Time) {
	body, attrs := msg.result()
	child, _, state, ok := msg.subagentResult()
	if !ok {
		if body != "" {
			m.put(sessionfeed.Entry{ID: id, Kind: sessionfeed.KindEvent, At: when, Text: body,
				Title: first(sessionfeed.ClipSummary(msg.Description), "Notice from OpenCode")})
		}
		return
	}
	ref := sessionfeed.SubagentRef{AgentID: child, StartedAt: when}
	if old, ok := m.marker(child); ok {
		ref = *old.Subagent
	}
	ref.Type = first(ref.Type, msg.Metadata.Agent)
	ref.Description = first(ref.Description, sessionfeed.ClipSummary(first(attrs["description"], msg.Description)))
	ref.Status = runStatus(state)
	m.put(markerEntry(ref))

	title := "Agent finished"
	if ref.Description != "" {
		title = `Agent "` + ref.Description + `" finished`
	}
	if state != "completed" {
		title = strings.TrimSuffix(title, "finished") + sessionfeed.ClipSummary(state)
	}
	m.put(sessionfeed.Entry{ID: id, Kind: sessionfeed.KindEvent, EventType: sessionfeed.EventTask, At: when, Title: title, Text: body,
		Task: &sessionfeed.TaskRef{TaskID: child, ToolUseID: markerPrefix + child, Status: sessionfeed.ClipSummary(state), Summary: title,
			Result: firstPart(body), Kind: "agent"}})
}

// result is a synthetic message's text without its background-result tag, and
// the tag's attributes.
func (msg message) result() (body string, attrs map[string]string) {
	body, attrs = msg.Text, map[string]string{}
	if parts := resultRe.FindStringSubmatch(msg.Text); parts != nil {
		body = parts[2]
		for _, a := range resultAttrRe.FindAllStringSubmatch(parts[1], -1) {
			attrs[a[1]] = a[2]
		}
	}
	return strings.TrimSpace(body), attrs
}

// subagentResult is the child session a synthetic message brings news of; ok
// is false for any other message.
func (msg message) subagentResult() (child, agent, state string, ok bool) {
	_, attrs := msg.result()
	child = first(msg.Metadata.ChildID, attrs["sessionID"])
	ok = feedID.MatchString(child) && (msg.Metadata.Source == "subagent" || attrs["kind"] == "subagent")
	return child, msg.Metadata.Agent, first(msg.Metadata.State, attrs["state"], "completed"), ok
}

// firstPart is s's first paragraph, cut to a task result's length.
func firstPart(s string) string {
	s, _, _ = strings.Cut(s, "\n\n")
	if utf8.RuneCountInString(s) > maxResultRunes {
		s = string([]rune(s)[:maxResultRunes]) + "…"
	}
	return strings.TrimSpace(s)
}

func first(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// exportMessage is one message of `session export`.
type exportMessage struct {
	message
	Text *string `json:"text"` // over message's: a missing text is another format
	ID   string  `json:"id"`
	Type string  `json:"type"`
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Content *[]json.RawMessage `json:"content"`
}

// exportItem is one content item of an assistant message.
type exportItem struct {
	Type  string  `json:"type"`
	Text  *string `json:"text"`
	Name  string  `json:"name"`
	State struct {
		Input    json.RawMessage `json:"input"`
		Metadata toolMetadata    `json:"metadata"`
	} `json:"state"`
	Time struct {
		Created int64 `json:"created"`
	} `json:"time"`
}

// take maps one raw message of the export; of one that cannot be read, what
// names it.
func (m *mapper) take(raw json.RawMessage) {
	var msg exportMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		var id string
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			_ = json.Unmarshal(fields["id"], &id) // without an id no copy of it is found
		}
		m.total++
		m.open = ""
		m.odd(id)
		return
	}
	m.exported(msg)
}

func (m *mapper) foreign() bool { return m.bad > 0 && 2*m.bad >= m.total }

// exported maps one message of the export, with the ids the log's events
// give the same text.
func (m *mapper) exported(e exportMessage) {
	if e.Type == "idle" {
		if m.open != "" { // the turn is over, however its last answer ended
			m.done[answerKey(m.open)], m.open = true, ""
		}
		return
	}
	m.total++
	when, ok := at(e.Time.Created), feedID.MatchString(e.ID)
	switch e.Type {
	case "user", "synthetic":
		if ok = ok && e.Text != nil; ok {
			e.message.Text = *e.Text
			m.message(e.ID, e.Type, e.message, when)
		}
	case "assistant":
		m.open, m.flux = "", map[string]struct{}{}
		if e.Time.Completed == 0 {
			m.open = e.ID
		} else {
			m.done[answerKey(e.ID)] = true
		}
		if ok {
			if e.Content == nil {
				ok = false
			} else if lost := m.answer(e.ID, *e.Content, when); len(lost) > 0 {
				m.odd(lost...)
				return
			}
		}
	default:
		m.unknownKind("export:" + e.Type)
		m.bad++
		return
	}
	if !ok {
		m.odd(e.ID)
	}
}

// odd counts one message of the export that has something the mapper cannot
// read: the texts of ids, or a whole message.
func (m *mapper) odd(ids ...string) {
	m.skipped++
	m.bad++
	m.lost = append(m.lost, ids)
}

// answer maps an assistant message's items and returns the ids of what it
// could not read: a text's own, else the message's.
func (m *mapper) answer(id string, items []json.RawMessage, when time.Time) (lost []string) {
	ordinal, known := 0, 0
	for i, raw := range items {
		var it exportItem
		err := json.Unmarshal(raw, &it)
		if it.Type == "text" && (err != nil || it.Text == nil) {
			lost = append(lost, textID(id, ordinal))
			ordinal++
			continue
		}
		if err != nil {
			lost = append(lost, id)
			if it.Type == "" {
				return lost // it may be a text: what follows has no sure id
			}
			continue
		}
		itemAt := at(it.Time.Created)
		if itemAt.IsZero() {
			itemAt = when
		}
		known++
		switch it.Type {
		case "text":
			m.text(id, ordinal, *it.Text, itemAt)
			if i == len(items)-1 {
				m.flux[textID(id, ordinal)] = struct{}{}
			}
			ordinal++
		case "tool":
			if it.Name == subagentTool && it.State.Metadata.SessionID != "" {
				m.subagent(call{name: it.Name, input: it.State.Input, at: itemAt}, it.State.Metadata, itemAt)
				if runStatus(it.State.Metadata.Status) == sessionfeed.StatusRunning {
					m.flux[markerPrefix+it.State.Metadata.SessionID] = struct{}{}
				}
			}
		case "reasoning":
		default:
			known--
			m.unknownKind("export:" + it.Type)
		}
	}
	if len(lost) == 0 && known == 0 && len(items) > 0 {
		lost = append(lost, id)
	}
	return lost
}
