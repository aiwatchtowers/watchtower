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

// NewQuerier implements llmclient.Builder. ExternalMCP and ReadFolder are
// left out: llmCaps has neither.
func (Module) NewQuerier(o llmclient.Options) ai.Provider { return newClient(o) }

// NewAgentClient implements llmclient.Builder. Copilot has no turn cap; the
// run's time and token limits bound it (AUTO-08).
func (Module) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	return newClient(o), func() {}, nil
}

func newClient(o llmclient.Options) *Client {
	c := NewClient(o.ModelFor(string(ID)), o.DBPath, o.Config)
	if o.NoMCP {
		c.SetNoMCPServers()
	}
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
