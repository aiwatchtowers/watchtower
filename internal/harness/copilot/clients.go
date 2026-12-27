package copilot

import (
	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/llmclient"
)

// NewGenerator implements llmclient.Builder. A call's process group always
// goes with the call, so there is no IsolatedChild to turn on.
func (Module) NewGenerator(o llmclient.Options) digest.Generator {
	light, strong := o.ModelsFor(string(ID))
	g := NewGenerator(light, strong, o.Config)
	g.probe = o.ConnectionTest
	return g
}

// NewQuerier implements llmclient.Builder. ExternalMCP is left out: llmCaps
// has no Quick Connections.
func (Module) NewQuerier(o llmclient.Options) ai.Provider { return newClient(o) }

// NewAgentClient implements llmclient.Builder.
func (Module) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	c := newClient(o)
	c.SetMaxTurns(o.MaxTurns)
	return c, func() {}, nil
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
