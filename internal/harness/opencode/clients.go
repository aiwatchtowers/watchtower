package opencode

import (
	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/llmclient"
)

// NewGenerator implements llmclient.Builder. A call's process group always
// goes with the call, so there is no IsolatedChild to turn on.
func (module) NewGenerator(o llmclient.Options) digest.Generator {
	light, strong := o.ModelsFor(string(ID))
	return NewGenerator(light, strong, o.Config)
}

// NewQuerier implements llmclient.Builder. ExternalMCP and ReadFolder are
// left out: llmCaps has neither. The client keeps no process between its
// calls until the chat's turn backend turns that on (KeepSession), and the
// turn backend closes it then.
func (module) NewQuerier(o llmclient.Options) ai.Provider { return newClient(o) }

// NewAgentClient implements llmclient.Builder: one process for the run's
// single call, gone at the cleanup at the latest.
func (module) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	c := newClient(o)
	c.SetMaxTurns(o.MaxTurns)
	return c, func() { _ = c.Close() }, nil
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
