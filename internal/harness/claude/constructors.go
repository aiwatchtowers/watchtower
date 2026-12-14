package claude

import (
	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/providers/transport"
)

// The module builds Claude's generator and querier for transport.For.
var _ transport.Constructors = module{}

// NewGenerator implements transport.Constructors.
func (module) NewGenerator(o transport.Options) digest.Generator {
	light, strong := o.Models("claude")
	g := NewGenerator(light, strong, o.Config.ClaudePath)
	if o.IsolatedChild {
		g.SetIsolatedChild()
	}
	return g
}

// NewQuerier implements transport.Constructors.
func (module) NewQuerier(o transport.Options) ai.Provider {
	if o.NoMCP {
		o.DBPath = "" // the owner's own servers never mount (--strict-mcp-config)
	}
	c := NewClient(o.QuerierModel("claude"), o.DBPath, o.Config.ClaudePath)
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
