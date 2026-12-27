package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/llmclient"
)

// recordingBuilder keeps the options its clients were built with.
type recordingBuilder struct{ got []llmclient.Options }

func (b *recordingBuilder) NewGenerator(llmclient.Options) digest.Generator { return nil }

func (b *recordingBuilder) NewQuerier(o llmclient.Options) ai.Provider {
	b.got = append(b.got, o)
	return nil
}

func (b *recordingBuilder) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	b.got = append(b.got, o)
	return nil, func() {}, nil
}

// A module that builds its own clients (OpenCode, Copilot) hands our server's
// arguments on: without --config that server would judge the kept sources by
// the default file, and without the ready file no raw read would be recorded.
func TestLocalOnly_ModuleClientsPassTheServerItsArguments(t *testing.T) {
	args := []string{"--config", "/other/config.yaml", "--automation-ready-file", "/run/ready"}
	h, err := harness.Lookup("opencode")
	require.NoError(t, err)
	b := &recordingBuilder{}
	w := moduleWiring(h, b)

	_, err = w.newChatBackend(sessionWiring{cfg: &config.Config{}, conv: &db.ChatConversation{ID: 1}, database: db.OpenTestDB(t), dbPath: "/w/watchtower.db", mcpArgs: args})
	require.NoError(t, err)
	_, _, err = w.newAgentClient(agentClientWiring{cfg: &config.Config{}, mcpArgs: args})
	require.NoError(t, err)

	require.Len(t, b.got, 2)
	for _, o := range b.got {
		assert.Equal(t, args, o.MCPArgs)
	}
	assert.Nil(t, w.onThisMac, "its models never count as being on this Mac")
}
