package acpkit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"watchtower/internal/ai"
)

var (
	// ErrBusy is what a Prompt returns while the session's last one runs.
	ErrBusy = errors.New("acp: the session has a prompt running")
	// ErrCrashed is in the error of every call that lost its agent without
	// the host asking for it, by itself or killed by the kit for what it
	// did: this Conn is over, and a new one can go on.
	ErrCrashed = errors.New("acp agent crashed")
	// ErrCleanExit is in it too when the agent ended by itself with status 0.
	ErrCleanExit = errors.New("acp agent exited with status 0")
)

// Why a call the agent left open is over.
const (
	stopped  = "stopped before the tool finished"
	noResult = "the agent stopped before reporting this tool's result"
)

// messageSeparator starts a message's text after the turn's earlier text.
const messageSeparator = "\n\n"

// ContentBlock is one piece of a prompt: text, an image (Data with an image
// MIMEType), or a file when URI is set (its Text or its Data).
type ContentBlock struct {
	Text     string
	Data     []byte
	MIMEType string
	URI      string
}

// Result is how a turn ended. The kit types no tokens: Usage is the "usage"
// of the agent's answer and UsageUpdate the turn's last usage_update, both as
// the agent sent them, nil when it did not.
type Result struct {
	// Sent: at least a part of the prompt went to the agent. False only when
	// the agent cannot have seen any of it.
	Sent        bool
	StopReason  string
	Meta        json.RawMessage
	Usage       json.RawMessage
	UsageUpdate json.RawMessage
}

// StepKind is what a Step tells of.
type StepKind int

const (
	// StepMessage is a piece of a message or of a thought, also an empty one.
	// ID is its messageId as the agent sent it, "" when it gave none.
	StepMessage StepKind = iota
	// StepAnnounced is the first word of a tool call: it may still wait.
	StepAnnounced
	// StepStarted is a tool call that left "pending".
	StepStarted
	// StepEnded is a tool call that completed or failed.
	StepEnded
	// StepUsage is a usage_update, in Usage. It has no ID.
	StepUsage
)

// Step is a sign of how far a turn is that a StreamChunk has no place for. ID
// is the call's for a tool. Calls the kit closes itself, because the turn is
// over, make none.
type Step struct {
	Kind  StepKind
	ID    string
	Usage json.RawMessage // of a StepUsage: the update as the agent sent it
}

// turn is one Prompt's inbox, under Conn.mu. The pump puts an update here in
// wire order and never waits for the consumer. It is open from the moment the
// request is written until the pump sees the answer. An update names only its
// session: one of the turn before that the agent sends after it has the next
// prompt lands there.
type turn struct {
	ctx    context.Context //nolint:containedctx // only asked whether it is over, when the answer comes
	queue  []unread
	unread int           // the bytes in queue
	more   chan struct{} // has a token while there is something in queue
	open   bool
	late   bool // ctx was over when the answer came
	told   bool // session/cancel is on its way

	// asking is what the gate's ctx of each permission request comes from. It
	// ends with ctx, the answer, Prompt or the connection.
	asking   context.Context //nolint:containedctx // see above
	unasking context.CancelFunc
	calls    map[string]*permission // by call id, the first request about it, until the last one is answered
}

// unread is one update and the size of its line.
type unread struct {
	update json.RawMessage
	size   int
}

// Prompt runs one turn and sends it to out as it comes: text, and for each
// tool call a ToolBoundary, one start and one end. Thoughts and plans have no
// place in a StreamChunk and are left out; usage is in the Result. The caller
// owns out and closes it, after Prompt has returned: nothing is sent then.
//
// Everything the agent sent before its answer goes to out first, also when
// the agent is gone by then, for as long as the consumer takes. What it has
// not read waits in memory and holds nobody else up; an agent that gets too
// far ahead (defaultMaxUnread) is killed, and every session of the Conn with
// it. Only the end of ctx or of the Conn (Close, or the ctx of Start) ends the
// delivery early: once the turn is over the consumer has one Grace for all of
// the rest.
//
// The end of ctx cancels the turn. An agent that has answered and taken the
// cancel within Grace stays usable; any other is killed. If ctx ends before the
// answer is in, or before all is delivered, the error wraps ctx's, together
// with the *RPCError if that was the answer. The Result is filled all the same,
// and a StopReason says that the agent answered.
//
// Else the error is nil for every answer, so StopReason decides whether it is a
// success: "cancelled", "refusal" and "max_tokens" come without an error too.
// The agent's own error is an *RPCError, a lost agent ErrCrashed, a closed Conn
// ErrClosed, and an agent killed for a tool it may not use ErrToolRefused; such
// a tool behind the answer kills the agent too, but the answer stands. Usage and UsageUpdate are filled as far as known also next to an
// error.
func (s *Session) Prompt(ctx context.Context, blocks []ContentBlock, out chan<- ai.StreamChunk) (Result, error) {
	c := s.conn
	if err := ctx.Err(); err != nil {
		return Result{}, promptError(err)
	}
	content, err := c.promptBlocks(blocks)
	if err != nil {
		return Result{}, err
	}
	t := &turn{ctx: ctx, more: make(chan struct{}, 1), calls: map[string]*permission{}}
	t.asking, t.unasking = context.WithCancel(c.ending) //nolint:gosec // G118: the defer below calls it
	defer t.unasking()
	defer context.AfterFunc(ctx, t.unasking)()
	if !c.beginTurn(s.ID, t) {
		return Result{}, ErrBusy
	}
	defer c.endTurn(s.ID)

	// The request does not end with ctx: the SDK would forget it, and with
	// it the answer to the cancel.
	var raw json.RawMessage
	var callErr error
	p := &pending{turn: t, written: make(chan struct{})}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		raw, callErr = c.request(context.WithoutCancel(ctx), p, acp.AgentMethodSessionPrompt,
			acp.PromptRequest{SessionId: acp.SessionId(s.ID), Prompt: content})
	}()

	var (
		st        = translator{ignore: func() { c.ignored.Add(1) }, watch: s.Watch}
		ctxDone   = ctx.Done()
		lifeDone  = c.life.Done()
		answering = returned       // nil once the request is over
		canceling chan struct{}    // nil unless a cancel is being written
		agentWait <-chan time.Time // for the answer to the cancel
		giveUp    <-chan time.Time // for the consumer to take the rest
		hurry     bool             // ctx or the Conn is over
		closed    bool             // the last ends are in st
		lost      bool             // so are chunks
	)
	for !lost {
		over := answering == nil && canceling == nil // the queue does not grow any more
		var to chan<- ai.StreamChunk
		var next ai.StreamChunk
		var more <-chan struct{}
		if over && hurry && giveUp == nil {
			giveUp = c.after(c.grace) // also for a backlog that makes no chunks
		}
		switch {
		case len(st.chunks) > 0:
			to, next = out, st.chunks[0]
		case !over || c.waiting(t):
			more = t.more
		case !closed:
			reason := noResult
			if ctx.Err() != nil {
				reason = stopped
			}
			st.close(reason)
			closed = true
			continue
		default:
			return c.result(ctx, t, p, raw, callErr, st.usage, false)
		}
		// Every pass comes here, also one without a chunk: ctx is not missed.
		select {
		case to <- next:
			st.chunks = st.chunks[1:]
		case <-more:
			if update, ok := c.nextUpdate(t); ok {
				st.update(update)
			}
		case <-answering:
			answering = nil
		case <-canceling:
			canceling = nil
		case <-lifeDone:
			lifeDone, hurry = nil, true
		case <-ctxDone:
			ctxDone, hurry = nil, true
			if answering == nil {
				continue
			}
			answered := c.hasAnswer(p)
			if !answered {
				canceling = make(chan struct{})
				go c.cancelTurn(s.ID, p, returned, canceling)
			}
			if !answered || !isClosed(p.written) {
				agentWait = c.after(c.grace)
			}
		case <-agentWait:
			agentWait = nil
			// It may have complied just now.
			if !c.hasAnswer(p) || !isClosed(p.written) || canceling != nil && !isClosed(canceling) {
				c.stop(errors.New("the agent did not end its cancelled turn"))
			}
		case <-giveUp:
			lost = true
		}
	}
	return c.result(ctx, t, p, raw, callErr, st.usage, true)
}

// result is what Prompt returns once its request is over; lost when the
// consumer did not get everything.
func (c *Conn) result(ctx context.Context, t *turn, p *pending, raw json.RawMessage, err error, usage json.RawMessage, lost bool) (Result, error) {
	c.mu.Lock()
	res := Result{Sent: p.sent, UsageUpdate: usage}
	c.mu.Unlock()
	if err == nil {
		err = c.readAnswer(raw, &res)
	}
	answered := c.hasAnswer(p)
	switch ctxErr := ctx.Err(); {
	case ctxErr != nil && !answered:
		err = promptError(ctxErr)
	case ctxErr != nil && (lost || t.late):
		err = promptError(errors.Join(ctxErr, err))
	case lost && err == nil:
		// The ctx error and the cause, as on the other paths; Close alone is ErrClosed.
		cause := context.Cause(c.life)
		if e := c.life.Err(); !errors.Is(cause, e) && !errors.Is(cause, ErrClosed) {
			cause = errors.Join(e, cause)
		}
		err = promptError(cause)
	}
	return res, err
}

func promptError(err error) error { return fmt.Errorf("acp %s: %w", acp.AgentMethodSessionPrompt, err) }

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (c *Conn) readAnswer(raw json.RawMessage, res *Result) error {
	var answer struct {
		StopReason string          `json:"stopReason"`
		Meta       json.RawMessage `json:"_meta"`
		Usage      json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.StopReason == "" {
		return c.badAnswer(acp.AgentMethodSessionPrompt, raw)
	}
	res.StopReason, res.Meta, res.Usage = answer.StopReason, answer.Meta, answer.Usage
	return nil
}

// cancelTurn tells the agent, behind the prompt itself: before it the cancel
// would be lost. Prompt waits for its end, so it never hits the next turn.
func (c *Conn) cancelTurn(id string, p *pending, returned <-chan struct{}, sent chan<- struct{}) {
	defer close(sent)
	select {
	case <-p.written:
	case <-returned:
		return
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	c.tell(id, p.turn)
}

// tell writes session/cancel, once, to an agent that has not answered; the
// caller holds writing, so a turn that is open has its prompt written.
func (c *Conn) tell(id string, t *turn) {
	c.mu.Lock()
	tell := t.open && !t.told
	t.told = t.told || tell
	c.mu.Unlock()
	if tell {
		c.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": acp.CancelNotification{SessionId: acp.SessionId(id)}})
	}
}

// Ignored counts the session updates nobody could use, over the life of the
// Conn: of a kind the kit does not know or cannot read, for an unknown tool
// call, for a session without a running prompt, or behind the answer.
func (c *Conn) Ignored() int64 { return c.ignored.Load() }

func (c *Conn) beginTurn(id string, t *turn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turns[id] != nil {
		return false
	}
	c.turns[id] = t
	return true
}

func (c *Conn) endTurn(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.turns, id)
}

// claim gives an update, from a line of size bytes, to the turn it belongs to,
// or counts it. The error is that of a turn with too much in its queue.
func (c *Conn) claim(params json.RawMessage, size int) error {
	var p struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	bad := json.Unmarshal(params, &p)
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.turns[p.SessionID]
	if bad != nil || t == nil || !t.open {
		c.ignored.Add(1)
		return nil
	}
	return c.enqueue(t, p.Update, size)
}

// enqueue leaves an update for the Prompt of t; the caller holds the lock.
func (c *Conn) enqueue(t *turn, update json.RawMessage, size int) error {
	if err := c.tooFar(t.unread + size); err != nil {
		return err
	}
	t.unread += size
	t.queue = append(t.queue, unread{update, size})
	t.signal()
	return nil
}

// tooFar is the error of an agent that has too much in memory: size bytes of
// updates and all its open requests; the caller holds the lock.
func (c *Conn) tooFar(size int) error {
	if size+c.held > c.maxUnread {
		return fmt.Errorf("the acp agent is ahead by more than %d bytes of unread updates and open requests", c.maxUnread)
	}
	return nil
}

// backlog is the most unread bytes of a turn; the caller holds the lock.
func (c *Conn) backlog() int {
	most := 0
	for _, t := range c.turns {
		most = max(most, t.unread)
	}
	return most
}

// signal leaves the token in more; the caller holds the lock.
func (t *turn) signal() {
	select {
	case t.more <- struct{}{}:
	default:
	}
}

// nextUpdate takes the token's update; the caller has taken the token.
func (c *Conn) nextUpdate(t *turn) (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(t.queue) == 0 {
		return nil, false
	}
	head := t.queue[0]
	t.queue[0] = unread{}
	t.queue = t.queue[1:]
	t.unread -= head.size
	if len(t.queue) > 0 {
		t.signal()
	}
	return head.update, true
}

func (c *Conn) waiting(t *turn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(t.queue) > 0
}

func (c *Conn) hasAnswer(p *pending) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return p.answer != nil
}

// promptBlocks refuses what the agent did not offer to take at the handshake.
// An image with a URI goes as that file: an image block would lose the URI.
func (c *Conn) promptBlocks(blocks []ContentBlock) ([]acp.ContentBlock, error) {
	content := []acp.ContentBlock{}
	for _, b := range blocks {
		var mime *string
		if b.MIMEType != "" {
			mime = &b.MIMEType
		}
		data := base64.StdEncoding.EncodeToString(b.Data)
		switch {
		case b.URI != "":
			if !c.prompts.EmbeddedContext {
				return nil, capabilityError("the agent takes no files in a prompt")
			}
			file := acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: b.URI, MimeType: mime, Text: b.Text}}
			if len(b.Data) > 0 {
				file = acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: b.URI, MimeType: mime, Blob: data}}
			}
			content = append(content, acp.ResourceBlock(file))
		case len(b.Data) > 0 && strings.HasPrefix(b.MIMEType, "image/"):
			if !c.prompts.Image {
				return nil, capabilityError("the agent takes no images")
			}
			content = append(content, acp.ImageBlock(data, b.MIMEType))
		case len(b.Data) > 0:
			return nil, capabilityError("a prompt cannot carry %q data", b.MIMEType)
		default:
			content = append(content, acp.TextBlock(b.Text))
		}
	}
	return content, nil
}

// sessionUpdate is what the kit reads of one. The SDK's union refuses a whole
// update for one odd field.
type sessionUpdate struct {
	Kind      string          `json:"sessionUpdate"`
	MessageID string          `json:"messageId"`
	Content   json.RawMessage `json:"content"`

	ToolCallID string          `json:"toolCallId"`
	Name       string          `json:"name"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// toolCall is one call of the turn, with the last value of each field; only
// the id once it has ended, to know a repeat.
type toolCall struct {
	id, name, title, text string
	input, output         json.RawMessage
	started, ended        bool
}

// translator turns a turn's updates into chunks.
type translator struct {
	chunks []ai.StreamChunk // not sent yet
	usage  json.RawMessage
	ignore func()
	watch  func(Step) // nil: nobody asks

	calls   []*toolCall
	shown   bool   // text of the turn went out
	message string // the message it belongs to
	apart   bool   // a tool call came since
}

func (t *translator) step(kind StepKind, id string) {
	if t.watch != nil {
		t.watch(Step{Kind: kind, ID: id})
	}
}

func (t *translator) update(raw json.RawMessage) {
	var u sessionUpdate
	if err := json.Unmarshal(raw, &u); err != nil {
		t.ignore()
		return
	}
	switch u.Kind {
	case "agent_message_chunk":
		var c textContent
		if err := json.Unmarshal(u.Content, &c); err != nil || c.Type != "text" {
			t.ignore()
			return
		}
		t.step(StepMessage, u.MessageID)
		t.text(u.MessageID, c.Text)
	case "tool_call", "tool_call_update":
		t.tool(u)
	case "usage_update":
		t.usage = raw
		if t.watch != nil {
			t.watch(Step{Kind: StepUsage, Usage: raw})
		}
	case "agent_thought_chunk":
		t.step(StepMessage, u.MessageID)
	case "plan", "user_message_chunk", "available_commands_update",
		"config_option_update", "current_mode_update", "session_info_update":
		// Known, and nothing for a StreamChunk.
	default:
		t.ignore()
	}
}

func (t *translator) text(message, s string) {
	if s == "" {
		return
	}
	if t.shown && (t.apart || message != t.message) {
		s = messageSeparator + s
	}
	t.shown, t.apart, t.message = true, false, message
	t.chunks = append(t.chunks, ai.StreamChunk{Text: s})
}

// tool merges an update into its call. The start waits for the call to leave
// "pending": until then the agent may still be writing the input (the
// captured one announces a shell call without its command), and Args are sent
// only once.
func (t *translator) tool(u sessionUpdate) {
	i := slices.IndexFunc(t.calls, func(c *toolCall) bool { return c.id == u.ToolCallID })
	if u.ToolCallID == "" || i < 0 && u.Kind != "tool_call" || i >= 0 && t.calls[i].ended {
		t.ignore()
		return
	}
	if i < 0 {
		i = len(t.calls)
		t.calls = append(t.calls, &toolCall{id: u.ToolCallID})
		t.step(StepAnnounced, u.ToolCallID)
	}
	c := t.calls[i]
	if u.Name != "" {
		c.name = u.Name
	}
	if u.Title != "" {
		c.title = u.Title
	}
	if given(u.RawInput) {
		c.input = u.RawInput
	}
	if given(u.RawOutput) {
		c.output = u.RawOutput
	}
	if given(u.Content) {
		c.text = toolText(u.Content)
	}
	switch u.Status {
	case "in_progress":
		if !c.started {
			t.step(StepStarted, c.id)
		}
		t.start(c)
	case "completed", "failed":
		t.step(StepEnded, c.id)
		t.end(c, u.Status == "completed", c.result())
	}
}

func (t *translator) start(c *toolCall) {
	if !c.started {
		t.chunks = append(t.chunks, ai.StreamChunk{ToolBoundary: true})
		t.announce(c)
	}
}

func (t *translator) announce(c *toolCall) {
	c.started, t.apart = true, true
	if c.name == "" { // the name is an extension, the title is not
		c.name = c.title
	}
	if c.input == nil {
		c.input = json.RawMessage(`{}`)
	}
	t.chunks = append(t.chunks, ai.StreamChunk{Tool: &ai.ToolEvent{ID: c.id, Name: c.name, Args: c.input}})
}

func (t *translator) end(c *toolCall, ok bool, result string) {
	t.start(c)
	t.chunks = append(t.chunks, ai.StreamChunk{Tool: &ai.ToolEvent{ID: c.id, Name: c.name, Done: true, OK: ok, Result: result}})
	*c = toolCall{id: c.id, ended: true}
}

// close ends the calls the agent left open. One that never started gets no
// ToolBoundary: no text comes behind it, and a reader that drops the text
// before a boundary would drop the answer.
func (t *translator) close(reason string) {
	for _, c := range t.calls {
		if !c.ended {
			if !c.started {
				t.announce(c)
			}
			t.end(c, false, reason)
		}
	}
}

// result is the call's text for the reader, else its raw output.
func (c *toolCall) result() string {
	if c.text != "" {
		return c.text
	}
	var s string
	if json.Unmarshal(c.output, &s) == nil {
		return s
	}
	return string(c.output)
}

func toolText(content json.RawMessage) string {
	var parts []struct {
		Content textContent `json:"content"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Content.Text) // a diff or a terminal has none
	}
	return b.String()
}

// given reports whether a field was sent with a value.
func given(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }
