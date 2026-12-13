// Package agentbrowser runs the agent browser's engine: a pinned
// @playwright/mcp child (stdio MCP, Google Chrome, --isolated) in its own
// process group, handed a storage state at start, restarted once after a
// crash and stopped with its whole group. See
// docs/superpowers/specs/2026-12-12-agent-browser-design.md.
package agentbrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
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
	// storageStateTool writes the browser's storage state to the file
	// named by {"filename": ...} and answers with a link to it (needs
	// --caps storage).
	storageStateTool = "browser_storage_state"
)

// stopGrace is how long Stop waits for the child to exit on stdin EOF
// (@playwright/mcp closes its browser first) before killing its group.
const stopGrace = 5 * time.Second

// stderrTailLimit bounds the child's stderr kept for LaunchError.
const stderrTailLimit = 4096

// browserClosedMarkers are the tool-error texts of a browser that died
// under a live @playwright/mcp (matched case-insensitively): Chrome is out
// of the child's process group, so its death is not the child's.
var browserClosedMarkers = []string{
	"target page, context or browser has been closed",
	"browser has been closed",
	"browser has disconnected",
}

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
	// Domains are the grant's registrable domains: the only names the
	// browser resolves (each with its subdomains), through Chrome's
	// --host-resolver-rules (hostResolverRules). None resolves nothing.
	// Fixed for the child's life: a grant never widens while it runs.
	Domains []string
	// OutputDir is the child's --output-dir (snapshots, downloads, the
	// storage-state export).
	OutputDir string
	// StorageState is the Playwright storage state the browser starts
	// with; empty starts without one.
	StorageState []byte
	// Logger gets the session's own events (ids and sizes only); nil
	// discards them.
	Logger *log.Logger

	// headed shows the browser window (the owner's sign-in window);
	// noRestart closes the session when the browser goes (the owner
	// closed that window) instead of starting a fresh one.
	headed    bool
	noRestart bool

	now     func() time.Time                     // test clock; time.Now when nil
	after   func(time.Duration) <-chan time.Time // stop grace timer; time.After when nil
	command string                               // the child's command; "npx" when empty
	env     map[string]string                    // extra child env (tests)

	exportReplyIn func() // test hook: an export's reply arrived, its file not marked yet
	exportReplied func() // test hook: an export's reply arrived, its file marked, not read yet
	exportEnding  func() // test hook: an export returns, before its own remove
	closeWaiting  func() // test hook: a later close is about to wait for the first
	closeDone     func() // test hook: the first close is about to close s.done
}

// LaunchError is a child that did not start. Its text carries the child's
// stderr size and fingerprint only — stderr may quote page text or cookie
// values; StderrTail gives the raw tail to an owner-facing path.
type LaunchError struct {
	Err    error
	stderr string
}

func (e *LaunchError) Error() string {
	if e.stderr == "" {
		return fmt.Sprintf("starting the browser (%s): %v", playwrightMCPPackage, e.Err)
	}
	sum := sha256.Sum256([]byte(e.stderr))
	return fmt.Sprintf("starting the browser (%s): %v (child stderr: %d bytes, sha256:%s)",
		playwrightMCPPackage, e.Err, len(e.stderr), hex.EncodeToString(sum[:6]))
}

func (e *LaunchError) Unwrap() error { return e.Err }

// StderrTail is the end of the child's stderr, raw: for the owner's eyes,
// never a log.
func (e *LaunchError) StderrTail() string { return e.stderr }

// Session is one running child. Calls are serialised: the browser has one
// page, and a restart must not race a call on the old child.
type Session struct {
	opts Options
	// life ends with Stop: it cancels a recovery's handshake and
	// navigation, so Stop never waits on a stuck replacement.
	life   context.Context
	cancel context.CancelFunc

	callMu sync.Mutex // one call at a time, restart included

	// launches counts recoveries between taking the crashed child and
	// installing (or stopping) the fresh one; Add only under mu while not
	// closed, so close's Wait sees every one. done closes once the first
	// close has ended the child and every such relaunch.
	launches sync.WaitGroup
	done     chan struct{}

	mu        sync.Mutex // guards the fields below; never held across I/O
	child     *child
	closed    bool
	state     []byte    // the state at open, replaced by each export
	lastURL   string    // the page a crash recovery returns to: the tool layer's last verified URL (setLastURL)
	lastCrash time.Time // zero until the first crash
	// exporting is the export file a call is reading: set under callMu
	// once the reply arrived, cleared before the call removes it. A
	// child's stop sweep spares it.
	exporting string
	// scratch is the tool layer's file a read is in flight on, set by the
	// layer (holdScratch) before its call and cleared after it removed
	// the file. A child's stop sweep spares it.
	scratch string
}

// child is one started @playwright/mcp process and its MCP session.
type child struct {
	proc    *proc
	session *mcp.ClientSession // nil while connecting
	stdin   io.Closer
	stdout  io.Closer
	release func() // the storage state file
	after   func(time.Duration) <-chan time.Time
	sweep   func() // removes export leftovers once the child is gone
	once    sync.Once
}

// stop ends the child gracefully: stdin EOF (the session's close), so
// @playwright/mcp closes its detached Chrome and exits; past stopGrace the
// group is killed. Then the leader is reaped (its exit kills any group
// straggler first) and the state file released. Safe on a dead child and
// from several goroutines; every caller returns once the child is gone.
// An export the child wrote after its caller gave up (a cancelled or timed
// out call) is plaintext state: once the child is gone nothing writes it
// again, so it is removed then.
func (c *child) stop() {
	c.once.Do(func() {
		// The pipes first: closing them fails any call in flight at
		// once, where the session's close would wait for it.
		_ = c.stdin.Close()
		_ = c.stdout.Close()
		if c.session != nil {
			_ = c.session.Close() // only says how the connection went away
		}
		select {
		case <-c.proc.exited:
		case <-c.after(stopGrace):
			c.proc.killGroup()
		}
		<-c.proc.done
		c.release()
		c.sweep()
	})
}

// dead reports whether the child's leader has exited.
func (c *child) dead() bool {
	select {
	case <-c.proc.exited:
		return true
	default:
		return false
	}
}

// Start launches the child with opts and connects to it. ctx bounds the
// start only; the child lives until Stop.
func Start(ctx context.Context, opts Options) (*Session, error) {
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.after == nil {
		opts.after = time.After
	}
	if opts.command == "" {
		opts.command = "npx"
	}
	if opts.Logger == nil {
		opts.Logger = log.New(io.Discard, "", 0)
	}
	if opts.OutputDir != "" {
		dir, err := filepath.Abs(opts.OutputDir)
		if err != nil {
			return nil, fmt.Errorf("output dir: %w", err)
		}
		opts.OutputDir = dir
	}
	life, cancel := context.WithCancel(context.Background())
	s := &Session{opts: opts, life: life, cancel: cancel, state: opts.StorageState, done: make(chan struct{})}
	c, err := s.launch(ctx, s.state)
	if err != nil {
		cancel()
		return nil, err
	}
	s.child = c
	return s, nil
}

// launch starts one child on state and connects to it under ctx.
func (s *Session) launch(ctx context.Context, state []byte) (*child, error) {
	cf, err := s.newConfigFile()
	if err != nil {
		return nil, err
	}
	sf, err := s.newStateFile(state)
	if err != nil {
		cf.release()
		return nil, err
	}
	release := func() { sf.release(); cf.release() }
	spec := externalmcp.ServerSpec{
		Kind:    "stdio",
		Command: s.opts.command,
		Args:    launchArgs(s.opts, sf.path, cf.path),
		Env:     s.opts.env,
	}
	// Background: the child's group is ended by stop, never by a
	// context, whose cancel could signal a group id already reaped.
	cmd := externalmcp.StdioCommand(context.Background(), spec)
	cmd.Env = childEnv(cmd.Env)
	stderr := &tailBuffer{limit: stderrTailLimit}
	cmd.Stderr = stderr
	p, stdin, stdout, err := startProc(cmd)
	if err != nil {
		release()
		return nil, &LaunchError{Err: err}
	}
	c := &child{proc: p, stdin: stdin, stdout: stdout, release: release, after: s.opts.after, sweep: s.sweepAfterExit}
	client := mcp.NewClient(&mcp.Implementation{Name: "watchtower-browser", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		c.stop()
		return nil, &LaunchError{Err: err, stderr: stderr.String()}
	}
	c.session = session
	return c, nil
}

// childEnv is env without PLAYWRIGHT_MCP_* entries: @playwright/mcp reads
// every such variable (a CDP endpoint, a config, an executable path), and
// the owner's shell must not point this child at another browser.
func childEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "PLAYWRIGHT_MCP_") {
			out = append(out, kv)
		}
	}
	return out
}

// hostResolverRules is Chrome's --host-resolver-rules for domains: every
// host name fails to resolve but a granted domain and its subdomains. A
// page then reaches no other host by name (a WebSocket, a beacon, a
// prefetch, a service worker), which --allowed-origins' request routing
// does not see. The rules hold only with no proxy (launchConfig passes
// --no-proxy-server: a proxy resolves names itself). An IP literal skips
// name resolution: the layer refuses one in a tab and in a navigation (a
// grant is never an IP), but a subresource or WebSocket to an IP literal
// still leaves (v1 limit, see the feature note).
func hostResolverRules(domains []string) string {
	rules := []string{"MAP * ~NOTFOUND"}
	for _, d := range domains {
		rules = append(rules, "EXCLUDE "+d, "EXCLUDE *."+d)
	}
	return strings.Join(rules, ", ")
}

// launchConfig is the @playwright/mcp config a child of opts starts with
// (--config): Chrome's launch flags, which the CLI has no option for and
// the child's PLAYWRIGHT_MCP_* environment cannot carry (childEnv strips it).
// --no-proxy-server keeps Chrome off the system proxy, which would resolve
// names past the rules (an IP-literal proxy) or break every page (a named
// one): a Mac that needs a proxy to reach the web cannot use the agent
// browser in v1.
func launchConfig(opts Options) []byte {
	cfg := map[string]any{"browser": map[string]any{"launchOptions": map[string]any{
		"args": []string{"--host-resolver-rules=" + hostResolverRules(opts.Domains), "--no-proxy-server"},
	}}}
	raw, _ := json.Marshal(cfg) // strings only: never fails
	return raw
}

// launchArgs is the child's argv after the command: npx's package and the
// @playwright/mcp flags. statePath "" leaves --storage-state out;
// configPath is launchConfig's file.
func launchArgs(opts Options, statePath, configPath string) []string {
	args := []string{"--yes", playwrightMCPPackage, "--browser", "chrome", "--headless", "--isolated",
		"--caps", "storage"}
	if opts.headed {
		args = slices.Delete(args, 4, 5) // the window is shown
	}
	if statePath != "" {
		args = append(args, "--storage-state", statePath)
	}
	return append(args,
		"--config", configPath,
		"--allowed-origins", strings.Join(opts.AllowedOrigins, ";"),
		"--output-dir", opts.OutputDir,
		"--image-responses", "omit",
		// No implicit snapshot after each action: it would land in a
		// page-*.yml file in the output dir. The layer asks for a snapshot
		// (into its own scratch file) when it needs one.
		"--snapshot-mode", "none",
	)
}

// Call runs the child's tool with args and returns its result (a result
// flagged isError is returned as is, for the caller to read). When the
// child or its browser dies during the call, it is restarted once — with
// the latest storage state, back on the last page — and the error is
// ErrRestarted; a second crash within a minute closes the session
// (ErrClosed).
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
	if err != nil {
		switch {
		case s.isClosed():
			return nil, fmt.Errorf("%w: during %s", ErrClosed, tool) // Stop ended the call
		case ctx.Err() != nil:
			return nil, fmt.Errorf("calling %s: %w", tool, err)
		case !connectionDied(err) && !c.dead():
			// The child is alive and answered, or the call never
			// left this process (arguments that do not marshal).
			return nil, fmt.Errorf("calling %s: %w", tool, err)
		}
		return nil, s.recoverCrash(ctx, c, tool)
	}
	if res.IsError && browserClosed(res) {
		return nil, s.recoverCrash(ctx, c, tool)
	}
	return res, nil
}

// setLastURL is the page a crash recovery returns to: the tool layer
// passes the current tab's URL once the grant check passed on it. A
// result's text (which a page can forge) or a navigate's argument (which
// a redirect can leave) never sets it.
func (s *Session) setLastURL(u string) {
	s.mu.Lock()
	s.lastURL = u
	s.mu.Unlock()
}

// connectionDied reports whether a CallTool error is the connection
// ending (the child exited or closed its stdout) rather than an answer.
func connectionDied(err error) bool {
	var wire *jsonrpc.Error
	if errors.As(err, &wire) {
		// The SDK's own codes for a connection shutting down.
		return wire.Code == codeClientClosing || wire.Code == codeServerClosing
	}
	return errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed)
}

// jsonrpc2's shutdown codes (ErrClientClosing, ErrServerClosing), which
// the SDK does not export.
const (
	codeClientClosing = -32003
	codeServerClosing = -32004
)

// browserClosed reports whether a tool error says the browser died.
func browserClosed(res *mcp.CallToolResult) bool {
	text := strings.ToLower(resultText(res))
	for _, m := range browserClosedMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

func resultText(res *mcp.CallToolResult) string {
	var texts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// recoverCrash handles a child (or its browser) that died during a call of
// tool: stop what is left of it, then restart once or close the session.
// s.mu is never held across the stop, the relaunch or the navigation, so
// Stop can run meanwhile; it cancels s.life, which ends the relaunch.
func (s *Session) recoverCrash(ctx context.Context, crashed *child, tool string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return fmt.Errorf("%w: during %s", ErrClosed, tool)
	}
	if s.opts.noRestart {
		s.mu.Unlock()
		s.close()
		s.logf("browser went during %s: session closed (no restart)", tool)
		return fmt.Errorf("%w: the browser window was closed", ErrClosed)
	}
	now := s.opts.now()
	if !s.lastCrash.IsZero() && now.Sub(s.lastCrash) < crashWindow {
		s.mu.Unlock()
		s.close()
		s.logf("browser crashed again during %s within %s: session closed", tool, crashWindow)
		return fmt.Errorf("%w: the browser crashed twice within %s", ErrClosed, crashWindow)
	}
	s.lastCrash = now
	state, lastURL := s.state, s.lastURL
	s.launches.Add(1)
	s.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopRecovery := context.AfterFunc(s.life, cancel)
	defer stopRecovery()

	fresh, err := s.relaunch(ctx, crashed, state)
	if err != nil {
		s.close() // after relaunch's Done: close waits for launches
		if s.life.Err() == nil {
			s.logf("browser crashed during %s and did not restart: session closed", tool) // err (child stderr) goes to the caller only
		}
		return fmt.Errorf("%w: restarting the browser after a crash (during %s): %w", ErrClosed, tool, err)
	}
	s.logf("browser crashed during %s: restarted with %d bytes of storage state", tool, len(state))

	if lastURL != "" {
		res, err := fresh.session.CallTool(ctx, &mcp.CallToolParams{Name: NavigateTool, Arguments: map[string]any{"url": lastURL}})
		if err != nil || res.IsError {
			s.logf("restarted browser did not return to the last page (call error: %t)", err != nil)
		}
	}
	return fmt.Errorf("%w (during %s)", ErrRestarted, tool)
}

// errStoppedDuringRelaunch is a relaunch that Stop overtook.
var errStoppedDuringRelaunch = errors.New("the session stopped during the relaunch")

// relaunch stops the crashed child and installs a fresh one on state. It
// holds one s.launches slot (taken by the caller) until the fresh child is
// installed or stopped, so a Stop meanwhile returns only once both
// children are gone.
func (s *Session) relaunch(ctx context.Context, crashed *child, state []byte) (*child, error) {
	defer s.launches.Done()
	crashed.stop()
	fresh, err := s.launch(ctx, state)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed { // Stop ran during the handshake
		s.mu.Unlock()
		fresh.stop()
		return nil, errStoppedDuringRelaunch
	}
	s.child = fresh
	s.mu.Unlock()
	return fresh, nil
}

// ExportState returns the browser's current storage state and keeps it as
// the state a restart starts from. The child writes it to a fresh file in
// OutputDir; the file is read, checked and removed at once.
func (s *Session) ExportState(ctx context.Context) ([]byte, error) {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	s.sweepExports() // from a call that gave up earlier
	name, err := newChildFile(s.opts.OutputDir, exportFilePrefix, ".json")
	if err != nil {
		return nil, err
	}
	defer func() {
		if s.opts.exportEnding != nil {
			s.opts.exportEnding()
		}
		// Unmark first: a sweep after this sees the name as a leftover,
		// so a file the child writes after the remove is still collected.
		s.mu.Lock()
		s.exporting = ""
		s.mu.Unlock()
		_ = os.Remove(name)
	}()
	res, err := s.call(ctx, storageStateTool, map[string]any{"filename": name})
	if err != nil {
		return nil, fmt.Errorf("exporting the storage state: %w", err)
	}
	if res.IsError {
		return nil, fmt.Errorf("exporting the storage state: the browser refused (%d bytes of error)", len(resultText(res)))
	}
	// The reply is in: from here this call reads and removes the file
	// itself, so a stop sweep spares it. Before the reply the sweep takes
	// it (it runs once the child is reaped, so nothing writes it again).
	if s.opts.exportReplyIn != nil {
		s.opts.exportReplyIn()
	}
	// One critical section with close's: close marks the session closed
	// under s.mu before it stops the child (and so before its sweep), so
	// either Stop came first and this returns ErrClosed, or the mark is
	// in place before the sweep reads it.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: during %s", ErrClosed, storageStateTool)
	}
	s.exporting = name
	s.mu.Unlock()
	if s.opts.exportReplied != nil {
		s.opts.exportReplied()
	}
	// The file read is the absolute name passed in, which @playwright/mcp
	// writes exactly; the answer's link (relative to the child's cwd) is
	// not used.
	state, err := readExport(name)
	if err != nil {
		return nil, fmt.Errorf("exporting the storage state: %w", err)
	}
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
	return state, nil
}

// Stop ends the child (gracefully, then with its group) and drops its
// storage state file. Later calls return ErrClosed; Stop is safe to call
// more than once, while a call runs (that call returns ErrClosed) and
// while a recovery relaunches (the relaunch is cancelled). Every Stop
// returns only once the child and any relaunched child are gone.
func (s *Session) Stop() { s.close() }

// close marks the session closed, cancels s.life, stops the child and
// waits for any relaunch in flight. A later close waits for the first.
// s.mu is never held while waiting.
func (s *Session) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		if s.opts.closeWaiting != nil {
			s.opts.closeWaiting()
		}
		<-s.done
		return
	}
	s.closed = true
	c := s.child
	s.child = nil
	s.mu.Unlock()
	s.cancel()
	if c != nil {
		c.stop()
	}
	s.launches.Wait()
	if s.opts.closeDone != nil {
		s.opts.closeDone()
	}
	close(s.done)
}

// sweepAfterExit runs once a child is reaped: nothing writes into
// OutputDir any more, so export leftovers and the tool layer's scratch
// files a cancelled call left there go.
func (s *Session) sweepAfterExit() {
	s.sweepExports()
	s.mu.Lock()
	keep := s.scratch
	s.mu.Unlock()
	if err := removeLeftovers(s.opts.OutputDir, scratchFilePrefix, keep); err != nil {
		s.logf("sweeping scratch leftovers: %v", err) // no path: counts and errno only
	}
}

// holdScratch marks name as the scratch file a tool layer read is in
// flight on ("" when none): the stop sweep spares it, and the layer
// removes it itself.
func (s *Session) holdScratch(name string) {
	s.mu.Lock()
	s.scratch = name
	s.mu.Unlock()
}

// sweepExports removes export leftovers in OutputDir, sparing the export
// a call is reading.
func (s *Session) sweepExports() {
	s.mu.Lock()
	keep := s.exporting
	s.mu.Unlock()
	if err := removeLeftovers(s.opts.OutputDir, exportFilePrefix, keep); err != nil {
		s.logf("sweeping export leftovers: %v", err) // no path: counts and errno only
	}
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *Session) logf(format string, args ...any) {
	s.opts.Logger.Printf("agentbrowser: "+format, args...)
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.limit; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}
