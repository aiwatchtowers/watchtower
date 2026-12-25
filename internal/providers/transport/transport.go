// Package transport is the one client factory (spec 2026-11-05 §3.4): a
// row per registry provider whose constructors take an Options struct, so
// a caller states what it needs up front instead of probing a client for
// optional setters. It is an adapter package (LLMTRANSPORT-01): it may name
// the transports, and it imports the adapter packages to build their
// clients; a module that builds its own (llmclient.Builder) is not named
// here. It lives under internal/providers, not in it, because every
// adapter imports internal/providers. The constructors that need the cmd
// wiring (chat backends, the automation agent() runner) are in
// cmd/transport_wiring.go.
package transport

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all" // registers the modules that build their own clients
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/harness/ollama"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// Options is what a caller asks of a constructed client.
type Options = llmclient.Options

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

// constructors is every registry provider's constructors, by id: the three
// written here, and those of the modules that build their own clients
// (llmclient.Builder; internal/harness/all, imported above, has registered
// them by now). It covers the registry exactly (CheckConstructors,
// TestLLMTRANSPORT01_*).
var constructors = llmclient.WithBuilders(map[string]constructor{
	"claude": {newClaudeGenerator, newClaudeQuerier},
	"codex":  {newCodexGenerator, newCodexQuerier},
	"ollama": {newOllamaGenerator, newOllamaQuerier},
}, func(_ harness.Harness, b llmclient.Builder) constructor {
	return constructor{b.NewGenerator, b.NewQuerier}
})

// CheckConstructors reports every registered provider without constructors
// and every constructor row of no registered provider; nil when they match.
func CheckConstructors() error {
	return providers.CheckRegistryRows("internal/providers/transport's constructors", slices.Collect(maps.Keys(constructors)))
}

// ErrUnwired refuses a provider this binary knows — a registered LLM
// harness module the config accepts (caps.Known) — but has no transport
// for. Such an id is never run on the default provider.
var ErrUnwired = errors.New("no transport for this AI provider")

// UnwiredError is ErrUnwired naming id.
func UnwiredError(id string) error { return fmt.Errorf("%w: %q", ErrUnwired, id) }

// Unwired reports whether id is a known AI provider (caps.Known) with no
// registry row: a registered LLM harness module that no transport builds.
func Unwired(id string) bool {
	return id != "" && providers.ByID(id).ID != id && caps.Known(id)
}

// For is the row of provider id. An empty id, or one no table row and no
// registered module knows, is the default provider's row, as
// providers.ByID resolves it. A known id without constructors (Unwired) is
// a refusing row: its generator and querier fail with ErrUnwired, never
// another transport. A registry provider with no constructors is a bug
// CheckConstructors catches in a test, and panics here.
func For(id string) Transport {
	if Unwired(id) {
		c, _ := caps.Row(id)
		refuse := refused{UnwiredError(id)}
		return Transport{ID: id, Caps: c,
			NewGenerator: func(Options) digest.Generator { return refuse },
			NewQuerier:   func(Options) ai.Provider { return refuse }}
	}
	p := providers.ByID(id)
	c, ok := constructors[p.ID]
	if !ok {
		panic("transport: no constructors for provider " + p.ID)
	}
	return Transport{ID: p.ID, Caps: p.Caps, NewGenerator: c.newGenerator, NewQuerier: c.newQuerier}
}

// refused is the generator and querier of an Unwired provider: every call
// fails with its error.
type refused struct{ err error }

func (r refused) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	return "", nil, "", r.err
}

func (r refused) QuerySync(context.Context, string, string, string) (string, *ai.Usage, error) {
	return "", nil, r.err
}

func (r refused) Query(context.Context, string, string, string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	chunks, errs, ids := make(chan ai.StreamChunk), make(chan error, 1), make(chan string)
	errs <- r.err
	close(chunks)
	close(errs)
	close(ids)
	return chunks, errs, ids
}

func newClaudeGenerator(o Options) digest.Generator {
	light, strong := o.ModelsFor("claude")
	g := digest.NewClaudeGenerator(light, strong, o.Config.ClaudePath)
	if o.IsolatedChild {
		g.SetIsolatedChild()
	}
	return g
}

func newCodexGenerator(o Options) digest.Generator {
	light, strong := o.ModelsFor("codex")
	g := codex.NewCodexGenerator(light, strong, o.Config.CodexPath)
	if o.IsolatedChild {
		g.SetIsolatedChild()
	}
	return g
}

// newOllamaGenerator: an HTTP call has no child to isolate.
func newOllamaGenerator(o Options) digest.Generator {
	light, strong := o.ModelsFor("ollama")
	return ollama.NewGenerator(light, strong, o.Config.AI.OllamaURL)
}

func newClaudeQuerier(o Options) ai.Provider {
	if o.NoMCP {
		o.DBPath = "" // the owner's own servers never mount (--strict-mcp-config)
	}
	c := ai.NewClient(o.ModelFor("claude"), o.DBPath, o.Config.ClaudePath)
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
	c := codex.NewClient(o.ModelFor("codex"), o.DBPath, o.Config.CodexPath)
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
	c := ollama.NewClient(o.ModelFor("ollama"), o.Config.AI.OllamaURL)
	if o.ToolEvents {
		c.EmitToolEvents()
	}
	return c
}
