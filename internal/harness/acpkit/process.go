// Package acpkit runs a coding agent that speaks the Agent Client Protocol
// (JSON-RPC over the child's stdio): one agent process per Conn, in its own
// process group. It knows no agent by name; a harness module gives it the
// command and types the agent's own errors.
package acpkit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"watchtower/internal/providers"
)

const (
	defaultGrace = 2 * time.Second

	// maxLine bounds one JSON-RPC line from the agent. Images travel inside a
	// line as base64: a 5 MiB image, the largest a chat takes, is 6.7 MiB
	// there. It stays under the SDK's own 10 MiB, past which the SDK drops
	// the connection without the text.
	maxLine = 8 << 20

	// maxQueuedUpdates keeps the updates waiting for their handler under the
	// 1024 at which the SDK gives the connection up: a burst waits in the
	// agent's stdout pipe instead.
	maxQueuedUpdates = 512

	// Agent text in an error: what is kept of stderr, and what is shown of
	// any text once the secrets are out.
	keptText  = 8 << 10
	shownText = 2 << 10
)

// ErrClosed is what a call on a closed Conn returns.
var ErrClosed = errors.New("acp: connection closed")

var errExited = errors.New("acp agent exited")

// Spec is how to run one agent process.
type Spec struct {
	Argv []string
	// Env is the agent's environment; nil is this process's own.
	Env []string
	Dir string
	// MCPServers go to every session of the process.
	MCPServers []MCPServer
	// Gate is not consulted yet: every permission request is rejected.
	Gate PermissionGate
	// Grace is how long the agent gets to finish on its own where the kit
	// waits for it: to exit once it closed its pipes, to read a cancelled
	// request, and a process that left the group to let the pipes go. 0 is
	// the default.
	Grace time.Duration
}

// PermissionGate decides one tool call of the agent.
type PermissionGate interface {
	Decide(ctx context.Context, req PermissionRequest) (allow bool, err error)
}

// PermissionRequest is the tool call the agent asks about.
type PermissionRequest struct{}

// RPCError is the agent's own JSON-RPC error, for the module to type. Its
// fields are as the agent sent them and can echo a secret; Error() is safe
// to show.
type RPCError struct {
	Code    int
	Message string
	Data    json.RawMessage

	text string // Message without secrets, bounded
}

func (e *RPCError) Error() string { return fmt.Sprintf("acp error %d: %s", e.Code, e.text) }

// Conn is one agent process. It serves one chat.
//
// Every way out ends in supervise: the process group is SIGKILLed, the agent
// reaped and the pipes closed before done closes. When this process itself
// is SIGKILLed nothing here runs: the agent then only sees its stdin end
// (no other process holds the write end, it is close-on-exec), and a child
// of the agent that ignores that outlives it.
type Conn struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	stderr *os.File
	errOut tail
	rpc    *acp.Connection
	slots  chan struct{} // one per session/update not handled yet
	grace  time.Duration
	mcp    []MCPServer
	http   bool // the agent takes http MCP servers

	ending chan struct{} // the connection is over; the agent may still run
	kill   chan struct{} // the agent must not be waited for
	done   chan struct{} // everything is gone; reason and state are final
	state  *os.ProcessState

	mu      sync.Mutex
	reason  error // the first one wins
	secrets []string
}

// Start runs the agent and shakes hands. ctx is the life of the process, not
// only of the handshake: its end closes the Conn.
func Start(ctx context.Context, s Spec) (*Conn, error) {
	if len(s.Argv) == 0 {
		return nil, errors.New("acp: no agent command")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := &Conn{
		grace:  s.Grace,
		mcp:    s.MCPServers,
		slots:  make(chan struct{}, maxQueuedUpdates),
		ending: make(chan struct{}),
		kill:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	if c.grace <= 0 {
		c.grace = defaultGrace
	}
	if err := c.spawn(s); err != nil {
		return nil, fmt.Errorf("starting the acp agent: %w", err)
	}

	toSDK, fromAgent := io.Pipe()
	c.rpc = acp.NewConnection(c.handle, agentStdin{c}, toSDK)
	c.rpc.SetLogger(slog.New(slog.DiscardHandler)) // it logs raw agent lines
	var readers sync.WaitGroup
	readers.Go(func() { c.pump(fromAgent) })
	readers.Go(func() { _, _ = io.Copy(&c.errOut, c.stderr) })
	unwatch := context.AfterFunc(ctx, func() { c.stop(fmt.Errorf("acp agent stopped: %w", ctx.Err())) })
	go func() {
		c.supervise(&readers)
		unwatch()
		close(c.done)
	}()

	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// spawn starts the agent as the leader of its own process group. The pipes
// are plain files, so nothing but this package waits on them.
func (c *Conn) spawn(s Spec) error {
	c.cmd = exec.Command(s.Argv[0], s.Argv[1:]...)
	c.cmd.Env, c.cmd.Dir = s.Env, s.Dir
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	for _, kv := range c.cmd.Environ() {
		_, v, _ := strings.Cut(kv, "=")
		c.addSecret(v)
	}

	var files []*os.File
	closeAll := func(fs []*os.File) {
		for _, f := range fs {
			f.Close()
		}
	}
	for range 3 {
		r, w, err := os.Pipe()
		if err != nil {
			closeAll(files)
			return err
		}
		files = append(files, r, w)
	}
	c.cmd.Stdin, c.stdin = files[0], files[1]
	c.stdout, c.cmd.Stdout = files[2], files[3]
	c.stderr, c.cmd.Stderr = files[4], files[5]
	if err := c.cmd.Start(); err != nil {
		closeAll(files)
		return err
	}
	closeAll([]*os.File{files[0], files[3], files[5]}) // the agent has its own
	return nil
}

func (c *Conn) initialize(ctx context.Context) error {
	raw, err := c.call(ctx, acp.AgentMethodInitialize, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber, // no client capabilities: no fs, no terminal
	})
	if err != nil {
		return err
	}
	var res acp.InitializeResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		return c.badAnswer(acp.AgentMethodInitialize, raw)
	}
	if res.ProtocolVersion != acp.ProtocolVersionNumber {
		return transportError(fmt.Errorf("acp agent speaks protocol %d, not %d: %s",
			res.ProtocolVersion, acp.ProtocolVersionNumber, c.head(raw)))
	}
	c.http = res.AgentCapabilities.McpCapabilities.Http
	return nil
}

// Close kills the agent's process group and returns once it is gone. It can
// be called any number of times, from any goroutine; calls in flight return
// ErrClosed. The error is always nil.
func (c *Conn) Close() error {
	c.stop(ErrClosed)
	<-c.done
	return nil
}

// stop ends the connection for reason and kills the agent.
func (c *Conn) stop(reason error) {
	c.setReason(reason)
	c.mu.Lock()
	defer c.mu.Unlock()
	closeOnce(c.ending)
	closeOnce(c.kill)
}

// leaving ends the connection of an agent that closed a pipe: it is on its
// way out, and its exit status is worth the grace.
func (c *Conn) leaving() {
	c.mu.Lock()
	defer c.mu.Unlock()
	closeOnce(c.ending)
}

func (c *Conn) setReason(reason error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason == nil {
		c.reason = reason
	}
}

// closeOnce closes ch unless it is closed; the caller holds the lock.
func closeOnce(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

// supervise returns once the agent, its group and the readers are gone.
func (c *Conn) supervise(readers *sync.WaitGroup) {
	exited := make(chan struct{})
	go func() {
		c.state, _ = c.cmd.Process.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-c.kill:
	case <-c.ending:
		select {
		case <-exited:
		case <-c.kill:
		case <-time.After(c.grace):
		}
	}
	// The leader's pid is the group id. It stays taken while a child of the
	// agent lives, so after the leader's own exit this reaches them too;
	// with none left there is nobody to signal.
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-exited
	c.stdin.Close()

	drained := make(chan struct{})
	go func() {
		readers.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(c.grace):
		// A process that left the group holds the pipes, or an update
		// handler is stuck.
		c.stop(errExited)
		c.stdout.Close()
		c.stderr.Close()
		<-drained
	}
	c.stdout.Close()
	c.stderr.Close()
	<-c.rpc.Done()
}

// message is what the SDK decodes a line into: a line it would log and skip,
// leaving the caller waiting, must fail here.
type message struct {
	JSONRPC string            `json:"jsonrpc"`
	ID      *json.RawMessage  `json:"id"`
	Method  string            `json:"method"`
	Params  json.RawMessage   `json:"params"`
	Result  json.RawMessage   `json:"result"`
	Error   *acp.RequestError `json:"error"`
}

func parseMessage(line []byte) (message, error) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		return m, err
	}
	switch {
	case m.JSONRPC != "2.0":
		return m, errors.New("not a JSON-RPC 2.0 message")
	case m.Method == "" && m.ID == nil:
		return m, errors.New("neither id nor method")
	case m.Method == "" && m.Result == nil && m.Error == nil:
		return m, errors.New("neither result nor error")
	}
	return m, nil
}

// pump hands the agent's stdout to the SDK line by line, checked and
// bounded. The first bad line ends the connection.
func (c *Conn) pump(sdk *io.PipeWriter) {
	defer func() { _ = sdk.Close() }()
	r := bufio.NewReader(c.stdout)
	for {
		line, err := readLine(r)
		if errors.Is(err, bufio.ErrTooLong) {
			c.stop(fmt.Errorf("acp agent sent a line over %d MiB: %s", maxLine>>20, c.head(line)))
			return
		}
		if len(bytes.TrimSpace(line)) > 0 {
			m, bad := parseMessage(line)
			switch {
			case bad != nil && err != nil: // cut short by the exit
				c.setReason(fmt.Errorf("%w in the middle of a line: %s", errExited, c.head(line)))
			case bad != nil:
				c.stop(fmt.Errorf("acp agent sent bad JSON-RPC (%w): %s", bad, c.head(line)))
				return
			case !c.forward(sdk, m, line):
				return
			}
		}
		if err != nil {
			c.setReason(errExited)
			c.leaving()
			return
		}
	}
}

// forward gives one line to the SDK; false when the connection is over.
func (c *Conn) forward(sdk *io.PipeWriter, m message, line []byte) bool {
	if m.Method == acp.ClientMethodSessionUpdate {
		select {
		case c.slots <- struct{}{}:
		case <-c.kill:
			return false
		}
	} else if m.Method != "" && m.ID == nil && m.Method != "$/cancel_request" {
		return true // a notification nobody handles
	}
	_, err := sdk.Write(line)
	return err == nil
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxLine {
			return line, bufio.ErrTooLong
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// agentStdin is the agent's stdin for the SDK.
type agentStdin struct{ c *Conn }

func (w agentStdin) Write(p []byte) (int, error) {
	n, err := w.c.stdin.Write(p)
	if err != nil {
		w.c.leaving()
	}
	return n, err
}

// handle answers the agent. File system and terminal requests were declined
// at the handshake and are refused here with everything else unknown.
func (c *Conn) handle(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	switch method {
	case acp.ClientMethodSessionUpdate:
		<-c.slots
		return nil, nil
	case acp.ClientMethodSessionRequestPermission:
		var req acp.RequestPermissionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, acp.NewInvalidParams(nil)
		}
		return acp.RequestPermissionResponse{Outcome: rejection(req.Options)}, nil
	}
	return nil, acp.NewMethodNotFound(method)
}

// rejection refuses this one call. reject_always would leave a standing rule
// nobody asked for, so without reject_once the request is cancelled.
func rejection(options []acp.PermissionOption) acp.RequestPermissionOutcome {
	for _, o := range options {
		if o.Kind == acp.PermissionOptionKindRejectOnce {
			return acp.NewRequestPermissionOutcomeSelected(o.OptionId)
		}
	}
	return acp.NewRequestPermissionOutcomeCancelled()
}

// call sends one request and returns the raw result, ctx's error, the
// agent's *RPCError, or why the connection ended.
func (c *Conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	var err error
	answered := make(chan struct{})
	go func() {
		raw, err = acp.SendRequest[json.RawMessage](c.rpc, ctx, method, params)
		close(answered)
	}()
	select {
	case <-answered:
	case <-ctx.Done():
		// The SDK returns at once, unless it is still writing to an agent
		// that stopped reading. Half a line in the pipe ends the connection.
		select {
		case <-answered:
		case <-time.After(c.grace):
			c.stop(errors.New("acp agent stopped reading its input"))
			<-answered
		}
	}
	if err == nil {
		return raw, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("acp %s: %w", method, ctx.Err())
	}
	var rpcErr *acp.RequestError
	if !errors.As(err, &rpcErr) {
		return nil, fmt.Errorf("acp %s: %w", method, err)
	}
	// The SDK reports a lost connection as an internal error; any other code
	// is the agent's answer, even when it exited right after.
	if rpcErr.Code == acp.NewInternalError(nil).Code {
		select {
		case <-c.ending:
			return nil, c.failure()
		default:
		}
	}
	return nil, &RPCError{Code: rpcErr.Code, Message: rpcErr.Message, Data: rpcErr.Data, text: c.head([]byte(rpcErr.Message))}
}

// failure waits for the end of the agent and says why it came.
func (c *Conn) failure() error {
	<-c.done
	c.mu.Lock()
	reason := c.reason
	c.mu.Unlock()
	if errors.Is(reason, ErrClosed) || errors.Is(reason, context.Canceled) || errors.Is(reason, context.DeadlineExceeded) {
		return reason
	}
	if errors.Is(reason, errExited) {
		reason = fmt.Errorf("%w (%s)", reason, c.state)
	}
	if out := c.errOut.text(c.redact); out != "" {
		reason = fmt.Errorf("%w; stderr: %s", reason, out)
	}
	return transportError(reason)
}

func (c *Conn) badAnswer(method string, raw []byte) error {
	return transportError(fmt.Errorf("acp agent answered %s with something else: %s", method, c.head(raw)))
}

// transportError types err; the module that knows its id fills Provider.
func transportError(err error) error { return providers.WithFailure("", providers.Transport, err) }

// minSecret leaves short values ("1", "true") in the text: they hide
// nothing and would tear every message apart.
const minSecret = 6

// addSecret keeps v out of every error text, also as JSON writes it.
func (c *Conn) addSecret(v string) {
	if len(v) < minSecret {
		return
	}
	var quoted bytes.Buffer
	enc := json.NewEncoder(&quoted)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range []string{v, strings.Trim(strings.TrimSpace(quoted.String()), `"`)} {
		if !slices.Contains(c.secrets, s) {
			c.secrets = append(c.secrets, s)
		}
	}
	// Longest first: a secret inside another must not leave its rest.
	slices.SortStableFunc(c.secrets, func(a, b string) int { return len(b) - len(a) })
}

func (c *Conn) redact(s string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.secrets {
		s = strings.ReplaceAll(s, v, "[redacted]")
	}
	return s
}

// head is the start of raw agent text, safe for an error.
func (c *Conn) head(raw []byte) string {
	s := c.redact(string(raw))
	return strings.ToValidUTF8(strings.TrimSpace(s[:min(len(s), shownText)]), "")
}

// tail keeps the last keptText bytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p[max(0, len(p)-keptText):]...)
	if over := len(t.buf) - keptText; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// text is the end of what was written, safe for an error.
func (t *tail) text(redact func(string) string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	kept := string(t.buf)
	if len(kept) == keptText { // its first line may start inside a secret
		if _, rest, ok := strings.Cut(kept, "\n"); ok {
			kept = rest
		}
	}
	s := redact(kept)
	return strings.ToValidUTF8(strings.TrimSpace(s[max(0, len(s)-shownText):]), "")
}
