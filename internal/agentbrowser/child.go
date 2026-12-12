// Package agentbrowser runs the agent browser's engine: a pinned
// @playwright/mcp child (stdio MCP, Google Chrome, --isolated) in its own
// process group, handed a storage state at start, restarted once after a
// crash and stopped with its whole group. See
// docs/superpowers/specs/2026-12-12-agent-browser-design.md.
package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/externalmcp"
)

// playwrightMCPPackage is the child npx runs, pinned (the version the spike
// measured, #2817).
const playwrightMCPPackage = "@playwright/mcp@0.0.87"

// The child's tools the layer itself calls.
const (
	// NavigateTool opens a URL ({"url": ...}); a successful call is the
	// page a restart returns to.
	NavigateTool = "browser_navigate"
	// storageStateTool returns the browser's storage state as JSON text.
	storageStateTool = "browser_storage_state"
)

// crashWindow is how soon after one crash a second closes the session
// instead of restarting the child again.
const crashWindow = time.Minute

var (
	// ErrRestarted is a call's error when the child died during it and was
	// restarted: the action may not have happened and must be repeated.
	ErrRestarted = errors.New("browser restarted, page state lost, repeat the action")
	// ErrClosed is every call's error once the session is stopped or
	// closed by a second crash.
	ErrClosed = errors.New("browser session closed")
)

// Options configure one browser session.
type Options struct {
	// AllowedOrigins become --allowed-origins (joined with ";"). Not a
	// security boundary: the caller still checks every URL.
	AllowedOrigins []string
	// OutputDir is the child's --output-dir (snapshots, downloads).
	OutputDir string
	// StorageState is the Playwright storage state the browser starts
	// with; empty starts without one.
	StorageState []byte
	// Logger gets the session's own events (ids and sizes only); nil
	// discards them.
	Logger *log.Logger

	now     func() time.Time  // test clock; time.Now when nil
	command string            // the child's command; "npx" when empty
	env     map[string]string // extra child env (tests)
}

// Session is one running child. Calls are serialised: the browser has one
// page, and a restart must not race a call on the old child.
type Session struct {
	opts Options
	// life bounds every child of the session: Stop cancels it, which
	// kills a child's group even if a stop step went wrong.
	life   context.Context
	cancel context.CancelFunc

	callMu sync.Mutex // one call at a time, restart included

	mu        sync.Mutex // guards the fields below
	child     *child
	closed    bool
	useFile   bool      // the child refused a pipe: hand state over a temp file
	state     []byte    // the state at open, replaced by each export
	lastURL   string    // the last page navigated to
	lastCrash time.Time // zero until the first crash
}

// child is one started @playwright/mcp process and its MCP session.
type child struct {
	cmd     *exec.Cmd
	session *mcp.ClientSession
	release func()
}

// stop kills the child's process group (Chrome included) while the leader
// is not yet reaped, then closes the session, which reaps it, then drops
// the storage state file. Safe on a child that already died.
func (c *child) stop() {
	externalmcp.KillProcessGroup(c.cmd)
	_ = c.session.Close() // only says how the killed child went away
	c.release()
}

// Start launches the child with opts and connects to it. ctx bounds the
// start only; the child lives until Stop. A child that fails to start with
// the state on a pipe is started once more with the state in a held temp
// file (a pipe can be read only once, and a reader may refuse /dev/fd).
func Start(ctx context.Context, opts Options) (*Session, error) {
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.command == "" {
		opts.command = "npx"
	}
	if opts.Logger == nil {
		opts.Logger = log.New(io.Discard, "", 0)
	}
	life, cancel := context.WithCancel(context.Background())
	s := &Session{opts: opts, life: life, cancel: cancel, state: opts.StorageState}
	c, err := s.launch(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	s.child = c
	return s, nil
}

// launch starts a child with the session's current state, falling back
// from a pipe to a temp file once (sticky for later restarts).
func (s *Session) launch(ctx context.Context) (*child, error) {
	c, err := s.spawn(ctx, s.useFile)
	if err == nil || s.useFile || len(s.state) == 0 {
		return c, err
	}
	s.logf("child failed to start with the storage state on a pipe (%d bytes), retrying with a temp file", len(s.state))
	s.useFile = true
	return s.spawn(ctx, true)
}

// spawn starts one child.
func (s *Session) spawn(ctx context.Context, useFile bool) (*child, error) {
	h, err := s.newStateHandoff(s.state, useFile)
	if err != nil {
		return nil, err
	}
	spec := externalmcp.ServerSpec{
		Kind:    "stdio",
		Command: s.opts.command,
		Args:    launchArgs(s.opts, h.path),
		Env:     s.opts.env,
	}
	transport, withStderr := externalmcp.StdioTransport(s.life, spec)
	if err := h.attach(transport.Command); err != nil {
		h.release()
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "watchtower-browser", Version: "1"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	h.started()
	if err != nil {
		externalmcp.KillProcessGroup(transport.Command)
		h.release()
		return nil, withStderr(fmt.Errorf("starting the browser (%s): %w", playwrightMCPPackage, err))
	}
	return &child{cmd: transport.Command, session: session, release: h.release}, nil
}

// launchArgs is the child's argv after the command: npx's package and the
// @playwright/mcp flags. statePath "" leaves --storage-state out.
func launchArgs(opts Options, statePath string) []string {
	args := []string{"--yes", playwrightMCPPackage, "--browser", "chrome", "--headless", "--isolated"}
	if statePath != "" {
		args = append(args, "--storage-state", statePath)
	}
	return append(args,
		"--allowed-origins", strings.Join(opts.AllowedOrigins, ";"),
		"--output-dir", opts.OutputDir,
		"--image-responses", "omit",
	)
}

// Call runs the child's tool with args and returns its result (a result
// flagged isError is returned as is, for the caller to read). When the
// child dies during the call, it is restarted once — with the latest
// storage state, back on the last page — and the error is ErrRestarted; a
// second crash within a minute closes the session (ErrClosed).
func (s *Session) Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	return s.call(ctx, tool, args)
}

func (s *Session) call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	s.mu.Lock()
	c, closed := s.child, s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	params := &mcp.CallToolParams{Name: tool}
	if args != nil {
		params.Arguments = args
	}
	res, err := c.session.CallTool(ctx, params)
	if err == nil {
		if tool == NavigateTool && !res.IsError {
			if u, ok := args["url"].(string); ok {
				s.mu.Lock()
				s.lastURL = u
				s.mu.Unlock()
			}
		}
		return res, nil
	}
	var wire *jsonrpc.Error
	if ctx.Err() != nil || errors.As(err, &wire) {
		// The child answered (a protocol error) or the caller gave up:
		// not a crash.
		return nil, fmt.Errorf("calling %s: %w", tool, err)
	}
	return nil, s.recoverCrash(ctx, c, tool)
}

// recoverCrash handles a child that died during a call of tool: stop
// what is left of its group, then restart once or close the session.
func (s *Session) recoverCrash(ctx context.Context, crashed *child, tool string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed // Stop ended the call
	}
	crashed.stop()
	s.child = nil
	now := s.opts.now()
	if !s.lastCrash.IsZero() && now.Sub(s.lastCrash) < crashWindow {
		s.closeLocked()
		s.logf("browser crashed again during %s within %s: session closed", tool, crashWindow)
		return fmt.Errorf("%w: the browser crashed twice within %s", ErrClosed, crashWindow)
	}
	s.lastCrash = now
	c, err := s.launch(ctx)
	if err != nil {
		s.closeLocked()
		s.logf("browser crashed during %s and did not restart: session closed", tool) // err (child stderr) goes to the caller only
		return fmt.Errorf("%w: restarting the browser after a crash: %w", ErrClosed, err)
	}
	s.child = c
	s.logf("browser crashed during %s: restarted with %d bytes of storage state", tool, len(s.state))
	if s.lastURL != "" {
		res, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: NavigateTool, Arguments: map[string]any{"url": s.lastURL}})
		if err != nil || res.IsError {
			s.logf("restarted browser did not return to the last page (err=%v)", err != nil)
		}
	}
	return ErrRestarted
}

// ExportState returns the browser's current storage state and keeps it as
// the state a restart starts from.
func (s *Session) ExportState(ctx context.Context) ([]byte, error) {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	res, err := s.call(ctx, storageStateTool, nil)
	if err != nil {
		return nil, fmt.Errorf("exporting the storage state: %w", err)
	}
	var texts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	text := strings.Join(texts, "\n")
	if res.IsError {
		return nil, fmt.Errorf("exporting the storage state: %w", &externalmcp.ToolError{Message: text})
	}
	if !json.Valid([]byte(text)) {
		return nil, fmt.Errorf("exporting the storage state: the result is not JSON (%d bytes)", len(text))
	}
	state := []byte(text)
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
	return state, nil
}

// Stop kills the child's whole process group and drops its storage state
// file. Later calls return ErrClosed; Stop is safe to call more than once
// and while a call runs (that call returns ErrClosed).
func (s *Session) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
}

// closeLocked stops the child, if any, and marks the session closed.
// s.mu is held.
func (s *Session) closeLocked() {
	s.closed = true
	if s.child != nil {
		s.child.stop()
		s.child = nil
	}
	s.cancel()
}

func (s *Session) logf(format string, args ...any) {
	s.opts.Logger.Printf("agentbrowser: "+format, args...)
}
