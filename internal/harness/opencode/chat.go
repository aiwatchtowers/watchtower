package opencode

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/chatsandbox"
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

// Client is OpenCode for the chat, `ai query` and an automation's agent().
//
// Every call has a process and a session of its own, unless KeepSession: then
// the Client is one chat, whose turns share one process.
type Client struct {
	env        harness.Env
	signIn     signIn
	model      string
	dbPath     string
	readFolder string
	mcpArgs    []string
	mcpEnvVars []string
	childEnv   []string
	noServers  bool
	toolEvents bool
	keep       bool
	maxTurns   int
	gate       acpkit.PermissionGate

	mu     sync.Mutex
	images []string
	replay string
	shut   bool           // by Close: no call starts any more
	calls  sync.WaitGroup // the admitted ones; Add only under mu while not shut

	// busy has the token of the running turn; its holder owns live.
	busy   chan struct{}
	live   *agent
	closed context.Context // ends with Close
	close  context.CancelFunc
}

var _ ai.Provider = (*Client)(nil)

// NewClient is a Client on cfg's binary and workspace; its OpenCode reads
// dbPath through the watchtower MCP server ("" = no server). It asks OpenCode
// nothing yet; the first call checks the sign-in.
func NewClient(model, dbPath string, cfg *config.Config) *Client {
	c := &Client{env: harness.Env{Config: cfg}, model: model, dbPath: dbPath, busy: make(chan struct{}, 1)}
	c.closed, c.close = context.WithCancel(context.Background()) //nolint:gosec // G118: Close calls it
	return c
}

// SetMCPArgs sets the extra flags of the watchtower MCP server.
func (c *Client) SetMCPArgs(args []string) { c.mcpArgs = args }

// SetReadFolder makes every call a read-only look at folder ("" = not): its
// only tools are the folder tools of `watchtower mcp --read-folder`, with
// Watchtower's read tools on the client's database, or without them when it
// has none or runs with SetNoMCPServers. A folder call has a process of its
// own, also under KeepSession, uses no gate, and fails when that server did
// not live to the end of the answer. OpenCode does not run in folder.
func (c *Client) SetReadFolder(folder string) { c.readFolder = folder }

// SetMCPEnvVars names the variables of the child's environment handed to the
// watchtower MCP server.
func (c *Client) SetMCPEnvVars(names []string) { c.mcpEnvVars = names }

// SetNoMCPServers runs with no MCP server and no other tool at all, also when
// a gate is set; only a read folder's own tools stay (SetReadFolder).
func (c *Client) SetNoMCPServers() { c.noServers = true }

// SetChildEnv sets the environment OpenCode starts from.
func (c *Client) SetChildEnv(env []string) { c.childEnv = slices.Clone(env) }

// EmitToolEvents switches Query to the protocol-v2 chat events.
func (c *Client) EmitToolEvents() { c.toolEvents = true }

// SetGate puts every tool call to the owner. Without a gate the tools of the
// watchtower MCP server run unasked and all others are denied.
// Every SetGate is another gate: a kept chat sets it once (KeepSession).
func (c *Client) SetGate(ask ApproveFunc) { c.gate = newApprovalGate(ask) }

// KeepSession keeps one process and one session between the turns: a Query
// with the session id of the last one goes on in it. Any other id, a lost
// process, a change of the gate, the servers, the environment or the owner's
// provider definitions, or a restart of this one starts a new session with no
// memory of the old, under a new id. The system prompt goes in with a
// session's first turn only. The caller must Close the Client.
func (c *Client) KeepSession() { c.keep = true }

// SetReplay sets the chat so far for the next run only. It goes ahead of the
// message when the run starts a new session; one that goes on has it already.
func (c *Client) SetReplay(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replay = text
}

// SetMaxTurns ends a call that begins its model turn n+1, as a Budget
// failure.
func (c *Client) SetMaxTurns(n int) { c.maxTurns = n }

// Close ends the Client: every running call is cancelled, the kept session is
// deleted from OpenCode's database (best effort) and its process killed. It
// returns when no process of the Client is left, also when nobody drains the
// channels of a Query: that costs flushGrace. A call after it is refused. It
// can be called more than once, from any goroutine.
func (c *Client) Close() error {
	c.mu.Lock()
	c.shut = true
	c.mu.Unlock()
	c.close()
	c.calls.Wait()
	c.busy <- struct{}{}
	defer func() { <-c.busy }()
	c.drop(context.Background())
	return nil
}

// admit counts a call in, so that Close waits for it: call counts it out. The
// error is that of a closed Client.
func (c *Client) admit() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shut {
		return typeFailure(acpkit.ErrClosed)
	}
	c.calls.Add(1)
	return nil
}

// drop ends the kept agent. The caller holds busy.
func (c *Client) drop(ctx context.Context) {
	if c.live != nil {
		c.live.end(ctx)
		c.live = nil
	}
}

// SetImages sets the images of the next run only.
func (c *Client) SetImages(paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.images = slices.Clone(paths)
}

// takeNext is what was set for the next run only.
func (c *Client) takeNext() (images []string, replay string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	images, replay = c.images, c.replay
	c.images, c.replay = nil, ""
	return images, replay
}

func (c *Client) request(system, user string) turnRequest {
	images, replay := c.takeNext()
	r := turnRequest{
		env: c.env, signIn: &c.signIn, base: c.childEnv, model: c.model, system: system, user: user,
		replay: replay, images: images, gate: c.gate, maxTurns: c.maxTurns,
	}
	if c.readFolder != "" {
		r.folder, r.gate, r.tools = true, nil, ownTools
		r.mcp = []acpkit.MCPServer{c.watchtowerServer()}
		return r
	}
	if c.dbPath != "" && !c.noServers {
		r.mcp = []acpkit.MCPServer{c.watchtowerServer()}
		r.tools = ownTools
	}
	switch {
	case c.noServers:
		r.gate = nil
	case r.gate != nil:
		r.tools = gatedTools
	}
	return r
}

// folderOnly reports whether a folder call has nothing but the folder tools.
func (c *Client) folderOnly() bool { return c.noServers || c.dbPath == "" }

// serverArgs are the flags of the watchtower MCP server. The one of a folder
// call takes no other flag, so of mcpArgs only the config scope goes in, with
// the database; open adds its ready file.
func (c *Client) serverArgs() []string {
	switch {
	case c.readFolder == "":
		return append([]string{"mcp", "--db-path", c.dbPath}, c.mcpArgs...)
	case c.folderOnly():
		return []string{"mcp", "--read-folder", c.readFolder, "--folder-only"}
	}
	return append([]string{"mcp", "--read-folder", c.readFolder, "--db-path", c.dbPath}, acpkit.ConfigScope(c.mcpArgs)...)
}

// watchtowerServer is `watchtower mcp` for the client's calls. With a folder it
// gets the owner's variables that move the agents' folders.
func (c *Client) watchtowerServer() acpkit.MCPServer {
	bin, err := os.Executable()
	if err != nil {
		bin = "watchtower"
	}
	base := c.childEnv
	if base == nil {
		base = os.Environ()
	}
	env := map[string]string{}
	for _, kv := range base {
		if name, v, _ := strings.Cut(kv, "="); slices.Contains(c.mcpEnvVars, name) {
			env[name] = v
		}
	}
	if c.readFolder != "" {
		maps.Copy(env, chatsandbox.MovedAgentFolders(base))
	}
	return acpkit.MCPServer{Name: serverName, Command: bin, Env: env, Args: c.serverArgs()}
}

// call is one admitted turn, with toolsAreAnAnswer as in settle. The id is of the
// session the next turn can go on in, "" when there is none.
func (c *Client) call(ctx context.Context, r turnRequest, sessionID string, toolsAreAnAnswer bool, each func(ai.StreamChunk)) (text, id string, res turnResult, tokens llmusage.Tokens, err error) {
	defer c.calls.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.closed, cancel)()
	if !c.keep || r.folder {
		text, res, tokens, err = oneShot(ctx, r, toolsAreAnAnswer, each)
		return text, "", res, tokens, err
	}
	start := time.Now()
	refuse := func(err error) (string, string, turnResult, llmusage.Tokens, error) {
		_, res, tokens, err := settle(ctx, r, start, turnResult{}, &answer{}, toolsAreAnAnswer, err)
		return "", "", res, tokens, err
	}
	select {
	case c.busy <- struct{}{}:
		defer func() { <-c.busy }()
	case <-ctx.Done():
		return refuse(typeFailure(ctx.Err()))
	}
	if ctx.Err() != nil { // closed while it waited
		return refuse(typeFailure(ctx.Err()))
	}
	owner, err := readOwnerProviders(r.baseEnv())
	if err != nil {
		return refuse(err)
	}
	r.owner = &owner
	if c.live != nil && (sessionID != c.live.session.ID || !c.live.conn.Alive() || !c.live.serves(ctx, r)) {
		c.drop(ctx)
	}
	if c.live != nil {
		r.system = "" // the session has it from its first turn
	} else {
		r.user = r.replay + r.user
	}
	blocks, err := promptBlocks(r.system, r.user, r.images)
	if err != nil {
		return refuse(err)
	}
	if c.live == nil {
		if c.live, err = open(ctx, r); err != nil {
			c.live = nil
			return refuse(err)
		}
	}
	id = c.live.session.ID
	text, res, tokens, err = c.live.turn(ctx, r, start, blocks, toolsAreAnAnswer, each)
	if !c.live.conn.Alive() {
		c.drop(ctx)
	}
	return text, id, res, tokens, err
}

// Query implements ai.Provider. Without EmitToolEvents a tool step is only
// its boundary, the usage is left to the ledger, and the text behind a step
// has no blank line ahead of it: that reader starts the answer over there.
func (c *Client) Query(ctx context.Context, systemPrompt, userMessage, sessionID string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	textCh := make(chan ai.StreamChunk, 64)
	errCh := make(chan error, 1)
	sidCh := make(chan string, 1)
	r := c.request(systemPrompt, userMessage) // now: the caller may set the next turn's images while this one runs
	if err := c.admit(); err != nil {
		errCh <- err
		close(textCh)
		close(errCh)
		close(sidCh)
		return textCh, errCh, sidCh
	}

	grace := flushGrace
	go func() {
		defer close(textCh)
		defer close(errCh)
		defer close(sidCh)
		// A consumer that is gone must not hold the call: after a cancel it
		// has flushGrace for the rest.
		flush, stop := context.WithCancel(context.WithoutCancel(ctx))
		defer stop()
		expire := func() { time.AfterFunc(grace, stop) }
		defer context.AfterFunc(ctx, expire)()
		defer context.AfterFunc(c.closed, expire)()
		send := func(chunk ai.StreamChunk) {
			select {
			case textCh <- chunk:
			case <-flush.Done():
			}
		}
		if !c.toolEvents {
			send = plainText(send)
		}
		_, id, res, tokens, err := c.call(ctx, r, sessionID, c.toolEvents, send)
		if c.toolEvents && res.tokens != nil {
			send(ai.StreamChunk{Usage: &ai.TurnUsage{Model: res.model, Tokens: tokens}})
		}
		if err != nil {
			errCh <- err
			return
		}
		sidCh <- id
	}()
	return textCh, errCh, sidCh
}

// plainText is send for a reader of the text alone: no tool chunk, which it
// would take for an empty text, and no blank line behind a boundary.
func plainText(send func(ai.StreamChunk)) func(ai.StreamChunk) {
	fresh := false
	return func(chunk ai.StreamChunk) {
		switch {
		case chunk.Tool != nil:
			return
		case chunk.ToolBoundary:
			fresh = true
		case fresh:
			if chunk.Text = strings.TrimLeft(chunk.Text, "\n"); chunk.Text == "" {
				return
			}
			fresh = false
		}
		send(chunk)
	}
}

// flushGrace is how long a consumer gets for the rest of a cancelled turn.
var flushGrace = 2 * time.Second

// QuerySync implements ai.Provider.
func (c *Client) QuerySync(ctx context.Context, systemPrompt, userMessage, sessionID string) (string, *ai.Usage, error) {
	r := c.request(systemPrompt, userMessage)
	if err := c.admit(); err != nil {
		return "", nil, err
	}
	text, _, _, tokens, err := c.call(ctx, r, sessionID, false, func(ai.StreamChunk) {})
	if err != nil {
		return "", nil, err
	}
	return text, &ai.Usage{Tokens: tokens}, nil
}

// InvocationProfile marks a run without tools, or with the folder tools
// alone, as the reviewers' readonly one; any other keeps its tools and is
// routed only before it starts.
func (c *Client) InvocationProfile() providers.InvocationProfile {
	if c.noServers || c.readFolder != "" && c.folderOnly() {
		return providers.ReviewReadonly
	}
	return providers.ToolPreflight
}
