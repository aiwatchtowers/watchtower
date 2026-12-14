// Package transport is the one client factory (spec 2026-11-05 §3.4): a
// row per registry provider whose constructors take an Options struct, so
// a caller states what it needs up front instead of probing a client for
// optional setters. It is an adapter package (LLMTRANSPORT-01): it may name
// the transports, and it builds their clients through the Constructors of
// each provider's registered harness module. It lives under
// internal/providers, not in it, because every adapter imports
// internal/providers. The constructors that need the cmd
// wiring (chat backends, the automation agent() runner) are in
// cmd/transport_wiring.go.
package transport

import (
	"context"
	"errors"
	"fmt"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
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

// Constructors is a module's LLM constructors: the registered module of a
// registry provider implements it, and For builds that provider's clients
// through it. A registry provider whose module is not registered or does
// not implement it is a bug CheckConstructors reports.
type Constructors interface {
	NewGenerator(o Options) digest.Generator
	NewQuerier(o Options) ai.Provider
}

// lookupModule is the registry lookup For and CheckConstructors use; a test
// replaces it with a registry missing a module.
var lookupModule = harness.Lookup

// constructorsOf is the Constructors of the module registered under id.
func constructorsOf(id string) (Constructors, bool) {
	h, err := lookupModule(harness.ID(id))
	if err != nil {
		return nil, false
	}
	return harness.As[Constructors](h)
}

// CheckConstructors reports every registered provider without constructors
// and every module with constructors that is no registered provider; nil
// when they match.
func CheckConstructors() error {
	var rows []string
	for _, h := range harness.With[Constructors]() {
		if _, ok := constructorsOf(string(h.ID())); ok {
			rows = append(rows, string(h.ID()))
		}
	}
	return providers.CheckRegistryRows("internal/providers/transport's constructors", rows)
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
	c, ok := constructorsOf(p.ID)
	if !ok {
		panic("transport: no constructors for provider " + p.ID)
	}
	return Transport{ID: p.ID, Caps: p.Caps, NewGenerator: c.NewGenerator, NewQuerier: c.NewQuerier}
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

// Models is the generator's light and strong model under o for provider id.
func (o Options) Models(id string) (light, strong string) {
	if o.Model != "" {
		return o.Model, o.Model
	}
	return providers.ResolveModelsFor(o.Config, id)
}

// QuerierModel is the querier's model under o for provider id.
func (o Options) QuerierModel(id string) string {
	if o.Model != "" {
		return o.Model
	}
	_, strong := providers.ResolveModelsFor(o.Config, id)
	return strong
}
