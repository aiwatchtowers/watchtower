// Package transport is the one client factory (spec 2026-11-05 §3.4): a
// row per registry provider whose constructors take an Options struct, so
// a caller states what it needs up front instead of probing a client for
// optional setters. It is an adapter package (LLMTRANSPORT-01): it may name
// the transports, and it imports the adapter packages to build their
// clients. It lives under internal/providers, not in it, because every
// adapter imports internal/providers. The constructors that need the cmd
// wiring (chat backends, the automation agent() runner) are in
// cmd/transport_wiring.go.
package transport

import (
	"maps"
	"slices"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/ollama"
	"watchtower/internal/providers"
)

// Options is what a caller asks of a constructed client. A transport that
// cannot honour a field ignores it; the caller checks the row's Caps first
// (an ollama querier has no MCP child, no file tools and no child process).
type Options struct {
	// Config gives the binary paths, the Ollama URL and, with Model "",
	// the models (providers.ResolveModelsFor).
	Config *config.Config
	// DBPath is the database the watchtower MCP server child reads; "" =
	// no server.
	DBPath string
	// NoMCP runs the query with no MCP server at all: not Watchtower's,
	// whatever DBPath says, and not the owner's own of the provider's config.
	NoMCP bool
	// Model overrides the resolved model: a querier's model, both tiers of
	// a generator. "" = resolved (a querier gets the strong tier).
	Model string
	// MCPArgs are the extra flags of the watchtower MCP server child
	// (chat mode).
	MCPArgs []string
	// MCPEnvVars name environment variables of this process handed to the
	// watchtower MCP server child (a connect run's socket and token).
	MCPEnvVars []string
	// Browser turns on the provider's browser for this run (the connect
	// surface only); the caller sets it only when the row's Caps.Connect is
	// browser, and a transport with no browser ignores it. BrowserHosts are
	// the hosts the browser may navigate to.
	Browser      bool
	BrowserHosts []string
	// BrowserProbe is the connect assistant's S1 probe turn: the browser
	// with its list_connected_browsers tool only and no MCP server of ours.
	// Set only for a provider whose Caps.Connect is browser.
	BrowserProbe bool
	// ChildEnv replaces the environment the provider child inherits (nil =
	// this process's): the probe's child goes without the connect socket
	// and token. A transport that cannot set it ignores it.
	ChildEnv []string
	// ExternalMCP are the owner's Quick Connections mounted beside the
	// watchtower server; nil = none.
	ExternalMCP []ai.ExternalMCPServer
	// ReadFolder makes the run a read-only look at that folder.
	ReadFolder string
	// ToolEvents switches Query onto the protocol-v2 chat events.
	ToolEvents bool
	// IsolatedChild runs a generator's child through digest.IsolateChild.
	IsolatedChild bool
}

// Transport is one provider's row: its capabilities and its constructors.
type Transport struct {
	ID           string
	Caps         providers.Capabilities
	NewGenerator func(Options) digest.Generator
	NewQuerier   func(Options) ai.Provider
}

// constructor is one provider's pair of constructors.
type constructor struct {
	newGenerator func(Options) digest.Generator
	newQuerier   func(Options) ai.Provider
}

// constructors is every registry provider's constructors, by id. It covers
// the registry exactly (CheckConstructors, TestLLMTRANSPORT01_*), so For
// never meets a registered provider it cannot build.
var constructors = map[string]constructor{
	"claude": {newClaudeGenerator, newClaudeQuerier},
	"codex":  {newCodexGenerator, newCodexQuerier},
	"ollama": {newOllamaGenerator, newOllamaQuerier},
}

// CheckConstructors reports every registered provider without constructors
// and every constructor row of no registered provider; nil when they match.
func CheckConstructors() error {
	return providers.CheckRegistryRows("internal/providers/transport's constructors", slices.Collect(maps.Keys(constructors)))
}

// For is the row of provider id. An unknown or empty id is the default
// provider's row, as providers.ByID resolves it; a registry provider with
// no constructors is a bug CheckConstructors catches in a test, and panics
// here rather than run another transport.
func For(id string) Transport {
	p := providers.ByID(id)
	c, ok := constructors[p.ID]
	if !ok {
		panic("transport: no constructors for provider " + p.ID)
	}
	return Transport{ID: p.ID, Caps: p.Caps, NewGenerator: c.newGenerator, NewQuerier: c.newQuerier}
}

// models is the generator's light and strong model under o.
func (o Options) models(id string) (light, strong string) {
	if o.Model != "" {
		return o.Model, o.Model
	}
	return providers.ResolveModelsFor(o.Config, id)
}

// model is the querier's model under o.
func (o Options) model(id string) string {
	if o.Model != "" {
		return o.Model
	}
	_, strong := providers.ResolveModelsFor(o.Config, id)
	return strong
}

func newClaudeGenerator(o Options) digest.Generator {
	light, strong := o.models("claude")
	g := digest.NewClaudeGenerator(light, strong, o.Config.ClaudePath)
	if o.IsolatedChild {
		g.SetIsolatedChild()
	}
	return g
}

func newCodexGenerator(o Options) digest.Generator {
	light, strong := o.models("codex")
	g := codex.NewCodexGenerator(light, strong, o.Config.CodexPath)
	if o.IsolatedChild {
		g.SetIsolatedChild()
	}
	return g
}

// newOllamaGenerator: an HTTP call has no child to isolate.
func newOllamaGenerator(o Options) digest.Generator {
	light, strong := o.models("ollama")
	return ollama.NewGenerator(light, strong, o.Config.AI.OllamaURL)
}

func newClaudeQuerier(o Options) ai.Provider {
	if o.NoMCP {
		o.DBPath = "" // the owner's own servers never mount (--strict-mcp-config)
	}
	c := ai.NewClient(o.model("claude"), o.DBPath, o.Config.ClaudePath)
	c.SetMCPArgs(o.MCPArgs)
	c.SetMCPEnvVars(o.MCPEnvVars)
	c.SetBrowser(o.Browser)
	c.SetBrowserHosts(o.BrowserHosts)
	c.SetBrowserProbe(o.BrowserProbe)
	if o.ChildEnv != nil {
		c.SetChildEnv(o.ChildEnv)
	}
	if o.ExternalMCP != nil {
		c.SetExternalMCPServers(o.ExternalMCP)
	}
	if o.ReadFolder != "" {
		c.SetReadFolder(o.ReadFolder)
	}
	if o.ToolEvents {
		c.EmitToolEvents()
	}
	return c
}

func newCodexQuerier(o Options) ai.Provider {
	c := codex.NewClient(o.model("codex"), o.DBPath, o.Config.CodexPath)
	if o.NoMCP {
		c.SetNoMCPServers()
	}
	c.SetMCPArgs(o.MCPArgs)
	c.SetMCPEnvVars(o.MCPEnvVars)
	// No Browser: the codex CLI has no browser that drives the customer's
	// Chrome (agent connect spec §10 S3.verdict), so its row's Connect is
	// words and its browser features stay forced off (disabledFeatures);
	// a BrowserProbe never reaches it (cmd refuses a probe without a browser).
	if o.ExternalMCP != nil {
		c.SetExternalMCPServers(o.ExternalMCP)
	}
	if o.ReadFolder != "" {
		c.SetReadFolder(o.ReadFolder)
	}
	if o.ToolEvents {
		c.EmitToolEvents()
	}
	return c
}

// newOllamaQuerier is the plain HTTP client: no tools, no folder, no child
// (the tool-bearing ollama chat is the runtime-B loop, built in cmd).
func newOllamaQuerier(o Options) ai.Provider {
	c := ollama.NewClient(o.model("ollama"), o.Config.AI.OllamaURL)
	if o.ToolEvents {
		c.EmitToolEvents()
	}
	return c
}
