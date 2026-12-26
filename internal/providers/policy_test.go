package providers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

func TestProviderPolicy_Allowed(t *testing.T) {
	policytest.Set(t, nil)
	assert.NoError(t, Allowed("codex"))

	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"claude"}})
	assert.NoError(t, Allowed(""), "the empty provider is claude")
	assert.NoError(t, Allowed("claude"))
	err := Allowed("codex")
	require.ErrorIs(t, err, policy.ErrNotAllowed)
	assert.Equal(t, "policy: AI provider codex is not allowed by your organization (allowed: claude)", err.Error())
	require.ErrorIs(t, Allowed("ollama"), policy.ErrNotAllowed)
}

// GitHub Copilot is a known provider like the others: usable without a
// policy, refused by one that does not name it, allowed by one that does.
func TestProviderPolicy_CopilotFollowsThePolicy(t *testing.T) {
	policytest.Set(t, nil)
	require.NoError(t, Allowed("copilot"))
	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"claude", "codex"}})
	require.ErrorIs(t, Allowed("copilot"), policy.ErrNotAllowed)
	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"copilot"}})
	require.NoError(t, Allowed("copilot"))
	require.ErrorIs(t, Allowed("claude"), policy.ErrNotAllowed)
}

// Antigravity is a known provider like the others: usable without a
// policy, refused by one that does not name it, allowed by one that does.
func TestProviderPolicy_AgyFollowsThePolicy(t *testing.T) {
	policytest.Set(t, nil)
	require.NoError(t, Allowed("agy"))
	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"claude", "codex"}})
	require.ErrorIs(t, Allowed("agy"), policy.ErrNotAllowed)
	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"agy"}})
	require.NoError(t, Allowed("agy"))
	require.ErrorIs(t, Allowed("claude"), policy.ErrNotAllowed)
}
