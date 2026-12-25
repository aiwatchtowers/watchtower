package opencode

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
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
	mcpArgs    []string
	mcpEnvVars []string
	childEnv   []string
	noServers  bool
	toolEvents bool
	keep       bool
	gate       acpkit.PermissionGate

	mu     sync.Mutex
	images []string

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

// SetMCPEnvVars names the variables of the child's environment handed to the
// watchtower MCP server.
func (c *Client) SetMCPEnvVars(names []string) { c.mcpEnvVars = names }

// SetNoMCPServers runs with no MCP server at all.
func (c *Client) SetNoMCPServers() { c.noServers = true }

// SetChildEnv sets the environment OpenCode starts from.
func (c *Client) SetChildEnv(env []string) { c.childEnv = slices.Clone(env) }

// EmitToolEvents switches Query to the protocol-v2 chat events.
func (c *Client) EmitToolEvents() { c.toolEvents = true }

// SetGate puts every tool call to the owner. Without a gate the tools that
// change something are denied and the others run unasked.
func (c *Client) SetGate(ask ApproveFunc) { c.gate = newApprovalGate(ask) }

// KeepSession keeps one process and one session between the turns: a Query
// with the session id of the last one goes on in it. Any other id, a lost
// process or a restart of this one starts a new session with no memory of the
// old, under a new id. The system prompt goes in with a session's first turn
// only. The caller must Close the Client.
func (c *Client) KeepSession() { c.keep = true }

// Close ends the chat: a running turn is cancelled, the kept session is
// deleted from OpenCode's database (best effort) and its process killed. No
// Query works after it. It can be called more than once.
func (c *Client) Close() error {
	c.close()
	c.busy <- struct{}{}
	defer func() { <-c.busy }()
	c.drop(context.Background())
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

func (c *Client) takeImages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	images := c.images
	c.images = nil
	return images
}

func (c *Client) request(system, user string) turnRequest {
	r := turnRequest{
		env: c.env, signIn: &c.signIn, base: c.childEnv, model: c.model, system: system, user: user,
		images: c.takeImages(), gate: c.gate,
	}
	if c.dbPath != "" && !c.noServers {
		r.mcp = []acpkit.MCPServer{c.watchtowerServer()}
	}
	return r
}

// watchtowerServer is `watchtower mcp` on the client's database.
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
	return acpkit.MCPServer{
		Name: "watchtower", Command: bin, Env: env,
		Args: append([]string{"mcp", "--db-path", c.dbPath}, c.mcpArgs...),
	}
}

// call is one turn, with toolsAreAnAnswer as in settle. The id is of the
// session the next turn can go on in, "" when there is none.
func (c *Client) call(ctx context.Context, r turnRequest, sessionID string, toolsAreAnAnswer bool, each func(ai.StreamChunk)) (text, id string, res turnResult, tokens llmusage.Tokens, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.closed, cancel)()
	if !c.keep {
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
	// The process carries the consent mark of the turn that started it.
	if c.live != nil && (sessionID != c.live.session.ID || !c.live.conn.Alive() || !slices.Equal(c.live.consent, aiconsent.ChildEnv(ctx))) {
		c.drop(ctx)
	}
	if c.live != nil {
		r.system = "" // the session has it from its first turn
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

	go func() {
		defer close(textCh)
		defer close(errCh)
		defer close(sidCh)
		// A consumer that is gone must not hold the call: after a cancel it
		// has flushGrace for the rest.
		flush, stop := context.WithCancel(context.WithoutCancel(ctx))
		defer stop()
		expire := func() { time.AfterFunc(flushGrace, stop) }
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
	text, _, _, tokens, err := c.call(ctx, c.request(systemPrompt, userMessage), sessionID, false, func(ai.StreamChunk) {})
	if err != nil {
		return "", nil, err
	}
	return text, &ai.Usage{Tokens: tokens}, nil
}

// InvocationProfile marks a run without tools as the reviewers' readonly one;
// any other keeps its tools and is routed only before it starts.
func (c *Client) InvocationProfile() providers.InvocationProfile {
	if c.noServers {
		return providers.ReviewReadonly
	}
	return providers.ToolPreflight
}
