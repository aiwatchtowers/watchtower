package agy

import (
	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/llmclient"
)

// NewGenerator implements llmclient.Builder. A call's process group always
// goes with the call, so there is no IsolatedChild to turn on, and every call
// runs on a private root, so a connection test needs no other setup.
func (module) NewGenerator(o llmclient.Options) digest.Generator {
	light, strong := o.ModelsFor(string(ID))
	return NewGenerator(light, strong, o.Config)
}

// NewQuerier implements llmclient.Builder. ExternalMCP is left out:
// llmCaps has none. The client keeps no process between its
// calls until the chat's turn backend turns that on (KeepSession), and the
// turn backend closes it then.
func (module) NewQuerier(o llmclient.Options) ai.Provider { return newClient(o) }

// NewAgentClient implements llmclient.Builder: one process for the run's
// single call, gone at the cleanup at the latest. The runner has resolved the
// model for the step's tier, so an empty one is that tier's: agy's own
// default, never the strong model of the config. MaxTurns is AUTO-08's cap.
func (module) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	c := newClient(o)
	c.model = o.Model
	c.SetMaxTurns(o.MaxTurns)
	return c, func() { _ = c.Close() }, nil
}

func newClient(o llmclient.Options) *Client {
	c := NewClient(o.ModelFor(string(ID)), o.DBPath, o.Config)
	if o.NoMCP {
		c.SetNoMCPServers()
	}
	c.SetReadFolder(o.ReadFolder)
	c.SetMCPArgs(o.MCPArgs)
	c.SetMCPEnvVars(o.MCPEnvVars)
	if o.ChildEnv != nil {
		c.SetChildEnv(o.ChildEnv)
	}
	if o.ToolEvents {
		c.EmitToolEvents()
	}
	return c
}
