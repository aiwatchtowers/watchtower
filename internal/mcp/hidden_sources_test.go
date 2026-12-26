package mcp

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A dev-mode server lives as long as its agent: the kept sources are asked
// for at every call, so a tick made meanwhile hides the text.
func TestWithHiddenSources_AskedAtEveryCall(t *testing.T) {
	var kept []string
	ls, err := NewServer(seedDB(t), WithHiddenSources(func() []string { return kept })).ConnectLocal(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ls.Close() })
	call := func() string {
		res, err := ls.client.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "list_messages", Arguments: map[string]any{"channel": "general"}})
		require.NoError(t, err)
		return textContent(t, res)
	}
	assert.NotContains(t, call(), "kept on this Mac")
	kept = []string{"slack"}
	assert.Contains(t, call(), "Slack is kept on this Mac")
}
