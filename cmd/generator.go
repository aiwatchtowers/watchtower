package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/externalmcp"
	"watchtower/internal/harness/codex"
	"watchtower/internal/logredact"
	"watchtower/internal/mcpoauth"
	"watchtower/internal/netsec"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/providers/transport"
	"watchtower/internal/secretstore"
	"watchtower/internal/sessions"
	"watchtower/internal/tools"
)

// externalMCPNow is a test seam for the pre-launch OAuth refresh check in
// loadExternalMCPServers (the internal/auth.openBrowserFunc precedent).
var externalMCPNow = time.Now

// validateModel is a no-op kept for call-site compatibility.
// Model validation was removed — new model IDs often fail the check
// before the CLI is updated, producing false negatives.
func validateModel(_ *config.Config) error {
	return nil
}

// legacyCLIGenerator creates a Generator for one-off CLI commands, without a
// pool, a time limit or a per-call policy check.
// The provider comes from cfg.AI.Provider; the per-tier models resolve
// through the provider registry (config overrides win, registry defaults
// otherwise — see providers.ResolveModelsFor).
//
// A provider the organization's policy forbids yields a refusedProvider
// (#608): every call fails with the policy error, no fallback.
func legacyCLIGenerator(cfg *config.Config) digest.Generator {
	if err := providers.Allowed(cfg.AI.Provider); err != nil {
		return newRefusedProvider(err)
	}
	// At construction, as newAIClientWithModel (BGAI-01): the owner's one-off
	// commands build it, and a process a background unit started is refused
	// while paused. The daemon builds none; its chat title goes through
	// daemonChatTitleGenerator, checked per call.
	if err := aiconsent.Check(context.Background()); err != nil {
		return newRefusedProvider(err)
	}
	return sendingGenerator{inner: buildGenerator(cfg), provider: cfg.AI.Provider}
}

// cliGenerator routes isolated one-off computations; Stop/ask guards use
// legacyCLIGenerator explicitly, and tool-bearing clients remain unchanged.
func cliGenerator(cfg *config.Config) digest.Generator {
	legacy := legacyCLIGenerator(cfg)
	return routedGenerator(cfg, legacy, nil, 0)
}

func routedGenerator(cfg *config.Config, legacy digest.Generator, pool *sessions.SessionPool, timeout time.Duration) digest.Generator {
	snapshot := *cfg
	snapshot.AI.Providers = maps.Clone(cfg.AI.Providers)
	cfg = &snapshot
	return localGuard(cfg, providerrouting.WrapGenerator(cfg, legacy, func(provider string) digest.Generator {
		leafConfig := *cfg
		leafConfig.AI.Provider = provider
		leaf := checkedGenerator(&leafConfig)
		if s, ok := leaf.(interface{ SetIsolatedChild(...string) }); ok {
			s.SetIsolatedChild()
		}
		if pool != nil {
			pooled := digest.NewPooledGenerator(leaf, pool)
			pooled.SetSessionLog(sessions.NewSessionLog(filepath.Join(cfg.WorkspaceDir(), "sessions.log")))
			return pooled
		}
		return leaf
	}, providerrouting.GeneratorOptions{Pinned: flagProvider != "" || aiFlagModel != "" || (cfg.AI.ConfiguredProvider != "" && cfg.AI.Provider != cfg.AI.ConfiguredProvider), Timeout: timeout}))
}

// buildGenerator is the configured provider's generator, unchecked.
func buildGenerator(cfg *config.Config) digest.Generator {
	return transport.For(cfg.AI.Provider).NewGenerator(transport.Options{Config: cfg})
}

// cliBoundedGenerator is cliGenerator plus the H8 wall-clock cap and nothing
// else — the shape a pipeline wired outside cliPooledGenerator needs. The
// memory pipeline is the one such pipeline (newMemoryPipelineFactory builds it
// for both the daemon phase and `watchtower memory consolidate`), and its
// daemon phase runs while holding sync.lock like any other, so it must not be
// the one AI path left unbounded. It is a var so the wiring test can pin that
// the factory sources its generator here rather than building a bare one.
var cliBoundedGenerator = func(cfg *config.Config) digest.Generator {
	legacy := digest.WithCallTimeout(checkedGenerator(cfg), digest.DaemonAICallTimeout)
	return routedGenerator(cfg, legacy, nil, digest.DaemonAICallTimeout)
}

// cliPooledGenerator creates a PooledGenerator backed by a concurrency pool.
// Each call creates a fresh session (--no-session-persistence / --ephemeral).
// The pool only limits how many AI processes run in parallel. The raw
// generator is wrapped with a wall-clock timeout (H8) so a hung claude/codex
// subprocess cannot freeze the daemon's sequential cycle forever while
// holding sync.lock.
//
// This path backs the daemon AND every batch CLI command that runs a pipeline
// (`sync`, `catchup`, `digest`, `inbox`, `tracks`, …). The cap applies to
// those too, deliberately: they run the same unattended pipelines, and a
// batch command that hangs for hours on one subprocess is no better at a
// terminal than in the daemon. cliGenerator (interactive commands like
// ask/chat) deliberately does NOT get this wrapper: those calls are already
// bounded by the user.
func cliPooledGenerator(cfg *config.Config) (digest.Generator, func()) {
	poolSize := cfg.AI.Workers
	if poolSize <= 0 {
		poolSize = config.DefaultAIWorkers
	}
	pool := sessions.NewSessionPool(poolSize)
	return pooledGeneratorFor(cfg, pool), pool.Close
}

func pooledGeneratorFor(cfg *config.Config, pool *sessions.SessionPool) digest.Generator {
	rawGen := digest.WithCallTimeout(checkedGenerator(cfg), digest.DaemonAICallTimeout)
	gen := digest.NewPooledGenerator(rawGen, pool)
	gen.SetSessionLog(sessions.NewSessionLog(filepath.Join(cfg.WorkspaceDir(), "sessions.log")))
	return routedGenerator(cfg, digest.WithCallTimeout(gen, digest.DaemonAICallTimeout), pool, digest.DaemonAICallTimeout)
}

// newAIClient creates an ai.Provider for ask/chat commands, using the
// resolved strong-tier model.
func newAIClient(cfg *config.Config, dbPath string) ai.Provider {
	return newAIClientWithModel(cfg, dbPath, "")
}

// newAIClientWithModel is newAIClient with an explicit model override
// (e.g. the --model flag of `watchtower ai query`); empty means the
// resolved strong-tier model.
func newAIClientWithModel(cfg *config.Config, dbPath, modelOverride string) ai.Provider {
	// The owner's commands (ask, jira boards analyze, jira fields, repl)
	// build it; one a background unit started is refused while paused
	// (BGAI-01). No daemon path builds it: there the process is background
	// and only a per-call ctx could admit.
	if err := aiconsent.Check(context.Background()); err != nil {
		return newRefusedProvider(err)
	}
	if err := providers.Allowed(cfg.AI.Provider); err != nil {
		return newRefusedProvider(err) // #608: no fallback to an allowed provider
	}
	if toolRoutingEnabled(cfg, modelOverride) {
		return newToolRouteProvider(cfg, func(actual *config.Config) (ai.Provider, func(), error) {
			return buildAIClient(actual, dbPath, ""), func() {}, nil
		})
	}
	return buildAIClient(cfg, dbPath, modelOverride)
}

// buildAIClient is the configured provider's client, unchecked.
func buildAIClient(cfg *config.Config, dbPath, modelOverride string) ai.Provider {
	return buildQuerier(cfg, transport.Options{DBPath: dbPath, Model: modelOverride})
}

// buildQuerier is the configured provider's client built with opts (its
// Config set to cfg), unchecked. A run that gives the Watchtower server it
// mounts no arguments of its own passes this process's config scope: the
// server judges the ticked sources by that file.
func buildQuerier(cfg *config.Config, opts transport.Options) ai.Provider {
	opts.Config = cfg
	if opts.DBPath != "" && opts.MCPArgs == nil {
		opts.MCPArgs = configScopeArgs()
	}
	return transport.For(cfg.AI.Provider).NewQuerier(opts)
}

// newQueryClient builds the ai.Provider for `watchtower ai query`; opts
// carries what the run asks of the client (the read folder, the chat
// events). On a tool-bearing chat surface (--tools chat) it wires tools two
// ways: a provider with an MCP child gets the MCP args on its client; one
// without (ollama) gets the runtime-B in-process tool loop (agentloop)
// instead. All get the owner's Quick Connections (quickConnectionsOn). A
// narrow surface (tools.NarrowSurface) gets its own tools over the MCP child
// and nothing else: no Quick Connection, no built-in, no folder, no runtime
// B. It returns a cleanup to run after the query drains (closing the tool-loop's
// DB, if one was opened); the cleanup is a no-op otherwise.
func newQueryClient(cfg *config.Config, dbPath string, opts transport.Options) (ai.Provider, func(), error) {
	return newQueryClientWith(cfg, dbPath, opts, aiFlagTools)
}

// newQueryClientWith is newQueryClient with the run's tool set given
// (aiFlagTools, or "" for a routed leaf that drops the chat tools:
// routedQueryLeaf).
func newQueryClientWith(cfg *config.Config, dbPath string, opts transport.Options, toolSet string) (ai.Provider, func(), error) {
	if err := aiconsent.Check(context.Background()); err != nil {
		return nil, func() {}, err // BGAI-01, as newAIClientWithModel
	}
	if transport.Unwired(cfg.AI.Provider) {
		// Every branch below reads the provider through providers.ByID,
		// which would take such an id for Claude.
		return nil, func() {}, transport.UnwiredError(cfg.AI.Provider)
	}
	narrow := toolSet != toolsConnect && tools.NarrowSurface(queryChatSurface())
	if narrow && opts.ReadFolder != "" {
		// A folder brings the provider's own file tools.
		return nil, func() {}, fmt.Errorf("the %s chat reads no folder", queryChatSurface())
	}
	// A connect run is never routed: no automatic fallback mid-setup (agent
	// connect spec §8); a quota or provider failure surfaces as the turn's
	// error, which the Desktop offers to retry.
	if toolSet != toolsConnect && toolRoutingEnabled(cfg, aiFlagModel) {
		routed := newToolRouteProvider(cfg, func(actual *config.Config) (ai.Provider, func(), error) {
			return routedQueryLeaf(actual, dbPath, opts, toolSet)
		})
		routed.readFolder = opts.ReadFolder
		routed.capable = queryReserveCapable(cfg, dbPath, toolSet, aiFlagSurface, opts.ReadFolder)
		return routed, func() {}, nil
	}
	noop := func() {}
	if err := providers.Allowed(cfg.AI.Provider); err != nil {
		return nil, noop, err
	}
	model := aiFlagModel
	if toolSet == toolsConnect && connectProbing() {
		// The S1 probe: Claude in Chrome's list_connected_browsers only, and
		// no MCP server of ours — no connect tool, no socket, no token.
		if err := connectProbeCheck(cfg.AI.Provider); err != nil {
			return nil, noop, err
		}
		opts.DBPath, opts.Model = childDBPath(dbPath), model
		opts.BrowserProbe = true
		// Nor does the probe's child inherit them from this process.
		opts.ChildEnv = connectProbeEnv(os.Environ())
		return buildQuerier(cfg, opts), noop, nil
	}
	if toolSet == toolsConnect {
		// A connect run: only `mcp --connect <service>`, never the Quick
		// Connections nor runtime B; the browser comes from the row's
		// Connect capability, never a provider name (LLMTRANSPORT-01).
		c := providers.CapsOf(cfg.AI.Provider)
		if !connectGuides(c) {
			return nil, noop, providers.CapabilityError(cfg.AI.Provider, providers.ToolPreflight,
				errors.New("this provider cannot guide a connection"))
		}
		opts.DBPath, opts.Model = childDBPath(dbPath), model
		opts.MCPArgs = []string{"--connect", aiFlagConnectService}
		opts.MCPEnvVars = []string{connectwire.SocketEnv, connectwire.TokenEnv}
		opts.Browser = connectplay.Mode(aiFlagConnectMode) == connectplay.ModeBrowser && c.Connect == caps.ConnectBrowser
		return buildQuerier(cfg, opts), noop, nil
	}
	// Runtime B: a provider with no MCP child on a tool-bearing chat surface
	// gets the in-process loop. Handled first so we never build (and
	// discard) a plain client, nor resolve the model twice.
	if toolSet == "chat" && !providers.RunsChild(providers.ByID(cfg.AI.Provider).ID) {
		if model == "" {
			_, model = providers.ResolveModelsFor(cfg, cfg.AI.Provider)
		}
		if aiFlagSurface == tools.SurfaceInboxTuning {
			// The Desktop keeps the Inbox's Tune chat draft-only on such a
			// provider (AGENT-04).
			return nil, noop, fmt.Errorf("the Inbox's Tune chat needs %s — pick one in Settings → System → AI", providers.ChildNames())
		}
		if narrow {
			return nil, noop, fmt.Errorf("the %s chat's tools need %s — pick one in Settings → System → AI", aiFlagSurface, providers.ChildNames())
		}
		database, err := db.Open(dbPath)
		if err != nil {
			return nil, noop, err
		}
		binding := tools.Binding{
			Surface:        aiFlagSurface,
			ConversationID: aiFlagConversation,
			ContextType:    aiFlagContextType,
			ContextID:      aiFlagContextID,
			TurnID:         aiFlagTurn,
		}
		binding.WorkbenchIDFunc = chatWorkbenchFunc(database, aiFlagContextType, aiFlagContextID, aiFlagChatWorkbench)
		// The owner's Quick Connections, as the MCP-child transports get
		// them on every chat surface (quickConnectionsOn).
		var ext []ai.ExternalMCPServer
		if quickConnectionsOn(aiFlagSurface) {
			ext = loadExternalMCPServersFrom(cfg, database, nil)
		}
		loop := newRuntimeBQuerier(cfg, model, buildToolRegistry(cfg, database), binding, ext, opts.ToolEvents)
		return loop, func() { _ = database.Close() }, nil
	}

	opts.DBPath, opts.Model = childDBPath(dbPath), model
	if toolSet == "chat" {
		opts.MCPArgs = chatMCPArgs() // the MCP-child transports reach tools via the MCP subprocess
		if quickConnectionsOn(aiFlagSurface) {
			opts.ExternalMCP = loadExternalMCPServersWith(cfg, dbPath, quickConnectionEnv(cfg.AI.Provider))
		}
	}
	// A draft-only turn of a narrow chat has no tool at all: not even the
	// read-only Watchtower server any other turn without --tools gets.
	opts.NoMCP = narrow && toolSet != "chat"
	q := buildQuerier(cfg, opts)
	if gate := wiringFor(cfg.AI.Provider).queryChatGate; aiFlagTools == "chat" && !narrow && gate != nil && ai.ChatBuiltinsOn() {
		// The chat's built-ins behind the owner's card (#2595); a narrow
		// surface has none, so none can ask.
		gated, closeGate, err := gate(q, queryGateWiring{cfg: cfg, dbPath: dbPath, readFolder: opts.ReadFolder, warn: os.Stderr})
		if err != nil {
			return nil, noop, err
		}
		return gated, closeGate, nil
	}
	if sandboxed := wiringFor(cfg.AI.Provider).readFolderSandbox; opts.ReadFolder != "" && sandboxed != nil {
		// A read-folder run without the gate still reads inside the file
		// sandbox (#2595 final review I-1).
		q, err := sandboxed(q, opts.ReadFolder, os.Stderr)
		if err != nil {
			return nil, noop, err
		}
		return q, noop, nil
	}
	return q, noop, nil
}

// folderDropsChatTools reports whether a read-folder run's chat tools are
// dropped on provider: a provider without the chat gate (codex: its shell
// reads under the sandbox with no press) runs the folder turn as it did
// before the chat tools came, with no Watchtower write tool and no Quick
// Connection (chat workbench parity spec 2026-12-03, P2). Only a routed run
// reaches it: a pinned provider is refused up front (readFolderToolsErr).
func folderDropsChatTools(readFolder, toolSet, provider string) bool {
	return readFolder != "" && toolSet == "chat" && !providers.CapsOf(provider).ChatGate
}

// routedQueryLeaf builds a routed query's leaf for the selected provider:
// with the run's tool set, or without the chat tools when the router picked
// a provider that drops them for this folder run (a quota fallback from
// claude to codex): the turn still runs, as a plain read-folder run.
func routedQueryLeaf(actual *config.Config, dbPath string, opts transport.Options, toolSet string) (ai.Provider, func(), error) {
	if !folderDropsChatTools(opts.ReadFolder, toolSet, actual.AI.Provider) {
		return newQueryClientWith(actual, dbPath, opts, toolSet)
	}
	leaf, cleanup, err := newQueryClientWith(actual, dbPath, opts, "")
	if err != nil {
		return nil, cleanup, err
	}
	return toolsDroppedLeaf{leaf}, cleanup, nil
}

// toolsDroppedNote ends the system prompt of a folder turn whose chat tools
// were dropped (routedQueryLeaf): the prompt the Desktop built still
// describes the write tools and Quick Connections the turn was asked with.
// Only what was dropped is named: the leaf keeps the read-only Watchtower
// tools (`watchtower mcp --db-path`) beside the folder.
const toolsDroppedNote = "\n\n=== THIS TURN RUNS WITHOUT WRITE TOOLS ===\n" +
	"The provider answering this turn has no write or proposal tool and no Quick Connection, whatever the text " +
	"above says: you cannot change anything or propose a change. You can still read the folder and use the " +
	"read-only Watchtower tools."

// toolsDroppedLeaf is a leaf built without the run's chat tools: every
// query's system prompt gets toolsDroppedNote.
type toolsDroppedLeaf struct{ ai.Provider }

func (l toolsDroppedLeaf) Query(ctx context.Context, systemPrompt, userMessage, sessionID string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	return l.Provider.Query(ctx, systemPrompt+toolsDroppedNote, userMessage, sessionID)
}

func (l toolsDroppedLeaf) QuerySync(ctx context.Context, systemPrompt, userMessage, sessionID string) (string, *ai.Usage, error) {
	return l.Provider.QuerySync(ctx, systemPrompt+toolsDroppedNote, userMessage, sessionID)
}

// queryReserveCapable is a routed query's reserve check: only a chat-tools
// turn on a surface that mounts the owner's Quick Connections needs them to
// work on the reserve provider — not a folder turn whose reserve drops the
// chat tools (folderDropsChatTools), which reads no connection.
func queryReserveCapable(cfg *config.Config, dbPath, toolSet, surface, readFolder string) func(string) (bool, error) {
	return func(provider string) (bool, error) {
		if provider == cfg.AI.Provider || toolSet != "chat" || !quickConnectionsOn(surface) {
			return true, nil
		}
		if folderDropsChatTools(readFolder, toolSet, provider) {
			// The leaf mounts no Quick Connection there: nothing to load.
			return true, nil
		}
		database, err := db.Open(dbPath)
		if err != nil {
			return false, fmt.Errorf("opening reserve capability database: %w", err)
		}
		defer database.Close()
		return reserveConnectionsCapable(cfg, database, provider)
	}
}

// queryChatSurface is the chat `ai query` runs for: a composed turn's own
// surface, also when it runs draft-only and --surface names none, else
// --surface.
func queryChatSurface() string {
	if kind, ok := composeKinds[aiFlagCompose]; ok {
		return kind.Surface
	}
	return aiFlagSurface
}

// quickConnectionsOn reports whether a chat surface mounts the owner's Quick
// Connections: every chat surface does (the owner reversed D11 in asks #2068
// and #2078) but a narrow one, which has only its named tools (ask #2332).
// The QC-02 per-tool allowlist and the organization's policy still bound what
// an external server may offer, writes included.
func quickConnectionsOn(surface string) bool {
	return tools.KnownChatSurface(surface) && !tools.NarrowSurface(surface)
}

// loadExternalMCPServers reads the owner's enabled external MCP connections
// ("Quick Connections") plus their per-connection secrets, and maps them into
// the ai.Client DTO shape. These are optional extras layered on top of native
// chat: a DB-open error or a ListEnabledExternalConnections error is logged
// and yields zero external servers (chat keeps working with only its built-in
// tools); a per-connection secret-load error is logged and just skips that
// one connection, so one owner's corrupted saved secret can't take down every
// other connection's tools. An OAuth connection degrades the same way on a
// refresh failure: the row is marked status="revoked" when only a new
// sign-in can fix it (ErrInvalidGrant, ErrNoRefreshToken, ErrClientRejected,
// a rotated token that could not be saved) and "error" for a
// transient failure (network, 5xx, lock wait), and just that connection is
// skipped — a failed grant can never take down the rest of the chat's
// external tools, and the owner sees the row surfaced rather than a silently
// missing tool.
func loadExternalMCPServers(cfg *config.Config, dbPath string) []ai.ExternalMCPServer {
	return loadExternalMCPServersWith(cfg, dbPath, nil)
}

// loadExternalMCPServersWith is loadExternalMCPServers for a codex launch
// whose environment is codexEnv (nil = not codex).
func loadExternalMCPServersWith(cfg *config.Config, dbPath string, codexEnv []string) []ai.ExternalMCPServer {
	database, err := db.Open(dbPath)
	if err != nil {
		log.Printf("external MCP: opening database: %v", err)
		return nil
	}
	defer func() { _ = database.Close() }()
	return loadExternalMCPServersFrom(cfg, database, codexEnv)
}

// loadExternalMCPServersFrom is loadExternalMCPServersWith on an open
// database (the chat session's, reused on every codex launch). For codex
// (codexEnv non-nil), a connection whose env codex cannot carry
// (codex.EnvConflicts) is left out before its credentials or tools are
// touched, and its row says why (markCodexSkipped).
func loadExternalMCPServersFrom(cfg *config.Config, database *db.DB, codexEnv []string) []ai.ExternalMCPServer {
	conns, err := database.ListEnabledExternalConnections()
	if err != nil {
		log.Printf("external MCP: listing enabled connections: %v", err)
		return nil
	}
	conns = dropUnmountable(database, conns)
	var skipped map[int64]string
	if codexEnv != nil {
		skipped = codexEnvSkips(cfg, conns, codexEnv)
	}
	var servers []ai.ExternalMCPServer
	for _, c := range conns {
		if reason, skip := skipped[c.ID]; skip {
			markCodexSkipped(database, c, reason)
			continue
		}
		if server, ok := mountConnection(cfg, database, c); ok {
			servers = append(servers, server)
		}
	}
	return servers
}

// dropUnmountable leaves out the enabled connections no chat launch mounts: a
// reserved name first (before the codex env probe reads its secret, and
// before any listing could start its server), then the organization's policy
// (#608). The mount path and the reserve capability check share it, so a
// connection that is never mounted never blocks a fallback.
func dropUnmountable(database *db.DB, conns []db.ExternalConnection) []db.ExternalConnection {
	conns = slices.DeleteFunc(conns, func(c db.ExternalConnection) bool {
		if !externalmcp.ReservedName(c.Name) {
			return false
		}
		recordReservedName(database, c)
		return true
	})
	conns = slices.DeleteFunc(conns, func(c db.ExternalConnection) bool {
		err := connectionPolicyError(c.Name, c.Kind, c.URL, c.Command)
		if err != nil {
			log.Printf("external connection %d (%s): not mounted: %v", c.ID, c.Name, err)
		}
		return err != nil
	})
	return conns
}

// codexEnvSkips are the stdio connections whose secret env a codex launch
// with env cannot carry (id → reason). An http connection's headers travel
// in variables of Watchtower's own naming and never conflict.
func codexEnvSkips(cfg *config.Config, conns []db.ExternalConnection, env []string) map[int64]string {
	var probe []ai.ExternalMCPServer
	for _, c := range conns {
		if c.Kind == "http" {
			continue
		}
		secret, err := externalmcp.NewSecretStore(cfg.WorkspaceDir(), c.ID).Load()
		if err != nil || secret == nil {
			continue // mountConnection reports an unreadable secret
		}
		probe = append(probe, ai.ExternalMCPServer{ID: c.ID, Name: c.Name, Kind: c.Kind, Env: secret.Env})
	}
	return codex.EnvConflicts(probe, env)
}

// toolsListRetryAfter is how long a chat launch waits before listing a
// never-listed connection's tools again after a failure, so a dead server
// does not cost every launch a listing timeout.
const toolsListRetryAfter = time.Hour

// mountConnection resolves c's credentials and QC-02 tool policy for one
// chat launch. false means the connection is not mounted: the reason is
// logged and, unless it is a credential problem applyOAuthCredentials already
// recorded, written to the row ("error") so Settings shows it.
func mountConnection(cfg *config.Config, database *db.DB, c db.ExternalConnection) (ai.ExternalMCPServer, bool) {
	server, err := connectionServer(cfg, database, c)
	if err != nil {
		return server, false
	}
	if !c.ToolsListed {
		// Never listed (added before QC-02's allowlist, or the listing at
		// enable time failed), or a stale list cached before tools carried
		// their destructive mark (db.ExternalConnection.ToolsStale): list
		// once now and cache it. No list mounts nothing from this server —
		// fail closed, an owner allow list included, since only a listing
		// shows which tools are writes.
		if recentlyFailed(c.ToolsListFailedAt) {
			return server, connectionUnmounted(database, c, fmt.Sprintf(
				"%slisting its tools failed at %s; none is available to the chat until a listing succeeds (retried after an hour, or now with `watchtower connections tools %d --refresh`)",
				staleNote(c), c.ToolsListFailedAt, c.ID))
		}
		stale := staleNote(c)
		if err := refreshConnectionTools(database, &c, server, launchToolsListTimeout); err != nil {
			return server, connectionUnmounted(database, c, fmt.Sprintf(
				"%slisting its tools failed (%v); none is available to the chat — `watchtower connections tools %d --refresh`", stale, err, c.ID))
		}
	}
	server.AllowTools, server.DenyTools = externalmcp.ResolveTools(c)
	if len(server.AllowTools) == 0 {
		return server, connectionUnmounted(database, c, fmt.Sprintf(
			"none of its tools is known read-only, so none is available to the chat — `watchtower connections tools %d` to review", c.ID))
	}
	markConnectionOK(database, c)
	return server, true
}

// staleNote is the reason prefix for a connection whose cached tool list was
// dropped as stale, so a failed re-listing does not read as a broken server.
func staleNote(c db.ExternalConnection) string {
	if c.ToolsStale {
		return "its cached tool list predates write marks and must be listed again; "
	}
	return ""
}

// recentlyFailed reports whether failedAt (RFC 3339, ” = never) lies within
// toolsListRetryAfter.
func recentlyFailed(failedAt string) bool {
	at, err := time.Parse(time.RFC3339, failedAt)
	return err == nil && time.Since(at) < toolsListRetryAfter
}

// toolsReasonPrefix marks a row error written by connectionUnmounted, so a
// later tool-policy change knows the error is its own to clear.
const toolsReasonPrefix = "tools: "

// connectionUnmounted logs why c is not mounted and records it on the row as
// status="error"; it always returns false (the mountConnection result).
func connectionUnmounted(database *db.DB, c db.ExternalConnection, reason string) bool {
	log.Printf("external connection %d (%s): %s", c.ID, c.Name, reason)
	if err := database.SetExternalConnectionStatus(c.ID, "error", toolsReasonPrefix+reason); err != nil {
		log.Printf("external connection %d (%s): recording error status: %v", c.ID, c.Name, err)
	}
	return false
}

// connectionServer builds c's ai.ExternalMCPServer with its credentials: the
// secret's static env/headers, or a verified/refreshed OAuth bearer (QC-04).
// An error means "skip this one", already logged and, where it is the
// grant's or the URL's fault, recorded on the row: errNoCredentials for an
// unusable secret or grant, errInsecureTransport for headers bound for plain
// http to a remote host.
func connectionServer(cfg *config.Config, database *db.DB, c db.ExternalConnection) (ai.ExternalMCPServer, error) {
	server := ai.ExternalMCPServer{
		ID:      c.ID,
		Name:    c.Name,
		Kind:    c.Kind,
		Command: c.Command,
		Args:    c.Args,
		URL:     c.URL,
	}
	store := externalmcp.NewSecretStore(cfg.WorkspaceDir(), c.ID)
	secret, err := store.Load()
	if err != nil {
		log.Printf("external MCP: loading secret for connection %d (%s): %v", c.ID, c.Name, err)
		return server, errNoCredentials
	}
	// Headers (a static secret or the OAuth bearer) never go to a remote
	// host over plain http — a connection added before add refused that.
	// Checked before any OAuth refresh, so nothing is sent at all.
	if c.Kind == "http" && secret != nil && (secret.OAuth != nil || len(secret.Headers) > 0) {
		if err := netsec.RequireSecureURL(c.URL, "a connection with headers"); err != nil {
			recordInsecureTransport(database, c, err)
			return server, fmt.Errorf("%w: %v", errInsecureTransport, err)
		}
	}
	if secret != nil && secret.OAuth != nil {
		if !applyOAuthCredentials(database, store, &server, c) {
			return server, errNoCredentials
		}
	} else if secret != nil {
		server.Env = secret.Env
		server.Headers = secret.Headers
	}
	return server, nil
}

// errInsecureTransport: the connection's headers would go to a remote host
// over plain http; the row says so (transportReasonPrefix).
var errInsecureTransport = errors.New("refusing to send the connection's headers over plain http")

// transportReasonPrefix marks the row error recordInsecureTransport writes.
// It is not toolsReasonPrefix: no tool-policy change clears it, only a
// launch that finds the URL fixed (or the headers gone).
const transportReasonPrefix = netsec.StatusPrefix

// insecureTransportReason is the row's copy, for the owner, after the prefix.
const insecureTransportReason = "Uses plain http, so its headers (a secret) would be sent unencrypted — " +
	"remove it and add it again with an https URL."

func recordInsecureTransport(database *db.DB, c db.ExternalConnection, err error) {
	log.Printf("external connection %d (%s): not mounted: %v", c.ID, c.Name, err)
	if serr := database.SetExternalConnectionStatus(c.ID, "error", transportReasonPrefix+insecureTransportReason); serr != nil {
		log.Printf("external connection %d (%s): recording error status: %v", c.ID, c.Name, serr)
	}
}

// errReservedName: the connection's name is reserved for the built-in
// server (externalmcp.ReservedName); the row says so (reservedReasonPrefix).
var errReservedName = errors.New("its name is reserved for Watchtower's own tools")

// reservedReasonPrefix marks the row error recordReservedName writes. Like
// transportReasonPrefix it is not toolsReasonPrefix: no tool-policy change,
// listing, sign-in or launch clears it — only removing the connection.
const reservedReasonPrefix = "reserved: "

// reservedNameReason is the row's copy, for the owner, after the prefix.
func reservedNameReason(c db.ExternalConnection) string {
	return fmt.Sprintf("The name %q is reserved for Watchtower's own tools, so none of its tools is available — "+
		"remove it (`watchtower connections remove %d`) and add it again under another name.", c.Name, c.ID)
}

// recordReservedName marks a connection stored under a reserved name before
// add refused it (QC-02): never mounted, never listed, never called. The row
// is written only when it does not say so already.
func recordReservedName(database *db.DB, c db.ExternalConnection) {
	msg := reservedReasonPrefix + reservedNameReason(c)
	if c.Status == "error" && c.Error == msg {
		return
	}
	log.Printf("external connection %d (%s): not mounted: %v", c.ID, c.Name, errReservedName)
	if err := database.SetExternalConnectionStatus(c.ID, "error", msg); err != nil {
		log.Printf("external connection %d (%s): recording error status: %v", c.ID, c.Name, err)
	}
}

// toolsListTimeout bounds one tools/list exchange (connect, list, stop) the
// owner asked for (enable, sign-in, `connections tools --refresh`);
// launchToolsListTimeout is the tighter bound a chat launch waits.
const (
	toolsListTimeout       = 30 * time.Second
	launchToolsListTimeout = 10 * time.Second
)

// refreshConnectionTools lists server's tools, caches them on c's row and
// updates c in place (QC-02). A failure is recorded on the row
// (list_failed_at) for the launch-time back-off.
func refreshConnectionTools(database *db.DB, c *db.ExternalConnection, server ai.ExternalMCPServer, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tools, err := listServerTools(ctx, serverSpec(server))
	if err != nil {
		if ferr := database.SetExternalConnectionListFailed(c.ID, time.Now().UTC().Format(time.RFC3339)); ferr != nil {
			log.Printf("external connection %d (%s): recording failed listing: %v", c.ID, c.Name, ferr)
		}
		return err
	}
	listedAt := time.Now().UTC().Format(time.RFC3339)
	if err := database.SetExternalConnectionTools(c.ID, tools, listedAt); err != nil {
		return err
	}
	c.Tools, c.ToolsListed, c.ToolsListedAt, c.ToolsStale = tools, true, listedAt, false
	return nil
}

// serverSpec is how externalmcp reaches server: its transport fields and
// credentials.
func serverSpec(server ai.ExternalMCPServer) externalmcp.ServerSpec {
	return externalmcp.ServerSpec{
		Kind: server.Kind, Command: server.Command, Args: server.Args, URL: server.URL,
		Env: server.Env, Headers: server.Headers,
	}
}

// listServerTools is externalmcp.ListTools; a var so tests can stub the
// network/subprocess exchange.
var listServerTools = externalmcp.ListTools

// oauthLockWait bounds how long a chat launch (or `connections oauth`)
// waits for another process to finish with a connection's grant: one
// token-endpoint round trip is capped at 30 s, so this leaves headroom
// without letting a wedged holder stall the launch indefinitely.
const oauthLockWait = 45 * time.Second

// lockOAuthSecret takes a connection's secret lock for applyOAuthCredentials;
// a var so a test can see a launch reach the lock.
var lockOAuthSecret = func(ctx context.Context, store *externalmcp.SecretStore) (func(), error) {
	return store.Lock(ctx)
}

// applyOAuthCredentials verifies or refreshes an OAuth connection's grant and
// puts the resulting bearer token on server. It reports whether the connection
// may be used for this launch; false means "skip this one" and the reason has
// already been logged and, unless the grant was removed meanwhile or cannot be read
// now, recorded on the row.
//
// The load→refresh→save runs under the secret's cross-process lock, and the
// secret is re-read once the lock is held: every chat launch is its own
// process, and two launches refreshing with the same rotating refresh token
// would burn it (or, with reuse detection, the whole token family).
//
// Two orderings here are load-bearing for QC-04. The Authorization header goes
// into a COPY of the secret's headers, so a bearer can never be persisted as
// if it were a static secret. And a rotated refresh token is saved BEFORE the
// new access token is handed to the caller: if that save fails the token would
// be unrecoverable once used, so the connection is skipped instead.
func applyOAuthCredentials(
	database *db.DB,
	store *externalmcp.SecretStore,
	server *ai.ExternalMCPServer,
	c db.ExternalConnection,
) bool {
	fail := func(status, what string, err error) bool {
		log.Printf("external connection %d (%s): %s, skipping: %v", c.ID, c.Name, what, err)
		if serr := database.SetExternalConnectionStatus(c.ID, status, logredact.Full(err)); serr != nil {
			log.Printf("external connection %d (%s): recording %s status: %v", c.ID, c.Name, status, serr)
		}
		return false
	}

	lockCtx, cancel := context.WithTimeout(context.Background(), oauthLockWait)
	defer cancel()
	unlock, err := lockOAuthSecret(lockCtx, store)
	if err != nil {
		log.Printf("external connection %d (%s): %v", c.ID, c.Name, err)
		return fail("error", "waiting for the token lock",
			errors.New("another process was still refreshing this connection's token; retried on the next chat"))
	}
	defer unlock()
	secret, err := store.Load()
	if errors.Is(err, secretstore.ErrUnavailable) {
		log.Printf("external connection %d (%s): re-reading secret, skipping: %v", c.ID, c.Name, err)
		return false // the grant may be fine: nothing on the row
	}
	if err != nil {
		return fail("error", "re-reading secret", err)
	}
	if secret == nil || secret.OAuth == nil {
		// Removed or signed out between the first read and the lock.
		log.Printf("external connection %d (%s): oauth grant gone, skipping", c.ID, c.Name)
		return false
	}

	now := externalMCPNow()
	if mcpoauth.RefreshDue(secret.OAuth, now) {
		// Before the one-use refresh token is spent, not after. Unlike a secret
		// that cannot be read now, this goes on the row: the saved token is
		// expired, so the connection is down until the store can save again.
		if err := store.CheckWritable(); err != nil {
			return fail("error", "token not refreshed, the new one could not be saved", err)
		}
	}
	changed, err := mcpoauth.EnsureFresh(context.Background(), secret.OAuth, now)
	if err != nil {
		return fail(refreshFailureStatus(err), "token refresh failed", err)
	}

	headers := make(map[string]string, len(secret.Headers)+1)
	maps.Copy(headers, secret.Headers)
	headers["Authorization"] = "Bearer " + secret.OAuth.AccessToken

	if changed {
		err := store.Save(secret)
		if err != nil {
			err = store.Save(secret)
		}
		if err != nil {
			// The server has likely rotated the stored refresh token away, so
			// this is a sign-in-again state; a server that does not rotate
			// lets the next launch refresh again and flip the row back to ok.
			return fail("revoked", "persisting rotated token", err)
		}
	}

	server.Headers = headers
	server.Env = secret.Env
	return true
}

// refreshFailureStatus maps an EnsureFresh error to the row status QC-04
// records: "revoked" when only a new sign-in fixes it, "error" when the next
// launch may simply succeed (network, 5xx).
func refreshFailureStatus(err error) string {
	if errors.Is(err, mcpoauth.ErrInvalidGrant) || errors.Is(err, mcpoauth.ErrNoRefreshToken) ||
		errors.Is(err, mcpoauth.ErrClientRejected) {
		return "revoked"
	}
	return "error"
}

// markConnectionOK flips a mounted connection's row back to ok — only while
// the row still holds the status this launch read at its start (c), so a
// newer "revoked"/"error" a parallel launch recorded meanwhile stands.
// markCodexSkipped records on c's row why a codex launch does not mount it
// (codex.EnvConflicts), so Settings shows it instead of a green dot —
// written only when the row does not say so already.
func markCodexSkipped(database *db.DB, c db.ExternalConnection, reason string) {
	reason = "not available in the codex chat: " + reason
	if c.Status == "error" && c.Error == toolsReasonPrefix+reason {
		return
	}
	connectionUnmounted(database, c, reason)
}

func markConnectionOK(database *db.DB, c db.ExternalConnection) {
	if c.Status == "ok" {
		return
	}
	if _, err := database.MarkExternalConnectionOKIf(c.ID, c.Status, c.Error); err != nil {
		log.Printf("external connection %d (%s): recording ok status: %v", c.ID, c.Name, err)
	}
}

// applyProviderOverride applies the --provider CLI flag to the config. A
// non-empty id no provider of this build knows is refused: providers.ByID
// would run it on the default provider.
func applyProviderOverride(cfg *config.Config) error {
	if flagProvider == "" {
		return nil
	}
	if !config.KnownAIProvider(flagProvider) {
		return fmt.Errorf("--provider %q: unknown AI provider", flagProvider)
	}
	cfg.AI.Provider = flagProvider
	return nil
}

// applyFlagOverrides applies the root --workspace and --provider flags to cfg.
func applyFlagOverrides(cfg *config.Config) error {
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	return applyProviderOverride(cfg)
}
