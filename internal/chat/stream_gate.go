package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"watchtower/internal/ai"
)

// StreamGate is the permission gate of a one-shot chat run (`ai query
// --tools chat` on Claude, #2595): the warm session's gate, driven by the
// one-shot client's stream-json hooks (ai.StreamJSONHooks.Gate) instead of
// a session's reader. One StreamGate serves one child.
//
// Failure paths: the child ending (a crash, the run's context cancelled)
// reaches Ended, which expires every card still waiting ("session ended
// before approval") and records every allowed call whose result never came
// as of unknown outcome; this process dying (the Mac quit, a kill) leaves
// the rows open, and the next gate start of the conversation — a warm
// session's first spawn or the next one-shot run — expires them
// (ExpireOrphans; an executing built-in call lands `failed: interrupted`).
type StreamGate struct {
	g *gate
	p *streamGateChild

	mu    sync.Mutex
	write func(string) error // the run's stdin writer; set by the first Control
	ended sync.Once
}

var _ ai.StreamGate = (*StreamGate)(nil)

// NewStreamGate validates opts (as the warm session's gate) for a run of
// turn turnID.
func NewStreamGate(opts GateOptions, turnID string, warn io.Writer) (*StreamGate, error) {
	if warn == nil {
		warn = io.Discard
	}
	g, err := newGate(opts, func() string { return turnID }, warn)
	if err != nil {
		return nil, err
	}
	s := &StreamGate{g: g}
	s.p = &streamGateChild{s: s, writeLock: make(chan struct{}, 1),
		exited: make(chan struct{}), stop: make(chan struct{})}
	return s, nil
}

// ExpireOrphans fails the rows a dead run of this conversation (and any
// stale session) left open; the caller runs it before the child starts.
func (s *StreamGate) ExpireOrphans(ctx context.Context) error {
	return s.g.expireOrphans(ctx)
}

// Control answers one control line of the child: a can_use_tool goes to
// the gate (answered on its own goroutine, through write, possibly after
// the owner's Allow), a withdrawn request stops its wait, any other control
// request gets an error answer.
func (s *StreamGate) Control(line string, write func(string) error) {
	s.mu.Lock()
	if s.write == nil {
		s.write = write
	}
	s.mu.Unlock()
	b := []byte(line)
	if req, ok := parseControlRequest(b); ok {
		s.g.dispatch(s.p, req)
		return
	}
	if id, ok := parseControlCancel(b); ok {
		s.g.withdraw(id)
		return
	}
	if id, subtype, ok := parseOtherControlRequest(b); ok {
		go answerControl(s.p, controlErrorLine(id, fmt.Sprintf("unsupported control request %q", subtype)), s.g.warn)
	}
}

// ToolResult records the outcome of a call the gate let run after the
// owner's Allow.
func (s *StreamGate) ToolResult(toolUseID string, isError bool, text string) {
	s.g.onResult(toolResult{toolUseID: toolUseID, isError: isError, text: text})
}

// Ended runs once the child is gone: every waiting card is expired as a
// session end (no answer is due), every claimed call without a result is
// recorded as of unknown outcome. Later calls do nothing.
func (s *StreamGate) Ended() {
	s.ended.Do(func() {
		close(s.p.exited)
		s.g.halt(true)
		s.g.shutdown()
	})
}

// streamGateChild is the gate's view of the run's child (controlWriter):
// one control answer per write, without its newline (the run's writer adds
// it), serialised by writeLock; exited closes at Ended, stop never does,
// and the run has no event stream.
type streamGateChild struct {
	s         *StreamGate
	writeLock chan struct{} // one slot: serialises the writes
	exited    chan struct{}
	stop      chan struct{}
}

var _ controlWriter = (*streamGateChild)(nil)

func (c *streamGateChild) WriteControl(b []byte) error {
	c.writeLock <- struct{}{}
	defer func() { <-c.writeLock }()
	c.s.mu.Lock()
	write := c.s.write
	c.s.mu.Unlock()
	if write == nil {
		return errors.New("the chat run's input is not open")
	}
	return write(strings.TrimRight(string(b), "\n"))
}

func (c *streamGateChild) Exited() <-chan struct{}   { return c.exited }
func (c *streamGateChild) Released() <-chan struct{} { return c.stop }
func (c *streamGateChild) Events() chan<- Event      { return nil }
