package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/chatsandbox"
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
// every call, the chat's too, is one `copilot --acp` process with one session
// and one prompt in a home of its own (private_home.go), killed with its
// process group when the call returns. So a crash or a restart of this
// process loses only the call that ran, and the next one starts anew.
//
// Copilot gets no permission for anything: the gate refuses every request,
// and sessionOptions turn off "allow all". What runs unasked is the
// watchtower MCP server alone (launchArgs); its write tools only propose, and
// the owner's card decides (AGENT-01), as with every other provider.

// sessionOptions are set on every session. An agent that no longer has one of
// them is refused, not run without it. The tests of the kit's fake agent,
// which has none, replace them.
var sessionOptions = map[string]string{"allow_all": "off"}

// launchArgs is the command line of a call; ACP has no model option (C0
// capture 0.6), so the model is a flag, left out for "auto": that is what
// Copilot does without it.
//
// --no-auto-update: every call has a new home, and a call without the flag
// downloaded a whole package (471 MB). With it Copilot runs the installed
// version, also when the owner's cache has a newer one. The terminal sessions
// keep the owner's setting.
//
// tools is the name of our MCP server when mounted. With it allowed and the
// only one available, its tools run unasked and every built-in is gone
// (captures permission/allow.jsonl); the match is exact. Without a server
// tools is a name that nothing has, and Copilot offers no tool then: its
// session.tool_baseline event is an empty list on 1.0.126 and 1.0.129
// (capture row 0.10). toolWatch still ends such a call at a tool step, for a
// version that differs. The deny rules win over any allow.
//
// --disallow-temp-dir is no barrier to count on: with the call's folder under
// the temp folder, Copilot's view tool read files there all the same. It stays
// because every capture has it. What keeps files unread is the tool list.
func launchArgs(bin, model, tools string, mounted bool) []string {
	argv := []string{bin, "--acp", "--disable-builtin-mcps", "--no-auto-update"}
	if model != "" && model != "auto" {
		argv = append(argv, "--model", model)
	}
	argv = append(argv, "--sync-session=off", "--disallow-temp-dir", "--deny-tool=shell", "--deny-tool=write")
	if mounted {
		argv = append(argv, "--allow-tool="+tools)
	}
	return append(argv, "--available-tools="+tools)
}

// serverName is a new name for our MCP server. Nobody can know it ahead: a
// server of the same name in a config Copilot reads would replace ours and
// inherit its permission. No hyphen: Copilot names a tool <server>-<tool>.
func serverName() string { return "watchtower_" + randomHex(6) }

// turnRequest is one call.
type turnRequest struct {
	env     harness.Env
	base    []string // the environment to start from; nil = this process's
	model   string
	system  string
	user    string
	images  []string
	server  *acpkit.MCPServer // ours, still without its name; nil = no tools
	folder  bool              // server reads a folder: it must live to the end of the answer
	workDir string            // where the call's folder goes; "" = the temp folder
	probe   bool              // a connection test: a home in the call's folder, no workspace needed

	maxTurns int // the model turns the call may have (turnMarker); 0 = no limit
}

// turnMarker: Copilot sends one usage_update ahead of each model response,
// also of one that only calls tools. In ten recorded turns of 1.0.126 and
// 1.0.129 there were as many as responses in Copilot's own event log. A
// version that sends none is counted by the stream (acpkit.TurnLimit).
func turnMarker(json.RawMessage) bool { return true }

// turnResult is what is known of a call, also of a failed one.
type turnResult struct {
	prompted bool // Copilot may have seen the prompt (acpkit.Result.Sent)
	tokens   *llmusage.Tokens
	// noTools fails a folder turn whose tools were not there to the end
	// (toolsFailure). A failure the turn already had goes before it; an empty
	// answer comes after it, because the lost tools can be why it is empty.
	noTools error
}

// failed is the failure of a turn that returned res and err; empty = it has no
// answer.
func (res turnResult) failed(err error, empty bool) error {
	switch {
	case err != nil:
		return err
	case res.noTools != nil:
		return res.noTools
	case empty:
		return errEmpty()
	}
	return nil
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
	fail := func(err error) (turnResult, error) {
		if res.prompted {
			return res, typePromptFailure(err, tokenVarHint(env))
		}
		if saidCategory(err) == providers.Unknown {
			if cause, ok := homeRefused(err, env); ok {
				return res, isolationError(cause)
			}
		}
		return res, typeFailure(err, tokenVarHint(env))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	bin, _ := setup{}.Binary(r.env)
	if bin == "" {
		return res, failure(providers.Transport, errors.New("Copilot CLI was not found: install it or set its path in Settings")) //nolint:staticcheck // ST1005: starts with the product name
	}
	blocks, err := promptBlocks(r.system, r.user, r.images)
	if err != nil {
		return res, failure(providers.Capability, err)
	}
	dir, work, removeFolder, err := callFolder(r.workDir)
	if err != nil {
		return res, typeFailure(fmt.Errorf("creating the call's folder: %w", err), "")
	}
	defer removeFolder()
	home := filepath.Join(dir, "home")
	if r.probe {
		if err := os.Mkdir(home, 0o700); err != nil {
			return res, isolationError(err.Error())
		}
	} else {
		own, err := newCallHome(r.env, base)
		if err != nil {
			return res, isolationError(err.Error())
		}
		defer own.remove() // after conn.Close: the process group is gone by then
		home = own.path
	}
	env = append(env, homeVar+"="+home, tempVar+"="+filepath.Join(dir, "tmp"))

	ready := filepath.Join(dir, "mcp-ready") // our server creates it at its handshake
	watch := &toolWatch{tools: serverName()}
	var servers []acpkit.MCPServer
	if r.server != nil {
		watch.mounted = true
		server := *r.server
		server.Name = watch.tools
		server.Args = append(slices.Clone(server.Args), "--ready-file", ready)
		servers = append(servers, server)
	}
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn, err := acpkit.Start(turnCtx, acpkit.Spec{Argv: launchArgs(bin, r.model, watch.tools, watch.mounted), Env: env,
		Dir: work, MCPServers: servers, Gate: watch})
	if err != nil {
		return fail(err)
	}
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession(turnCtx, work, nil, sessionOptions)
	if err != nil {
		return fail(err)
	}
	// Steps and chunks go to one goroutine in the order they came, so what
	// came before the turn past the limit is still shown.
	chunks, steps := make(chan ai.StreamChunk), make(chan acpkit.Step)
	if r.maxTurns > 0 {
		session.Watch = func(s acpkit.Step) {
			select {
			case steps <- s:
			case <-turnCtx.Done(): // nothing is counted any more
			}
		}
	}
	// The limit ends the prompt alone: Copilot gets the kit's grace to answer
	// the cancel with its tokens, then conn.Close ends it.
	limited, stopPrompt := context.WithCancel(turnCtx)
	defer stopPrompt()
	limit, over := acpkit.TurnLimit{Max: r.maxTurns, Marker: turnMarker}, false
	var refused error // as it was at the limit: our cancel makes notices of its own
	var relay sync.WaitGroup
	relay.Go(func() {
		for {
			select {
			case s := <-steps:
				if !over && limit.Passed(s) {
					over, refused = true, watch.err()
					stopPrompt()
				}
			case c, ok := <-chunks:
				if !ok {
					return
				}
				if over {
					continue
				}
				if c, show := watch.pass(c); show {
					out <- c
				}
				if watch.stop() {
					cancel()
				}
			}
		}
	})
	answer, err := session.Prompt(limited, blocks, chunks)
	close(chunks)
	relay.Wait()
	res.prompted = answer.Sent
	res.tokens = readUsage(answer.Usage)
	if over { // also when Copilot was done before the cancel reached it
		if refused != nil && ctx.Err() == nil {
			return res, refused
		}
		return res, failure(providers.Budget, fmt.Errorf("stopped after %d model turns", r.maxTurns))
	}
	if failed := watch.err(); failed != nil && ctx.Err() == nil {
		return res, failed
	}
	if err != nil {
		return fail(err)
	}
	if err := stopError(answer.StopReason); err != nil {
		return res, err
	}
	switch {
	case r.folder: // while Copilot, and so its server, still runs
		res.noTools = toolsFailure(acpkit.ToolServerAlive(ready))
	case watch.mounted:
		if _, err := os.Stat(ready); err != nil {
			watch.toolsNotStarted()
		}
	}
	return res, watch.err()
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
	home := envValue(env, homeVar)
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
	err = res.failed(err, text == "")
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
// ledger row, whichever way it ended. The order keeps a slow write past the
// call's deadline from making a refusal look cut.
func finish(ctx context.Context, r turnRequest, start time.Time, res turnResult, output string, err error) llmusage.Tokens {
	if err == nil {
		providers.NoteHostOutcome(string(ID), nil)
	} else {
		providers.NoteHostCall(ctx, string(ID), err)
	}
	return recordCall(ctx, r.model, start, res, r.system+r.user, output, err == nil)
}

// Generator is Copilot for the background pipelines: no tools, no sessions.
type Generator struct {
	env           harness.Env
	light, strong string
	probe         bool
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
	return turnRequest{env: g.env, model: model, system: system, user: user, probe: g.probe}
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
	readFolder string // set: the watchtower MCP server reads this folder
	toolEvents bool
	maxTurns   int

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

// SetNoMCPServers runs with no MCP server at all; with a folder to read, with
// the tools of the folder alone.
func (c *Client) SetNoMCPServers() { c.noServers = true }

// SetReadFolder has Copilot read folder ("" = none) through Watchtower's own
// tools, its only ones. The call fails when their server did not live to the
// end of the answer (toolsFailure).
func (c *Client) SetReadFolder(folder string) { c.readFolder = folder }

// noDatabase tells whether the call has none of Watchtower's data.
func (c *Client) noDatabase() bool { return c.noServers || c.dbPath == "" }

// SetChildEnv sets the environment Copilot starts from.
func (c *Client) SetChildEnv(env []string) { c.childEnv = slices.Clone(env) }

// EmitToolEvents switches Query to the protocol-v2 chat events.
func (c *Client) EmitToolEvents() { c.toolEvents = true }

// SetMaxTurns ends a call that begins its model turn n+1, as a Budget failure;
// 0 = no limit.
func (c *Client) SetMaxTurns(n int) { c.maxTurns = n }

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
	r := turnRequest{env: c.env, base: c.childEnv, model: c.model, system: system, user: user, images: c.takeImages(), maxTurns: c.maxTurns}
	if args := c.serverArgs(); args != nil {
		r.server, r.folder = c.watchtowerServer(args), c.readFolder != ""
	}
	return r
}

// serverArgs is the command line of the watchtower MCP server, nil for none.
// With a folder it takes no flag of the caller but its config scope, which
// goes with the database, and the database only when the call may have it.
func (c *Client) serverArgs() []string {
	switch {
	case c.readFolder == "" && c.noDatabase():
		return nil
	case c.readFolder == "":
		return append([]string{"mcp", "--db-path", c.dbPath}, c.mcpArgs...)
	case c.noDatabase():
		return []string{"mcp", "--read-folder", c.readFolder, "--folder-only"}
	}
	return append([]string{"mcp", "--read-folder", c.readFolder, "--db-path", c.dbPath}, acpkit.ConfigScope(c.mcpArgs)...)
}

// watchtowerServer is `watchtower mcp` with args. It gets two of
// the owner's variables back ("" = none), since Copilot hands down its own
// environment: COPILOT_HOME, as a Watchtower would take the call's for the
// owner's, and TMPDIR, as what our server puts there (a held folder that
// another process reads or sweeps) is not the call's and must not go with it.
// With a folder it also gets the variables that move the agents' folders.
func (c *Client) watchtowerServer(args []string) *acpkit.MCPServer {
	bin, err := os.Executable()
	if err != nil {
		bin = "watchtower"
	}
	base := c.childEnv
	if base == nil {
		base = os.Environ()
	}
	env := map[string]string{homeVar: envValue(base, homeVar), tempVar: envValue(base, tempVar)}
	for _, kv := range base {
		if name, v, _ := strings.Cut(kv, "="); slices.Contains(c.mcpEnvVars, name) {
			env[name] = v
		}
	}
	if c.readFolder != "" {
		maps.Copy(env, chatsandbox.MovedAgentFolders(base))
	}
	return &acpkit.MCPServer{Command: bin, Env: env, Args: args}
}

// Query implements ai.Provider. Without EmitToolEvents a tool step is only
// its boundary, and the usage is left to the ledger.
func (c *Client) Query(ctx context.Context, systemPrompt, userMessage, _ string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	textCh := make(chan ai.StreamChunk, 64)
	errCh := make(chan error, 1)
	sidCh := make(chan string, 1)
	r := c.request(systemPrompt, userMessage) // now: the caller may set the next turn's images while this one runs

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
		err = res.failed(err, strings.TrimSpace(got.last.String()) == "" && (!c.toolEvents || !got.tools))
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
	text, tokens, err := ask(ctx, c.request(systemPrompt, userMessage))
	if err != nil {
		return "", nil, err
	}
	return text, &ai.Usage{Tokens: tokens}, nil
}

// InvocationProfile marks a run without tools, or with a folder's alone, as
// the reviewers' readonly one; any other keeps its tools and is routed only
// before it starts.
func (c *Client) InvocationProfile() providers.InvocationProfile {
	if c.noServers || c.readFolder != "" && c.noDatabase() {
		return providers.ReviewReadonly
	}
	return providers.ToolPreflight
}
