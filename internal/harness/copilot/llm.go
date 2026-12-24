package copilot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// The LLM transport (spec 2026-12-13-copilot-harness-design, Decision D):
// every call is one `copilot --acp` process with one session and one prompt,
// killed with its process group when the call returns. So a crash or a
// restart of this process loses only the call that ran, and the next one
// starts anew. Copilot writes each session to its home; a background call's
// is removed with the call (session_state.go).
//
// Copilot gets no permission for anything: the kit rejects every request
// without a Gate, and sessionOptions turn off the owner's own "allow all".
// What it may do unasked (read files) happens in an empty folder.

// sessionOptions are set on every session. An agent that no longer has one of
// them is refused, not run without it. The tests of the kit's fake agent,
// which has none, replace them.
var sessionOptions = map[string]string{"allow_all": "off"}

// launchArgs is the command line of a call; ACP has no model option (C0
// capture 0.6), so the model is a flag.
func launchArgs(bin, model string) []string {
	argv := []string{bin, "--acp", "--disable-builtin-mcps"}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	return argv
}

// turnRequest is one call.
type turnRequest struct {
	env     harness.Env
	base    []string // the environment to start from; nil = this process's
	model   string
	system  string
	user    string
	images  []string
	mcp     []acpkit.MCPServer
	private bool   // a background role: Watchtower's own Copilot home
	workDir string // where the call's empty folder goes; "" = the temp folder
}

// turnResult is what is known of a call, also of a failed one.
type turnResult struct {
	ran      bool // a process was started: the call counts
	prompted bool // the prompt was sent
	tokens   *llmusage.Tokens
}

// turn runs r and sends its answer to out, which stays open. The error is
// typed (typeFailure).
func turn(ctx context.Context, r turnRequest, out chan<- ai.StreamChunk) (turnResult, error) {
	var res turnResult
	base := r.base
	if base == nil {
		base = os.Environ()
	}
	env := childEnv(ctx, base)
	home := "" // the private home; "" = the owner's, where nothing is removed
	if r.private {
		var err error
		if home, err = backgroundHome(r.env); err != nil {
			return res, err
		}
		env = withEnv(env, []string{homeVar + "=" + home})
	}
	bin, _ := setup{}.Binary(r.env)
	if bin == "" {
		return res, failure(providers.Transport, errors.New("Copilot CLI was not found: install it or set its path in Settings")) //nolint:staticcheck // ST1005: starts with the product name
	}
	blocks, err := promptBlocks(r.system, r.user, r.images)
	if err != nil {
		return res, failure(providers.Capability, err)
	}
	dir, remove, err := emptyDir(r.workDir)
	if err != nil {
		return res, typeFailure(fmt.Errorf("creating the call's folder: %w", err), "")
	}
	defer remove()

	fail := func(err error) (turnResult, error) {
		if r.private && !res.prompted {
			if cause, ok := homeRefused(err, env); ok {
				return res, isolationError(cause)
			}
		}
		return res, typeFailure(err, tokenVarHint(env))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	sessionID := ""
	if home != "" {
		lease, err := leaseSessions(ctx, home)
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		if err != nil {
			return res, isolationError(err.Error())
		}
		defer lease.release() // last: the process group is gone by then
		defer func() { lease.remove(sessionID) }()
	}
	conn, err := acpkit.Start(ctx, acpkit.Spec{Argv: launchArgs(bin, r.model), Env: env, Dir: dir, MCPServers: r.mcp})
	if err != nil {
		// ctx was fine, so all that keeps a process from starting is this.
		res.ran = !strings.HasPrefix(err.Error(), "starting the acp agent: ")
		return fail(err)
	}
	res.ran = true
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession(ctx, dir, nil, sessionOptions)
	if err != nil {
		return fail(err)
	}
	sessionID = session.ID
	res.prompted = true
	answer, err := session.Prompt(ctx, blocks, out)
	res.tokens = readUsage(answer.Usage)
	if err != nil {
		return fail(err)
	}
	return res, stopError(answer.StopReason)
}

// homeRefused tells whether Copilot refused to work in the private home of
// env: it failed before the prompt and named the folder or its variable.
// UNVERIFIED text: 1.0.125 accepts the home (C0 capture 0.6). A version that
// only loses the sign-in there reads as signed out, since it says no more.
func homeRefused(err error, env []string) (cause string, ok bool) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", false
	}
	text := err.Error()
	var rpc *acpkit.RPCError
	if errors.As(err, &rpc) {
		text = rpc.Message + " " + string(rpc.Data)
	}
	home := ""
	for _, kv := range env {
		if v, found := strings.CutPrefix(kv, homeVar+"="); found {
			home = v
		}
	}
	if !strings.Contains(text, homeVar) && (home == "" || !strings.Contains(text, home)) {
		return "", false
	}
	return err.Error(), true
}

// stopError is the failure of a turn that ended with a reason other than its
// own end; the kit reports those without an error.
func stopError(reason string) error {
	category := providers.InvalidOutput
	switch reason {
	case "end_turn":
		return nil
	case "cancelled":
		category = providers.Cancelled
	case "refusal":
		category = providers.Policy
	case "max_turn_requests":
		category = providers.Budget
	}
	return failure(category, logredact.Errorf("Copilot stopped before the end of its answer: %s", logredact.Text(reason)))
}

// promptBlocks is the prompt: the system prompt ahead of the request, since
// ACP has no place of its own for it, then the images. The text never starts
// with "/": Copilot runs a prompt that does as one of its own commands, and
// "/allow-all" is one.
func promptBlocks(system, user string, images []string) ([]acpkit.ContentBlock, error) {
	text := "Request:\n\n" + user
	if system != "" {
		text = "Instructions:\n\n" + system + "\n\n" + text
	}
	blocks := []acpkit.ContentBlock{{Text: text}}
	for _, path := range images {
		if err := digest.CheckImageFile(path); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading the image: %w", err)
		}
		mime := http.DetectContentType(data)
		if !strings.HasPrefix(mime, "image/") {
			return nil, errors.New("the attached file is no image Copilot can read")
		}
		blocks = append(blocks, acpkit.ContentBlock{Data: data, MIMEType: mime})
	}
	return blocks, nil
}

// answer collects a turn's text.
type answer struct {
	all   strings.Builder // everything, for the estimate
	last  strings.Builder // since the last tool step: the final answer
	tools bool            // a tool step ran
}

func (a *answer) add(c ai.StreamChunk) {
	if c.ToolBoundary {
		a.last.Reset()
	}
	a.tools = a.tools || c.Tool != nil || c.ToolBoundary
	a.all.WriteString(c.Text)
	a.last.WriteString(c.Text)
}

// ask runs r for a caller that wants only the final answer. It leaves the
// call's ledger row and the host's route note, and returns the typed error.
func ask(ctx context.Context, r turnRequest) (string, llmusage.Tokens, error) {
	var got answer
	start := time.Now()
	res, err := stream(ctx, r, func(c ai.StreamChunk) { got.add(c) })
	text := strings.TrimSpace(got.last.String())
	if err == nil && text == "" {
		err = errEmpty()
	}
	tokens := finish(ctx, r, start, res, got.all.String(), err)
	if err != nil {
		return "", llmusage.Tokens{}, providers.ContextFailure(string(ID), ctx, err)
	}
	return text, tokens, nil
}

func errEmpty() error {
	return failure(providers.InvalidOutput, errors.New("Copilot returned an empty result")) //nolint:staticcheck // ST1005: starts with the product name
}

// stream is turn with each chunk given to each.
func stream(ctx context.Context, r turnRequest, each func(ai.StreamChunk)) (turnResult, error) {
	chunks := make(chan ai.StreamChunk)
	var reader sync.WaitGroup
	reader.Go(func() {
		for c := range chunks {
			each(c)
		}
	})
	res, err := turn(ctx, r, chunks)
	close(chunks)
	reader.Wait()
	return res, err
}

// finish notes how the call went for the host's status, then writes its
// ledger row if a process ran. The order keeps a slow write past the call's
// deadline from making a refusal look cut.
func finish(ctx context.Context, r turnRequest, start time.Time, res turnResult, output string, err error) llmusage.Tokens {
	if err == nil {
		providers.NoteHostOutcome(string(ID), nil)
	} else {
		providers.NoteHostCall(ctx, string(ID), err)
	}
	return recordCall(ctx, r.model, start, res, r.system+r.user, output, err == nil && res.ran)
}

// Generator is Copilot for the background pipelines: no tools of ours, no
// sessions, always in the private home.
type Generator struct {
	env           harness.Env
	light, strong string
}

// NewGenerator is a Generator on cfg's binary and workspace.
func NewGenerator(light, strong string, cfg *config.Config) *Generator {
	return &Generator{env: harness.Env{Config: cfg}, light: light, strong: strong}
}

func (g *Generator) request(ctx context.Context, system, user string) turnRequest {
	model := g.strong
	if digest.TierForContext(ctx) == digest.TierLight {
		model = g.light
	}
	return turnRequest{env: g.env, model: model, system: system, user: user, private: true}
}

// Generate implements digest.Generator. A Copilot conversation is never
// resumed, so the session id is empty.
func (g *Generator) Generate(ctx context.Context, systemPrompt, userMessage, _ string) (string, *digest.Usage, string, error) {
	text, usage, err := generate(ctx, g.request(ctx, systemPrompt, userMessage))
	return text, usage, "", err
}

// GenerateWithImage is Generate with one image, with the call's folder under
// the digest.WithWorkDir root.
func (g *Generator) GenerateWithImage(ctx context.Context, systemPrompt, userMessage, imagePath, _ string) (string, *digest.Usage, error) {
	root, ok := digest.WorkDirFromContext(ctx)
	if !ok {
		return "", nil, errors.New("image call without a work directory (digest.WithWorkDir)")
	}
	if err := fsutil.MakePrivateDir(root); err != nil {
		return "", nil, fmt.Errorf("creating the media work root: %w", err)
	}
	r := g.request(ctx, systemPrompt, userMessage)
	r.images, r.workDir = []string{imagePath}, root
	return generate(ctx, r)
}

func generate(ctx context.Context, r turnRequest) (string, *digest.Usage, error) {
	text, tokens, err := ask(ctx, r)
	if err != nil {
		return "", nil, err
	}
	return text, &digest.Usage{Model: r.model, Tokens: tokens}, nil
}

// InvocationProfile identifies text generation as an isolated batch call.
func (g *Generator) InvocationProfile() providers.InvocationProfile { return providers.BatchText }

// Client is Copilot for the chat, `ai query` and an automation's agent().
type Client struct {
	env        harness.Env
	model      string
	dbPath     string
	mcpArgs    []string
	mcpEnvVars []string
	childEnv   []string
	noServers  bool
	background bool
	toolEvents bool

	mu     sync.Mutex
	images []string
}

var _ ai.Provider = (*Client)(nil)

// NewClient is a Client on cfg's binary and workspace; its Copilot reads
// dbPath through the watchtower MCP server ("" = no server).
func NewClient(model, dbPath string, cfg *config.Config) *Client {
	return &Client{env: harness.Env{Config: cfg}, model: model, dbPath: dbPath}
}

// SetMCPArgs sets the extra flags of the watchtower MCP server.
func (c *Client) SetMCPArgs(args []string) { c.mcpArgs = args }

// SetMCPEnvVars names the variables of the child's environment handed to the watchtower MCP server.
func (c *Client) SetMCPEnvVars(names []string) { c.mcpEnvVars = names }

// SetNoMCPServers runs with no MCP server at all. The owner's own are in the
// owner's home, so such a run uses the private one.
func (c *Client) SetNoMCPServers() { c.noServers = true }

// SetBackground marks a background role: the private home, whoever asks.
func (c *Client) SetBackground() { c.background = true }

// SetChildEnv sets the environment Copilot starts from.
func (c *Client) SetChildEnv(env []string) { c.childEnv = slices.Clone(env) }

// EmitToolEvents switches Query to the protocol-v2 chat events.
func (c *Client) EmitToolEvents() { c.toolEvents = true }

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

func (c *Client) request(ctx context.Context, system, user string) turnRequest {
	origin, _ := aiconsent.OriginOf(ctx)
	r := turnRequest{
		env: c.env, base: c.childEnv, model: c.model, system: system, user: user, images: c.takeImages(),
		private: c.background || c.noServers || origin == aiconsent.OriginBackground,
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

// Query implements ai.Provider. Without EmitToolEvents a tool step is only
// its boundary, and the usage is left to the ledger.
func (c *Client) Query(ctx context.Context, systemPrompt, userMessage, _ string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	textCh := make(chan ai.StreamChunk, 64)
	errCh := make(chan error, 1)
	sidCh := make(chan string, 1)
	r := c.request(ctx, systemPrompt, userMessage) // now: the caller may set the next turn's images while this one runs

	go func() {
		defer close(textCh)
		defer close(errCh)
		defer close(sidCh)
		var got answer
		// A consumer that is gone must not hold the call: after a cancel it
		// has flushGrace for the rest.
		flush, stop := context.WithCancel(context.WithoutCancel(ctx))
		defer stop()
		defer context.AfterFunc(ctx, func() { time.AfterFunc(flushGrace, stop) })()
		send := func(chunk ai.StreamChunk) {
			select {
			case textCh <- chunk:
			case <-flush.Done():
			}
		}
		start := time.Now()
		res, err := stream(ctx, r, func(chunk ai.StreamChunk) {
			got.add(chunk)
			if chunk.Tool == nil || c.toolEvents {
				send(chunk)
			}
		})
		// In the chat the tool steps can be the whole visible reply.
		if err == nil && strings.TrimSpace(got.last.String()) == "" && (!c.toolEvents || !got.tools) {
			err = errEmpty()
		}
		tokens := finish(ctx, r, start, res, got.all.String(), err)
		if c.toolEvents && res.tokens != nil {
			send(ai.StreamChunk{Usage: &ai.TurnUsage{Model: r.model, Tokens: tokens}})
		}
		if err != nil {
			errCh <- providers.ContextFailure(string(ID), ctx, err)
			return
		}
		sidCh <- "" // no session is ever resumed
	}()
	return textCh, errCh, sidCh
}

// flushGrace is how long a consumer gets for the rest of a cancelled turn.
const flushGrace = 2 * time.Second

// QuerySync implements ai.Provider.
func (c *Client) QuerySync(ctx context.Context, systemPrompt, userMessage, _ string) (string, *ai.Usage, error) {
	text, tokens, err := ask(ctx, c.request(ctx, systemPrompt, userMessage))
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
