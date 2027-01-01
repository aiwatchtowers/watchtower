package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/sessionfeed"
)

const (
	stepUser   = "USER_INPUT"
	stepResult = "GENERIC"
	stepSystem = "SYSTEM_MESSAGE"
	// stepCompact is a compaction: its content is the summary the model goes on
	// from, which no one said.
	stepCompact = "CHECKPOINT"

	toolSubagent = "invoke_subagent"
	toolMessage  = "send_message"

	// markerPrefix and the child's conversation id are a marker's id.
	markerPrefix = string(ID) + ":"
	// stoppedNotice begins agy's own message after its restart: no subagent runs.
	stoppedNotice = "[Notice] All your subagents and background tasks have been stopped"

	maxResultRunes  = 600
	maxUnknownTypes = 64
	maxUnknownRunes = 80
)

var (
	conversationRe = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	// afterRequestRe is what agy adds behind the owner's text.
	afterRequestRe = regexp.MustCompile(`(?s)^(\s*(<ADDITIONAL_METADATA>.*?</ADDITIONAL_METADATA>|<USER_SETTINGS_CHANGE>.*?</USER_SETTINGS_CHANGE>))*\s*$`)
	messageRe      = regexp.MustCompile(`(?s)\n<SYSTEM_MESSAGE>\n\[Message\] timestamp=\S* sender=(\S+) priority=\S* content=(.*)\n</SYSTEM_MESSAGE>\s*$`)
	// injectedRe begins at the envelope's own opening tag: a message may quote one.
	injectedRe  = regexp.MustCompile(`(?s)\A[^\n]*\n+<SYSTEM_MESSAGE>\nThe following system message was injected by an? \w+ hook:\n(.*)\n</SYSTEM_MESSAGE>\s*\z`)
	createdRe   = regexp.MustCompile(`(?s)^Created At: [^\n]*\nCompleted At: [^\n]*\nCreated the following subagent:\n(\{.*?\n\})`)
	completedRe = regexp.MustCompile(`^Created At: [^\n]*\nCompleted At: ([^\n]*)`)
)

// feedStep is a transcript line as the feed reads it.
type feedStep struct {
	step
	StepIndex json.RawMessage `json:"step_index"`
	CreatedAt string          `json:"created_at"`
	Model     string          `json:"model"`
}

type lineKind int

const (
	lineStep  lineKind = iota
	lineOther          // a step in a form we do not know
	lineAlien          // JSON, but no step of agy's
	lineBad            // no JSON
)

func decodeStep(line []byte) (feedStep, lineKind) {
	var s feedStep
	err := json.Unmarshal(line, &s) // fills the fields it can on a type error
	var wrongType *json.UnmarshalTypeError
	switch {
	case err != nil && !errors.As(err, &wrongType):
		return s, lineBad
	case len(s.StepIndex) == 0:
		return s, lineAlien
	case err != nil:
		return s, lineOther
	}
	if knownType(s.Type) {
		return s, lineStep
	}
	return s, lineOther
}

func knownType(typ string) bool {
	return slices.Contains([]string{stepUser, stepModel, stepResult, stepSystem, stepCompact}, typ)
}

// index is the step's number in its conversation, false when it is no whole number.
func (s feedStep) index() (int64, bool) {
	n, err := strconv.ParseInt(string(s.StepIndex), 10, 64)
	return n, err == nil && n >= 0
}

func (s feedStep) at() time.Time {
	at, err := time.Parse(time.RFC3339Nano, s.CreatedAt)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// ended is when a result was there: its second line, else the step's start.
func (s feedStep) ended() time.Time {
	if g := completedRe.FindStringSubmatch(s.Content); g != nil {
		if at, err := time.Parse(time.RFC3339Nano, g[1]); err == nil {
			return at.UTC()
		}
	}
	return s.at()
}

// declined reports that the owner ended the step: no hook tells it.
func (s step) declined() bool {
	return s.Status == stepCanceled || s.Status == stepError && strings.Contains(s.Error, ownerDeclined)
}

// ownerText is what the owner typed of a USER_INPUT: the text agy wrapped, or
// all of it when it is wrapped another way. The owner may type the same tags,
// so the last closing one that only agy's own blocks follow is the wrapper's.
func (s step) ownerText() string {
	body, ok := strings.CutPrefix(s.Content, "<USER_REQUEST>\n")
	if !ok {
		return s.Content
	}
	const end = "\n</USER_REQUEST>"
	i := strings.LastIndex("\n"+body, end)
	if i < 0 || !afterRequestRe.MatchString(("\n" + body)[i+len(end):]) {
		return s.Content
	}
	return strings.TrimPrefix(("\n" + body)[:i], "\n")
}

// injected is what a hook handed the model in a SYSTEM_MESSAGE: Watchtower's
// brief (injectBrief), or the text of a hook of someone else's.
func (s step) injected() (text string, ok bool) {
	g := injectedRe.FindStringSubmatch(s.Content)
	if g == nil {
		return "", false
	}
	return strings.TrimSpace(g[1]), true
}

// message is who sent a SYSTEM_MESSAGE and what it says; not ok for an
// injected one, which no one sent.
func (s step) message() (sender, text string, ok bool) {
	if _, ok := s.injected(); ok {
		return "", "", false
	}
	g := messageRe.FindStringSubmatch(s.Content)
	if g == nil {
		return "", "", false
	}
	return g[1], strings.TrimSpace(g[2]), true
}

// createdChild is the conversation an invoke_subagent result names. The path
// beside it is not used.
func (s step) createdChild() (string, bool) {
	g := createdRe.FindStringSubmatch(s.Content)
	if g == nil {
		return "", false
	}
	var made struct {
		ID string `json:"conversationId"`
	}
	err := json.Unmarshal([]byte(g[1]), &made)
	return made.ID, err == nil && conversationRe.MatchString(made.ID)
}

// call is one tool call of a PLANNER_RESPONSE.
type call struct {
	name  string
	args  map[string]json.RawMessage
	ended bool // it has its result
	made  bool // and that named the subagent it started
}

// newCall reads a call. The short transcript has each argument as JSON inside
// a string: arguments that are all such strings are taken out of them.
func newCall(raw []byte) call {
	var c struct {
		Name string                     `json:"name"`
		Args map[string]json.RawMessage `json:"args"`
	}
	_ = json.Unmarshal(raw, &c) // what cannot be read stays empty
	inner := make(map[string]json.RawMessage, len(c.Args))
	for k, v := range c.Args {
		var s string
		if json.Unmarshal(v, &s) != nil || !json.Valid([]byte(s)) {
			return call{name: c.Name, args: c.Args}
		}
		inner[k] = json.RawMessage(s)
	}
	return call{name: c.Name, args: inner}
}

// text is a string argument, "" for any other.
func (c call) text(arg string) string {
	var s string
	_ = json.Unmarshal(c.args[arg], &s)
	return s
}

// calls are the tool calls of the last answer. A result names no call: it is
// taken for the first call without one. A result that names a new subagent is
// of an invoke_subagent call whatever its place, as results before it may be
// missing, unreadable or late.
type calls struct {
	all []call
	// unsure: a line that could not be read may have been a result, so the
	// plain results after it are of no known call.
	unsure bool
}

func callsOf(s feedStep) calls {
	var cs calls
	for _, raw := range s.ToolCalls {
		cs.all = append(cs.all, newCall(raw))
	}
	return cs
}

// next is the index of the first call without a result, -1 for none known.
func (cs *calls) next() int {
	if cs.unsure {
		return -1
	}
	return cs.first()
}

func (cs *calls) first() int {
	return slices.IndexFunc(cs.all, func(c call) bool { return !c.ended })
}

// end gives the next call its result, and says which it is (-1 for none).
func (cs *calls) end() int {
	i := cs.next()
	if i >= 0 {
		cs.all[i].ended = true
	}
	return i
}

// missed is the one rule for a line that is no step we can read, by the type it
// gives ("" when that cannot be read either): a result still ends its call,
// after an answer no result is of the calls before it, a line without a type
// may have been a result, and a step of any other type is none.
func (cs *calls) missed(typ string) {
	switch typ {
	case stepResult:
		cs.end()
	case stepModel:
		*cs = calls{}
	case "":
		cs.unsure = true
	}
}

// match ends the call s is the result of and gives its index, -1 for none.
// child: it started that subagent. Another tool can print the same text, so
// without an invoke_subagent call that still has no child it is no subagent;
// with one, as after a failed invocation, nothing tells it from a late result.
// A child with index -1 is of one of several such calls, not known which.
// moved, when not -1: the call had a result by then, which is of a call after
// it, and so on until call moved.
func (cs *calls) match(s feedStep) (i, moved int, child string) {
	var free []int
	for i, c := range cs.all {
		if c.name == toolSubagent && !c.made {
			free = append(free, i)
		}
	}
	child, ok := s.createdChild()
	if !ok || len(free) == 0 {
		return cs.end(), -1, ""
	}
	i, moved = cs.next(), -1
	if !slices.Contains(free, i) {
		if cs.unsure && len(free) > 1 {
			return -1, -1, child
		}
		i = free[0]
	}
	if cs.all[i].ended {
		if moved = cs.first(); moved >= 0 {
			cs.all[moved].ended = true
		}
	}
	cs.all[i].ended, cs.all[i].made = true, true
	return i, moved, child
}

// result is match for a reader that asks only whether s started a subagent. c
// is empty when its call is not known.
func (cs *calls) result(s feedStep) (c call, child string, ok bool) {
	i, _, child := cs.match(s)
	if i >= 0 {
		c = cs.all[i]
	}
	return c, child, child != ""
}

// open reports that a result for one of the calls may still come: one has
// none, or an invoke_subagent call named no subagent (see match).
func (cs *calls) open() bool {
	return slices.ContainsFunc(cs.all, func(c call) bool { return !c.ended || c.name == toolSubagent && !c.made })
}

// newRef is the subagent child that an invoke_subagent call started.
func newRef(c call, child string, at time.Time) sessionfeed.SubagentRef {
	return sessionfeed.SubagentRef{ToolUseID: markerPrefix + child, AgentID: child, Type: sessionfeed.ClipSummary(c.text("TypeName")),
		Description: sessionfeed.ClipSummary(first(c.text("Role"), c.text("Prompt"))), Status: sessionfeed.StatusRunning, StartedAt: at}
}

// mapper turns the steps of one conversation into feed entries.
type mapper struct {
	conv   string
	parent string // set for a subagent's chat: the conversation that started it
	// ofParent: the first step is parent's message.
	ofParent bool

	entries []sessionfeed.Entry
	index   map[string]int // entry id -> index in entries
	unknown map[string]int
	skipped int
	known   bool      // a step was read
	at      time.Time // the last step's
	alien   bool      // the last line is no step of agy's
	told    bool      // the format notice was given
	lost    bool      // lostAgent's notice was given
	partial bool
	passed  []int64 // sessionfeed.Result.Passed
	// noted: a notice was put for a line in passed.
	noted bool
	tail  []byte // see read

	calls   calls
	planned bool // calls are of an answer that was read
	results int  // results before the first answer
	kids    map[string]sessionfeed.SubagentRef
	// earlier maps the lines before this read's first, for what a line refers
	// back to; nil when there are none or they were read. failed is its error.
	earlier func() (*mapper, error)
	failed  error
	// refsOnly: only calls and subagents are kept, no entries.
	refsOnly bool
	// started tells from a subagent's own transcript that this conversation
	// started it, and when. nil in a subagent's chat and in a main-only read.
	started func(child string) (at time.Time, ok bool, err error)
}

func newMapper(conv string) *mapper {
	return &mapper{conv: conv, index: map[string]int{}, unknown: map[string]int{}, kids: map[string]sessionfeed.SubagentRef{}}
}

func (m *mapper) result() *sessionfeed.Result {
	return &sessionfeed.Result{Entries: m.entries, Skipped: m.skipped, Unknown: m.unknown, Partial: m.partial || m.noted,
		Passed: m.passed, PartialPassed: m.noted && !m.partial}
}

// put adds e, or replaces the entry of its id in its place. An id that starts
// with ":" is of the conversation, not of a step.
func (m *mapper) put(e sessionfeed.Entry) {
	if m.refsOnly {
		return
	}
	if strings.HasPrefix(e.ID, ":") {
		e.ID = m.conv + e.ID
	}
	e.Conversation = m.conv
	if i, ok := m.index[e.ID]; ok {
		m.entries[i] = e
		return
	}
	m.index[e.ID] = len(m.entries)
	m.entries = append(m.entries, e)
}

func (m *mapper) putMarker(ref sessionfeed.SubagentRef) {
	m.kids[ref.AgentID] = ref
	m.put(sessionfeed.Entry{ID: ref.ToolUseID, Kind: sessionfeed.KindSubagent, At: ref.StartedAt, Subagent: &ref})
}

// kid is the subagent child, also one an earlier read saw start. One that
// started before the look-back has no description and, as nothing says what it
// does, no status.
func (m *mapper) kid(child string) (sessionfeed.SubagentRef, bool) {
	if _, ok := m.kids[child]; !ok {
		m.recall()
	}
	ref, ok := m.kids[child]
	if !ok && m.started != nil {
		at, mine, err := m.started(child)
		if err != nil {
			m.lostAgent()
		}
		if ok = mine; ok {
			ref = newRef(call{}, child, at)
			ref.Status = ""
		}
	}
	return ref, ok
}

// lostAgent says once that a subagent's transcript could not be read: the
// subagent counts as unknown, and the chat goes on. No later read takes it
// back, as none knows which subagent it was.
func (m *mapper) lostAgent() {
	m.partial = true
	if m.lost {
		return
	}
	m.lost = true
	e := notice(agentSuffix, problemTitle, lostAgentText)
	if !m.at.IsZero() {
		e.At = m.at
	}
	m.put(e)
}

// recall adds what the last lookback bytes before this read say. It runs only
// for a line that needs it, and once.
func (m *mapper) recall() {
	if m.earlier == nil {
		return
	}
	e, err := m.earlier()
	m.earlier = nil
	if err != nil {
		m.failed = err
		return
	}
	if !m.planned {
		unsure := m.calls.unsure
		m.calls, m.planned = e.calls, e.planned
		for range m.results {
			m.calls.end()
		}
		m.calls.unsure = m.calls.unsure || unsure
	}
	for id, ref := range e.kids {
		if _, ok := m.kids[id]; !ok {
			m.kids[id] = ref
		}
	}
}

// line maps the line at offset off (nil: a line over the limit). An entry's id
// is its line's offset, so the same bytes read again give the same entry.
func (m *mapper) line(off int64, line []byte) {
	if line == nil { // perhaps the owner's text
		m.skipped++
		m.passed = append(m.passed, off)
		m.noted = true
		m.notShown(m.at, tooLongTitle)
		m.missed("")
		return
	}
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	s, kind := decodeStep(line)
	if kind != lineStep {
		m.missed(s.Type)
		m.passed = append(m.passed, off)
	}
	switch kind {
	// One broken line or record of a new kind between agy's steps costs only itself.
	case lineBad:
		m.skipped++
		m.alien = true
		return
	case lineAlien:
		m.count(s.Type)
		m.alien = true
		if knownType(s.Type) {
			m.noted = true
			m.otherFormat(m.at)
		}
		return
	case lineOther:
		m.count(s.Type)
		m.noted = true
		m.otherFormat(s.at())
		return
	case lineStep:
	}
	firstStep := !m.known
	m.known, m.alien, m.at = true, false, s.at()
	id := m.conv + "@" + strconv.FormatInt(off, 10)
	switch s.Type {
	case stepUser:
		if !m.prompt(id, s) {
			m.passed = append(m.passed, off)
		}
	case stepModel:
		m.answer(id, s)
	case stepResult:
		m.toolResult(s)
	case stepSystem:
		m.system(id, s, firstStep)
	case stepCompact: // not shown, as in the other agents' chats
	}
}

// end is called after the last line: when that is no step, agy's steps may
// have another form from there on.
func (m *mapper) end() {
	if m.alien {
		m.noted = true
		m.otherFormat(m.at)
	}
}

// count notes a record the reader does not know, by its type.
func (m *mapper) count(typ string) { countUnknown(m.unknown, typ) }

func countUnknown(unknown map[string]int, typ string) {
	switch _, seen := unknown[typ]; {
	case typ == "":
		typ = "<none>"
	case utf8.RuneCountInString(typ) > maxUnknownRunes:
		typ = "<long>"
	case !seen && len(unknown) >= maxUnknownTypes:
		typ = "<other>"
	}
	unknown[typ]++
}

// otherFormat says once that a part of the chat is not shown.
func (m *mapper) otherFormat(at time.Time) { m.notShown(at, formatTitle) }

// notShown is otherFormat under another title: one notice for a chat.
func (m *mapper) notShown(at time.Time, title string) {
	if m.told {
		return
	}
	m.told = true
	e := notice(formatSuffix, title, formatText)
	if !at.IsZero() {
		e.At = at
	}
	m.put(e)
}

// prompt maps the owner's step; false is one with no text to show.
func (m *mapper) prompt(id string, s feedStep) bool {
	text := s.ownerText()
	if strings.TrimSpace(text) == "" { // perhaps only an image: no capture shows one
		m.count(s.Type)
		m.noted = true
		m.otherFormat(s.at())
		return false
	}
	if e, ok := promptEntry(id, text); ok {
		e.At = s.at()
		m.put(e)
	}
	return true
}

// OwnerPart implements sessionfeed.OwnerRecords.
func (module) OwnerPart(_ sessionfeed.Conversation, rec sessionfeed.Part) (sessionfeed.Part, bool) {
	content := rec.Get("content")
	if text, ok := content.Text(); ok && strings.TrimSpace(text) != "" {
		content = sessionfeed.TextPart(step{Content: text}.ownerText())
	} else {
		content = sessionfeed.Part{}
	}
	return content, !rec.Get("type").Not(stepUser)
}

// promptEntry tells the owner's text from the start brief and Watchtower's own
// lines, as every reader does.
func promptEntry(id, text string) (sessionfeed.Entry, bool) {
	e, ok := sessionfeed.ClassifyUserText(id, text)
	if ok && e.Kind == sessionfeed.KindOwner && strings.HasPrefix(e.Text, sessionfeed.BriefPrefix) {
		e.Kind = sessionfeed.KindBrief
	}
	return e, ok
}

// answer is the model's step: its text is shown, its thinking and calls are
// not (FEED-02). A subagent answers its parent with a call.
func (m *mapper) answer(id string, s feedStep) {
	m.calls, m.planned = callsOf(s), true
	if text := strings.TrimSpace(s.Content); text != "" {
		m.put(sessionfeed.Entry{ID: id, Kind: sessionfeed.KindAgent, At: s.at(), Text: text})
	}
	for i, c := range m.calls.all {
		if c.name != toolMessage {
			continue
		}
		to, text := c.text("Recipient"), strings.TrimSpace(c.text("Message"))
		if m.parent != "" && to == m.parent {
			if text != "" {
				m.put(sessionfeed.Entry{ID: id + "." + strconv.Itoa(i), Kind: sessionfeed.KindAgent, At: s.at(), Text: text})
			}
			continue
		}
		if ref, ok := m.kid(to); ok && ref.Status != sessionfeed.StatusRunning {
			ref.Status = sessionfeed.StatusRunning
			m.putMarker(ref)
		}
	}
}

func (m *mapper) toolResult(s feedStep) {
	made, ok := s.createdChild()
	if ok && !m.planned {
		m.recall()
	}
	if m.planned {
		c, child, started := m.calls.result(s)
		if started {
			m.putMarker(newRef(c, child, s.at()))
		}
		if len(m.calls.all) > 0 { // the calls are known: the result is of one of them
			return
		}
	} else {
		m.missed(stepResult)
	}
	if !ok {
		return
	}
	// The call is before the look-back or in an answer that could not be read:
	// the subagent's transcript tells. One known by now started before.
	if ref, mine := m.kid(made); mine && ref.Status == "" {
		ref.Status = sessionfeed.StatusRunning
		m.putMarker(ref)
	}
}

// missed is calls.missed, also before this read's first answer.
func (m *mapper) missed(typ string) {
	m.planned = m.planned || typ == stepModel
	if !m.planned && typ == stepResult && !m.calls.unsure {
		m.results++
	}
	m.calls.missed(typ)
}

// system is a message no one typed: a subagent's to its parent, the parent's
// to a subagent, or agy's own, which is not shown (FEED-02). Of what hooks
// injected only the brief is.
func (m *mapper) system(id string, s feedStep, firstStep bool) {
	if text, ok := s.injected(); ok {
		if strings.HasPrefix(text, sessionfeed.BriefPrefix) {
			m.put(sessionfeed.Entry{ID: id, Kind: sessionfeed.KindBrief, At: s.at(), Text: text})
		}
		return
	}
	sender, text, ok := s.message()
	if !ok { // perhaps a subagent's answer
		m.count(s.Type)
		m.partial = true
		m.otherFormat(s.at())
		return
	}
	if sender == "system" {
		if strings.HasPrefix(text, stoppedNotice) {
			m.stopAll()
		}
		return
	}
	if m.parent != "" && sender == m.parent {
		m.ofParent = m.ofParent || firstStep
		m.put(sessionfeed.Entry{ID: id, Kind: sessionfeed.KindBrief, At: s.at(), Text: text})
		return
	}
	title := "Message from another agent"
	var task *sessionfeed.TaskRef
	eventType := ""
	if ref, ok := m.kid(sender); ok {
		ref.Status = sessionfeed.StatusFinished
		m.putMarker(ref)
		title = "Agent answered"
		if ref.Description != "" {
			title = `Agent "` + ref.Description + `" answered`
		}
		eventType = sessionfeed.EventTask
		task = &sessionfeed.TaskRef{TaskID: sender, ToolUseID: ref.ToolUseID, Status: "completed", Summary: title, Result: firstPart(text), Kind: "agent"}
	}
	m.put(sessionfeed.Entry{ID: id, Kind: sessionfeed.KindEvent, EventType: eventType, At: s.at(), Title: title, Text: text, Task: task})
}

// stopAll ends the subagents that ran: agy started anew. The notice names
// none, so one that started before the look-back keeps its status.
func (m *mapper) stopAll() {
	m.recall()
	for _, id := range slices.Sorted(maps.Keys(m.kids)) {
		if ref := m.kids[id]; ref.Status == sessionfeed.StatusRunning {
			ref.Status = sessionfeed.StatusFinished
			m.putMarker(ref)
		}
	}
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
