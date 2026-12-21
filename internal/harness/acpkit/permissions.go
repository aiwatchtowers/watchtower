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
// answer or exit, or when the agent takes the request back. Decide returns
// then; whatever it says is no allow any more. The kit does not wait for one
// that stays, and only the goroutine it runs in is left until it returns. The
// kit sets no time limit of its own.
//
// Decide is called from many goroutines at once, one for each open request.
type PermissionGate interface {
	Decide(ctx context.Context, req PermissionRequest) (allow bool, err error)
}

// PermissionRequest is the agent's own claim of what it is about to do, as it
// sent it: nothing checks that the call it runs is this one. What the agent
// left out is empty; only the ids are always there.
type PermissionRequest struct {
	SessionID  string
	ToolCallID string
	Name       string // of the tool; not every agent sends it
	Title      string
	Kind       string
	RawInput   json.RawMessage
	Locations  []Location
}

// Location is a file the call works on.
type Location struct {
	Path string `json:"path"`
	Line *int   `json:"line"`
}

// permission is one open permission request of the agent.
type permission struct {
	req   PermissionRequest
	turn  *turn // nil: rejected whatever happens
	ask   bool  // the gate hears of it
	allow acp.PermissionOptionId
	// reject refuses this one call.
	reject acp.RequestPermissionOutcome

	// allowed is the SDK's ctx of the request once an allow is on its way,
	// under Conn.mu.
	allowed context.Context //nolint:containedctx // only asked whether it is over, when the allow is written
}

// admit registers a request of the agent until its answer is written, and
// returns the line for the SDK. It runs in the pump, in wire order, so that a
// request behind the turn's answer cannot meet the next turn. The SDK's
// handler does not learn the id of a request, so a permission request
// carries its key in place of its params.
//
// An id that is open already, or that is none, ends the connection: the
// agent could take the answer to one request for the answer to another.
func (c *Conn) admit(m message, line []byte) ([]byte, error) {
	key, ok := requestKey(*m.ID)
	if !ok {
		return nil, errors.New("acp agent sent a request whose id is no number or string")
	}
	var p *permission // stays nil for a request that handle refuses
	var err error
	if m.Method == acp.ClientMethodSessionRequestPermission {
		p, ok = readPermission(m.Params)
		if line, err = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "method": m.Method, "params": key}); err != nil {
			return nil, err
		}
		line = append(line, '\n')
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, open := c.open[key]; open {
		return nil, errors.New("acp agent sent a request with the id of an open one")
	}
	if p != nil && ok {
		if t := c.turns[p.req.SessionID]; t != nil && t.open {
			p.turn = t
			// A second request for an open call may say something else than
			// the one the gate judges.
			p.ask = c.gate != nil && p.allow != "" && !c.isAsked(t, p.req.ToolCallID)
			if err := c.enqueue(t, startOf(p.req), len(m.Params)); err != nil {
				return nil, err
			}
		}
	}
	c.open[key] = p
	return line, nil
}

// isAsked reports an open request for the call; the caller holds the lock.
func (c *Conn) isAsked(t *turn, call string) bool {
	for _, p := range c.open {
		if p != nil && p.turn == t && p.req.ToolCallID == call {
			return true
		}
	}
	return false
}

// requestKey is one spelling for all of the same id. A string never has the
// key of a number.
func requestKey(raw json.RawMessage) (string, bool) {
	var s string
	switch {
	case json.Unmarshal(raw, &s) == nil:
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
		Kind: call.Kind, RawInput: call.RawInput, Locations: call.Locations}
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

// permission answers the request with this key. ctx is the SDK's: it ends
// with the connection, or when the agent takes the request back.
func (c *Conn) permission(ctx context.Context, key string) acp.RequestPermissionOutcome {
	c.mu.Lock()
	p := c.open[key]
	c.mu.Unlock()
	if p.turn == nil {
		return p.reject
	}
	allow := p.ask && !c.isOver(ctx, p.turn) && c.decide(ctx, p)

	c.mu.Lock()
	over := c.isOver(ctx, p.turn)
	if allow && !over {
		p.allowed = ctx
	}
	c.mu.Unlock()
	switch {
	case over:
		// The agent hears of session/cancel first: the other way round it
		// could take the outcome for that of one call, and go on.
		if p.turn.ctx.Err() != nil {
			select {
			case <-p.turn.told:
			case <-ctx.Done():
			case <-c.life.Done():
			}
		}
		return acp.NewRequestPermissionOutcomeCancelled()
	case allow:
		return acp.NewRequestPermissionOutcomeSelected(p.allow)
	}
	return p.reject
}

// isOver reports whether an allow for a request of t comes too late.
func (c *Conn) isOver(ctx context.Context, t *turn) bool {
	return ctx.Err() != nil || t.ctx.Err() != nil || t.asking.Err() != nil || c.life.Err() != nil
}

// decide asks the gate, and leaves it alone when ctx, the turn or the Conn
// ends first. What it logs has no text of the gate's: that can quote the
// call's input.
func (c *Conn) decide(ctx context.Context, p *permission) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(p.turn.asking, cancel)()
	defer context.AfterFunc(c.life, cancel)()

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
		ok, err := c.gate.Decide(ctx, p.req)
		failure = ""
		switch {
		case err == nil:
			allow = ok
		case ctx.Err() != nil: // it was told to leave
		case errors.Is(err, context.DeadlineExceeded):
			failure = "timed out"
		default:
			failure = fmt.Sprintf("failed with a %T", err)
		}
	}()
	select {
	case allow := <-said:
		return allow
	case <-ctx.Done():
		return false
	}
}

// answering ends the request that the response m, encoded in line, answers,
// and returns the line to write. An allow can have waited for its place in
// the agent's stdin until its turn was over: it is a cancelled then.
func (c *Conn) answering(m message, line []byte) []byte {
	key, _ := requestKey(*m.ID)
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.open[key]
	delete(c.open, key) // before the write: the agent can be fast
	if p == nil || p.allowed == nil || !c.isOver(p.allowed, p.turn) {
		return line
	}
	canceled, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, // both encode always
		"result": acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}})
	return append(canceled, '\n')
}
