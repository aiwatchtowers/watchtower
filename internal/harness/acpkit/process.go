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
	"log"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

	// defaultMaxUnread bounds the bytes of updates in memory that wait for
	// the consumer of one turn, together with all open requests of the agent.
	defaultMaxUnread = 64 << 20
	// defaultMaxOpen bounds the agent's requests that wait for their answer.
	// A burst of more than that ends the Conn also for an agent that reads
	// its answers: the pump can outrun the replies. Accepted.
	defaultMaxOpen = 64

	// Agent text in an error: what is kept of stderr, and what is shown of
	// any text once the secrets are out.
	keptText  = 8 << 10
	shownText = 2 << 10
)

// ErrClosed is what a call on a closed Conn returns.
var ErrClosed = errors.New("acp: connection closed")

var (
	errExited  = errors.New("acp agent exited")
	errDropped = errors.New("the acp connection broke off")
)

// Spec is how to run one agent process.
type Spec struct {
	Argv []string
	// Env is the agent's environment; nil is this process's own.
	Env []string
	// Secrets are taken out of the agent's text, besides those that the names
	// in Env tell of.
	Secrets []string
	Dir     string
	// MCPServers go to every session of the process.
	MCPServers []MCPServer
	// Gate is asked about every tool call the agent asks about. Without one
	// they are all rejected.
	Gate PermissionGate
	// Tools says which tools the agent may use at all; nil allows all. The
	// first sign of any other (a tool call, an update of one, a permission
	// request; one without a name counts as another) kills the agent's process
	// group and ends the Conn with ErrToolRefused. This is a second line behind
	// the agent's own configuration: it limits the damage, it does not prevent
	// it, because the agent can have run the tool by the time it tells of it.
	// Called from one goroutine at a time.
	Tools func(name string) bool
	// MustAsk is for an agent that has to ask before it runs any tool: one
	// that tells of a call that ran (it completed, or has output) without an
	// allow of Gate for its id is killed as with Tools, again a second line.
	// The last answer about an id counts, and "failed" ends its allow.
	// Output is rawOutput, or content of a call that is not "pending"; a diff
	// is none, it can be the preview of an edit that asks.
	// "in_progress" is no sign of it: an agent can say so while it asks. Nor
	// is "failed": a call that was rejected or had a bad input ends so too, and
	// the kit cannot tell it from one that ran unasked and failed.
	MustAsk bool
	// Grace is how long the agent gets to finish on its own where the kit
	// waits for it: to exit once it closed its pipes, to read a cancelled
	// request, to end a cancelled turn, and a process that left the group to
	// let the pipes go. It is also how long a consumer gets for the rest of
	// a turn after a cancel or a Close. 0 is the default.
	Grace time.Duration
}

// ErrToolRefused is in the error of a call whose agent was killed for a tool
// that Spec.Tools or Spec.MustAsk does not allow. It is no crash: a new Conn would do the same.
var ErrToolRefused = errors.New("the agent used a tool it may not use")

// RPCError is the agent's own JSON-RPC error, for the module to type. Its
// fields are as the agent sent them and can echo a secret; Error() is safe
// to show.
type RPCError struct {
	Code    int
	Message string
	Data    json.RawMessage

	text   string // Message without secrets, bounded
	redact func(string) string
}

// Redact takes the secrets the agent was given out of text, a decoded piece
// of Data, as Error does for the Message. Nothing is known for an RPCError the
// kit did not make.
func (e *RPCError) Redact(text string) string {
	if e.redact == nil {
		return text
	}
	return e.redact(text)
}

func (e *RPCError) Error() string { return fmt.Sprintf("acp error %d: %s", e.Code, e.text) }

// Conn is one agent process. It serves one chat.
//
// Every way out ends in supervise: the process group is SIGKILLed, the agent
// reaped and the pipes closed before done closes. When this process itself
// is SIGKILLed nothing here runs: the agent then only sees its stdin end
// (no other process holds the write end, it is close-on-exec), and a child
// of the agent that ignores that outlives it.
//
// The caller always calls Close, also after the agent is gone: Close is what
// releases the Conn's context, a child of the ctx of Start.
type Conn struct {
	cmd     *exec.Cmd
	stdin   *os.File
	stdout  *os.File
	stderr  *os.File
	errOut  tail
	rpc     *acp.Connection
	toSDK   *io.PipeWriter // the agent's lines for rpc
	grace   time.Duration
	mcp     []MCPServer
	gate    PermissionGate
	tools   func(name string) bool
	mustAsk bool
	vetted  map[callKey]bool // the tool calls that tools allowed; the pump's own
	// granted are the calls the gate allowed, true once they completed. An
	// entry stays until its id is used anew: an agent can say it twice.
	granted map[callKey]bool
	http    bool // the agent takes http MCP servers
	// deletes: the agent advertises session/delete.
	deletes bool
	// What the agent takes in a prompt.
	prompts acp.PromptCapabilities

	signalGroup func(pid int)
	after       func(time.Duration) <-chan time.Time // the waits of Prompt

	ending context.Context // over with the connection; the agent may still run
	end    context.CancelFunc
	kill   chan struct{} // the agent must not be waited for
	done   chan struct{} // everything is gone; reason and state are final
	// life ends when the host is done with the Conn, by Close (ErrClosed is
	// the cause) or with the ctx of Start; the agent can be gone long before.
	life    context.Context
	release context.CancelCauseFunc

	state *os.ProcessState

	secrets redactor

	// writing is held for one line to the agent, also while a full pipe holds
	// that up: never by the pump, and never with mu held.
	writing sync.Mutex
	sending chan *pending // the call whose request is written next

	mu        sync.Mutex
	reason    error                  // the first one wins
	asked     map[string]*pending    // by idKey, until call returns
	turns     map[string]*turn       // by session id, while its Prompt runs
	open      map[string]*permission // the agent's requests by requestKey, until they are answered
	held      int                    // the bytes of their lines
	maxUnread int
	maxOpen   int

	ignored atomic.Int64
}

// pending is a call in flight. The pump leaves the answer here before the
// SDK sees it: when the agent exits right behind its answer, the SDK may
// report the lost connection instead.
type pending struct {
	answer *message

	// Of a prompt only.
	turn    *turn         // open from the request to the answer
	written chan struct{} // closed when the request has left, or failed to
	sent    bool          // some of the request has left; under Conn.mu
}

// Start runs the agent and shakes hands. ctx is the whole life of the
// process, not only of the handshake: its end closes the Conn. Nothing else
// bounds the handshake, so a caller that will not wait for a silent agent
// cancels ctx. The caller must call Close on the Conn it gets, also after the
// agent is gone: only Close releases the context the Conn derives from ctx.
func Start(ctx context.Context, s Spec) (*Conn, error) {
	c := newConn(s)
	if err := c.run(ctx, s); err != nil {
		return nil, err
	}
	return c, nil
}

func newConn(s Spec) *Conn {
	c := &Conn{
		after:       time.After,
		grace:       s.Grace,
		mcp:         s.MCPServers,
		gate:        s.Gate,
		tools:       s.Tools,
		mustAsk:     s.MustAsk,
		vetted:      map[callKey]bool{},
		granted:     map[callKey]bool{},
		sending:     make(chan *pending, 1),
		asked:       map[string]*pending{},
		kill:        make(chan struct{}),
		done:        make(chan struct{}),
		turns:       map[string]*turn{},
		open:        map[string]*permission{},
		maxUnread:   defaultMaxUnread,
		maxOpen:     defaultMaxOpen,
		signalGroup: func(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }, // ESRCH: nobody left
	}
	c.ending, c.end = context.WithCancel(context.Background())
	if c.grace <= 0 {
		c.grace = defaultGrace
	}
	return c
}

func (c *Conn) run(ctx context.Context, s Spec) error {
	if len(s.Argv) == 0 {
		return errors.New("acp: no agent command")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.spawn(s); err != nil {
		return fmt.Errorf("starting the acp agent: %w", err)
	}

	c.life, c.release = context.WithCancelCause(ctx)
	fromAgent, toSDK := io.Pipe()
	c.toSDK = toSDK
	c.rpc = acp.NewConnection(nil, agentStdin{c}, fromAgent)
	c.rpc.SetLogger(slog.New(slog.DiscardHandler)) // it logs raw agent lines
	var readers sync.WaitGroup
	readers.Go(func() { c.pump() })
	go func() {
		<-c.rpc.Done()
		c.setReason(errDropped) // there is one already, unless the SDK gave up by itself
		select {
		case <-c.ending.Done():
		default: // the agent does not know
			c.stop(errDropped)
		}
		_ = fromAgent.Close() // the pump may be writing to it
	}()
	readers.Go(func() { _, _ = io.Copy(&c.errOut, c.stderr) })
	unwatch := context.AfterFunc(ctx, func() { c.stop(fmt.Errorf("acp agent stopped: %w", ctx.Err())) })
	go func() {
		c.supervise(&readers)
		unwatch()
		close(c.done)
	}()

	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		return err
	}
	return nil
}

// spawn starts the agent as the leader of its own process group. The pipes
// are plain files, so nothing but this package waits on them.
func (c *Conn) spawn(s Spec) error {
	c.cmd = exec.Command(s.Argv[0], s.Argv[1:]...)
	c.cmd.Env, c.cmd.Dir = s.Env, s.Dir
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	for _, kv := range c.cmd.Environ() {
		c.secrets.addEnv(kv)
	}
	for _, v := range s.Secrets {
		c.secrets.addCredential(v)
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
	c.deletes = res.AgentCapabilities.SessionCapabilities.Delete != nil
	c.prompts = res.AgentCapabilities.PromptCapabilities
	return nil
}

// Close kills the agent's process group and returns once it is gone. It can
// be called any number of times, from any goroutine; calls in flight return
// ErrClosed. The error is always nil.
func (c *Conn) Close() error {
	c.stop(ErrClosed)
	c.release(ErrClosed)
	<-c.done
	return nil
}

// Alive reports whether the Conn still takes calls: false from the moment the
// agent is lost, killed or closed. It is a snapshot; an agent can die right
// behind a true, and the next call then says so.
func (c *Conn) Alive() bool { return c.ending.Err() == nil && c.life.Err() == nil }

// stop ends the connection for reason and kills the agent.
func (c *Conn) stop(reason error) {
	c.setReason(reason)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.end()
	closeOnce(c.kill)
}

// leaving ends the connection of an agent that closed a pipe: it is on its
// way out, and its exit status is worth the grace.
func (c *Conn) leaving() { c.end() }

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
		if err := waitExit(c.cmd.Process.Pid); err != nil {
			c.stop(fmt.Errorf("watching the acp agent: %w", err))
		}
		close(exited)
	}()
	select {
	case <-exited:
	case <-c.kill:
	case <-c.ending.Done():
		select {
		case <-exited:
		case <-c.kill:
		case <-time.After(c.grace):
		}
	}
	// The leader's pid is the group id, and only the leader not being reaped
	// yet keeps it from going to somebody else: signal first.
	c.signalGroup(c.cmd.Process.Pid)
	<-exited
	// Again: on macOS the first can miss a child that is being forked at that
	// moment. A process of the group that itself forks right now can still get
	// one past this; after the reap nobody may be signalled any more.
	c.signalGroup(c.cmd.Process.Pid)
	c.state, _ = c.cmd.Process.Wait()
	c.stdin.Close()

	drained := make(chan struct{})
	go func() {
		readers.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(c.grace):
		// A process that left the group holds the pipes.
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
	case m.Method == "" && !strings.ContainsRune(`"-0123456789`, rune((*m.ID)[0])):
		return m, errors.New("the response id is no number or string")
	}
	return m, nil
}

// pump hands the agent's stdout to the SDK line by line, checked and
// bounded. The first bad line ends the connection. It waits for nobody but
// the agent: an update goes to its turn's memory, and the SDK takes a line at
// once.
func (c *Conn) pump() {
	defer func() { _ = c.toSDK.Close() }()
	r := bufio.NewReader(c.stdout)
	for {
		line, err := readLine(r)
		if errors.Is(err, bufio.ErrTooLong) {
			c.stop(fmt.Errorf("acp agent sent a line over %d MiB: %s", maxLine>>20, c.headOf(line, true)))
			return
		}
		if len(bytes.TrimSpace(line)) > 0 {
			m, bad := parseMessage(line)
			switch {
			case bad != nil && err != nil: // cut short by the exit
				c.setReason(fmt.Errorf("%w in the middle of a line: %s", errExited, c.headOf(line, true)))
			case bad != nil:
				c.stop(fmt.Errorf("acp agent sent bad JSON-RPC (%w): %s", bad, c.head(line)))
				return
			case m.Method == "":
				c.answered(m)
				if _, err := c.toSDK.Write(line); err != nil {
					return
				}
			case !c.forward(m, line):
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

// idKey is one spelling for all of the same number (2, 2.0, 2e0), as the SDK
// compares ids. Our own ids are numbers, so a string is never one of them.
func idKey(raw string) string {
	mantissa, exp, scientific := strings.Cut(strings.ToLower(raw), "e")
	mantissa, minus := strings.CutPrefix(mantissa, "-")
	whole, frac, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return "0"
	}
	e := 0
	if scientific {
		var err error
		if e, err = strconv.Atoi(exp); err != nil {
			return raw // a string, or out of all range
		}
	}
	short := strings.TrimRight(digits, "0")
	key := fmt.Sprintf("%se%d", short, e-len(frac)+len(digits)-len(short))
	if minus {
		key = "-" + key
	}
	return key
}

// answered leaves a response with the call that waits for it.
func (c *Conn) answered(m message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.asked[idKey(string(*m.ID))]; p != nil && p.answer == nil {
		p.answer = &m
		if p.turn != nil {
			p.turn.open = false
			p.turn.late = p.turn.ctx.Err() != nil
			p.turn.unasking()
		}
	}
}

// forward gives an update to its turn and takes in a request; false when the
// connection is over. The turn is chosen here, in wire order, so an update
// or a request behind the answer cannot meet the next prompt. The SDK gets
// none of it: it gives the connection up at 1024 notifications in its queue,
// and it cannot order the answers with session/cancel.
func (c *Conn) forward(m message, line []byte) bool {
	err := c.vet(m)
	switch {
	case err != nil:
	case m.ID != nil:
		err = c.admit(m, len(line))
	case m.Method == acp.ClientMethodSessionUpdate:
		err = c.claim(m.Params, len(line))
	case m.Method == "$/cancel_request":
		c.takeBack(m.Params)
	}
	if err != nil {
		c.stop(err)
	}
	return err == nil
}

// callKey names a tool call: an agent may use an id again in another session.
type callKey struct{ session, call string }

// toolUse is what an update or a permission request says of a tool call. The
// fields that decide are raw: a value of another type is no missing one.
type toolUse struct {
	Kind    json.RawMessage `json:"sessionUpdate"`
	ID      string          `json:"toolCallId"`
	Name    json.RawMessage `json:"name"`
	Status  json.RawMessage `json:"status"`
	Output  json.RawMessage `json:"rawOutput"`
	Content json.RawMessage `json:"content"`
}

// hasResult reports whether an update with that status shows what the call
// gave (Spec.MustAsk). A new call without a status is pending.
func (u toolUse) hasResult(kind, status string) bool {
	switch {
	case given(u.Output):
		return true
	case !given(u.Content), status == "pending", status == "" && kind == "tool_call":
		return false
	}
	var parts []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(u.Content, &parts) != nil {
		return true
	}
	for _, p := range parts {
		if p.Type != "diff" {
			return true
		}
	}
	return false
}

// textOf is the value of a field that is a string or not there ("").
func textOf(raw json.RawMessage) (s string, ok bool) {
	return s, !given(raw) || json.Unmarshal(raw, &s) == nil
}

// vet is the error of an agent that uses a tool it may not use (Spec.Tools,
// Spec.MustAsk). It reads every tool call update and permission request, whole
// or not, in a turn or not. The log has one line about it, because the error
// itself is lost when the answer is already there: the tool's name, never what
// the call was about.
func (c *Conn) vet(m message) error {
	var p struct {
		Session  string  `json:"sessionId"`
		Update   toolUse `json:"update"`
		ToolCall toolUse `json:"toolCall"`
	}
	if c.tools == nil && !c.mustAsk {
		return nil
	}
	// What is not there or of another type stays empty. An empty kind, name or
	// id lets nothing through that would not pass without it.
	_ = json.Unmarshal(m.Params, &p)
	use, kind := p.ToolCall, ""
	switch m.Method {
	case acp.ClientMethodSessionRequestPermission:
	case acp.ClientMethodSessionUpdate:
		use = p.Update
		var ok bool
		if kind, ok = textOf(use.Kind); !ok || kind == "" {
			return c.refuse("", "an update does not say what it is") // it can be a tool call
		}
		if !strings.HasPrefix(kind, "tool_call") {
			return nil
		}
	default:
		return nil
	}
	name, ok := textOf(use.Name)
	key := callKey{session: p.Session, call: use.ID}
	switch {
	case !ok:
		return c.refuse("", "its name is no text")
	case c.tools == nil:
	case name != "" && !c.tools(name):
		return c.refuse(name, "it is not allowed")
	case name != "":
		if key.session != "" && key.call != "" {
			c.vetted[key] = true
		}
	case kind == "tool_call" || !c.vetted[key]: // else: more about a call that was let through
		return c.refuse("", "it has no name")
	}
	if c.mustAsk && !c.mayRun(key, kind, use) {
		return c.refuse(name, "it ran and was not allowed before")
	}
	return nil
}

// mayRun reports whether the use of the call is in order for Spec.MustAsk.
func (c *Conn) mayRun(key callKey, kind string, use toolUse) bool {
	status, ok := textOf(use.Status)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	done, granted := c.granted[key]
	if done && (kind == "tool_call" || kind == "") { // the id is used anew: by a call or a request
		delete(c.granted, key)
		granted = false
	}
	if status == "failed" && kind != "" {
		delete(c.granted, key)
		return true
	}
	if kind == "" || status != "completed" && !use.hasResult(kind, status) {
		return true
	}
	if granted && status == "completed" {
		c.granted[key] = true
	}
	return granted
}

// refuse logs and is the ErrToolRefused about the tool of that name, "" for
// one that did not say it.
func (c *Conn) refuse(name, why string) error {
	tool := "a tool without a name"
	if name != "" {
		tool = fmt.Sprintf("the tool %q", c.head([]byte(name)))
	}
	log.Printf("acp: the agent is stopped for %s: %s", tool, why)
	return fmt.Errorf("%w: %s: %s", ErrToolRefused, tool, why)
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
	w.c.writing.Lock()
	defer w.c.writing.Unlock()
	var call *pending
	if m := (message{}); json.Unmarshal(p, &m) == nil && m.Method != "" && m.ID != nil {
		// A request: only call sends those, and it has left itself here.
		call = <-w.c.sending
		w.c.mu.Lock()
		w.c.asked[idKey(string(*m.ID))] = call
		if call.turn != nil {
			call.turn.open = true // before the write: the agent can be fast
		}
		w.c.mu.Unlock()
	}
	n, err := w.c.stdin.Write(p)
	if err != nil {
		w.c.leaving()
	}
	if call != nil && call.written != nil {
		w.c.mu.Lock()
		call.sent = n > 0 || err == nil
		w.c.mu.Unlock()
		close(call.written)
	}
	return n, err
}

// send writes a message of the kit's own; the caller holds writing.
func (c *Conn) send(m map[string]any) {
	m["jsonrpc"] = "2.0"
	line, _ := json.Marshal(m) // ids, and types of the SDK
	if _, err := c.stdin.Write(append(line, '\n')); err != nil {
		c.leaving()
	}
}

// call sends one request and returns the raw result, ctx's error, the
// agent's *RPCError, or why the connection ended.
func (c *Conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return c.request(ctx, &pending{}, method, params)
}

// request is call with the caller's own p, fresh.
func (c *Conn) request(ctx context.Context, p *pending, method string, params any) (json.RawMessage, error) {
	encoded, err := json.Marshal(params) // here, so that every request in sending gets written
	if err != nil {
		return nil, fmt.Errorf("acp %s: %w", method, err)
	}
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		maps.DeleteFunc(c.asked, func(_ string, asked *pending) bool { return asked == p })
	}()
	var result json.RawMessage
	returned := make(chan struct{})
	go func() {
		c.sending <- p
		result, err = acp.SendRequest[json.RawMessage](c.rpc, ctx, method, json.RawMessage(encoded))
		close(returned)
	}()
	select {
	case <-returned:
	case <-ctx.Done():
		// The SDK returns at once, unless it is still writing to an agent
		// that stopped reading. Half a line in the pipe ends the connection.
		select {
		case <-returned:
		case <-time.After(c.grace):
			c.stop(errors.New("acp agent stopped reading its input"))
			<-returned
		}
	}
	if err == nil {
		return result, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("acp %s: %w", method, ctxErr)
	}
	c.mu.Lock()
	answer := p.answer
	c.mu.Unlock()
	if answer == nil { // the connection is over, the agent soon
		select {
		case <-c.done:
			return nil, c.failure()
		case <-ctx.Done():
			return nil, fmt.Errorf("acp %s: %w", method, ctx.Err())
		}
	}
	if e := answer.Error; e != nil {
		return nil, &RPCError{Code: e.Code, Message: e.Message, Data: e.Data, text: c.head([]byte(e.Message)),
			redact: func(s string) string { return c.secrets.redact(s, false, false) }}
	}
	return answer.Result, nil
}

// failure says why the agent is gone.
func (c *Conn) failure() error {
	c.mu.Lock()
	reason := c.reason
	c.mu.Unlock()
	if errors.Is(reason, ErrToolRefused) || errors.Is(reason, ErrClosed) || errors.Is(reason, context.Canceled) || errors.Is(reason, context.DeadlineExceeded) {
		return reason
	}
	clean := errors.Is(reason, errExited) && c.state != nil && c.state.Success()
	if errors.Is(reason, errExited) {
		reason = fmt.Errorf("%w (%s)", reason, c.state)
	}
	if out := c.errOut.text(&c.secrets); out != "" {
		reason = fmt.Errorf("%w; stderr: %s", reason, out)
	}
	return transportError(crash{reason, clean})
}

// crash makes its reason an ErrCrashed. The text is the reason alone: the
// agent may well have been killed by the kit.
type crash struct {
	error
	clean bool // ErrCleanExit too
}

func (e crash) Unwrap() error { return e.error }
func (e crash) Is(target error) bool {
	return target == ErrCrashed || e.clean && target == ErrCleanExit
}

func (c *Conn) badAnswer(method string, raw []byte) error {
	return transportError(fmt.Errorf("acp agent answered %s with something else: %s", method, c.head(raw)))
}

// transportError types err; the module that knows its id fills Provider.
func transportError(err error) error { return providers.WithFailure("", providers.Transport, err) }

// head is the start of raw agent text, safe for an error.
func (c *Conn) head(raw []byte) string { return c.headOf(raw, false) }

// headOf is head for text that may end inside a secret.
func (c *Conn) headOf(raw []byte, cut bool) string {
	s := c.secrets.redact(string(raw), false, cut)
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
func (t *tail) text(secrets *redactor) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	// The agent can die in the middle of a line, too.
	s := secrets.redact(string(t.buf), len(t.buf) == keptText, true)
	return strings.ToValidUTF8(strings.TrimSpace(s[max(0, len(s)-shownText):]), "")
}
