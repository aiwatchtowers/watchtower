package acpkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	acp "github.com/coder/acp-go-sdk"
)

// PermissionGate decides one tool call the agent asks about. Only true with
// a nil error allows it, and only this once; an error or a panic rejects.
//
// ctx ends with the turn: with the ctx of Prompt or of the Conn, the agent's
// answer or exit, or when the agent takes the request back. It has no values
// and no deadline of the ctx of Prompt, and its error is always Canceled.
// Decide returns then; whatever it says is no allow any more. The kit does not
// wait for one that stays, and only the goroutine it runs in is left until it
// returns. The kit sets no time limit of its own.
//
// Decide is called from many goroutines at once, one for each open request. It
// does not hear of a request with the id null: JSON-RPC has no answer to that
// one, and the kit drops it as a notification.
type PermissionGate interface {
	Decide(ctx context.Context, req PermissionRequest) (allow bool, err error)
}

// PermissionRequest is the agent's own claim of what it is about to do, as it
// sent it: nothing checks that the call it runs is this one, or that the
// tool_call update before it said the same. What the agent left out is empty,
// and only the ids are always there. The gate judges what it got: a request
// that does not say what the call does is a reason to refuse it.
type PermissionRequest struct {
	SessionID  string
	ToolCallID string
	Name       string // of the tool; not every agent sends it
	Title      string
	Kind       string
	RawInput   json.RawMessage
	Locations  []Location
	// ToolCall is all of it. What has no field above is only here, such as
	// the content with the diff of an edit.
	ToolCall json.RawMessage
}

// Location is a file the call works on.
type Location struct {
	Path string `json:"path"`
	Line *int   `json:"line"`
}

// permission is one open request of the agent, also one of another method.
type permission struct {
	id      json.RawMessage // as the agent spells it
	key     string
	size    int               // of its line
	refusal *acp.RequestError // the answer to another method
	req     PermissionRequest
	allow   acp.PermissionOptionId
	// reject refuses this one call.
	reject acp.RequestPermissionOutcome

	// Of a request in a running turn only.
	turn   *turn           // nil: rejected whatever happens
	ask    bool            // the gate hears of it
	ctx    context.Context //nolint:containedctx // the gate's: it begins in the pump and ends with takeBack
	cancel context.CancelFunc
}

// admit registers a request of the agent until its answer is written, and
// leaves that to a goroutine. It runs in the pump, in wire order. File system
// and terminal requests were declined at the handshake and are refused with
// everything else unknown.
//
// The error ends the connection: for an id that is open already, or that is
// none, because the agent could take the answer to one request for the answer
// to another; and for an agent that leaves too much open.
func (c *Conn) admit(m message, size int) error {
	key, ok := requestKey(*m.ID)
	if !ok {
		return errors.New("acp agent sent a request whose id is no number or string")
	}
	p := &permission{}
	if ok = m.Method == acp.ClientMethodSessionRequestPermission; ok {
		p, ok = readPermission(m.Params)
	} else {
		p.refusal = acp.NewMethodNotFound(m.Method)
	}
	p.id, p.key, p.size = *m.ID, key, size

	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.open[key] != nil:
		return errors.New("acp agent sent a request with the id of an open one")
	case len(c.open) >= c.maxOpen:
		return fmt.Errorf("the acp agent has more than %d requests open", c.maxOpen)
	}
	c.held += size
	// The limit is that of the turn with the most unread, and all open requests.
	if err := c.tooFar(c.backlog()); err != nil {
		return err
	}
	if t := c.turns[p.req.SessionID]; ok && t != nil && t.open {
		start := startOf(p.req)
		if err := c.enqueue(t, start, len(start)); err != nil {
			return err
		}
		p.turn = t
		p.ctx, p.cancel = context.WithCancel(t.asking) //nolint:gosec // G118: forget calls it
		// A second request for an open call may say something else than the
		// one the gate judges.
		if t.calls[p.req.ToolCallID] == nil {
			t.calls[p.req.ToolCallID] = p
			p.ask = c.gate != nil && p.allow != ""
		}
	}
	if !p.ask {
		p.req = PermissionRequest{SessionID: p.req.SessionID, ToolCallID: p.req.ToolCallID}
	}
	c.open[key] = p
	go c.reply(p)
	return nil
}

// takeBack ends a permission request that the agent does not need any more.
func (c *Conn) takeBack(params json.RawMessage) {
	var back struct {
		ID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &back) != nil || len(back.ID) == 0 {
		return
	}
	key, ok := requestKey(back.ID) // null takes nothing back
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.open[key]; p != nil && p.turn != nil {
		p.cancel()
	}
}

// requestKey is one spelling for all of the same id. A string never has the
// key of a number, and null (that unmarshals into "") has none.
func requestKey(raw json.RawMessage) (string, bool) {
	var s string
	switch {
	case raw[0] == '"' && json.Unmarshal(raw, &s) == nil:
		return `"` + s, true
	case raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9':
		return idKey(string(raw)), true
	}
	return "", false
}

// readPermission reads the params itself: the SDK's type has no name. ok is
// false for a request that is not whole; the options it has are still good to
// reject it.
func readPermission(params json.RawMessage) (p *permission, ok bool) {
	var raw struct {
		SessionID json.RawMessage `json:"sessionId"`
		ToolCall  json.RawMessage `json:"toolCall"`
		Options   json.RawMessage `json:"options"`
	}
	var call struct {
		ToolCallID string          `json:"toolCallId"`
		Name       string          `json:"name"`
		Title      string          `json:"title"`
		Kind       string          `json:"kind"`
		RawInput   json.RawMessage `json:"rawInput"`
		Locations  []Location      `json:"locations"`
	}
	var session string
	ok = json.Unmarshal(params, &raw) == nil &&
		json.Unmarshal(raw.SessionID, &session) == nil &&
		json.Unmarshal(raw.ToolCall, &call) == nil && call.ToolCallID != ""

	p = &permission{reject: acp.NewRequestPermissionOutcomeCancelled()}
	p.req = PermissionRequest{SessionID: session, ToolCallID: call.ToolCallID, Name: call.Name, Title: call.Title,
		Kind: call.Kind, RawInput: call.RawInput, Locations: call.Locations, ToolCall: raw.ToolCall}
	// allow_always and reject_always are never chosen: they would leave a
	// standing rule, and the first one would keep later calls from the gate.
	options := readOptions(raw.Options)
	p.allow = pick(options, acp.PermissionOptionKindAllowOnce)
	if id := pick(options, acp.PermissionOptionKindRejectOnce); id != "" {
		p.reject = acp.NewRequestPermissionOutcomeSelected(id)
	}
	return p, ok
}

type option struct {
	ID   acp.PermissionOptionId   `json:"optionId"`
	Kind acp.PermissionOptionKind `json:"kind"`
}

func readOptions(raw json.RawMessage) []option {
	var each []json.RawMessage
	if json.Unmarshal(raw, &each) != nil {
		return nil
	}
	options := make([]option, len(each))
	for i := range each {
		_ = json.Unmarshal(each[i], &options[i]) // an odd field stays empty, and pick minds that
	}
	return options
}

// pick is the id of the first option of the kind, "" without one. An id that
// an option of another kind has too says nothing.
func pick(options []option, kind acp.PermissionOptionKind) acp.PermissionOptionId {
	kinds := map[acp.PermissionOptionId]acp.PermissionOptionKind{}
	for _, o := range options {
		if k, seen := kinds[o.ID]; seen && k != o.Kind {
			o.Kind = ""
		}
		kinds[o.ID] = o.Kind
	}
	for _, o := range options {
		if o.ID != "" && kinds[o.ID] == kind {
			return o.ID
		}
	}
	return ""
}

// startOf is the update that starts the call in the stream, for an agent that
// leaves it "pending" while it asks. A call that has started stays as it is.
func startOf(req PermissionRequest) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)      // the reader sees the input as it was sent
	_ = enc.Encode(sessionUpdate{ // it was decoded from JSON
		Kind: "tool_call", Status: "in_progress",
		ToolCallID: req.ToolCallID, Name: req.Name, Title: req.Title, RawInput: req.RawInput,
	})
	return b.Bytes()
}

// reply decides p and writes the answer. Whether an allow still counts is
// asked with writing held, right before the write: what waited there until
// its turn was over goes out as cancelled, a reject too. Behind that check
// nothing is taken back: an allow whose write a full pipe holds up reaches an
// agent that reads on, as one that is in the pipe already does.
func (c *Conn) reply(p *permission) {
	allow := p.ask && !c.isOver(p) && c.decide(p)

	c.writing.Lock()
	defer c.writing.Unlock()
	outcome, granted := p.reject, false
	switch {
	case p.turn == nil:
	case c.isOver(p):
		outcome = acp.NewRequestPermissionOutcomeCancelled()
		// The agent hears of session/cancel first: the other way round it
		// could take the outcome for that of one call, and go on.
		if p.turn.ctx.Err() != nil {
			c.tell(p.req.SessionID, p.turn)
		}
	case allow:
		granted = true
		outcome = acp.NewRequestPermissionOutcomeSelected(p.allow)
	}
	c.grant(p.req, granted)
	c.forget(p) // before the write: the agent can be fast
	if p.refusal != nil {
		c.send(map[string]any{"id": p.id, "error": p.refusal})
		return
	}
	c.send(map[string]any{"id": p.id, "result": acp.RequestPermissionResponse{Outcome: outcome}})
}

// grant notes the answer for Spec.MustAsk, before the agent can act on it. The
// last one counts: any that is no allow takes an earlier allow back.
func (c *Conn) grant(req PermissionRequest, allowed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := callKey{session: req.SessionID, call: req.ToolCallID}
	switch {
	case !c.mustAsk:
	case allowed:
		c.granted[key] = false
	default:
		delete(c.granted, key)
	}
}

func (c *Conn) forget(p *permission) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.open, p.key)
	c.held -= p.size
	if p.turn != nil {
		p.cancel()
		// The call stays registered until its last open request is answered:
		// a rejected duplicate that still waits is a request about it.
		if id := p.req.ToolCallID; !c.callOpen(p.turn, id) {
			delete(p.turn.calls, id)
		}
	}
}

// callOpen reports whether a request about the call is open; the caller holds
// the lock.
func (c *Conn) callOpen(t *turn, id string) bool {
	for _, q := range c.open {
		if q.turn == t && q.req.ToolCallID == id {
			return true
		}
	}
	return false
}

// isOver reports whether an allow for p, of a turn, comes too late. The ends
// of the ctx of Prompt and of Start reach p.ctx a moment later.
func (c *Conn) isOver(p *permission) bool {
	return p.ctx.Err() != nil || p.turn.ctx.Err() != nil || c.life.Err() != nil
}

// decide asks the gate, and leaves it alone when its ctx ends first. What it
// logs has no text of the gate's: that can quote the call's input.
func (c *Conn) decide(p *permission) bool {
	said := make(chan bool, 1) // nobody may be left to read it
	go func() {
		allow, failure := false, "ended its goroutine"
		defer func() {
			if r := recover(); r != nil {
				failure = fmt.Sprintf("panicked with a %T", r)
			}
			if failure != "" {
				log.Printf("acp: the permission gate %s: the tool call is rejected", failure)
			}
			said <- allow
		}()
		ok, err := c.gate.Decide(p.ctx, p.req)
		failure = ""
		switch {
		case err == nil:
			allow = ok
		case p.ctx.Err() != nil: // it was told to leave
		case errors.Is(err, context.DeadlineExceeded):
			failure = "timed out"
		default:
			failure = fmt.Sprintf("failed with a %T", err)
		}
	}()
	select {
	case allow := <-said:
		return allow
	case <-p.ctx.Done():
		return false
	}
}
