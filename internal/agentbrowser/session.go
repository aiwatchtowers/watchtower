package agentbrowser

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/publicsuffix"

	"watchtower/internal/db"
)

// Config is what one browser MCP server needs from its caller.
type Config struct {
	DB *db.DB
	// WorkbenchID and SessionID are the calling terminal session's
	// workbench and terminal_sessions id (resolved the way
	// `watchtower mcp --workbench` resolves terminalSessionID). Without a
	// session browser_open refuses: a grant ask is always bound to one.
	WorkbenchID int64
	SessionID   int64
	// OutputDir is the browser's output dir (required). Each grant gets
	// its own dir under it (grantDir): the child's downloads and files,
	// the tool layer's result files and scratch, the storage-state
	// exports, the sign-in window's. The grant's dir goes when the grant
	// ends.
	OutputDir string
	// Home is the owner's home directory, where Chrome's and Firefox's
	// profiles are read for a cookie import; "" is os.UserHomeDir.
	Home string
	// Logger gets ids and sizes only; nil discards.
	Logger *log.Logger
	// Requirements checks Node and Chrome before a browser opens; nil is
	// CheckRequirements (a login shell, `node --version`, the Chrome
	// probe). Hosts' tests pass a fake.
	Requirements func(ctx context.Context) error
	// Launch starts a grant's browser; nil is Start. Hosts' tests pass a
	// fake child (no Node, no Chrome). A *Session it returns gets the same
	// layer as Start's (NewLayer: scratch files held).
	Launch func(ctx context.Context, opts Options) (Child, error)
}

// keychainDeadline bounds a cookie import: the Keychain prompt waits for
// the owner, and an import that outlives it continues without cookies,
// like a refusal.
const keychainDeadline = 60 * time.Second

// Child is a running browser as the server drives it: *Session, or a
// host test's fake (Config.Launch).
type Child interface {
	caller
	ExportState(ctx context.Context) ([]byte, error)
	Stop()
}

type browser = Child

// Server is one browser MCP server: at most one grant and one headless
// browser at a time, plus the owner's sign-in window while one is open.
// Tool calls run one at a time; Close may run during one: it cancels the
// call and waits for it before its final sweep.
type Server struct {
	cfg      Config
	instance string // a random id of this server process (browser_grants.server_instance)
	logger   *log.Logger

	// Seams (tests).
	now           func() time.Time
	requirements  func(ctx context.Context) error
	keychain      Keychain
	importChrome  func(ctx context.Context, kc Keychain, domains []string) (StorageState, error)
	importFirefox func(ctx context.Context, domains []string) (StorageState, error)
	base          Options // the child's command and env (tests)
	launch        func(ctx context.Context, opts Options) (browser, *Layer, error)

	callMu sync.Mutex // one tool call at a time
	// life ends with Close: it cancels every call in flight (a child
	// call, a launch, a Keychain wait). calls counts them; Add only under
	// mu while not closed, so Close's Wait sees every one.
	life     context.Context
	stopLife context.CancelFunc
	calls    sync.WaitGroup
	// Test hooks, nil in use: admitted runs when a call is counted (before
	// callMu), afterSigninAsk right after a sign-in ask is filed.
	admitted       func()
	afterSigninAsk func()

	mu     sync.Mutex // the fields below; never held across a call or a write
	closed bool
	active *activeGrant
	signin *signinWindow
	ended  map[int64]bool // grants this server ended (in memory too: a failed write never revives one)
}

// activeGrant is the running browser of an answered grant.
type activeGrant struct {
	askID   int64
	domains []string
	// loaded are the granted domains whose saved login the browser
	// started from (or the sign-in window saved): only these may be saved
	// over at browser_close. A grant with no cookies, or whose saved
	// logins could not be read, never overwrites a saved login.
	loaded map[string]bool
	b      browser
	l      *Layer
}

// NewServer is a browser server for cfg's terminal session, with a fresh
// server instance id: a grant another instance filed is never honoured.
func NewServer(cfg Config) (*Server, error) {
	if cfg.DB == nil || cfg.OutputDir == "" {
		return nil, errors.New("agentbrowser: a server needs a database and an output dir")
	}
	if cfg.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("agentbrowser: the home directory: %w", err)
		}
		cfg.Home = home
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o700); err != nil {
		return nil, fmt.Errorf("agentbrowser: the output dir: %w", withoutPath(err))
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	life, stopLife := context.WithCancel(context.Background())
	s := &Server{
		cfg: cfg, instance: hex.EncodeToString(id[:]), logger: logger,
		now: time.Now, requirements: cfg.Requirements, keychain: SecurityKeychain(),
		life: life, stopLife: stopLife, ended: map[int64]bool{},
	}
	if s.requirements == nil {
		s.requirements = CheckRequirements
	}
	s.importChrome = func(ctx context.Context, kc Keychain, domains []string) (StorageState, error) {
		return ImportChrome(ctx, ChromeDir(cfg.Home), kc, domains)
	}
	s.importFirefox = func(ctx context.Context, domains []string) (StorageState, error) {
		return ImportFirefox(ctx, FirefoxDir(cfg.Home), domains)
	}
	start := cfg.Launch
	if start == nil {
		start = func(ctx context.Context, opts Options) (Child, error) { return Start(ctx, opts) }
	}
	s.launch = func(ctx context.Context, opts Options) (browser, *Layer, error) {
		c, err := start(ctx, opts)
		if err != nil {
			return nil, nil, err
		}
		return c, layerFor(c, opts), nil
	}
	return s, nil
}

// layerFor is c's tool layer. A *Session (Start's, or one a Launch
// returns) gets NewLayer, which keeps its scratch files held; any other
// child (a test fake) has no scratch to hold.
func layerFor(c Child, opts Options) *Layer {
	if b, ok := c.(*Session); ok {
		return NewLayer(b)
	}
	return newLayer(c, opts.OutputDir, opts.Logger)
}

func (s *Server) logf(format string, args ...any) {
	s.logger.Printf("agentbrowser: "+format, args...)
}

// Session tools the server adds to the curated set.
const (
	toolOpen  = "browser_open"
	toolClose = "browser_close"
	toolLogin = "browser_login"
)

// ServerTools is every tool a browser server lists: the session tools,
// then the curated set.
func ServerTools() []*mcp.Tool {
	defs := []*mcp.Tool{
		{Name: toolOpen, Description: "Ask the owner for a browser on these domains (and subdomains), then call again once they answered: " +
			"opens a headless browser limited to the granted domains.",
			InputSchema: map[string]any{"type": "object", "properties": props{"domains": strList, "reason": str},
				"required": []string{"domains", "reason"}}},
		{Name: toolLogin, Description: "Open a visible window on a granted domain for the owner to sign in; call again after their answer.",
			InputSchema: map[string]any{"type": "object", "properties": props{"domain": str}, "required": []string{"domain"}}},
		{Name: toolClose, Description: "Close the browser and end the grant; save_logins (default true) keeps its cookies for next time.",
			InputSchema: map[string]any{"type": "object", "properties": props{"save_logins": boolean}}},
	}
	for _, t := range Tools() {
		defs = append(defs, t.Def)
	}
	return defs
}

// toolNames is every tool a server lists.
var toolNames = sync.OnceValue(func() map[string]bool {
	names := map[string]bool{}
	for _, t := range ServerTools() {
		names[t.Name] = true
	}
	return names
})

// auditTool is name as the audit and the log carry it: a listed tool's
// name, or "unknown" (never the agent's string).
func auditTool(name string) string {
	if toolNames()[name] {
		return name
	}
	return "unknown"
}

// Call runs one tool and records its audit row (a call after Close too).
// Every failure the agent can act on is a result with IsError; the server
// never returns a Go error for a tool call.
func (s *Server) Call(ctx context.Context, name string, args map[string]any) *mcp.CallToolResult {
	if args == nil {
		args = map[string]any{}
	}
	tool := auditTool(name)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return s.shuttingDown(tool, args)
	}
	s.calls.Add(1)
	s.mu.Unlock()
	defer s.calls.Done()
	if s.admitted != nil {
		s.admitted()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.life, cancel)()

	s.callMu.Lock()
	defer s.callMu.Unlock()
	if s.life.Err() != nil { // Close ran while this call waited for the one before
		return s.shuttingDown(tool, args)
	}
	note, noteErr := s.settleSignin(ctx, false)
	var res *mcp.CallToolResult
	var askID int64
	switch {
	case s.cfg.SessionID == 0:
		// No trusted session: every tool refuses, browser_close too (no
		// grant can exist without one).
		res = toolError(noSessionText)
	case noteErr && name != toolLogin && name != toolClose:
		// A sign-in that failed (its login not saved, the browser not
		// reloaded) fails this call, before its action: the agent learns
		// of it once, here, and calls again. browser_close is never
		// refused: it runs, and its result carries the failure.
		res, note = textResult(note+"\nThis call was not run: call it again.", true), ""
		if g := s.current(); g != nil {
			askID = g.askID
		}
	case name == toolLogin && note != "":
		// The call after the owner's answer: its outcome. A new window
		// is not opened on the same call.
		res, note = textResult(note+"\nThis call only picked up that outcome: no new sign-in window was opened. "+
			"Call browser_login again if you need one.", noteErr), ""
		if g := s.current(); g != nil {
			askID = g.askID
		}
	case name == toolOpen:
		res, askID = s.open(ctx, args)
	case name == toolClose:
		res, askID = s.closeTool(ctx, args)
	case name == toolLogin:
		res, askID = s.login(ctx, args)
	default:
		res, askID = s.curated(ctx, name, args)
	}
	if note != "" {
		res.Content = append([]mcp.Content{&mcp.TextContent{Text: note}}, res.Content...)
	}
	if noteErr && name == toolClose {
		res.IsError = true
	}
	s.audit(tool, args, askID, res)
	return res
}

// noSessionText is every tool's result without a trusted terminal session.
const noSessionText = "no terminal session for this folder: the browser runs only inside a Watchtower workbench session, " +
	"in one of that workbench's folders"

// shuttingDown is a call's result once Close ran, audited as failed.
func (s *Server) shuttingDown(tool string, args map[string]any) *mcp.CallToolResult {
	res := toolError("the browser server is shutting down")
	s.audit(tool, args, 0, res)
	return res
}

// open is browser_open: file the grant ask, or read its answer and start.
func (s *Server) open(ctx context.Context, args map[string]any) (*mcp.CallToolResult, int64) {
	if g := s.current(); g != nil {
		return textResult(fmt.Sprintf("a browser is already open on %s (ask #%d); browser_close first to change the grant",
			strings.Join(g.domains, ", "), g.askID), false), g.askID
	}
	if err := s.requirements(ctx); err != nil {
		return toolError("the browser cannot run on this Mac: " + err.Error()), 0
	}
	g, ok, err := s.pendingGrant(ctx)
	if err != nil {
		s.logf("reading the pending grant: %v", err)
		return toolError("the grant could not be read; try again"), 0
	}
	if !ok {
		return s.requestGrant(args)
	}
	d, msg, granted := s.readGrant(ctx, g)
	if !granted {
		return toolError(msg), g.AskID
	}
	return s.startGrant(ctx, g.AskID, d), g.AskID
}

// requestGrant files a new grant ask for the requested domains.
func (s *Server) requestGrant(args map[string]any) (*mcp.CallToolResult, int64) {
	var raw []string
	if list, ok := args["domains"].([]any); ok {
		for _, v := range list {
			if d, ok := v.(string); ok {
				raw = append(raw, d)
			}
		}
	}
	domains, err := grantDomains(raw)
	if err != nil {
		return toolError(err.Error()), 0
	}
	if len(domains) == 0 {
		return toolError("domains is required: the sites the browser may open"), 0
	}
	reason := strings.TrimSpace(argString(args, "reason"))
	if reason == "" {
		return toolError("reason is required: what the browser is for, in one line the owner reads"), 0
	}
	id, err := s.fileAsk(grantAsk(domains, reason), domains)
	if err != nil {
		s.logf("filing the grant ask failed (%s)", errKind(err)) // never its text: it may quote the reason
		return toolError("the grant ask could not be filed: " + err.Error()), 0
	}
	s.logf("grant ask #%d filed for %d domain(s)", id, len(domains))
	return textResult(fmt.Sprintf("waits for the owner, ask #%d. End your turn: the answer arrives as a message; then call browser_open again.", id), false), id
}

// startGrant builds the starting state of an answered grant and starts
// the headless browser on it.
func (s *Server) startGrant(ctx context.Context, askID int64, d decision) *mcp.CallToolResult {
	state, loaded, notes := s.grantState(ctx, d)
	b, l, err := s.start(ctx, askID, d.domains, state, false)
	if err != nil {
		s.logf("grant ask #%d: the browser did not start", askID)
		return toolError("the browser did not start: " + err.Error())
	}
	g := &activeGrant{askID: askID, domains: d.domains, loaded: loaded, b: b, l: l}
	s.mu.Lock()
	if s.closed { // Close ran meanwhile: it ends the grant; this browser goes too
		s.mu.Unlock()
		b.Stop()
		return toolError("the browser server is shutting down")
	}
	s.active = g
	s.mu.Unlock()
	s.logf("grant ask #%d: browser open on %d domain(s), %d cookie(s)", askID, len(d.domains), len(state.Cookies))
	text := fmt.Sprintf("browser open on %s (ask #%d) with %s, %d cookie(s).", strings.Join(d.domains, ", "), askID, d.cookies, len(state.Cookies))
	for _, n := range notes {
		text += " " + n
	}
	return textResult(text+" Start with browser_navigate.", false)
}

// start launches a browser of grant askID limited to domains on state: the
// headless one, or the owner's visible sign-in window (headed: no restart,
// its own output dir so neither session's sweep takes the other's files).
// Both write under the grant's dir only.
func (s *Server) start(ctx context.Context, askID int64, domains []string, state StorageState, headed bool) (browser, *Layer, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, nil, err
	}
	opts := s.base
	opts.AllowedOrigins = allowedOrigins(domains)
	opts.Domains = domains
	opts.OutputDir = s.grantDir(askID)
	opts.StorageState = raw
	opts.Logger = s.logger
	if headed {
		opts.headed, opts.noRestart = true, true
		opts.OutputDir = signinDir(opts.OutputDir)
	}
	if err := os.MkdirAll(opts.OutputDir, 0o700); err != nil {
		return nil, nil, withoutPath(err)
	}
	b, l, err := s.launch(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	l.allowed = func(raw string) bool { return urlAllowed(raw, domains) }
	return b, l, nil
}

func (s *Server) current() *activeGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// curated runs a tool of the curated set on the running browser. A
// session error ends the browser and the grant: a restart is reported
// once the fresh browser's tabs are checked against the grant again.
func (s *Server) curated(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, int64) {
	var tool *Tool
	for _, t := range Tools() {
		if t.Def.Name == name {
			tool = &t
			break
		}
	}
	if tool == nil {
		return toolError("unknown tool " + name), 0
	}
	g := s.current()
	if g == nil {
		return toolError("no browser is open: call browser_open first"), 0
	}
	res, err := tool.Handle(ctx, g.l, args)
	if err == nil {
		return res, g.askID
	}
	if errors.Is(err, ErrRestarted) {
		// The fresh browser went back to the last page: check it.
		off, cerr := g.l.CheckGrant(ctx)
		if cerr == nil {
			if off != nil {
				return off, g.askID
			}
			return toolError("the browser crashed and restarted; page state is lost, repeat the action"), g.askID
		}
		err = cerr
	}
	s.logf("%s: the browser session failed (%s): browser closed, grant of ask #%d ended", name, sessionErrorKind(err), g.askID)
	s.shutGrant(g)
	return toolError("the browser session ended (" + sessionErrorKind(err) + "); call browser_open to ask the owner again"), g.askID
}

// sessionErrorKind names a session error without its text (which may
// quote the child).
func sessionErrorKind(err error) string {
	switch {
	case errors.Is(err, errOffGrant):
		return "a tab stayed outside the grant"
	case errors.Is(err, ErrClosed):
		return "the browser closed"
	case errors.Is(err, ErrRestarted):
		return "the browser crashed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "the call was cancelled"
	}
	return "the browser failed"
}

// shutGrant stops g's browser and the sign-in window of its grant (its
// ask withdrawn), clears its result files and ends its grant.
func (s *Server) shutGrant(g *activeGrant) {
	s.mu.Lock()
	if s.active == g {
		s.active = nil
	}
	w := s.signin
	if w != nil && w.grant == g.askID {
		s.signin = nil
	} else {
		w = nil
	}
	s.mu.Unlock()
	if w != nil {
		w.b.Stop()
		s.withdrawSignin(w)
	}
	g.b.Stop()
	s.clearGrantDir(g.askID)
	s.endGrant(g.askID)
}

// grantDirPrefix starts the name of a grant's output dir.
const grantDirPrefix = "grant-"

// grantDir is grant askID's output dir, under the server's.
func (s *Server) grantDir(askID int64) string {
	return filepath.Join(s.cfg.OutputDir, grantDirPrefix+strconv.FormatInt(askID, 10))
}

// clearGrantDir removes grant askID's dir with everything in it, once its
// browsers stopped: result files, downloads and anything else the child
// wrote hold page content of a grant that ended.
func (s *Server) clearGrantDir(askID int64) {
	if err := os.RemoveAll(s.grantDir(askID)); err != nil {
		s.logf("clearing the output of grant ask #%d: %v", askID, withoutPath(err)) // errno only
	}
}

// clearOutput removes every grant's dir (Close, after the browsers
// stopped), and a result file left directly in the output dir.
func (s *Server) clearOutput() {
	entries, err := os.ReadDir(s.cfg.OutputDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.logf("listing the output dir: %v", withoutPath(err))
		}
		return
	}
	failed := 0
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), grantDirPrefix) {
			if os.RemoveAll(filepath.Join(s.cfg.OutputDir, e.Name())) != nil {
				failed++
			}
		}
	}
	if err := removeLeftovers(s.cfg.OutputDir, outputFilePrefix, ""); err != nil {
		s.logf("clearing result files: %v", err) // counts and errno only
	}
	if failed > 0 {
		s.logf("clearing the output: %d grant dir(s) not removed", failed)
	}
}

// closeTool is browser_close: save the logins (unless save_logins is
// false), stop the browser, end the grant. A save that fails is returned,
// and the browser still stops and the grant still ends.
func (s *Server) closeTool(ctx context.Context, args map[string]any) (*mcp.CallToolResult, int64) {
	note, _ := s.settleSignin(ctx, true)
	g := s.current()
	if g == nil {
		// A grant still waiting for its answer ends too: it is never
		// honoured, and its ask goes. A failed read is no "nothing open":
		// the agent retries.
		p, ok, err := s.pendingGrant(ctx)
		if err != nil {
			s.logf("reading the pending grant at browser_close failed (%s)", errKind(err))
			return toolError(joinNotes(note, "the pending grant could not be read, so it may still be open: call browser_close again")), 0
		}
		if ok {
			s.endPendingGrant(p.AskID)
			return textResult(joinNotes(note, fmt.Sprintf("no browser was open; grant ask #%d withdrawn", p.AskID)), false), p.AskID
		}
		return textResult(joinNotes(note, "no browser was open"), false), 0
	}
	save := true
	if v, ok := args["save_logins"].(bool); ok {
		save = v
	}
	var saveErr error
	var saved savedLogins
	if save {
		saved, saveErr = s.saveLogins(ctx, g)
	}
	s.shutGrant(g)
	if saveErr != nil {
		s.logf("grant ask #%d: saving logins failed (%s)", g.askID, errKind(saveErr))
		return toolError(joinNotes(note, "browser closed and grant ended, but the logins were not saved, none of them: "+saveErr.Error())), g.askID
	}
	msg := "browser closed and grant ended"
	if save {
		msg += fmt.Sprintf("; logins of %d domain(s) saved", saved.saved)
		if saved.notLoaded > 0 {
			msg += fmt.Sprintf("; %d domain(s) left as saved before: this grant started without their saved logins", saved.notLoaded)
		}
		if saved.empty > 0 {
			msg += fmt.Sprintf("; %d domain(s) left as saved before: the browser holds no login for them", saved.empty)
		}
	}
	return textResult(joinNotes(note, msg), false), g.askID
}

// errKind is a store error for the log without its text (which may name a
// domain or quote an ask): busy, too many open asks, or its type.
func errKind(err error) string {
	switch {
	case db.IsBusy(err):
		return "database busy"
	case errors.Is(err, db.ErrTooManyOpenAsks):
		return "too many open asks"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	}
	if u := errors.Unwrap(err); u != nil {
		err = u
	}
	return fmt.Sprintf("%T", err)
}

func joinNotes(a, b string) string {
	if a == "" {
		return b
	}
	return a + "\n" + b
}

// savedLogins counts browser_close's save: domains saved, and domains
// left as they were because the grant never loaded their saved login or
// the browser holds nothing for them.
type savedLogins struct{ saved, notLoaded, empty int }

// saveLogins exports g's storage state (before any write) and upserts one
// browser_logins row (source session) per granted domain whose saved
// login the grant loaded and whose part of the state is not empty, in one
// short transaction: all saved or none. A domain the grant did not load
// (no cookies asked, the read failed) or that the browser holds nothing
// for keeps its saved row: saving would replace a login with nothing.
func (s *Server) saveLogins(ctx context.Context, g *activeGrant) (savedLogins, error) {
	var n savedLogins
	if len(g.loaded) == 0 {
		n.notLoaded = len(g.domains)
		return n, nil
	}
	raw, err := g.b.ExportState(ctx)
	if err != nil {
		return savedLogins{}, fmt.Errorf("exporting the browser's state: %s", sessionErrorKind(err))
	}
	var st StorageState
	if err := json.Unmarshal(raw, &st); err != nil {
		return savedLogins{}, errors.New("the browser's state does not parse")
	}
	rows := make([]db.BrowserLogin, 0, len(g.domains))
	for _, d := range g.domains {
		if !g.loaded[d] {
			n.notLoaded++
			continue
		}
		part := stateFor(st, []string{d})
		if len(part.Cookies) == 0 && len(part.Origins) == 0 {
			n.empty++
			continue
		}
		row, err := s.loginRow(d, st, "session")
		if err != nil {
			return savedLogins{}, err
		}
		rows = append(rows, row)
	}
	if len(rows) > 0 {
		if err := s.cfg.DB.UpsertBrowserLogins(ctx, rows); err != nil {
			return savedLogins{}, fmt.Errorf("saving the logins: %w", err)
		}
	}
	n.saved = len(rows)
	return n, nil
}

// loginRow is domain's part of st as its browser_logins row.
func (s *Server) loginRow(domain string, st StorageState, source string) (db.BrowserLogin, error) {
	part, err := json.Marshal(stateFor(st, []string{domain}))
	if err != nil {
		return db.BrowserLogin{}, err
	}
	return db.BrowserLogin{Domain: domain, StorageState: string(part), Source: source, UpdatedAt: s.now()}, nil
}

// Close ends the server: the calls in flight are cancelled (the sign-in
// window and the browser stop, so a child call returns ErrClosed) and
// waited for; then the sign-in ask is withdrawn, the result files go and
// every grant this server filed ends, so nothing it leaves can start a
// browser later; a grant ask still unanswered is withdrawn. No call files
// an ask or writes a result after it. A call refused after Close still
// writes its audit row, so the host closes the database only after the
// server has exited.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	g, w := s.active, s.signin
	s.active, s.signin = nil, nil
	s.mu.Unlock()
	s.stopLife()
	if w != nil {
		w.b.Stop()
	}
	if g != nil {
		g.b.Stop()
	}
	s.calls.Wait()
	if w != nil {
		s.withdrawSignin(w)
	}
	if g != nil {
		s.endGrant(g.askID)
	}
	s.clearOutput()
	ctx, cancel := context.WithTimeout(context.Background(), dbWriteTimeout)
	defer cancel()
	for {
		p, ok, err := s.pendingGrant(ctx)
		if err != nil {
			s.logf("reading the pending grant at close failed (%s)", errKind(err))
			return
		}
		if !ok {
			return
		}
		s.endPendingGrant(p.AskID)
	}
}

// endPendingGrant ends a grant no browser runs on and withdraws its ask
// while the owner has not answered it, in one transaction: an unanswered
// ask of an ended grant would wait for nothing, and a failure leaves the
// row and the ask as they were (this instance still holds the grant ended:
// no other instance honours it). An answered ask keeps its answer.
func (s *Server) endPendingGrant(askID int64) {
	s.mu.Lock()
	s.ended[askID] = true
	s.mu.Unlock()
	if err := s.cfg.DB.EndBrowserGrantWithdrawingAsk(s.cfg.WorkbenchID, askID, s.now()); err != nil {
		s.logf("ending the pending grant of ask #%d: %s", askID, errKind(err))
	}
}

// grantState is the storage state a grant starts with: the saved logins
// of its domains (unless it asked for none), merged with the chosen
// browser's cookies (an imported cookie wins over a saved one with the
// same name, domain and path), filtered to the granted domains. A failed
// read leaves its part out and says so; the browser still starts. loaded
// are the granted domains whose saved login it read (activeGrant.loaded):
// none for a grant with no cookies or a failed read; a domain whose row
// does not parse is left out.
func (s *Server) grantState(ctx context.Context, d decision) (StorageState, map[string]bool, []string) {
	st := emptyState()
	if d.cookies == cookiesNone {
		return st, nil, nil
	}
	var notes []string
	loaded := map[string]bool{}
	logins, err := s.cfg.DB.BrowserLoginsFor(ctx, d.domains)
	if err != nil {
		s.logf("reading saved logins: %v", err)
		notes = append(notes, "The saved logins could not be read; the browser starts without them.")
	} else {
		for _, dom := range d.domains {
			loaded[dom] = true
		}
	}
	// Rows overlap (example.com's row holds .example.com cookies, and so
	// does app.example.com's): merged oldest first, the newest row wins;
	// on a tie the later domain in name order, so the result never
	// depends on the read order.
	slices.SortStableFunc(logins, func(a, b db.BrowserLogin) int {
		if c := a.UpdatedAt.Compare(b.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Domain, b.Domain)
	})
	for _, l := range logins {
		var part StorageState
		if err := json.Unmarshal([]byte(l.StorageState), &part); err != nil {
			s.logf("saved login row does not parse (%d bytes): skipped", len(l.StorageState))
			delete(loaded, l.Domain)
			continue
		}
		st = mergeState(st, part)
	}
	if d.cookies == cookiesChrome || d.cookies == cookiesFirefox {
		imported, note := s.importCookies(ctx, d)
		if note != "" {
			notes = append(notes, note)
		}
		st = mergeState(st, imported)
	}
	return stateFor(st, d.domains), loaded, notes
}

// importCookies reads the chosen browser's cookies of d's domains under
// keychainDeadline. A failure (a refused or unanswered Keychain, an
// unknown cookie format, a profile that cannot be read) is an empty state
// and a note naming the kind of failure only.
func (s *Server) importCookies(ctx context.Context, d decision) (StorageState, string) {
	ctx, cancel := context.WithDeadline(ctx, s.now().Add(keychainDeadline))
	defer cancel()
	from := "Chrome"
	var st StorageState
	var err error
	if d.cookies == cookiesChrome {
		st, err = s.importChrome(ctx, s.keychain, d.domains)
	} else {
		from = "Firefox"
		st, err = s.importFirefox(ctx, d.domains)
	}
	if err == nil {
		return st, ""
	}
	var why string
	switch {
	case errors.Is(err, ErrKeychainRefused), ctx.Err() != nil:
		why = "the Keychain refused or did not answer in time"
	case errors.Is(err, ErrChromeKeyMissing):
		why = "Chrome's key is not in the Keychain"
	case errors.Is(err, ErrUnknownCookieVersion):
		why = "the cookies use a format this version does not read"
	default:
		why = "its profile could not be read"
	}
	s.logf("%s import failed: %s", from, why)
	return emptyState(), fmt.Sprintf("Cookies from %s were not imported (%s); the browser starts without them.", from, why)
}

// mergeState is a with b's cookies and origins added; b wins a cookie
// with the same name, domain and path, and an origin with the same URL.
func mergeState(a, b StorageState) StorageState {
	out := emptyState()
	type key struct{ name, domain, path string }
	at := map[key]int{}
	for _, c := range append(append([]Cookie(nil), a.Cookies...), b.Cookies...) {
		k := key{c.Name, c.Domain, c.Path}
		if i, ok := at[k]; ok {
			out.Cookies[i] = c
			continue
		}
		at[k] = len(out.Cookies)
		out.Cookies = append(out.Cookies, c)
	}
	origin := map[string]int{}
	for _, o := range append(append([]Origin(nil), a.Origins...), b.Origins...) {
		if i, ok := origin[o.Origin]; ok {
			out.Origins[i] = o
			continue
		}
		origin[o.Origin] = len(out.Origins)
		out.Origins = append(out.Origins, o)
	}
	return out
}

// stateFor is st cut to domains: a cookie a page of one of them gets (its
// domain is one of them or under one; or, for a domain cookie, a parent
// of one that is not a public suffix) and an origin on one of them.
func stateFor(st StorageState, domains []string) StorageState {
	out := emptyState()
	for _, c := range st.Cookies {
		if cookieFor(c.Domain, domains) {
			out.Cookies = append(out.Cookies, c)
		}
	}
	for _, o := range st.Origins {
		if o.Origin != blankPage && urlAllowed(o.Origin, domains) {
			out.Origins = append(out.Origins, o)
		}
	}
	return out
}

// cookieFor keeps the host-only distinction of a storage state: a domain
// without a leading dot is a host-only cookie, sent to that host alone,
// never to its subdomains; a parent's goes only as a domain cookie.
func cookieFor(cookieDomain string, domains []string) bool {
	hostOnly := !strings.HasPrefix(cookieDomain, ".")
	cd, err := db.BrowserDomain(strings.TrimPrefix(cookieDomain, "."))
	if err != nil || cd == "" {
		return false
	}
	if DomainAllowed(cd, domains) {
		return true
	}
	if hostOnly {
		return false
	}
	if ps, _ := publicsuffix.PublicSuffix(cd); ps == cd {
		return false
	}
	for _, d := range domains {
		if strings.HasSuffix(d, "."+cd) {
			return true
		}
	}
	return false
}
