package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentloop"
	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/externalmcp"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/codex"
	"watchtower/internal/llmusage"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/providers/transport"
	"watchtower/internal/tools"
)

// automationMCPTimeout bounds one automation tool call (connect, call, stop);
// a var so tests can hit it.
var automationMCPTimeout = 30 * time.Second

// callServerTool is externalmcp.CallTool; a var so tests can probe the call.
var callServerTool = externalmcp.CallTool

// automationMCPCaller is the automations.MCPCaller over the owner's Quick
// Connections.
type automationMCPCaller struct {
	cfg      *config.Config
	database *db.DB
}

func newAutomationMCPCaller(cfg *config.Config, database *db.DB) automations.MCPCaller {
	return &automationMCPCaller{cfg: cfg, database: database}
}

// Call runs tool on the enabled connection named exactly server, only under
// QC-02's verdict (externalmcp.ResolveTools on the cached listing). An
// automation never lists tools itself: a never-listed connection is not
// available until the chat's launch-time listing or `connections tools
// --refresh` lists it. The tool is checked before credentials are resolved
// or any process starts.
func (m *automationMCPCaller) Call(ctx context.Context, server, tool string, args json.RawMessage) (json.RawMessage, error) {
	conns, err := m.database.ListEnabledExternalConnections()
	if err != nil {
		// A read failure, not an absent connection (a ToolError).
		return nil, fmt.Errorf("listing Quick Connections: %w", err)
	}
	i := slices.IndexFunc(conns, func(c db.ExternalConnection) bool { return c.Name == server })
	if i < 0 {
		return nil, fmt.Errorf("%w: no enabled connection named %q", automations.ErrMCPNotAvailable, server)
	}
	c := conns[i]
	// The organization's policy (#608): refused before tools, credentials or
	// any process; the SDK turns it into a PolicyError.
	if err := connectionPolicyError(c.Name, c.Kind, c.URL, c.Command); err != nil {
		return nil, err
	}
	if externalmcp.ReservedName(c.Name) {
		recordReservedName(m.database, c)
		return nil, fmt.Errorf("%w: %q: %w", automations.ErrMCPNotAvailable, server, errReservedName)
	}
	if !c.ToolsListed {
		return nil, fmt.Errorf("%w: %q's tools were never listed — `watchtower connections tools %d --refresh`",
			automations.ErrMCPNotAvailable, server, c.ID)
	}
	allowed, _ := externalmcp.ResolveTools(c)
	if len(allowed) == 0 {
		return nil, fmt.Errorf("%w: none of %q's tools is allowed", automations.ErrMCPNotAvailable, server)
	}
	if !slices.Contains(allowed, tool) {
		return nil, fmt.Errorf("%w: %s on %q", automations.ErrMCPToolNotAllowed, tool, server)
	}
	spec, err := connectionServer(m.cfg, m.database, c)
	if err != nil {
		return nil, fmt.Errorf("%w: %q's credentials: %w", automations.ErrMCPNotAvailable, server, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, automationMCPTimeout)
	defer cancel()
	res, err := callServerTool(callCtx, serverSpec(spec), tool, args)
	if err != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, fmt.Errorf("the call hit the %s mcp() time limit: %w", automationMCPTimeout, err)
	}
	return res, err
}

// automationBackends are the backends of every executor that runs recipes:
// the daemon's and `automations dry-run`'s (and the preview's and
// draft_automation's). They carry the built-ins' read primitives, which a
// dry run calls; the slot executors replace Primitives with the full set.
func automationBackends(cfg *config.Config, database *db.DB, gen digest.Generator) automations.Backends {
	return automations.Backends{
		Primitives: builtin.ReadPrimitives(database, time.Now),
		DB:         database,
		Generator:  gen,
		Registry:   buildAutomationRegistry(cfg, database),
		Clock:      automations.RealClock{},
		Workbench:  automationWorkbenchResolver(cfg, database),
		Shell:      scopedShell{next: automations.NewProcessShellRunner(), env: configScopeEnv()},
		MCP:        newAutomationMCPCaller(cfg, database),
		Agent:      newAutomationAgentRunner(cfg, flagConfig, cfg.DBPath(), database),
	}
}

// scopedShell runs a recipe's shell() with env added to its environment: a
// `watchtower` command in it then reads the config file of this process.
type scopedShell struct {
	next automations.ShellRunner
	env  []string
}

func (s scopedShell) Run(ctx context.Context, c automations.ShellCommand) (automations.ShellResult, error) {
	c.Env = slices.Concat(c.Env, s.env)
	return s.next.Run(ctx, c) //nolint:wrapcheck // the runner's own errors are matched
}

// automationWorkbenchResolver is the workbench lookup of the executors and
// of save_automation: the workbench rows, fsutil.PrivacyProtected and
// workbench.default_agent.
func automationWorkbenchResolver(cfg *config.Config, database *db.DB) automations.WorkbenchResolver {
	return automations.NewWorkbenchResolver(database, func() string { return cfg.Workbench.DefaultAgent }, fsutil.PrivacyProtected)
}

// automationAgentMaxTurns bounds an agent() loop's model calls (spec §6.5).
const automationAgentMaxTurns = 12

// automationAgentSource is the LLM ledger purpose of an agent() child's
// model calls.
const automationAgentSource = "automation.agent"

// automationAgentSystemPrompt frames every agent() loop: the instruction is
// the task, the tools are the only way to act, writes are proposals.
const automationAgentSystemPrompt = "You are one step of an automation script the owner wrote. " +
	"Carry out the owner's instruction using only the tools you are given, then reply with a short result. " +
	"A write tool records a proposal the owner reviews later; do not wait for it and do not ask the owner anything."

// newAutomationAgentRunner is agent()'s runner for the configured provider:
// one that runs a CLI (providers.RunsChild) gets a headless child bound to the
// automation-run MCP server (spec §20 D3); any other runs the runtime-B loop in
// process. configPath is the config file this process loaded (--config):
// the child's `watchtower mcp` is pointed at it, since the allowlisted env
// drops WATCHTOWER_CONFIG_PATH.
func newAutomationAgentRunner(cfg *config.Config, configPath, dbPath string, database *db.DB) automations.AgentRunner {
	provider := cfg.AI.Provider
	if provider == "" {
		provider = providers.ByID("").ID
	}
	// A registered module no transport builds runs nothing: neither the
	// default CLI child nor the in-process loop.
	if transport.Unwired(provider) {
		return unwiredAgentRunner{provider: provider}
	}
	// Not providers.ByID(provider): an unknown id runs the in-process loop,
	// never the default CLI child.
	if providers.RunsChild(provider) {
		return &cliAgentRunner{cfg: cfg, configPath: configPath, dbPath: dbPath, provider: provider, database: database}
	}
	return &runtimeBAgentRunner{cfg: cfg, database: database, reg: buildAutomationRegistry(cfg, database)}
}

// unwiredAgentRunner is agent()'s runner for a provider this build knows
// but has no transport for: every run fails with transport.ErrUnwired.
type unwiredAgentRunner struct{ provider string }

func (r unwiredAgentRunner) Name() string { return r.provider }

func (r unwiredAgentRunner) Run(context.Context, automations.AgentRequest) (automations.AgentResult, error) {
	return automations.AgentResult{}, transport.UnwiredError(r.provider)
}

// tierModel is the provider's model for an agent() tier.
func tierModel(cfg *config.Config, provider, tier string) string {
	light, strong := providers.ResolveModelsFor(cfg, provider)
	if tier == "strong" {
		return strong
	}
	return light
}

// cliAgentRunner runs agent() as one headless query of the provider's CLI whose only
// tools are the `mcp --chat --surface automation --automation-run N` server's
// (the effective set plus get_action; never a Quick Connection). The child
// gets only automationAgentEnv and PATH (codex also CODEX_HOME, a scrubbed
// per-run home: codexAgentHome; a module can add the path of its CLI's data
// folder), runs in its own
// process group (killed as a group on cancel or deadline), and is metered
// once: BeforeModelCall before it starts, its usage — or an estimate — after.
// Its server runs under this process's config and workspace (--config,
// --workspace), not whatever the default config path would resolve to.
type cliAgentRunner struct {
	cfg        *config.Config
	configPath string // "" = the child's default
	dbPath     string
	provider   string // a registry id whose calls run a CLI child (providers.RunsChild)
	router     *providerrouting.Router
	prepared   bool
	// database is the slack:live bookkeeping's (the Slack Live status the
	// connector calls write, the Codex connector id); nil = no Live.
	database *db.DB
}

func (r *cliAgentRunner) Name() string { return r.provider }

// Prepare uses shared known health only. A selected runner remains bound for
// its entire tool loop, including failures after proposals.
func (r *cliAgentRunner) Prepare(ctx context.Context, tier string) (automations.AgentRunner, error) {
	selected := *r
	selected.prepared = true
	if !r.cfg.AI.FallbackOn() || flagProvider != "" || aiFlagModel != "" || (r.cfg.AI.ConfiguredProvider != "" && r.cfg.AI.Provider != r.cfg.AI.ConfiguredProvider) {
		selected.router = nil
		return &selected, nil
	}
	if err := r.cfg.AI.Validate(); err != nil {
		return nil, err
	}
	if selected.router == nil {
		health, err := providerhealth.Installation()
		selected.router = &providerrouting.Router{Health: health, Diagnostic: func(err error) { log.Printf("AI agent routing: %v", err) }}
		if err != nil {
			log.Printf("AI agent routing: %v", err)
		}
	}
	provider, err := selected.router.Select(ctx, selected.routingRequest(tier))
	if err != nil {
		var failure *providers.Failure
		if errors.As(err, &failure) && failure.Category == providers.Policy {
			return nil, automations.PolicyError(err)
		}
		return nil, err
	}
	selected.provider = provider
	return &selected, nil
}

func (r *cliAgentRunner) routingRequest(tier string) providerrouting.Request {
	t := digest.TierLight
	if tier == "strong" {
		t = digest.TierStrong
	}
	return providerrouting.Request{Preferred: r.cfg.AI.Provider, Reserve: r.cfg.AI.Fallback.Provider, Peers: r.cfg.AI.Fallback.PeerList(),
		Mode: providerrouting.PreferredReserve, Profile: providers.ToolPreflight, Retry: providerrouting.BeforeChild,
		Tier: t, Revision: providers.RoutingRevision(r.cfg), Model: func(p string, _ digest.Tier) string { return tierModel(r.cfg, p, tier) },
		Capable: func(p string, profile providers.InvocationProfile) bool {
			// cliAgentRunner drives CLI children only; the row decides the rest.
			caps, known := providers.CapsFor(p)
			return profile == providers.ToolPreflight && known && providers.RunsChild(p) && providers.Satisfies(caps, profile)
		}}
}

func (r *cliAgentRunner) Run(ctx context.Context, req automations.AgentRequest) (res automations.AgentResult, err error) {
	if err := aiconsent.Check(ctx); err != nil {
		return automations.AgentResult{}, automations.PolicyError(err) // BGAI-01: nothing spawned, nothing metered
	}
	if len(req.RawSources) > 0 { // the child's model is a cloud one
		if err := tools.RefuseKept(req.RawSources, hiddenSourcesFor(r.cfg)()); err != nil {
			return automations.AgentResult{}, err
		}
	}
	if !r.prepared {
		selected, err := r.Prepare(ctx, req.Tier)
		if err != nil {
			return automations.AgentResult{}, err
		}
		return selected.Run(ctx, req)
	}
	// slack:live: the child may read Slack through the owner's connector;
	// what it did is reported on every return, failures included.
	var live *agentSlackLive
	systemPrompt := automationAgentSystemPrompt
	if req.SlackLive {
		live = newAgentSlackLive(r.database, r.provider)
		systemPrompt += agentSlackLivePromptLine
		defer func() {
			res.UsedSlackLive, res.SlackLiveDenied = live.result()
			if res.UsedSlackLive { // the connector gives raw messages, past the server
				res.RawRead = append(res.RawRead, config.LocalOnlySlack)
			}
			res.SlackLiveUnavailable = live.unavailableReason()
		}()
	}
	if err := providers.Allowed(r.provider); err != nil {
		return automations.AgentResult{}, automations.PolicyError(err) // #608: nothing spawned, nothing metered
	}
	ctx, cancel := context.WithDeadline(digest.WithSource(ctx, automationAgentSource), req.Deadline)
	defer cancel()
	model := tierModel(r.cfg, r.provider, req.Tier)
	readyDir, err := os.MkdirTemp("", "wt-agent-ready-*")
	if err != nil {
		return automations.AgentResult{}, fmt.Errorf("creating the agent's ready folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(readyDir) }()
	readyFile := filepath.Join(readyDir, "ready")
	defer func() { res.RawRead = append(res.RawRead, agentRawRead(readyFile)...) }()
	mcpArgs := append(r.mcpArgs(req), "--automation-ready-file", readyFile)
	env := automationAgentEnv(ctx, req.RunID)
	newClient := wiringFor(r.provider).newAgentClient
	if newClient == nil {
		return automations.AgentResult{}, fmt.Errorf("agent(): provider %s runs no CLI child", r.provider)
	}
	client, cleanup, err := newClient(agentClientWiring{
		cfg: r.cfg, dbPath: r.dbPath, model: model, mcpArgs: mcpArgs, env: env, tools: req.Tools,
		database: r.database, live: live,
	})
	if err != nil {
		return automations.AgentResult{}, err
	}
	defer cleanup()
	if err := req.BeforeModelCall(); err != nil {
		return automations.AgentResult{}, err
	}
	var text string
	var usage *ai.Usage
	var observed agentUsageObserver
	query := func(callCtx context.Context) error {
		var callErr error
		text, usage, callErr = client.QuerySync(callCtx, systemPrompt, req.Instruction, "")
		return callErr
	}
	if r.router == nil {
		err = query(ctx)
	} else {
		route := r.routingRequest(req.Tier)
		route.Preferred, route.Mode, route.Retry = r.provider, providerrouting.Pinned, providerrouting.Never
		route.InputBytes = len(systemPrompt) + len(req.Instruction)
		route.Hook = &observed
		_, err = r.router.Run(ctx, route, func(callCtx context.Context, _ providerrouting.Attempt) (providerrouting.Result, error) {
			callErr := query(callCtx)
			return providerrouting.Result{Text: text}, callErr
		})
	}
	if err != nil {
		if observed.seen {
			return observed.result, err
		}
		// A child that failed or was killed (cancel, deadline) reports no
		// usage; it still read the instruction, so a provider without usage
		// numbers cannot run unbounded (spec §7.5).
		return automations.AgentResult{InputTokens: int64(len(req.Instruction)+3) / 4, Estimated: true}, err
	}
	res = agentResult(req.Instruction, text, usage)
	if observed.seen {
		res = observed.result
		res.Text = text
	}
	// The server touches readyFile once it accepted the run's binding and
	// serves: without it the child answered with no watchtower tools at all
	// (e.g. the marker never reached the server), which is not a success.
	if _, err := os.Stat(readyFile); err != nil {
		return res, errAgentToolsNeverConnected
	}
	return res, nil
}

// agentRawReadFile is where an agent() child's server lists, one per line, the
// sources whose raw text it gave the child. It lies beside the ready file.
func agentRawReadFile(readyFile string) string { return readyFile + ".raw" }

// noteAgentRawRead adds sources to that list; the read fails when it cannot.
func noteAgentRawRead(readyFile string, sources []string) error {
	f, err := os.OpenFile(agentRawReadFile(readyFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("noting what the agent reads: %w", err)
	}
	_, err = f.WriteString(strings.Join(sources, "\n") + "\n")
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("noting what the agent reads: %w", err)
	}
	return nil
}

// agentRawRead reads that list. One that is there and cannot be read counts as
// every source.
func agentRawRead(readyFile string) []string {
	data, err := os.ReadFile(agentRawReadFile(readyFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // it read nothing raw
	case err != nil:
		return tools.AllLocalSources()
	}
	return slices.Compact(slices.Sorted(slices.Values(strings.Fields(string(data)))))
}

// agentUsageObserver keeps the tool child's leaf usage even when QuerySync
// returns a typed quota instead of a successful result. It never admits a replay.
type agentUsageObserver struct {
	seen   bool
	result automations.AgentResult
}

func (*agentUsageObserver) Before(context.Context, providerrouting.Attempt) error { return nil }
func (o *agentUsageObserver) After(_ context.Context, a providerrouting.Attempt, outcome providerrouting.Outcome) error {
	if len(outcome.Calls) == 0 {
		return nil
	}
	u := automations.ModelAttemptUsage(a, outcome)
	o.seen = true
	o.result = automations.AgentResult{Text: outcome.Result.Text, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, Estimated: u.Estimated, ReportedCostUSD: u.ReportedUSD}
	return nil
}

// errAgentToolsNeverConnected is an agent() CLI child that exited without its
// bound watchtower server ever starting (no ready file).
var errAgentToolsNeverConnected = errors.New("the watchtower tools never connected (the bound MCP server did not start)")

// mcpArgs are the flags of the child's `watchtower mcp` server: the
// automation-run binding, then this process's config file and workspace.
func (r *cliAgentRunner) mcpArgs(req automations.AgentRequest) []string {
	args := []string{"--chat", "--surface", tools.AutomationSurface,
		"--automation-run", strconv.FormatInt(req.RunID, 10), "--automation-tools", strings.Join(req.Tools, ",")}
	if r.configPath != "" {
		path := r.configPath
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		args = append(args, "--config", path)
	}
	if r.cfg.ActiveWorkspace != "" {
		args = append(args, "--workspace", r.cfg.ActiveWorkspace)
	}
	return args
}

// automationAgentServerEnv is what reaches the agent's watchtower server
// where the CLI does not pass its own environment on (Claude Code does): the
// server refuses to start without the run marker (mcpAutomationOptions); the
// run's AI origin (automationAgentEnv) goes along so the server's model calls
// are the run's (#1886).
var automationAgentServerEnv = []string{automations.RunEnvMarker, aiconsent.EnvOrigin, aiconsent.EnvAdmitted}

// codexAgentHome is the CODEX_HOME of one agent() codex child, a fresh 0700
// temp folder the caller removes after the run (the returned remove), with
// the run's rollout: the run is not --ephemeral, its turn cap counts the
// rollout (N5). Its config.toml turns web search off and declares only the
// watchtower automation-run server, so
// neither the owner's ~/.codex/config.toml MCP servers nor web search —
// both outside the effective tool set and GateAgentCall, and an
// exfiltration channel for injected text — reach the child. The owner's
// auth.json is linked, never copied, so codex can sign in; removing the
// folder removes only the link.
func codexAgentHome(dbPath string, mcpArgs []string) (dir string, remove func(), err error) {
	dir, remove, err = newCodexHome("wt-agent-codex-home-*", "auth.json")
	if err != nil {
		return "", nil, err
	}
	config := "web_search = \"disabled\"\n\n" + codex.WatchtowerServerTOML(dbPath, mcpArgs, automationAgentServerEnv)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0o600); err != nil {
		remove()
		return "", nil, fmt.Errorf("writing the agent's codex config: %w", err)
	}
	return dir, remove, nil
}

// newCodexHome is a fresh 0700 temp CODEX_HOME named after pattern (one of
// fsutil.StaleTempHomePatterns), with each named file of the owner's codex
// home that exists linked into it, never copied: removing it removes only
// the links. The home is held while it lives (fsutil.HoldTempHome), so the
// stale-temp sweep removes it only after a killed run; remove drops the
// hold and deletes the home, rollout included.
func newCodexHome(pattern string, links ...string) (dir string, remove func(), err error) {
	dir, err = os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, fmt.Errorf("creating a codex run home: %w", err)
	}
	release, holdErr := fsutil.HoldTempHome(dir)
	if holdErr != nil {
		log.Printf("codex run home: not shielded from the stale-temp sweep: %v", holdErr)
	}
	remove = func() {
		release()
		removeCodexHome(dir)
	}
	for _, name := range links {
		src := filepath.Join(ownerCodexHome(), name)
		_, err := os.Stat(src)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = os.Symlink(src, filepath.Join(dir, name))
		}
		if err != nil {
			remove()
			return "", nil, fmt.Errorf("linking the owner's codex %s: %w", name, err)
		}
	}
	return dir, remove, nil
}

// removeCodexHome removes a codex run home, rollout included; a failure is
// logged as a class, never the path (FILES-01).
func removeCodexHome(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		class := "i/o"
		if errors.Is(err, fs.ErrPermission) {
			class = "permission"
		}
		log.Printf("codex run home: removal failed (%s)", class)
	}
}

// ownerCodexHome is the owner's codex home: CODEX_HOME, else ~/.codex.
func ownerCodexHome() string {
	if v := os.Getenv("CODEX_HOME"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

// automationAgentPassthrough is the env an agent() child inherits from this
// process when set: identity plus network plumbing (proxy, CA bundle, TMPDIR;
// owner ask #185). Never an API key or token.
var automationAgentPassthrough = []string{
	"HOME", "LANG", "USER",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy",
	"ALL_PROXY", "all_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR", "TMPDIR",
}

// automationAgentEnv is an agent() child's environment besides PATH (the
// clients append the rich PATH): automationAgentPassthrough from this process
// when set (absent ones omitted), the run marker (AGENT-07) and ctx's AI
// origin (aiconsent.ChildEnv: none for an owner-triggered run, whose marker
// names its trigger).
func automationAgentEnv(ctx context.Context, runID int64) []string {
	var env []string
	for _, k := range automationAgentPassthrough {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, automations.RunEnvMarker+"="+strconv.FormatInt(runID, 10))
	return append(env, aiconsent.ChildEnv(ctx)...)
}

// agentResult is a finished agent() loop: the provider's usage and cost
// (claude's total_cost_usd), or, when it reported no tokens, an estimate of
// ceil(len(instruction+text)/4) tokens (the reply's share as output).
func agentResult(instruction, text string, u *ai.Usage) automations.AgentResult {
	res := automations.AgentResult{Text: text}
	var t llmusage.Tokens
	if u != nil {
		t = u.Tokens
	}
	if cost := t.ReportedCost(); cost > 0 {
		res.ReportedCostUSD = &cost
	}
	// AUTO-08 (ask #488): fresh input plus output, cache not debited.
	if t.Input > 0 || t.Output > 0 {
		res.InputTokens, res.OutputTokens = t.Input, t.Output
		return res
	}
	total := int64(len(instruction)+len(text)+3) / 4
	res.OutputTokens = min(total, int64(len(text)+3)/4)
	res.InputTokens, res.Estimated = total-res.OutputTokens, true
	return res
}

// runtimeBAgentRunner runs agent() on the in-process runtime-B loop
// (agentloop) for the OpenAI-compatible providers: the effective set only,
// every call through GateAgentCall, every result through CheckAgentResult,
// at most automationAgentMaxTurns model calls, each metered by the request's
// hooks.
type runtimeBAgentRunner struct {
	cfg      *config.Config
	database *db.DB
	reg      *tools.Registry
}

func (r *runtimeBAgentRunner) Name() string { return "runtime-b" }

func (r *runtimeBAgentRunner) Run(ctx context.Context, req automations.AgentRequest) (automations.AgentResult, error) {
	if err := aiconsent.Check(ctx); err != nil {
		return automations.AgentResult{}, automations.PolicyError(err) // BGAI-01
	}
	if err := providers.Allowed(r.cfg.AI.Provider); err != nil {
		return automations.AgentResult{}, automations.PolicyError(err) // #608
	}
	ctx, cancel := context.WithDeadline(digest.WithSource(ctx, automationAgentSource), req.Deadline)
	defer cancel()
	allowed := req.Tools
	if allowed == nil {
		allowed = []string{} // nil would offer every surface tool
	}
	var rawRead []string
	binding := req.Binding
	binding.OnRawRead = func(sources []string) error {
		rawRead = append(rawRead, sources...)
		return nil
	}
	c := agentloop.NewClientWithOptions(tierModel(r.cfg, r.cfg.AI.Provider, req.Tier), r.cfg.AI.OllamaURL, r.reg, binding,
		agentloop.Options{
			Tools: allowed,
			Gate: func(ctx context.Context, t *tools.Tool, args json.RawMessage) (json.RawMessage, error) {
				return automations.GateAgentCall(ctx, r.database, req.Manifest, req.RunID, t, args)
			},
			ResultCheck:     automations.CheckAgentResult,
			MaxIterations:   automationAgentMaxTurns,
			BeforeModelCall: req.BeforeModelCall,
			AfterModelCall:  req.AfterModelCall,
			RawInput:        req.RawSources,
		})
	c.SetHiddenSources(hiddenSourcesFor(r.cfg))
	text, usage, err := c.QuerySync(ctx, automationAgentSystemPrompt, req.Instruction, "")
	if err != nil {
		return automations.AgentResult{RawRead: rawRead}, err
	}
	res := agentResult(req.Instruction, text, usage)
	res.RawRead = rawRead
	return res, nil
}
