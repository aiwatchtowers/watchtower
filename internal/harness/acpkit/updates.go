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
	// the host asking for it.
	ErrCrashed = errors.New("acp agent crashed")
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
	StopReason  string
	Meta        json.RawMessage
	Usage       json.RawMessage
	UsageUpdate json.RawMessage
}

// turn is one Prompt's inbox, under Conn.mu. The pump puts an update here in
// wire order, with its slot, until it sees the prompt's answer; the update
// leaves, and gives the slot back, once its chunks are sent.
type turn struct {
	queue  []json.RawMessage
	more   chan struct{} // the queue has grown
	sealed bool          // the answer is in: what comes now is late
}

// Prompt runs one turn and sends it to out as it comes: text, and for each
// tool call a ToolBoundary, one start and one end. Thoughts and plans have no
// place in a StreamChunk and are left out; usage is in the Result. The caller
// owns out and closes it, after Prompt has returned: nothing is sent then.
//
// Everything the agent sent before its answer goes to out first, also when
// the agent is gone by then. A consumer that does not read holds the agent
// back, and every session of the Conn with it. Once ctx is over or the agent
// gone, a chunk nobody takes for the Spec's Grace ends the Prompt with an
// error.
//
// The end of ctx cancels the turn. An agent that answers within Grace decides
// the Result (its StopReason says that it was cancelled) and stays usable;
// any other is killed, and the error is ctx's. The agent's own error is an
// *RPCError, a lost agent ErrCrashed, a closed Conn ErrClosed. Usage and
// UsageUpdate are filled as far as known also next to an error.
func (s *Session) Prompt(ctx context.Context, blocks []ContentBlock, out chan<- ai.StreamChunk) (Result, error) {
	c := s.conn
	if err := ctx.Err(); err != nil {
		return Result{}, promptError(err)
	}
	content, err := c.promptBlocks(blocks)
	if err != nil {
		return Result{}, err
	}
	t := &turn{more: make(chan struct{}, 1)}
	if !c.beginTurn(s.ID, t) {
		return Result{}, ErrBusy
	}
	defer c.endTurn(s.ID, t)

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
		st                    = translator{ignore: func() { c.ignored.Add(1) }}
		ctxDone               = ctx.Done()
		connDone              = c.done
		answering             = returned       // nil once the request is over
		canceling             chan struct{}    // nil unless a cancel is being written
		agentWait             <-chan time.Time // for the answer to the cancel
		giveUp                <-chan time.Time // for the consumer to take one chunk
		cancelled, gone, lost bool             // ctx is over; the agent is; so are chunks
		holding, closed       bool             // the queue's head is in st; so are the last ends
	)
	for {
		over := answering == nil && canceling == nil // the queue does not grow any more
		if len(st.chunks) == 0 {
			if holding {
				c.release(t)
				holding = false
			}
			if update, ok := c.nextUpdate(t); ok {
				st.update(update)
				holding = true
				continue
			}
			if over && closed {
				break
			}
			if over {
				reason := noResult
				if cancelled {
					reason = stopped
				}
				st.close(reason)
				closed = true
				continue
			}
		}

		var to chan<- ai.StreamChunk
		var next ai.StreamChunk
		if len(st.chunks) > 0 {
			to, next = out, st.chunks[0]
			if over && (cancelled || gone) && giveUp == nil {
				giveUp = c.after(c.grace)
			}
		}
		select {
		case to <- next:
			st.chunks = st.chunks[1:]
			giveUp = nil
		case <-t.more:
		case <-answering:
			answering = nil
		case <-canceling:
			canceling = nil
		case <-connDone:
			connDone, gone = nil, true
		case <-ctxDone:
			ctxDone, cancelled = nil, true
			if answering != nil && !c.isSealed(t) {
				canceling = make(chan struct{})
				go c.cancelTurn(context.WithoutCancel(ctx), s.ID, p, returned, canceling)
				agentWait = c.after(c.grace)
			}
		case <-agentWait:
			agentWait = nil
			if !over {
				c.stop(errors.New("the agent did not end its cancelled turn"))
			}
		case <-giveUp:
			lost = true
		}
		if lost {
			break
		}
	}

	res := Result{UsageUpdate: st.usage}
	var rpcErr *RPCError
	switch {
	case callErr == nil:
		err = c.readAnswer(raw, &res)
	case cancelled && !errors.As(callErr, &rpcErr):
		err = promptError(ctx.Err())
	default:
		err = callErr
	}
	switch {
	case err != nil || !lost:
	case cancelled:
		err = promptError(ctx.Err())
	default:
		err = c.failure()
	}
	return res, err
}

func promptError(err error) error { return fmt.Errorf("acp %s: %w", acp.AgentMethodSessionPrompt, err) }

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
func (c *Conn) cancelTurn(ctx context.Context, id string, p *pending, returned <-chan struct{}, sent chan<- struct{}) {
	defer close(sent)
	select {
	case <-p.written:
	case <-returned:
		return
	}
	// It fails when the agent is gone, which the request reports.
	_ = c.rpc.SendNotification(ctx, acp.AgentMethodSessionCancel, acp.CancelNotification{SessionId: acp.SessionId(id)})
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

// endTurn gives back the slots of what was not sent.
func (c *Conn) endTurn(id string, t *turn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.turns, id)
	for range t.queue {
		<-c.slots
	}
}

// claim gives an update, which has its slot, to the turn it belongs to; false
// when there is none.
func (c *Conn) claim(params json.RawMessage) bool {
	var p struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.turns[p.SessionID]
	if t == nil || t.sealed {
		return false
	}
	t.queue = append(t.queue, p.Update)
	select {
	case t.more <- struct{}{}:
	default:
	}
	return true
}

func (c *Conn) nextUpdate(t *turn) (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(t.queue) == 0 {
		return nil, false
	}
	return t.queue[0], true
}

func (c *Conn) release(t *turn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t.queue = slices.Delete(t.queue, 0, 1)
	<-c.slots
}

func (c *Conn) isSealed(t *turn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return t.sealed
}

// promptBlocks refuses what the agent did not offer to take at the handshake.
func (c *Conn) promptBlocks(blocks []ContentBlock) ([]acp.ContentBlock, error) {
	content := []acp.ContentBlock{}
	for _, b := range blocks {
		var mime *string
		if b.MIMEType != "" {
			mime = &b.MIMEType
		}
		data := base64.StdEncoding.EncodeToString(b.Data)
		switch {
		case len(b.Data) > 0 && strings.HasPrefix(b.MIMEType, "image/"):
			if !c.prompts.Image {
				return nil, capabilityError("the agent takes no images")
			}
			content = append(content, acp.ImageBlock(data, b.MIMEType))
		case b.URI != "":
			if !c.prompts.EmbeddedContext {
				return nil, capabilityError("the agent takes no files in a prompt")
			}
			file := acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: b.URI, MimeType: mime, Text: b.Text}}
			if len(b.Data) > 0 {
				file = acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: b.URI, MimeType: mime, Blob: data}}
			}
			content = append(content, acp.ResourceBlock(file))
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

// toolCall is one call of the turn, with the last value of each field.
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

	calls   []*toolCall
	shown   bool   // text of the turn went out
	message string // the message it belongs to
	apart   bool   // a tool call came since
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
		t.text(u.MessageID, c.Text)
	case "tool_call", "tool_call_update":
		t.tool(u)
	case "usage_update":
		t.usage = raw
	case "agent_thought_chunk", "plan", "user_message_chunk", "available_commands_update",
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
		t.start(c)
	case "completed", "failed":
		t.end(c, u.Status == "completed", c.result())
	}
}

func (t *translator) start(c *toolCall) {
	if c.started {
		return
	}
	c.started, t.apart = true, true
	if c.name == "" { // the name is an extension, the title is not
		c.name = c.title
	}
	if c.input == nil {
		c.input = json.RawMessage(`{}`)
	}
	t.chunks = append(t.chunks, ai.StreamChunk{ToolBoundary: true},
		ai.StreamChunk{Tool: &ai.ToolEvent{ID: c.id, Name: c.name, Args: c.input}})
}

func (t *translator) end(c *toolCall, ok bool, result string) {
	t.start(c)
	c.ended = true
	t.chunks = append(t.chunks, ai.StreamChunk{Tool: &ai.ToolEvent{ID: c.id, Name: c.name, Done: true, OK: ok, Result: result}})
}

// close ends the calls the agent left open.
func (t *translator) close(reason string) {
	for _, c := range t.calls {
		if !c.ended {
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
