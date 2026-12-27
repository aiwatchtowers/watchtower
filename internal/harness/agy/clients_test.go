package agy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness/llmclient"
)

// What Watchtower asks of a client reaches agy's; what agy cannot do (an
// external server) is in no client. Only an agent() call has a turn cap.
func TestAgyClients(t *testing.T) {
	cfg := &config.Config{}
	cfg.AI.Provider = "agy"
	o := llmclient.Options{Config: cfg, DBPath: "x.db", MCPArgs: []string{"--profile", "x"}, MCPEnvVars: []string{"A"},
		ChildEnv: []string{"HOME=/tmp/h"}, ToolEvents: true, NoMCP: true, ReadFolder: "/folder", MaxTurns: 3}
	c, ok := module{}.NewQuerier(o).(*Client)
	require.True(t, ok)
	assert.Equal(t, o.MCPArgs, c.mcpArgs)
	assert.Equal(t, o.MCPEnvVars, c.mcpEnvVars)
	assert.Equal(t, o.ChildEnv, c.childEnv)
	assert.True(t, c.toolEvents)
	assert.True(t, c.noServers)
	assert.Equal(t, "/folder", c.readFolder)
	assert.Equal(t, "x.db", c.dbPath)
	assert.Zero(t, c.maxTurns)
	assert.False(t, c.keep, "only the chat's turn backend keeps a process")
}

// An empty model is the light tier's own default, never the strong model of
// the config; the cleanup closes the client.
func TestAgyAgentClient(t *testing.T) {
	cfg := &config.Config{}
	cfg.AI.Provider = "agy"
	cfg.AI.Models.Strong = "strong-one"
	p, cleanup, err := module{}.NewAgentClient(llmclient.Options{Config: cfg, DBPath: "x.db", MaxTurns: 12})
	require.NoError(t, err)
	c, ok := p.(*Client)
	require.True(t, ok)
	assert.Empty(t, c.model)
	assert.Equal(t, 12, c.maxTurns)
	cleanup()
	assert.True(t, c.shut)
}
