package cmd

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"watchtower/internal/agentloop"
	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/claude"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/providers/transport"
	"watchtower/internal/slacklive"
	"watchtower/internal/specreview"
	"watchtower/internal/tools"
)

// This file is cmd's half of the one client factory (spec 2026-11-05 §3.4,
// LLMTRANSPORT-01): the constructors that need cmd's wiring — a chat
// session's backend, an automation agent() child, the spec reviewer, the
// runtime-B loop — and the few rules that belong to one transport. It is
// the only file in cmd that names a transport or builds an adapter's
// client; internal/providers/transport has the generators and queriers.

// transportWiring is a transport's cmd constructors.
type transportWiring struct {
	// newChatBackend is the `ai session` backend.
	newChatBackend func(sessionWiring) (chat.Backend, error)
	// newAgentClient is the headless child of one automation agent() call
	// with its cleanup; nil = no CLI child (agent() runs the runtime-B
	// loop in process).
	newAgentClient func(agentClientWiring) (ai.Provider, func(), error)
	// slackLive is the transport's Slack Live half (#1709); nil = the
	// transport reaches no Slack connector of the owner's.
	slackLive *slackLiveWiring
	// queryChatGate puts a one-shot chat run's built-ins behind the chat's
	// permission gate (#2595, with ai.ChatBuiltinsOn) and returns the
	// gate's cleanup; nil = the transport has no gate (its chat runs keep
	// their own flags).
	queryChatGate func(q ai.Provider, w queryGateWiring) (ai.Provider, func(), error)
	// readFolderSandbox puts a read-folder run outside the gate (no
	// --tools chat, or the chat built-ins off) inside the chat's file
	// sandbox; nil = the transport has its own (codex's read-only sandbox).
	readFolderSandbox func(q ai.Provider, folder string, warn io.Writer) (ai.Provider, error)
	// onThisMac checks that the transport's server runs model on this Mac;
	// what it cannot confirm is false. nil = its models never run here.
	onThisMac func(ctx context.Context, cfg *config.Config, model string) bool
}

// queryGateWiring is what a one-shot chat run's gate is built from.
type queryGateWiring struct {
	cfg        *config.Config
	dbPath     string
	readFolder string
	warn       io.Writer
}

// slackLiveWiring is a transport's Slack Live half: how `slack live probe`
// checks its own Slack connector (prepare: the probe to run, or a fixed
// verdict when policy or the owner's switches keep the connector off; the
// CLI it runs and that CLI's PATH), and whether a main chat on it may use
// the connector (chat).
type slackLiveWiring struct {
	prepare func(cfg *config.Config) slacklive.Probe
	binary  func(cfg *config.Config) string
	path    func() string
	chat    func(slackLiveChatInput) slackLiveChat
}

var (
	claudeSlackLiveWiring = &slackLiveWiring{prepare: claudeSlackLiveProbe,
		binary: func(cfg *config.Config) string { return claude.FindBinary(cfg.ClaudePath) }, path: claude.RichPATH,
		chat: claudeSlackLiveChat}
	codexSlackLiveWiring = &slackLiveWiring{prepare: codexSlackLiveProbe,
		binary: func(cfg *config.Config) string { return codex.FindBinary(cfg.CodexPath) }, path: codex.RichPATH,
		chat: codexSlackLiveChat}
)

// wirings is every registry provider's cmd wiring, by id: the ones written
// here, and moduleWiring for the modules that build their own clients
// (registered by now: the transport package imports them all). It covers the
// registry exactly (TestLLMTRANSPORT01_WiringCoversRegistry), so wiringFor
// never meets a registered provider it cannot wire.
var wirings = llmclient.WithBuilders(map[string]transportWiring{
	"claude": {newChatBackend: newClaudeChatBackend, newAgentClient: newClaudeAgentClient, slackLive: claudeSlackLiveWiring,
		queryChatGate: newClaudeQueryChatGate, readFolderSandbox: sandboxClaudeReadFolder},
	"codex":  {newChatBackend: newCodexChatBackend, newAgentClient: newCodexAgentClient, slackLive: codexSlackLiveWiring},
	"ollama": {newChatBackend: newRuntimeBChatBackend, onThisMac: serverOnThisMac},
}, moduleWiring)

// moduleWiring is the wiring of a module that builds its own clients. Its
// chat has the watchtower server on the session's open database; the turn
// backend keeps one session of a client that can (and closes it), and else
// every turn is a call of its own, as codex's. No approval gate: a module
// with Caps.ChatGate needs a wiring of its own.
func moduleWiring(h harness.Harness, b llmclient.Builder) transportWiring {
	return transportWiring{
		newChatBackend: func(w sessionWiring) (chat.Backend, error) {
			file, err := chat.DatabaseFile(w.database)
			if err != nil {
				return nil, err
			}
			c := b.NewQuerier(transport.Options{Config: w.cfg, Model: w.model, DBPath: cmp.Or(file, w.dbPath), MCPArgs: w.mcpArgs})
			return chat.NewTurnBackend(c, w.database, w.conv.ID, chat.WithSystemPrompt(w.prompt)), nil
		},
		newAgentClient: func(a agentClientWiring) (ai.Provider, func(), error) {
			if a.live != nil {
				a.live.off(providers.ByID(string(h.ID())).DisplayName + " has no Slack connector")
			}
			return b.NewAgentClient(transport.Options{Config: a.cfg, Model: a.model, DBPath: a.dbPath, MCPArgs: a.mcpArgs,
				MCPEnvVars: automationAgentServerEnv, ChildEnv: a.env, MaxTurns: automationAgentMaxTurns})
		},
	}
}

// wiringFor is provider id's wiring. An empty id, or one nothing knows, is
// the default provider's, as providers.ByID resolves it. A known id with no
// transport (transport.Unwired: a registered LLM harness module this
// binary does not wire) gets a refusing wiring — its chat backend and agent
// client fail with transport.ErrUnwired — never another transport's. A
// registry provider with no row is a bug the completeness test catches,
// and panics here.
func wiringFor(id string) transportWiring {
	if transport.Unwired(id) {
		err := transport.UnwiredError(id)
		return transportWiring{
			newChatBackend: func(sessionWiring) (chat.Backend, error) { return nil, err },
			newAgentClient: func(agentClientWiring) (ai.Provider, func(), error) { return nil, func() {}, err },
		}
	}
	p := providers.ByID(id).ID
	w, ok := wirings[p]
	if !ok {
		panic("transport wiring: no constructors for provider " + p)
	}
	return w
}

// slackLiveFor is provider id's Slack Live wiring, exactly by id (no
// default-provider fallback: a probe must run the transport the owner
// named); false when the id is unknown or its transport has none.
func slackLiveFor(id string) (*slackLiveWiring, bool) {
	w, ok := wirings[id]
	return w.slackLive, ok && w.slackLive != nil
}

// slackLiveProviders is every provider id with a Slack Live wiring, sorted.
func slackLiveProviders() []string {
	var ids []string
	for id, w := range wirings {
		if w.slackLive != nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func serverOnThisMac(ctx context.Context, cfg *config.Config, model string) bool {
	server := localserver.Registered()
	st, err := server.CheckOnThisMac(ctx, server.ServerAddress(cfg.AI), model)
	return err == nil && st.OnThisMac
}

// keepOnThisMac marks a turn whose prompt may go only to a model on this Mac,
// after onThisMac found it there: its requests connect to this Mac only, and
// the tool loop checks the model again before each one.
func keepOnThisMac(ctx context.Context) context.Context {
	return localserver.WithCallOptions(ctx, localserver.CallOptions{})
}

// quickConnectionEnv is the environment a provider's child carries the
// owner's Quick Connections in, when the transport constrains it: a codex
// launch passes each server's env through its own environment, so a
// connection it cannot carry (codex.EnvConflicts) is left out
// (codexEnvSkips). nil = no constraint.
func quickConnectionEnv(provider string) []string {
	if providers.ByID(provider).ID == "codex" {
		return os.Environ()
	}
	return nil
}

// newClaudeChatBackend is the warm claude session. Its child runs in the
// chat's folder (resolveChatPlace: the workbench's home folder or its own
// chat-work/<id>, fixed for the session's life) inside the file sandbox;
// without the sandbox it gets no built-in that touches a file or runs a
// command, and its first turn says so.
func newClaudeChatBackend(w sessionWiring) (chat.Backend, error) {
	// The session's open handle, never the configured name again: a link
	// retargeted since the open cannot mount another database's Quick
	// Connections.
	ext := loadExternalMCPServersFrom(w.cfg, w.database, nil)
	if w.onMounted != nil {
		w.onMounted(ext)
	}
	place, err := resolveChatPlace(w.database, w.conv.ID, w.conv.ContextType, w.conv.ContextID,
		aiSessionFlagChatWorkbench, "", w.warn)
	if err != nil {
		return nil, fmt.Errorf("preparing the chat's folder: %w", err)
	}
	if w.claudeAI.publish != nil {
		// A relative publish path resolves where the child runs.
		w.claudeAI.publish.SetCwd(place.cwd)
	}
	// The child runs in the chat's folder: its MCP server gets the file the
	// handle has open, never a relative path.
	w.mcpDBPath = place.dbFile
	opts := claudeSessionOptions(w, ext)
	opts.WorkDir, opts.WorkbenchWorkDir = place.cwd, place.folder
	sandbox, err := chatSandboxFor(place.cwd)
	if err != nil {
		warnSandboxless(w.warn, err)
		opts = withoutBuiltins(opts, ext)
	} else {
		opts.Sandbox = sandbox
	}
	builtins := sandbox != nil && ai.ChatBuiltinsOn()
	release := place.release
	if w.claudeAI.mode.On || builtins {
		sink := newRegistrySinkFor(buildToolRegistry(w.cfg, w.database), w.database, tools.Binding{
			Surface: aiSessionFlagSurface, ConversationID: w.conv.ID,
			ContextType: w.conv.ContextType, ContextID: w.conv.ContextID,
		}, w.warn)
		// Held until the backend closes (a provider switch, the session's
		// end); the kernel frees it if the process dies first.
		releaseLease := sink.holdLease(place.leaseDir())
		release = func() { releaseLease(); place.release() }
		if w.claudeAI.mode.On {
			opts = withClaudeAI(opts, w, ext, sink)
		}
		if builtins {
			opts = withChatBuiltins(opts, w.database, sink, place)
		}
	}
	return &leasedBackend{Backend: chat.NewClaudeBackend(opts), release: release}, nil
}

// newClaudeQueryChatGate puts a one-shot Claude chat run in the chat's
// folder (resolveChatPlace, held for the run) with no settings source, and
// switches it onto the stream-json input with the chat's permission gate
// answering every can_use_tool: the CLI child runs inside the chat's file
// sandbox (CHAT-05), keeps --strict-mcp-config and sees the chat built-ins.
// Without the sandbox the run gets ToolSearch alone — a read-folder run
// (a code question, an ask's or a review round's chat) too: it keeps its
// folder as the cwd, never its file reads without the sandbox and the
// gate — and its reply starts with ai.SandboxlessNotice. The returned
// querier is the one to run.
func newClaudeQueryChatGate(q ai.Provider, w queryGateWiring) (ai.Provider, func(), error) {
	c, ok := q.(*ai.Client)
	if !ok {
		return nil, nil, fmt.Errorf("the claude querier is a %T, not the claude client", q)
	}
	database, err := db.Open(w.dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("opening the database for the chat gate: %w", err)
	}
	place, err := resolveChatPlace(database, aiFlagConversation, aiFlagContextType, aiFlagContextID,
		aiFlagChatWorkbench, w.readFolder, w.warn)
	if err != nil {
		_ = database.Close()
		return nil, nil, fmt.Errorf("preparing the chat's folder: %w", err)
	}
	cleanup := func() { place.release(); _ = database.Close() }
	// The child runs in another folder: its MCP server gets the file the
	// handle has open, never a relative path.
	c.SetDBPath(place.dbFile)
	if w.readFolder == "" {
		c.SetChatWorkDir(place.cwd)
	}
	sandbox, err := chatSandboxFor(place.cwd)
	if err != nil {
		warnSandboxless(w.warn, err)
		if w.readFolder != "" {
			// The folder stays the cwd; its file reads go (the cwd is not
			// the tool grant): a chat run in it is a chat run like any other.
			c.SetReadFolder("")
			c.SetChatWorkDir(place.cwd)
		}
		return sandboxlessQuerier{q}, cleanup, nil
	}
	g, closeGate, err := newQueryChatGate(w.cfg, database, place, w.warn)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	c.SetStreamJSONInput(true)
	c.SetStreamJSONHooks(ai.StreamJSONHooks{Gate: g, Wrap: sandbox.Command})
	return q, func() { closeGate(); cleanup() }, nil
}

// sandboxClaudeReadFolder runs a one-shot Claude read-folder run that has
// no chat gate — a Discuss chat on a session decision, a run with the chat
// built-ins off — inside the chat's file sandbox (chatSandboxFor the
// folder): every Claude child reading a folder does, gate or not (#2595
// final review I-1). Without the sandbox it reads no file: ToolSearch
// alone in the folder, and its reply starts with ai.SandboxlessNotice, as
// the gated run's (newClaudeQueryChatGate).
func sandboxClaudeReadFolder(q ai.Provider, folder string, warn io.Writer) (ai.Provider, error) {
	c, ok := q.(*ai.Client)
	if !ok {
		return nil, fmt.Errorf("the claude querier is a %T, not the claude client", q)
	}
	sandbox, err := chatSandboxFor(folder)
	if err != nil {
		warnSandboxless(warn, err)
		c.SetReadFolder("")
		c.SetChatWorkDir(folder)
		return sandboxlessQuerier{q}, nil
	}
	c.SetChildWrap(sandbox.Command)
	return q, nil
}

// newCodexChatBackend is stateless per turn: the backend replays the
// active path every turn. The MCP server reads the running turn from the
// turn file.
func newCodexChatBackend(w sessionWiring) (chat.Backend, error) {
	c, err := codexSessionClient(w)
	if err != nil {
		return nil, err
	}
	return chat.NewTurnBackend(c, w.database, w.conv.ID, chat.WithSystemPrompt(w.prompt)), nil
}

// newRuntimeBChatBackend is the ollama session's loop. Ollama ships no
// default model: without one every turn would fail as a retryable internal
// error, so the session refuses to start (provider_unavailable) with the
// fix in the message.
func newRuntimeBChatBackend(w sessionWiring) (chat.Backend, error) {
	if w.model == "" {
		return nil, errors.New("no Ollama model is configured: pick one in Settings → AI")
	}
	return chat.NewTurnBackend(runtimeBSessionClient(w), w.database, w.conv.ID, chat.WithSystemPrompt(w.prompt)), nil
}

// codexSessionClient is the codex chat session's client: only the
// watchtower server and the enabled Quick Connections — the owner's own
// codex MCP servers are disabled per launch (board #594). Connections load
// per turn on the session's open database: each turn is a new codex
// launch, so OAuth tokens are refreshed as for claude (QC-04); tools are
// re-listed only when the cache needs it (mountConnection). A connection a
// launch cannot mount says so on its row (markCodexSkipped). Quick
// Connections mount on every chat surface (the session's own surface set is
// separate). Stop
// and close cancel the turn: the whole process group goes (ai.ConfigureChild).
// The session alone searches the web, as only the Claude session unhides
// WebSearch (ask #533; the prompt reads the capability row). Codex runs in
// a neutral folder, so its MCP server gets the file the session's handle
// has open, absolute (chat.DatabaseFile), never the configured name — a
// relative one would open another database there.
func codexSessionClient(w sessionWiring) (*codex.Client, error) {
	file, err := chat.DatabaseFile(w.database)
	if err != nil {
		return nil, err
	}
	c := codex.NewClient(w.model, cmp.Or(file, w.dbPath), w.cfg.CodexPath)
	c.SetMCPArgs(w.mcpArgs)
	c.SetWebSearch()
	c.SetExternalMCPLoader(func() []ai.ExternalMCPServer {
		return loadExternalMCPServersFrom(w.cfg, w.database, os.Environ()) // the codex child's environment
	})
	// Live Slack: the chat alone keeps codex apps on, read-only, for a ChatGPT
	// login whose probe found the Slack app (codexSlackConnector).
	if len(w.codexSlack) > 0 {
		c.SetChatApps(w.codexSlack)
	}
	// CHAT-04 (spec §9): the client always routes the system prompt and
	// replayed history through stdin, never this process's argv.
	return c, nil
}

// runtimeBSessionClient is the ollama chat session's loop (runtime B): the
// registry runs in-process and proposals bind to the running turn through
// the turn file. The enabled Quick Connections load per turn on the
// session's open database, as for codex (QC-04 refresh; the QC-02 allowed
// list and the organization's policy applied by loadExternalMCPServersFrom);
// the session mounts them on every chat surface it serves.
func runtimeBSessionClient(w sessionWiring) *agentloop.Client {
	loop := agentloop.NewClient(w.model, w.cfg.AI.OllamaURL, buildToolRegistry(w.cfg, w.database), sessionToolBinding(w))
	loop.SetHiddenSources(hiddenSourcesFor(w.cfg))
	loop.SetExternalMCPLoader(func() []ai.ExternalMCPServer {
		return loadExternalMCPServersFrom(w.cfg, w.database, nil)
	})
	return loop
}

// newRuntimeBQuerier is `ai query --tools chat` on a provider with no MCP
// child: the in-process tool loop over reg, with the owner's Quick
// Connections ext (nil when the surface mounts none).
func newRuntimeBQuerier(cfg *config.Config, model string, reg *tools.Registry, binding tools.Binding, ext []ai.ExternalMCPServer, toolEvents bool) ai.Provider {
	loop := agentloop.NewClient(model, cfg.AI.OllamaURL, reg, binding)
	loop.SetHiddenSources(hiddenSourcesFor(cfg))
	if ext != nil {
		loop.SetExternalMCPServers(ext)
	}
	if toolEvents {
		loop.EmitToolEvents()
	}
	return loop
}

// agentClientWiring is what one agent() child is built from.
type agentClientWiring struct {
	cfg     *config.Config
	dbPath  string
	model   string
	mcpArgs []string
	env     []string // the child's whole environment (automationAgentEnv)
	tools   []string // the effective watchtower tools
	// live is set on a slack:live run only (#1709): Claude moves to the
	// stream-json launch, Codex gets the read-only Slack app allow-list.
	// Without it every argv is today's, byte-for-byte.
	live     *agentSlackLive
	database *db.DB
}

// newClaudeAgentClient narrows --allowedTools to the effective set plus
// get_action and caps the run with --max-turns.
func newClaudeAgentClient(a agentClientWiring) (ai.Provider, func(), error) {
	c := ai.NewClient(a.model, a.dbPath, a.cfg.ClaudePath)
	c.SetMCPArgs(a.mcpArgs)
	c.SetWatchtowerTools(append(slices.Clone(a.tools), "get_action"))
	c.SetMaxTurns(automationAgentMaxTurns)
	c.SetChildEnv(a.env)
	if a.live != nil {
		if why := claudeAgentSlackLive(a.cfg, a.database); why != "" {
			a.live.off(why) // the recipe runs without Live, today's argv
			return c, func() {}, nil
		}
		// The connectors' child runs in the chat's file sandbox (CHAT-05);
		// none = the run fails, no unguarded child.
		sandbox, err := aiSessionSandbox()
		if err != nil {
			return nil, nil, fmt.Errorf("live Slack needs the file sandbox that keeps the connectors out of protected folders: %w", err)
		}
		hooks := a.live.claudeHooks()
		hooks.Wrap = sandbox.Command
		c.SetStreamJSONInput(true)
		c.SetStreamJSONHooks(hooks)
	}
	return c, func() {}, nil
}

// newCodexAgentClient runs codex in a scrubbed per-run CODEX_HOME
// (codexAgentHome) that joins the env allowlist instead of ~/.codex; the
// run's rollout is written there and counted for the turn cap (AUTO-08),
// and goes with the home (the returned cleanup).
func newCodexAgentClient(a agentClientWiring) (ai.Provider, func(), error) {
	home, removeHome, err := codexAgentHome(a.dbPath, a.mcpArgs)
	if err != nil {
		return nil, nil, err
	}
	c := codex.NewClient(a.model, a.dbPath, a.cfg.CodexPath)
	c.SetMCPArgs(a.mcpArgs)
	c.SetMCPEnvVars(automationAgentServerEnv)
	c.SetChildEnv(a.env)
	c.SetRunHome(home)
	c.SetServersFromHome()
	c.SetMaxTurns(automationAgentMaxTurns)
	if a.live != nil {
		// The run's own home is the one codex loads; its auth.json links
		// the owner's, so a ChatGPT login reaches the apps.
		if apps, why := codexAgentSlackApps(a.database, home); apps != nil {
			c.SetChatApps(apps)
			c.SetToolCallObserver(a.live.observeCodex)
		} else {
			a.live.off(why)
		}
	}
	return c, removeHome, nil
}

// specReviewReadFolder runs the reviewer as a read-folder child of the
// configured provider (the caller checked that it reads folders) and returns
// its answer. The error is already labelled for the caller.
func specReviewReadFolder(ctx context.Context, cfg *config.Config, model, folder, system, user string) (string, error) {
	if transport.Unwired(cfg.AI.Provider) {
		// providers.ByID would read such an id as Claude.
		return "", wrapSpecReviewErr("reviewer", transport.UnwiredError(cfg.AI.Provider))
	}
	if err := providers.Allowed(cfg.AI.Provider); err != nil {
		return "", wrapSpecReviewErr("reviewer", err)
	}
	if p := providers.ByID(cfg.AI.Provider); p.Caps.ReadFolder == caps.ReadFolderFolderTools {
		c, cleanup, err := specReviewModuleClient(cfg, model, folder)
		defer cleanup()
		if err != nil {
			return "", wrapSpecReviewErr(p.ID+" reviewer", err)
		}
		out, _, err := c.QuerySync(ctx, system, user, "")
		return out, wrapSpecReviewErr(p.ID+" reviewer", err)
	}
	if providers.ByID(cfg.AI.Provider).ID == "codex" {
		home, removeHome, err := specReviewCodexHome()
		if err != nil {
			return "", wrapSpecReviewErr("codex reviewer", err)
		}
		defer removeHome()
		out, _, err := specReviewCodexClient(cfg, model, folder, home).QuerySync(ctx, system, user, "")
		return out, wrapSpecReviewErr("codex reviewer", err)
	}
	out, _, err := specReviewClaudeClient(cfg, model, folder).QuerySync(ctx, system, user, "")
	return out, wrapSpecReviewErr("claude reviewer", err)
}

// moduleBuilder is provider id's module when it builds its own clients. A var
// for tests.
var moduleBuilder = func(id string) (llmclient.Builder, bool) {
	h, err := harness.Lookup(harness.ID(id))
	if err != nil {
		return nil, false
	}
	return harness.As[llmclient.Builder](h)
}

// specReviewModuleClient is the reviewer on a provider that reads a folder
// through Watchtower's own tools: its module's agent client, with those tools
// as the only MCP server and the turn cap of the other reviewers. The cleanup
// is never nil; the caller runs it after an error too. A provider whose module
// builds no client is transport.ErrUnwired, never another provider's client.
func specReviewModuleClient(cfg *config.Config, model, folder string) (ai.Provider, func(), error) {
	id := providers.ByID(cfg.AI.Provider).ID
	b, ok := moduleBuilder(id)
	if !ok {
		return nil, func() {}, transport.UnwiredError(id)
	}
	c, cleanup, err := b.NewAgentClient(transport.Options{Config: cfg, Model: model, ReadFolder: folder, NoMCP: true, MaxTurns: specreview.MaxTurns})
	if cleanup == nil {
		cleanup = func() {}
	}
	return c, cleanup, err
}

// specReviewClaudeClient: no database path, so no --mcp-config; with
// --strict-mcp-config claude then mounts no server.
func specReviewClaudeClient(cfg *config.Config, model, folder string) *ai.Client {
	c := ai.NewClient(model, "", cfg.ClaudePath)
	c.SetReadFolder(folder)
	c.SetMaxTurns(specreview.MaxTurns)
	return c
}

// specReviewCodexClient: SetNoMCPServers disables the owner's codex servers
// and mounts none (an empty database path alone would leave them on). The
// run is capped at specreview.MaxTurns model turns, as claude's --max-turns
// caps the claude reviewer (SPECREVIEW-01, AUTO-08's turn unit): counted
// from its rollout in home (specReviewCodexHome), or by the stream rule in
// the owner's home, --ephemeral, when home is "".
func specReviewCodexClient(cfg *config.Config, model, folder, home string) *codex.Client {
	c := codex.NewClient(model, "", cfg.CodexPath)
	c.SetReadFolder(folder)
	c.SetNoMCPServers()
	if home != "" {
		c.SetRunHome(home)
	}
	c.SetMaxTurns(specreview.MaxTurns)
	return c
}

// runConnectionProbe sends the test request. Codex gets a system prompt
// naming a fresh nonce, so the probe goes through the system-prompt path
// every codex call uses (the model_instructions_file, or stdin on a codex
// too old for one): an answer without the nonce means the prompt never
// reached the model and fails as invalid_output, with a content-free stderr
// line. Claude and Ollama keep the bare request. Both calls carry the
// "probe" source (TierForSource). model is the one that answered, "" when the
// provider did not say.
func runConnectionProbe(ctx context.Context, provider string, gen digest.Generator) (model string, err error) {
	probeCtx := digest.WithSource(ctx, "probe")
	if providers.ByID(provider).ID != "codex" {
		_, usage, _, err := gen.Generate(probeCtx, "", "respond with exactly: OK", "")
		return usageModel(usage), err
	}
	nonce := "wt-probe-" + rand.Text()
	text, usage, _, err := gen.Generate(probeCtx, "You are a connection test. Reply with exactly this word and nothing else: "+nonce, "Reply now.", "")
	if err != nil {
		return "", err
	}
	// Case-insensitive: a model that lowercases the nonce still saw it.
	if !strings.Contains(strings.ToLower(text), strings.ToLower(nonce)) {
		stderrLogf("ai test: the codex answer (%d chars) lacks the system prompt's nonce", len(text))
		return "", providers.WithFailure("codex", providers.InvalidOutput, errProbeNonceMissing)
	}
	return usageModel(usage), nil
}

func usageModel(u *digest.Usage) string {
	if u == nil {
		return ""
	}
	return u.Model
}

// errProbeNonceMissing is the codex probe's answer without its nonce: codex
// ran, but the system prompt did not reach the model.
var errProbeNonceMissing = errors.New("the answer lacks the system prompt's nonce")
