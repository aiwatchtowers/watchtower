package opencode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/llmclient"
)

// NewGenerator implements llmclient.Builder. A call's process group always
// goes with the call, so there is no IsolatedChild to turn on.
func (module) NewGenerator(o llmclient.Options) digest.Generator {
	light, strong := o.ModelsFor(string(ID))
	g := NewGenerator(light, strong, o.Config)
	g.probe = o.ConnectionTest
	return g
}

// NewQuerier implements llmclient.Builder. ExternalMCP is left out: llmCaps
// has no Quick Connections. The client keeps no process between its calls
// until the chat's turn backend turns that on (KeepSession), and the turn
// backend closes it then.
func (module) NewQuerier(o llmclient.Options) ai.Provider { return newClient(o) }

// NewAgentClient implements llmclient.Builder: one process for the run's
// single call, gone at the cleanup at the latest. The runner has resolved the
// model for the step's tier, so an empty one is that tier's: OpenCode's own
// default, never the strong model of the config.
func (module) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	c := newClient(o)
	c.model = o.Model
	if o.ChildEnv != nil {
		c.SetChildEnv(withDataHome(o.ChildEnv))
	}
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

// dataHomeEnv moves OpenCode's data folder, where its stored sign-in is.
const dataHomeEnv = "XDG_DATA_HOME"

// withDataHome is env, the limited one of an automation's child, with the path
// of OpenCode's data folder when this process has it moved (adapter.Home):
// without it a signed-in OpenCode looks signed out. A path, never a key.
func withDataHome(env []string) []string {
	path := os.Getenv(dataHomeEnv)
	if !filepath.IsAbs(path) || slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, dataHomeEnv+"=") }) {
		return env
	}
	return append(slices.Clone(env), dataHomeEnv+"="+path)
}
