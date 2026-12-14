package codex

import (
	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/providers/transport"
)

// The module builds Codex's generator and querier for transport.For.
var _ transport.Constructors = module{}

// NewGenerator implements transport.Constructors.
func (module) NewGenerator(o transport.Options) digest.Generator {
	light, strong := o.Models("codex")
	g := NewCodexGenerator(light, strong, o.Config.CodexPath)
	if o.IsolatedChild {
		g.SetIsolatedChild()
	}
	return g
}

// NewQuerier implements transport.Constructors.
func (module) NewQuerier(o transport.Options) ai.Provider {
	c := NewClient(o.QuerierModel("codex"), o.DBPath, o.Config.CodexPath)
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
