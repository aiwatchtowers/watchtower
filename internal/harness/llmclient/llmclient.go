// Package llmclient is what the client factory (internal/providers/transport
// and cmd/transport_wiring.go) and a harness module share: the options of a
// client, and the interface through which a module builds its own. It sits
// beside the harness core, not in it, because internal/ai and internal/digest
// import that.
package llmclient

import (
	"fmt"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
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
	// NoMCP runs the query with no MCP server but the folder tools of
	// ReadFolder, on a provider that reads a folder through them: not
	// Watchtower's, whatever DBPath says, and not the owner's own of the
	// provider's config.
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
	// ReadFolder makes the run a read-only look at that folder, with the
	// provider's own file tools or, for caps.ReadFolderFolderTools, with
	// those of `watchtower mcp --read-folder`.
	ReadFolder string
	// ToolEvents switches Query onto the protocol-v2 chat events.
	ToolEvents bool
	// IsolatedChild runs a generator's child through digest.IsolateChild.
	IsolatedChild bool
	// ConnectionTest marks the owner's test of a provider (`ai test`). It
	// runs before a workspace exists too, so a module that keeps files of
	// its own in the workspace uses a throw-away folder for it.
	ConnectionTest bool
	// MaxTurns caps the model turns of an agent client's call (AUTO-08); 0 =
	// no cap. A transport whose Caps.TurnCap is "none" ignores it.
	MaxTurns int
}

// ModelsFor is the light and strong model of provider id's generator under o.
func (o Options) ModelsFor(id string) (light, strong string) {
	if o.Model != "" {
		return o.Model, o.Model
	}
	return providers.ResolveModelsFor(o.Config, id)
}

// ModelFor is the model of provider id's querier under o.
func (o Options) ModelFor(id string) string {
	_, strong := o.ModelsFor(id)
	return strong
}

// Builder is a harness module that builds its own LLM clients. The factory
// takes every registered one; the module needs no row in it. A field of
// Options that the module cannot honour is ignored: its Caps say so.
type Builder interface {
	NewGenerator(o Options) digest.Generator
	// NewQuerier also answers the turns of a chat session (chat.NewTurnBackend
	// replays the history into each, or into a new session only when the
	// client can keep one).
	NewQuerier(o Options) ai.Provider
	// NewAgentClient is the headless child of one automation agent() call or
	// of one spec review, a background role whoever started the run, with its
	// cleanup. The spec review sets ReadFolder, NoMCP and MaxTurns: a module
	// whose Caps say folder_tools must honour all three here.
	NewAgentClient(o Options) (ai.Provider, func(), error)
}

// WithBuilders adds to rows, a table of the factory by provider id, the row
// of each registered module that is a Builder, and returns rows. An id that
// has a row already panics: no module takes over another's transport.
func WithBuilders[T any](rows map[string]T, row func(harness.Harness, Builder) T) map[string]T {
	return addBuilders(rows, harness.With[Builder](), row)
}

func addBuilders[T any](rows map[string]T, modules []harness.Harness, row func(harness.Harness, Builder) T) map[string]T {
	for _, h := range modules {
		id := string(h.ID())
		if _, taken := rows[id]; taken {
			panic(fmt.Sprintf("llmclient: provider %q has two transports", id))
		}
		b, _ := harness.As[Builder](h)
		rows[id] = row(h, b)
	}
	return rows
}
